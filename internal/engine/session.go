package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/lsp"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/version"
)

var newRunner = agent.NewRunner

// Options configures OpenSession. Root and SessionID are required.
type Options struct {
	// Root is the workspace root directory (or "ssh://<host>/<root>" URI).
	// Either Root or Workspace.Root is required.
	Root string
	// Workspace optionally supplies a structured local or remote workspace
	// identity (HostID + Root). When set, Workspace takes precedence over Root.
	Workspace storage.Workspace
	// SessionID uniquely identifies this session for recording, snapshots,
	// context-manager state, and liveness locks. Resuming an existing session
	// replaces SessionID with the resumed record's SessionID.
	SessionID string
	// Interactive allows starting without a configured provider so onboarding
	// can run in the UI.
	Interactive bool
	// ModelOverride applies a CLI/caller --model (-m) selection, supporting
	// both bare model ids and <provider>/<model> qualification.
	ModelOverride string
	// Resume selects a prior session by id, 1-based index, or "latest".
	Resume string
	// ApprovalMode sets the tool-approval policy (defaults to ApprovalDefault).
	ApprovalMode agent.ApprovalMode
	// ModeOverride sets the initial interaction mode; nil uses settings default.
	ModeOverride *modes.Mode
	// ReadOnly, when non-nil and true, forces the durable read-only posture.
	ReadOnly *bool
	// LogVerbose writes a full request/response/tool transcript under
	// ~/.sagittarius/logs/chat-verbose-<session>.log.
	LogVerbose bool
	// Host abstracts filesystem, process, and environment access for tools,
	// snapshots, and child servers. Nil defaults to tools.LocalHost.
	Host tools.Host
	// StoreRegistry, when non-nil, binds session Documents to the daemon's
	// shared GlobalStore and per-project ProjectStore so concurrent writes
	// across sessions never lose updates.
	StoreRegistry *config.StoreRegistry
	// LSPPool, when non-nil, shares an externally refcounted project LSP pool
	// across sessions on the same workspace.
	LSPPool *lsp.Pool
	// OnClose is invoked once at the end of Session.Close() (and on partial
	// startup failure) so callers can release refcounted project resources.
	OnClose func()
	// DeferWarmup skips blocking on external MCP discovery and SessionStart
	// hooks inside OpenSession, returning a Session.Warmup hook that daemon
	// hosts run in the background before the first turn or MCP/tool query.
	DeferWarmup bool
	// Temporary marks the session for deletion (transcript, child transcripts,
	// and snapshot index) when Session.Close() runs. Cannot be combined with Resume.
	Temporary bool
	// SideQuestion marks the session as a /btw Side Question forked from
	// ParentSessionID, applying the read-only side-question system suffix and
	// hiding it from default chat listings until promoted.
	SideQuestion bool
	// ParentSessionID links a forked session back to its parent record ID.
	ParentSessionID string
	// BranchedFromPreview stores a short snippet of the parent turn/selection
	// this session forked from.
	BranchedFromPreview string
	// BranchedDuringTurn records whether the fork occurred while the parent
	// session had an active turn in flight.
	BranchedDuringTurn bool
	// InitialHistory optionally seeds RunnerConfig.InitialHistory directly from
	// an in-memory deep clone (preserving ThoughtSignature / RedactedThinking
	// that JSONL persistence omits).
	InitialHistory []provider.Message
	// InitialSummary optionally seeds the new session's display title when
	// opening a non-resumed forked session.
	InitialSummary string
	// AutoDenyConfirmations configures the tool scheduler for non-interactive
	// read-only approval mode (used by TUI --attach /btw forks): read-only
	// built-ins, VerdictReadOnly shell commands, ReadOnlyHint MCP tools, and
	// pre-seeded session grants execute without prompting, while calls that
	// would require interactive confirmation are auto-denied.
	AutoDenyConfirmations bool
	// Isolated enables benchmark clean-room mode: keeps configured providers and
	// credentials while skipping global/ancestor AGENTS.md, all MEMORY.md files,
	// user-global skills, global MCP servers, global hooks, auto-title, and
	// update checks.
	Isolated bool
	// SubagentsOverride applies per-session in-memory subagent class toggles
	// (research, coding, reviewer) without mutating settings.json on disk.
	SubagentsOverride *SubagentsOverride
	// InitialChatSettings seeds per-chat model and Orchestrator overrides for a
	// newly opened forked session without mutating settings.json on disk.
	InitialChatSettings *config.Settings
	// TeamController optionally binds the daemon TeamCoordinator at construction
	// time so SetRegistry includes Team Lead tools immediately.
	TeamController agent.TeamController
}

// SubagentsOverride specifies in-memory enablement overrides for one session's
// subagent classes. Non-nil pointers override the merged settings snapshot.
type SubagentsOverride struct {
	Research *bool
	Coding   *bool
	Reviewer *bool
}

// Session bundles a constructed Runner, Runtime, and settings Documents for one
// workspace session.
type Session struct {
	Runner              *agent.Runner
	Docs                *config.Documents
	Runtime             *agent.Runtime
	SessionID           string
	BaseProviderID      string
	Root                string
	Workspace           storage.Workspace
	SideQuestion        bool
	ParentSessionID     string
	BranchedFromPreview string
	BranchedDuringTurn  bool
	// Warmup finishes deferred MCP discovery and SessionStart hooks when
	// OpenSession was called with DeferWarmup. Idempotent and safe to omit
	// when DeferWarmup is false.
	Warmup func(ctx context.Context)
	// SettingsOverlay re-applies per-session CLI overrides (--isolated,
	// --subagents) onto fresh merged settings snapshots in agent.App without
	// mutating shared settings.json documents. Nil when no override is active.
	SettingsOverlay func(*config.Settings) *config.Settings

	recorder    *session.Recorder
	snapMgr     *snapshot.Manager
	docsRelease func()
	onClose     func()
	closeOnce   sync.Once
	closeErr    error
}

// Recorder returns the session's active JSONL recorder, or nil when recording
// is disabled. Nil-safe.
func (s *Session) Recorder() *session.Recorder {
	if s == nil {
		return nil
	}
	return s.recorder
}

// SessionFilePath returns the JSONL file currently receiving this session's
// turns (tracking /clear rotation and /chat resume), or "" when recording is
// off or disabled. Daemon scrollback reads it because the file keeps turns
// that context compression has dropped from Runner history. Nil-safe.
func (s *Session) SessionFilePath() string {
	if s == nil {
		return ""
	}
	return s.recorder.LiveFilePath()
}

// Close releases the runner (firing SessionEnd, dropping liveness, and closing
// any verbose log) and shuts down the runtime's MCP, LSP, and background
// process managers. For temporary sessions (or sessions that abandoned temporary
// records before rotating/switching), it deletes the temporary transcript tree
// and discards the snapshot index. Safe to call multiple times and on a nil *Session.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		var first error
		isTemp := s.Runner != nil && s.Runner.Temporary()
		var tempIDs []string
		var chatsDir string
		if s.recorder != nil {
			tempIDs = s.recorder.TempIDs()
			chatsDir = s.recorder.ChatsDir()
		}
		if s.Runner != nil {
			if err := s.Runner.Close(); err != nil {
				first = err
			}
		}
		if s.Runtime != nil {
			if err := s.Runtime.Close(); err != nil && first == nil {
				first = err
			}
		}
		if chatsDir != "" && len(tempIDs) > 0 {
			if _, err := session.DeleteTemporaryTree(chatsDir, tempIDs); err != nil {
				slog.Error("engine: delete temporary session tree failed",
					"chatsDir", chatsDir, "rootIDs", tempIDs, "err", err)
				if first == nil {
					first = fmt.Errorf("delete temporary session: %w", err)
				}
			}
		}
		if isTemp && s.snapMgr != nil && !s.snapMgr.Preexisting() {
			if err := s.snapMgr.Discard(); err != nil {
				slog.Error("engine: discard temporary snapshot index failed",
					"indexPath", s.snapMgr.IndexPath(), "err", err)
				if first == nil {
					first = fmt.Errorf("discard temporary snapshots: %w", err)
				}
			}
		}
		if s.docsRelease != nil {
			s.docsRelease()
		}
		if s.onClose != nil {
			s.onClose()
		}
		s.closeErr = first
	})
	return s.closeErr
}

// SweepTemporaryForProject deletes orphaned temporary session transcripts and
// their snapshot indices for workspaceKey. A temporary record is removed only
// when its root ancestor is neither reported live by isLive nor holds a live
// OS liveness lock (ProbeFree). ProbeUnknown is treated as live so a failed
// probe can never delete an active session.
func SweepTemporaryForProject(workspaceKey string, isLive func(string) bool) (int, error) {
	workspaceKey = strings.TrimSpace(workspaceKey)
	if workspaceKey == "" {
		return 0, nil
	}
	chatsDir, err := session.ChatsDir(workspaceKey)
	if err != nil {
		return 0, fmt.Errorf("sweep temporary: resolve chats dir: %w", err)
	}
	tmpDir, tmpErr := storage.ProjectTmpDir(workspaceKey)
	combinedLive := func(rootID string) bool {
		if isLive != nil && isLive(rootID) {
			return true
		}
		if tmpErr != nil || tmpDir == "" {
			return true
		}
		state, _ := session.Probe(tmpDir, rootID)
		return state != session.ProbeFree
	}
	deletedIDs, err := session.SweepTemporary(chatsDir, combinedLive)
	if err != nil {
		return len(deletedIDs), fmt.Errorf("sweep temporary %s: %w", workspaceKey, err)
	}
	for _, id := range deletedIDs {
		if rmErr := snapshot.RemoveIndex(workspaceKey, id); rmErr != nil {
			slog.Warn("sweep temporary: remove snapshot index failed",
				"workspace", workspaceKey, "session", id, "err", rmErr)
		}
	}
	return len(deletedIDs), nil
}

// NewSessionID generates a random UUIDv4 session identifier for multi-session
// hosts that cannot key session ids off the OS process id.
func NewSessionID() string {
	return uuid.New().String()
}

// OpenSession constructs a session bound to opts.Root, optionally loading a
// resumed conversation. On any error all partially acquired resources (runtime,
// liveness lock, verbose transcript file) are released before returning.
func OpenSession(ctx context.Context, opts Options) (*Session, error) {
	wsIdent := opts.Workspace
	if strings.TrimSpace(wsIdent.Root) == "" {
		rawRoot := strings.TrimSpace(opts.Root)
		if rawRoot == "" {
			return nil, fmt.Errorf("open session: workspace root is required")
		}
		parsed, err := storage.ParseWorkspace(rawRoot)
		if err != nil {
			return nil, fmt.Errorf("open session: workspace root %q: %w", rawRoot, err)
		}
		wsIdent = parsed
	} else if wsIdent.IsRemote() {
		normalized, err := storage.NewRemoteWorkspace(wsIdent.HostID, wsIdent.Root)
		if err != nil {
			return nil, fmt.Errorf("open session: %w", err)
		}
		wsIdent = normalized
	}

	host := opts.Host
	if host == nil {
		host = tools.LocalHost{}
	}
	_, isLocalDefaultHost := host.(tools.LocalHost)

	var root string
	var err error
	if !wsIdent.IsRemote() && isLocalDefaultHost {
		if !filepath.IsAbs(wsIdent.Root) {
			return nil, fmt.Errorf("open session: workspace root %q must be an absolute path", wsIdent.Root)
		}
		root, err = storage.CanonicalRoot(wsIdent.Root)
		if err != nil {
			return nil, fmt.Errorf("open session: %w", err)
		}
		wsIdent.Root = root
	} else {
		clean := filepath.Clean(wsIdent.Root)
		if wsIdent.IsRemote() {
			clean = path.Clean("/" + strings.TrimPrefix(wsIdent.Root, "/"))
		}
		resolved, evalErr := host.EvalSymlinks(clean)
		if evalErr != nil {
			if !errors.Is(evalErr, fs.ErrNotExist) {
				return nil, fmt.Errorf("open session: resolve workspace root %q: %w", clean, evalErr)
			}
			resolved = clean
		}
		root = resolved
		wsIdent.Root = root
	}
	workspaceKey := wsIdent.Key()

	sessID := strings.TrimSpace(opts.SessionID)
	if sessID == "" {
		return nil, fmt.Errorf("open session: session id is required")
	}
	if opts.Temporary && strings.TrimSpace(opts.Resume) != "" {
		return nil, fmt.Errorf("open session: cannot combine temporary mode with resume")
	}

	abortEarly := func() {
		if opts.OnClose != nil {
			opts.OnClose()
		}
	}

	var projectFS config.ProjectFS
	if wsIdent.IsRemote() || !isLocalDefaultHost {
		projectFS = host
	}
	docsRoot := root
	if !wsIdent.IsRemote() && storage.IsGeneralWorkspace(root) {
		// "No Project (General Chat)" lives in ~/.sagittarius/general; keep
		// settings strictly global (no project-tier .sagittarius/settings.json).
		docsRoot = ""
	}
	var docs *config.Documents
	var docsRelease func()
	if opts.StoreRegistry != nil {
		if wsIdent.IsRemote() || projectFS != nil {
			docs, docsRelease, err = opts.StoreRegistry.OpenDocumentsWithHost(workspaceKey, docsRoot, wsIdent.HostID, projectFS)
		} else {
			docs, docsRelease, err = opts.StoreRegistry.OpenDocuments(docsRoot)
		}
	} else {
		if wsIdent.IsRemote() || projectFS != nil {
			docs, err = config.LoadDocumentsWithHost(docsRoot, wsIdent.HostID, projectFS)
		} else {
			docs, err = config.LoadDocuments(docsRoot)
		}
	}
	if err != nil {
		abortEarly()
		return nil, err
	}
	releaseDocs := func() {
		if docsRelease != nil {
			docsRelease()
		}
		abortEarly()
	}

	// Clean up any stale (provider, model) pins on startup. Project pins are
	// validated against docs.Merged() so pins to global custom providers or
	// global curated activeModels are preserved (AD-196).
	if provider.PruneModelOverrides(docs.Global) {
		_ = docs.Save(config.ScopeGlobal)
	}
	if docs.ProjectAvailable() && docs.Project != nil {
		if provider.PruneModelOverridesAgainst(docs.Project, docs.Merged()) {
			_ = docs.Save(config.ScopeProject)
		}
	}

	// Pre-resolve resumed session record before provider/model/runtime startup
	// so persisted per-chat model, Orchestrator, and subagent overrides take
	// effect from the very first request and tool-catalog build.
	var resumedResult *session.SelectionResult
	var resumedRecord *session.ConversationRecord
	initialChatSettings := config.SanitizeChatSettings(opts.InitialChatSettings)
	if opts.Resume != "" {
		chatsDir, cdErr := session.ChatsDir(workspaceKey)
		if cdErr != nil {
			releaseDocs()
			return nil, fmt.Errorf("resume session: %w", cdErr)
		}
		sel := session.NewSelector(chatsDir, sessID)
		result, selErr := sel.ResolveSession(opts.Resume)
		if selErr != nil {
			releaseDocs()
			return nil, fmt.Errorf("resume session: %w", selErr)
		}
		resumedResult = result
		resumedRecord = result.Record
		if id := strings.TrimSpace(result.Record.SessionID); id != "" {
			sessID = id
		}
		if resumedRecord.ChatSettings != nil {
			initialChatSettings = config.SanitizeChatSettings(resumedRecord.ChatSettings)
		}
	}

	settingsOverlay := newSessionSettingsOverlay(opts.Isolated, opts.SubagentsOverride)
	settings := docs.Merged()
	if initialChatSettings != nil {
		provider.PruneModelOverridesAgainst(initialChatSettings, settings)
		if initialChatSettings.Providers != nil {
			if active := strings.TrimSpace(initialChatSettings.Providers.Active); active != "" {
				if _, epErr := provider.ResolveEndpointForProvider(settings, active); epErr != nil {
					config.ClearChatActiveModelPin(initialChatSettings, active)
				}
			}
		}
		initialChatSettings = config.SanitizeChatSettings(initialChatSettings)
	}
	if initialChatSettings != nil {
		settings = config.OverlaySettings(settings, initialChatSettings)
	}
	if settingsOverlay != nil {
		settings = settingsOverlay(settings)
	}

	// Resolve the initial mode and any --model / mode-provider override before
	// checking NeedsProviderSetup, so -m <provider>/<model> targeting a
	// configured provider skips onboarding even when persisted providers.active
	// has no API key (AD-196).
	initialMode := modes.DefaultFromSettings(settings)
	if opts.ModeOverride != nil {
		initialMode = *opts.ModeOverride
	} else if resumedRecord != nil && resumedRecord.TeamState.IsActive() && opts.TeamController != nil {
		initialMode = modes.ModeTeamLead
	}
	if initialMode == modes.ModeTeamLead && opts.TeamController == nil {
		releaseDocs()
		return nil, agent.ErrNoTeamController
	}
	baseProviderID := config.NormalizeProviderID(settings.ActiveProvider())
	effectiveSettings := settings
	cliModel := ""
	if opts.ModelOverride != "" {
		cliProv, resolvedCLIModel := ResolveCLIModelOverride(settings, baseProviderID, opts.ModelOverride)
		cliModel = resolvedCLIModel
		if cliProv != "" && cliProv != baseProviderID {
			effectiveSettings = provider.WithActiveProvider(settings, cliProv)
			if baseProviderID == "" {
				baseProviderID = cliProv
			}
		}
	} else if modeProvider, _ := modes.ResolveModeOverride(initialMode, settings.Sagittarius); modeProvider != "" {
		modeProvider = config.NormalizeProviderID(modeProvider)
		if modeProvider != baseProviderID {
			effectiveSettings = provider.WithActiveProvider(settings, modeProvider)
		}
	}

	needsSetup := opts.Interactive && agent.NeedsProviderSetup(ctx, effectiveSettings)

	var endpoint provider.EndpointConfig
	if !needsSetup {
		endpoint, err = provider.ResolveEndpointConfig(effectiveSettings)
		if err != nil {
			releaseDocs()
			return nil, err
		}
	}

	providerDefaultModel := agent.PlaceholderModel()
	if !needsSetup {
		providerDefaultModel = endpoint.Model
	}
	model := providerDefaultModel
	modelPinned := !needsSetup && cliModel != ""
	if modelPinned {
		model = cliModel
	}
	if !needsSetup && model != "" && !provider.HasCachedModelContextLimit(effectiveSettings, endpoint.ProviderID, model) {
		bearer := endpoint.Bearer
		if bearer == "" {
			if key, kerr := credentials.ResolveProviderAPIKey(ctx, endpoint.ProviderID); kerr == nil && key != "" {
				bearer = key
			}
		}
		if info, ok := provider.LookupDiscoveredModel(ctx, endpoint, bearer, model); ok && info.ContextLimit > 0 {
			if !opts.Isolated && docs != nil {
				var persisted bool
				if err := docs.MutateGlobal(func(s *config.Settings) error {
					persisted = provider.ApplyModelFacts(s, endpoint.ProviderID, model, info)
					return nil
				}); err == nil && persisted {
					// Re-apply overlays and CLI/mode provider pin onto refreshed settings.
					refreshed := docs.Merged()
					if initialChatSettings != nil {
						refreshed = config.OverlaySettings(refreshed, initialChatSettings)
					}
					if settingsOverlay != nil {
						refreshed = settingsOverlay(refreshed)
					}
					settings = refreshed
					effectiveSettings = refreshed
					if opts.ModelOverride != "" || endpoint.ProviderID != config.NormalizeProviderID(refreshed.ActiveProvider()) {
						effectiveSettings = provider.WithActiveProvider(refreshed, endpoint.ProviderID)
					}
				}
			} else if cloned := provider.CloneSettingsForModelFacts(effectiveSettings, endpoint.ProviderID); cloned != nil {
				provider.ApplyModelFacts(cloned, endpoint.ProviderID, model, info)
				effectiveSettings = cloned
			}
		}
	}

	gen, genErr := provider.NewContentGenerator(ctx, effectiveSettings)
	if genErr != nil {
		if !needsSetup && (!opts.Interactive || !errors.Is(genErr, credentials.ErrAPIKeyMissing)) {
			releaseDocs()
			return nil, genErr
		}
	}

	allowFix := config.VerifyAllowFix(settings, nil)
	symbolsEnabled, symbolsPreferGopls := ResolveSymbolsFlags(settings)
	webSearchEnabled, webFetchEnabled := ResolveWebFlags(ctx, settings)

	hostEnv, _ := host.Env(ctx)
	hostInfo, _ := host.Info(ctx)

	spillDir := ""
	if wsIdent.IsRemote() || hostInfo.IsRemote {
		if slug, sErr := storage.ProjectSlug(workspaceKey); sErr == nil {
			if remoteTmp := strings.TrimSpace(hostInfo.TempDir); remoteTmp != "" {
				spillDir = path.Join(remoteTmp, slug, "spill")
			} else if remoteHome := strings.TrimSpace(hostInfo.Home); remoteHome != "" {
				spillDir = path.Join(remoteHome, ".sagittarius", "tmp", slug, "spill")
			}
		}
	} else if tmpDir, tmpErr := storage.ProjectTmpDir(workspaceKey); tmpErr == nil {
		spillDir = filepath.Join(tmpDir, "spill")
	}

	projectDir := docs.ProjectDirName()
	var plansCfg tools.PlansConfig
	if absPlansDir, slug, pErr := storage.EnsureProjectPlansDir(workspaceKey); pErr == nil {
		plansCfg = tools.PlansConfig{
			Dir:        absPlansDir,
			DisplayDir: config.FormatGlobalDirDisplay(absPlansDir),
			Slug:       slug,
			Host:       tools.LocalHost{},
			Fallback:   false,
		}
	} else {
		slog.Warn("plans: global plans dir unavailable; falling back to project plans dir",
			"workspace", workspaceKey, "project_dir", projectDir, "err", pErr)
		fallbackDir := filepath.Join(root, projectDir, tools.PlansSubdirName)
		if wsIdent.IsRemote() {
			fallbackDir = path.Join(root, projectDir, tools.PlansSubdirName)
		}
		plansCfg = tools.PlansConfig{
			Dir:        fallbackDir,
			DisplayDir: projectDir + "/" + tools.PlansSubdirName,
			Host:       host,
			Fallback:   true,
		}
	}

	skillReadRoots := buildSkillReadRoots(opts.Isolated, wsIdent.IsRemote() || hostInfo.IsRemote, hostInfo, host)

	skillsEnabled := config.SkillsEnabled(settings, nil)
	runtime, err := agent.NewRuntime(ctx, agent.RuntimeConfig{
		Settings:                 settings,
		WorkDir:                  root,
		ProjectDirName:           projectDir,
		PlansConfig:              plansCfg,
		SkillReadRoots:           skillReadRoots,
		Host:                     host,
		LSPPool:                  opts.LSPPool,
		ClientName:               "sagittarius",
		ClientVersion:            version.String(),
		Trusted:                  true,
		AllowFix:                 allowFix,
		EditEnabled:              config.EditEnabled(settings, nil),
		ResearchSubagentsEnabled: config.ResearchSubagentsEnabled(settings, nil),
		CodingSubagentsEnabled:   config.CodingSubagentsEnabled(settings, nil),
		PruneToolSchemas:         config.PruneToolSchemasEnabled(settings, nil),
		SymbolsEnabled:           symbolsEnabled,
		SymbolsPreferGopls:       symbolsPreferGopls,
		WebSearchEnabled:         webSearchEnabled,
		WebFetchEnabled:          webFetchEnabled,
		SpillDir:                 spillDir,
		ScriptToolEnabled:        config.ScriptToolEnabled(settings, nil),
		ScratchpadEnabled:        config.ScratchpadEnabled(settings, nil),
		SkillsEnabled:            &skillsEnabled,
		DeferMCP:                 opts.DeferWarmup,
		Isolated:                 opts.Isolated,
	})
	if err != nil {
		releaseDocs()
		return nil, err
	}

	var livenessRelease func()
	var verboseLog *os.File
	cleanupPartial := func() {
		if livenessRelease != nil {
			livenessRelease()
		}
		if verboseLog != nil {
			_ = verboseLog.Close()
		}
		_ = runtime.Close()
		releaseDocs()
	}

	var sessRecorder *session.Recorder
	var initialHistory []provider.Message
	var initialGrants []string
	var initialGoal *goal.Snapshot
	var initialGrill *grill.Snapshot
	var initialConstraints []string
	var initialReadOnly *bool
	var initialYolo *bool
	var initialScratchpad string
	var initialSideQuestion bool
	var parentSessionID string
	var branchedFromPreview string
	var branchedDuringTurn bool

	if resumedResult != nil && resumedRecord != nil {
		result := resumedResult
		slog.Info("resuming session", "info", result.DisplayInfo)
		initialHistory = session.ConvertToProviderHistory(result.Record)
		if len(opts.InitialHistory) > 0 {
			initialHistory = opts.InitialHistory
		}
		initialGrants = result.Record.SessionGrants
		initialGoal = result.Record.Goal
		if initialGoal != nil && initialGoal.Status == string(goal.StatusInterviewing) &&
			!result.Record.CleanExit &&
			result.Record.Outcome != session.OutcomeDone &&
			result.Record.Outcome != session.OutcomePaused {
			cp := *initialGoal
			cp.Status = string(goal.StatusPaused)
			cp.InterviewPending = true
			if strings.TrimSpace(cp.Note) == "" {
				cp.Note = "Interview interrupted — resume to continue"
			}
			initialGoal = &cp
		}
		initialGrill = result.Record.Grill
		initialConstraints = result.Record.Constraints
		initialReadOnly = result.Record.ReadOnly
		initialYolo = result.Record.Yolo
		initialScratchpad = result.Record.Scratchpad
		initialSideQuestion = result.Record.SideQuestion || opts.SideQuestion
		parentSessionID = strings.TrimSpace(result.Record.ParentSessionID)
		if parentSessionID == "" {
			parentSessionID = strings.TrimSpace(opts.ParentSessionID)
		}
		branchedFromPreview = strings.TrimSpace(result.Record.BranchedFromPreview)
		if branchedFromPreview == "" {
			branchedFromPreview = strings.TrimSpace(opts.BranchedFromPreview)
		}
		branchedDuringTurn = result.Record.BranchedDuringTurn || opts.BranchedDuringTurn
		effectivePreset := ""
		if effectiveSettings != nil {
			effectivePreset = config.EffectiveSystemPromptID(effectiveSettings, effectiveSettings.ActiveProvider(), model)
		}
		mgr, mgrErr := session.NewManagerForResumeWithConfig(workspaceKey, sessID, result, session.RecorderConfig{
			AgentVersion:  version.String(),
			PersonaPreset: effectivePreset,
			Isolated:      opts.Isolated,
		})
		if mgrErr != nil {
			slog.Warn("session recording disabled: cannot open recorder for resumed session", "err", mgrErr)
		} else {
			sessRecorder = mgr.Recorder()
		}
	} else {
		initialHistory = opts.InitialHistory
		initialSideQuestion = opts.SideQuestion
		parentSessionID = strings.TrimSpace(opts.ParentSessionID)
		branchedFromPreview = strings.TrimSpace(opts.BranchedFromPreview)
		branchedDuringTurn = opts.BranchedDuringTurn
		hash := session.ProjectHash(workspaceKey)
		chatsDir, cdErr := session.ChatsDir(workspaceKey)
		if cdErr != nil {
			slog.Warn("session recording disabled: cannot resolve chats dir", "err", cdErr)
		} else {
			preset := ""
			if effectiveSettings != nil {
				preset = config.EffectiveSystemPromptID(effectiveSettings, effectiveSettings.ActiveProvider(), model)
			}
			sessRecorder = session.NewRecorderWithConfig(chatsDir, sessID, hash, "main", session.RecorderConfig{
				ParentSessionID:     parentSessionID,
				AgentVersion:        version.String(),
				PersonaPreset:       preset,
				Temporary:           opts.Temporary,
				SideQuestion:        initialSideQuestion,
				Isolated:            opts.Isolated,
				BranchedFromPreview: branchedFromPreview,
				BranchedDuringTurn:  branchedDuringTurn,
				InitialChatSettings: initialChatSettings,
			})
			if summary := strings.TrimSpace(opts.InitialSummary); summary != "" && sessRecorder != nil {
				if err := sessRecorder.SetSummary(summary); err != nil {
					slog.Warn("session: failed to record initial summary", "err", err)
				}
			}
		}
	}

	boundary, snapMgr := ResolveBoundaryAndSnapshotsWithWorkspace(settings, root, workspaceKey, sessID, host)

	if opts.ReadOnly != nil && *opts.ReadOnly {
		ro := true
		initialReadOnly = &ro
	} else if initialReadOnly == nil {
		ro := config.ResolveReadOnly(settings, false)
		if ro {
			initialReadOnly = &ro
		}
	}
	if sessRecorder != nil && initialReadOnly != nil {
		_ = sessRecorder.SetReadOnly(*initialReadOnly)
	}

	var livenessDir string
	if tmpDir, tmpErr := storage.ProjectTmpDir(workspaceKey); tmpErr == nil {
		livenessDir = tmpDir
		livenessRelease = session.Acquire(tmpDir, session.LivenessInfo{SessionID: sessID})
	}

	if opts.LogVerbose {
		verboseLog, err = OpenVerboseChatLog(sessID)
		if err != nil {
			slog.Warn("verbose chat logging disabled", "error", err)
			verboseLog = nil
		}
	}

	globalHome, _ := storage.EnsureGlobalHome()
	plansDir := plansCfg.Dir
	var clientEnv []string
	if !isLocalDefaultHost {
		clientEnv = os.Environ()
	}
	hooksReg := hooks.NewRegistryWithOptions(hooks.RegistryOptions{
		GlobalHome:   globalHome,
		ProjectRoot:  root,
		WorkspaceKey: workspaceKey,
		PlansDir:     plansDir,
		Env:          hostEnv,
		ClientEnv:    clientEnv,
		HostExec:     agent.NewHostHookExec(host),
	})
	var globalHooks, projectHooks *config.HooksConfig
	if !opts.Isolated && docs.Global != nil {
		globalHooks = docs.Global.GetHooks()
	}
	if docs.Project != nil {
		projectHooks = docs.Project.GetHooks()
	}
	hooksReg.LoadConfig(globalHooks, projectHooks)

	approvalMode := opts.ApprovalMode
	if (approvalMode == "" || approvalMode == agent.ApprovalDefault) && initialYolo != nil && *initialYolo {
		approvalMode = agent.ApprovalYolo
	}
	if sessRecorder != nil && resumedRecord == nil && approvalMode == agent.ApprovalYolo {
		if err := sessRecorder.SetYolo(true); err != nil {
			slog.Warn("session: failed to record initial yolo state", "err", err)
		}
	}

	runnerInteractive := opts.Interactive && !opts.AutoDenyConfirmations
	initialUserTurns := 0
	if resumedRecord != nil {
		initialUserTurns = agent.CountRecordUserTurns(resumedRecord.Messages)
	}
	runnerCfg := agent.RunnerConfig{
		Runtime:               runtime,
		Generator:             gen,
		Model:                 model,
		WorkDir:               root,
		ProjectDirName:        projectDir,
		PlansConfig:           plansCfg,
		SkillReadRoots:        skillReadRoots,
		Host:                  host,
		Interactive:           runnerInteractive,
		ApprovalMode:          approvalMode,
		SessionRecorder:       sessRecorder,
		InitialHistory:        initialHistory,
		InitialUserTurns:      initialUserTurns,
		InitialSessionGrants:  initialGrants,
		InitialGoal:           initialGoal,
		InitialGrill:          initialGrill,
		InitialConstraints:    initialConstraints,
		InitialReadOnly:       initialReadOnly,
		InitialChatSettings:   initialChatSettings,
		InitialScratchpad:     initialScratchpad,
		Settings:              effectiveSettings,
		InitialMode:           initialMode,
		ModelPinned:           modelPinned,
		ProviderDefaultModel:  providerDefaultModel,
		ProjectBoundary:       boundary,
		Snapshotter:           snapMgr,
		AllowFix:              allowFix,
		LivenessRelease:       livenessRelease,
		LivenessDir:           livenessDir,
		LivenessKey:           sessID,
		HooksRegistry:         hooksReg,
		SpillDir:              spillDir,
		ScriptToolEnabled:     config.ScriptToolEnabled(settings, nil),
		SideQuestion:          initialSideQuestion,
		AutoDenyConfirmations: opts.AutoDenyConfirmations,
		Isolated:              opts.Isolated,
		TeamController:        opts.TeamController,
	}
	if verboseLog != nil {
		runnerCfg.VerboseLog = verboseLog
	}
	runner, err := newRunner(runnerCfg)
	if err != nil {
		cleanupPartial()
		return nil, err
	}

	runner.SetContextManager(agent.NewContextManager(effectiveSettings, gen,
		runner.Model,
		runner.CompressionModel,
		runner.ActiveProviderID,
		func() string { return runner.InteractionMode().String() },
		sessID,
		runner.RecordUsage,
		runner.OnWillCompress))
	if resumedRecord != nil {
		runner.SeedCalibrationFromRecord(resumedRecord)
	}
	if reg := runtime.Registry(); reg != nil {
		runner.SetRegistry(reg)
	}
	if genErr != nil {
		runner.SetGeneratorError(genErr)
	}

	startSource := "startup"
	if opts.Resume != "" {
		startSource = "resume"
	}

	var warmupFn func(context.Context)
	if opts.DeferWarmup {
		var warmupOnce sync.Once
		warmupFn = func(wctx context.Context) {
			warmupOnce.Do(func() {
				if reg, wErr := runtime.WarmMCP(wctx); wErr == nil && reg != nil && wctx.Err() == nil {
					runner.SetRegistry(reg)
				}
				if wctx.Err() == nil {
					_, _ = runner.FireHookEvent(wctx, hooks.EventSessionStart, startSource, func(inp *hooks.HookInput) {
						inp.SessionStartSource = startSource
					}, nil)
				}
			})
		}
	} else {
		_, _ = runner.FireHookEvent(ctx, hooks.EventSessionStart, startSource, func(inp *hooks.HookInput) {
			inp.SessionStartSource = startSource
		}, nil)
	}

	return &Session{
		Runner:              runner,
		Docs:                docs,
		Runtime:             runtime,
		SessionID:           sessID,
		BaseProviderID:      baseProviderID,
		Root:                runner.WorkDir(),
		Workspace:           storage.Workspace{HostID: wsIdent.HostID, Root: runner.WorkDir()},
		SideQuestion:        initialSideQuestion,
		ParentSessionID:     parentSessionID,
		BranchedFromPreview: branchedFromPreview,
		BranchedDuringTurn:  branchedDuringTurn,
		Warmup:              warmupFn,
		SettingsOverlay:     settingsOverlay,
		recorder:            sessRecorder,
		snapMgr:             snapMgr,
		docsRelease:         docsRelease,
		onClose:             opts.OnClose,
	}, nil
}

// StartupNeedsOnboarding reports whether interactive onboarding is required
// against the runner's effective startup provider (accounting for CLI
// --model <provider>/<model> and mode-provider overrides).
func StartupNeedsOnboarding(ctx context.Context, docs *config.Documents, runner *agent.Runner) bool {
	var effective *config.Settings
	if docs != nil {
		effective = docs.Merged()
	}
	if runner != nil {
		if activeID := config.NormalizeProviderID(runner.ActiveProviderID()); activeID != "" {
			effective = provider.WithActiveProvider(effective, activeID)
		}
	}
	return agent.NeedsProviderSetup(ctx, effective)
}

// StartupRuntimeProviderID returns activeID when the live startup provider
// differs from either baseProviderID or the persisted active provider in docs,
// so App.effectiveSettings() keeps routing to the CLI/mode-selected provider.
func StartupRuntimeProviderID(docs *config.Documents, activeID, baseProviderID string) string {
	activeID = config.NormalizeProviderID(activeID)
	if activeID == "" {
		return ""
	}
	persistedActive := ""
	if docs != nil && docs.Merged() != nil {
		persistedActive = config.NormalizeProviderID(docs.Merged().ActiveProvider())
	}
	if activeID != config.NormalizeProviderID(baseProviderID) || activeID != persistedActive {
		return activeID
	}
	return ""
}

// ResolveCLIModelOverride parses a --model / -m value into a canonical provider
// id and model name, supporting <provider>/<model> qualification while keeping
// slash-bearing OpenRouter model ids intact on the active provider.
func ResolveCLIModelOverride(settings *config.Settings, baseProviderID, raw string) (providerID, model string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return baseProviderID, ""
	}
	prefix, rest, hasSlash := strings.Cut(raw, "/")
	if !hasSlash || prefix == "" || rest == "" {
		return baseProviderID, raw
	}

	pairs := provider.AllActiveModels(settings)
	baseNorm := config.NormalizeProviderID(baseProviderID)
	for _, p := range pairs {
		if config.NormalizeProviderID(p.ProviderID) == baseNorm && p.Model == raw {
			return baseNorm, raw
		}
	}
	for _, p := range pairs {
		if (p.DisplayID == prefix || p.ProviderID == prefix) && p.Model == rest {
			return config.NormalizeProviderID(p.ProviderID), p.Model
		}
	}
	if baseNorm != "openrouter" {
		if _, ok := config.LookupBuiltInProvider(prefix); ok {
			return config.NormalizeProviderID(prefix), rest
		}
		normPrefix := config.NormalizeProviderID(prefix)
		if settings != nil && settings.Providers != nil {
			if _, ok := settings.Providers.Custom[normPrefix]; ok {
				return normPrefix, rest
			}
		}
	}
	return baseNorm, raw
}

// ResolveBoundaryAndSnapshots reads the project-boundary and snapshot policy
// from merged settings and constructs the per-session snapshot manager.
func ResolveBoundaryAndSnapshots(merged *config.Settings, projectRoot, sessID string) (bool, *snapshot.Manager) {
	return ResolveBoundaryAndSnapshotsWithHost(merged, projectRoot, sessID, nil)
}

// ResolveBoundaryAndSnapshotsWithHost is ResolveBoundaryAndSnapshots backed by
// host for workspace file operations.
func ResolveBoundaryAndSnapshotsWithHost(merged *config.Settings, projectRoot, sessID string, host tools.Host) (bool, *snapshot.Manager) {
	return ResolveBoundaryAndSnapshotsWithWorkspace(merged, projectRoot, "", sessID, host)
}

// ResolveBoundaryAndSnapshotsWithWorkspace resolves boundary enforcement and
// initializes snapshot tracking using workspaceKey for client-side storage when
// non-empty and host for workspace file reads/restores.
func ResolveBoundaryAndSnapshotsWithWorkspace(merged *config.Settings, projectRoot, workspaceKey, sessID string, host tools.Host) (bool, *snapshot.Manager) {
	boundary := config.ProjectBoundaryEnforced(merged, nil)
	if projectRoot == "" || !config.SnapshotsEnabled(merged, nil) {
		return boundary, nil
	}
	mgr, err := snapshot.NewManager(projectRoot, sessID, snapshot.Options{
		MaxFileBytes: config.SnapshotMaxFileBytes(merged, nil),
		FileSystem:   host,
		WorkspaceKey: workspaceKey,
	})
	if err != nil {
		slog.Warn("file snapshots disabled", "error", err)
		return boundary, nil
	}
	return boundary, mgr
}

// ResolveSymbolsFlags returns the find_symbol registration and gopls-hint flags
// from merged settings.
func ResolveSymbolsFlags(merged *config.Settings) (enabled, preferGopls bool) {
	return config.SymbolsEnabled(merged, nil), config.SymbolsPreferGopls(merged, nil)
}

// newSessionSettingsOverlay snapshots isolated and subagent overrides by value
// and returns an immutable overlay function (or nil when no override is active).
func newSessionSettingsOverlay(isolated bool, sub *SubagentsOverride) func(*config.Settings) *config.Settings {
	if !isolated && (sub == nil || (sub.Research == nil && sub.Coding == nil && sub.Reviewer == nil)) {
		return nil
	}
	var frozen *SubagentsOverride
	if sub != nil {
		cp := SubagentsOverride{}
		if sub.Research != nil {
			cp.Research = new(*sub.Research)
		}
		if sub.Coding != nil {
			cp.Coding = new(*sub.Coding)
		}
		if sub.Reviewer != nil {
			cp.Reviewer = new(*sub.Reviewer)
		}
		frozen = &cp
	}
	return func(base *config.Settings) *config.Settings {
		return applySessionSettingsOverrides(base, isolated, frozen)
	}
}

// applySessionSettingsOverrides clones only the touched Sagittarius settings
// structs in memory so per-invocation --isolated / --subagents flags never
// mutate shared GlobalStore/ProjectStore documents or touch settings.json.
func applySessionSettingsOverrides(base *config.Settings, isolated bool, sub *SubagentsOverride) *config.Settings {
	if !isolated && sub == nil {
		return base
	}
	var cloned config.Settings
	if base != nil {
		cloned = *base
	}
	var sag config.SagittariusSettings
	if cloned.Sagittarius != nil {
		sag = *cloned.Sagittarius
	}
	cloned.Sagittarius = &sag

	if isolated {
		var sess config.SagittariusSessionsConfig
		if sag.Sessions != nil {
			sess = *sag.Sessions
		}
		sess.AutoTitle = new(string(config.AutoTitleOff))
		sag.Sessions = &sess

		var upd config.SagittariusUpdateConfig
		if sag.Update != nil {
			upd = *sag.Update
		}
		upd.AutoCheck = new(false)
		sag.Update = &upd
	}

	if sub != nil {
		var sa config.SagittariusSubagents
		if sag.Subagents != nil {
			sa = *sag.Subagents
		}
		if sub.Research != nil {
			var r config.SagittariusSubagentClass
			if sa.Research != nil {
				r = *sa.Research
			}
			r.Enabled = new(*sub.Research)
			sa.Research = &r
		}
		if sub.Coding != nil {
			var c config.SagittariusSubagentClass
			if sa.Coding != nil {
				c = *sa.Coding
			}
			c.Enabled = new(*sub.Coding)
			sa.Coding = &c
		}
		if sub.Reviewer != nil {
			var rev config.SagittariusSubagentClass
			if sa.Reviewer != nil {
				rev = *sa.Reviewer
			}
			rev.Enabled = new(*sub.Reviewer)
			sa.Reviewer = &rev
		}
		sag.Subagents = &sa
	}

	return &cloned
}

// ResolveWebFlags returns the google_web_search and web_fetch registration
// flags from merged settings.
func ResolveWebFlags(_ context.Context, merged *config.Settings) (searchEnabled, fetchEnabled bool) {
	return config.WebSearchEnabled(merged, nil), config.WebFetchEnabled(merged, nil)
}

// OpenVerboseChatLog opens (creating if needed) the --log-verbose transcript
// file for sessionID under ~/.sagittarius/logs/, appending across resumes.
func OpenVerboseChatLog(sessionID string) (*os.File, error) {
	dir, err := storage.EnsureGlobalHome()
	if err != nil {
		return nil, fmt.Errorf("resolve sagittarius home: %w", err)
	}
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create logs dir: %w", err)
	}
	name := strings.TrimSpace(sessionID)
	if name == "" {
		name = time.Now().Format("20060102-150405")
	}
	path := filepath.Join(logsDir, fmt.Sprintf("chat-verbose-%s.log", name))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	_, _ = fmt.Fprintf(f, "\n########## sagittarius --log-verbose started %s (session %s) ##########\n",
		time.Now().Format(time.RFC3339), sessionID)
	return f, nil
}

// buildSkillReadRoots returns read-only skill resource roots permitted for
// read_file, list_directory, and grep_search. Isolated clean-room sessions
// omit user-global skill roots so benchmark runs stay hermetic.
func buildSkillReadRoots(isolated, isRemote bool, hostInfo tools.HostInfo, host tools.Host) []tools.SkillReadRoot {
	var roots []tools.SkillReadRoot
	if !isolated {
		if sagDir, err := config.ResolveSagittariusDir(); err == nil && strings.TrimSpace(sagDir) != "" {
			roots = append(roots, tools.SkillReadRoot{
				Dir:              filepath.Join(sagDir, "skills"),
				Host:             tools.LocalHost{},
				RequireSkillFile: true,
			})
		}
		if home, err := config.ResolveHome(); err == nil && strings.TrimSpace(home) != "" {
			roots = append(roots, tools.SkillReadRoot{
				Dir:              filepath.Join(home, ".agents", "skills"),
				Host:             tools.LocalHost{},
				RequireSkillFile: true,
			})
		}
	}
	if isRemote && host != nil {
		if g := strings.TrimSpace(hostInfo.GlobalDir); g != "" {
			roots = append(roots, tools.SkillReadRoot{
				Dir:              path.Join(g, "cache", "skills"),
				Host:             host,
				RequireSkillFile: false,
			})
		} else if h := strings.TrimSpace(hostInfo.Home); h != "" {
			roots = append(roots, tools.SkillReadRoot{
				Dir:              path.Join(h, config.SagittariusDir, "cache", "skills"),
				Host:             host,
				RequireSkillFile: false,
			})
		}
		if tmp := strings.TrimSpace(hostInfo.TempDir); tmp != "" {
			roots = append(roots, tools.SkillReadRoot{
				Dir:              path.Join(tmp, "skills-cache"),
				Host:             host,
				RequireSkillFile: false,
			})
		}
	}
	return roots
}
