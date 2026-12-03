package protocol

// ProtocolVersion is the current major protocol version negotiated during
// initialize.
const ProtocolVersion = 2

// MaxFrameBytes is the maximum NDJSON frame length (8 MiB).
const MaxFrameBytes = 8 * 1024 * 1024

// DefaultMaxImageBytes is the compiled-in per-image raw size cap (5 MiB).
const DefaultMaxImageBytes = 5 * 1024 * 1024

// Client-to-daemon JSON-RPC method names.
const (
	MethodInitialize = "initialize"

	MethodDaemonInfo     = "daemon/info"
	MethodDaemonShutdown = "daemon/shutdown"

	MethodProjectList   = "project/list"
	MethodProjectOpen   = "project/open"
	MethodProjectCreate = "project/create"

	MethodSessionList     = "session/list"
	MethodSessionNew      = "session/new"
	MethodSessionResume   = "session/resume"
	MethodSessionAttach   = "session/attach"
	MethodSessionDetach   = "session/detach"
	MethodSessionClose    = "session/close"
	MethodSessionSnapshot = "session/snapshot"

	MethodSessionPrompt = "session/prompt"
	MethodSessionCancel = "session/cancel"

	MethodInteractionRespond = "interaction/respond"

	MethodOpsList   = "ops/list"
	MethodOpsInvoke = "ops/invoke"
	MethodComplete  = "complete"

	MethodSettingsSchema = "settings/schema"
	MethodSettingsGet    = "settings/get"
	MethodSettingsSet    = "settings/set"
	MethodSettingsClear  = "settings/clear"
)

// ToolHost RPC methods (used by Phase 4 remote SSH proxy).
const (
	MethodHostEnv            = "host/env"
	MethodHostInfo           = "host/info"
	MethodHostFSRead         = "host/fs.read"
	MethodHostFSWrite        = "host/fs.write"
	MethodHostFSEdit         = "host/fs.edit"
	MethodHostFSStat         = "host/fs.stat"
	MethodHostFSList         = "host/fs.list"
	MethodHostShellStart     = "host/shell.start"
	MethodHostShellInput     = "host/shell.input"
	MethodHostShellResize    = "host/shell.resize"
	MethodHostShellKill      = "host/shell.kill"
	MethodHostShellWait      = "host/shell.wait"
	MethodHostGrep           = "host/grep"
	MethodHostSymbolsFind    = "host/symbols.find"
	MethodHostChecksRun      = "host/checks.run"
	MethodHostLSPDiagnostics = "host/lsp.diagnostics"
	MethodHostSnapshotDiff   = "host/snapshot.diff"
	MethodHostSnapshotUndo   = "host/snapshot.undo"
	MethodHostHooksRun       = "host/hooks.run"
)

// Daemon-to-client notification method.
const (
	NotifyEvent = "event"
)

// Application JSON-RPC error codes.
const (
	ErrCodeVersionMismatch  = -32001
	ErrCodeUnknownSession   = -32002
	ErrCodeWorkspaceReq     = -32003
	ErrCodeTurnInProgress   = -32004
	ErrCodeInvalidImage     = -32005
	ErrCodeFrameTooLarge    = -32006
	ErrCodeAlreadyResolved  = -32007
	ErrCodeSettingsConflict = -32008
	ErrCodePermissionDenied = -32009
)

// ContentBlock types (MCP/ACP-aligned).
const (
	ContentText     = "text"
	ContentImage    = "image"
	ContentResource = "resource"
)

// Sequenced event types emitted on NotifyEvent ("event").
const (
	EventText                = "text"
	EventReasoning           = "reasoning"
	EventToolStart           = "tool_start"
	EventToolOutput          = "tool_output"
	EventToolResult          = "tool_result"
	EventInfo                = "info"
	EventError               = "error"
	EventTurnDone            = "turn_done"
	EventStatus              = "status"
	EventScrollbackReset     = "scrollback_reset"
	EventScrollback          = "scrollback"
	EventThinkingBudget      = "thinking_budget"
	EventInteractionRequest  = "interaction_request"
	EventInteractionResolved = "interaction_resolved"
	EventSettingsChanged     = "settings_changed"
	EventSessionClosed       = "session_closed"
	EventResyncRequired      = "resync_required"
	EventShellOutput         = "shell_output"
	EventOpenDialog          = "open_dialog"
	EventCopyToClipboard     = "copy_to_clipboard"
	EventThemeChanged        = "theme_changed"
)

// Interaction kinds and confirmation decisions.
const (
	InteractionConfirm = "confirm"
	InteractionAsk     = "ask"

	DecisionDeny    = "deny"
	DecisionOnce    = "once"
	DecisionSession = "session"
)

// Allowed image MIME types.
const (
	MIMEPNG  = "image/png"
	MIMEJPEG = "image/jpeg"
	MIMEWebP = "image/webp"
	MIMEGIF  = "image/gif"
)
