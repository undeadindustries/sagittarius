package config

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
)

// Personality ids recognized for the system prompt. Canonical home is config so
// both internal/prompt and internal/provider can validate without an import
// cycle (tools imports provider, so provider must not import prompt).
const (
	PersonalityProgrammer        = "programmer"
	PersonalitySysadmin          = "sysadmin"
	PersonalityPersonalAssistant = "personal-assistant"
	PersonalityCreativeAssistant = "creative-assistant"
	PersonalityTeamLead          = "team-lead"
	// PersonalityAssistant is the legacy generic id. It is accepted on read and
	// canonicalized to personal-assistant (see CanonicalPersonality).
	PersonalityAssistant = "assistant"
)

var knownPersonalities = map[string]struct{}{
	PersonalityProgrammer:        {},
	PersonalitySysadmin:          {},
	PersonalityPersonalAssistant: {},
	PersonalityCreativeAssistant: {},
	PersonalityTeamLead:          {},
	PersonalityAssistant:         {},
}

// KnownPersonality reports whether id is a recognized personality (case- and
// space-insensitive). Empty is not recognized.
func KnownPersonality(id string) bool {
	_, ok := knownPersonalities[strings.ToLower(strings.TrimSpace(id))]
	return ok
}

// CanonicalPersonality normalizes id to its canonical personality (lower-cased,
// trimmed, legacy "assistant" -> personal-assistant). Unknown or empty ids
// return the programmer default with ok=false.
func CanonicalPersonality(id string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case PersonalityProgrammer:
		return PersonalityProgrammer, true
	case PersonalitySysadmin:
		return PersonalitySysadmin, true
	case PersonalityPersonalAssistant:
		return PersonalityPersonalAssistant, true
	case PersonalityCreativeAssistant:
		return PersonalityCreativeAssistant, true
	case PersonalityTeamLead:
		return PersonalityTeamLead, true
	case PersonalityAssistant:
		return PersonalityPersonalAssistant, true
	default:
		return PersonalityProgrammer, false
	}
}

// SagittariusMCPConfig configures the MCP client subsystem.
type SagittariusMCPConfig struct {
	// PruneToolSchemas, when true, aggressively trims token usage by truncating
	// MCP tool descriptions to 200 characters and stripping descriptions from
	// parameter properties before sending schemas to the model.
	PruneToolSchemas *bool                      `json:"pruneToolSchemas,omitzero"`
	Extra            map[string]json.RawMessage `json:",embed"`
}

// SagittariusSettings holds Sagittarius-specific settings under the top-level
// "sagittarius" key in settings.json. Unknown sub-keys round-trip via Extra.
type SagittariusSettings struct {
	// DefaultModel is the legacy single global default. It now sits at the bottom
	// of the resolution chain (below the provider instance default) so it never
	// clobbers an active provider's configured model (see modes.ResolveModel).
	DefaultModel string `json:"defaultModel,omitempty"`
	// DefaultModels maps a normalized provider id to its preferred default model.
	// It is the provider-scoped successor to DefaultModel and sits just below the
	// per-mode override, so it beats the raw provider instance / built-in default
	// while still yielding to an explicit mode model (see modes.ResolveModel).
	DefaultModels map[string]string              `json:"defaultModels,omitempty"`
	DefaultMode   string                         `json:"defaultMode,omitempty"`
	Orchestrator  *SagittariusOrchestratorConfig `json:"orchestrator,omitempty"`
	Modes         *SagittariusModes              `json:"modes,omitempty"`
	Subagents     *SagittariusSubagents          `json:"subagents,omitempty"`
	MCP           *SagittariusMCPConfig          `json:"mcp,omitempty"`
	// Compression overrides the model used for context compression /
	// summarization. Empty Model means it follows the live mode-resolved model.
	Compression *SagittariusUtilityConfig `json:"compression,omitempty"`
	// Tools overrides the model used for tool-utility calls. Empty Model means
	// it follows the live mode-resolved model. (Reserved: no model-using tool
	// consumes it yet.)
	Tools *SagittariusUtilityConfig `json:"tools,omitempty"`
	// SystemPrompt sets the global default personality + variant for the system
	// prompt. Provider and per-model overrides take precedence (see
	// prompt.ResolvePersonality / ResolveVariant).
	SystemPrompt *SagittariusSystemPromptConfig `json:"systemPrompt,omitempty"`
	// Snapshots toggles local file snapshots (powering /diff and /undo) and
	// bounds the per-file snapshot size.
	Snapshots *SagittariusSnapshotConfig `json:"snapshots,omitempty"`
	// Verify configures the code-quality verify workflow (run_project_checks fix
	// gating and the optional post-write reminder).
	Verify *SagittariusVerifyConfig `json:"verify,omitempty"`
	// Web configures the built-in google_web_search and web_fetch tools.
	Web *SagittariusWebConfig `json:"web,omitempty"`
	// Edit configures the built-in edit tool.
	Edit *SagittariusEditConfig `json:"edit,omitempty"`
	// Symbols configures the built-in find_symbol code-navigation tool.
	Symbols *SagittariusSymbolsConfig `json:"symbols,omitempty"`
	// EditorLSP configures language servers the desktop editor starts through
	// the daemon (hover, completion, diagnostics). Project-overridable so a
	// single workspace can opt out without changing the global default.
	EditorLSP *EditorLSPSettings `json:"editorLsp,omitempty"`
	// Update configures the self-update feature.
	Update *SagittariusUpdateConfig `json:"update,omitempty"`
	// Goal configures the /goal autonomous mode parameters.
	Goal *SagittariusGoalConfig `json:"goal,omitempty"`
	// Grill configures the /grill interrogation mode parameters.
	Grill *SagittariusGrillConfig `json:"grill,omitempty"`
	// Team configures Team Lead orchestration guardrails.
	Team *SagittariusTeamConfig `json:"team,omitempty"`
	// ReadOnly forces the agent into a read-only inspection mode.
	ReadOnly *bool `json:"readOnly,omitzero"`
	// Sessions configures conversation metadata (auto-titling).
	Sessions *SagittariusSessionsConfig `json:"sessions,omitempty"`
	// MaxToolRounds caps how many tool-call/response cycles the agent may
	// execute per turn. Nil means use the compiled-in default (100).
	// 0 means no cap. Negative values are invalid.
	MaxToolRounds *int `json:"maxToolRounds,omitzero"`
	// ModelSwitchConfirm controls whether interactive model switches warn when
	// live context exceeds ModelSwitchConfirmTokens and switching would reset
	// the prompt cache. Nil defaults to true.
	ModelSwitchConfirm *bool `json:"modelSwitchConfirm,omitzero"`
	// ModelSwitchConfirmTokens sets the live-context threshold (in tokens)
	// above which interactive TUI model switches ask for confirmation because
	// the next request re-reads history uncached. Nil uses the default (100000);
	// 0 disables the confirmation.
	ModelSwitchConfirmTokens *int `json:"modelSwitchConfirmTokens,omitzero"`
	// ContextLimitPreferDiscovered, when true, causes the API-reported context
	// limits to be preferred over manual pins.
	ContextLimitPreferDiscovered *bool `json:"contextLimitPreferDiscovered,omitzero"`
	// ScriptToolEnabled toggles the run_script batch tool (default off).
	ScriptToolEnabled *bool `json:"scriptToolEnabled,omitzero"`
	// ScratchpadEnabled toggles the update_scratchpad working-memory tool
	// (default on).
	ScratchpadEnabled *bool `json:"scratchpadEnabled,omitzero"`
	// SkillsEnabled toggles agent skills altogether — the activate_skill tool,
	// the Skills prompt section, and @skill: mentions (default on).
	SkillsEnabled *bool `json:"skillsEnabled,omitzero"`
	// Memory configures the always-inject MEMORY.md tier.
	Memory *SagittariusMemoryConfig `json:"memory,omitempty"`
	// Chat configures external chat integrations (Google Chat, etc.).
	Chat *SagittariusChatConfig `json:"chat,omitempty"`
	// Debug configures developer/CI assertion flags.
	Debug *SagittariusDebugConfig    `json:"debug,omitempty"`
	Extra map[string]json.RawMessage `json:",embed"`
}

// UnmarshalJSONFrom decodes the sagittarius section and validates typed constraints.
func (s *SagittariusSettings) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain SagittariusSettings
	if err := jsonv2.UnmarshalDecode(dec, (*plain)(s)); err != nil {
		return fmt.Errorf("decode sagittarius section: %w", err)
	}
	return ValidateSagittariusSettings(s)
}

// SagittariusDebugConfig holds developer and CI assertion flags under
// "sagittarius.debug".
type SagittariusDebugConfig struct {
	// AssertPromptCache, when true, fails the turn on any unexpected prompt-prefix
	// break between consecutive rounds. Used by e2e-mock to guard against accidental
	// cache invalidation.
	AssertPromptCache *bool                      `json:"assertPromptCache,omitzero"`
	Extra             map[string]json.RawMessage `json:",embed"`
}

// ResolveAssertPromptCache reports whether strict prompt-cache prefix assertion
// is enabled in settings.
func ResolveAssertPromptCache(s *Settings) bool {
	if s != nil && s.Sagittarius != nil && s.Sagittarius.Debug != nil && s.Sagittarius.Debug.AssertPromptCache != nil {
		return *s.Sagittarius.Debug.AssertPromptCache
	}
	return false
}

// SagittariusChatConfig configures external chat platform bridges.
type SagittariusChatConfig struct {
	GoogleChat *SagittariusGoogleChatConfig `json:"googleChat,omitempty"`
	Extra      map[string]json.RawMessage   `json:",embed"`
}

// SagittariusGoogleChatConfig configures the Google Chat bridge.
type SagittariusGoogleChatConfig struct {
	Enabled         *bool                      `json:"enabled,omitzero"`
	SpaceID         string                     `json:"spaceId,omitempty"`
	AuthorizedUsers []string                   `json:"authorizedUsers,omitempty"`
	ProjectID       string                     `json:"projectId,omitempty"`
	SubscriptionID  string                     `json:"subscriptionId,omitempty"`
	CredentialsFile string                     `json:"credentialsFile,omitempty"`
	MaxResultRunes  *int                       `json:"maxResultRunes,omitzero"`
	ConfirmTimeout  *int                       `json:"confirmTimeout,omitzero"`
	Extra           map[string]json.RawMessage `json:",embed"`
}

// SagittariusUpdateConfig configures the self-update feature.
type SagittariusUpdateConfig struct {
	// AutoCheck controls the background startup update check. Default true.
	AutoCheck *bool                      `json:"autoCheck,omitzero"`
	Extra     map[string]json.RawMessage `json:",embed"`
}

// WebSearchBackend selects the backend used by google_web_search.
type WebSearchBackend string

const (
	// WebSearchBackendAuto cascades Gemini grounding -> Brave Search -> DuckDuckGo.
	WebSearchBackendAuto WebSearchBackend = "auto"
	// WebSearchBackendGemini requires Gemini web grounding without falling back.
	WebSearchBackendGemini WebSearchBackend = "gemini"
	// WebSearchBackendBrave forces the Brave Search API without falling back.
	WebSearchBackendBrave WebSearchBackend = "brave"
	// WebSearchBackendDuckDuckGo forces DuckDuckGo HTML search without keys.
	WebSearchBackendDuckDuckGo WebSearchBackend = "duckduckgo"
)

// ValidWebSearchBackends lists valid sagittarius.web.searchBackend values.
var ValidWebSearchBackends = []string{
	string(WebSearchBackendAuto),
	string(WebSearchBackendGemini),
	string(WebSearchBackendBrave),
	string(WebSearchBackendDuckDuckGo),
}

// IsValidWebSearchBackend reports whether v names a supported search backend.
func IsValidWebSearchBackend(v string) bool {
	switch WebSearchBackend(strings.ToLower(strings.TrimSpace(v))) {
	case WebSearchBackendAuto, WebSearchBackendGemini, WebSearchBackendBrave, WebSearchBackendDuckDuckGo:
		return true
	}
	return false
}

// SagittariusWebConfig configures the built-in google_web_search and web_fetch tools.
// Pointers distinguish unset from explicit values.
type SagittariusWebConfig struct {
	SearchEnabled  *bool  `json:"searchEnabled,omitzero"`
	SearchBackend  string `json:"searchBackend,omitempty"`
	FetchEnabled   *bool  `json:"fetchEnabled,omitzero"`
	DirectWebFetch *bool  `json:"directWebFetch,omitzero"`
	UtilityModel   string `json:"utilityModel,omitempty"`
	// RetryFetchErrors is reserved: it is parsed so existing settings files
	// round-trip unchanged, but no fetch path consumes it yet, so it is
	// deliberately absent from SettingsSchema rather than shown as a dead toggle.
	RetryFetchErrors *bool                      `json:"retryFetchErrors,omitzero"`
	MaxFetchBytes    *int                       `json:"maxFetchBytes,omitzero"`
	Extra            map[string]json.RawMessage `json:",embed"`
}

// SagittariusEditConfig configures the built-in edit tool.
type SagittariusEditConfig struct {
	Enabled *bool                      `json:"enabled,omitzero"`
	Extra   map[string]json.RawMessage `json:",embed"`
}

// SagittariusSymbolsConfig configures the built-in find_symbol tool. Pointers
// distinguish "unset" from an explicit value; both fields default to true.
type SagittariusSymbolsConfig struct {
	// Enabled toggles registration of the find_symbol tool. Default true; set
	// false to rely on an external code-intelligence MCP instead.
	Enabled *bool `json:"enabled,omitzero"`
	// PreferGopls, when true (the default), adds a note to the tool description
	// pointing at gopls MCP tools on Go modules. It never couples the tools at
	// runtime.
	PreferGopls *bool                      `json:"preferGopls,omitzero"`
	Extra       map[string]json.RawMessage `json:",embed"`
}

// EditorLSPSettings configures the desktop editor's language-server relay.
// Pointers distinguish "unset" (inherit global, then the default) from an
// explicit false.
type EditorLSPSettings struct {
	// Enabled toggles editor language features. Default true.
	Enabled *bool                      `json:"enabled,omitzero"`
	Extra   map[string]json.RawMessage `json:",embed"`
}

// SagittariusGoalConfig configures the /goal autonomous mode parameters.
type SagittariusGoalConfig struct {
	// MaxTurns caps the goal loop (default 25).
	MaxTurns *int `json:"maxTurns,omitzero"`
	// EvaluatorProvider overrides the provider used for goal completion checks.
	EvaluatorProvider string `json:"evaluatorProvider,omitempty"`
	// EvaluatorModel overrides the model used for goal completion checks.
	EvaluatorModel string `json:"evaluatorModel,omitempty"`
	// EvaluatorTimeout caps the evaluator call in seconds (default 600).
	EvaluatorTimeout *int `json:"evaluatorTimeout,omitzero"`
	// EvaluatorMaxToolRounds caps the judge agent's read-only tool rounds (default 12, max 30).
	EvaluatorMaxToolRounds *int `json:"evaluatorMaxToolRounds,omitzero"`
	// DefaultBudget sets the token budget if not specified at creation.
	DefaultBudget *int                       `json:"defaultBudget,omitzero"`
	Extra         map[string]json.RawMessage `json:",embed"`
}

// Default Team Lead configuration values.
const (
	DefaultTeamRequirePlanBeforeEdits = true
	DefaultTeamAllowCreateMembers     = true
	DefaultTeamMaxMemberTurns         = 60
	MaxTeamMaxMemberTurns             = 500
)

// SagittariusTeamConfig configures Team Lead mode guardrails.
type SagittariusTeamConfig struct {
	// RequirePlanBeforeEdits enforces a plan review step before a leased Team
	// Member can switch into agent or debug mode (default true).
	RequirePlanBeforeEdits *bool `json:"requirePlanBeforeEdits,omitzero"`
	// AllowCreateMembers controls whether Team Lead may call team_create_member
	// (default true). When false, Team Lead coordinates only user-attached chats.
	AllowCreateMembers *bool `json:"allowCreateMembers,omitzero"`
	// MaxMemberTurns caps total delegated member turns per Team Lead session
	// before pausing for human check-in (default 60; 0 = unlimited).
	MaxMemberTurns *int                       `json:"maxMemberTurns,omitzero"`
	Extra          map[string]json.RawMessage `json:",embed"`
}

// ResolveTeamRequirePlanBeforeEdits returns whether Team Lead requires plan
// approval before member edits (default true).
func ResolveTeamRequirePlanBeforeEdits(s *SagittariusSettings) bool {
	if s == nil || s.Team == nil || s.Team.RequirePlanBeforeEdits == nil {
		return DefaultTeamRequirePlanBeforeEdits
	}
	return *s.Team.RequirePlanBeforeEdits
}

// ResolveTeamAllowCreateMembers returns whether Team Lead is permitted to
// create or adopt Team Member sessions itself (default true).
func ResolveTeamAllowCreateMembers(s *SagittariusSettings) bool {
	if s == nil || s.Team == nil || s.Team.AllowCreateMembers == nil {
		return DefaultTeamAllowCreateMembers
	}
	return *s.Team.AllowCreateMembers
}

// ResolveTeamMaxMemberTurns returns the delegated member-turn cap (default 60;
// 0 = unlimited).
func ResolveTeamMaxMemberTurns(s *SagittariusSettings) int {
	if s == nil || s.Team == nil || s.Team.MaxMemberTurns == nil {
		return DefaultTeamMaxMemberTurns
	}
	if *s.Team.MaxMemberTurns < 0 {
		return DefaultTeamMaxMemberTurns
	}
	return *s.Team.MaxMemberTurns
}

// SagittariusGrillConfig configures the /grill interrogation mode parameters.
type SagittariusGrillConfig struct {
	// SpecDir is the directory the final spec markdown is written into
	// (default "docs/specs").
	SpecDir string `json:"specDir,omitempty"`
	// MaxQuestions is a soft cap on questions per session; advisory only, the
	// directive nudges the model to wrap up as it approaches this count.
	MaxQuestions *int `json:"maxQuestions,omitzero"`
	// Recommend toggles whether the directive requires ask_user to always
	// propose a recommended answer first (default true).
	Recommend *bool                      `json:"recommend,omitzero"`
	Extra     map[string]json.RawMessage `json:",embed"`
}

// DefaultMaxFetchBytes is 250 KiB (water-fill across URLs in one turn).
const DefaultMaxFetchBytes = 250 * 1024

// DefaultMaxExperimentalFetchBytes is 10 MiB for directWebFetch mode.
const DefaultMaxExperimentalFetchBytes = 10 * 1024 * 1024

// SagittariusVerifyConfig configures the verify-after-edit workflow. Pointers
// distinguish "unset" from an explicit value for project-over-global
// resolution; both default to false.
type SagittariusVerifyConfig struct {
	// SuggestAfterWrite, when true, makes the runner emit a one-line reminder to
	// verify after a turn that wrote files. It never runs checks automatically.
	SuggestAfterWrite *bool `json:"suggestAfterWrite,omitzero"`
	// AllowFix, when true, permits run_project_checks to run mutating
	// formatters/auto-fixers (fix=true). Default false because such rewrites are
	// not captured by /undo.
	AllowFix *bool `json:"allowFix,omitzero"`

	AutoCheckAfterWrite     *bool                      `json:"autoCheckAfterWrite,omitzero"`
	AutoCheckModuleWide     *bool                      `json:"autoCheckModuleWide,omitzero"`
	AutoCheckTimeoutSeconds *int                       `json:"autoCheckTimeoutSeconds,omitzero"`
	RepoLocalTools          *string                    `json:"repoLocalTools,omitzero"`
	EditLoopThreshold       *int                       `json:"editLoopThreshold,omitzero"`
	Extra                   map[string]json.RawMessage `json:",embed"`
}

// RepoLocalToolsPolicy defines how repo-local tools are handled.
type RepoLocalToolsPolicy string

const (
	RepoLocalToolsPrompt RepoLocalToolsPolicy = "prompt"
	RepoLocalToolsAllow  RepoLocalToolsPolicy = "allow"
	RepoLocalToolsDeny   RepoLocalToolsPolicy = "deny"
)

// AutoTitlePolicy defines how session auto-titling behaves after the first
// exchange. It follows the same string-policy convention as RepoLocalTools.
type AutoTitlePolicy string

const (
	// AutoTitlePrompt proposes a title and applies it, announcing it as a
	// non-blocking composer line the user can confirm, rename, or ignore.
	AutoTitlePrompt AutoTitlePolicy = "prompt"
	// AutoTitleAuto applies the title silently with no announcement.
	AutoTitleAuto AutoTitlePolicy = "auto"
	// AutoTitleOff skips the title model call entirely, leaving the
	// first-message display fallback.
	AutoTitleOff AutoTitlePolicy = "off"
)

// DefaultMemoryMaxRunes is the compiled-in ceiling for one MEMORY.md file
// (~2k tokens). 0 in settings means unlimited.
const DefaultMemoryMaxRunes = 8192

// SagittariusMemoryConfig configures the always-inject MEMORY.md tier.
type SagittariusMemoryConfig struct {
	// MaxRunes caps one MEMORY.md file. Nil uses DefaultMemoryMaxRunes.
	// 0 means no cap. Negative values are invalid.
	MaxRunes *int                       `json:"maxRunes,omitzero"`
	Extra    map[string]json.RawMessage `json:",embed"`
}

// SagittariusSessionsConfig configures conversation session metadata.
type SagittariusSessionsConfig struct {
	// AutoTitle controls session titling after the first exchange:
	// "prompt" (default), "auto", or "off".
	AutoTitle *string `json:"autoTitle,omitzero"`
	// RecordReasoning controls whether raw reasoning/thinking text is stored
	// in session JSONL files (default false). When false, only token counts and
	// hadReasoning flags are persisted.
	RecordReasoning *bool                      `json:"recordReasoning,omitzero"`
	Extra           map[string]json.RawMessage `json:",embed"`
}

func parseRepoLocalToolsPolicy(s string) RepoLocalToolsPolicy {
	switch RepoLocalToolsPolicy(s) {
	case RepoLocalToolsAllow:
		return RepoLocalToolsAllow
	case RepoLocalToolsDeny:
		return RepoLocalToolsDeny
	default:
		return RepoLocalToolsPrompt
	}
}

// parseAutoTitlePolicy normalizes a raw autoTitle string into a known policy,
// defaulting to AutoTitlePrompt for empty or unrecognized values.
func parseAutoTitlePolicy(s string) AutoTitlePolicy {
	switch AutoTitlePolicy(s) {
	case AutoTitleAuto:
		return AutoTitleAuto
	case AutoTitleOff:
		return AutoTitleOff
	default:
		return AutoTitlePrompt
	}
}

// SessionsAutoTitle reports the auto-titling policy. Project wins over global;
// the default is AutoTitlePrompt.
func SessionsAutoTitle(global, project *Settings) AutoTitlePolicy {
	if v, ok := sessionsStringValue(project, func(c *SagittariusSessionsConfig) *string { return c.AutoTitle }); ok {
		return parseAutoTitlePolicy(v)
	}
	if v, ok := sessionsStringValue(global, func(c *SagittariusSessionsConfig) *string { return c.AutoTitle }); ok {
		return parseAutoTitlePolicy(v)
	}
	return AutoTitlePrompt
}

// DefaultModelSwitchConfirmTokens is the live-context threshold above which
// TUI model switches warn about re-reading uncached context.
const DefaultModelSwitchConfirmTokens = 100_000

// ResolveModelSwitchConfirm reports whether large-context model-switch
// prompt-cache alerts are enabled. Nil defaults to true.
func ResolveModelSwitchConfirm(s *Settings) bool {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.ModelSwitchConfirm == nil {
		return true
	}
	return *s.Sagittarius.ModelSwitchConfirm
}

// ResolveModelSwitchConfirmTokens returns the configured large-context switch
// confirmation threshold in tokens. Nil yields DefaultModelSwitchConfirmTokens;
// non-positive values disable the warning (0).
func ResolveModelSwitchConfirmTokens(s *Settings) int {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.ModelSwitchConfirmTokens == nil {
		return DefaultModelSwitchConfirmTokens
	}
	if *s.Sagittarius.ModelSwitchConfirmTokens <= 0 {
		return 0
	}
	return *s.Sagittarius.ModelSwitchConfirmTokens
}

// SessionsRecordReasoning reports whether raw reasoning text should be recorded in session JSONL.
// Project wins over global; the default is false.
func SessionsRecordReasoning(global, project *Settings) bool {
	if v, ok := sessionsBoolValue(project, func(c *SagittariusSessionsConfig) *bool { return c.RecordReasoning }); ok {
		return v
	}
	if v, ok := sessionsBoolValue(global, func(c *SagittariusSessionsConfig) *bool { return c.RecordReasoning }); ok {
		return v
	}
	return false
}

func sessionsBoolValue(s *Settings, field func(*SagittariusSessionsConfig) *bool) (bool, bool) {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.Sessions == nil {
		return false, false
	}
	v := field(s.Sagittarius.Sessions)
	if v == nil {
		return false, false
	}
	return *v, true
}

func sessionsStringValue(s *Settings, pick func(*SagittariusSessionsConfig) *string) (string, bool) {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.Sessions == nil {
		return "", false
	}
	if v := pick(s.Sagittarius.Sessions); v != nil {
		return *v, true
	}
	return "", false
}

// SagittariusSystemPromptConfig is the scope-level system-prompt selection:
// either a built-in personality and variant, or the name of a custom prompt
// stored under ~/.sagittarius/prompts/. Custom and Personality/Variant are
// mutually exclusive within one scope; writers set one and clear the other.
// Empty fields fall back to the built-in defaults (programmer / full).
type SagittariusSystemPromptConfig struct {
	Custom      string                     `json:"custom,omitempty"`
	Personality string                     `json:"personality,omitempty"`
	Variant     string                     `json:"variant,omitempty"`
	Extra       map[string]json.RawMessage `json:",embed"`
}

// IsEmpty reports whether the config selects nothing, so lower tiers apply.
func (c *SagittariusSystemPromptConfig) IsEmpty() bool {
	return c == nil || (strings.TrimSpace(c.Custom) == "" &&
		strings.TrimSpace(c.Personality) == "" &&
		strings.TrimSpace(c.Variant) == "")
}

// SagittariusUtilityConfig overrides the model for an auxiliary role (context
// compression, tool-utility calls). An empty Model means the role follows the
// live mode-resolved model rather than a fixed override.
type SagittariusUtilityConfig struct {
	Model string                     `json:"model,omitempty"`
	Extra map[string]json.RawMessage `json:",embed"`
}

// SagittariusModes holds per-interaction-mode overrides.
type SagittariusModes struct {
	Plan     *SagittariusModeConfig     `json:"plan,omitempty"`
	Ask      *SagittariusModeConfig     `json:"ask,omitempty"`
	Debug    *SagittariusModeConfig     `json:"debug,omitempty"`
	Agent    *SagittariusModeConfig     `json:"agent,omitempty"`
	TeamLead *SagittariusModeConfig     `json:"team-lead,omitempty"`
	Extra    map[string]json.RawMessage `json:",embed"`
}

// SagittariusModeConfig configures one interaction mode.
type SagittariusModeConfig struct {
	Model string `json:"model,omitempty"`
	// Provider, when non-empty, qualifies the model override with a specific
	// provider id. Entering the mode will switch to this (provider, model) pair
	// so the correct backend and wire-format are used.
	Provider           string                     `json:"provider,omitempty"`
	SystemPromptSuffix string                     `json:"systemPromptSuffix,omitempty"`
	Extra              map[string]json.RawMessage `json:",embed"`
}

// SagittariusSubagents holds subagent enablement and model routing.
//
// Research and coding subagents are independently toggled: research children
// are read-only and coding children write under a declared path lease, so one
// switch cannot express both postures.
type SagittariusSubagents struct {
	// Enabled is the legacy single switch. It is the fallback for
	// Research.Enabled only; it never grants write access.
	Enabled  *bool                     `json:"enabled,omitzero"`
	Research *SagittariusSubagentClass `json:"research,omitempty"`
	Coding   *SagittariusSubagentClass `json:"coding,omitempty"`
	Reviewer *SagittariusSubagentClass `json:"reviewer,omitempty"`
	// MaxAttempts caps how many times the same task (class + description +
	// lease) may be delegated per session. Nil means the compiled-in default
	// (2). 0 means no cap. Negative values are invalid.
	MaxAttempts *int `json:"maxAttempts,omitzero"`
	// MaxConcurrent caps how many subagents run at once. Nil means the
	// compiled-in default (8). 1 runs children serially. Valid range 1-16.
	MaxConcurrent *int `json:"maxConcurrent,omitzero"`
	// MaxToolRounds caps tool-call rounds for all subagent classes unless
	// overridden on a specific class. Nil uses the per-class compiled-in
	// defaults (research 30, coding 45, reviewer 20). 0 means unlimited.
	MaxToolRounds *int                                 `json:"maxToolRounds,omitzero"`
	Default       SagittariusSubagentConfig            `json:"default,omitzero"`
	Named         map[string]SagittariusSubagentConfig `json:",embed"`
}

// SagittariusSubagentClass configures one subagent class (research, coding, or
// reviewer). Provider qualifies Model the same way SagittariusModeConfig does:
// the pair is written together by the picker and resolved together at launch.
type SagittariusSubagentClass struct {
	Enabled         *bool  `json:"enabled,omitzero"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	// MaxToolRounds overrides the tool-round cap for this subagent class. Nil
	// falls back to Subagents.MaxToolRounds, then the class default. 0 means
	// unlimited.
	MaxToolRounds *int `json:"maxToolRounds,omitzero"`
	// MaxFixRounds bounds the automatic fix-and-re-review loop after a failed
	// batch review (reviewer class only). Nil means the compiled-in default
	// (1). 0 means review without fixing. Valid range 0-3.
	MaxFixRounds *int                       `json:"maxFixRounds,omitzero"`
	Extra        map[string]json.RawMessage `json:",embed"`
}

// SagittariusSubagentConfig configures one subagent's model override.
type SagittariusSubagentConfig struct {
	Provider        string                     `json:"provider,omitempty"`
	Model           string                     `json:"model,omitempty"`
	ReasoningEffort string                     `json:"reasoningEffort,omitempty"`
	Extra           map[string]json.RawMessage `json:",embed"`
}

// IsZero reports whether the subagent override has no provider, model,
// reasoningEffort, or unknown keys so omitzero skips empty Default blocks even
// when Extra is an initialized empty map.
func (c SagittariusSubagentConfig) IsZero() bool {
	return c.Provider == "" && c.Model == "" && c.ReasoningEffort == "" && len(c.Extra) == 0
}

var validInteractionModes = map[string]struct{}{
	"agent": {},
	"plan":  {},
	"ask":   {},
	"debug": {},
}

// ResolveMaxToolRounds returns the effective maximum tool-call rounds per turn.
// Nil falls back to defaultRounds (the compiled-in 100). 0 means no cap.
// A negative pin is treated as unset so a corrupt value cannot disable the cap;
// ValidateSagittariusSettings rejects negatives on load.
func ResolveMaxToolRounds(s *SagittariusSettings, defaultRounds int) int {
	if s == nil || s.MaxToolRounds == nil {
		return defaultRounds
	}
	n := *s.MaxToolRounds
	if n < 0 {
		return defaultRounds
	}
	return n
}

// ResolveContextLimitPreferDiscovered returns true if the user has configured
// Sagittarius to prefer API-reported context limits over manual pins.
func ResolveContextLimitPreferDiscovered(s *Settings) bool {
	if s != nil && s.Sagittarius != nil && s.Sagittarius.ContextLimitPreferDiscovered != nil {
		return *s.Sagittarius.ContextLimitPreferDiscovered
	}
	return false
}

// ValidateSagittariusSettings checks typed sagittarius fields for obvious errors.
//
// Per-mode blocks need no validation: both fields are optional. A mode with only
// systemPromptSuffix and no model is valid — ResolveModel falls back to
// sagittarius.defaultModel or the provider default while the suffix still applies.
func ValidateSagittariusSettings(s *SagittariusSettings) error {
	if s == nil {
		return nil
	}
	if dm := strings.TrimSpace(s.DefaultMode); dm != "" {
		if _, ok := validInteractionModes[strings.ToLower(dm)]; !ok {
			return fmt.Errorf("sagittarius.defaultMode %q: want agent, plan, ask, or debug", dm)
		}
	}
	if s.SystemPrompt != nil {
		if v := strings.TrimSpace(s.SystemPrompt.Variant); v != "" {
			switch strings.ToLower(v) {
			case "full", "lite":
			default:
				return fmt.Errorf("sagittarius.systemPrompt.variant %q: want full or lite", v)
			}
		}
	}
	if s.MaxToolRounds != nil && *s.MaxToolRounds < 0 {
		return fmt.Errorf("sagittarius.maxToolRounds must be >= 0 (0 = unlimited), got %d", *s.MaxToolRounds)
	}
	if s.Subagents != nil && s.Subagents.MaxAttempts != nil && *s.Subagents.MaxAttempts < 0 {
		return fmt.Errorf("sagittarius.subagents.maxAttempts must be >= 0 (0 = unlimited), got %d", *s.Subagents.MaxAttempts)
	}
	if s.Subagents != nil && s.Subagents.MaxToolRounds != nil && *s.Subagents.MaxToolRounds < 0 {
		return fmt.Errorf("sagittarius.subagents.maxToolRounds must be >= 0 (0 = unlimited), got %d", *s.Subagents.MaxToolRounds)
	}
	if s.Subagents != nil {
		for _, entry := range []struct {
			name string
			cls  *SagittariusSubagentClass
		}{
			{"research", s.Subagents.Research},
			{"coding", s.Subagents.Coding},
			{"reviewer", s.Subagents.Reviewer},
		} {
			if entry.cls == nil {
				continue
			}
			if entry.cls.MaxToolRounds != nil && *entry.cls.MaxToolRounds < 0 {
				return fmt.Errorf("sagittarius.subagents.%s.maxToolRounds must be >= 0 (0 = unlimited), got %d", entry.name, *entry.cls.MaxToolRounds)
			}
			if eff := strings.TrimSpace(entry.cls.ReasoningEffort); eff != "" && !IsValidSubagentReasoningEffort(eff) {
				return fmt.Errorf("sagittarius.subagents.%s.reasoningEffort %q: want %s or one of %s",
					entry.name, eff, SubagentReasoningEffortDefault, strings.Join(ValidReasoningEffortLevels, ", "))
			}
		}
		if eff := strings.TrimSpace(s.Subagents.Default.ReasoningEffort); eff != "" && !IsValidSubagentReasoningEffort(eff) {
			return fmt.Errorf("sagittarius.subagents.default.reasoningEffort %q: want %s or one of %s",
				eff, SubagentReasoningEffortDefault, strings.Join(ValidReasoningEffortLevels, ", "))
		}
	}
	if s.Subagents != nil && s.Subagents.MaxConcurrent != nil &&
		(*s.Subagents.MaxConcurrent < MinSubagentMaxConcurrent || *s.Subagents.MaxConcurrent > MaxSubagentMaxConcurrent) {
		return fmt.Errorf("sagittarius.subagents.maxConcurrent must be %d-%d, got %d",
			MinSubagentMaxConcurrent, MaxSubagentMaxConcurrent, *s.Subagents.MaxConcurrent)
	}
	if s.Subagents != nil && s.Subagents.Reviewer != nil && s.Subagents.Reviewer.MaxFixRounds != nil &&
		(*s.Subagents.Reviewer.MaxFixRounds < MinSubagentMaxFixRounds || *s.Subagents.Reviewer.MaxFixRounds > MaxSubagentMaxFixRounds) {
		return fmt.Errorf("sagittarius.subagents.reviewer.maxFixRounds must be %d-%d, got %d",
			MinSubagentMaxFixRounds, MaxSubagentMaxFixRounds, *s.Subagents.Reviewer.MaxFixRounds)
	}
	if s.Memory != nil && s.Memory.MaxRunes != nil && *s.Memory.MaxRunes < 0 {
		return fmt.Errorf("sagittarius.memory.maxRunes must be >= 0 (0 = unlimited), got %d", *s.Memory.MaxRunes)
	}
	if s.Web != nil {
		if sb := strings.TrimSpace(s.Web.SearchBackend); sb != "" && !IsValidWebSearchBackend(sb) {
			return fmt.Errorf("sagittarius.web.searchBackend %q: want auto, gemini, brave, or duckduckgo", sb)
		}
	}
	if s.Goal != nil && s.Goal.EvaluatorMaxToolRounds != nil {
		if n := *s.Goal.EvaluatorMaxToolRounds; n < 1 || n > 30 {
			return fmt.Errorf("sagittarius.goal.evaluatorMaxToolRounds must be 1-30, got %d", n)
		}
	}
	if s.Team != nil && s.Team.MaxMemberTurns != nil {
		if n := *s.Team.MaxMemberTurns; n < 0 || n > MaxTeamMaxMemberTurns {
			return fmt.Errorf("sagittarius.team.maxMemberTurns must be 0-%d, got %d", MaxTeamMaxMemberTurns, n)
		}
	}
	return nil
}

// ResolveMemoryMaxRunes returns the effective MEMORY.md rune ceiling.
// Nil falls back to DefaultMemoryMaxRunes. 0 means no cap. A negative pin
// is treated as unset so a corrupt value cannot disable the cap;
// ValidateSagittariusSettings rejects negatives on load.
func ResolveMemoryMaxRunes(s *SagittariusSettings) int {
	if s == nil || s.Memory == nil || s.Memory.MaxRunes == nil {
		return DefaultMemoryMaxRunes
	}
	n := *s.Memory.MaxRunes
	if n < 0 {
		return DefaultMemoryMaxRunes
	}
	return n
}
