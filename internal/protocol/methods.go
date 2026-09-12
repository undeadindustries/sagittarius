package protocol

// ProtocolVersion is the frozen session-protocol version negotiated in initialize.
const ProtocolVersion = 1

// JSON-RPC method names (client → server).
const (
	MethodInitialize      = "initialize"
	MethodSessionNew      = "session/new"
	MethodSessionResume   = "session/resume"
	MethodSessionList     = "session/list"
	MethodSessionPrompt   = "session/prompt"
	MethodSessionCancel   = "session/cancel"
	MethodSessionSetMode  = "session/set_mode"
	MethodSessionComplete = "session/complete"

	MethodWorkspaceList   = "workspace/list"
	MethodWorkspaceOpen   = "workspace/open"
	MethodWorkspaceCreate = "workspace/create"
	MethodFSListDir       = "fs/list_dir"

	MethodSettingsList  = "settings/list"
	MethodSettingsSet   = "settings/set"
	MethodSettingsClear = "settings/clear"

	MethodProvidersList = "providers/list"
	MethodModelsList    = "models/list"
	MethodMCPList       = "mcp/list"
	MethodToolsList     = "tools/list"
	MethodToolsSet      = "tools/set"
)

// JSON-RPC method names (server → client requests).
const (
	MethodToolConfirm = "tool/confirm"
	MethodAskReply    = "ask/reply"
)

// Notification methods (server → client).
const (
	NotifySessionUpdate     = "session/update"
	NotifyConfirmResolved   = "tool/confirm_resolved"
	NotifyAskResolved       = "ask/reply_resolved"
	NotifyStatus            = "session/status"
	NotifyDialogUnavailable = "dialog_unavailable"
)

// Application error codes (JSON-RPC reserved server range).
const (
	ErrCodeVersionMismatch   = -32001
	ErrCodeDialogUnavailable = -32002
	ErrCodeWorkspaceRequired = -32003
	ErrCodeTurnInProgress    = -32004
	ErrCodeInvalidImage      = -32005
)

// Content block types (MCP/ACP shape).
const (
	ContentText     = "text"
	ContentImage    = "image"
	ContentResource = "resource"
)

// Session update types.
const (
	UpdateText            = "text"
	UpdateReasoning       = "reasoning"
	UpdateToolStart       = "tool_start"
	UpdateToolOutput      = "tool_output"
	UpdateToolResult      = "tool_result"
	UpdateInfo            = "info"
	UpdateError           = "error"
	UpdateDone            = "done"
	UpdateClearScrollback = "clear_scrollback"
	UpdateScrollback      = "scrollback"
	UpdateThinkingBudget  = "thinking_budget"
	UpdateStatus          = "status"
	UpdateDialogUnavail   = "dialog_unavailable"
	UpdateDialog          = "dialog"
)

// Confirm decisions match ui.ConfirmDecision.
const (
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

// DefaultMaxImageBytes is the compiled-in image cap (5 MiB).
const DefaultMaxImageBytes = 5 * 1024 * 1024
