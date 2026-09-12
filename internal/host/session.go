package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/version"
)

// Options configures Open.
type Options struct {
	// Root is the workspace directory. Empty disables project-scoped recording.
	Root string
	// Interactive allows onboarding when no provider is configured.
	Interactive bool
	// ModelOverride pins the model for this session.
	ModelOverride string
	// Resume is a session id, index, or "latest". Empty starts a new session.
	Resume string
	// ApprovalMode is the tool-approval policy.
	ApprovalMode agent.ApprovalMode
	// ModeOverride selects an interaction mode. Nil falls back to settings.
	ModeOverride *modes.Mode
	// LogVerbose writes the --log-verbose transcript.
	LogVerbose bool
	// ReadOnly, when non-nil, forces the durable read-only posture.
	ReadOnly *bool
	// SessionID pins the session id (SAGITTARIUS_SESSION_ID / serve). Empty
	// uses PersistentSessionID.
	SessionID string
}

// Session is one constructed runner plus its supporting objects.
type Session struct {
	Runner         *agent.Runner
	Docs           *config.Documents
	Runtime        *agent.Runtime
	SessionID      string
	BaseProviderID string
	Root           string
}

// Close releases the runner and runtime.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	var first error
	if s.Runner != nil {
		if err := s.Runner.Close(); err != nil && first == nil {
			first = err
		}
	}
	if s.Runtime != nil {
		if err := s.Runtime.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Open constructs a session bound to opts.Root. Root is never inferred from cwd.
func Open(ctx context.Context, opts Options) (*Session, error) {
	root := strings.TrimSpace(opts.Root)
	docs, err := config.LoadDocuments(root)
	if err != nil {
		return nil, err
	}
	if provider.PruneModeOverrides(docs.Global) {
		_ = docs.Save(config.ScopeGlobal)
	}
	if docs.Project != nil {
		if provider.PruneModeOverrides(docs.Project) {
			_ = docs.Save(config.ScopeProject)
		}
	}

	settings := docs.Merged()
	needsSetup := opts.Interactive && agent.NeedsProviderSetup(ctx, settings)

	initialMode := modes.DefaultFromSettings(settings)
	if opts.ModeOverride != nil {
		initialMode = *opts.ModeOverride
	}
	baseProviderID := config.NormalizeProviderID(settings.ActiveProvider())
	if !needsSetup {
		if modeProvider, _ := modes.ResolveModeOverride(initialMode, settings.Sagittarius); modeProvider != "" {
			modeProvider = config.NormalizeProviderID(modeProvider)
			if modeProvider != baseProviderID {
				_ = provider.SetActiveProvider(settings, modeProvider)
			}
		}
	}

	var endpoint provider.EndpointConfig
	if !needsSetup {
		endpoint, err = provider.ResolveEndpointConfig(settings)
		if err != nil {
			return nil, err
		}
	}

	model := agent.PlaceholderModel()
	if !needsSetup {
		model = endpoint.Model
	}
	modelPinned := opts.ModelOverride != ""
	if opts.ModelOverride != "" {
		model = opts.ModelOverride
	}

	gen, genErr := provider.NewContentGenerator(ctx, settings)
	if genErr != nil {
		if !needsSetup && (!opts.Interactive || !errors.Is(genErr, credentials.ErrAPIKeyMissing)) {
			return nil, genErr
		}
	}

	sessID := strings.TrimSpace(opts.SessionID)
	if sessID == "" {
		sessID = PersistentSessionID()
	}

	allowFix := config.VerifyAllowFix(settings, nil)
	spillDir := ""
	if root != "" {
		if tmpDir, tmpErr := storage.ProjectTmpDir(root); tmpErr == nil {
			spillDir = filepath.Join(tmpDir, "spill")
		}
	}

	runtime, err := agent.NewRuntime(ctx, agent.RuntimeConfig{
		Settings:                 settings,
		WorkDir:                  root,
		ClientName:               "sagittarius",
		ClientVersion:            version.String(),
		Trusted:                  true,
		AllowFix:                 allowFix,
		EditEnabled:              config.EditEnabled(settings, nil),
		ResearchSubagentsEnabled: config.ResearchSubagentsEnabled(settings, nil),
		CodingSubagentsEnabled:   config.CodingSubagentsEnabled(settings, nil),
		PruneToolSchemas:         config.PruneToolSchemasEnabled(settings, nil),
		SymbolsEnabled:           config.SymbolsEnabled(settings, nil),
		SymbolsPreferGopls:       config.SymbolsPreferGopls(settings, nil),
		WebSearchEnabled:         config.WebSearchEnabled(settings, nil),
		WebFetchEnabled:          config.WebFetchEnabled(settings, nil),
		SpillDir:                 spillDir,
		ScriptToolEnabled:        config.ScriptToolEnabled(settings, nil),
		ScratchpadEnabled:        config.ScratchpadEnabled(settings, nil),
	})
	if err != nil {
		return nil, err
	}

	var sessRecorder *session.Recorder
	var initialHistory []provider.Message
	var initialGrants []string
	var initialGoal *goal.Snapshot
	var initialGrill *grill.Snapshot
	var initialConstraints []string
	var initialReadOnly *bool
	var initialScratchpad string

	if root == "" {
		if opts.Resume != "" {
			_ = runtime.Close()
			return nil, fmt.Errorf("resume session: workspace root is required")
		}
		slog.Warn("session recording disabled: empty workspace root")
	} else if opts.Resume != "" {
		chatsDir, cdErr := session.ChatsDir(root)
		if cdErr != nil {
			_ = runtime.Close()
			return nil, fmt.Errorf("resume session: %w", cdErr)
		}
		sel := session.NewSelector(chatsDir, sessID)
		result, selErr := sel.ResolveSession(opts.Resume)
		if selErr != nil {
			_ = runtime.Close()
			return nil, fmt.Errorf("resume session: %w", selErr)
		}
		if id := strings.TrimSpace(result.Record.SessionID); id != "" {
			sessID = id
		}
		slog.Info("resuming session", "info", result.DisplayInfo)
		initialHistory = session.ConvertToProviderHistory(result.Record)
		initialGrants = result.Record.SessionGrants
		initialGoal = result.Record.Goal
		initialGrill = result.Record.Grill
		initialConstraints = result.Record.Constraints
		initialReadOnly = result.Record.ReadOnly
		initialScratchpad = result.Record.Scratchpad
		mgr, mgrErr := session.NewManagerForResume(root, sessID, result)
		if mgrErr != nil {
			slog.Warn("session recording disabled: cannot open recorder for resumed session", "err", mgrErr)
		} else {
			sessRecorder = mgr.Recorder()
		}
	} else {
		hash := session.ProjectHash(root)
		chatsDir, cdErr := session.ChatsDir(root)
		if cdErr != nil {
			slog.Warn("session recording disabled: cannot resolve chats dir", "err", cdErr)
		} else {
			sessRecorder = session.NewRecorder(chatsDir, sessID, hash, "main")
		}
	}

	boundary, snapMgr := resolveBoundaryAndSnapshots(settings, root, sessID)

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

	var livenessRelease func()
	if root != "" {
		if tmpDir, err := storage.ProjectTmpDir(root); err == nil {
			livenessRelease = session.Acquire(tmpDir, session.LivenessInfo{SessionID: sessID})
		}
	}

	var verboseLog *os.File
	if opts.LogVerbose {
		verboseLog, err = openVerboseChatLog(sessID)
		if err != nil {
			slog.Warn("verbose chat logging disabled", "error", err)
			verboseLog = nil
		}
	}

	globalHome, _ := storage.EnsureGlobalHome()
	plansDir := filepath.Join(root, "docs", "plans")
	hooksReg := hooks.NewRegistry(globalHome, root, plansDir)
	var globalHooks, projectHooks *config.HooksConfig
	if docs.Global != nil {
		globalHooks = docs.Global.GetHooks()
	}
	if docs.Project != nil {
		projectHooks = docs.Project.GetHooks()
	}
	hooksReg.LoadConfig(globalHooks, projectHooks)

	runnerCfg := agent.RunnerConfig{
		Runtime:              runtime,
		Generator:            gen,
		Model:                model,
		WorkDir:              root,
		Interactive:          opts.Interactive,
		ApprovalMode:         opts.ApprovalMode,
		SessionRecorder:      sessRecorder,
		InitialHistory:       initialHistory,
		InitialSessionGrants: initialGrants,
		InitialGoal:          initialGoal,
		InitialGrill:         initialGrill,
		InitialConstraints:   initialConstraints,
		InitialReadOnly:      initialReadOnly,
		InitialScratchpad:    initialScratchpad,
		Settings:             settings,
		InitialMode:          initialMode,
		ModelPinned:          modelPinned,
		ProjectBoundary:      boundary,
		Snapshotter:          snapMgr,
		AllowFix:             allowFix,
		LivenessRelease:      livenessRelease,
		HooksRegistry:        hooksReg,
		SpillDir:             spillDir,
		ScriptToolEnabled:    config.ScriptToolEnabled(settings, nil),
	}
	if verboseLog != nil {
		runnerCfg.VerboseLog = verboseLog
	}
	runner, err := agent.NewRunner(runnerCfg)
	if err != nil {
		if verboseLog != nil {
			_ = verboseLog.Close()
		}
		_ = runtime.Close()
		return nil, err
	}
	runner.SetContextManager(agent.NewContextManager(settings, gen,
		runner.CompressionModel,
		runner.ActiveProviderID,
		func() string { return runner.InteractionMode().String() },
		sessID,
		runner.RecordUsage,
		runner.OnWillCompress))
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
	_, _ = runner.FireHookEvent(ctx, hooks.EventSessionStart, startSource, func(inp *hooks.HookInput) {
		inp.SessionStartSource = startSource
	}, nil)

	return &Session{
		Runner:         runner,
		Docs:           docs,
		Runtime:        runtime,
		SessionID:      sessID,
		BaseProviderID: baseProviderID,
		Root:           root,
	}, nil
}

func resolveBoundaryAndSnapshots(merged *config.Settings, projectRoot, sessID string) (bool, *snapshot.Manager) {
	boundary := config.ProjectBoundaryEnforced(merged, nil)
	if projectRoot == "" || !config.SnapshotsEnabled(merged, nil) {
		return boundary, nil
	}
	mgr, err := snapshot.NewManager(projectRoot, sessID, snapshot.Options{
		MaxFileBytes: config.SnapshotMaxFileBytes(merged, nil),
	})
	if err != nil {
		slog.Warn("file snapshots disabled", "error", err)
		return boundary, nil
	}
	return boundary, mgr
}

func openVerboseChatLog(sessionID string) (*os.File, error) {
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

// PersistentSessionID returns SAGITTARIUS_SESSION_ID or a per-process id.
func PersistentSessionID() string {
	if id := strings.TrimSpace(os.Getenv("SAGITTARIUS_SESSION_ID")); id != "" {
		return id
	}
	return fmt.Sprintf("sagittarius-%d", os.Getpid())
}
