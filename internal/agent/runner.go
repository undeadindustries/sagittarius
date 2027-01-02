package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/atmention"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/prompt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// errProviderUnavailable is surfaced when a turn runs without a usable provider
// (e.g. interactive startup with a missing API key). The user can recover with
// /auth or /provider use before the next request.
var errProviderUnavailable = errors.New("no provider configured: run /auth to set an API key or /provider use <id> to switch")

// State is the runner lifecycle phase for one user turn.
type State int

const (
	StateIdle State = iota
	StateStreaming
	StateAwaitingTools
	StateDone
)

// RunnerConfig configures a multi-turn agent loop backed by a ContentGenerator.
type RunnerConfig struct {
	Runtime   *Runtime
	Generator provider.ContentGenerator
	Model     string
	WorkDir   string
	// ProjectDirName overrides the workspace-local metadata directory name
	// (defaults to config.SagittariusDir or Runtime's workspace dir when blank).
	ProjectDirName string
	Host           tools.Host
	ApprovalMode   ApprovalMode
	// Interactive enables TUI confirmation prompts; headless mode sets false.
	Interactive bool
	// ContextManager applies local-context defenses pre-turn and post-tool. Nil
	// (non-openai-chat providers) makes context management a pure pass-through.
	ContextManager *contextmgmt.Manager
	// SessionRecorder enables session persistence. Nil disables recording.
	SessionRecorder *session.Recorder
	// InitialHistory pre-populates the conversation from a resumed session.
	InitialHistory []provider.Message
	// InitialUserTurns seeds the canonical 1-based user turn count from the
	// full uncompacted session record so snapshot turn ordinals stay aligned
	// with transcript anchors even when InitialHistory was compacted.
	InitialUserTurns int
	// InitialSessionGrants pre-populates tools already approved for the session.
	InitialSessionGrants []string
	// Settings enables interaction-mode model routing. Nil disables mode overrides.
	Settings *config.Settings
	// ProjectBoundary blocks out-of-project file mutations (file writes and a
	// shell heuristic) when true. Default false (backward compatible).
	ProjectBoundary bool
	// Snapshotter records write_file mutations for /diff and /undo. Nil disables
	// snapshotting.
	Snapshotter *snapshot.Manager
	// InitialMode seeds the session interaction mode. The zero value
	// (modes.ModeAgent) is authoritative, not "unset": callers that want the
	// settings default must resolve it via modes.DefaultFromSettings and pass
	// the result (cmd/sagittarius does this). This keeps an explicit ModeAgent
	// from being silently overridden by sagittarius.defaultMode.
	InitialMode modes.Mode
	// ModelPinned skips mode-based routing when true (CLI -m override).
	ModelPinned bool
	// ProviderDefaultModel records the active provider's configured default
	// model separately from Model when ModelPinned overrides the startup model,
	// so unpinning later falls back to the real provider default instead of the
	// one-shot CLI flag. Empty defaults to Model.
	ProviderDefaultModel string
	// AllowFix permits run_project_checks to run mutating formatters (fix=true).
	// Resolved from sagittarius.verify.allowFix; default false. Only seeds the
	// placeholder registry built by NewRunner — the live value is a
	// Catalog.builtinToggles field re-resolved by RefreshBuiltinToggles on
	// every settings change (see internal/agent/catalog.go), so a /settings
	// edit takes effect on the next registry rebuild without a restart.
	AllowFix bool
	// The remaining sagittarius.verify.* behaviors (suggestAfterWrite,
	// autoCheckAfterWrite, autoCheckModuleWide, autoCheckTimeoutSeconds,
	// repoLocalTools, editLoopThreshold) are read directly from the live
	// settings snapshot at use time (see the verify* helpers in postwrite.go)
	// rather than cached here, so /settings changes apply on the very next
	// turn with no RunnerConfig field or restart required.
	// InitialGoal pre-populates the active session goal from a resumed session.
	InitialGoal *goal.Snapshot
	// InitialGrill pre-populates the active grill-me session from a resumed session.
	InitialGrill *grill.Snapshot
	// InitialConstraints pre-populates standing session constraints (see
	// constraints.go) from a resumed session, so a "do not touch X yet" limit
	// set before --resume survives across the restart.
	InitialConstraints []string
	// InitialScratchpad pre-populates the model's working-memory note (see
	// scratchpad.go) from a resumed session, so a note written before --resume
	// is still in the system prompt on the first turn after it.
	InitialScratchpad string
	// InitialReadOnly seeds the standing session read-only posture.
	InitialReadOnly *bool
	// InitialChatSettings seeds per-chat model, reasoning/tuning, Orchestrator,
	// mode, and subagent overrides restored from a resumed or forked session.
	InitialChatSettings *config.Settings
	// ExtraTools are registered into the runner's registry alongside the
	// built-ins — used by newSubagent to give a child the shared runtime's
	// MCP tools and activate_skill. Nil for the main agent (its catalog
	// registry already carries them).
	ExtraTools []tools.Tool
	// VerboseLog, when non-nil, receives a full timestamped transcript of every
	// request sent to the provider and every response/tool result received
	// (see --log-verbose). It is opt-in and independent of debug logging; the
	// Runner takes ownership and closes it from Close().
	VerboseLog io.WriteCloser
	// LivenessRelease releases the session liveness lock acquired at startup.
	// It runs in Close() so a normal shutdown drops the lock; a crash or SIGHUP
	// lets the kernel release it instead, which is exactly the unclean-exit
	// signal the resume banner relies on. Nil-safe. Best-effort and idempotent.
	LivenessRelease func()
	// LivenessDir is the directory holding the per-session liveness locks
	// (storage.ProjectTmpDir) and LivenessKey is the session id LivenessRelease
	// holds. Together they let SwitchSession move the lock to another session.
	// An empty LivenessDir disables switching, because liveness cannot be proven.
	LivenessDir string
	LivenessKey string
	// HooksRegistry holds the lifecycle hooks registry.
	HooksRegistry *hooks.Registry
	// SpillDir is where truncated tool outputs are written. Empty disables
	// spill-file creation (outputs are still head/tail truncated).
	SpillDir string
	// WriteLease, when set, bounds every file mutation this runner performs to
	// the declared paths. Only coding subagents carry one.
	WriteLease *tools.WriteLease
	// AgentID labels this runner in the shared file-state registry. Empty means
	// the parent agent.
	AgentID string
	// SubagentCharter is appended to the system prompt, telling a child what
	// class it is running as and what it may touch. Empty for the parent.
	SubagentCharter string
	// Environment is the session-start snapshot for the prompt's
	// ## Environment section. Nil captures one on first prompt build; a
	// subagent receives its parent's so it neither re-runs git nor diverges.
	Environment *prompt.Environment
	// FileState is the registry coordinating concurrent file access across an
	// agent tree. Empty falls back to the Runtime's, then to a fresh one.
	FileState *tools.FileStateRegistry
	// SubagentGenerator builds a child's content generator. Empty uses the
	// real provider constructor; it is injectable so a full multi-subagent
	// pipeline can be driven without provider credentials.
	SubagentGenerator SubagentGeneratorFunc
	// ScriptToolEnabled seeds the placeholder registry built by NewRunner.
	// The live catalog toggle is authoritative after the first rebuild.
	ScriptToolEnabled bool
	// SystemPromptOverride, when non-empty, replaces the personality+memory
	// base prompt (and skips the mode suffix). Used by the goal evaluator so
	// the judge gets its own stance instead of the ask-mode worker persona.
	SystemPromptOverride string
	// ReasoningEffortOverride, when non-empty, overrides the resolved
	// reasoning effort level for every turn on this runner without mutating
	// shared settings (used for per-subagent-slot reasoningEffort overrides).
	ReasoningEffortOverride string
	// MaxToolRoundsOverride, when non-nil, replaces the global max-tool-rounds
	// setting for this runner only.
	MaxToolRoundsOverride *int
	// RoundCapWrapUpPrompt, when non-empty, triggers a single non-executing
	// synthesis turn right before OutcomeMaxRounds when a tool-using turn hits
	// its round cap, preserving partial findings/progress without invalidating
	// the prompt cache.
	RoundCapWrapUpPrompt string
	// OmitSessionTools skips goal/grill/task/save_memory registration. The
	// goal evaluator must not mutate goal state or spawn children.
	OmitSessionTools bool
	// ToolsDisabled omits client-side tool declarations from outbound requests
	// and replaces tool-calling instructions in the system prompt and mode
	// suffixes with advisory guidance. Defaults to false (tools enabled).
	ToolsDisabled bool
	// SideQuestion appends prompt.SideQuestionSuffix() to the system prompt so
	// the model answers an isolated /btw side question without mutating state.
	SideQuestion bool
	// AutoDenyConfirmations configures the tool scheduler to allow read-only
	// built-ins, read-only MCP tools, and VerdictReadOnly shell commands without
	// prompting, and immediately deny any other confirmation-requiring tool call.
	AutoDenyConfirmations bool
	// Isolated enables benchmark clean-room mode: skips global/ancestor
	// AGENTS.md, all MEMORY.md files, and save_memory registration, loading only
	// <WorkDir>/AGENTS.md when present.
	Isolated bool
	// TeamController binds the daemon TeamCoordinator when running inside the
	// multi-session daemon. Nil in standalone CLI/TUI sessions.
	TeamController TeamController
	// PlansConfig configures the runner workspace's active plans directory.
	// When Dir is empty and Runtime is set, the runner inherits Runtime's
	// workspace plans configuration.
	PlansConfig tools.PlansConfig
	// SkillReadRoots configures read-only skill resource roots for this runner's
	// workspace. When empty and Runtime is set, inherits from Runtime's workspace.
	SkillReadRoots []tools.SkillReadRoot
}

// Runner orchestrates conversation history and provider streaming for the agent loop.
type Runner struct {
	genMu  sync.RWMutex
	gen    provider.ContentGenerator
	genErr error

	runtime *Runtime
	// modelMu guards model, providerDefaultModel, modelPinned,
	// agentExecOverrideProvider/agentExecOverrideModel, and the system-prompt
	// fields (system, systemBase, memory) that model resolution rewrites together.
	modelMu                   sync.RWMutex
	model                     string
	providerDefaultModel      string
	modelPinned               bool
	agentExecOverrideProvider string
	agentExecOverrideModel    string
	// readOnlyPosture tracks the durable session-wide read-only state. It is
	// the only source of the inspection gate: it is set deliberately, by
	// /readonly on or --read-only, never inferred from what the user said.
	readOnlyPosture bool
	// toolsDisabled omits client-side tool declarations and switches prompt/mode
	// text to advisory-only guidance when the active endpoint disables tools.
	// Guarded by modelMu.
	toolsDisabled bool
	settingsMu    sync.RWMutex
	settings      *config.Settings
	modeState     *modes.State
	// system is the full system instruction sent to the provider:
	// systemBase + mode suffix. systemBase is the personality prompt + memory.
	// memory is the AGENTS.md content alone (re-composed on rebuild). All three
	// (plus systemDirty) are guarded by modelMu (read alongside model in
	// buildGenerateRequest).
	system      string
	systemBase  string
	memory      string
	systemDirty bool
	// customPrompt* cache the text of the selected custom prompt, also under
	// modelMu. The file is read only when the selected name changes or on
	// ReloadSystemInstruction: the system prompt is the provider's cache
	// prefix and must not change mid-task because a file changed on disk.
	// customPromptBody is "" when the load failed; customPromptNotice holds a
	// one-shot fallback warning shown at the start of the next turn.
	customPromptName   string
	customPromptBody   string
	customPromptCached bool
	customPromptNotice string
	// loadCustomPrompt reads a custom prompt by name. Set once at
	// construction; tests replace it to avoid touching the user's home.
	loadCustomPrompt func(name string) (string, error)
	// transientBackoffFn overrides transientFinishBackoff in tests so retry
	// logic runs without multi-second sleeps. Nil uses transientFinishBackoff.
	transientBackoffFn func(attempt int) time.Duration
	// approvalMu guards approval, which Alt+Y swaps at runtime. It may be
	// taken while regMu is held, never the reverse.
	approvalMu sync.RWMutex
	approval   ApprovalMode
	teamMu     sync.RWMutex
	teamCtrl   TeamController
	// pauseMu guards graceful drain-and-park state for Team Lead turns.
	pauseMu         sync.Mutex
	pauseRequested  bool
	pauseNote       string
	pauseDrainHook  func(ctx context.Context, emit func(ui.StreamEvent)) error
	seedWroteInTurn bool
	lastPause       PauseOutcome
	// initialApproval is the approval mode the session started with, so
	// turning yolo off restores autoEdit rather than forcing default.
	initialApproval     ApprovalMode
	interactive         bool
	workDir             string
	workspace           *tools.Workspace
	spillDir            string
	regMu               sync.RWMutex
	registry            *tools.Registry
	scheduler           *tools.Scheduler
	historyMu           sync.RWMutex // guards history + turnStartHistoryIdx + turnCounter + hookTurnIndex
	history             []provider.Message
	turnStartHistoryIdx int
	ctxMgrMu            sync.RWMutex
	ctxMgr              *contextmgmt.Manager
	turnCounter         int
	// hookTurnIndex is the user-turn count reported to hooks as turn_index. It is
	// deliberately separate from turnCounter, which drives the context-management
	// cadence and resets whenever history is replaced: a hook script gating on
	// "every Nth turn" needs a count that survives --resume and /chat resume.
	hookTurnIndex int
	// userTurnCount is the canonical 1-based user turn ordinal aligned with
	// transcript anchors and RewindLastTurns, unaffected by context compaction
	// or harness-origin messages. Guarded by historyMu.
	userTurnCount   int
	state           State
	stateMu         sync.RWMutex
	lastRequest     *provider.GenerateRequest
	lastRequestMu   sync.RWMutex
	sessionRecorder *session.Recorder
	metrics         *sessionMetrics
	prefixDet       prefixDetector
	projectBoundary bool
	isolated        bool
	snap            *snapshot.Manager
	// writeLease is nil for the parent and non-nil for a coding subagent, whose
	// file mutations are confined to the declared paths.
	writeLease *tools.WriteLease
	// agentID labels this runner in the shared file-state registry.
	agentID string
	// fileState coordinates concurrent file access across this runner and its
	// children. The whole agent tree shares one; it normally comes from the
	// Runtime, with a runner-local fallback when there is no Runtime.
	fileState *tools.FileStateRegistry
	// subagentCharter is appended to the system prompt for a subagent, naming
	// the posture it is running under. Empty for the parent.
	subagentCharter string
	// env is the session-start environment snapshot, set at most once under
	// envOnce and never mutated afterwards, so every prompt rebuild renders
	// identical bytes.
	env        *prompt.Environment
	envOnce    sync.Once
	hostOSOnce sync.Once
	cachedOS   string
	// newSubagentGenerator builds a child's generator. Never nil after
	// construction.
	newSubagentGenerator SubagentGeneratorFunc
	// editStatsMu guards editStats and nudgedPaths, the AD-080 repeated-edit
	// loop detector's per-turn state (see postwrite.go). Both maps are reset
	// at the start of every RunTurn.
	editStatsMu sync.Mutex
	editStats   map[string]int
	nudgedPaths map[string]bool
	// repoLocalMu guards repoLocalGrants, the session-lifetime memo of
	// interactive repo-local tool approvals ("allow for this session"),
	// mirroring Scheduler.sessionGrants.
	repoLocalMu     sync.Mutex
	repoLocalGrants map[string]bool
	// subagentAttemptsMu guards subagentAttempts, the per-session count of
	// delegations per task identity backing maxAttempts (see
	// subagent_attempts.go). Reset on /clear and session rotation.
	subagentAttemptsMu sync.Mutex
	subagentAttempts   map[string]int
	goplsHintPending   bool
	// thinkingCutMu guards pendingThinkingCut, the one-shot note describing a
	// round the thinking budget cut short. It is written by runAgentLoop and
	// consumed by buildGenerateRequest on the very next round; a mutex rather
	// than a plain field because /chat debug can build a request concurrently
	// with a turn (AD-131).
	thinkingCutMu      sync.Mutex
	pendingThinkingCut string
	// lastBranch records the git branch most recently written to the session
	// file so recordBranch only appends a $set line on change (a long session
	// can cross branches; sampling every turn without this guard would bloat
	// the JSONL). Empty until the first sample.
	lastBranch string
	// autoTitleMu guards autoTitleDone (fire-once titling) and titleAnnouncement
	// (the passive composer notice shown in prompt mode).
	autoTitleMu       sync.Mutex
	autoTitleDone     bool
	titleAnnouncement string
	// compactMu guards pendingCompact, the previewed MEMORY.md rewrite
	// waiting for /memory compact apply.
	compactMu      sync.Mutex
	pendingCompact *compactProposal
	// loadedMemoryFiles are the AGENTS.md paths that contributed to the system
	// instruction, captured at construction for the welcome banner.
	loadedMemoryFiles []string
	// initialSessionGrants seeds the scheduler.
	initialSessionGrants []string
	// turnActive guards against overlapping RunTurn calls mutating history.
	turnActive atomic.Bool
	// cachedRawOverhead holds the latest unscaled system+tools token estimate so
	// Manager.RequestOverheadFn can read it without rebuilding tool schemas.
	cachedRawOverhead atomic.Int64

	// turnRequest is the raw user text of the in-flight turn, so the batch
	// reviewer can check the children's contract against what the user
	// actually asked for (AD-154). Written once at the top of runAgentLoop and
	// read by the batch finalizer, which runs inside Scheduler.Execute on the
	// same goroutine — no lock, and turnActive already serializes turns.
	turnRequest string

	// subagentCancels holds the cancel functions of in-flight subagent calls,
	// keyed by tool call ID (plus "<id>#review-N" / "<id>#fix-N" for the
	// harness-launched review/fix children), so the TUI can stop one child
	// without canceling its siblings or the turn (AD-154).
	subagentCancelsMu sync.Mutex
	subagentCancels   map[string]context.CancelCauseFunc

	// shellStdins holds the PTYStdin handles of in-flight shell tool calls,
	// keyed by tool call ID, so the TUI can route keystrokes into them.
	shellStdinsMu sync.Mutex
	shellStdins   map[string]*tools.PTYStdin

	goalMu               sync.RWMutex
	activeGoal           *goal.Goal
	goalTurnBoundaryHook func(context.Context)

	chatSettingsMu sync.RWMutex
	chatSettings   *config.Settings

	grillMu     sync.RWMutex
	activeGrill *grill.Session

	// constraintsMu guards constraints, the standing list of user-stated scope
	// limits ("do not touch AGENTS.md yet") that must survive masking and
	// compression, unlike a plain history message. See constraints.go.
	constraintsMu sync.RWMutex
	constraints   []string

	// scratchpadMu guards scratchpad (the model's live working-memory note),
	// scratchpadRendered (the copy currently baked into r.system as of the last
	// rebuild point), and scratchpadClearedNoticePending (armed by /scratchpad
	// clear and consumed on the next user message). See scratchpad.go.
	scratchpadMu                   sync.RWMutex
	scratchpad                     string
	scratchpadRendered             string
	scratchpadClearedNoticePending bool

	// verboseLog is the optional --log-verbose transcript sink; nil-safe (see
	// verboselog.go) so hot-path call sites never need to check for nil.
	verboseLog *verboseLog
	// livenessRelease drops the session liveness lock on Close(); nil when the
	// lock was not acquired (best-effort acquisition) or recording is disabled.
	livenessRelease func()
	// livenessDir and livenessKey identify the held lock. livenessMu guards
	// livenessRelease and livenessKey, which SwitchSession swaps while Close may
	// run from another goroutine.
	livenessDir   string
	livenessKey   string
	livenessMu    sync.Mutex
	hooksRegistry *hooks.Registry
	firstTurnOnce sync.Once
	// hookSkipWarned keys untrusted-hook skip warnings so a denied project
	// hook logs once per session instead of once per event.
	hookSkipWarned sync.Map

	systemPromptOverride      string
	reasoningEffortOverride   string
	maxToolRoundsOverride     *int
	roundCapWrapUpPrompt      string
	evaluatorSelfJudgeWarned  sync.Once
	evaluatorEnterpriseWarned sync.Once

	// sidebarMu guards pendingSidebar and sidebarCancel. It is never held
	// across the child's network call, and it is not historyMu: injecting a
	// user message while wait_until's tool_calls are still unpaired would
	// break AD-052 positional pairing.
	sidebarMu      sync.Mutex
	pendingSidebar []sidebarExchange
	sidebarCancel  context.CancelFunc
	sidebarWg      sync.WaitGroup

	// sideQuestion is guarded by modelMu; when true, applyModeSystemSuffix
	// appends prompt.SideQuestionSuffix().
	sideQuestion          bool
	autoDenyConfirmations bool

	// btwMu guards btwCancel and lastBtwAnswer; never held across child I/O.
	btwMu         sync.Mutex
	btwCancel     context.CancelFunc
	btwWg         sync.WaitGroup
	lastBtwAnswer string
}

// LoadedMemoryFiles returns the AGENTS.md paths that contributed to the system
// instruction (global first, then project files). Used by the UI to show which
// memory files were loaded. Safe for concurrent calls while a turn is running.
func (r *Runner) LoadedMemoryFiles() []string {
	if r == nil {
		return nil
	}
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return slices.Clone(r.loadedMemoryFiles)
}

// Workspace returns the runner's trusted workspace root for path validation.
// Used by the TUI to drive "@path" file-mention autocompletion.
func (r *Runner) Workspace() *tools.Workspace {
	return r.workspace
}

// ProjectDirName returns the active workspace-local metadata directory name
// (such as ".sagittarius" or an override like ".agent").
func (r *Runner) ProjectDirName() string {
	if r == nil || r.workspace == nil {
		return config.SagittariusDir
	}
	return r.workspace.ProjectDirName()
}

// SetProjectDirName updates the runner's workspace-local metadata directory
// name (defaulting to config.SagittariusDir when blank) and keeps the hooks
// registry's $GEMINI_PLANS_DIR in sync when running in fallback mode.
func (r *Runner) SetProjectDirName(name string) {
	if r == nil || r.workspace == nil {
		return
	}
	r.workspace.SetProjectDirName(name)
	if r.hooksRegistry != nil {
		r.hooksRegistry.SetPlansDir(r.workspace.PlansDir())
	}
}

// skillResolver returns the skill manager backing "@skill:name" mentions, or
// nil when no catalog is attached (tests, degraded startup). The nil checks are
// explicit rather than a single return: handing back a nil *skills.Manager
// would box into a non-nil interface and defeat the caller's nil check.
func (r *Runner) skillResolver() atmention.SkillResolver {
	if r.runtime == nil || r.runtime.Catalog == nil {
		return nil
	}
	mgr := r.runtime.Catalog.SkillManager()
	if mgr == nil {
		return nil
	}
	return mgr
}

// SkillNames lists the installed, enabled skill names for "@skill:"
// autocompletion. It returns nil when no catalog is attached.
func (r *Runner) SkillNames() []string {
	if r.runtime == nil || r.runtime.Catalog == nil {
		return nil
	}
	mgr := r.runtime.Catalog.SkillManager()
	if mgr == nil {
		return nil
	}
	defs := mgr.Skills()
	names := make([]string, 0, len(defs))
	for _, d := range defs {
		names = append(names, d.Name)
	}
	return names
}

// skillCount returns how many enabled skills the catalog currently exposes. It
// returns 0 when no catalog is attached.
func (r *Runner) skillCount() int {
	if r.runtime == nil || r.runtime.Catalog == nil {
		return 0
	}
	mgr := r.runtime.Catalog.SkillManager()
	if mgr == nil {
		return 0
	}
	return len(mgr.Skills())
}

// Close releases resources the runner owns directly — currently only the
// optional --log-verbose transcript file. Safe to call on a nil *Runner or
// when verbose logging is disabled. Callers should defer this alongside
// Runtime.Close().
func (r *Runner) Close() error {
	if r == nil {
		return nil
	}
	r.cancelBtw(btwCancelWait)
	// Fire SessionEnd hook synchronously with a bounded 5s timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = r.FireHookEvent(ctx, hooks.EventSessionEnd, "exit", func(inp *hooks.HookInput) {
		inp.SessionEndReason = "exit"
	}, nil)

	// Record a clean exit before tearing anything down. The marker is the only
	// way a later launch can tell a normal shutdown apart from a dropped
	// connection or crash, both of which skip this defer. Best-effort: a
	// failure here is never surfaced, since Close is already unwinding.
	if r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetCleanExit()
	}
	// Drop the liveness lock on a normal shutdown. A crash or SIGHUP skips this
	// and the kernel releases the lock instead — the distinction the resume
	// banner keys off.
	r.releaseLiveness()
	return r.verboseLog.Close()
}

// NewRunner constructs a Runner and discovers project memory for the system prompt.
//
// A nil cfg.Generator is permitted for interactive sessions that start without a
// usable provider (e.g. a missing API key). Such a runner returns a recoverable
// error on each turn until SetGenerator installs a working provider. Pair a nil
// generator with SetGeneratorError to explain the cause to the user.
func NewRunner(cfg RunnerConfig) (*Runner, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("agent runner: model is required")
	}

	workDir := strings.TrimSpace(cfg.WorkDir)
	if workDir == "" {
		return nil, fmt.Errorf("agent runner: work directory is required")
	}

	mode := cfg.ApprovalMode
	if mode == "" {
		mode = ApprovalDefault
	}

	host := cfg.Host
	if host == nil && cfg.Runtime != nil {
		host = cfg.Runtime.Host()
	}
	ws, err := tools.NewWorkspace(workDir, host)
	if err != nil {
		return nil, fmt.Errorf("agent runner: workspace: %w", err)
	}
	projectDir := strings.TrimSpace(cfg.ProjectDirName)
	if projectDir == "" && cfg.Runtime != nil && cfg.Runtime.Catalog != nil && cfg.Runtime.Catalog.Workspace() != nil {
		projectDir = cfg.Runtime.Catalog.Workspace().ProjectDirName()
	}
	if projectDir != "" {
		ws.SetProjectDirName(projectDir)
	}
	if strings.TrimSpace(cfg.PlansConfig.Dir) != "" {
		ws.ApplyPlansConfig(cfg.PlansConfig)
	} else if cfg.Runtime != nil && cfg.Runtime.Catalog != nil && cfg.Runtime.Catalog.Workspace() != nil {
		ws.ApplyPlansConfig(cfg.Runtime.Catalog.Workspace().PlansConfig())
	}
	if len(cfg.SkillReadRoots) > 0 {
		ws.SetSkillReadRoots(cfg.SkillReadRoots)
	} else if cfg.Runtime != nil && cfg.Runtime.Catalog != nil && cfg.Runtime.Catalog.Workspace() != nil {
		ws.SetSkillReadRoots(cfg.Runtime.Catalog.Workspace().SkillReadRoots())
	}

	var memory string
	var memoryFiles []string
	if cfg.Isolated {
		memory, memoryFiles, err = DiscoverIsolatedSystemInstructionAndFilesWithHost(ws.Root(), ws.Host())
	} else {
		memory, memoryFiles, err = DiscoverSystemInstructionAndFilesWithHostAndDir(ws.Root(), ws.ProjectDirName(), ws.Host())
	}
	if err != nil {
		return nil, fmt.Errorf("agent runner: %w", err)
	}
	registry := tools.NewBuiltinRegistry(ws,
		tools.WithAllowFix(cfg.AllowFix),
		tools.WithSpillDir(cfg.SpillDir),
		tools.WithScriptTool(cfg.ScriptToolEnabled),
	)
	// ExtraTools are registered before the runner-owned tools and the
	// scheduler/prompt are built, so a subagent's registry can carry the
	// shared runtime's MCP tools and activate_skill (see newSubagent).
	for _, t := range cfg.ExtraTools {
		if t != nil {
			registry.Register(t)
		}
	}

	// Create the runner struct first to pass it to goal tools
	var history []provider.Message
	if len(cfg.InitialHistory) > 0 {
		history = append(history, cfg.InitialHistory...)
	}

	providerDefault := strings.TrimSpace(cfg.ProviderDefaultModel)
	if providerDefault == "" {
		providerDefault = cfg.Model
	}
	toolsDisabled := cfg.ToolsDisabled
	if !toolsDisabled {
		if disabled, ok := settingsToolsDisabled(cfg.Settings); ok {
			toolsDisabled = disabled
		}
	}

	runner := &Runner{
		runtime:                 cfg.Runtime,
		gen:                     cfg.Generator,
		model:                   cfg.Model,
		providerDefaultModel:    providerDefault,
		modelPinned:             cfg.ModelPinned,
		toolsDisabled:           toolsDisabled,
		settings:                cfg.Settings,
		modeState:               modes.NewState(cfg.InitialMode),
		memory:                  memory,
		approval:                mode,
		initialApproval:         mode,
		interactive:             cfg.Interactive,
		workDir:                 ws.Root(),
		workspace:               ws,
		spillDir:                cfg.SpillDir,
		registry:                registry,
		ctxMgr:                  cfg.ContextManager,
		state:                   StateIdle,
		sessionRecorder:         cfg.SessionRecorder,
		history:                 history,
		metrics:                 newSessionMetrics(),
		projectBoundary:         cfg.ProjectBoundary,
		snap:                    cfg.Snapshotter,
		editStats:               make(map[string]int),
		nudgedPaths:             make(map[string]bool),
		repoLocalGrants:         make(map[string]bool),
		subagentAttempts:        make(map[string]int),
		subagentCancels:         make(map[string]context.CancelCauseFunc),
		shellStdins:             make(map[string]*tools.PTYStdin),
		goplsHintPending:        needsGoplsHintWithHost(cfg.Settings, ws.Root(), ws.Host()),
		loadedMemoryFiles:       memoryFiles,
		initialSessionGrants:    cfg.InitialSessionGrants,
		verboseLog:              newVerboseLog(cfg.VerboseLog),
		livenessRelease:         cfg.LivenessRelease,
		livenessDir:             cfg.LivenessDir,
		livenessKey:             cfg.LivenessKey,
		hooksRegistry:           cfg.HooksRegistry,
		systemPromptOverride:    cfg.SystemPromptOverride,
		reasoningEffortOverride: strings.TrimSpace(cfg.ReasoningEffortOverride),
		maxToolRoundsOverride:   cfg.MaxToolRoundsOverride,
		roundCapWrapUpPrompt:    cfg.RoundCapWrapUpPrompt,
		writeLease:              cfg.WriteLease,
		agentID:                 cfg.AgentID,
		fileState:               cfg.FileState,
		subagentCharter:         cfg.SubagentCharter,
		sideQuestion:            cfg.SideQuestion,
		autoDenyConfirmations:   cfg.AutoDenyConfirmations,
		isolated:                cfg.Isolated,
		env:                     cfg.Environment,
		newSubagentGenerator:    cfg.SubagentGenerator,
		loadCustomPrompt:        loadStoredCustomPrompt,
	}
	if runner.agentID == "" {
		runner.agentID = parentAgentID
	}
	if runner.fileState == nil {
		runner.fileState = cfg.Runtime.FileState()
	}
	if runner.fileState == nil {
		runner.fileState = tools.NewFileStateRegistry()
	}
	if runner.newSubagentGenerator == nil {
		runner.newSubagentGenerator = provider.NewContentGenerator
	}
	runner.attachContextManagerHooks(cfg.ContextManager)

	// A resumed session has already had its first turn, so turn_index continues
	// from the restored history and FirstTurn must not fire again.
	initialTurns := cfg.InitialUserTurns
	if initialTurns <= 0 {
		initialTurns = countUserTurns(history)
	}
	if initialTurns > 0 {
		runner.hookTurnIndex = initialTurns
		runner.userTurnCount = initialTurns
		runner.firstTurnOnce.Do(func() {})
	}

	if cfg.InitialGoal != nil {
		runner.activeGoal = goal.FromSnapshot(cfg.InitialGoal)
		if runner.activeGoal != nil {
			// Preserve TurnCount across daemon/OS restarts so Goal N/M progress
			// survives pause/resume and crash recovery. Normalize any orphaned
			// StatusActive (left behind by an abrupt crash or kill -9) to
			// StatusPaused since no turn is running on a freshly opened Runner.
			if runner.activeGoal.Status == goal.StatusActive {
				runner.activeGoal.Status = goal.StatusPaused
				if strings.TrimSpace(runner.activeGoal.Note) == "" {
					runner.activeGoal.Note = "Interrupted by restart — resume to continue"
				}
			}
			runner.activeGoal.TokensBaseline = runner.TotalSessionTokens()
		}
	}
	if cfg.InitialGrill != nil {
		runner.activeGrill = grill.FromSnapshot(cfg.InitialGrill)
	}
	if len(cfg.InitialConstraints) > 0 {
		runner.constraints = append([]string(nil), cfg.InitialConstraints...)
	}
	if cfg.InitialScratchpad != "" {
		runner.scratchpad = sanitizeScratchpad(cfg.InitialScratchpad)
	}
	if cfg.InitialReadOnly != nil {
		runner.readOnlyPosture = *cfg.InitialReadOnly
	}
	if cfg.InitialChatSettings != nil {
		runner.chatSettings = config.SanitizeChatSettings(cfg.InitialChatSettings)
	}

	if cfg.TeamController != nil {
		runner.teamCtrl = cfg.TeamController
	}
	if !cfg.OmitSessionTools {
		registerGoalTools(runner, registry)
		registerGrillTools(runner, registry)
		registerPlanTools(runner, registry)
		registerTeamTools(runner, registry)
		registerSubagentTools(runner, registry, cfg.Settings)
		registerWorkingMemoryTools(runner, registry, cfg.Settings)
		registerWaitUntilTool(runner, registry)
		if !cfg.Isolated {
			registry.Register(newSaveMemoryTool(runner))
		}
	}

	policy := approvalToPolicy(mode)
	scheduler := tools.NewScheduler(registry, policy, cfg.Interactive, nil, ws,
		tools.WithSubagentConcurrency(runner.subagentConcurrency))
	runner.scheduler = scheduler
	if !cfg.ModelPinned {
		runner.refreshModelFromMode()
	} else {
		runner.rebuildSystem()
	}
	runner.attachInteractionModeGate()
	if len(history) > 0 {
		runner.syncContextGauge()
	}
	return runner, nil
}

func approvalToPolicy(mode ApprovalMode) tools.Policy {
	switch mode {
	case ApprovalAutoEdit:
		return tools.Policy{Mode: tools.ApprovalAutoEdit}
	case ApprovalYolo:
		return tools.Policy{Mode: tools.ApprovalYolo}
	default:
		return tools.Policy{Mode: tools.ApprovalDefault}
	}
}

// State returns the current runner lifecycle phase.
func (r *Runner) State() State {
	r.stateMu.RLock()
	defer r.stateMu.RUnlock()
	return r.state
}

// LastGenerateRequest returns the most recent provider request (for tests).
func (r *Runner) LastGenerateRequest() *provider.GenerateRequest {
	r.lastRequestMu.RLock()
	defer r.lastRequestMu.RUnlock()
	return r.lastRequest
}

// TeamController returns the daemon TeamController bound to this runner, or nil
// in standalone sessions.
func (r *Runner) TeamController() TeamController {
	if r == nil {
		return nil
	}
	r.teamMu.RLock()
	defer r.teamMu.RUnlock()
	return r.teamCtrl
}

// SetTeamController binds or replaces the daemon TeamController on r.
func (r *Runner) SetTeamController(tc TeamController) {
	if r == nil {
		return
	}
	r.teamMu.Lock()
	r.teamCtrl = tc
	r.teamMu.Unlock()
}

// IsLeasedMember reports whether this session is currently leased by a Team Lead.
func (r *Runner) IsLeasedMember() bool {
	tc := r.TeamController()
	return tc != nil && tc.IsLeasedMember()
}

// IsLeadBusyForMember reports whether this leased Team Member's owning Team
// Lead is currently active (mid-turn, pausing, or running a delegated member
// turn). Returns false for unleased chats or when Team Lead is idle/paused.
func (r *Runner) IsLeadBusyForMember() bool {
	tc := r.TeamController()
	return tc != nil && tc.IsLeadBusyForMember()
}

// DebugRequest returns the most recent request as indented JSON for /chat debug.
// When the active generator owns its serialization (openai-chat, openai-responses)
// the exact wire body is returned; otherwise the provider-neutral GenerateRequest
// is marshalled as a faithful, if not byte-exact, fallback.
func (r *Runner) DebugRequest() ([]byte, error) {
	req := r.LastGenerateRequest()
	if req == nil {
		return nil, fmt.Errorf("no provider request recorded yet — send a message first")
	}
	return r.debugRequestBody(req)
}

// debugRequestBody serializes req as indented JSON, preferring the active
// generator's exact wire body (openai-chat, openai-responses) when available.
// Shared by DebugRequest (/chat debug, last request only) and the per-round
// --log-verbose transcript (every request, as it is built).
func (r *Runner) debugRequestBody(req *provider.GenerateRequest) ([]byte, error) {
	r.genMu.RLock()
	gen := r.gen
	r.genMu.RUnlock()
	if dbg, ok := gen.(provider.WireRequestDebugger); ok {
		if body, err := dbg.DebugWireRequest(req); err == nil {
			return body, nil
		}
		// Fall through to the neutral request on serialization error rather than
		// failing debug entirely.
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal provider request: %w", err)
	}
	return data, nil
}

// WorkDir returns the runner's resolved workspace root.
func (r *Runner) WorkDir() string {
	return r.workDir
}

func (r *Runner) storeLastRequest(req *provider.GenerateRequest) {
	r.lastRequestMu.Lock()
	r.lastRequest = req
	r.lastRequestMu.Unlock()
}

func (r *Runner) agentKind() string {
	if r.sessionRecorder != nil {
		return r.sessionRecorder.Kind()
	}
	return "main"
}

// Model returns the configured model id for this runner.
func (r *Runner) Model() string {
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return r.model
}

// CompressionModel returns the model used for context compression /
// summarization: the sagittarius.compression.model override when set and
// compatible with the active provider, otherwise the live mode-resolved model.
// Resolved per call so it tracks mid-session model changes (provider switch, /mode).
func (r *Runner) CompressionModel() string {
	live := r.Model()
	override := modes.ResolveCompressionModel(r.sagittariusSettings(), live)
	if override == "" || override == live {
		return override
	}
	settings := r.settingsSnapshot()
	pid := r.activeProviderID()
	wire := config.ResolveModelWireFormat(settings, pid, live)
	if compressionModelBelongsElsewhere(override, pid, wire, settings) {
		return live
	}
	return override
}

func compressionModelBelongsElsewhere(override, activeProvider string, activeWire config.WireFormat, settings *config.Settings) bool {
	normActive := config.NormalizeProviderID(activeProvider)
	isAggregator := normActive == "openrouter" ||
		normActive == string(config.BuiltInGeminiVertex) ||
		normActive == string(config.BuiltInGeminiEnterprise)
	if !isAggregator && settings != nil {
		if inst := settings.ProviderInstance(normActive); inst != nil && strings.Contains(strings.ToLower(inst.BaseURL), "openrouter.ai") {
			isAggregator = true
		}
		if !isAggregator && settings.Providers != nil {
			if def, ok := settings.Providers.Custom[normActive]; ok && strings.Contains(strings.ToLower(def.BaseURL), "openrouter.ai") {
				isAggregator = true
			}
		}
	}
	if isAggregator {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(override))
	if prefix, _, hasSlash := strings.Cut(lower, "/"); hasSlash {
		normPrefix := config.NormalizeProviderID(prefix)
		if normPrefix != "" && normPrefix != normActive {
			if _, ok := config.ProviderDefaults(normPrefix); ok {
				return true
			}
			if settings != nil && settings.Providers != nil {
				if _, ok := settings.Providers.Custom[normPrefix]; ok {
					return true
				}
			}
		}
	}
	switch activeWire {
	case config.WireFormatAnthropic:
		return strings.HasPrefix(lower, "gpt-") || strings.HasPrefix(lower, "o3") || strings.HasPrefix(lower, "o4") || strings.HasPrefix(lower, "gemini-")
	case config.WireFormatGemini:
		return !strings.Contains(lower, "gemini-")
	case config.WireFormatOpenAIResponses:
		return strings.HasPrefix(lower, "claude-") || strings.HasPrefix(lower, "gemini-")
	default:
		return false
	}
}

// ToolsModel returns the model used for tool-utility calls: the
// sagittarius.tools.model override when set, otherwise the live mode-resolved
// model. Reserved for tool-utility model routing (no consumer yet).
func (r *Runner) ToolsModel() string {
	return modes.ResolveToolsModel(r.sagittariusSettings(), r.Model())
}

// ModelPinned reports whether CLI or explicit pinning bypasses mode routing.
func (r *Runner) ModelPinned() bool {
	return r.pinned()
}

// pinned reads modelPinned under modelMu. The flag shares modelMu with model,
// providerDefaultModel, and the system-prompt fields it gates.
func (r *Runner) pinned() bool {
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return r.modelPinned
}

// UnpinModel clears a CLI --model pin so subsequent provider switches resolve
// the new provider's default model rather than sending a foreign model id.
func (r *Runner) UnpinModel() {
	r.modelMu.Lock()
	r.modelPinned = false
	r.modelMu.Unlock()
}

// restoreModelPin reinstates a previously saved modelPinned flag and model id
// when rolling back a failed plan-execution model switch.
func (r *Runner) restoreModelPin(pinned bool, model string) {
	if r == nil {
		return
	}
	r.modelMu.Lock()
	r.modelPinned = pinned
	if pinned && strings.TrimSpace(model) != "" {
		r.model = strings.TrimSpace(model)
	}
	r.modelMu.Unlock()
}

// AgentExecModelOverride returns the session-ephemeral (providerID, model)
// override applied when executing an approved plan in ModeAgent, or ("", "").
func (r *Runner) AgentExecModelOverride() (providerID, model string) {
	if r == nil {
		return "", ""
	}
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return r.agentExecOverrideProvider, r.agentExecOverrideModel
}

// SetAgentExecModelOverride sets or clears the session-ephemeral (providerID,
// model) override used while ModeAgent executes an approved plan. It takes
// precedence over sagittarius.modes.agent.model only when the active provider
// matches providerID, without mutating settings.json. Passing an empty
// providerID or model clears the override.
func (r *Runner) SetAgentExecModelOverride(providerID, model string) {
	if r == nil {
		return
	}
	normProv := config.NormalizeProviderID(providerID)
	normModel := strings.TrimSpace(model)
	if normProv == "" || normModel == "" {
		normProv, normModel = "", ""
	}
	r.modelMu.Lock()
	r.agentExecOverrideProvider = normProv
	r.agentExecOverrideModel = normModel
	r.modelMu.Unlock()
}

// resolveModeModel returns the effective model for mode, honoring a
// session-ephemeral plan-execution override ahead of modes.ResolveModel in
// ModeAgent and ModeTeamLead only when the active provider matches the
// override's provider.
func (r *Runner) resolveModeModel(mode modes.Mode, providerID, providerDefault string) string {
	r.modelMu.RLock()
	overrideProv := r.agentExecOverrideProvider
	overrideModel := r.agentExecOverrideModel
	r.modelMu.RUnlock()
	if (mode == modes.ModeAgent || mode == modes.ModeTeamLead) && overrideProv != "" && overrideModel != "" &&
		config.NormalizeProviderID(providerID) == overrideProv {
		return overrideModel
	}
	return modes.ResolveModel(mode, r.sagittariusSettings(), providerID, providerDefault)
}

// ApprovalMode returns the active tool-approval policy (default/autoEdit/yolo).
func (r *Runner) ApprovalMode() ApprovalMode {
	r.approvalMu.RLock()
	defer r.approvalMu.RUnlock()
	return r.approval
}

// ToggleYolo switches this session between yolo and the approval mode it
// started with (or default, if it started in yolo), persists the per-chat yolo
// flag to the session JSONL, and rebuilds the scheduler so the next tool call
// sees the new policy. Session grants survive the rebuild.
func (r *Runner) ToggleYolo() (mode ApprovalMode, yolo bool) {
	r.approvalMu.Lock()
	if r.approval == ApprovalYolo {
		r.approval = r.initialApproval
		if r.approval == ApprovalYolo {
			r.approval = ApprovalDefault
		}
	} else {
		r.approval = ApprovalYolo
	}
	mode = r.approval
	r.approvalMu.Unlock()
	if r.sessionRecorder != nil {
		if err := r.sessionRecorder.SetYolo(mode == ApprovalYolo); err != nil {
			slog.Warn("session: failed to persist yolo state", "err", err)
		}
	}
	r.attachInteractionModeGate()
	return mode, mode == ApprovalYolo
}

// InteractionMode returns the active interaction mode.
func (r *Runner) InteractionMode() modes.Mode {
	if r.modeState == nil {
		return modes.ModeAgent
	}
	return r.modeState.Mode()
}

// SetInteractionMode switches mode and refreshes the resolved model.
func (r *Runner) SetInteractionMode(mode modes.Mode) string {
	r.prefixDet.noteExpectedBreak("mode-change")
	prevMode := r.InteractionMode()
	if r.modeState != nil {
		r.modeState.SetMode(mode)
	}
	if prevMode == modes.ModeTeamLead || mode == modes.ModeTeamLead {
		r.modelMu.Lock()
		r.systemDirty = true
		r.modelMu.Unlock()
	}
	if !r.pinned() {
		r.refreshModelFromMode()
	} else {
		r.rebuildSystem()
	}
	return r.Model()
}

// RefreshTeamSystemPrompt recomposes the mode suffix (including the stable
// Active Team Roster block) when Team Lead members or member-creation settings
// change.
func (r *Runner) RefreshTeamSystemPrompt() {
	if r == nil {
		return
	}
	r.prefixDet.noteExpectedBreak("team-roster")
	r.applyModeSystemSuffix()
}

// ResetModelScopedTelemetry clears the previous model's last-turn token and
// cache-hit snapshot, resets learned tokenizer calibration so the new model
// uses its own ratio, and records a model-switch prefix break.
func (r *Runner) ResetModelScopedTelemetry() {
	if r == nil {
		return
	}
	if r.metrics != nil {
		r.metrics.resetModelScopedSnapshot()
	}
	r.contextManager().ResetCalibration()
	r.prefixDet.noteExpectedBreak("model-switch")
}

// Isolated reports whether clean-room benchmark isolation is active on this runner.
func (r *Runner) Isolated() bool {
	return r != nil && r.isolated
}

// ToolsEnabled reports whether client-side workspace tools are enabled for
// outbound requests on this runner.
func (r *Runner) ToolsEnabled() bool {
	return r.toolsEnabled()
}

func (r *Runner) toolsEnabled() bool {
	if r == nil {
		return true
	}
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return !r.toolsDisabled
}

// SetToolsEnabled enables or disables client-side tool declarations and
// tool-referencing system-prompt instructions on this runner. When the state
// changes, the system prompt and mode suffix are rebuilt immediately.
func (r *Runner) SetToolsEnabled(enabled bool) {
	if r == nil {
		return
	}
	disabled := !enabled
	r.modelMu.Lock()
	changed := r.toolsDisabled != disabled
	r.toolsDisabled = disabled
	r.modelMu.Unlock()
	if !changed {
		return
	}
	r.prefixDet.noteExpectedBreak("tools-change")
	r.rebuildSystem()
}

func settingsToolsDisabled(s *config.Settings) (disabled bool, ok bool) {
	if s == nil || strings.TrimSpace(s.ActiveProvider()) == "" {
		return false, false
	}
	if ep, err := provider.ResolveEndpointConfig(s); err == nil {
		return !ep.ToolsEnabled, true
	}
	if inst := s.ProviderInstance(s.ActiveProvider()); inst != nil && inst.EnableTools != nil {
		return !*inst.EnableTools, true
	}
	return false, false
}

// ApplyEndpointState atomically applies settings and providerDefault with a
// single system-prompt rebuild (instead of rebuilding separately in SetSettings,
// SetProviderDefaultModel, and RefreshModelFromMode).
func (r *Runner) ApplyEndpointState(s *config.Settings, providerDefault string) {
	providerDefault = strings.TrimSpace(providerDefault)
	toolsDisabled, hasToolsState := settingsToolsDisabled(s)
	r.prefixDet.noteExpectedBreak("settings-change")
	r.settingsMu.Lock()
	r.settings = s
	r.settingsMu.Unlock()

	r.modelMu.Lock()
	if hasToolsState {
		r.toolsDisabled = toolsDisabled
	}
	if providerDefault != "" {
		r.providerDefaultModel = providerDefault
	} else {
		providerDefault = r.providerDefaultModel
	}
	prevModel := r.model
	pinned := r.modelPinned
	r.modelMu.Unlock()

	if !pinned {
		mode := r.InteractionMode()
		providerID := r.activeProviderID()
		resolved := r.resolveModeModel(mode, providerID, providerDefault)
		modes.LogModeSelection(mode, resolved, providerID, providerDefault)
		r.modelMu.Lock()
		r.model = resolved
		r.modelMu.Unlock()
		if resolved != prevModel {
			r.resetResponseChain()
			r.ResetModelScopedTelemetry()
		}
	}
	r.rebuildSystem()
}

// SetSettings updates settings used for mode routing (e.g. after reload). It
// replaces the pointer atomically under settingsMu; s must be a fresh document
// that the caller will not mutate afterwards (see settingsSnapshot's contract).
func (r *Runner) SetSettings(s *config.Settings) {
	toolsDisabled, hasToolsState := settingsToolsDisabled(s)
	r.prefixDet.noteExpectedBreak("settings-change")
	r.settingsMu.Lock()
	r.settings = s
	r.settingsMu.Unlock()
	if hasToolsState {
		r.modelMu.Lock()
		r.toolsDisabled = toolsDisabled
		r.modelMu.Unlock()
	}
	if !r.pinned() {
		r.refreshModelFromMode()
	} else {
		r.rebuildSystem()
	}
}

// SetProviderDefaultModel records the active provider's default model and
// re-resolves the effective model unless pinned.
func (r *Runner) SetProviderDefaultModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	r.prefixDet.noteExpectedBreak("model-change")
	r.modelMu.Lock()
	r.providerDefaultModel = model
	pinned := r.modelPinned
	r.modelMu.Unlock()
	if !pinned {
		r.refreshModelFromMode()
	} else {
		r.rebuildSystem()
	}
}

// GeneratorError returns the reason the runner has no usable provider, or nil
// when a generator is installed. Used to surface startup notices in the TUI.
func (r *Runner) GeneratorError() error {
	r.genMu.RLock()
	defer r.genMu.RUnlock()
	if r.gen != nil {
		return nil
	}
	if r.genErr != nil {
		return r.genErr
	}
	return errProviderUnavailable
}

// SetGeneratorError records why no provider is available so the next turn can
// explain the failure. Cleared by SetGenerator.
func (r *Runner) SetGeneratorError(err error) {
	r.genMu.Lock()
	r.genErr = err
	r.genMu.Unlock()
}

// generator returns the active provider or a recoverable error when absent.
func (r *Runner) generator() (provider.ContentGenerator, error) {
	r.genMu.RLock()
	defer r.genMu.RUnlock()
	if r.gen != nil {
		return r.gen, nil
	}
	if r.genErr != nil {
		return nil, r.genErr
	}
	return nil, errProviderUnavailable
}

// auxGenerator resolves the provider/model for auxiliary, off-band model calls
// (goal evaluation and session titling).
func (r *Runner) auxGenerator(ctx context.Context) (provider.ContentGenerator, error) {
	gen, _, err := r.auxGeneratorAndSettings(ctx)
	return gen, err
}

// auxGeneratorAndSettings resolves the provider generator and its matching
// settings snapshot for auxiliary, off-band model calls (goal evaluation and
// session titling). When sagittarius.goal.evaluatorProvider or evaluatorModel
// is configured, it builds a fresh generator for that pair via
// provider.NewContentGenerator against a settings clone with the pair forced
// active — deliberately bypassing the shared GeneratorCache, since the AD-058
// OpenAI-Responses lastResponseID chaining state lives on the generator instance
// and an aux call must never corrupt the main conversation's chaining. Returning
// the target-pinned settings clone ensures child runners (such as the Goal
// Evaluator) record accurate provider telemetry and resolve wire format, context
// limits, and tool capabilities against the provider gen actually talks to.
func (r *Runner) auxGeneratorAndSettings(ctx context.Context) (provider.ContentGenerator, *config.Settings, error) {
	settings := r.settingsSnapshot()
	evalProvider, evalModel := auxEvaluatorTarget(settings)
	if evalProvider == "" && evalModel == "" {
		if settings == nil || settings.ActiveProvider() == "" {
			gen, err := r.generator()
			return gen, settings, err
		}
		clone, err := settingsForTarget(settings, settings.ActiveProvider(), r.Model())
		if err != nil {
			return nil, nil, fmt.Errorf("aux generator: %w", err)
		}
		gen, err := provider.NewContentGenerator(ctx, clone)
		if err == nil {
			return gen, clone, nil
		}
		if mainGen, gErr := r.generator(); gErr == nil {
			if _, chainable := mainGen.(interface{ ResetResponseChain() }); !chainable {
				return mainGen, settings, nil
			}
		}
		return nil, nil, fmt.Errorf("aux generator: %w", err)
	}

	clone, err := settingsForTarget(settings, evalProvider, evalModel)
	if err != nil {
		return nil, nil, fmt.Errorf("aux generator: %w", err)
	}

	gen, err := provider.NewContentGenerator(ctx, clone)
	if err != nil {
		return nil, nil, fmt.Errorf("aux generator: %w", err)
	}
	return gen, clone, nil
}

func (r *Runner) auxModel() string {
	_, evalModel := auxEvaluatorTarget(r.settingsSnapshot())
	if evalModel != "" {
		return evalModel
	}
	return r.Model()
}

// settingsForTarget clones settings with the given (provider, model) pair
// forced active, so a fresh generator built from the clone talks to that pair.
// An empty providerID resolves to the clone's active provider (the legacy
// model-only pin shape); an empty model leaves the instance model untouched.
// The clone shares nothing mutable with the source: Providers and its Extra
// map are copied (AD-085 auxGenerator mutation guard).
func settingsForTarget(settings *config.Settings, providerID, model string) (*config.Settings, error) {
	if settings == nil {
		return nil, fmt.Errorf("settings are required")
	}
	clone := *settings
	active := config.NormalizeProviderID(providerID)
	if active == "" {
		active = clone.ActiveProvider()
	}
	if clone.Providers == nil {
		clone.Providers = &config.ProvidersSettings{}
	}
	prov := *clone.Providers
	prov.Extra = maps.Clone(prov.Extra)
	prov.Active = active
	if model != "" {
		if err := setProviderInstanceModel(&prov, active, model); err != nil {
			return nil, err
		}
	}
	clone.Providers = &prov
	return clone.WithPinnedActiveProvider(active), nil
}

// auxEvaluatorTarget reports the configured off-band evaluator provider/model,
// both empty when the user has not configured one or Orchestrator routing is
// disabled.
func auxEvaluatorTarget(settings *config.Settings) (providerID, model string) {
	if settings == nil || settings.Sagittarius == nil || settings.Sagittarius.Goal == nil {
		return "", ""
	}
	if !config.OrchestratorEnabled(settings.Sagittarius) {
		return "", ""
	}
	return settings.Sagittarius.Goal.EvaluatorProvider, settings.Sagittarius.Goal.EvaluatorModel
}

// setProviderInstanceModel forces Model on the instance block for providerID so
// ResolveEndpointConfig picks it up, mutating prov in place. It handles the
// built-in named fields, the typed custom map, and the raw Extra passthrough
// (where unknown provider instance blocks live).
func setProviderInstanceModel(prov *config.ProvidersSettings, providerID, model string) error {
	setModel := func(inst *config.ProviderInstanceConfig) *config.ProviderInstanceConfig {
		if inst == nil {
			inst = &config.ProviderInstanceConfig{}
		}
		c := *inst
		c.Model = model
		return &c
	}
	switch providerID {
	case string(config.BuiltInOpenAI):
		prov.OpenAI = setModel(prov.OpenAI)
	case string(config.BuiltInGeminiAPIKey):
		prov.GeminiAPIKey = setModel(prov.GeminiAPIKey)
	case string(config.BuiltInOpenAIResponses):
		prov.OpenAIResponses = setModel(prov.OpenAIResponses)
	default:
		// Custom and preset providers resolve their instance from the raw Extra
		// passthrough (provider.providerInstance); update Model inside the JSON
		// blob. The typed Custom map holds the definition, not the instance.
		raw := prov.Extra[providerID]
		var inst config.ProviderInstanceConfig
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &inst); err != nil {
				return fmt.Errorf("unmarshal provider instance: %w", err)
			}
		}
		inst.Model = model
		b, err := json.Marshal(inst)
		if err != nil {
			return fmt.Errorf("marshal provider instance: %w", err)
		}
		if prov.Extra == nil {
			prov.Extra = map[string]json.RawMessage{}
		}
		prov.Extra[providerID] = b
	}
	return nil
}

func (r *Runner) sagittariusSettings() *config.SagittariusSettings {
	r.settingsMu.RLock()
	defer r.settingsMu.RUnlock()
	if r.settings == nil {
		return nil
	}
	return r.settings.Sagittarius
}

func (r *Runner) activeProviderID() string {
	r.settingsMu.RLock()
	defer r.settingsMu.RUnlock()
	return r.settings.ActiveProvider()
}

// ActiveProviderID returns the current active provider id (exported for callers
// outside the agent package, e.g. cmd/sagittarius when wiring NewContextManager).
func (r *Runner) ActiveProviderID() string {
	return r.activeProviderID()
}

func (r *Runner) RefreshModelFromMode() {
	r.refreshModelFromMode()
}

func (r *Runner) refreshModelFromMode() {
	mode := r.InteractionMode()
	providerID := r.activeProviderID()
	r.modelMu.RLock()
	providerDefault := r.providerDefaultModel
	prevModel := r.model
	r.modelMu.RUnlock()
	resolved := r.resolveModeModel(mode, providerID, providerDefault)
	modes.LogModeSelection(mode, resolved, providerID, providerDefault)
	r.modelMu.Lock()
	r.model = resolved
	r.modelMu.Unlock()
	if resolved != prevModel {
		r.resetResponseChain()
		r.ResetModelScopedTelemetry()
	}
	r.rebuildSystem()
}

// syncModeModel re-resolves the active model for the current mode during a turn
// and rebuilds the system prompt only if the resolved model actually changed.
// Avoiding an unconditional rebuildSystem on every round keeps deferred
// system-prompt updates (scratchpad, memory) cache-stable within the session.
func (r *Runner) syncModeModel() {
	mode := r.InteractionMode()
	providerID := r.activeProviderID()
	r.modelMu.RLock()
	providerDefault := r.providerDefaultModel
	prevModel := r.model
	r.modelMu.RUnlock()
	resolved := r.resolveModeModel(mode, providerID, providerDefault)
	if resolved == prevModel {
		return
	}
	modes.LogModeSelection(mode, resolved, providerID, providerDefault)
	r.prefixDet.noteExpectedBreak("model-change")
	r.modelMu.Lock()
	r.model = resolved
	r.modelMu.Unlock()
	r.resetResponseChain()
	r.ResetModelScopedTelemetry()
	r.rebuildSystem()
}

// settingsSnapshot returns the current full settings under the settings lock.
//
// Contract: the returned *config.Settings is immutable once handed to the
// runner. settingsMu protects only the pointer swap (see SetSettings), not the
// pointed-to struct, so callers must treat the result as read-only. Mutators
// (dialogs, reload paths) build a fresh *Settings via config.Documents and
// publish it through SetSettings rather than editing the live object in place.
func (r *Runner) settingsSnapshot() *config.Settings {
	r.settingsMu.RLock()
	defer r.settingsMu.RUnlock()
	return r.settings
}

// ChatSettings returns a sanitized deep copy of this session's per-chat model
// and Orchestrator settings overrides, or nil when none are set.
func (r *Runner) ChatSettings() *config.Settings {
	if r == nil {
		return nil
	}
	r.chatSettingsMu.RLock()
	cs := r.chatSettings
	r.chatSettingsMu.RUnlock()
	return config.SanitizeChatSettings(cs)
}

// SetChatSettings replaces this session's per-chat model and Orchestrator
// overrides. When persist is true and a session recorder is attached, it
// appends a $set.chatSettings record so the overrides survive restarts and
// resumes (writing an explicit empty object when cleared).
func (r *Runner) SetChatSettings(cs *config.Settings, persist bool) error {
	if r == nil {
		return nil
	}
	sanitized := config.SanitizeChatSettings(cs)
	r.chatSettingsMu.Lock()
	r.chatSettings = sanitized
	r.chatSettingsMu.Unlock()
	if persist && r.sessionRecorder != nil {
		return r.sessionRecorder.SetChatSettings(sanitized)
	}
	return nil
}

// providerDisplayName resolves a human-readable label for providerID (built-in
// display name, custom provider displayName, or the id itself).
func (r *Runner) providerDisplayName(providerID string) string {
	if strings.TrimSpace(providerID) == "" {
		return ""
	}
	if def, ok := config.LookupBuiltInProvider(providerID); ok {
		return def.DisplayName
	}
	settings := r.settingsSnapshot()
	if settings != nil && settings.Providers != nil {
		if custom, ok := settings.Providers.Custom[providerID]; ok && custom.DisplayName != "" {
			return custom.DisplayName
		}
	}
	// Preset fallback (e.g. an openai id resolving before migration).
	if def, ok := config.ProviderDefaults(providerID); ok && def.DisplayName != "" {
		return def.DisplayName
	}
	return providerID
}
