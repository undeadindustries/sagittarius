package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/atmention"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/prompt"
	"github.com/undeadindustries/sagittarius/internal/promptimg"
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

// emptyModelReplyMsg is emitted when a turn's first reply has no text, no
// tool calls, and no reasoning. A silent StreamDone is how an over-window
// request looks on providers that return 200 with an empty body (AD-094 /
// AD-126). After tool work an empty reply is normal (Gemini often ends a tool
// loop that way), so that case gets emptySummaryNudge instead.
const emptyModelReplyMsg = "The model returned no content. This often means the request was larger than the model's context window."

// emptySummaryNudge asks once for the closing summary a model skipped after
// tool work, so the user learns what was done.
const emptySummaryNudge = "Your last reply was empty. In a few sentences, summarize what you did and the result."

// emptyCodingContinueNudge nudges a leased coding subagent that produced an
// empty (or reasoning-only) reply before writing any files to continue
// implementing its assigned deliverables instead of asking for a summary of
// nonexistent work.
const emptyCodingContinueNudge = "Your last reply was empty and you have not written any files yet. Continue executing your assigned task and write the required files inside your write lease, or report the blocker starting with OUTCOME: failed: <reason>."

// emptyParentContinueNudge nudges a solo parent runner whose last reply
// produced only internal reasoning or empty output before completing its task.
const emptyParentContinueNudge = "Your last turn produced no visible text or tool calls (only internal reasoning or an empty response). Continue executing the requested task — call tools if work remains — or provide your final text response."

// emptyReasoningReplyMsg ends a turn when a model repeatedly produces only
// internal reasoning without any visible response or tool calls.
const emptyReasoningReplyMsg = "The model produced internal reasoning but returned no visible response or tool calls after retrying."

// emptySummaryNotice ends a turn whose model stayed silent even after the
// nudge. The work is done, so this is information, not an error.
const emptySummaryNotice = "The model finished without a summary. The tool results above show what it did."

// truncatedToolCallErrorMsg is returned to the model in place of executing tool
// calls emitted alongside an output-token-limit finish reason (length / MAX_TOKENS).
const truncatedToolCallErrorMsg = "Tool call was not executed because the model response hit the output token limit (truncated arguments). Retry with a shorter call or split the change into smaller steps."

// maxTransientFinishRetries is how many times a turn resends a request that
// ended in a transient finish (MALFORMED_RESPONSE, MALFORMED_FUNCTION_CALL)
// with no text and no tool call. Two covers the usual one-shot glitch without
// burning a long agent history on a stuck model.
const maxTransientFinishRetries = 2

// transientFinishBackoffFirst and transientFinishBackoffSecond space those
// resends. The failure is random on Google's side, so a short pause is enough
// and a second, longer one covers a brief blip.
const (
	transientFinishBackoffFirst  = 500 * time.Millisecond
	transientFinishBackoffSecond = time.Second
)

const requestBudgetDroppedFmt = "Context exceeded the model window. Dropped %d oldest messages to continue; /clear starts fresh."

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
	// initialApproval is the approval mode the session started with, so
	// turning yolo off restores autoEdit rather than forcing default.
	initialApproval ApprovalMode
	interactive     bool
	workDir         string
	workspace       *tools.Workspace
	spillDir        string
	regMu           sync.RWMutex
	registry        *tools.Registry
	scheduler       *tools.Scheduler
	historyMu       sync.RWMutex // guards history + turnCounter + hookTurnIndex
	history         []provider.Message
	ctxMgrMu        sync.RWMutex
	ctxMgr          *contextmgmt.Manager
	turnCounter     int
	// hookTurnIndex is the user-turn count reported to hooks as turn_index. It is
	// deliberately separate from turnCounter, which drives the context-management
	// cadence and resets whenever history is replaced: a hook script gating on
	// "every Nth turn" needs a count that survives --resume and /chat resume.
	hookTurnIndex   int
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

	goalMu     sync.RWMutex
	activeGoal *goal.Goal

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

	systemPromptOverride     string
	reasoningEffortOverride  string
	maxToolRoundsOverride    *int
	roundCapWrapUpPrompt     string
	evaluatorSelfJudgeWarned sync.Once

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
// name (defaulting to config.SagittariusDir when blank).
func (r *Runner) SetProjectDirName(name string) {
	if r == nil || r.workspace == nil {
		return
	}
	r.workspace.SetProjectDirName(name)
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

	// A resumed session has already had its first turn, so turn_index continues
	// from the restored history and FirstTurn must not fire again.
	if n := countUserTurns(history); n > 0 {
		runner.hookTurnIndex = n
		runner.firstTurnOnce.Do(func() {})
	}

	if cfg.InitialGoal != nil {
		runner.activeGoal = goal.FromSnapshot(cfg.InitialGoal)
		if runner.activeGoal != nil {
			runner.activeGoal.TurnCount = 0
			// Token baseline will be reset to current session tokens at end of setup or on Resume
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

	if !cfg.OmitSessionTools {
		registerGoalTools(runner, registry)
		registerGrillTools(runner, registry)
		registerPlanTools(runner, registry)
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
	wire := config.ResolveProviderWireFormat(settings, pid)
	if compressionModelBelongsElsewhere(override, pid, wire, settings) {
		return live
	}
	return override
}

func compressionModelBelongsElsewhere(override, activeProvider string, activeWire config.WireFormat, settings *config.Settings) bool {
	normActive := config.NormalizeProviderID(activeProvider)
	isAggregator := normActive == "openrouter"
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
// session-ephemeral ModeAgent plan-execution override ahead of
// modes.ResolveModel only when the active provider matches the override's
// provider.
func (r *Runner) resolveModeModel(mode modes.Mode, providerID, providerDefault string) string {
	r.modelMu.RLock()
	overrideProv := r.agentExecOverrideProvider
	overrideModel := r.agentExecOverrideModel
	r.modelMu.RUnlock()
	if mode == modes.ModeAgent && overrideProv != "" && overrideModel != "" &&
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
// started with (or default, if it started in yolo), then rebuilds the
// scheduler so the next tool call sees the new policy. Session grants
// survive the rebuild. Nothing is persisted: yolo from a key press must not
// outlive the session.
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
	if r.modeState != nil {
		r.modeState.SetMode(mode)
	}
	if !r.pinned() {
		r.refreshModelFromMode()
	} else {
		r.rebuildSystem()
	}
	return r.Model()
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
// (goal evaluation and session titling). When sagittarius.goal.evaluatorProvider
// or evaluatorModel is configured, it builds a fresh generator for that pair via
// provider.NewContentGenerator against a settings clone with the pair forced
// active — deliberately bypassing the shared GeneratorCache, since the AD-058
// OpenAI-Responses lastResponseID chaining state lives on the generator instance
// and an aux call must never corrupt the main conversation's chaining. When
// neither is configured it falls back to the active generator, preserving the
// pre-existing behavior.
func (r *Runner) auxGenerator(ctx context.Context) (provider.ContentGenerator, error) {
	settings := r.settingsSnapshot()
	evalProvider, evalModel := auxEvaluatorTarget(settings)
	if evalProvider == "" && evalModel == "" {
		if settings == nil || settings.ActiveProvider() == "" {
			return r.generator()
		}
		clone, err := settingsForTarget(settings, settings.ActiveProvider(), r.Model())
		if err != nil {
			return nil, fmt.Errorf("aux generator: %w", err)
		}
		gen, err := provider.NewContentGenerator(ctx, clone)
		if err == nil {
			return gen, nil
		}
		if mainGen, gErr := r.generator(); gErr == nil {
			if _, chainable := mainGen.(interface{ ResetResponseChain() }); !chainable {
				return mainGen, nil
			}
		}
		return nil, fmt.Errorf("aux generator: %w", err)
	}

	clone, err := settingsForTarget(settings, evalProvider, evalModel)
	if err != nil {
		return nil, fmt.Errorf("aux generator: %w", err)
	}

	gen, err := provider.NewContentGenerator(ctx, clone)
	if err != nil {
		return nil, fmt.Errorf("aux generator: %w", err)
	}
	return gen, nil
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
	return &clone, nil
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

// TurnActive reports whether a turn (or session switch holding the turn guard)
// is currently executing on r. Slash handlers such as /proceed consult this
// before mutating session mode so an active plan turn cannot be escalated to
// agent mode mid-flight.
func (r *Runner) TurnActive() bool {
	return r.turnActive.Load()
}

// RunTurn handles one user message and streams assistant output events.
func (r *Runner) RunTurn(ctx context.Context, userInput string) (<-chan ui.StreamEvent, error) {
	return r.RunTurnParts(ctx, ui.Prompt{Text: userInput})
}

// RunTurnParts handles one structured user turn (text plus optional inline
// images) and streams assistant output events.
func (r *Runner) RunTurnParts(ctx context.Context, promptIn ui.Prompt) (<-chan ui.StreamEvent, error) {
	userInput := strings.TrimSpace(promptIn.Text)
	if userInput == "" && len(promptIn.Images) == 0 {
		ch := make(chan ui.StreamEvent, 1)
		close(ch)
		return ch, nil
	}
	if userInput == "" {
		userInput = "(image)"
	}

	if _, err := r.generator(); err != nil {
		ch := make(chan ui.StreamEvent, 2)
		ch <- ui.StreamEvent{Type: ui.StreamError, Err: err}
		ch <- ui.StreamEvent{Type: ui.StreamDone}
		close(ch)
		return ch, nil
	}

	if !r.turnActive.CompareAndSwap(false, true) {
		ch := make(chan ui.StreamEvent, 2)
		ch <- ui.StreamEvent{Type: ui.StreamError, Err: errors.New("a turn is already in progress")}
		ch <- ui.StreamEvent{Type: ui.StreamDone}
		close(ch)
		return ch, nil
	}

	var parts []provider.Part
	images := append([]ui.Image(nil), promptIn.Images...)
	if r.isSubagent() {
		parts = []provider.Part{{Text: userInput}}
	} else {
		var extraImgs []ui.Image
		userInput, extraImgs = pullImageMentions(r.workspace, userInput)
		images = append(images, extraImgs...)

		var err error
		parts, err = atmention.Expand(r.workspace, userInput, r.skillResolver())
		if err != nil {
			r.turnActive.Store(false)
			ch := make(chan ui.StreamEvent, 2)
			ch <- ui.StreamEvent{Type: ui.StreamError, Err: err}
			ch <- ui.StreamEvent{Type: ui.StreamDone}
			close(ch)
			return ch, nil
		}
	}

	for _, img := range images {
		normMIME := promptimg.NormalizeMIME(img.MIMEType)
		if err := promptimg.ValidateInline(normMIME, len(img.Data)); err != nil {
			r.turnActive.Store(false)
			ch := make(chan ui.StreamEvent, 2)
			ch <- ui.StreamEvent{Type: ui.StreamError, Err: err}
			ch <- ui.StreamEvent{Type: ui.StreamDone}
			close(ch)
			return ch, nil
		}
		parts = append(parts, provider.Part{InlineData: &provider.InlineData{
			MIMEType: normMIME,
			Data:     img.Data,
		}})
	}

	r.verboseLog.LogTurnStart(userInput)

	// Fire BeforeAgent hook before adding user prompt to history.
	hookResults, _ := r.FireHookEvent(ctx, hooks.EventBeforeAgent, "", func(inp *hooks.HookInput) {
		inp.Prompt = userInput
	}, nil)

	for _, res := range hookResults {
		if res.Output != nil {
			if res.Output.IsBlocking() || res.Output.ShouldStop() {
				r.turnActive.Store(false)
				reason := res.Output.EffectiveReason("Request denied by hook")
				ch := make(chan ui.StreamEvent, 2)
				ch <- ui.StreamEvent{Type: ui.StreamError, Err: errors.New(reason)}
				ch <- ui.StreamEvent{Type: ui.StreamDone}
				close(ch)
				return ch, nil
			}
			if addCtx := res.Output.AdditionalContext(); addCtx != "" {
				parts = append(parts, provider.Part{Text: "\n\n" + addCtx})
			}
		}
	}

	r.setState(StateIdle)
	r.metrics.recordTurn()
	r.resetEditLoopStats()
	r.clearThinkingCut()
	r.recordBranch()
	if notice, ok := r.takeScratchpadClearedNotice(); ok {
		if len(parts) > 0 && parts[len(parts)-1].Text != "" {
			parts[len(parts)-1].Text += "\n\n" + notice
		} else {
			parts = append(parts, provider.Part{Text: notice})
		}
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:  provider.RoleUser,
		Parts: parts,
	})
	turnNum := countUserTurns(r.history)
	r.hookTurnIndex++
	r.historyMu.Unlock()
	if !r.isSubagent() && r.snap != nil {
		r.snap.BeginTurn(turnNum, userInput)
	}
	if r.sessionRecorder != nil {
		if len(images) == 0 {
			r.sessionRecorder.RecordUserMessage(userInput)
		} else {
			recordParts := make([]provider.Part, 0, len(images)+1)
			recordParts = append(recordParts, provider.Part{Text: userInput})
			for _, img := range images {
				recordParts = append(recordParts, provider.Part{InlineData: &provider.InlineData{
					MIMEType: promptimg.NormalizeMIME(img.MIMEType),
					Data:     img.Data,
				}})
			}
			r.sessionRecorder.RecordUserParts(recordParts)
		}
	}

	out := make(chan ui.StreamEvent, 8)
	go r.runAgentLoop(ctx, userInput, out)
	return out, nil
}

// RunHeadless executes a single non-interactive turn, writing text deltas to out.
// Destructive tools are auto-denied in default/auto_edit modes unless ApprovalYolo is set.
func (r *Runner) RunHeadless(ctx context.Context, prompt string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}

	events, err := r.RunTurn(ctx, prompt)
	if err != nil {
		return err
	}

	var runErr error
	for ev := range events {
		if ctx.Err() != nil {
			if runErr == nil {
				runErr = ctx.Err()
			}
			// Keep draining until runAgentLoop exits and closes events so
			// SetOutcome and interrupted tool-response writes finish before
			// callers export ATIF or close the session.
			continue
		}

		switch ev.Type {
		case ui.StreamTextDelta:
			if _, err := io.WriteString(out, ev.Text); err != nil && runErr == nil {
				runErr = fmt.Errorf("write headless output: %w", err)
			}
		case ui.StreamError:
			if runErr == nil {
				switch {
				case ev.Err != nil:
					runErr = ev.Err
				case ev.Text != "":
					runErr = fmt.Errorf("%s", ev.Text)
				default:
					runErr = fmt.Errorf("stream error")
				}
			}
		case ui.StreamDone:
			// Continue draining until runAgentLoop's defer clears turnActive,
			// flushes session outcome metadata, and closes events.
		}
	}
	if runErr == nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return runErr
}

// runAgentLoop drives one turn to completion. userInput is this turn's prompt,
// carried through so the AfterAgent/FirstTurn hook payloads describe the exchange
// that just finished rather than the first one in the session.
func (r *Runner) runAgentLoop(ctx context.Context, userInput string, out chan<- ui.StreamEvent) {
	// turnOutcome is written once, from this defer, when the turn ends in
	// StateDone. The max-rounds exit replaces the default before returning.
	// Writing it here, and only here, keeps that replacement from being
	// overwritten: a second SetOutcome("done") used to land after
	// SetOutcome("max_rounds") and the $set merge kept the later value.
	turnOutcome := session.OutcomeDone
	defer func() {
		r.cancelSidebar(sidebarCancelWait)
		r.flushPendingSidebar()
		r.turnActive.Store(false)
		if r.sessionRecorder != nil && r.State() == StateDone {
			_ = r.sessionRecorder.SetOutcome(turnOutcome)
		}
		close(out)
	}()

	gen, err := r.generator()
	if err != nil {
		out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
		return
	}

	r.setState(StateStreaming)
	r.turnRequest = userInput

	if r.goplsHintPending {
		r.goplsHintPending = false
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: goplsHint}
	}
	if notice := r.takeCustomPromptNotice(); notice != "" {
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: notice}
	}

	verifyHinted := false
	// AD-153 turn guard: a code_task batch whose review still fails after the
	// automatic fix round is handed back as needs_changes. If the model then
	// ends its turn without touching a file or delegating again, inject one
	// reminder so the findings are fixed, not silently dropped. At most one
	// reminder per batch; a later write/edit/code_task clears the obligation.
	pendingBatchID := ""
	pendingBatchFindings := ""
	batchReminded := false
	maxRounds := r.maxToolRounds()
	// 0 (settings) or a Session grant on the Continue prompt: no further cap
	// this turn. An uncapped inner loop only exits via return (model stopped).
	uncapped := maxRounds == 0
	// Accumulates the assistant's text across this turn's rounds so the fire-once
	// auto-title sees the whole reply, not just the final round.
	var turnReply strings.Builder
	overflowRetried := false
	// toolsRan marks that this turn already did tool work, so an empty reply
	// afterwards is a model with nothing left to say, not an overflowed
	// request. wroteInTurn tracks per-turn workspace mutations for solo parents.
	// emptyNudged limits the follow-up empty-reply nudge to one.
	toolsRan, wroteInTurn := false, false
	emptyNudged, emptyNudgedFromReasoning := false, false
	// True while the next round is the suppressed retry after a budget cut. It
	// disables the budget for exactly that round, so a cut can never be
	// followed immediately by another; a normal round clears it again.
	thinkingCutPending := false
	transientFinishRetries := 0
	var repeatTracker repeatToolTracker

	emit := func(ev ui.StreamEvent) {
		select {
		case <-ctx.Done():
		case out <- ev:
		}
	}

outerLoop:
	for {
		for round := 0; uncapped || round < maxRounds; round++ {
			r.dropUnreplayedReasoning()
			r.prepareContext(ctx, out)
			if !r.pinned() {
				r.syncModeModel()
			}
			req := r.enforceRequestBudget(r.buildGenerateRequest(), out)
			rawEstimatedInput := estimateMessageTokens(req.Messages) +
				contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
			r.storeLastRequest(req)
			prefixObs, err := r.observeRoundPrefix(req)
			if err != nil {
				r.verboseLog.LogError(err)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
				return
			}
			currentModel := r.Model()
			currentProvider := r.activeProviderID()
			currentMode := r.InteractionMode().String()
			hardBudget := 0
			if !thinkingCutPending {
				if tokens, hard := config.ResolveThinkingBudget(
					r.settingsSnapshot(), currentProvider, currentModel,
				); hard {
					hardBudget = tokens
				}
			}

			if r.verboseLog != nil {
				body, dbgErr := r.debugRequestBody(req)
				r.verboseLog.LogRequest(round, body, dbgErr)
			}

			// Each round streams under its own child context so a thinking-budget
			// cut can stop the producer without ending the turn. It is cancelled
			// explicitly on every exit path rather than deferred, because a defer
			// inside this loop would hold every round's context until the turn ends.
			streamCtx, cancelStream := context.WithCancel(ctx)

			roundStart := time.Now()
			llmCalls := 1
			respCh, err := gen.GenerateContentStream(streamCtx, req)
			if err != nil {
				if provider.IsContextOverflow(err) && !overflowRetried {
					overflowRetried = true
					llmCalls++
					r.truncateHistoryForOverflow(req, rawEstimatedInput, err, round, out)
					req = r.enforceRequestBudget(r.buildGenerateRequest(), out)
					rawEstimatedInput = estimateMessageTokens(req.Messages) +
						contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
					r.storeLastRequest(req)
					prefixObs, err = r.observeRoundPrefix(req)
					if err != nil {
						cancelStream()
						r.verboseLog.LogError(err)
						out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
						return
					}
					respCh, err = gen.GenerateContentStream(streamCtx, req)
				}
				if err != nil {
					cancelStream()
					r.verboseLog.LogError(err)
					out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
					return
				}
			}

			res, streamErr := r.consumeStream(streamCtx, respCh, out, hardBudget)
			cancelStream()
			if errors.Is(streamErr, errThinkingBudgetExceeded) {
				thinkingCutPending = true
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordEvent("thinking_budget_cut", map[string]any{
						"round":         round,
						"budget_tokens": hardBudget,
					})
				}
				r.armThinkingCut(hardBudget, res.Reasoning)
				r.recordAbortedRoundUsage(req, currentProvider, currentModel, currentMode, res.Reasoning)
				out <- ui.StreamEvent{
					Type: ui.StreamThinkingBudget,
					Text: thinkingBudgetNoticeFor(r.settingsSnapshot(), currentProvider, currentModel, hardBudget),
				}
				// A cut produced neither an answer nor a tool call, so it is
				// not a completed tool round. The for-loop increment would
				// otherwise burn a maxToolRounds slot and, at a cap of 1,
				// skip the suppressed retry entirely.
				round--
				continue
			}
			if errors.Is(streamErr, errRunawayRepetition) {
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordEvent("runaway_repetition_cut", map[string]any{
						"round": round,
					})
				}
				partialOut := res.Reasoning + res.Text
				r.recordAbortedRoundUsage(req, currentProvider, currentModel, currentMode, partialOut)
				estInTok := estimateMessageTokens(req.Messages)
				estOutTok := contextmgmt.EstimateTokens([]provider.Part{{Text: partialOut}})
				usageEstimated := true
				var cachedTok, reasoningTok int
				var costUSD float64
				var costKnown bool
				if res.Usage != nil {
					estInTok = res.Usage.InputTokens
					estOutTok = res.Usage.OutputTokens
					cachedTok = res.Usage.CachedTokens
					reasoningTok = res.Usage.ReasoningTokens
					costUSD = res.Usage.CostUSD
					costKnown = res.Usage.CostKnown
					usageEstimated = false
				}
				abortTelem := &session.RoundTelemetry{
					Provider:         currentProvider,
					Model:            currentModel,
					Mode:             currentMode,
					AgentKind:        r.agentKind(),
					InputTokens:      estInTok,
					OutputTokens:     estOutTok,
					CachedTokens:     cachedTok,
					ReasoningTokens:  reasoningTok,
					CostUSD:          costUSD,
					CostKnown:        costKnown,
					UsageEstimated:   usageEstimated,
					LatencyMs:        time.Since(roundStart).Milliseconds(),
					LLMCalls:         llmCalls,
					HadReasoning:     res.HadReasoning,
					FinishReason:     "repetition_loop",
					SystemPromptHash: prefixObs.SystemHash,
					ToolsHash:        prefixObs.ToolsHash,
				}
				currentWire := config.ResolveProviderWireFormat(r.settingsSnapshot(), currentProvider)
				r.appendModelMessageWithReasoning(runawayRepetitionPlaceholder, "", nil, currentProvider, currentModel, currentWire, abortTelem)
				emit(ui.StreamEvent{Type: ui.StreamInfo, Text: runawayRepetitionPlaceholder})
				if !toolsRan {
					turnOutcome = session.OutcomeError
					emit(ui.StreamEvent{Type: ui.StreamError, Err: streamErr})
					r.setState(StateDone)
					out <- ui.StreamEvent{Type: ui.StreamDone}
					return
				}
				if r.evaluateGoalTurn(ctx, out, runawayRepetitionPlaceholder) {
					continue outerLoop
				}
				r.maybeAutoTitle(ctx, r.firstUserText(), turnReply.String())
				r.fireAfterAgentHooks(ctx, userInput, turnReply.String(), out)
				r.setState(StateDone)
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}
			if streamErr != nil {
				if provider.IsContextOverflow(streamErr) && strings.TrimSpace(res.Text) == "" && len(res.ToolCalls) == 0 {
					if !overflowRetried && ctx.Err() == nil {
						overflowRetried = true
						r.truncateHistoryForOverflow(req, rawEstimatedInput, streamErr, round, out)
						round--
						continue
					}
					out <- ui.StreamEvent{Type: ui.StreamError, Err: streamErr}
				}
				r.verboseLog.LogError(streamErr)
				return
			}
			retry, stopped := r.retryTransientFinish(ctx, out, req, res, currentProvider, currentModel, currentMode, round, &transientFinishRetries)
			if stopped {
				return
			}
			if retry {
				// Same as a thinking-budget cut: this round produced no answer,
				// so it must not consume a maxToolRounds slot.
				round--
				continue
			}
			// A round that completed normally re-arms the budget: the cut is
			// latched only against an immediate second cut, which is what could
			// otherwise loop, not against protecting later rounds in the turn.
			if thinkingCutPending {
				r.prefixDet.noteExpectedBreak("thinking-cut")
			}
			thinkingCutPending = false
			r.clearThinkingCut()
			toolCalls, modelText, modelParts := res.ToolCalls, res.Text, res.ModelParts
			streamUsage, hadReasoning := res.Usage, res.HadReasoning
			r.verboseLog.LogResponse(round, modelText, toolCalls, streamUsage)
			if notice := provider.FinishNotice(res.FinishReason); notice != "" {
				slog.Warn("provider ended reply abnormally", "provider", currentProvider, "model", currentModel, "reason", res.FinishReason)
				out <- ui.StreamEvent{Type: ui.StreamInfo, Text: notice}
			}
			if modelText != "" {
				turnReply.WriteString(modelText)
			}
			// Record token usage: prefer provider-reported counts; fall back to heuristics.
			uKey := usageKey{provider: currentProvider, model: currentModel, mode: currentMode, agentType: r.agentKind()}
			if streamUsage != nil {
				r.metrics.recordTurnUsage(uKey, *streamUsage)
				if streamUsage.InputTokens > 0 {
					r.contextManager().ObserveUsage(rawEstimatedInput, streamUsage.InputTokens)
				}
			} else {
				inTok := estimateMessageTokens(req.Messages)
				outTok := 0
				if modelText != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: modelText}})
				} else if res.Reasoning != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: res.Reasoning}})
				}
				r.metrics.recordTurnUsage(uKey, provider.Usage{InputTokens: inTok, OutputTokens: outTok})
			}
			if !res.FirstChunkAt.IsZero() && !res.LastChunkAt.IsZero() {
				genTok := generatedTokensForDecode(streamUsage, modelText, res.Reasoning, toolCalls, modelParts)
				r.metrics.recordDecode(genTok, res.LastChunkAt.Sub(res.FirstChunkAt))
			}

			// Build RoundTelemetry
			var roundTelem *session.RoundTelemetry
			latencyMs := time.Since(roundStart).Milliseconds()
			inTok := 0
			outTok := 0
			cachedTok := 0
			reasoningTok := 0
			costUSD := 0.0
			costKnown := false
			usageEstimated := false
			if streamUsage != nil {
				inTok = streamUsage.InputTokens
				outTok = streamUsage.OutputTokens
				cachedTok = streamUsage.CachedTokens
				reasoningTok = streamUsage.ReasoningTokens
				costUSD = streamUsage.CostUSD
				costKnown = streamUsage.CostKnown
			} else {
				usageEstimated = true
				inTok = estimateMessageTokens(req.Messages)
				if modelText != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: modelText}})
				} else if res.Reasoning != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: res.Reasoning}})
				}
			}
			roundTelemReasoning := ""
			if config.SessionsRecordReasoning(r.settingsSnapshot(), nil) {
				roundTelemReasoning = res.Reasoning
			}
			roundTelem = &session.RoundTelemetry{
				Provider:         currentProvider,
				Model:            currentModel,
				Mode:             currentMode,
				AgentKind:        r.agentKind(),
				InputTokens:      inTok,
				OutputTokens:     outTok,
				CachedTokens:     cachedTok,
				ReasoningTokens:  reasoningTok,
				CostUSD:          costUSD,
				CostKnown:        costKnown,
				UsageEstimated:   usageEstimated,
				LatencyMs:        latencyMs,
				LLMCalls:         llmCalls,
				HadReasoning:     hadReasoning,
				Reasoning:        roundTelemReasoning,
				FinishReason:     res.FinishReason,
				SystemPromptHash: prefixObs.SystemHash,
				ToolsHash:        prefixObs.ToolsHash,
			}
			if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
				roundTelem.EstimateScale = mgr.EstimateScale()
			}
			if prefixObs.Broken {
				roundTelem.PrefixBreak = prefixObs.BreakIndex
				roundTelem.PrefixBreakReason = prefixObs.Reason
			}

			// Prefer the provider's verbatim model parts (carries Gemini/Anthropic
			// signatures) when supplied; otherwise reconstruct from text +
			// reasoning + tool calls (OpenAI-family path).
			currentWire := config.ResolveProviderWireFormat(r.settingsSnapshot(), currentProvider)
			if len(modelParts) > 0 {
				r.appendModelParts(modelParts, modelText, toolCalls, currentProvider, currentModel, currentWire, roundTelem)
			} else {
				replayReasoning := ""
				if req.KeepReasoningHistory {
					replayReasoning = res.Reasoning
				}
				r.appendModelMessageWithReasoning(modelText, replayReasoning, toolCalls, currentProvider, currentModel, currentWire, roundTelem)
			}

			if len(toolCalls) == 0 {
				if strings.TrimSpace(modelText) == "" {
					if r.writeLease != nil && len(r.writtenPaths()) == 0 && (toolsRan || hadReasoning) && res.FinishReason == "" && !emptyNudged && ctx.Err() == nil {
						emptyNudged = true
						r.historyMu.Lock()
						r.history = append(r.history, provider.Message{
							Role:  provider.RoleUser,
							Parts: []provider.Part{{Text: emptyCodingContinueNudge}},
						})
						r.historyMu.Unlock()
						if r.sessionRecorder != nil {
							r.sessionRecorder.RecordHarnessMessage(emptyCodingContinueNudge)
						}
						continue
					}
					if r.isSubagent() && (toolsRan || hadReasoning) && res.FinishReason == "" && !emptyNudged && ctx.Err() == nil {
						emptyNudged = true
						r.historyMu.Lock()
						r.history = append(r.history, provider.Message{
							Role:  provider.RoleUser,
							Parts: []provider.Part{{Text: emptySummaryNudge}},
						})
						r.historyMu.Unlock()
						if r.sessionRecorder != nil {
							r.sessionRecorder.RecordHarnessMessage(emptySummaryNudge)
						}
						continue
					}
					if r.isSubagent() {
						if !hadReasoning {
							switch {
							case !toolsRan && res.FinishReason != "":
								// FinishNotice already named the stop.
							case !toolsRan && !emptyNudged:
								turnOutcome = session.OutcomeError
								out <- ui.StreamEvent{Type: ui.StreamError, Text: emptyModelReplyMsg}
								r.setState(StateDone)
								out <- ui.StreamEvent{Type: ui.StreamDone}
								return
							case !emptyNudged && ctx.Err() == nil:
								emptyNudged = true
								r.historyMu.Lock()
								r.history = append(r.history, provider.Message{
									Role:  provider.RoleUser,
									Parts: []provider.Part{{Text: emptySummaryNudge}},
								})
								r.historyMu.Unlock()
								if r.sessionRecorder != nil {
									r.sessionRecorder.RecordHarnessMessage(emptySummaryNudge)
								}
								continue
							default:
								out <- ui.StreamEvent{Type: ui.StreamInfo, Text: emptySummaryNotice}
							}
						}
					} else {
						switch {
						case res.FinishReason != "":
							if toolsRan && !hadReasoning {
								if !emptyNudged && ctx.Err() == nil {
									emptyNudged = true
									r.historyMu.Lock()
									r.history = append(r.history, provider.Message{
										Role:  provider.RoleUser,
										Parts: []provider.Part{{Text: emptySummaryNudge}},
									})
									r.historyMu.Unlock()
									if r.sessionRecorder != nil {
										r.sessionRecorder.RecordHarnessMessage(emptySummaryNudge)
									}
									continue
								}
								out <- ui.StreamEvent{Type: ui.StreamInfo, Text: emptySummaryNotice}
							}
						case !toolsRan && !hadReasoning && !emptyNudged:
							turnOutcome = session.OutcomeError
							out <- ui.StreamEvent{Type: ui.StreamError, Text: emptyModelReplyMsg}
							r.setState(StateDone)
							out <- ui.StreamEvent{Type: ui.StreamDone}
							return
						case !emptyNudged && ctx.Err() == nil:
							emptyNudged = true
							nudge := emptySummaryNudge
							if hadReasoning {
								emptyNudgedFromReasoning = true
								mode := r.InteractionMode()
								writesAllowed := (mode == modes.ModeAgent || mode == modes.ModeDebug) && r.readOnlyPolicy() == tools.PolicyNone
								if !toolsRan || (writesAllowed && !wroteInTurn) {
									nudge = emptyParentContinueNudge
								}
							}
							r.historyMu.Lock()
							r.history = append(r.history, provider.Message{
								Role:  provider.RoleUser,
								Parts: []provider.Part{{Text: nudge}},
							})
							r.historyMu.Unlock()
							if r.sessionRecorder != nil {
								r.sessionRecorder.RecordHarnessMessage(nudge)
							}
							continue
						default:
							if ctx.Err() != nil {
								turnOutcome = session.OutcomeCanceled
								emit(ui.StreamEvent{Type: ui.StreamError, Err: ctx.Err()})
								r.setState(StateDone)
								return
							} else if !toolsRan || ((emptyNudgedFromReasoning || hadReasoning) && !wroteInTurn) {
								turnOutcome = session.OutcomeError
								out <- ui.StreamEvent{Type: ui.StreamError, Text: emptyReasoningReplyMsg}
								r.setState(StateDone)
								out <- ui.StreamEvent{Type: ui.StreamDone}
								return
							} else {
								out <- ui.StreamEvent{Type: ui.StreamInfo, Text: emptySummaryNotice}
							}
						}
					}
				}
				if pendingBatchID != "" && !batchReminded && ctx.Err() == nil {
					batchReminded = true
					reminder := batchReviewReminder(pendingBatchFindings)
					r.historyMu.Lock()
					r.history = append(r.history, provider.Message{
						Role:  provider.RoleUser,
						Parts: []provider.Part{{Text: reminder}},
					})
					r.historyMu.Unlock()
					if r.sessionRecorder != nil {
						r.sessionRecorder.RecordHarnessMessage(reminder)
					}
					out <- ui.StreamEvent{Type: ui.StreamInfo, Text: "Batch review findings are still open; the model must fix them itself."}
					continue
				}
				if r.evaluateGoalTurn(ctx, out, modelText) {
					continue outerLoop
				}
				r.maybeAutoTitle(ctx, r.firstUserText(), turnReply.String())
				r.fireAfterAgentHooks(ctx, userInput, turnReply.String(), out)
				r.setState(StateDone)
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}

			if len(toolCalls) > 0 && provider.IsOutputLimitFinish(res.FinishReason) {
				r.setState(StateAwaitingTools)
				responses := make([]provider.FunctionResponse, len(toolCalls))
				for i, tc := range toolCalls {
					responses[i] = provider.FunctionResponse{
						CallID:   tc.ID,
						Name:     tc.Name,
						Response: map[string]any{"error": truncatedToolCallErrorMsg},
					}
					r.verboseLog.LogToolResult(responses[i])
				}
				r.metrics.recordTools(len(toolCalls), len(toolCalls))
				r.appendFunctionResponses(responses)
				toolsRan = true
				emit(ui.StreamEvent{
					Type: ui.StreamInfo,
					Text: "Skipped truncated tool call(s) after output token limit; asking the model to retry.",
				})
				if reminder := repeatTracker.Observe(toolCalls, responses); reminder != "" {
					r.historyMu.Lock()
					r.history = append(r.history, provider.Message{
						Role:  provider.RoleUser,
						Parts: []provider.Part{{Text: reminder}},
					})
					r.historyMu.Unlock()
					if r.sessionRecorder != nil {
						r.sessionRecorder.RecordHarnessMessage(reminder)
					}
					emit(ui.StreamEvent{
						Type: ui.StreamInfo,
						Text: "Repeated identical tool call detected; nudging model to change approach.",
					})
				}
				r.setState(StateStreaming)
				continue
			}

			r.setState(StateAwaitingTools)

			responses, err := r.toolScheduler().Execute(ctx, toolCalls, emit)
			if err != nil {
				r.appendFunctionResponses(completeInterruptedToolResponses(toolCalls, responses, err))
				r.verboseLog.LogError(err)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
				return
			}
			for _, resp := range responses {
				r.verboseLog.LogToolResult(resp)
			}
			r.metrics.recordTools(len(toolCalls), countToolFailures(responses))
			r.appendFunctionResponses(responses)
			toolsRan = true
			if reminder := repeatTracker.Observe(toolCalls, responses); reminder != "" {
				r.historyMu.Lock()
				r.history = append(r.history, provider.Message{
					Role:  provider.RoleUser,
					Parts: []provider.Part{{Text: reminder}},
				})
				r.historyMu.Unlock()
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordHarnessMessage(reminder)
				}
				emit(ui.StreamEvent{
					Type: ui.StreamInfo,
					Text: "Repeated identical tool call detected; nudging model to change approach.",
				})
			}
			if containsSuccessfulWrite(responses) || containsSuccessfulCodeTaskWrite(responses) {
				wroteInTurn = true
			}
			if id, findings := needsChangesBatch(responses); id != "" {
				pendingBatchID, pendingBatchFindings = id, findings
				batchReminded = false
			} else if pendingBatchID != "" && containsSuccessfulAction(responses) {
				pendingBatchID, pendingBatchFindings = "", ""
			}
			r.flushPendingSidebarMidTurn()
			if config.VerifySuggestAfterWrite(r.settingsSnapshot(), nil) && !verifyHinted && containsSuccessfulWrite(responses) {
				verifyHinted = true
				out <- ui.StreamEvent{Type: ui.StreamInfo, Text: verifyReminder}
			}

			// AD-080 auto-check pipeline. Only continue the loop (an extra
			// model round-trip) when runPostWriteChecks actually injected
			// feedback for the model to react to; a clean check result never
			// costs a round.
			if config.VerifyAutoCheckAfterWrite(r.settingsSnapshot(), nil) {
				if writtenPaths := extractWrittenPathsFromHistory(r); len(writtenPaths) > 0 {
					if r.runPostWriteChecks(ctx, emit, writtenPaths) {
						r.setState(StateStreaming)
						continue
					}
				}
			}

			r.setState(StateStreaming)
		}

		// Rounds exhausted. Interactive sessions ask whether to continue;
		// headless always stops. An already-uncapped turn never reaches here
		// (the inner loop only ends via return).
		if !r.interactive {
			break
		}
		switch r.askContinueRounds(ctx, emit, maxRounds) {
		case continueRoundsSession:
			uncapped = true
		case continueRoundsOnce:
			// another batch at the same cap
		default:
			break outerLoop
		}
	}

	if r.roundCapWrapUpPrompt != "" && ctx.Err() == nil && toolsRan {
		r.runRoundCapWrapUp(ctx, gen, out, maxRounds, &turnReply)
	}
	r.fireAfterAgentHooks(ctx, userInput, turnReply.String(), out)
	turnOutcome = session.OutcomeMaxRounds
	r.setState(StateDone)
	r.verboseLog.LogInfo("max tool rounds exceeded")
	out <- ui.StreamEvent{Type: ui.StreamError, Text: "max tool rounds exceeded"}
	out <- ui.StreamEvent{Type: ui.StreamDone}
}

// runRoundCapWrapUp executes one final synthesis stream after a subagent
// exhausts maxRounds. It keeps req.Tools intact (avoiding Anthropic 400s on
// tool_use history and preserving the prompt KV cache), resets OpenAI
// Responses chaining so preceding function_call_output items are not dropped by
// TrimInputForChaining, attaches the wrap-up prompt onto a cloned trailing
// RoleUser message (keeping persisted FunctionResponse messages pure for ATIF),
// and ignores any returned tool calls in Go so no orphan FunctionCall enters
// history.
func (r *Runner) runRoundCapWrapUp(
	ctx context.Context,
	gen provider.ContentGenerator,
	out chan<- ui.StreamEvent,
	maxRounds int,
	turnReply *strings.Builder,
) {
	r.resetResponseChain()
	r.prepareContext(ctx, out)

	req := r.enforceRequestBudget(r.buildGenerateRequest(), out)
	msgs := make([]provider.Message, len(req.Messages))
	copy(msgs, req.Messages)
	if n := len(msgs); n > 0 && msgs[n-1].Role == provider.RoleUser && len(msgs[n-1].Parts) > 0 {
		lastParts := append([]provider.Part(nil), msgs[n-1].Parts...)
		if lastParts[len(lastParts)-1].Text != "" {
			lastParts[len(lastParts)-1].Text += "\n\n" + r.roundCapWrapUpPrompt
		} else {
			lastParts = append(lastParts, provider.Part{Text: r.roundCapWrapUpPrompt})
		}
		msgs[n-1].Parts = lastParts
	} else {
		msgs = append(msgs, provider.Message{
			Role:  provider.RoleUser,
			Parts: []provider.Part{{Text: r.roundCapWrapUpPrompt}},
		})
	}
	req.Messages = msgs

	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordHarnessMessage(r.roundCapWrapUpPrompt)
	}

	rawEstimatedInput := estimateMessageTokens(req.Messages) +
		contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
	r.storeLastRequest(req)
	prefixObs, obsErr := r.observeRoundPrefix(req)
	if obsErr != nil {
		r.verboseLog.LogError(obsErr)
		return
	}

	currentModel := r.Model()
	currentProvider := r.activeProviderID()
	currentMode := r.InteractionMode().String()
	hardBudget := 0
	if tokens, hard := config.ResolveThinkingBudget(r.settingsSnapshot(), currentProvider, currentModel); hard {
		hardBudget = tokens
	}

	streamCtx, cancelStream := context.WithCancel(ctx)
	roundStart := time.Now()
	respCh, err := gen.GenerateContentStream(streamCtx, req)
	if err != nil {
		cancelStream()
		r.verboseLog.LogError(err)
		if r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("subagent_round_cap", map[string]any{
				"max_rounds":        maxRounds,
				"wrap_up_succeeded": false,
			})
		}
		return
	}

	res, streamErr := r.consumeStreamWithOptions(streamCtx, respCh, out, hardBudget, true)
	cancelStream()
	if streamErr != nil {
		if errors.Is(streamErr, errThinkingBudgetExceeded) {
			r.recordAbortedRoundUsage(req, currentProvider, currentModel, currentMode, res.Reasoning)
		}
		r.verboseLog.LogError(streamErr)
		if r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("subagent_round_cap", map[string]any{
				"max_rounds":        maxRounds,
				"wrap_up_succeeded": false,
			})
		}
		return
	}

	modelText := res.Text
	streamUsage := res.Usage
	uKey := usageKey{provider: currentProvider, model: currentModel, mode: currentMode, agentType: r.agentKind()}
	inTok := 0
	outTok := 0
	cachedTok := 0
	reasoningTok := 0
	costUSD := 0.0
	costKnown := false
	usageEstimated := false
	if streamUsage != nil {
		r.metrics.recordTurnUsage(uKey, *streamUsage)
		if streamUsage.InputTokens > 0 {
			r.contextManager().ObserveUsage(rawEstimatedInput, streamUsage.InputTokens)
		}
		inTok = streamUsage.InputTokens
		outTok = streamUsage.OutputTokens
		cachedTok = streamUsage.CachedTokens
		reasoningTok = streamUsage.ReasoningTokens
		costUSD = streamUsage.CostUSD
		costKnown = streamUsage.CostKnown
	} else {
		usageEstimated = true
		inTok = estimateMessageTokens(req.Messages)
		if modelText != "" {
			outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: modelText}})
		}
		r.metrics.recordTurnUsage(uKey, provider.Usage{InputTokens: inTok, OutputTokens: outTok})
	}
	if !res.FirstChunkAt.IsZero() && !res.LastChunkAt.IsZero() {
		genTok := generatedTokensForDecode(streamUsage, modelText, res.Reasoning, nil, nil)
		r.metrics.recordDecode(genTok, res.LastChunkAt.Sub(res.FirstChunkAt))
	}

	roundTelemReasoning := ""
	if config.SessionsRecordReasoning(r.settingsSnapshot(), nil) {
		roundTelemReasoning = res.Reasoning
	}
	roundTelem := &session.RoundTelemetry{
		Provider:         currentProvider,
		Model:            currentModel,
		Mode:             currentMode,
		AgentKind:        r.agentKind(),
		InputTokens:      inTok,
		OutputTokens:     outTok,
		CachedTokens:     cachedTok,
		ReasoningTokens:  reasoningTok,
		CostUSD:          costUSD,
		CostKnown:        costKnown,
		UsageEstimated:   usageEstimated,
		LatencyMs:        time.Since(roundStart).Milliseconds(),
		LLMCalls:         1,
		HadReasoning:     res.HadReasoning,
		Reasoning:        roundTelemReasoning,
		FinishReason:     res.FinishReason,
		SystemPromptHash: prefixObs.SystemHash,
		ToolsHash:        prefixObs.ToolsHash,
	}
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
		roundTelem.EstimateScale = mgr.EstimateScale()
	}
	if prefixObs.Broken {
		roundTelem.PrefixBreak = prefixObs.BreakIndex
		roundTelem.PrefixBreakReason = prefixObs.Reason
	}

	wrapUpSucceeded := strings.TrimSpace(modelText) != ""
	if wrapUpSucceeded {
		turnReply.WriteString(modelText)
		replayReasoning := ""
		if req.KeepReasoningHistory {
			replayReasoning = res.Reasoning
		}
		currentWire := config.ResolveProviderWireFormat(r.settingsSnapshot(), currentProvider)
		r.appendModelMessageWithReasoning(modelText, replayReasoning, nil, currentProvider, currentModel, currentWire, roundTelem)
	} else if r.sessionRecorder != nil {
		r.sessionRecorder.RecordModelMessage("", nil, roundTelem)
	}

	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordEvent("subagent_round_cap", map[string]any{
			"max_rounds":         maxRounds,
			"wrap_up_succeeded":  wrapUpSucceeded,
			"ignored_tool_calls": len(res.ToolCalls),
		})
	}
}

// prepareContext applies the local-context defenses (ejection, masking, and
// over-budget compression) to history before each generate request. It runs at
// the top of every tool round, so it acts as both the pre-turn and post-tool
// hook. Defenses degrade gracefully: on error the runner proceeds with whatever
// history PrepareTurn returns. A nil ContextManager makes this a no-op.
//
// out, when non-nil, receives one line naming a compression failure. A rejected
// summarizer request (a malformed replayed tool call, an over-window
// summarizer prompt) used to be a slog line only, so the user saw a session
// that simply stopped shrinking and then started failing.
func (r *Runner) prepareContext(ctx context.Context, out chan<- ui.StreamEvent) {
	mgr := r.contextManager()
	if mgr == nil {
		return
	}
	// Snapshot under the lock, run PrepareTurn (which may do network I/O for
	// compression) off-lock, then publish the result under the lock. Keeping the
	// critical sections to header reads/writes avoids holding historyMu across I/O.
	r.historyMu.RLock()
	current := r.history
	counter := r.turnCounter
	r.historyMu.RUnlock()

	prepared, rep, err := mgr.PrepareTurnWithReport(ctx, current, counter)

	r.historyMu.Lock()
	r.turnCounter++
	if prepared != nil {
		r.history = prepared
	}
	r.historyMu.Unlock()
	if rep.Compressed {
		r.recordCompressionOutcome(prepared, rep.CompressionInfo, "auto")
		r.refreshSystemAtRebuild("compression")
	} else if reason := rep.PrimaryBreakReason(); reason != "" {
		r.prefixDet.noteExpectedBreak(reason)
	}
	if err != nil {
		// PrepareTurn already logged; proceed with the (best-effort) history.
		// The latch means this fires once: after it, Compress takes the
		// truncation-only path and returns no error.
		if out != nil {
			ev := ui.StreamEvent{
				Type: ui.StreamInfo,
				Text: fmt.Sprintf("Context compression failed: %v. Falling back to truncation for this session.\n", err),
			}
			// Never block a cancelled turn on a consumer that has stopped
			// reading; the failure is already in the log.
			select {
			case <-ctx.Done():
			case out <- ev:
			}
		}
		return
	}
	r.syncContextGauge()
}

// SetContextManager swaps the active context manager. It is called after a
// provider change so local-context defenses match the new wire format: a nil
// manager (e.g. switching to openai-responses) makes context management a pure
// pass-through.
func (r *Runner) SetContextManager(mgr *contextmgmt.Manager) {
	if mgr != nil {
		mgr.SetRequestOverheadFn(r.currentRequestOverhead)
	}
	r.ctxMgrMu.Lock()
	r.ctxMgr = mgr
	r.ctxMgrMu.Unlock()
	// A model/provider switch builds a fresh manager; reset anyway so a
	// reused instance does not keep a prior summarizer-failure latch or stale
	// tokenizer calibration.
	mgr.ResetCompressionFailure()
	mgr.ResetCalibration()
	// Before the first turn reports provider InputTokens (e.g. immediately
	// after --resume), re-sync the context gauge so the footer reflects the
	// manager's cold-start tokenizer scale (such as Opus 5.5's 1.5x).
	if r.metrics != nil && r.metrics.snapshot().LastInputTokens == 0 {
		r.syncContextGauge()
	}
}

// SeedCalibrationFromRecord seeds the active context manager's tokenizer
// calibration from the latest round in rec that ran against the same provider
// and model. When a session is resumed on the same endpoint, turn one keeps the
// learned ratio instead of dropping back to a cold-start guess.
func (r *Runner) SeedCalibrationFromRecord(rec *session.ConversationRecord) {
	if r == nil || rec == nil {
		return
	}
	mgr := r.contextManager()
	if mgr == nil || !mgr.Enabled() {
		return
	}
	activeProv := config.NormalizeProviderID(r.activeProviderID())
	activeModel := strings.TrimSpace(r.Model())
	if activeModel == "" {
		return
	}
	for i := len(rec.Messages) - 1; i >= 0; i-- {
		rnd := rec.Messages[i].Round
		if rnd == nil || rnd.EstimateScale <= 0 {
			continue
		}
		if config.NormalizeProviderID(rnd.Provider) == activeProv && strings.TrimSpace(rnd.Model) == activeModel {
			mgr.SeedCalibration(rnd.EstimateScale)
			r.syncContextGauge()
			return
		}
	}
}

func (r *Runner) currentRequestOverhead() int {
	raw := int(r.cachedRawOverhead.Load())
	if raw <= 0 {
		r.modelMu.RLock()
		sys := r.system
		toolsDisabled := r.toolsDisabled
		r.modelMu.RUnlock()
		var decls []provider.ToolDeclaration
		if !toolsDisabled {
			decls = r.toolRegistry().ListDeclarationsForMode(r.InteractionMode())
		}
		raw = contextmgmt.EstimateRequestOverhead(sys, decls)
		if raw > 0 {
			r.cachedRawOverhead.Store(int64(raw))
		}
	}
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() && raw > 0 {
		scale := mgr.EstimateScale()
		if scale > 1.0 {
			return int(math.Ceil(float64(raw) * scale))
		}
	}
	return raw
}

func (r *Runner) recordCompressionOutcome(history []provider.Message, info contextmgmt.CompressionInfo, reason string) {
	if r.sessionRecorder == nil {
		return
	}
	r.sessionRecorder.RecordEvent("compression", map[string]any{
		"reason":          reason,
		"status":          int(info.Status),
		"original_tokens": info.OriginalTokenCount,
		"new_tokens":      info.NewTokenCount,
		"chunks_dropped":  info.ChunksDropped,
		"kept_messages":   info.KeptCount,
	})
	if info.Status == contextmgmt.Compressed && info.Summary != "" {
		r.sessionRecorder.RecordCompaction(info.Summary, info.KeptCount, reason)
		return
	}
	r.recordHistoryCompactionMarker(history, reason)
}

func (r *Runner) recordHistoryCompactionMarker(history []provider.Message, reason string) {
	if r.sessionRecorder == nil || len(history) == 0 {
		return
	}
	if summary, ok := contextmgmt.ExtractCompactedSummary(history); ok {
		r.sessionRecorder.RecordCompaction(summary, len(history)-2, reason)
		return
	}
	r.sessionRecorder.RecordCompaction("", len(history), reason)
}

func (r *Runner) contextManager() *contextmgmt.Manager {
	r.ctxMgrMu.RLock()
	defer r.ctxMgrMu.RUnlock()
	return r.ctxMgr
}

func (r *Runner) estimateFn() contextmgmt.EstimateFn {
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
		return mgr.EstimateTokens
	}
	return contextmgmt.EstimateTokens
}

func (r *Runner) estimateMessages(messages []provider.Message) int {
	est := r.estimateFn()
	total := 0
	for i := range messages {
		total += est(messages[i].Parts)
	}
	return total
}

func (r *Runner) estimateRequestOverhead(system string, decls []provider.ToolDeclaration) int {
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
		return mgr.EstimateOverhead(system, decls)
	}
	return contextmgmt.EstimateRequestOverhead(system, decls)
}

// enforceRequestBudget executes the pre-flight budget ladder before sending a request.
// It counts system instruction, tool declarations, and reserved response tokens,
// and truncates or caps history to ensure the outbound request fits the model window.
func (r *Runner) enforceRequestBudget(req *provider.GenerateRequest, out chan<- ui.StreamEvent) *provider.GenerateRequest {
	if req == nil {
		return req
	}
	mgr := r.contextManager()
	if mgr == nil || !mgr.Enabled() {
		return req
	}
	rawOverhead := contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
	if rawOverhead > 0 {
		r.cachedRawOverhead.Store(int64(rawOverhead))
	}
	overhead := r.estimateRequestOverhead(req.SystemInstruction, req.Tools)
	target := mgr.MessageBudget(overhead)
	if target <= 0 {
		return req
	}
	est := r.estimateFn()
	if r.estimateMessages(req.Messages) <= target {
		return req
	}

	r.historyMu.Lock()
	res := contextmgmt.TruncateHistoryToFit(r.history, target, est)
	if res.DroppedCount > 0 {
		r.history = res.NewHistory
		if r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("truncation", map[string]any{
				"dropped_count":   res.DroppedCount,
				"new_token_count": res.NewTokenCount,
				"target_tokens":   target,
			})
		}
	}

	cappedCount := 0
	if res.NewTokenCount > target {
		cappedCount = r.capOversizedHistoryLocked(target)
		if cappedCount > 0 && r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("capping", map[string]any{
				"capped_count":  cappedCount,
				"target_tokens": target,
			})
		}
	}
	r.historyMu.Unlock()

	if res.DroppedCount == 0 && cappedCount == 0 {
		return req
	}
	if res.DroppedCount > 0 {
		r.historyMu.RLock()
		snap := append([]provider.Message(nil), r.history...)
		r.historyMu.RUnlock()
		r.recordHistoryCompactionMarker(snap, "truncation")
	}
	r.refreshSystemAtRebuild("truncation")

	var infoText string
	switch {
	case res.DroppedCount > 0 && cappedCount > 0:
		infoText = fmt.Sprintf("Context budget exceeded: dropped %d oldest message(s) and capped %d oversized message(s) to fit model window.", res.DroppedCount, cappedCount)
	case res.DroppedCount > 0:
		infoText = fmt.Sprintf(requestBudgetDroppedFmt, res.DroppedCount)
	case cappedCount > 0:
		infoText = fmt.Sprintf("Context budget exceeded: capped %d oversized message(s) with file offload to fit model window.", cappedCount)
	}

	if out != nil && infoText != "" {
		out <- ui.StreamEvent{
			Type: ui.StreamInfo,
			Text: infoText,
		}
	}
	r.syncContextGauge()
	return r.buildGenerateRequest()
}

// capOversizedHistoryLocked is the last budget rung, for when dropping whole
// turns cannot fit the window because the current turn itself is too large.
// It returns how many messages were capped. Callers must hold historyMu.
func (r *Runner) capOversizedHistoryLocked(target int) int {
	capRes, err := contextmgmt.CapOversizedMessages(r.history, target, r.estimateFn(), "", r.CurrentSessionID())
	if err != nil {
		slog.Warn("context: capping oversized messages failed", "target_tokens", target, "error", err)
		return 0
	}
	if capRes.CappedCount > 0 {
		r.history = capRes.NewHistory
	}
	return capRes.CappedCount
}

func (r *Runner) buildGenerateRequest() *provider.GenerateRequest {
	r.modelMu.RLock()
	model := r.model
	system := r.system
	toolsDisabled := r.toolsDisabled
	r.modelMu.RUnlock()
	settings := r.settingsSnapshot()
	providerID := r.activeProviderID()
	r.historyMu.RLock()
	messages := append([]provider.Message(nil), r.history...)
	r.historyMu.RUnlock()
	messages, trimmed := trimTrailingModelText(messages)
	if trimmed > 0 {
		r.prefixDet.noteExpectedBreak("trailing-model-trim")
		slog.Warn("request: dropped trailing assistant text; a request must end on a user or tool message",
			"count", trimmed, "provider", providerID, "model", model)
	}
	targetWire := config.ResolveProviderWireFormat(settings, providerID)
	messages = provider.FilterHistoryForTarget(messages, providerID, model, targetWire)
	if notice, ok := r.takeScratchpadClearedNotice(); ok {
		if n := len(messages); n > 0 && messages[n-1].Role == provider.RoleUser && len(messages[n-1].Parts) > 0 {
			lastParts := append([]provider.Part(nil), messages[n-1].Parts...)
			if lastParts[len(lastParts)-1].Text != "" {
				lastParts[len(lastParts)-1].Text += "\n\n" + notice
			} else {
				lastParts = append(lastParts, provider.Part{Text: notice})
			}
			messages[n-1].Parts = lastParts
		} else {
			messages = append(messages, provider.Message{
				Role:  provider.RoleUser,
				Parts: []provider.Part{{Text: notice}},
			})
		}
	}
	var reqTools []provider.ToolDeclaration
	if !toolsDisabled {
		reqTools = r.toolRegistry().ListDeclarationsForMode(r.InteractionMode())
	}
	req := &provider.GenerateRequest{
		Model:             model,
		SystemInstruction: system,
		Messages:          messages,
		Tools:             reqTools,
	}
	if settings != nil {
		if inst := settings.ProviderInstance(providerID); inst != nil {
			if mc, ok := config.LookupModelConfig(inst, model); ok {
				if mc.MaxOutputTokens != nil && *mc.MaxOutputTokens > 0 {
					req.ModelMaxOutputTokens = *mc.MaxOutputTokens
				}
				if targetWire == config.WireFormatAnthropic {
					req.ModelThinkingTypes = mc.ThinkingTypes
					req.ModelSupportedEfforts = mc.ReasoningEfforts
				}
			}
		}
	}
	// Resolve temperature against the live model so mid-session model changes
	// (mode routing) apply the right sampling without rebuilding the generator.
	req.Temperature = config.ResolveEffectiveTemperature(settings, providerID, model)
	keepReasoning, _, templateKwargs := config.ResolveReasoningHistory(settings, providerID, model)
	req.KeepReasoningHistory = keepReasoning
	req.ChatTemplateKwargs = templateKwargs
	// Resolve adaptive/fixed reasoning defaults per round so a mid-session
	// model or /reasoning change takes effect on the very next request; see
	// config.ResolveReasoningRequest for the precedence order.
	if resolution := config.ResolveReasoningRequest(settings, providerID, model, r.reasoningEffortOverride); resolution != nil {
		req.Reasoning = &provider.ReasoningRequest{Effort: resolution.Effort, Enabled: resolution.Enabled}
	}
	// Ask for readable reasoning text whenever reasoning is actually enabled for
	// this round, not only when the thinking box happens to be visible. The UI
	// infers "Thinking…" from arriving reasoning deltas, so gating the request on
	// display made the status label lie whenever the box was collapsed, and made
	// Ctrl+T mutate the request body instead of just toggling a view. This costs
	// nothing: both Gemini and OpenAI bill the full reasoning trace whether or
	// not the summary is returned. ResolveShowThinking is kept as an additional
	// trigger so a model with no reasoning rule (config.ModelReasoningRule
	// matches families, not every id) does not lose thoughts it receives today.
	req.IncludeThoughts = config.ResolveShowThinking(settings, providerID, model) ||
		req.Reasoning.ProducesReasoning()
	// Advertise any configured budget on every request, whether or not it is
	// also enforced client-side: a server that enforces it natively steers the
	// model into wrapping up mid-generation, which is always better than
	// cutting a stream after the fact.
	budgetTokens, _ := config.ResolveThinkingBudget(settings, providerID, model)
	req.ThinkingBudgetTokens = budgetTokens
	if note, ok := r.peekThinkingCut(); ok {
		req.Messages = append(req.Messages, provider.Message{
			Role:  provider.RoleUser,
			Parts: []provider.Part{{Text: note}},
		})
		req.IncludeThoughts = false
		req.ThinkingBudgetTokens = 0
		if effort, mandatory := mandatoryThinkingRetryEffort(settings, providerID, model); mandatory {
			if effort != "" {
				req.Reasoning = &provider.ReasoningRequest{Effort: effort, Enabled: true}
			}
		} else {
			req.SuppressThinking = true
		}
	}
	effectiveMaxOut := 0
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		effectiveMaxOut = int(*req.MaxOutputTokens)
	} else if req.ModelMaxOutputTokens > 0 {
		effectiveMaxOut = req.ModelMaxOutputTokens
	} else if targetWire == config.WireFormatAnthropic {
		effectiveMaxOut = provider.AnthropicDefaultMaxTokens
	}
	if effectiveMaxOut > 0 {
		if mgr := r.contextManager(); mgr != nil && mgr.ContextLimit() > 0 {
			estIn := r.estimateMessages(req.Messages) + r.estimateRequestOverhead(req.SystemInstruction, req.Tools)
			clamped := provider.ClampMaxOutputTokens(mgr.ContextLimit(), estIn, effectiveMaxOut)
			if clamped > 0 && clamped < effectiveMaxOut {
				v := int32(clamped)
				req.MaxOutputTokens = &v
			}
		}
	}
	return req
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

// observeRoundPrefix records the outbound request's prefix fingerprint, logs
// any break, and enforces sagittarius.debug.assertPromptCache when enabled.
func (r *Runner) observeRoundPrefix(req *provider.GenerateRequest) (prefixObservation, error) {
	obs := r.prefixDet.observe(req)
	if !obs.Broken {
		return obs, nil
	}
	r.metrics.recordCacheBreak(obs.Round, obs.Reason, obs.BreakIndex)
	if obs.Unexpected {
		slog.Warn("unexpected prompt cache prefix break",
			"round", obs.Round, "reason", obs.Reason, "position", obs.BreakIndex)
		if config.ResolveAssertPromptCache(r.settingsSnapshot()) {
			return obs, fmt.Errorf("prompt cache assertion failed on round %d: %s at position %d",
				obs.Round, obs.Reason, obs.BreakIndex)
		}
	} else {
		slog.Debug("prompt cache prefix break",
			"round", obs.Round, "reason", obs.Reason, "position", obs.BreakIndex)
	}
	return obs, nil
}

// MarkSystemInstructionDirty records that MEMORY.md was modified by save_memory
// so the next rebuild point re-reads it from disk without breaking the prompt
// prefix cache mid-task.
func (r *Runner) MarkSystemInstructionDirty() {
	r.modelMu.Lock()
	r.systemDirty = true
	r.modelMu.Unlock()
}

func (r *Runner) flushDirtyMemoryIfNeeded() {
	r.modelMu.RLock()
	dirty := r.systemDirty
	r.modelMu.RUnlock()
	if !dirty {
		return
	}
	var memory string
	var files []string
	var err error
	if r.isolated {
		memory, files, err = DiscoverIsolatedSystemInstructionAndFilesWithHost(r.workDir, r.hostOrLocal())
	} else {
		memory, files, err = DiscoverSystemInstructionAndFilesWithHostAndDir(r.workDir, r.ProjectDirName(), r.hostOrLocal())
	}
	if err != nil {
		slog.Warn("system: failed to reload dirty memory at rebuild point", "error", err)
		return
	}
	r.modelMu.Lock()
	r.memory = memory
	r.loadedMemoryFiles = files
	r.systemDirty = false
	r.modelMu.Unlock()
}

// refreshSystemAtRebuild flushes any deferred model-initiated system updates
// (scratchpad, save_memory) at a natural cache-miss boundary and notes the
// expected prefix break reason.
func (r *Runner) refreshSystemAtRebuild(reason string) {
	if reason != "" {
		r.prefixDet.noteExpectedBreak(reason)
	}
	r.applyModeSystemSuffix()
}

// rebuildSystem recomposes the base prompt (personality + memory) and then the
// full system instruction (base + mode suffix). Call it whenever the model,
// provider, settings, mode, or memory change.
func (r *Runner) rebuildSystem() {
	r.rebuildBasePrompt()
	r.applyModeSystemSuffix()
}

func (r *Runner) maxToolRounds() int {
	if r.maxToolRoundsOverride != nil {
		return *r.maxToolRoundsOverride
	}
	return config.ResolveMaxToolRounds(r.sagittariusSettings(), tools.MaxToolRounds)
}

// loadStoredCustomPrompt is the production custom prompt loader. It resolves
// the store on each call so SAGITTARIUS_HOME is honored; it runs only when the
// selected name changes or on an explicit reload, never per round.
func loadStoredCustomPrompt(name string) (string, error) {
	store, err := customprompt.DefaultStore()
	if err != nil {
		return "", err
	}
	return store.Load(name)
}

// customPromptBodyFor returns the cached text of the named custom prompt,
// loading it when the name differs from the cached one. A load failure is
// cached as "" so the built-in prompt is used and the warning fires once per
// name, not on every rebuild. The file read happens outside modelMu.
func (r *Runner) customPromptBodyFor(name string) string {
	r.modelMu.RLock()
	cached := r.customPromptCached && r.customPromptName == name
	body := r.customPromptBody
	r.modelMu.RUnlock()
	if cached {
		return body
	}

	var notice string
	if name != "" {
		var err error
		body, err = r.loadCustomPrompt(name)
		if err != nil {
			body = ""
			slog.Warn("system prompt: custom prompt unavailable, using built-in prompt", "name", name, "error", err)
			notice = fmt.Sprintf("Custom system prompt %q could not be loaded (%v). Using the built-in prompt.", name, err)
		}
	} else {
		body = ""
	}

	r.modelMu.Lock()
	r.customPromptName = name
	r.customPromptBody = body
	r.customPromptCached = true
	if notice != "" {
		r.customPromptNotice = notice
	}
	r.modelMu.Unlock()
	return body
}

// takeCustomPromptNotice returns and clears the pending fallback warning.
func (r *Runner) takeCustomPromptNotice() string {
	r.modelMu.Lock()
	defer r.modelMu.Unlock()
	n := r.customPromptNotice
	r.customPromptNotice = ""
	return n
}

// SystemPrompt returns the runner's currently composed system instruction.
func (r *Runner) SystemPrompt() string {
	if r == nil {
		return ""
	}
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return r.system
}

// ActiveCustomPrompt returns the name of the custom prompt in the current
// system instruction, or "" when a built-in prompt is in use (including the
// fallback after a failed load).
func (r *Runner) ActiveCustomPrompt() string {
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	if r.systemPromptOverride != "" || r.customPromptBody == "" {
		return ""
	}
	return r.customPromptName
}

// EffectivePersonaPreset returns the live resolved system-prompt preset or
// custom prompt name for the runner's current (provider, model).
func (r *Runner) EffectivePersonaPreset() string {
	if r == nil {
		return ""
	}
	return config.EffectiveSystemPromptID(r.settingsSnapshot(), r.activeProviderID(), r.Model())
}

// SyncRecorderPersonaPreset updates the session recorder's in-memory
// PersonaPreset so child subagents and rotated sessions reflect mid-session
// system-prompt or provider/model persona changes.
func (r *Runner) SyncRecorderPersonaPreset() {
	if r == nil || r.sessionRecorder == nil {
		return
	}
	r.sessionRecorder.SetPersonaPreset(r.EffectivePersonaPreset())
}

// rebuildBasePrompt resolves the custom prompt or the personality and variant
// for the live (provider, model), builds the prompt with an honest identity
// line, and concatenates the AGENTS.md memory. The result is stored in
// systemBase (mode suffix is appended separately by applyModeSystemSuffix).
func (r *Runner) rebuildBasePrompt() {
	r.flushDirtyMemoryIfNeeded()
	if r.systemPromptOverride != "" {
		r.modelMu.Lock()
		r.systemBase = r.systemPromptOverride
		r.modelMu.Unlock()
		return
	}

	r.modelMu.RLock()
	model := r.model
	memory := r.memory
	toolsDisabled := r.toolsDisabled
	r.modelMu.RUnlock()

	settings := r.settingsSnapshot()
	providerID := r.activeProviderID()

	toolNames := r.toolDeclarationNames()
	customBody := r.customPromptBodyFor(config.ResolveCustomPrompt(settings, providerID, model))
	base := prompt.Build(prompt.Options{
		CustomBody:    customBody,
		ToolsDisabled: toolsDisabled,
		Personality:   prompt.Personality(config.ResolvePersonality(settings, providerID, model)),
		Variant:       prompt.Variant(config.ResolveVariant(settings, providerID, model)),
		Identity: prompt.Identity{
			Model:        model,
			ProviderName: r.providerDisplayName(providerID),
		},
		ToolNames:      toolNames,
		Interactive:    r.interactive,
		IsGitRepo:      isGitRepoWithHost(r.workDir, r.hostOrLocal()),
		OS:             r.hostOS(),
		EditEnabled:    containsString(toolNames, tools.EditToolName),
		SymbolsEnabled: containsString(toolNames, tools.FindSymbolToolName),
		MemoryEnabled:  containsString(toolNames, tools.SaveMemoryToolName),
		// Resolved from the live registry rather than settings so a /settings
		// toggle or a subagent's OmitSessionTools registry cannot leave the
		// prompt teaching a tool the model has no way to call (AD-074, AD-078).
		ScratchpadEnabled: containsString(toolNames, tools.UpdateScratchpadToolName),
		WaitUntilEnabled:  containsString(toolNames, tools.WaitUntilToolName),
		SkillsAvailable:   containsString(toolNames, tools.ActivateSkillToolName) && r.skillCount() > 0,
		TaskEnabled:       containsString(toolNames, tools.TaskToolName),
		CodeTaskEnabled:   containsString(toolNames, tools.CodeTaskToolName),
		Environment:       r.environment(),
	})

	if memory = strings.TrimSpace(memory); memory != "" {
		base = strings.TrimRight(base, "\n") + "\n\n" + memory
	}

	r.modelMu.Lock()
	r.systemBase = base
	r.modelMu.Unlock()
}

func (r *Runner) applyModeSystemSuffix() {
	r.modelMu.RLock()
	dirty := r.systemDirty
	toolsEnabled := !r.toolsDisabled
	r.modelMu.RUnlock()
	if dirty {
		r.rebuildBasePrompt()
	}
	if r.systemPromptOverride != "" {
		r.modelMu.Lock()
		r.system = r.systemBase
		r.modelMu.Unlock()
		r.cachedRawOverhead.Store(0)
		return
	}

	suffix := modes.SystemPromptSuffixWithTools(r.InteractionMode(), r.sagittariusSettings(), toolsEnabled)
	// Only inject the interrogation directive while actively grilling. Paused
	// sessions must not steer the model to keep asking questions, and
	// summarizing/complete sessions are past the interview phase.
	if g := r.Grill(); g != nil && g.Status == grill.StatusActive {
		suffix = appendDirective(suffix, grill.Directive(g.Topic, r.grillDirectiveConfig()))
	}
	// A subagent's charter tells it what it is and what it may touch. It comes
	// before constraints so a standing constraint still has the last word.
	suffix = appendDirective(suffix, r.subagentCharter)
	// The scratchpad is the model's own note, so it sits below the charter (which
	// says what the model is) and above constraints (which outrank everything).
	// syncRenderedScratchpad copies live -> rendered at every rebuild point.
	if pad := r.syncRenderedScratchpad(); pad != "" && toolsEnabled && r.scratchpadToolRegistered() {
		suffix = appendDirective(suffix, renderScratchpadDirective(pad))
	}
	// Standing session constraints go last (highest recency) in the suffix,
	// which is itself appended after systemBase (personality prompt + memory),
	// so they are the final text the model reads and outrank the mode suffix,
	// the grill directive, and the tool-invocation mandate baked into systemBase.
	if constraints := r.Constraints(); len(constraints) > 0 {
		suffix = appendDirective(suffix, renderConstraintsDirective(constraints))
	}

	// Add the read-only gate directive if the durable posture is active.
	r.modelMu.RLock()
	roPosture := r.readOnlyPosture
	sideQuestion := r.sideQuestion
	r.modelMu.RUnlock()

	if roPosture {
		if toolsEnabled {
			suffix = appendDirective(suffix, "**CRITICAL:** You are currently in READ-ONLY INSPECTION MODE. Mutating tools (writing files, making configuration changes, running non-inspection shell commands) are disabled and will be rejected. You MUST NOT attempt to use them. A text-only report of your findings is a correct and complete turn. If the user asks for a change, tell them to run `/readonly off` (or switch to agent mode, which lifts it) — this posture is set deliberately and does not clear on its own. Never tell them to restart.")
		} else {
			suffix = appendDirective(suffix, "**CRITICAL:** You are currently in READ-ONLY INSPECTION MODE. Report findings from the supplied context only and do not propose mutating actions unless the user runs `/readonly off` (or switches to agent mode).")
		}
	}
	if sideQuestion {
		suffix = appendDirective(suffix, prompt.SideQuestionSuffix())
	}

	r.modelMu.Lock()
	base := r.systemBase
	if suffix != "" {
		base = strings.TrimRight(base, "\n") + "\n\n" + suffix
	}
	r.system = base
	r.modelMu.Unlock()
	r.cachedRawOverhead.Store(0)
}

// appendDirective joins a system-prompt directive onto an accumulating suffix,
// keeping one blank line between sections and treating an empty directive as a
// no-op so every call site reads the same.
func appendDirective(suffix, directive string) string {
	if directive == "" {
		return suffix
	}
	if suffix == "" {
		return directive
	}
	return strings.TrimRight(suffix, "\n") + "\n\n" + directive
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

// toolDeclarationNames lists the wire names of the registered tools for the
// prompt's "Available Tools" section.
func (r *Runner) toolDeclarationNames() []string {
	if !r.toolsEnabled() {
		return nil
	}
	decls := r.toolRegistry().ListDeclarationsForMode(r.InteractionMode())
	names := make([]string, 0, len(decls))
	for _, d := range decls {
		if d.Name != "" {
			names = append(names, d.Name)
		}
	}
	return names
}

// containsString reports whether target is present in list.
func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

// isGitRepo reports whether dir (or an ancestor) contains a .git entry.
// environment returns the session's environment snapshot, capturing it on
// first use. Later rebuilds (memory flush, model switch) reuse it so the
// system prompt, which is the provider cache prefix, stays byte-identical.
// Host returns the execution Host bound to this runner, or LocalHost when unset.
func (r *Runner) Host() tools.Host {
	return r.hostOrLocal()
}

func (r *Runner) hostOrLocal() tools.Host {
	if r != nil && r.workspace != nil {
		return r.workspace.Host()
	}
	if r != nil && r.runtime != nil {
		return r.runtime.Host()
	}
	return tools.LocalHost{}
}

func (r *Runner) hostOS() string {
	r.hostOSOnce.Do(func() {
		r.cachedOS = runtime.GOOS
		h := r.hostOrLocal()
		if !isDefaultLocalHost(h) {
			if info, err := h.Info(context.Background()); err == nil && strings.TrimSpace(info.OS) != "" {
				r.cachedOS = strings.TrimSpace(info.OS)
			}
		}
	})
	return r.cachedOS
}

func (r *Runner) environment() *prompt.Environment {
	r.envOnce.Do(func() {
		if r.env == nil {
			env := captureEnvironmentWithHost(context.Background(), r.workDir, r.hostOrLocal())
			r.env = &env
		}
	})
	return r.env
}

func isGitRepoWithHost(dir string, host tools.Host) bool {
	if host == nil {
		host = tools.LocalHost{}
	}
	dir = strings.TrimSpace(dir)
	for dir != "" {
		if _, err := host.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return false
}

// attachInteractionModeGate wires plan/ask read-only enforcement into the scheduler.
func (r *Runner) attachInteractionModeGate() {
	r.regMu.Lock()
	defer r.regMu.Unlock()
	if r.registry == nil {
		return
	}
	r.mergeSchedulerGrantsLocked()
	r.scheduler = tools.NewScheduler(
		r.registry,
		approvalToPolicy(r.ApprovalMode()),
		r.interactive,
		r.InteractionMode,
		r.workspace,
		r.schedulerOptions()...,
	)
}

// subagentConcurrency resolves the live fan-out cap for the scheduler option.
// It reads the current settings snapshot on every call so a /settings change
// applies to the very next batch with no rebuild.
func (r *Runner) subagentConcurrency() int {
	return config.ResolveSubagentMaxConcurrent(r.sagittariusSettings(), config.DefaultSubagentMaxConcurrent)
}

// schedulerOptions returns the project-boundary and snapshot options shared by
// every scheduler the runner builds. A nil snapshot manager is passed as a nil
// Snapshotter interface (not a typed-nil) so the scheduler's nil check works.
func (r *Runner) schedulerOptions() []tools.SchedulerOption {
	opts := []tools.SchedulerOption{
		tools.WithProjectBoundary(r.projectBoundary),
		tools.WithSubagentConcurrency(r.subagentConcurrency),
	}
	// Batch review (AD-153) belongs to the parent only: children cannot
	// delegate, so they never have a code_task batch to finalize. The cancel
	// registry follows the same rule — a child's scheduler never runs
	// subagent calls, so there is nothing to register.
	if !r.isSubagent() {
		opts = append(opts, tools.WithSubagentBatchFinalizer(r.runBatchReview))
		opts = append(opts, tools.WithSubagentCancelRegistry(r.registerSubagentCancel))
		opts = append(opts, tools.WithSubagentDenialObserver(func(call provider.ToolCall, reasonCode, detail string) {
			if r.sessionRecorder != nil {
				r.sessionRecorder.RecordEvent("subagent_denial", map[string]any{
					"tool":        call.Name,
					"call_id":     call.ID,
					"reason_code": reasonCode,
					"reason":      detail,
				})
			}
		}))
		opts = append(opts, tools.WithShellStdinRegistry(r.registerShellStdin))
	}
	if r.snap != nil {
		opts = append(opts, tools.WithSnapshotter(r.snap))
	}
	opts = append(opts,
		tools.WithSessionGrants(r.initialSessionGrants),
		tools.WithSessionGrantRecorder(func(toolName string) {
			r.rememberSessionGrant(toolName)
			if r.sessionRecorder != nil {
				_ = r.sessionRecorder.RecordSessionGrant(toolName)
			}
		}),
		tools.WithReadOnlyPolicy(r.readOnlyPolicy),
		tools.WithHooks(r.beforeToolHook, r.afterToolHook),
		tools.WithAgentID(r.agentID),
		tools.WithFileState(r.fileState),
	)
	if r.writeLease != nil {
		opts = append(opts, tools.WithWriteLease(*r.writeLease))
	}
	if r.autoDenyConfirmations {
		opts = append(opts, tools.WithAutoDenyConfirmations(btwAutoDenyReason))
	}
	return opts
}

// registerSubagentCancel publishes a subagent call's cancel function for the
// call's lifetime and returns the unregister func the scheduler defers.
func (r *Runner) registerSubagentCancel(callID string, cancel context.CancelCauseFunc) func() {
	r.subagentCancelsMu.Lock()
	r.subagentCancels[callID] = cancel
	r.subagentCancelsMu.Unlock()
	return func() {
		r.subagentCancelsMu.Lock()
		delete(r.subagentCancels, callID)
		r.subagentCancelsMu.Unlock()
	}
}

// CancelSubagent stops one in-flight subagent by its tool call ID (or a
// harness child's derived card ID), leaving its siblings and the turn
// running. It returns false when no such child is running — a settled child's
// entry is already gone, so a stale card cannot cancel a later call that
// happens to reuse the ID space.
func (r *Runner) CancelSubagent(callID string) bool {
	r.subagentCancelsMu.Lock()
	cancel, ok := r.subagentCancels[callID]
	r.subagentCancelsMu.Unlock()
	if !ok {
		return false
	}
	cancel(tools.ErrSubagentCanceledByUser)
	return true
}

// registerShellStdin publishes an in-flight shell tool call's PTYStdin handle
// for the call's lifetime and returns the unregister func the scheduler defers.
func (r *Runner) registerShellStdin(callID string, stdin *tools.PTYStdin) func() {
	r.shellStdinsMu.Lock()
	r.shellStdins[callID] = stdin
	r.shellStdinsMu.Unlock()
	return func() {
		r.shellStdinsMu.Lock()
		delete(r.shellStdins, callID)
		r.shellStdinsMu.Unlock()
	}
}

// WriteShellInput routes keystrokes into the active PTY master for the given
// tool call ID. Returns tools.ErrPTYClosed when the call is not found.
func (r *Runner) WriteShellInput(callID string, p []byte) error {
	r.shellStdinsMu.Lock()
	stdin, ok := r.shellStdins[callID]
	r.shellStdinsMu.Unlock()
	if !ok || stdin == nil {
		return tools.ErrPTYClosed
	}
	_, err := stdin.Write(p)
	return err
}

// SetShellFocus updates the focus state of the shell call's PTY handle.
func (r *Runner) SetShellFocus(callID string, on bool) {
	r.shellStdinsMu.Lock()
	stdin := r.shellStdins[callID]
	r.shellStdinsMu.Unlock()
	if stdin != nil {
		stdin.SetFocused(on)
	}
}

// readOnlyPolicy reports whether the agent should force read-only tool gating.
// It returns PolicyStrict for grill mode, PolicyInspect while the durable
// /readonly posture is set, or PolicyNone otherwise. Nothing else may gate
// tools: the interaction mode owns its own gate, and a posture the user never
// asked for has no way out (see AD-107).
func (r *Runner) readOnlyPolicy() tools.ReadOnlyPolicy {
	g := r.Grill()
	if g != nil && g.Status != grill.StatusSummarizing && g.Status != grill.StatusComplete {
		return tools.PolicyStrict
	}

	r.modelMu.RLock()
	posture := r.readOnlyPosture
	r.modelMu.RUnlock()

	if posture {
		return tools.PolicyInspect
	}

	// A leased subagent writes through write_file and edit, which the lease
	// bounds. Shell cannot be bounded that way, so it stays inspection-only.
	if r.writeLease != nil {
		return tools.PolicyShellInspect
	}

	return tools.PolicyNone
}

// grillDirectiveConfig resolves the interrogation directive tuning from
// sagittarius.grill settings, defaulting Recommend to true (the documented
// default) when unset.
func (r *Runner) grillDirectiveConfig() grill.DirectiveConfig {
	cfg := grill.DirectiveConfig{Recommend: true}
	if s := r.sagittariusSettings(); s != nil && s.Grill != nil {
		if s.Grill.MaxQuestions != nil {
			cfg.MaxQuestions = *s.Grill.MaxQuestions
		}
		if s.Grill.Recommend != nil {
			cfg.Recommend = *s.Grill.Recommend
		}
	}
	return cfg
}

// rememberSessionGrant records a session-wide tool approval in runner state so
// scheduler rebuilds (SetRegistry, attachInteractionModeGate) keep the grant.
func (r *Runner) rememberSessionGrant(toolName string) {
	r.regMu.Lock()
	defer r.regMu.Unlock()
	r.appendInitialSessionGrantLocked(toolName)
}

func (r *Runner) appendInitialSessionGrantLocked(toolName string) {
	for _, g := range r.initialSessionGrants {
		if g == toolName {
			return
		}
	}
	r.initialSessionGrants = append(r.initialSessionGrants, toolName)
}

// mergeSchedulerGrantsLocked copies live scheduler grants into initialSessionGrants
// before rebuilding the scheduler so in-session approvals survive SetRegistry.
func (r *Runner) mergeSchedulerGrantsLocked() {
	if r.scheduler == nil {
		return
	}
	for _, g := range r.scheduler.SessionGrants() {
		r.appendInitialSessionGrantLocked(g)
	}
}

// SnapshotDiff renders the net unified diff of files changed this session,
// optionally filtered by a path substring. Returns "" when snapshots are
// disabled or nothing changed.
func (r *Runner) SnapshotDiff(pathFilter string) (string, error) {
	if r.snap == nil {
		return "", nil
	}
	return r.snap.Diff(pathFilter)
}

// SnapshotUndo reverts the last n recorded file changes and returns the
// restored relative paths. When force is false, files modified externally
// since the agent wrote them refuse to revert with snapshot.ErrExternalModification.
func (r *Runner) SnapshotUndo(n int, force bool) ([]string, error) {
	if r.snap == nil {
		return nil, fmt.Errorf("snapshots are disabled")
	}
	return r.snap.UndoWithOptions(n, snapshot.UndoOptions{Force: force})
}

// SnapshotEnabled reports whether file snapshots are active for this session.
func (r *Runner) SnapshotEnabled() bool {
	return r.snap != nil
}

// Snapshots returns the session's snapshot Manager, or nil when snapshots are
// disabled. Used by the daemon's changes/* handlers and change notifications.
func (r *Runner) Snapshots() *snapshot.Manager {
	return r.snap
}

// HasPendingChanges reports whether any file has a net change this session
// according to the snapshot store. Clients use it to show or hide the diff and
// undo affordances, so /undo and /diff state stays truthful after edits are
// reverted. Always false when snapshots are disabled.
func (r *Runner) HasPendingChanges() bool {
	return len(r.snap.ChangedFiles()) > 0
}

// toolRegistry returns the active tool registry under the registry lock.
func (r *Runner) toolRegistry() *tools.Registry {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	return r.registry
}

// toolScheduler returns the active tool scheduler under the registry lock.
func (r *Runner) toolScheduler() *tools.Scheduler {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	return r.scheduler
}

// streamResult is one model round as assembled from the provider stream.
type streamResult struct {
	ToolCalls    []provider.ToolCall
	Text         string
	ModelParts   []provider.Part
	Usage        *provider.Usage
	HadReasoning bool
	// FinishReason is the provider's abnormal stop reason for this round, or
	// empty after a normal finish.
	FinishReason string
	// Reasoning holds the accumulated thinking text. It is populated only when
	// the client-side thinking budget cut this round short, so the retry can
	// hand the model back what it already worked out.
	Reasoning string
	// FirstChunkAt and LastChunkAt bound the decode window: the arrival of the
	// first and last chunks that carried text, reasoning, or a tool call. A
	// usage-only final chunk is excluded so a provider that reports usage after
	// the reply does not stretch the clock. Both stay zero when the stream had
	// no content, which hides tok/s for a single buffered reply.
	FirstChunkAt time.Time
	LastChunkAt  time.Time
}

// overflowRetryMargin leaves a 10% buffer below the recalibrated message budget
// when retrying after a provider context-overflow error so minor per-message
// framing variance cannot trigger a second 400 on the single retry.
const overflowRetryMargin = 0.90

// overflowReportedLimitSafety mirrors defaultEstimateSafetyFactor when clamping
// against a provider-reported window that is smaller than configured.
const overflowReportedLimitSafety = 0.85

// truncateHistoryForOverflow recalibrates the token estimator when the provider
// reported exact token counts and trims history to fit before a one-shot retry.
// When the error carries no counts, it falls back to halving the message budget.
//
// When the provider reports only its limit, the prompt is known to exceed that
// limit, so limit+1 is used as a lower bound for the actual count. That keeps
// an under-calibrated estimator from computing a target the history already
// "fits" and retrying an unchanged, still-overflowing request.
func (r *Runner) truncateHistoryForOverflow(req *provider.GenerateRequest, rawEstimatedInput int, overErr error, round int, out chan<- ui.StreamEvent) {
	actual, reportedLimit, hasCounts := provider.OverflowTokens(overErr)
	mgr := r.contextManager()
	if hasCounts && mgr != nil && mgr.Enabled() {
		switch {
		case actual > 0:
			mgr.ObserveOverflow(rawEstimatedInput, actual)
		case reportedLimit > 0:
			mgr.ObserveOverflow(rawEstimatedInput, reportedLimit+1)
		}
	}

	r.historyMu.Lock()
	est := r.estimateFn()
	overhead := r.estimateRequestOverhead(req.SystemInstruction, req.Tools)
	target := 0
	if hasCounts && (actual > 0 || reportedLimit > 0) && mgr != nil && mgr.Enabled() {
		budget := mgr.MessageBudget(overhead)
		if reportedLimit > 0 && reportedLimit < mgr.ContextLimit() {
			effectiveBudget := int(float64(reportedLimit)*overflowReportedLimitSafety) - overhead - reservedResponseTokens
			if effectiveBudget < 1 {
				effectiveBudget = 1
			}
			if effectiveBudget < budget {
				budget = effectiveBudget
			}
		}
		target = int(float64(budget) * overflowRetryMargin)
		if target < 1 {
			target = 1
		}
	} else if mgr != nil && mgr.Enabled() {
		target = mgr.MessageBudget(overhead) / 2
	}
	// The provider rejected the current history, so the retry must send less
	// of it. If the estimator still believes everything fits under target,
	// halve the current estimate instead so truncation always makes progress.
	if curEst := r.estimateMessages(r.history); target <= 0 || target >= curEst {
		target = max(1, curEst/2)
	}
	res := contextmgmt.TruncateHistoryToFit(r.history, target, est)
	if res.DroppedCount > 0 {
		r.history = res.NewHistory
	}
	if res.NewTokenCount > target {
		r.capOversizedHistoryLocked(target)
	}
	compactedSnap := append([]provider.Message(nil), r.history...)
	r.historyMu.Unlock()

	if r.sessionRecorder != nil {
		evData := map[string]any{
			"round":         round,
			"target_tokens": target,
			"dropped_count": res.DroppedCount,
		}
		if actual > 0 {
			evData["actual_tokens"] = actual
		}
		if reportedLimit > 0 {
			evData["limit_tokens"] = reportedLimit
		}
		if mgr != nil && mgr.Enabled() {
			evData["estimate_scale"] = mgr.EstimateScale()
		}
		r.sessionRecorder.RecordEvent("context_overflow_retry", evData)
	}
	if res.DroppedCount > 0 {
		r.recordHistoryCompactionMarker(compactedSnap, "overflow")
	}

	r.refreshSystemAtRebuild("truncation")
	if out != nil {
		infoText := "Context length overflow reported by provider. Truncated history and retrying once."
		if actual > 0 && reportedLimit > 0 {
			infoText = fmt.Sprintf("Provider reported %d input tokens (limit %d). Trimmed older history and retrying once.", actual, reportedLimit)
		}
		out <- ui.StreamEvent{
			Type: ui.StreamInfo,
			Text: infoText,
		}
	}
	r.syncContextGauge()
}

// retryTransientFinish reports whether a round that produced no text and no
// tool call should be sent again. retry is true after the backoff, so the
// caller reruns the round. stopped is true when ctx ends during that wait;
// the turn must end without recording the empty reply.
func (r *Runner) retryTransientFinish(
	ctx context.Context,
	out chan<- ui.StreamEvent,
	req *provider.GenerateRequest,
	res streamResult,
	providerID, model, mode string,
	round int,
	retries *int,
) (retry, stopped bool) {
	if !provider.IsTransientFinish(res.FinishReason) ||
		strings.TrimSpace(res.Text) != "" ||
		len(res.ToolCalls) != 0 ||
		*retries >= maxTransientFinishRetries ||
		ctx.Err() != nil {
		return false, false
	}
	*retries++
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordEvent("transient_finish_retry", map[string]any{
			"round":   round,
			"reason":  res.FinishReason,
			"attempt": *retries,
		})
	}
	r.recordAbortedRoundUsage(req, providerID, model, mode, res.Reasoning)
	notice := ui.StreamEvent{
		Type: ui.StreamInfo,
		Text: fmt.Sprintf("Gemini sent back a malformed reply. Retrying (%d/%d).", *retries, maxTransientFinishRetries),
	}
	select {
	case <-ctx.Done():
		return false, true
	case out <- notice:
	}
	backoffFn := r.transientBackoffFn
	if backoffFn == nil {
		backoffFn = transientFinishBackoff
	}
	timer := time.NewTimer(backoffFn(*retries))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, true
	case <-timer.C:
		return true, false
	}
}

// transientFinishBackoff returns the pause before retry attempt n (1-based).
func transientFinishBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return transientFinishBackoffFirst
	}
	return transientFinishBackoffSecond
}

// consumeStream drains one provider stream, forwarding UI events as it goes
// and assembling the round's text, tool calls, parts and usage.
//
// budget, when positive, cuts the round short once the model's reasoning
// passes that many estimated tokens, returning errThinkingBudgetExceeded with
// the reasoning so far. Cancelling ctx is the caller's job: this returns as
// soon as the budget is spent, and the caller must stop the producer.
func (r *Runner) consumeStream(
	ctx context.Context,
	respCh <-chan provider.StreamResponse,
	out chan<- ui.StreamEvent,
	budget int,
) (streamResult, error) {
	return r.consumeStreamWithOptions(ctx, respCh, out, budget, false)
}

func (r *Runner) consumeStreamWithOptions(
	ctx context.Context,
	respCh <-chan provider.StreamResponse,
	out chan<- ui.StreamEvent,
	budget int,
	suppressErrors bool,
) (streamResult, error) {
	var modelText strings.Builder
	var reasoningText strings.Builder
	var res streamResult
	toolsEnabled := r.toolsEnabled()
	watch := newThinkingBudgetWatch(budget)
	var repWatch runawayStreamWatch
	streamDone := false

	fail := func(err error) (streamResult, error) {
		if !suppressErrors {
			out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
		}
		return streamResult{HadReasoning: res.HadReasoning, Reasoning: reasoningText.String()}, err
	}

	for !streamDone {
		select {
		case <-ctx.Done():
			return fail(ctx.Err())
		case resp, ok := <-respCh:
			if !ok {
				streamDone = true
				continue
			}
			if resp.Error != nil {
				if provider.IsContextOverflow(resp.Error) && modelText.Len() == 0 && len(res.ToolCalls) == 0 {
					return streamResult{HadReasoning: res.HadReasoning, Reasoning: reasoningText.String()}, resp.Error
				}
				return fail(resp.Error)
			}
			if resp.RetryNotice != "" {
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordEvent("provider_retry", map[string]any{
						"message": resp.RetryNotice,
					})
				}
				r.verboseLog.LogInfo(resp.RetryNotice)
			}
			if streamChunkHasContent(resp) {
				now := time.Now()
				if res.FirstChunkAt.IsZero() {
					res.FirstChunkAt = now
				}
				res.LastChunkAt = now
			}
			if resp.ReasoningDelta != "" {
				res.HadReasoning = true
				watch.add(resp.ReasoningDelta)
				reasoningText.WriteString(resp.ReasoningDelta)
			}
			if resp.TextDelta != "" {
				modelText.WriteString(resp.TextDelta)
				if repWatch.Add(resp.TextDelta) {
					return streamResult{
						Text:         modelText.String(),
						HadReasoning: res.HadReasoning,
						Reasoning:    reasoningText.String(),
						Usage:        res.Usage,
						FirstChunkAt: res.FirstChunkAt,
						LastChunkAt:  res.LastChunkAt,
						FinishReason: "repetition_loop",
					}, errRunawayRepetition
				}
			}
			if resp.Usage != nil {
				res.Usage = resp.Usage
			}
			if len(resp.ModelParts) > 0 {
				if toolsEnabled {
					res.ModelParts = resp.ModelParts
				} else {
					res.ModelParts = stripFunctionCallParts(resp.ModelParts)
				}
			}
			if resp.FinishReason != "" {
				res.FinishReason = resp.FinishReason
			}
			if toolsEnabled {
				res.ToolCalls = append(res.ToolCalls, resp.ToolCalls...)
			}

			for _, ev := range MapStreamResponse(resp) {
				if ev.Type == ui.StreamDone {
					streamDone = true
					continue
				}
				select {
				case <-ctx.Done():
					return fail(ctx.Err())
				case out <- ev:
				}
			}

			// Only cut while the model is still purely thinking. Once answer
			// text or a tool call has arrived the thinking phase is over, and
			// cutting would throw away work the budget was never about.
			if modelText.Len() == 0 && len(res.ToolCalls) == 0 && watch.exceeded() {
				return streamResult{
					HadReasoning: res.HadReasoning,
					Reasoning:    watch.text(),
				}, errThinkingBudgetExceeded
			}
		}
	}

	res.Text = modelText.String()
	res.Reasoning = reasoningText.String()
	return res, nil
}

func stripFunctionCallParts(parts []provider.Part) []provider.Part {
	out := make([]provider.Part, 0, len(parts))
	for _, p := range parts {
		if p.FunctionCall != nil {
			cp := p
			cp.FunctionCall = nil
			if cp.Text == "" && cp.Reasoning == "" && cp.InlineData == nil && len(cp.ThoughtSignature) == 0 && cp.RedactedThinking == "" {
				continue
			}
			out = append(out, cp)
			continue
		}
		out = append(out, p)
	}
	return out
}

// streamChunkHasContent reports whether a chunk carries generated content.
// Usage-only frames (the final usage object on OpenAI-style streams) are not
// content: counting them would start or extend the decode clock after the
// model has already finished.
func streamChunkHasContent(resp provider.StreamResponse) bool {
	return resp.TextDelta != "" || resp.ReasoningDelta != "" || len(resp.ToolCalls) > 0
}

// generatedTokensForDecode prefers the provider's generated-token count and
// falls back to a character estimate when usage is missing or reports zero.
// The estimate covers answer text, reasoning, and tool calls so a streaming
// endpoint that never sends usage can still show tok/s.
func generatedTokensForDecode(usage *provider.Usage, text, reasoning string, calls []provider.ToolCall, modelParts []provider.Part) int {
	if usage != nil {
		if n := usage.GeneratedTokens(); n > 0 {
			return n
		}
	}
	return contextmgmt.EstimateTokens(decodeEstimateParts(text, reasoning, calls, modelParts))
}

// decodeEstimateParts builds the parts a missing-usage round should count.
// Verbatim model parts win when the provider sent them; reasoning is prepended
// when those parts omit it (Gemini thoughts travel as a separate stream).
func decodeEstimateParts(text, reasoning string, calls []provider.ToolCall, modelParts []provider.Part) []provider.Part {
	if len(modelParts) > 0 {
		if reasoning == "" {
			return modelParts
		}
		parts := make([]provider.Part, 0, 1+len(modelParts))
		parts = append(parts, provider.Part{Reasoning: reasoning})
		return append(parts, modelParts...)
	}
	parts := make([]provider.Part, 0, 1+len(calls))
	if text != "" || reasoning != "" {
		parts = append(parts, provider.Part{Text: text, Reasoning: reasoning})
	}
	for i := range calls {
		parts = append(parts, provider.Part{FunctionCall: &calls[i]})
	}
	return parts
}

// dropUnreplayedReasoning clears stored reasoning when the live model will not
// receive it, so context budgeting only counts tokens that go on the wire.
// History gains reasoning only under a model that replays it, so this matters
// after a switch to a model that does not, or after --resume restores
// recorded reasoning. Reasoning is excluded from prefix fingerprints when
// replay is off, so the strip never registers as a cache break.
func (r *Runner) dropUnreplayedReasoning() {
	r.modelMu.RLock()
	model := r.model
	r.modelMu.RUnlock()
	settings := r.settingsSnapshot()
	pid := config.NormalizeProviderID(r.activeProviderID())
	if config.ResolveProviderWireFormat(settings, pid) == config.WireFormatAnthropic {
		// Anthropic tool loops must always keep thinking + redacted_thinking
		// blocks in history; a "none" policy only omits completed earlier
		// turns on the wire (see messagesToAnthropicMessages).
		return
	}
	if keep, _, _ := config.ResolveReasoningHistory(settings, pid, model); keep {
		return
	}
	r.historyMu.Lock()
	defer r.historyMu.Unlock()
	// Strip only same-provider (or legacy unprovenanced) messages so switching
	// Anthropic -> Gemini -> Anthropic never destroys Anthropic thinking blocks;
	// FilterHistoryForTarget handles cross-provider isolation on the wire.
	var updated []provider.Message
	for i, msg := range r.history {
		if msg.Role != provider.RoleModel || msg.Wire == config.WireFormatAnthropic {
			if updated != nil {
				updated = append(updated, msg)
			}
			continue
		}
		normMsgProv := config.NormalizeProviderID(msg.Provider)
		if normMsgProv != "" && pid != "" && normMsgProv != pid {
			if updated != nil {
				updated = append(updated, msg)
			}
			continue
		}
		single, n := contextmgmt.StripAllReasoning([]provider.Message{msg})
		if n > 0 {
			if updated == nil {
				updated = make([]provider.Message, i, len(r.history))
				copy(updated, r.history[:i])
			}
			updated = append(updated, single[0])
		} else if updated != nil {
			updated = append(updated, msg)
		}
	}
	if updated != nil {
		r.history = updated
	}
}

func (r *Runner) appendModelMessageWithReasoning(
	text, reasoning string,
	toolCalls []provider.ToolCall,
	providerID, model string,
	wire config.WireFormat,
	telemetry ...*session.RoundTelemetry,
) {
	parts := make([]provider.Part, 0, 1+len(toolCalls))
	if text != "" || reasoning != "" {
		parts = append(parts, provider.Part{Text: text, Reasoning: reasoning})
	}
	for _, call := range toolCalls {
		callCopy := call
		parts = append(parts, provider.Part{FunctionCall: &callCopy})
	}
	if len(parts) == 0 {
		// Preserve round telemetry (tokens, reasoning count, latency, cost) in
		// the session recorder even when nothing replayable goes into r.history
		// (e.g. reasoning-only turn with KeepReasoningHistory == false).
		if r.sessionRecorder != nil && len(telemetry) > 0 && telemetry[0] != nil {
			r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
		}
		return
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:     provider.RoleModel,
		Parts:    parts,
		Provider: config.NormalizeProviderID(providerID),
		Model:    model,
		Wire:     wire,
	})
	r.historyMu.Unlock()
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
	}
}

// recordBranch samples the git branch for the workspace at the start of a turn
// and appends a $set line only when it changed since the last recorded value.
// It is best-effort: a non-git workspace yields "" (recorded once so the
// metadata reflects "no branch") and a recorder failure is never surfaced,
// since the branch is display-only metadata.
func (r *Runner) recordBranch() {
	if r.sessionRecorder == nil {
		return
	}
	branch := session.CurrentBranch(r.workDir)
	if branch == r.lastBranch {
		return
	}
	if err := r.sessionRecorder.SetBranch(branch); err == nil {
		r.lastBranch = branch
	}
}

// appendModelParts stores the provider's verbatim model parts (preserving
// Gemini/Anthropic signatures) in history along with provider/model/wire
// provenance. text and toolCalls are passed through to the session recorder,
// which persists the provider-neutral projection; signatures are not yet
// persisted across resume (tracked separately).
func (r *Runner) appendModelParts(
	parts []provider.Part,
	text string,
	toolCalls []provider.ToolCall,
	providerID, model string,
	wire config.WireFormat,
	telemetry ...*session.RoundTelemetry,
) {
	if len(parts) == 0 {
		// Preserve round telemetry (tokens, reasoning count, latency, cost) in
		// the session recorder even when nothing replayable goes into r.history
		// (e.g. reasoning-only turn with KeepReasoningHistory == false).
		if r.sessionRecorder != nil && len(telemetry) > 0 && telemetry[0] != nil {
			r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
		}
		return
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:     provider.RoleModel,
		Parts:    parts,
		Provider: config.NormalizeProviderID(providerID),
		Model:    model,
		Wire:     wire,
	})
	r.historyMu.Unlock()
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
	}
}

// completeInterruptedToolResponses returns one FunctionResponse per call in
// calls' exact order (AD-052). Completed calls keep their partial results;
// interrupted or unstarted calls receive a synthetic error response so the
// model's FunctionCall message in history stays paired across providers.
func completeInterruptedToolResponses(
	calls []provider.ToolCall,
	partial []provider.FunctionResponse,
	cause error,
) []provider.FunctionResponse {
	if len(calls) == 0 {
		return nil
	}
	byID := make(map[string]provider.FunctionResponse, len(partial))
	byName := make(map[string][]provider.FunctionResponse, len(partial))
	for _, resp := range partial {
		if resp.CallID != "" {
			if _, exists := byID[resp.CallID]; !exists {
				byID[resp.CallID] = resp
			}
			continue
		}
		if resp.Name != "" {
			byName[resp.Name] = append(byName[resp.Name], resp)
		}
	}
	msg := "tool execution canceled by user"
	if cause != nil && !errors.Is(cause, context.Canceled) {
		msg = cause.Error()
	}
	out := make([]provider.FunctionResponse, 0, len(calls))
	for _, call := range calls {
		if call.ID != "" {
			if resp, ok := byID[call.ID]; ok {
				out = append(out, resp)
				continue
			}
		} else if call.Name != "" {
			if queue := byName[call.Name]; len(queue) > 0 {
				out = append(out, queue[0])
				if len(queue) == 1 {
					delete(byName, call.Name)
				} else {
					byName[call.Name] = queue[1:]
				}
				continue
			}
		}
		out = append(out, provider.FunctionResponse{
			Name:     call.Name,
			CallID:   call.ID,
			Response: map[string]any{"error": msg},
		})
	}
	return out
}

func (r *Runner) appendFunctionResponses(responses []provider.FunctionResponse) {
	if len(responses) == 0 {
		return
	}
	parts := make([]provider.Part, 0, len(responses))
	toolResults := make([]session.ToolResultTelemetry, 0, len(responses))
	for _, resp := range responses {
		respCopy := resp
		parts = append(parts, provider.Part{FunctionResponse: &respCopy})

		tr := session.ToolResultTelemetry{
			ID:         resp.CallID,
			Name:       resp.Name,
			DurationMs: resp.Duration.Milliseconds(),
			Status:     "ok",
		}
		if _, hasErr := resp.Response["error"]; hasErr {
			tr.Status = "error"
		}
		if code, ok := resp.Response["code"].(string); ok && code != "" {
			tr.Code = code
			if code == "HOOK_DENIED" || code == "MODE_RESTRICTION" || code == "PROJECT_BOUNDARY_DENIED" || code == "PERMISSION_DENIED" {
				tr.Status = "denied"
			}
		}
		if exitCode, ok := resp.Response["exit_code"].(int); ok {
			tr.ExitCode = &exitCode
		} else if exitCodeF, ok := resp.Response["exit_code"].(float64); ok {
			ec := int(exitCodeF)
			tr.ExitCode = &ec
		}
		toolResults = append(toolResults, tr)
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:  provider.RoleUser,
		Parts: parts,
	})
	r.historyMu.Unlock()
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordFunctionResponses(responses, toolResults)
	}
}

func (r *Runner) setState(state State) {
	r.stateMu.Lock()
	r.state = state
	r.stateMu.Unlock()
}

// ClearHistory wipes the in-memory conversation history so the next turn starts fresh.
func (r *Runner) ClearHistory() {
	r.historyMu.Lock()
	defer r.historyMu.Unlock()
	r.history = r.history[:0]
	r.turnCounter = 0
	r.hookTurnIndex = 0
	r.resetSubagentAttempts()
	r.prefixDet.reset()
	r.metrics.resetCacheBreaks()
	r.metrics.setContextTokens(0)
}

// History returns a defensive copy of the current conversation history. The
// copy is shallow (Part slices are shared), which is sufficient for read-only
// consumers such as /chat share and /chat debug; callers must not mutate the
// returned messages in place. Safe to call concurrently with a streaming turn:
// historyMu guards the slice header against the turn goroutine's appends.
func (r *Runner) History() []provider.Message {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	return append([]provider.Message(nil), r.history...)
}

// lastAssistantText returns the concatenated text of the most recent model
// message in history, or "" when there is none. Tool-call and tool-response
// parts (which carry no Text) are ignored.
func lastAssistantText(history []provider.Message) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role != provider.RoleModel {
			continue
		}
		var b strings.Builder
		for _, p := range history[i].Parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return ""
}

// LastAssistantText returns the text of the most recent assistant (model) turn,
// or "" when none exists. historyMu is held for the read so it is safe to call
// concurrently with a streaming turn.
func (r *Runner) LastAssistantText() string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	return lastAssistantText(r.history)
}

// FinalAssistantTurnText returns the text of the final message in history when
// it is a model turn, or "" when the turn ended without appending assistant
// text (for example after an empty reply following a tool call or harness
// nudge). Used by subagent hand-off classification so preamble text emitted
// alongside an earlier tool call cannot mask an empty closing reply.
func (r *Runner) FinalAssistantTurnText() string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	if len(r.history) == 0 || r.history[len(r.history)-1].Role != provider.RoleModel {
		return ""
	}
	var b strings.Builder
	for _, p := range r.history[len(r.history)-1].Parts {
		if p.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// firstUserText returns the text of the first user message in history, used as
// the request half of the exchange the auto-title is generated from.
func (r *Runner) firstUserText() string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	for _, m := range r.history {
		if m.Role != provider.RoleUser {
			continue
		}
		var b strings.Builder
		for _, p := range m.Parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return ""
}

// ReplaceHistory swaps the in-memory conversation history for a copy of h,
// resets the context turn counter, and optionally sets the session grants.
// Between-turns contract, like ClearHistory.
func (r *Runner) ReplaceHistory(h []provider.Message, grants []string) {
	r.historyMu.Lock()
	r.history = append([]provider.Message(nil), h...)
	r.turnCounter = 0
	turns := countUserTurns(r.history)
	r.hookTurnIndex = turns
	r.historyMu.Unlock()
	if turns > 0 {
		r.firstTurnOnce.Do(func() {})
	}
	r.regMu.Lock()
	r.initialSessionGrants = append([]string(nil), grants...)
	r.regMu.Unlock()
	r.attachInteractionModeGate() // Recreate scheduler to adopt new grants
	r.syncContextGauge()
}

// SessionGrants returns a copy of the current session tool grants.
func (r *Runner) SessionGrants() []string {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	if r.scheduler == nil {
		return nil
	}
	return r.scheduler.SessionGrants()
}

// ContextCompressionAvailable reports whether manual /compress can run for the
// active provider. It is false for non openai-chat providers, whose context
// manager is nil or disabled.
func (r *Runner) ContextCompressionAvailable() bool {
	return r.contextManager().CompressionAvailable()
}

// ForceCompress summarizes the current conversation history immediately via the
// context manager, replacing r.history in place, and returns the compression
// info for UI reporting. It is a no-op (CompressionNoOp) when compression is
// unavailable.
//
// Manager.ForceCompress hands back the input history on a no-op, so history is
// replaced and a compaction recorded only when the status says history really
// changed. Recording a no-op as a compaction would write a bogus $compact
// marker and make resume skip messages that were never summarized.
//
// It must be called between turns. historyMu guards the snapshot and the
// publish; the compression call itself (which may do network I/O) runs off-lock.
func (r *Runner) ForceCompress(ctx context.Context) (contextmgmt.CompressionInfo, error) {
	r.historyMu.RLock()
	current := r.history
	r.historyMu.RUnlock()
	newHistory, info, err := r.contextManager().ForceCompress(ctx, current)
	if err != nil {
		return info, err
	}
	if newHistory != nil && compressionChangedHistory(info.Status) {
		r.historyMu.Lock()
		r.history = newHistory
		r.historyMu.Unlock()
		r.recordCompressionOutcome(newHistory, info, "manual")
		r.refreshSystemAtRebuild("compression")
		r.refreshContextGaugeAfterCompress(info)
	}
	return info, nil
}

// syncContextGauge re-estimates context fill from the live history so the footer
// reflects masking/compression/resume/clear without waiting for the next
// provider prompt_tokens.
func (r *Runner) syncContextGauge() {
	r.historyMu.RLock()
	msgs := r.history
	r.historyMu.RUnlock()
	if len(msgs) == 0 {
		r.metrics.setContextTokens(0)
		return
	}
	tok := r.estimateMessages(msgs)
	r.metrics.setContextTokens(tok)
}

// ContextFitNotice returns one line describing an over-window history, or ""
// when the conversation fits the live model, the history is empty, or the
// provider manages context server-side. Fitting stays lazy — the next turn
// compresses or truncates — so a switch tells the user what is coming instead of
// blocking on a summarizer call.
func (r *Runner) ContextFitNotice() string {
	budget := r.contextManager().BudgetLimit()
	if budget <= 0 {
		return ""
	}
	model := r.Model()
	r.historyMu.RLock()
	msgs := r.history
	r.historyMu.RUnlock()
	if len(msgs) == 0 {
		return ""
	}
	tokens := r.estimateMessages(msgs)
	if tokens <= budget {
		return ""
	}
	return fmt.Sprintf("History is about %s tokens; %s's usable window is about %s. It will be compressed or truncated on your next turn.",
		ui.CompactCount(tokens), model, ui.CompactCount(budget))
}

// compressionChangedHistory reports whether a compression status means the
// returned history differs from its input. Every other status returns the
// input unchanged, so callers must not publish or record it as a compaction.
func compressionChangedHistory(status contextmgmt.CompressionStatus) bool {
	return status == contextmgmt.Compressed || status == contextmgmt.ContentTruncated
}

// refreshContextGaugeAfterCompress updates the footer gauge from compression
// telemetry when available, matching gemini-cli's post-compress token refresh.
func (r *Runner) refreshContextGaugeAfterCompress(info contextmgmt.CompressionInfo) {
	if info.NewTokenCount > 0 && compressionChangedHistory(info.Status) {
		r.metrics.setContextTokens(info.NewTokenCount)
		return
	}
	r.syncContextGauge()
}

// WorkDir returns the runner's resolved workspace root.
func (r *Runner) WorkDir() string {
	return r.workDir
}

// continueAgentToolName is the synthetic confirm used when MaxToolRounds is
// exhausted. It is not a registered tool; the TUI maps it to a Continue card.
const continueAgentToolName = "continue_agent"

// continueRoundsDecision is the user's answer to the Continue prompt.
type continueRoundsDecision int

const (
	continueRoundsStop continueRoundsDecision = iota
	continueRoundsOnce
	continueRoundsSession
)

// askContinueRounds emits a StreamToolConfirm asking the user whether to
// continue the agentic loop for another maxRounds cycles. Once grants one
// more batch; Session lifts the cap for the rest of this turn.
func (r *Runner) askContinueRounds(ctx context.Context, emit func(ui.StreamEvent), maxRounds int) continueRoundsDecision {
	replyCh := make(chan ui.ConfirmDecision, 1)
	emit(ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     continueAgentToolName,
		Text:         fmt.Sprintf("Max tool rounds reached (%d). Continue for another %d rounds?", maxRounds, maxRounds),
		ConfirmReply: replyCh,
	})
	select {
	case <-ctx.Done():
		return continueRoundsStop
	case decision := <-replyCh:
		switch decision {
		case ui.ConfirmSession:
			return continueRoundsSession
		case ui.ConfirmOnce:
			return continueRoundsOnce
		default:
			return continueRoundsStop
		}
	}
}

// countToolFailures counts function responses that carry an "error" key, the
// convention used by the tool scheduler for failed or denied executions.
func countToolFailures(responses []provider.FunctionResponse) int {
	n := 0
	for i := range responses {
		if _, ok := responses[i].Response["error"]; ok {
			n++
		}
	}
	return n
}

// verifyReminder is the one-line nudge emitted after a write when
// sagittarius.verify.suggestAfterWrite is enabled.
const verifyReminder = "Files were written. Verify the changes (lint, format check, type check, build, tests) " +
	"with run_project_checks or the project's own scripts before declaring the task done."

// containsSuccessfulWrite reports whether any response is a write_file call that
// completed without an error, used to gate the post-write verify reminder.
func containsSuccessfulWrite(responses []provider.FunctionResponse) bool {
	for i := range responses {
		if !tools.IsFileMutatingTool(responses[i].Name) {
			continue
		}
		if _, failed := responses[i].Response["error"]; !failed {
			return true
		}
	}
	return false
}

// containsSuccessfulCodeTaskWrite reports whether any code_task response
// recorded modified files in the workspace.
func containsSuccessfulCodeTaskWrite(responses []provider.FunctionResponse) bool {
	for i := range responses {
		if responses[i].Name != tools.CodeTaskToolName {
			continue
		}
		if _, failed := responses[i].Response["error"]; failed {
			continue
		}
		if len(stringList(responses[i].Response["files_changed"])) > 0 {
			return true
		}
	}
	return false
}

// containsSuccessfulAction reports whether the batch acted on the code: a
// successful write/edit, or a successful code_task delegation. The AD-153 turn
// guard treats any of these as the model addressing a needs_changes batch.
func containsSuccessfulAction(responses []provider.FunctionResponse) bool {
	for i := range responses {
		name := responses[i].Name
		if !tools.IsFileMutatingTool(name) && name != tools.CodeTaskToolName {
			continue
		}
		if _, failed := responses[i].Response["error"]; !failed {
			return true
		}
	}
	return false
}

// needsChangesBatch finds a code_task response whose batch review still fails
// after the automatic fix rounds, returning the call id and the findings.
func needsChangesBatch(responses []provider.FunctionResponse) (id, findings string) {
	for i := range responses {
		if responses[i].Name != tools.CodeTaskToolName {
			continue
		}
		review, ok := responses[i].Response["batch_review"].(map[string]any)
		if !ok {
			continue
		}
		if status, _ := review["status"].(string); status != "needs_changes" {
			continue
		}
		findings, _ := review["findings"].(string)
		return responses[i].CallID, findings
	}
	return "", ""
}

// batchReviewReminder is the one-shot user-role message the turn guard injects
// when a needs_changes batch would otherwise be dropped by a text-only reply.
func batchReviewReminder(findings string) string {
	return "[Sagittarius] The batch review still has unresolved findings after the automatic fix round:\n" +
		findings +
		"\nFix these yourself now with your own edits — do not delegate the same task again. " +
		"When they are resolved, finish the task."
}

// extractWrittenPathsFromHistory looks at the last round of history and
// extracts the canonical file paths of any mutating tool calls (write_file, edit)
// that succeeded. Paths within the workspace are normalized to workspace-relative;
// out-of-root writes are kept absolute. Duplicate paths in the same turn are deduped.
func extractWrittenPathsFromHistory(r *Runner) []string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()

	var paths []string
	if len(r.history) < 2 {
		return paths
	}

	// Find the most recent assistant turn
	var lastAsst *provider.Message
	for i := len(r.history) - 1; i >= 0; i-- {
		if r.history[i].Role == provider.RoleModel {
			lastAsst = &r.history[i]
			break
		}
	}
	if lastAsst == nil {
		return paths
	}

	// We only care about writes that just succeeded (no error in response).
	// We check the most recent user turn for the responses.
	var lastUser *provider.Message
	for i := len(r.history) - 1; i >= 0; i-- {
		if r.history[i].Role == provider.RoleUser {
			lastUser = &r.history[i]
			break
		}
	}

	if lastUser == nil {
		return paths
	}

	// Build a map of successful mutating call IDs
	successfulWrites := make(map[string]bool)
	for _, p := range lastUser.Parts {
		if p.FunctionResponse != nil && tools.IsFileMutatingTool(p.FunctionResponse.Name) {
			if _, failed := p.FunctionResponse.Response["error"]; !failed {
				successfulWrites[p.FunctionResponse.CallID] = true
			}
		}
	}

	// Now extract the paths from the assistant's calls that matched
	seen := make(map[string]bool)
	for _, p := range lastAsst.Parts {
		if p.FunctionCall != nil && tools.IsFileMutatingTool(p.FunctionCall.Name) {
			if successfulWrites[p.FunctionCall.ID] {
				if path, ok := p.FunctionCall.Args["file_path"].(string); ok && path != "" {
					normalized := normalizeWrittenPath(r, path)
					if normalized != "" && !seen[normalized] {
						seen[normalized] = true
						paths = append(paths, normalized)
					}
				}
			}
		}
	}

	return paths
}

func normalizeWrittenPath(r *Runner, pathStr string) string {
	pathStr = strings.TrimSpace(pathStr)
	if pathStr == "" {
		return ""
	}
	ws := r.Workspace()
	if ws != nil {
		if abs, err := ws.ResolvePath(pathStr); err == nil {
			if rel, err := filepath.Rel(ws.Root(), abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return rel
			}
			return abs
		}
	}
	// Fallback when workspace is nil or path is outside root: clean the path.
	if filepath.IsAbs(pathStr) {
		return filepath.Clean(pathStr)
	}
	if ws != nil {
		return filepath.Clean(filepath.Join(ws.Root(), pathStr))
	}
	if r.workDir != "" {
		return filepath.Clean(filepath.Join(r.workDir, pathStr))
	}
	return filepath.Clean(pathStr)
}

// goplsHint is the one-time startup nudge shown for Go projects without a gopls
// MCP server configured.
const goplsHint = "This is a Go project. For richer diagnostics and navigation, configure the " +
	"gopls MCP server (gopls v0.20+): add a \"gopls\" entry to mcpServers with command \"gopls\", " +
	"args [\"mcp\"]. See docs/code-quality.md."

// needsGoplsHint reports whether the workspace is a Go module (go.mod at root)
// with no gopls MCP server configured, in which case the startup hint applies.
func needsGoplsHint(settings *config.Settings, root string) bool {
	return needsGoplsHintWithHost(settings, root, nil)
}

func needsGoplsHintWithHost(settings *config.Settings, root string, host tools.Host) bool {
	if root == "" {
		return false
	}
	if host == nil {
		host = tools.LocalHost{}
	}
	if _, err := host.Stat(filepath.Join(root, "go.mod")); err != nil {
		return false
	}
	servers, err := settings.MCPServers()
	if err != nil {
		return false
	}
	for name, cfg := range servers {
		if strings.EqualFold(name, "gopls") || strings.EqualFold(cfg.Command, "gopls") {
			return false
		}
	}
	return true
}

// RecordUsage records token counts for an external caller (e.g. the compression
// summarizer). model and mode identify the (model,mode) pair; costUSD/costKnown
// carry the optional OpenRouter cost. Attributed as auxiliary (compression) usage
// so it does not overwrite the last-turn footer snapshot.
func (r *Runner) RecordUsage(prov, model, mode string, inTok, outTok int, costUSD float64, costKnown bool) {
	r.metrics.recordAuxUsage(
		usageKey{provider: prov, model: model, mode: mode, agentType: r.agentKind()},
		provider.Usage{InputTokens: inTok, OutputTokens: outTok, CostUSD: costUSD, CostKnown: costKnown},
	)
}

// setTitleAnnouncement records the title to announce to the user in prompt
// mode (see maybeAutoTitle). It is read by the UI layer via TitleAnnouncement
// and rendered as a passive composer line; it never blocks the composer.
func (r *Runner) setTitleAnnouncement(title string) {
	r.autoTitleMu.Lock()
	r.titleAnnouncement = title
	r.autoTitleMu.Unlock()
}

// TitleAnnouncement returns the pending auto-title announcement ("" when none)
// without consuming it, so the composer can render it on every frame. The TUI
// owns the shown-once / dismissed lifecycle: it latches the first non-empty
// value locally and clears the latch when the user acts (Ctrl+E rename,
// Enter-on-empty-input, or starting the next message). Peek semantics keep the
// value available even if a turn-end render races the latch setup.
func (r *Runner) TitleAnnouncement() string {
	r.autoTitleMu.Lock()
	defer r.autoTitleMu.Unlock()
	return r.titleAnnouncement
}

func (r *Runner) Stats() ui.SessionStats {
	stats := r.metrics.snapshot()
	stats.Model = r.Model()
	stats.ContextLimit = r.contextManager().ContextLimit()
	return stats
}

// RotateSession starts a new session-recording file, abandoning the current
// one. Paired with ClearHistory by /clear so post-clear turns are recorded to a
// fresh session instead of being appended to the cleared conversation. No-op
// when session recording is disabled.
func (r *Runner) RotateSession() {
	r.resetSessionScopedRuntime()
	if r.sessionRecorder != nil {
		r.sessionRecorder.Rotate()
		r.followRecorderLiveness()

		r.autoTitleMu.Lock()
		r.autoTitleDone = false
		r.titleAnnouncement = ""
		r.autoTitleMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = r.FireHookEvent(ctx, hooks.EventSessionStart, "clear", func(inp *hooks.HookInput) {
			inp.SessionStartSource = "clear"
		}, nil)
	}
}

// RotateSessionWithHistory rotates the session recorder onto a fresh session
// file pre-populated with history (used by /chat resume <checkpoint> so daemon
// session/snapshot, session/list MessageCount, and post-resume turns retain the
// restored conversation on disk). Falls back to RotateSession when history is
// empty or recording is disabled.
func (r *Runner) RotateSessionWithHistory(summary string, history []provider.Message, grants []string) {
	if r.sessionRecorder == nil || len(history) == 0 {
		r.RotateSession()
		return
	}
	chatsDir := strings.TrimSpace(r.sessionRecorder.ChatsDir())
	if chatsDir == "" {
		if wd := strings.TrimSpace(r.WorkDir()); wd != "" {
			chatsDir, _ = session.ChatsDir(wd)
		}
	}
	if chatsDir == "" {
		r.RotateSession()
		return
	}
	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		r.RotateSession()
		return
	}
	newID := session.NewSessionID()
	filename := session.FilenameForSessionID(newID)
	path := filepath.Join(chatsDir, filename)
	if err := session.WriteHistory(path, newID, "", summary, history, grants); err != nil {
		slog.Warn("session: write checkpoint history on rotate failed; rotating empty", "err", err)
		r.RotateSession()
		return
	}

	r.resetSessionScopedRuntime()
	r.sessionRecorder.RotateToFile(newID, filename)
	r.followRecorderLiveness()
	if strings.TrimSpace(summary) != "" {
		if sErr := r.sessionRecorder.SetSummary(summary); sErr != nil && !errors.Is(sErr, session.ErrRecordingDisabled) {
			slog.Debug("re-assert checkpoint summary failed", "session", newID, "err", sErr)
		}
	}
	if r.lastBranch != "" {
		if bErr := r.sessionRecorder.SetBranch(r.lastBranch); bErr != nil {
			slog.Debug("re-assert checkpoint branch failed", "session", newID, "err", bErr)
		}
	}

	r.autoTitleMu.Lock()
	r.autoTitleDone = strings.TrimSpace(summary) != ""
	r.titleAnnouncement = ""
	r.autoTitleMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = r.FireHookEvent(ctx, hooks.EventSessionStart, "resume", func(inp *hooks.HookInput) {
		inp.SessionStartSource = "resume"
	}, nil)
}

// CurrentSessionID returns the session ID currently being recorded. After a
// Rotate (e.g. /clear or /chat resume) the recorder issues a new UUID; this
// always reflects that latest ID so the exit summary and resume hint stay
// accurate.
func (r *Runner) CurrentSessionID() string {
	if r.sessionRecorder != nil {
		return r.sessionRecorder.SessionID()
	}
	return ""
}

// SessionFilePath returns the JSONL file path of the current session, or "".
func (r *Runner) SessionFilePath() string {
	if r == nil {
		return ""
	}
	if r.sessionRecorder != nil {
		return r.sessionRecorder.FilePath()
	}
	return ""
}

// TurnCounter returns the number of user turns in this conversation, reported to
// hooks as turn_index. It continues across --resume and /chat resume.
func (r *Runner) TurnCounter() int {
	if r == nil {
		return 0
	}
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	return r.hookTurnIndex
}

// countUserTurns counts genuine user prompts in history. Tool results are also
// recorded with the user role, so a message whose parts are all function
// responses is not a turn.
func countUserTurns(h []provider.Message) int {
	n := 0
	for _, m := range h {
		if m.Role != provider.RoleUser {
			continue
		}
		for _, p := range m.Parts {
			if p.FunctionResponse == nil {
				n++
				break
			}
		}
	}
	return n
}

// SessionSummary returns the current session title ("" when untitled), used by
// the startup rename-nudge hint to know whether a content-bearing session has
// a name yet.
func (r *Runner) SessionSummary() string {
	if r.sessionRecorder != nil {
		return r.sessionRecorder.Summary()
	}
	return ""
}

// ForkSession copies the current conversation into a new session and switches
// the recorder onto it, returning the new session id and file path. The forked
// session carries the same history, the current summary with a " (fork)"
// suffix, the recorded branch, and any session grants. Fork-from-a-chosen-
// message is deferred; this is end-of-conversation only.
//
// The recorder is retargeted via Recorder.RotateTo(newID) so WriteHistory's
// metadata header stays the earliest line: the loader's latest-$set-wins merge
// means RotateTo's header (written after WriteHistory's) overrides only the
// header fields it carries (StartTime etc.), preserving the forked Summary.
func (r *Runner) ForkSession() (newSessionID, path string, err error) {
	if r.sessionRecorder == nil {
		return "", "", fmt.Errorf("no session recorder active")
	}
	history := r.History()
	if len(history) == 0 {
		return "", "", fmt.Errorf("no conversation to fork yet — send a message first")
	}
	chatsDir := strings.TrimSpace(r.sessionRecorder.ChatsDir())
	if chatsDir == "" {
		workDir := r.WorkDir()
		if strings.TrimSpace(workDir) == "" {
			return "", "", fmt.Errorf("no workspace available")
		}
		var cErr error
		chatsDir, cErr = session.ChatsDir(workDir)
		if cErr != nil {
			return "", "", cErr
		}
	}
	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		return "", "", fmt.Errorf("create chats dir: %w", err)
	}

	newID := session.NewSessionID()
	summary := r.sessionRecorder.Summary()
	if strings.TrimSpace(summary) != "" {
		summary += " (fork)"
	}
	filename := session.FilenameForSessionID(newID)
	path = filepath.Join(chatsDir, filename)
	if err := session.WriteHistory(path, newID, "", summary, history, r.SessionGrants()); err != nil {
		return "", "", err
	}
	// Retarget the recorder onto the new file; subsequent turns append there.
	r.sessionRecorder.RotateToFile(newID, filename)
	r.followRecorderLiveness()
	// Re-assert the forked summary and branch via $set lines so they survive
	// regardless of the recorder's fresh header.
	if summary != "" {
		if sErr := r.sessionRecorder.SetSummary(summary); sErr != nil && !errors.Is(sErr, session.ErrRecordingDisabled) {
			slog.Debug("re-assert forked summary failed", "session", newID, "err", sErr)
		}
	}
	if r.lastBranch != "" {
		if bErr := r.sessionRecorder.SetBranch(r.lastBranch); bErr != nil {
			slog.Debug("re-assert forked branch failed", "session", newID, "err", bErr)
		}
	}
	return newID, path, nil
}

// RenameSession sets the current session's title in its JSONL metadata.
// The caller (slash handler) sanitizes the title before invoking this.
// RenameSession sets the session title. An explicit rename supersedes any
// pending auto-title announcement (so the GUI/TUI banner does not keep showing
// the stale generated name) and marks auto-titling done so a later turn cannot
// overwrite the user's choice.
func (r *Runner) RenameSession(title string) error {
	if r.sessionRecorder == nil {
		return fmt.Errorf("no session recorder active")
	}
	if err := r.sessionRecorder.SetSummary(title); err != nil {
		return fmt.Errorf("set session summary: %w", err)
	}
	r.autoTitleMu.Lock()
	r.autoTitleDone = true
	r.titleAnnouncement = ""
	r.autoTitleMu.Unlock()
	return nil
}

// Temporary reports whether the active session is temporary (marked for
// deletion on close).
func (r *Runner) Temporary() bool {
	if r == nil || r.sessionRecorder == nil {
		return false
	}
	return r.sessionRecorder.Temporary()
}

// SetTemporary marks the active session (and any already-written child
// transcripts under its root) as temporary or permanent.
func (r *Runner) SetTemporary(enabled bool) error {
	if r == nil || r.sessionRecorder == nil {
		return fmt.Errorf("no session recorder active")
	}
	if err := r.sessionRecorder.SetTemporary(enabled); err != nil {
		return fmt.Errorf("set session temporary: %w", err)
	}
	chatsDir := r.sessionRecorder.ChatsDir()
	rootID := r.sessionRecorder.SessionID()
	if chatsDir != "" && rootID != "" {
		if _, err := session.SetTemporaryForChildren(chatsDir, rootID, enabled); err != nil {
			slog.Warn("set temporary on child records failed", "session", rootID, "temporary", enabled, "err", err)
		}
	}
	return nil
}

// ArchiveCurrent sets the archived flag on the active session's JSONL metadata.
func (r *Runner) ArchiveCurrent(archived bool) error {
	if r == nil || r.sessionRecorder == nil {
		return fmt.Errorf("no session recorder active")
	}
	if err := r.sessionRecorder.SetArchived(archived); err != nil {
		return fmt.Errorf("set session archived: %w", err)
	}
	return nil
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
