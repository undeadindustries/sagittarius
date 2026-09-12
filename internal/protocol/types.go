package protocol

// ImplementationInfo identifies one end of a connection.
type ImplementationInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Capabilities describes what a peer supports.
type Capabilities struct {
	Prompt    PromptCapabilities    `json:"prompt"`
	Session   SessionCapabilities   `json:"session"`
	Workspace WorkspaceCapabilities `json:"workspace"`
	Overlays  bool                  `json:"overlays,omitempty"`
}

// PromptCapabilities gates content-block kinds on session/prompt.
type PromptCapabilities struct {
	Image           bool `json:"image"`
	EmbeddedContext bool `json:"embeddedContext"`
}

// SessionCapabilities describes session-level features.
type SessionCapabilities struct {
	Resume   bool `json:"resume"`
	List     bool `json:"list"`
	Complete bool `json:"complete"`
}

// WorkspaceCapabilities describes workspace-picker support.
type WorkspaceCapabilities struct {
	List   bool `json:"list"`
	Open   bool `json:"open"`
	Create bool `json:"create"`
}

// InitializeParams is the client → server initialize request.
type InitializeParams struct {
	ProtocolVersion int                `json:"protocolVersion"`
	ClientInfo      ImplementationInfo `json:"clientInfo"`
	Capabilities    Capabilities       `json:"capabilities"`
}

// InitializeResult is the server reply.
type InitializeResult struct {
	ProtocolVersion   int                `json:"protocolVersion"`
	ServerInfo        ImplementationInfo `json:"serverInfo"`
	Capabilities      Capabilities       `json:"capabilities"`
	CredentialBackend string             `json:"credentialBackend,omitempty"`
	SelfUpdateHint    string             `json:"selfUpdateHint,omitempty"`
}

// SessionNewParams opens a fresh session.
type SessionNewParams struct {
	Root string `json:"root,omitempty"`
	Yolo bool   `json:"yolo,omitempty"`
	Mode string `json:"mode,omitempty"`
}

// SessionResumeParams resumes an existing session.
type SessionResumeParams struct {
	SessionID string `json:"sessionId"`
	Root      string `json:"root,omitempty"`
}

// SessionRef is one row from session/list.
type SessionRef struct {
	SessionID string `json:"sessionId"`
	Slug      string `json:"slug,omitempty"`
	Root      string `json:"root,omitempty"`
	Title     string `json:"title,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Model     string `json:"model,omitempty"`
	Live      bool   `json:"live"`
	Updated   string `json:"updated,omitempty"`
}

// SessionListResult is the session/list reply.
type SessionListResult struct {
	Sessions []SessionRef `json:"sessions"`
}

// SessionHandle is returned by session/new and session/resume.
type SessionHandle struct {
	SessionID string `json:"sessionId"`
	Root      string `json:"root"`
	Mode      string `json:"mode"`
	Model     string `json:"model,omitempty"`
	Provider  string `json:"provider,omitempty"`
}

// ContentBlock is one prompt fragment (MCP/ACP shape).
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
}

// PromptParams is session/prompt.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// CancelParams is session/cancel.
type CancelParams struct {
	SessionID string `json:"sessionId"`
}

// SetModeParams is session/set_mode.
type SetModeParams struct {
	SessionID string `json:"sessionId"`
	Mode      string `json:"mode"`
}

// CompleteParams is session/complete.
type CompleteParams struct {
	SessionID string `json:"sessionId"`
	Input     string `json:"input"`
	Cursor    int    `json:"cursor,omitempty"`
}

// CompleteItem is one completion candidate.
type CompleteItem struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Insert      string `json:"insert"`
	AppendSpace bool   `json:"appendSpace,omitempty"`
}

// CompleteResult is the session/complete reply.
type CompleteResult struct {
	Items       []CompleteItem `json:"items"`
	ReplaceFrom int            `json:"replaceFrom"`
}

// ConfirmParams is the server → client tool/confirm request.
type ConfirmParams struct {
	ID         string `json:"id"`
	SessionID  string `json:"sessionId"`
	ToolName   string `json:"toolName"`
	ToolCallID string `json:"toolCallId,omitempty"`
	Text       string `json:"text,omitempty"`
	Diff       string `json:"diff,omitempty"`
}

// ConfirmResult is the client reply to tool/confirm.
type ConfirmResult struct {
	Decision string `json:"decision"`
}

// AskParams is the server → client ask/reply request.
type AskParams struct {
	ID          string      `json:"id"`
	SessionID   string      `json:"sessionId"`
	Question    string      `json:"question"`
	Options     []AskOption `json:"options"`
	Recommended int         `json:"recommended"`
}

// AskOption is one selectable ask_user answer.
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskResult is the client reply to ask/reply.
type AskResult struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// ResolvedNotice tells sibling clients a confirm/ask was answered.
type ResolvedNotice struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	Decision  string `json:"decision,omitempty"`
}

// Update is one session/update notification payload.
type Update struct {
	Type           string      `json:"type"`
	SessionID      string      `json:"sessionId,omitempty"`
	Text           string      `json:"text,omitempty"`
	ToolName       string      `json:"toolName,omitempty"`
	ToolCallID     string      `json:"toolCallId,omitempty"`
	ExitCode       *int        `json:"exitCode,omitempty"`
	IsError        bool        `json:"isError,omitempty"`
	Diff           string      `json:"diff,omitempty"`
	ScrollbackRole string      `json:"scrollbackRole,omitempty"`
	AskQuestion    string      `json:"askQuestion,omitempty"`
	AskOptions     []AskOption `json:"askOptions,omitempty"`
	AskRecommended int         `json:"askRecommended,omitempty"`
	Mode           string      `json:"mode,omitempty"`
	Left           string      `json:"left,omitempty"`
	Right          string      `json:"right,omitempty"`
	Detail         string      `json:"detail,omitempty"`
}

// WorkspaceListResult is workspace/list.
type WorkspaceListResult struct {
	Projects []WorkspaceRef `json:"projects"`
}

// WorkspaceRef is one known project.
type WorkspaceRef struct {
	Root     string `json:"root"`
	Slug     string `json:"slug,omitempty"`
	Title    string `json:"title,omitempty"`
	Sessions int    `json:"sessions,omitempty"`
}

// WorkspaceOpenParams is workspace/open.
type WorkspaceOpenParams struct {
	Path string `json:"path"`
}

// WorkspaceCreateParams is workspace/create.
type WorkspaceCreateParams struct {
	Path    string `json:"path"`
	GitInit bool   `json:"gitInit,omitempty"`
}

// FSListDirParams is fs/list_dir.
type FSListDirParams struct {
	Path string `json:"path"`
}

// FSListDirResult is the fs/list_dir reply.
type FSListDirResult struct {
	Path    string       `json:"path"`
	Entries []FSDirEntry `json:"entries"`
}

// FSDirEntry is one directory child.
type FSDirEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
}

// SettingsListParams is settings/list.
type SettingsListParams struct {
	Scope string `json:"scope"`
}

// SettingRow is one curated settings row.
type SettingRow struct {
	Key          string   `json:"key"`
	Label        string   `json:"label"`
	Description  string   `json:"description,omitempty"`
	Value        string   `json:"value,omitempty"`
	DefaultValue string   `json:"defaultValue,omitempty"`
	Kind         string   `json:"kind"`
	Choices      []string `json:"choices,omitempty"`
	ReadOnly     bool     `json:"readOnly,omitempty"`
	DefinedHere  bool     `json:"definedHere,omitempty"`
	StatusText   string   `json:"statusText,omitempty"`
}

// SettingsSetParams is settings/set.
type SettingsSetParams struct {
	Scope string `json:"scope"`
	Key   string `json:"key"`
	Value string `json:"value"`
}

// SettingsClearParams is settings/clear.
type SettingsClearParams struct {
	Scope string `json:"scope"`
	Key   string `json:"key"`
}
