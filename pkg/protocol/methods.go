package protocol

// ProtocolVersion is the current major protocol version negotiated during
// initialize.
const ProtocolVersion = 2

// MaxFrameBytes is the maximum NDJSON frame length (8 MiB).
const MaxFrameBytes = 8 * 1024 * 1024

// Transcript paging bounds for session/snapshot and session/history. A page
// is capped by both entry count and bytes so a week-long chat never builds a
// frame near MaxFrameBytes and the client mounts a bounded amount of DOM.
const (
	// DefaultTranscriptPageLimit is the entry count returned when the caller
	// omits Limit.
	DefaultTranscriptPageLimit = 80
	// MaxTranscriptPageLimit caps caller-requested page sizes.
	MaxTranscriptPageLimit = 200
	// MaxTranscriptPageBytes caps the estimated UTF-8 payload of one page,
	// leaving ample headroom under MaxFrameBytes for JSON escaping.
	MaxTranscriptPageBytes = 2 * 1024 * 1024
)

// DefaultMaxImageBytes is the compiled-in per-image raw size cap (5 MiB).
const DefaultMaxImageBytes = 5 * 1024 * 1024

// Client-to-daemon JSON-RPC method names.
const (
	MethodInitialize = "initialize"

	MethodDaemonInfo      = "daemon/info"
	MethodDaemonShutdown  = "daemon/shutdown"
	MethodDaemonTLSReload = "daemon/tls.reload"
	MethodAppCheckUpdate  = "app/checkUpdate"

	MethodProjectList     = "project/list"
	MethodProjectOpen     = "project/open"
	MethodProjectCreate   = "project/create"
	MethodProjectForget   = "project/forget"
	MethodProjectSetRunAs = "project/setRunAs"

	MethodSessionList     = "session/list"
	MethodSessionNew      = "session/new"
	MethodSessionResume   = "session/resume"
	MethodSessionAttach   = "session/attach"
	MethodSessionDetach   = "session/detach"
	MethodSessionClose    = "session/close"
	MethodSessionSnapshot = "session/snapshot"
	MethodSessionHistory  = "session/history"
	MethodSessionDelete   = "session/delete"
	MethodSessionArchive  = "session/archive"
	MethodSessionFork     = "session/fork"
	MethodSessionPromote  = "session/promote"
	MethodSessionRewind   = "session/rewind"

	MethodSessionPrompt       = "session/prompt"
	MethodSessionCancel       = "session/cancel"
	MethodSessionPause        = "session/pause"
	MethodSessionResumePaused = "session/resumePaused"

	MethodInteractionRespond = "interaction/respond"

	MethodOpsList   = "ops/list"
	MethodOpsInvoke = "ops/invoke"
	MethodComplete  = "complete"

	MethodSettingsSchema = "settings/schema"
	MethodSettingsGet    = "settings/get"
	MethodSettingsSet    = "settings/set"
	MethodSettingsClear  = "settings/clear"

	MethodSessionYolo    = "session/yolo"
	MethodShellInput     = "shell/input"
	MethodSubagentCancel = "subagent/cancel"

	MethodProvidersList         = "providers/list"
	MethodProvidersSwitch       = "providers/switch"
	MethodProvidersSaveCustom   = "providers/save_custom"
	MethodProvidersRemoveCustom = "providers/remove_custom"
	MethodProvidersSecret       = "providers/secret"
	MethodProvidersSetting      = "providers/setting"
	MethodProvidersDiscover     = "providers/discover"
	MethodProvidersCurate       = "providers/curate"
	MethodProvidersTest         = "providers/test"

	MethodOnboardingPrepare  = "onboarding/prepare"
	MethodOnboardingComplete = "onboarding/complete"

	MethodModelsList     = "models/list"
	MethodModelsSelect   = "models/select"
	MethodModelsSetting  = "models/setting"
	MethodReasoningCycle = "reasoning/cycle"

	MethodModesGet = "modes/get"
	MethodModesSet = "modes/set"

	MethodPlanGet     = "plan/get"
	MethodPlanSave    = "plan/save"
	MethodPlanRespond = "plan/respond"

	MethodTeamConfigure = "team/configure"
	MethodTeamTakeOver  = "team/takeOver"

	MethodGoogleChatStatus = "googlechat/status"
	MethodGoogleChatSet    = "googlechat/set"

	MethodMCPList          = "mcp/list"
	MethodMCPSave          = "mcp/save"
	MethodMCPRemove        = "mcp/remove"
	MethodMCPToggle        = "mcp/toggle"
	MethodMCPReload        = "mcp/reload"
	MethodMCPOAuthStart    = "mcp/oauthStart"
	MethodMCPOAuthWait     = "mcp/oauthWait"
	MethodMCPOAuthComplete = "mcp/oauthComplete"
	MethodMCPOAuthCancel   = "mcp/oauthCancel"
	MethodMCPOAuthLogout   = "mcp/oauthLogout"

	MethodToolsList   = "tools/list"
	MethodToolsToggle = "tools/toggle"
	MethodToolsReload = "tools/reload"

	MethodPromptsList   = "prompts/list"
	MethodPromptsGet    = "prompts/get"
	MethodPromptsSelect = "prompts/select"
	MethodPromptsSave   = "prompts/save"
	MethodPromptsDelete = "prompts/delete"

	MethodMemoryGet     = "memory/get"
	MethodMemoryMutate  = "memory/mutate"
	MethodHooksList     = "hooks/list"
	MethodHooksMutate   = "hooks/mutate"
	MethodCatalogGet    = "catalog/get"
	MethodCatalogReload = "catalog/reload"

	MethodBgProcList   = "bgproc/list"
	MethodBgProcOutput = "bgproc/output"
	MethodBgProcKill   = "bgproc/kill"

	MethodRemoteList             = "remote/list"
	MethodRemoteSave             = "remote/save"
	MethodRemoteRemove           = "remote/remove"
	MethodRemoteTest             = "remote/test"
	MethodRemoteProvision        = "remote/provision"
	MethodRemoteBrowse           = "remote/browse"
	MethodRemoteDiscoverGCP      = "remote/discoverGCP"
	MethodRemoteImportComputeINI = "remote/importComputeIni"
	// MethodRemoteAcceptSkew records, for the daemon's lifetime, that the user
	// chose to keep an outdated remote binary for host id instead of updating.
	MethodRemoteAcceptSkew = "remote/acceptSkew"

	// Workspace-scoped filesystem explorer/editor RPCs (AD-252).
	MethodFSList        = "fs/list"
	MethodFSStat        = "fs/stat"
	MethodFSStatBatch   = "fs/statBatch"
	MethodFSRead        = "fs/read"
	MethodFSIndex       = "fs/index"
	MethodFSGitStatus   = "fs/gitStatus"
	MethodFSGitDiff     = "fs/gitDiff"
	MethodFSGitBranches = "fs/gitBranches"
	MethodFSGitCheckout = "fs/gitCheckout"
	MethodFSCreate      = "fs/create"
	MethodFSWrite       = "fs/write"
	MethodFSWriteBegin  = "fs/writeBegin"
	MethodFSWriteChunk  = "fs/writeChunk"
	MethodFSWriteCommit = "fs/writeCommit"
	MethodFSWriteAbort  = "fs/writeAbort"
	MethodFSRename      = "fs/rename"
	MethodFSCopy        = "fs/copy"
	MethodFSCopyAcross  = "fs/copyAcross"
	MethodFSTrash       = "fs/trash"
	MethodFSRestore     = "fs/restore"
	MethodFSTrashList   = "fs/trashList"
	MethodFSTrashPurge  = "fs/trashPurge"
	MethodFSWatch       = "fs/watch"
	MethodFSUnwatch     = "fs/unwatch"

	// Session-scoped agent change review (Phase L3).
	MethodChangesList       = "changes/list"
	MethodChangesDiff       = "changes/diff"
	MethodChangesReject     = "changes/reject"
	MethodChangesRejectTurn = "changes/rejectTurn"
	MethodChangesAccept     = "changes/accept"
	MethodChangesUndo       = "changes/undo"

	// Workspace-scoped interactive PTY terminals (Phase L4).
	MethodTerminalCreate     = "terminal/create"
	MethodTerminalList       = "terminal/list"
	MethodTerminalAttach     = "terminal/attach"
	MethodTerminalDetach     = "terminal/detach"
	MethodTerminalWrite      = "terminal/write"
	MethodTerminalResize     = "terminal/resize"
	MethodTerminalRename     = "terminal/rename"
	MethodTerminalAck        = "terminal/ack"
	MethodTerminalKill       = "terminal/kill"
	MethodTerminalKillClient = "terminal/killClient"

	// Editor language-server relay (Right Panel L2).
	MethodLSPStart = "lsp/start"
	MethodLSPSend  = "lsp/send"
	MethodLSPStop  = "lsp/stop"
)

// ToolHost RPC methods (used by Phase 4 remote SSH `sagittarius proxy`).
const (
	MethodHostInitialize     = "host/initialize"
	MethodHostInfo           = "host/info"
	MethodHostEnv            = "host/env"
	MethodHostEnvRefresh     = "host/env.refresh"
	MethodHostLookPath       = "host/lookPath"
	MethodHostFSStat         = "host/fs.stat"
	MethodHostFSLstat        = "host/fs.lstat"
	MethodHostFSReadDir      = "host/fs.readDir"
	MethodHostFSEvalSymlinks = "host/fs.evalSymlinks"
	MethodHostFSRead         = "host/fs.read"
	MethodHostFSWriteBegin   = "host/fs.writeBegin"
	MethodHostFSWriteChunk   = "host/fs.writeChunk"
	MethodHostFSWriteCommit  = "host/fs.writeCommit"
	MethodHostFSWriteAbort   = "host/fs.writeAbort"
	MethodHostFSMkdirAll     = "host/fs.mkdirAll"
	MethodHostFSRemove       = "host/fs.remove"
	MethodHostFSRename       = "host/fs.rename"
	MethodHostFSWalk         = "host/fs.walk"
	MethodHostFSWatch        = "host/fs.watch"
	MethodHostFSUnwatch      = "host/fs.unwatch"
	MethodHostSymbolsFind    = "host/symbols.find"
	MethodHostProcStart      = "host/proc.start"
	MethodHostProcWrite      = "host/proc.write"
	MethodHostProcCloseStdin = "host/proc.closeStdin"
	MethodHostProcResize     = "host/proc.resize"
	MethodHostProcSignal     = "host/proc.signal"
	MethodHostProcWait       = "host/proc.wait"
	MethodHostProcAck        = "host/proc.ack"
)

// Daemon-to-client notification method.
const (
	NotifyEvent = "event"
)

// Application JSON-RPC error codes.
const (
	ErrCodeVersionMismatch    = -32001
	ErrCodeUnknownSession     = -32002
	ErrCodeWorkspaceReq       = -32003
	ErrCodeTurnInProgress     = -32004
	ErrCodeInvalidImage       = -32005
	ErrCodeFrameTooLarge      = -32006
	ErrCodeAlreadyResolved    = -32007
	ErrCodeSettingsConflict   = -32008
	ErrCodePermissionDenied   = -32009
	ErrCodeHostUnavailable    = -32010
	ErrCodeHostVersionSkew    = -32011
	ErrCodeConsentRequired    = -32012
	ErrCodeCapabilityRequired = -32013
	ErrCodeDaemonDraining     = -32014
	// ErrCodeSessionLive rejects a destructive call (session/delete,
	// project/forget) whose target still has a live session; close it first.
	ErrCodeSessionLive = -32015
	// ErrCodeFSConflict rejects a conditional fs/* mutation whose target changed
	// on disk or already exists.
	ErrCodeFSConflict = -32016
	// ErrCodeFSTooLarge rejects an fs/* read, write, or recursive copy that
	// exceeds protocol byte or entry budgets.
	ErrCodeFSTooLarge = -32017
	// ErrCodeFSProtected rejects access to protected Sagittarius or Git control
	// paths (.sagittarius/trash, .sagittarius/snapshots, .git/hooks, .git/config).
	ErrCodeFSProtected = -32018
	// ErrCodeFSTrashUnavailable reports that moving to .sagittarius/trash failed
	// across filesystems (EXDEV) so the client can ask before permanent deletion.
	ErrCodeFSTrashUnavailable = -32019
	// ErrCodeChangesStale rejects a changes/* mutation whose hunk IDs, revision,
	// turn state, or expected stack sequence no longer match the snapshot store.
	ErrCodeChangesStale = -32020
	// ErrCodeTurnActive rejects a changes/reject or changes/undo call whose
	// target path is currently locked by an in-flight tool write.
	ErrCodeTurnActive = -32021
	// ErrCodeUnknownTerminal rejects a terminal/* call referencing a missing or
	// out-of-workspace terminal ID.
	ErrCodeUnknownTerminal = -32022
	// ErrCodeTerminalLimit rejects terminal/create when the workspace or daemon
	// live-terminal cap is reached.
	ErrCodeTerminalLimit = -32023
	// ErrCodeUnknownLSPSession rejects an lsp/send or lsp/stop call naming a
	// session that does not exist or is owned by another connection.
	ErrCodeUnknownLSPSession = -32024
	// ErrCodeLSPLimit rejects lsp/start when every editor language-server slot
	// is busy and none can be evicted.
	ErrCodeLSPLimit = -32025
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
	EventHostProcOutput      = "proc_output"
	EventHostProcExit        = "proc_exit"
	EventHostFSChanged       = "fs.changed"
	EventRemoteState         = "remote_state"
	EventPlanReady           = "plan_ready"
	EventFilesChanged        = "files_changed"
	EventChangesUpdated      = "changes_updated"
	EventTerminalOutput      = "terminal_output"
	EventTerminalExit        = "terminal_exit"
	EventLSPMessage          = "lsp_message"
	EventLSPExit             = "lsp_exit"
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
