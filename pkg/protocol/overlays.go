package protocol

// OKResult acknowledges a mutating RPC with an optional human-readable status
// or summary line.
type OKResult struct {
	OK       bool   `json:"ok"`
	Info     string `json:"info,omitempty"`
	Deferred bool   `json:"deferred,omitempty"`
}

// SessionYoloResult reports the updated session approval state after
// session/yolo toggles yolo mode.
type SessionYoloResult struct {
	Mode   string         `json:"mode"`
	Yolo   bool           `json:"yolo"`
	Status StatusSnapshot `json:"status"`
}

// ShellInputParams delivers interactive PTY keystrokes and/or focus updates to
// an active run_shell_command tool call.
type ShellInputParams struct {
	SessionID  string `json:"sessionId"`
	ToolCallID string `json:"toolCallId"`
	Data       string `json:"data,omitempty"`
	Focus      *bool  `json:"focus,omitempty"`
}

// SubagentCancelParams cancels an in-flight subagent tool call.
type SubagentCancelParams struct {
	SessionID  string `json:"sessionId"`
	ToolCallID string `json:"toolCallId"`
}

// ProviderPresetItem describes one vendor provider template offered in
// onboarding and the custom-provider add wizard.
type ProviderPresetItem struct {
	ID                  string `json:"id"`
	DisplayName         string `json:"displayName"`
	BaseURL             string `json:"baseUrl"`
	APIKeyEnvVar        string `json:"apiKeyEnvVar,omitempty"`
	WireFormat          string `json:"wireFormat"`
	DefaultModel        string `json:"defaultModel,omitempty"`
	DefaultContextLimit int    `json:"defaultContextLimit,omitempty"`
	Note                string `json:"note,omitempty"`
}

// CustomProviderFields carries the editable definition fields for a custom
// provider so clients can round-trip and update definitions cleanly.
type CustomProviderFields struct {
	DisplayName  string `json:"displayName,omitempty"`
	BaseURL      string `json:"baseUrl,omitempty"`
	APIKeyEnvVar string `json:"apiKeyEnvVar,omitempty"`
	WireFormat   string `json:"wireFormat,omitempty"`
	WorkspaceID  string `json:"workspaceId,omitempty"`
}

// ProviderItem describes one configured built-in or custom provider alongside
// its scoped settings and active-model curation.
type ProviderItem struct {
	ID                   string                `json:"id"`
	DisplayID            string                `json:"displayId"`
	DisplayName          string                `json:"displayName"`
	WireFormat           string                `json:"wireFormat"`
	IsCustom             bool                  `json:"isCustom"`
	IsActive             bool                  `json:"isActive"`
	Configured           bool                  `json:"configured"`
	Model                string                `json:"model,omitempty"`
	CurrentModel         string                `json:"currentModel,omitempty"`
	CredentialStatus     string                `json:"credentialStatus,omitempty"`
	ValidSettingKeys     []string              `json:"validSettingKeys,omitempty"`
	EffectiveSettings    map[string]string     `json:"effectiveSettings,omitempty"`
	GlobalSettings       map[string]string     `json:"globalSettings,omitempty"`
	ProjectSettings      map[string]string     `json:"projectSettings,omitempty"`
	ActiveModels         []string              `json:"activeModels,omitempty"`
	GlobalActiveModels   []string              `json:"globalActiveModels,omitempty"`
	ProjectActiveModels  []string              `json:"projectActiveModels,omitempty"`
	SystemPromptPresetID string                `json:"systemPromptPresetId,omitempty"`
	CustomDef            *CustomProviderFields `json:"customDef,omitempty"`
}

// ProvidersListResult returns every configured provider and vendor preset.
type ProvidersListResult struct {
	ActiveProviderID string               `json:"activeProviderId,omitempty"`
	ProjectAvailable bool                 `json:"projectAvailable"`
	Providers        []ProviderItem       `json:"providers"`
	Presets          []ProviderPresetItem `json:"presets"`
}

// ProvidersSwitchParams switches the active provider in Scope.
type ProvidersSwitchParams struct {
	SessionID  string `json:"sessionId"`
	ProviderID string `json:"providerId"`
	Scope      string `json:"scope,omitempty"`
}

// ProvidersSaveCustomParams creates or updates a custom provider definition.
// APIKey is write-only and stored in the credentials backend when non-empty.
//
// APIKeyEnvVar and WorkspaceID are optional-but-clearable on update, so they
// are pointers: absent (nil) leaves the stored value unchanged, while an
// explicit "" clears it. A plain string could not tell "the user emptied this
// field" from "the client did not send it". The other string fields keep
// skip-when-empty semantics because the definition cannot be valid without
// them (baseUrl, wireFormat) or an empty value already has a fallback
// (displayName falls back to the provider id).
type ProvidersSaveCustomParams struct {
	SessionID           string  `json:"sessionId"`
	ProviderID          string  `json:"providerId,omitempty"`
	DisplayName         string  `json:"displayName,omitempty"`
	BaseURL             string  `json:"baseUrl,omitempty"`
	APIKeyEnvVar        *string `json:"apiKeyEnvVar,omitempty"`
	WireFormat          string  `json:"wireFormat,omitempty"`
	DefaultModel        string  `json:"defaultModel,omitempty"`
	DefaultContextLimit int     `json:"defaultContextLimit,omitempty"`
	WorkspaceID         *string `json:"workspaceId,omitempty"`
	APIKey              string  `json:"apiKey,omitempty"`
	Scope               string  `json:"scope,omitempty"`
	IsNew               bool    `json:"isNew,omitempty"`
	Activate            bool    `json:"activate,omitempty"`
}

// ProvidersSaveCustomResult returns the canonical provider ID written and, when
// Activate was requested, the updated live session status.
type ProvidersSaveCustomResult struct {
	ProviderID string          `json:"providerId"`
	Status     *StatusSnapshot `json:"status,omitempty"`
}

// ProvidersRemoveCustomParams deletes a custom provider definition.
type ProvidersRemoveCustomParams struct {
	SessionID  string `json:"sessionId"`
	ProviderID string `json:"providerId"`
}

// ProvidersSecretParams stores or clears a write-only provider credential
// (Kind: "apiKey" or "serviceAccount").
type ProvidersSecretParams struct {
	SessionID  string `json:"sessionId"`
	ProviderID string `json:"providerId"`
	Kind       string `json:"kind"`
	Value      string `json:"value,omitempty"`
	Clear      bool   `json:"clear,omitempty"`
}

// ProvidersSettingParams mutates or clears a provider instance setting, model,
// or system-prompt preset in Scope.
type ProvidersSettingParams struct {
	SessionID          string `json:"sessionId"`
	ProviderID         string `json:"providerId"`
	Scope              string `json:"scope,omitempty"`
	Key                string `json:"key,omitempty"`
	Value              string `json:"value,omitempty"`
	Clear              bool   `json:"clear,omitempty"`
	ResetAll           bool   `json:"resetAll,omitempty"`
	SystemPromptPreset string `json:"systemPromptPreset,omitempty"`
}

// ProvidersIDParams identifies one provider in SessionID for discovery or
// connection testing.
type ProvidersIDParams struct {
	SessionID  string `json:"sessionId"`
	ProviderID string `json:"providerId"`
}

// ProvidersDiscoverResult returns discovered endpoint models alongside the
// current curated active set.
type ProvidersDiscoverResult struct {
	Models       []string `json:"models"`
	ActiveModels []string `json:"activeModels,omitempty"`
	CurrentModel string   `json:"currentModel,omitempty"`
}

// ProvidersCurateParams persists the curated active-model set for ProviderID.
type ProvidersCurateParams struct {
	SessionID  string   `json:"sessionId"`
	ProviderID string   `json:"providerId"`
	Scope      string   `json:"scope,omitempty"`
	Models     []string `json:"models"`
}

// ProvidersCurateResult reports the outcome of providers/curate, including any
// live-model coercion applied when the active model was removed from the
// curated set.
type ProvidersCurateResult struct {
	OK           bool            `json:"ok"`
	CoercedModel string          `json:"coercedModel,omitempty"`
	Status       *StatusSnapshot `json:"status,omitempty"`
}

// ProvidersTestResult reports the one-line summary from a live connection test.
type ProvidersTestResult struct {
	Summary string `json:"summary"`
}

// OnboardingPrepareParams provisions a provider during first-run setup
// (Kind: "gemini", "vertex", "enterprise", "preset", or "custom").
type OnboardingPrepareParams struct {
	SessionID          string `json:"sessionId"`
	Kind               string `json:"kind"`
	PresetID           string `json:"presetId,omitempty"`
	APIKey             string `json:"apiKey,omitempty"`
	BaseURL            string `json:"baseUrl,omitempty"`
	ServiceAccountJSON string `json:"serviceAccountJson,omitempty"`
	Project            string `json:"project,omitempty"`
	Location           string `json:"location,omitempty"`
	Engine             string `json:"engine,omitempty"`
}

// OnboardingPrepareResult returns the provisioned provider ID ready for model
// discovery and completion.
type OnboardingPrepareResult struct {
	ProviderID string `json:"providerId"`
}

// OnboardingCompleteParams finalizes first-run setup with the chosen provider
// and model.
type OnboardingCompleteParams struct {
	SessionID  string `json:"sessionId"`
	ProviderID string `json:"providerId"`
	Model      string `json:"model"`
}

// ActiveModelItem describes one activated (provider, model) pair with its
// scoped per-model settings and reasoning metadata.
type ActiveModelItem struct {
	ProviderID       string            `json:"providerId"`
	DisplayID        string            `json:"displayId"`
	DisplayName      string            `json:"displayName"`
	Model            string            `json:"model"`
	ToolsEnabled     bool              `json:"toolsEnabled"`
	SwitchWarning    string            `json:"switchWarning,omitempty"`
	GlobalSettings   map[string]string `json:"globalSettings,omitempty"`
	ProjectSettings  map[string]string `json:"projectSettings,omitempty"`
	ChatSettings     map[string]string `json:"chatSettings,omitempty"`
	CapabilityHint   string            `json:"capabilityHint,omitempty"`
	ReasoningEfforts []string          `json:"reasoningEfforts,omitempty"`
	DefaultEffort    string            `json:"defaultEffort,omitempty"`
	ReasoningKnown   bool              `json:"reasoningKnown,omitempty"`
	Pending          bool              `json:"pending,omitempty"`
}

// ModelsListResult returns all activated models across providers, together
// with the live session selection and the resolved agent-mode execution target
// used as the default when approving a pending plan.
type ModelsListResult struct {
	CurrentProviderID      string            `json:"currentProviderId,omitempty"`
	CurrentModel           string            `json:"currentModel,omitempty"`
	OrchestratorEnabled    bool              `json:"orchestratorEnabled,omitempty"`
	OrchestratorConfigured bool              `json:"orchestratorConfigured,omitempty"`
	OrchestratorSummary    string            `json:"orchestratorSummary,omitempty"`
	OrchestratorPending    bool              `json:"orchestratorPending,omitempty"`
	AgentTargetProviderID  string            `json:"agentTargetProviderId,omitempty"`
	AgentTargetModel       string            `json:"agentTargetModel,omitempty"`
	AgentTargetFromMode    bool              `json:"agentTargetFromMode,omitempty"`
	ProjectAvailable       bool              `json:"projectAvailable"`
	Models                 []ActiveModelItem `json:"models"`
}

// ModelsSelectParams switches the active provider and model in Scope, or
// toggles Orchestrator multi-model auto-routing when Orchestrator is non-nil.
type ModelsSelectParams struct {
	SessionID    string `json:"sessionId"`
	ProviderID   string `json:"providerId,omitempty"`
	Model        string `json:"model,omitempty"`
	Orchestrator *bool  `json:"orchestrator,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// ModelsSelectResult returns the updated session handle and any context-window
// fit warning.
type ModelsSelectResult struct {
	Notice   string        `json:"notice,omitempty"`
	Session  SessionHandle `json:"session"`
	Deferred bool          `json:"deferred,omitempty"`
}

// ModelsSettingParams sets or clears a per-model override in Scope.
type ModelsSettingParams struct {
	SessionID  string `json:"sessionId"`
	ProviderID string `json:"providerId"`
	Model      string `json:"model"`
	Scope      string `json:"scope,omitempty"`
	Key        string `json:"key"`
	Value      string `json:"value,omitempty"`
	Clear      bool   `json:"clear,omitempty"`
}

// ReasoningCycleResult reports the newly selected reasoning effort after
// reasoning/cycle (Alt+R).
type ReasoningCycleResult struct {
	Level       string         `json:"level"`
	Description string         `json:"description"`
	Status      StatusSnapshot `json:"status"`
	Deferred    bool           `json:"deferred,omitempty"`
}

// ModeRouteItem describes one mode or subagent slot override, including
// per-scope pins so clients can show inheritance when switching scopes.
type ModeRouteItem struct {
	Slot            string `json:"slot"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	GlobalProvider  string `json:"globalProvider,omitempty"`
	GlobalModel     string `json:"globalModel,omitempty"`
	ProjectProvider string `json:"projectProvider,omitempty"`
	ProjectModel    string `json:"projectModel,omitempty"`
	ChatProvider    string `json:"chatProvider,omitempty"`
	ChatModel       string `json:"chatModel,omitempty"`
	Pending         bool   `json:"pending,omitempty"`
}

// ModeModelChoice describes one selectable (provider, model) option in /modes
// and /subagents.
type ModeModelChoice struct {
	ProviderID string `json:"providerId,omitempty"`
	DisplayID  string `json:"displayId,omitempty"`
	Model      string `json:"model,omitempty"`
	IsClear    bool   `json:"isClear,omitempty"`
}

// ModesGetResult returns current routing overrides for both interaction modes
// and subagent slots.
type ModesGetResult struct {
	ProjectAvailable       bool              `json:"projectAvailable"`
	OrchestratorEnabled    bool              `json:"orchestratorEnabled,omitempty"`
	OrchestratorConfigured bool              `json:"orchestratorConfigured,omitempty"`
	OrchestratorSummary    string            `json:"orchestratorSummary,omitempty"`
	OrchestratorPending    bool              `json:"orchestratorPending,omitempty"`
	ChatOrchestrator       *bool             `json:"chatOrchestrator,omitempty"`
	ProjectOrchestrator    *bool             `json:"projectOrchestrator,omitempty"`
	GlobalOrchestrator     *bool             `json:"globalOrchestrator,omitempty"`
	ResearchEnabled        bool              `json:"researchEnabled"`
	CodingEnabled          bool              `json:"codingEnabled"`
	ReviewerEnabled        bool              `json:"reviewerEnabled"`
	ResearchProjectEnabled bool              `json:"researchProjectEnabled"`
	CodingProjectEnabled   bool              `json:"codingProjectEnabled"`
	ReviewerProjectEnabled bool              `json:"reviewerProjectEnabled"`
	ResearchGlobalEnabled  bool              `json:"researchGlobalEnabled"`
	CodingGlobalEnabled    bool              `json:"codingGlobalEnabled"`
	ReviewerGlobalEnabled  bool              `json:"reviewerGlobalEnabled"`
	ResearchProjectOwned   bool              `json:"researchProjectOwned,omitempty"`
	CodingProjectOwned     bool              `json:"codingProjectOwned,omitempty"`
	ReviewerProjectOwned   bool              `json:"reviewerProjectOwned,omitempty"`
	ResearchChatOwned      bool              `json:"researchChatOwned,omitempty"`
	CodingChatOwned        bool              `json:"codingChatOwned,omitempty"`
	ReviewerChatOwned      bool              `json:"reviewerChatOwned,omitempty"`
	ResearchPending        bool              `json:"researchPending,omitempty"`
	CodingPending          bool              `json:"codingPending,omitempty"`
	ReviewerPending        bool              `json:"reviewerPending,omitempty"`
	SubagentsHeader        string            `json:"subagentsHeader,omitempty"`
	Modes                  []ModeRouteItem   `json:"modes"`
	Subagents              []ModeRouteItem   `json:"subagents"`
	ActiveModels           []ModeModelChoice `json:"activeModels"`
}

// ModesSetParams sets, clears, or resets routing overrides for Target ("modes",
// "subagents", "subagents_enabled", or "orchestrator").
type ModesSetParams struct {
	SessionID  string `json:"sessionId"`
	Target     string `json:"target"`
	Slot       string `json:"slot,omitempty"`
	ProviderID string `json:"providerId,omitempty"`
	Model      string `json:"model,omitempty"`
	Scope      string `json:"scope,omitempty"`
	Clear      bool   `json:"clear,omitempty"`
	ResetAll   bool   `json:"resetAll,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
}

// MCPServerForm carries the editable configuration fields for an MCP server.
// Bearer and OAuthClientSecret are write-only and stored in the credentials
// layer when non-empty.
type MCPServerForm struct {
	Name                   string  `json:"name"`
	Transport              string  `json:"transport"`
	Command                string  `json:"command,omitempty"`
	Args                   string  `json:"args,omitempty"`
	URL                    string  `json:"url,omitempty"`
	Env                    string  `json:"env,omitempty"`
	Headers                string  `json:"headers,omitempty"`
	Bearer                 string  `json:"bearer,omitempty"`
	Timeout                string  `json:"timeout,omitempty"`
	Description            string  `json:"description,omitempty"`
	RunsOn                 string  `json:"runsOn,omitempty"`
	Trust                  bool    `json:"trust,omitempty"`
	Disabled               bool    `json:"disabled,omitempty"`
	ClearBearerToken       bool    `json:"clearBearerToken,omitempty"`
	ReadOnlyTools          *string `json:"readOnlyTools,omitempty"`
	OAuthClientID          *string `json:"oauthClientId,omitempty"`
	OAuthClientSecret      string  `json:"oauthClientSecret,omitempty"`
	ClearOAuthClientSecret bool    `json:"clearOAuthClientSecret,omitempty"`
	OAuthScopes            *string `json:"oauthScopes,omitempty"`
	OAuthRedirectPort      *string `json:"oauthRedirectPort,omitempty"`
	OAuthClientMetadataURL *string `json:"oauthClientMetadataUrl,omitempty"`
}

// MCPServerItem describes one configured MCP server and its editable form.
type MCPServerItem struct {
	Name                 string         `json:"name"`
	Transport            string         `json:"transport"`
	Detail               string         `json:"detail,omitempty"`
	Status               string         `json:"status,omitempty"`
	LastError            string         `json:"lastError,omitempty"`
	ToolCount            int            `json:"toolCount"`
	Disabled             bool           `json:"disabled"`
	Editable             bool           `json:"editable"`
	Source               string         `json:"source,omitempty"`
	Scope                string         `json:"scope,omitempty"`
	HasBearerToken       bool           `json:"hasBearerToken,omitempty"`
	HasOAuthToken        bool           `json:"hasOAuthToken,omitempty"`
	HasOAuthClientSecret bool           `json:"hasOAuthClientSecret,omitempty"`
	Form                 *MCPServerForm `json:"form,omitempty"`
}

// MCPListResult returns every configured MCP server.
type MCPListResult struct {
	ProjectAvailable bool            `json:"projectAvailable"`
	Servers          []MCPServerItem `json:"servers"`
}

// MCPSaveParams adds or updates an MCP server in Scope.
type MCPSaveParams struct {
	SessionID        string        `json:"sessionId"`
	OriginalName     string        `json:"originalName,omitempty"`
	OriginalScope    string        `json:"originalScope,omitempty"`
	Scope            string        `json:"scope,omitempty"`
	ClearBearerToken bool          `json:"clearBearerToken,omitempty"`
	Form             MCPServerForm `json:"form"`
}

// MCPNameParams identifies one MCP server in SessionID.
type MCPNameParams struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
}

// MCPToggleParams enables or disables one MCP server.
type MCPToggleParams struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
	Disabled  bool   `json:"disabled"`
}

// MCPOAuthStartParams starts an interactive OAuth 2.1 Authorization Code + PKCE
// sign-in flow for an HTTP or SSE MCP server.
type MCPOAuthStartParams struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
}

// MCPOAuthStartResult returns the authorization URL and loopback callback URI
// for an initiated MCP OAuth flow.
type MCPOAuthStartResult struct {
	FlowID      string `json:"flowId"`
	ServerName  string `json:"serverName"`
	AuthURL     string `json:"authUrl"`
	RedirectURL string `json:"redirectUrl"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
}

// MCPOAuthWaitParams awaits completion of a pending MCP OAuth flow.
type MCPOAuthWaitParams struct {
	SessionID string `json:"sessionId"`
	FlowID    string `json:"flowId"`
}

// MCPOAuthCompleteParams completes a pending MCP OAuth flow using a manually
// pasted callback URL (for remote SSH or brain-remote sessions).
type MCPOAuthCompleteParams struct {
	SessionID   string `json:"sessionId"`
	FlowID      string `json:"flowId"`
	CallbackURL string `json:"callbackUrl"`
}

// MCPOAuthCancelParams aborts a pending MCP OAuth flow and closes its loopback
// callback listener.
type MCPOAuthCancelParams struct {
	SessionID string `json:"sessionId"`
	FlowID    string `json:"flowId"`
}

// MCPOAuthLogoutParams deletes the stored OAuth token for Name and reloads MCP
// connections.
type MCPOAuthLogoutParams struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
}

// BuiltinToolItem describes one built-in or skill tool in tools/list.
type BuiltinToolItem struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source,omitempty"`
}

// MCPToolItem describes one discovered MCP tool and its filter flags.
type MCPToolItem struct {
	Name                string `json:"name"`
	WireName            string `json:"wireName"`
	Description         string `json:"description,omitempty"`
	Enabled             bool   `json:"enabled"`
	ReadOnly            bool   `json:"readOnly"`
	ReadOnlyFromHint    bool   `json:"readOnlyFromHint,omitempty"`
	ReadOnlyFromPattern bool   `json:"readOnlyFromPattern,omitempty"`
}

// MCPToolGroup groups one MCP server's tools and discovery status.
type MCPToolGroup struct {
	Server string        `json:"server"`
	Status string        `json:"status,omitempty"`
	Err    string        `json:"err,omitempty"`
	Scope  string        `json:"scope,omitempty"`
	Trust  bool          `json:"trust,omitempty"`
	Tools  []MCPToolItem `json:"tools"`
}

// ToolsListResult returns built-in tools and per-server MCP tools.
type ToolsListResult struct {
	Builtins []BuiltinToolItem `json:"builtins"`
	Servers  []MCPToolGroup    `json:"servers"`
}

// ToolsToggleParams updates Enabled and/or ReadOnly for one MCP tool.
type ToolsToggleParams struct {
	SessionID string `json:"sessionId"`
	Server    string `json:"server"`
	Tool      string `json:"tool"`
	Enabled   *bool  `json:"enabled,omitempty"`
	ReadOnly  *bool  `json:"readOnly,omitempty"`
}

// SystemPromptPresetItem describes one built-in personality/variant preset.
type SystemPromptPresetItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Personality string `json:"personality"`
	Variant     string `json:"variant"`
}

// PromptsListResult returns built-in presets, saved custom prompt names, and
// the active selection.
type PromptsListResult struct {
	CurrentID        string                   `json:"currentId,omitempty"`
	ChatID           string                   `json:"chatId,omitempty"`
	GlobalID         string                   `json:"globalId,omitempty"`
	ProjectID        string                   `json:"projectId,omitempty"`
	ProjectAvailable bool                     `json:"projectAvailable"`
	Presets          []SystemPromptPresetItem `json:"presets"`
	CustomNames      []string                 `json:"customNames"`
}

// PromptsGetParams requests the body of a saved custom system prompt.
type PromptsGetParams struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
}

// PromptsGetResult returns the body of a saved custom system prompt.
type PromptsGetResult struct {
	Name string `json:"name"`
	Body string `json:"body"`
}

// PromptsSelectParams applies (or clears when PresetID is empty) a built-in
// preset or custom prompt in Scope.
type PromptsSelectParams struct {
	SessionID string `json:"sessionId"`
	PresetID  string `json:"presetId,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

// PromptsSelectResult returns the confirmation message and refreshed status.
type PromptsSelectResult struct {
	Info     string         `json:"info,omitempty"`
	Status   StatusSnapshot `json:"status"`
	Deferred bool           `json:"deferred,omitempty"`
}

// PromptsSaveParams creates, updates, imports, or renames a custom prompt.
type PromptsSaveParams struct {
	SessionID  string `json:"sessionId"`
	Name       string `json:"name"`
	Body       string `json:"body,omitempty"`
	ImportPath string `json:"importPath,omitempty"`
	Create     bool   `json:"create,omitempty"`
	RenameFrom string `json:"renameFrom,omitempty"`
}

// PromptsDeleteParams deletes a custom system prompt by name.
type PromptsDeleteParams struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
}

// MemoryEntryItem describes one memory entry in MEMORY.md order (1-based Index
// matches /memory remove).
type MemoryEntryItem struct {
	Index int    `json:"index"`
	Scope string `json:"scope"`
	Path  string `json:"path"`
	Text  string `json:"text"`
	Date  string `json:"date,omitempty"`
}

// MemoryUsageItem reports rune usage against the configured cap for one
// MEMORY.md file.
type MemoryUsageItem struct {
	Scope    string `json:"scope"`
	Path     string `json:"path"`
	Runes    int    `json:"runes"`
	MaxRunes int    `json:"maxRunes"`
}

// MemoryGetResult returns MEMORY.md entries, per-file usage, standing session
// constraints, and the session read-only posture.
type MemoryGetResult struct {
	ProjectAvailable bool              `json:"projectAvailable"`
	ReadOnly         bool              `json:"readOnly"`
	Entries          []MemoryEntryItem `json:"entries"`
	Usage            []MemoryUsageItem `json:"usage"`
	Constraints      []string          `json:"constraints"`
}

// MemoryMutateParams performs one mutation on MEMORY.md, standing constraints,
// or session read-only posture.
// Action values: "add", "remove", "compactPreview", "compactApply",
// "compactAbort", "reload", "constraintAdd", "constraintsClear", "setReadOnly".
type MemoryMutateParams struct {
	SessionID string `json:"sessionId"`
	Action    string `json:"action"`
	Scope     string `json:"scope,omitempty"`
	Text      string `json:"text,omitempty"`
	Index     int    `json:"index,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

// HookInfoItem describes one loaded lifecycle hook for the Hooks settings tab.
type HookInfoItem struct {
	Event       string `json:"event"`
	Matcher     string `json:"matcher,omitempty"`
	Sequential  bool   `json:"sequential,omitempty"`
	Name        string `json:"name"`
	Command     string `json:"command"`
	Source      string `json:"source"`
	Enabled     bool   `json:"enabled"`
	Trusted     bool   `json:"trusted"`
	Timeout     int    `json:"timeout,omitempty"`
	Description string `json:"description,omitempty"`
	RunsOn      string `json:"runsOn,omitempty"`
}

// HooksListResult returns the global hooks enablement state and every loaded
// hook definition.
type HooksListResult struct {
	GlobalEnabled bool           `json:"globalEnabled"`
	Hooks         []HookInfoItem `json:"hooks"`
}

// HooksMutateParams performs one lifecycle hooks action.
// Action values: "enable", "disable", "enableAll", "disableAll", "trust",
// "trustAll", "reload", "test". Optional Event, Source, and Command fields
// disambiguate colliding hook names on "trust" and "test".
type HooksMutateParams struct {
	SessionID string `json:"sessionId"`
	Action    string `json:"action"`
	Name      string `json:"name,omitempty"`
	Event     string `json:"event,omitempty"`
	Source    string `json:"source,omitempty"`
	Command   string `json:"command,omitempty"`
}

// SkillInfoItem describes one discovered agent skill.
type SkillInfoItem struct {
	Name                string   `json:"name"`
	Description         string   `json:"description,omitempty"`
	Location            string   `json:"location,omitempty"`
	Disabled            bool     `json:"disabled,omitempty"`
	IsBuiltin           bool     `json:"isBuiltin,omitempty"`
	ExtensionName       string   `json:"extensionName,omitempty"`
	ProjectScoped       bool     `json:"projectScoped,omitempty"`
	OverriddenLocations []string `json:"overriddenLocations,omitempty"`
}

// AgentInfoItem describes one discovered local agent definition.
type AgentInfoItem struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Location    string `json:"location,omitempty"`
}

// CatalogGetResult returns discovered skills and local agents for the session.
type CatalogGetResult struct {
	SkillsEnabled bool            `json:"skillsEnabled"`
	Skills        []SkillInfoItem `json:"skills"`
	Agents        []AgentInfoItem `json:"agents"`
}

// CatalogReloadParams reloads skills, agents, or both ("skills" | "agents" | "all").
type CatalogReloadParams struct {
	SessionID string `json:"sessionId"`
	Target    string `json:"target"`
}

// BgProcItem describes one tracked background shell process.
type BgProcItem struct {
	PID       int    `json:"pid"`
	PGID      int    `json:"pgid,omitempty"`
	Command   string `json:"command"`
	StartedAt string `json:"startedAt"`
	Status    string `json:"status"`
	ExitCode  int    `json:"exitCode"`
	LogPath   string `json:"logPath,omitempty"`
}

// BgProcListResult returns all background processes tracked by SessionID.
type BgProcListResult struct {
	Processes []BgProcItem `json:"processes"`
}

// BgProcPIDParams identifies one background process by PID.
type BgProcPIDParams struct {
	SessionID string `json:"sessionId"`
	PID       int    `json:"pid"`
}

// BgProcOutputResult returns the tail output of PID.
type BgProcOutputResult struct {
	PID    int    `json:"pid"`
	Output string `json:"output"`
}
