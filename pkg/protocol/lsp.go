package protocol

// Editor language-server relay (Right Panel L2).
//
// The desktop editor runs its own LSP client (@codemirror/lsp-client) and
// speaks raw LSP JSON-RPC. The daemon spawns a dedicated editor-side language
// server per (connection, workspace, language), filters every client message
// through a method allowlist and URI confinement, answers server-to-client
// requests itself (never forwarding workspace/applyEdit or window/showDocument),
// and relays the remaining traffic as opaque JSON strings. The editor server is
// deliberately separate from the agent's post-write diagnostics pool: the
// editor sees unsaved buffers, the agent must see disk truth.

// Wire budgets for lsp/* traffic. Server messages get a larger budget because
// completion lists and workspace symbol results can be large. The server
// budget is half of MaxFrameBytes because the raw message travels as an
// escaped JSON string inside an NDJSON event, and escaping can roughly double
// its size; anything that still does not fit is replaced (responses) or
// dropped (notifications) by the daemon rather than breaking the connection.
const (
	MaxLSPClientMessageBytes = 2 << 20
	MaxLSPServerMessageBytes = 4 << 20
)

// LSPStartResult.Reason values reported when Available is false.
const (
	LSPUnavailableNotInstalled = "not_installed"
	LSPUnavailableUnsupported  = "unsupported"
	LSPUnavailableDisabled     = "disabled"
	LSPUnavailableNoServer     = "no_server"
)

// Event.LSPReason values carried by EventLSPExit.
const (
	LSPExitStopped      = "stopped"
	LSPExitIdle         = "idle"
	LSPExitEvicted      = "evicted"
	LSPExitOverflow     = "overflow"
	LSPExitCrashed      = "crashed"
	LSPExitViolation    = "violation"
	LSPExitDisconnected = "disconnected"
)

// LSPStartParams asks the daemon to start (or reuse) the editor language
// server for LanguageID inside Ref. LanguageID uses LSP languageId values
// ("go", "python", "typescript", "typescriptreact", "javascript",
// "javascriptreact", "rust", "c", "cpp", "java").
type LSPStartParams struct {
	Ref        FSRef  `json:"ref"`
	LanguageID string `json:"languageId"`
}

// LSPStartResult is the reply to lsp/start. When no server can run (binary not
// installed, language unsupported, disabled by settings, or an older peer),
// Available is false, SessionID is empty, and Reason/InstallHint explain why;
// this is not an error so the editor simply runs without language features.
//
// RootURI is the file:// URI the daemon will force into the server's
// initialize request; the client must map document paths relative to it.
type LSPStartResult struct {
	Available   bool   `json:"available"`
	SessionID   string `json:"sessionId,omitempty"`
	RootURI     string `json:"rootUri,omitempty"`
	Server      string `json:"server,omitempty"`
	Reason      string `json:"reason,omitempty"`
	InstallHint string `json:"installHint,omitempty"`
}

// LSPSendParams forwards one raw LSP JSON-RPC message (request, response, or
// notification) from the editor to the server. The call returns as soon as
// the message is filtered and queued; LSP-level responses arrive as
// EventLSPMessage events.
type LSPSendParams struct {
	SessionID string `json:"sessionId"`
	Message   string `json:"message"`
}

// LSPStopParams stops an editor language server owned by the calling
// connection.
type LSPStopParams struct {
	SessionID string `json:"sessionId"`
}
