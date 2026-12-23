package slash

import (
	"context"

	"github.com/undeadindustries/sagittarius/internal/agents"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// Hooks performs runner and credential side effects for slash commands.
type Hooks interface {
	RebuildRunner(ctx context.Context) (providerLabel, model string, err error)
	ReloadSystemInstruction(ctx context.Context) error
	// AddMemory appends text as a new dated bullet in scope's MEMORY.md
	// (creating the file if needed) and reloads the system instruction,
	// returning the resolved file path (and any cap warning).
	AddMemory(ctx context.Context, text string, scope config.SettingScope) (path string, err error)
	// ListMemories returns every memory entry across MEMORY.md and leftover
	// AGENTS.md sections, plus per-file rune usage, in /memory remove order.
	ListMemories() (entries []MemoryEntry, usage []MemoryUsage, err error)
	// RemoveMemory deletes the 1-based index-th entry in ListMemories order
	// and reloads the system instruction, returning the removed text.
	RemoveMemory(ctx context.Context, index int) (removed string, err error)
	// PreviewMemoryCompact asks a model to merge scope's MEMORY.md and
	// stores the proposal for ApplyMemoryCompact. Nothing is written.
	PreviewMemoryCompact(ctx context.Context, scope config.SettingScope) (preview string, err error)
	// ApplyMemoryCompact writes the stored compact proposal.
	ApplyMemoryCompact(ctx context.Context) (path string, err error)
	// AbortMemoryCompact discards a stored compact proposal.
	AbortMemoryCompact() error
	DiscoverModels(ctx context.Context) []provider.ModelInfo
	SetProviderAPIKey(ctx context.Context, providerID, apiKey string) error
	ReloadMCP(ctx context.Context) (string, error)
	ReloadSkills(ctx context.Context) (string, error)
	ReloadAgents(ctx context.Context) (agents.ReloadSummary, error)
	MCPStates() []mcp.ServerState
	// MCPToolInventory returns the unfiltered per-server tool list with enabled
	// flags, for the headless `/tools` listing.
	MCPToolInventory(ctx context.Context) []mcp.ServerToolInventory
	// BuiltinTools returns code-defined tools (built-in + skill) for `/tools`.
	BuiltinTools() []tools.ToolEntry
	SkillsEnabled() bool
	SkillList() []skills.Definition
	AgentList() []agents.Definition
	// Session hooks — may be nil when no session manager is active.
	ListSessions() ([]session.SessionInfo, error)
	ListSessionsArchived() ([]session.SessionInfo, error)
	ArchiveSession(ref string, archived bool) (isCurrent bool, label string, err error)
	SetTemporary(enabled bool) error
	IsTemporary() bool
	ClearHistory() error
	// Interaction mode hooks (Phase 15).
	SetInteractionMode(ctx context.Context, mode modes.Mode) (model string, err error)
	InteractionMode() (mode modes.Mode, model string)
	// SetModeOverride persists a mode routing override to the given scope.
	// providerID and model identify the target; an empty model clears the override.
	SetModeOverride(ctx context.Context, modeName, providerID, model string, scope config.SettingScope) error
	// SetSubagentOverride persists a subagent routing pin for slot
	// (default, research, coding, reviewer, utility) to the given scope.
	// An empty model clears the pin.
	SetSubagentOverride(ctx context.Context, slot, providerID, model string, scope config.SettingScope) error
	// ResetSubagentOverrides clears every subagent routing pin in the given
	// scope, preserving enablement switches.
	ResetSubagentOverrides(ctx context.Context, scope config.SettingScope) (string, error)
	// SubagentRoutingText renders the five routing slots with their current
	// pins for the headless /subagents show listing.
	SubagentRoutingText() string
	// Snapshot hooks (local diffs + undo). SnapshotDiff returns the net unified
	// diff of this session's file changes (empty when none); SnapshotUndo
	// reverts the last n changes (overwriting external edits only when force is
	// true) and returns the restored relative paths.
	SnapshotDiff(pathFilter string) (string, error)
	SnapshotUndo(n int, force bool) ([]string, error)
	// SelectCurrentModel atomically switches to the given (provider, model) pair
	// in scope's settings file and rebuilds the runner. Returns the resolved
	// live model or an error (config.ErrNoProjectScope when scope is Project
	// and the session has no project file).
	SelectCurrentModel(ctx context.Context, providerID, model string, scope config.SettingScope) (string, error)
	// SetOrchestratorEnabled toggles multi-model auto-routing in scope without
	// erasing saved overrides and returns the newly resolved active model.
	SetOrchestratorEnabled(ctx context.Context, enabled bool, scope config.SettingScope) (string, error)
	// OrchestratorStatus reports the current Orchestrator state and route summaries.
	OrchestratorStatus() (active, configured bool, compactSummary, fullSummary string)
	// AllActiveModels returns every curated (provider, model) pair across all
	// providers, for the /model picker and autocomplete.
	AllActiveModels() []provider.ProviderModelPair
	// ProjectSystemPromptPresetID returns the active project system-prompt preset id.
	ProjectSystemPromptPresetID() string
	// ApplySystemPromptPreset writes a built-in preset id or a custom prompt
	// name to scope's settings file (or clears sagittarius.systemPrompt when
	// presetID is empty) and reloads the runner system instruction.
	ApplySystemPromptPreset(ctx context.Context, presetID string, scope config.SettingScope) (string, error)
	// ListCustomPrompts returns the names of saved custom system prompts.
	ListCustomPrompts() ([]string, error)
	// Chat checkpoint + export hooks (/chat).
	// WriteRequestDebug writes the most recent provider request to a timestamped
	// JSON file in the working directory and returns its path.
	WriteRequestDebug() (string, error)
	CurrentHistory() ([]provider.Message, error)
	WorkDir() string
	// WorkspaceHost returns the tools.Host that owns WorkDir, so commands
	// that touch project files (/init) hit the remote machine for SSH
	// workspaces instead of the local filesystem.
	WorkspaceHost() tools.Host
	// SaveCheckpoint persists the current conversation under tag. It refuses to
	// clobber an existing checkpoint unless overwrite is true.
	SaveCheckpoint(tag string, overwrite bool) (string, error)
	ListCheckpoints() ([]string, error)
	// ResumeCheckpoint restores tag into the live session and returns a summary
	// plus the restored conversation for scrollback repaint.
	ResumeCheckpoint(ctx context.Context, tag string) (summary string, history []provider.Message, err error)
	// ResumeSession switches the live session to the project session named by
	// ref (a 1-based index from /chat list, or a full session id) and returns
	// its conversation for scrollback repaint. It refuses the session already
	// being recorded, and any session another live process holds.
	ResumeSession(ctx context.Context, ref string) (summary string, history []provider.Message, err error)
	DeleteCheckpoint(tag string) error
	// RenameSession sets the current session's title (its Summary metadata).
	// The title is sanitized before this hook is called.
	RenameSession(title string) error
	// ForkSession writes the current conversation to a new session and switches
	// the recorder onto it, returning the new session id and file path.
	ForkSession() (newSessionID, path string, err error)
	// ForceCompressHistory manually compresses the conversation context into a
	// summary and returns a human-readable result message.
	ForceCompressHistory(ctx context.Context) (string, error)
	// LastAssistantText returns the most recent assistant response text, or ""
	// when there is none. Used by /copy and /copy code.
	LastAssistantText() string
	// LastBtwAnswer returns the most recent completed /btw side-question answer,
	// or "" when there is none. Used by /copy btw.
	LastBtwAnswer() string
	// SessionStatsText returns session telemetry formatted as plain text for the
	// /stats command. section is "" or "session" (full summary), "model", or "tools".
	SessionStatsText(section string) string
	// Hooks management (/hooks).
	HooksList() []hooks.HookInfo
	SetHooksGlobalEnabled(enabled bool)
	SetHookEnabled(name string, enabled bool)
	ReloadHooks(ctx context.Context) (string, error)
	TestHook(ctx context.Context, name string) (string, error)
	TrustHook(name string) error
	TrustAllHooks() error
	// SetUITheme persists the chosen TUI theme ("default" or "greyscale") to
	// settings. Used by /theme; the live switch is driven separately via the UI.
	SetUITheme(name string) error
	// SetUIMouse persists whether the next full-screen session starts with
	// in-app mouse selection. Used by /mouse on and /mouse off.
	SetUIMouse(on bool) error

	// Background process viewer hooks
	ListBackgroundProcesses() []bgproc.Process
	KillBackgroundProcess(pid int) error
	BackgroundProcessOutput(pid int) string

	// /goal autonomous mode hooks
	GoalStatus() *goal.Goal
	// GoalEvaluatorLabel names the model that judges completion, and states
	// plainly when the worker is grading its own work.
	GoalEvaluatorLabel() string
	SetGoal(objective string, tokenBudget *int) error
	StartGoalInterview(objective string, tokenBudget *int) error
	PauseGoal(note string) error
	// ResumeGoal reactivates a paused, blocked, or budget-limited goal and
	// returns the continuation prompt driven via Result.SubmitPrompt.
	ResumeGoal(note string) (resumePrompt string, err error)
	CompleteGoal(note string) error
	BlockGoal(note string) error
	ClearGoal(note string) error
	SetGoalBudget(tokens int) error

	// /grill Socratic-interrogation mode hooks
	GrillStatus() *grill.Session
	SetGrill(topic string) error
	PauseGrill(note string) error
	ResumeGrill(note string) error
	// EndGrill marks the session summarizing and returns the model prompt that
	// writes the spec file; the caller (handleGrillDone) drives it via
	// Result.SubmitPrompt.
	EndGrill(note string) (specPrompt string, err error)
	ClearGrill(note string) error

	// /constraints standing session-scope-limit hooks (survive compression and
	// --resume; see internal/agent/constraints.go).
	AddConstraint(text string) error
	ListConstraints() []string
	ClearConstraints() error

	// /scratchpad read and wipe hooks for the model's working-memory note. There
	// is no setter: the block is framed to the model as its own notes, so the
	// user's channel for standing text is /constraints. See
	// internal/agent/scratchpad.go.
	Scratchpad() string
	ClearScratchpad() error

	// /readonly durable session-wide posture hooks.
	SetReadOnly(enabled bool) error
	ReadOnlyActive() bool

	// ContextFitNotice returns one line warning that the conversation no longer
	// fits the live model's window, or "" when it fits. A mode or model switch
	// can land a large history on a smaller model; the fit itself happens on the
	// next turn, so this only reports what is coming.
	ContextFitNotice() string

	// ToolkitChecklist hooks
	ToolkitReport() string
	ToolkitDismiss() error

	CheckForUpdate(ctx context.Context, force bool) (*selfupdate.CheckResult, error)
	InstallUpdate(ctx context.Context) (*selfupdate.InstallResult, error)

	// Reasoning hooks: read live merged+runtime settings and persist per-model
	// reasoningEffort globally so /reasoning, Alt+R, the footer, and the runner
	// always agree on the active (provider, model).
	EffectiveSettings() *config.Settings
	SaveModelReasoningEffort(providerID, model, level string) error

	// ExportATIF exports the active session (and its subagent children) as an ATIF JSON trajectory.
	ExportATIF(outPath string) (string, error)

	// Plan review hooks (/proceed). TurnActive reports whether a turn is in
	// progress so /proceed refuses before switching modes. LatestPlan returns
	// the most recently presented plan from session history without I/O;
	// ResolvePlanCard validates an explicit path under docs/plans/ through the
	// session's ToolHost.
	TurnActive() bool
	LatestPlan() (planflow.Card, bool)
	ResolvePlanCard(planPath string) (planflow.Card, error)
}

// Deps supplies slash command dependencies (injectable for tests).
type Deps struct {
	Loader    *config.Loader
	Settings  *config.Settings
	Documents *config.Documents
	Hooks     Hooks
	// ScreenReader is set for --screen-reader sessions. /screen refuses,
	// because that mode stays in the plain terminal.
	ScreenReader bool
	// GetRunAsUser returns the effective per-workspace sudo -u target user, or
	// "" when elevation is disabled. Optional and nil-safe for tests.
	GetRunAsUser func() string
	// SetRunAsUser persists (and applies when supported by the host) the
	// per-workspace sudo -u target user. An empty user clears elevation.
	// Optional and nil-safe for tests.
	SetRunAsUser func(ctx context.Context, user string) (string, error)
}
