package config

import (
	"encoding/json"
	"os"
	"strings"
)

// PromptMode controls system prompt size for OpenAI-compat providers.
type PromptMode string

const (
	PromptModeLite PromptMode = "lite"
	PromptModeFull PromptMode = "full"
)

// ToolCallParsingMode controls tool-call recovery aggressiveness.
type ToolCallParsingMode string

const (
	ToolCallParsingStrict  ToolCallParsingMode = "strict"
	ToolCallParsingLenient ToolCallParsingMode = "lenient"
	ToolCallParsingLoose   ToolCallParsingMode = "loose"
)

// ProviderInstanceConfig holds per-instance overrides under providers.<id>.*
// Field names match fork settingsSchema.ts (openai / openai-compat sheet).
type ProviderInstanceConfig struct {
	Model        string `json:"model,omitempty"`
	BaseURL      string `json:"baseUrl,omitempty"`
	ContextLimit *int   `json:"contextLimit,omitzero"`
	// ContextLimitUserSet marks contextLimit as an explicit user pin so the
	// model-switch auto-discovery (provider.MaybeSetContextLimit) leaves it
	// alone. Auto-discovered limits set ContextLimit without this flag.
	ContextLimitUserSet  *bool      `json:"contextLimitUserSet,omitzero"`
	CompressionThreshold *float64   `json:"compressionThreshold,omitzero"`
	PreserveFraction     *float64   `json:"preserveFraction,omitzero"`
	PromptMode           PromptMode `json:"promptMode,omitempty"`
	EnableTools          *bool      `json:"enableTools,omitzero"`
	Timeout              *int       `json:"timeout,omitzero"`
	// ConnectTimeout and FirstTokenTimeout are stall budgets in seconds:
	// waiting for response headers, then for the first model output. Nil
	// uses the built-in default; an explicit 0 disables that stage.
	ConnectTimeout       *int                `json:"connectTimeout,omitzero"`
	FirstTokenTimeout    *int                `json:"firstTokenTimeout,omitzero"`
	Temperature          *float64            `json:"temperature,omitzero"`
	ToolCallParsing      ToolCallParsingMode `json:"toolCallParsing,omitempty"`
	SystemPromptOverride string              `json:"systemPromptOverride,omitempty"`
	ReasoningEffort      string              `json:"reasoningEffort,omitempty"`
	UseResponseChaining  *bool               `json:"useResponseChaining,omitzero"`
	WireFormat           WireFormat          `json:"wireFormat,omitempty"`
	WorkspaceID          string              `json:"workspaceId,omitempty"`
	// Project, Location, and CredentialsFile configure Google Cloud providers
	// (gemini-vertex and gemini-enterprise): the Google Cloud project, the
	// location ("global" or a region/multi-region), and an optional path to a
	// credentials JSON file. Engine, Assistant, and Collection configure the
	// Gemini Enterprise Discovery Engine (:streamAssist) target resource. All
	// six are connection fields, so they are global-only.
	Project         string `json:"project,omitempty"`
	Location        string `json:"location,omitempty"`
	Engine          string `json:"engine,omitempty"`
	Assistant       string `json:"assistant,omitempty"`
	Collection      string `json:"collection,omitempty"`
	DataStores      string `json:"dataStores,omitempty"`
	CredentialsFile string `json:"credentialsFile,omitempty"`
	// WebGrounding toggles Discovery Engine toolsSpec.webGroundingSpec on
	// gemini-enterprise (nil defaults to true).
	WebGrounding *bool `json:"webGrounding,omitzero"`
	// ShowThinking reveals the model reasoning box for this provider. Nil
	// inherits the global ui.showThinking; per-model entries can override it.
	ShowThinking *bool `json:"showThinking,omitzero"`
	// ReasoningHistory controls whether assistant reasoning_content is replayed
	// in history and whether older reasoning is pruned ("auto", "keep",
	// "keep-all", "none"). Empty defaults to "auto".
	ReasoningHistory string `json:"reasoningHistory,omitempty"`
	// ChatTemplateKwargs passes Jinja template flags on the openai-chat request
	// body (chat_template_kwargs). Per-model entries override keys by name.
	ChatTemplateKwargs map[string]any `json:"chatTemplateKwargs,omitempty"`

	// Personality selects the system-prompt personality for this provider
	// (e.g. "programmer"). Empty falls back to sagittarius.systemPrompt.personality.
	Personality string `json:"personality,omitempty"`

	// Models holds optional per-model overrides keyed by model id (minimal
	// AD-024 slice: personality + promptMode only). A model entry beats the
	// provider-level Personality/PromptMode for system-prompt resolution.
	Models map[string]ProviderModelConfig `json:"models,omitempty"`

	// ActiveModels is the curated set of models the user has activated for this
	// provider (the /providers model-activation screen writes it; /models reads
	// it). Empty/absent means "not yet curated" -- /models falls back to the
	// configured default model. Models are active by default at browse time.
	ActiveModels []string `json:"activeModels,omitempty"`

	// Phase 11 context-management knobs (active only for openai-chat). Names
	// mirror the fork local.* leaf keys; they live per-provider here because
	// Sagittarius providers differ by config rather than a single local block
	// (AD-003 / AD-015). Unset (nil) means "use the built-in default".
	ToolOutputMaskingEnabled            *bool    `json:"toolOutputMaskingEnabled,omitzero"`
	ToolOutputMaskingProtectionFraction *float64 `json:"toolOutputMaskingProtectionFraction,omitzero"`
	ToolOutputMaskingPrunableFraction   *float64 `json:"toolOutputMaskingPrunableFraction,omitzero"`
	ToolOutputMaskingProtectLatestTurn  *bool    `json:"toolOutputMaskingProtectLatestTurn,omitzero"`

	Extra map[string]json.RawMessage `json:",embed"`
}

// ProviderModelConfig holds per-model overrides under providers.<id>.models.<model>.
// Unknown keys round-trip via Extra.
type ProviderModelConfig struct {
	Personality string     `json:"personality,omitempty"`
	PromptMode  PromptMode `json:"promptMode,omitempty"`
	// Temperature overrides the provider-level temperature for this model only.
	// A nil value inherits the provider instance override (or the model-family rule).
	Temperature *float64 `json:"temperature,omitzero"`
	// ContextLimit overrides the provider-level context window size for this
	// model only. Nil inherits the provider instance value.
	ContextLimit *int `json:"contextLimit,omitzero"`
	// ReasoningEffort overrides the provider-level reasoning effort for this
	// model only (openai-responses wire only; empty inherits provider value).
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	// ShowThinking overrides the provider/global thinking-box visibility for
	// this model only. Nil inherits the provider instance value.
	ShowThinking *bool `json:"showThinking,omitzero"`
	// ReasoningHistory overrides the provider-level reasoningHistory policy for
	// this model ("auto", "keep", "keep-all", "none"). Empty inherits provider.
	ReasoningHistory string `json:"reasoningHistory,omitempty"`
	// ChatTemplateKwargs passes per-model Jinja template flags on the
	// openai-chat request body (chat_template_kwargs), overriding auto-detected
	// or provider-level keys of the same name.
	ChatTemplateKwargs map[string]any `json:"chatTemplateKwargs,omitempty"`
	// ThinkingBudgetTokens caps the tokens this model may spend reasoning in a
	// single round. It is advertised to the provider on every request; servers
	// that understand it (llama.cpp reasoning_budget_tokens, Gemini
	// ThinkingBudget) enforce it themselves. Nil or non-positive means unset.
	ThinkingBudgetTokens *int `json:"thinkingBudgetTokens,omitzero"`
	// HardThinkingBudget enforces ThinkingBudgetTokens client-side for servers
	// that ignore the advertised budget: the round is cut short and re-issued
	// with thinking suppressed. Nil is false.
	HardThinkingBudget *bool `json:"hardThinkingBudget,omitzero"`
	// ReasoningSupported and ReasoningMandatory cache a model's reasoning
	// capability as discovered from the provider's models list (currently only
	// OpenRouter reports this). They are written by
	// provider.MaybeSetReasoningCapability and read by ResolveReasoningRequest;
	// both are nil until discovery runs at least once for this model. Neither
	// field pins an effort itself — ReasoningEffort above remains the explicit
	// user pin, which always wins over the discovered default.
	ReasoningSupported *bool `json:"reasoningSupported,omitzero"`
	ReasoningMandatory *bool `json:"reasoningMandatory,omitzero"`
	// ReasoningEfforts is the provider-advertised list of valid effort levels
	// for this model (e.g. OpenRouter supported_efforts, Anthropic capabilities.effort).
	// Empty until discovery caches it at activation time. Used by /models and validation.
	ReasoningEfforts []string `json:"reasoningEfforts,omitempty"`
	// ThinkingTypes caches Anthropic's capabilities.thinking.types values
	// ("adaptive", "enabled", "disabled", "between_tools").
	ThinkingTypes []string `json:"thinkingTypes,omitempty"`
	// MaxOutputTokens caches the provider-advertised output token cap when
	// known (e.g. Anthropic GET /v1/models max_tokens).
	MaxOutputTokens *int `json:"maxOutputTokens,omitzero"`
	// ReasoningDefaultEffort is the provider-advertised default effort for this
	// model (e.g. OpenRouter default_effort). Empty when unknown.
	ReasoningDefaultEffort string `json:"reasoningDefaultEffort,omitempty"`
	// ReasoningSupportsMaxTokens caches OpenRouter's reasoning.supports_max_tokens
	// flag, indicating that the model throttles thinking via reasoning.max_tokens
	// rather than discrete reasoning.effort strings.
	ReasoningSupportsMaxTokens bool `json:"reasoningSupportsMaxTokens,omitzero"`
	// ReasoningProbed is true when activation-time discovery queried the
	// provider catalog for this model and found no reasoning block. Distinct
	// from ReasoningSupported=false (explicitly not capable): a probed-only
	// model keeps ModelReasoningOptions known=false so the picker still offers
	// an unverified custom entry, while ReasoningCapabilityKnown becomes true
	// so we do not re-fetch the catalog on every save.
	ReasoningProbed bool                       `json:"reasoningProbed,omitzero"`
	Extra           map[string]json.RawMessage `json:",embed"`
}

// IsEmpty reports whether every field is at its zero value, meaning the entry
// carries no user pin and no discovered capability and can be dropped from
// providers.<id>.models rather than persisted as an empty object.
func (c ProviderModelConfig) IsEmpty() bool {
	return c.Personality == "" && c.PromptMode == "" && c.Temperature == nil &&
		c.ContextLimit == nil && c.ReasoningEffort == "" && c.ShowThinking == nil &&
		c.ReasoningHistory == "" && len(c.ChatTemplateKwargs) == 0 &&
		c.ThinkingBudgetTokens == nil && c.HardThinkingBudget == nil &&
		c.ReasoningSupported == nil && c.ReasoningMandatory == nil &&
		len(c.ReasoningEfforts) == 0 && len(c.ThinkingTypes) == 0 &&
		c.MaxOutputTokens == nil && c.ReasoningDefaultEffort == "" &&
		!c.ReasoningSupportsMaxTokens && !c.ReasoningProbed && c.Extra == nil
}

// CustomProviderDefinition is a user-defined OpenAI-compatible provider under
// providers.custom.<id> (fork CustomProviderDefinition).
type CustomProviderDefinition struct {
	DisplayName         string                     `json:"displayName,omitempty"`
	BaseURL             string                     `json:"baseUrl,omitempty"`
	DefaultModel        string                     `json:"defaultModel,omitempty"`
	DefaultContextLimit *int                       `json:"defaultContextLimit,omitzero"`
	APIKeyEnvVar        string                     `json:"apiKeyEnvVar,omitempty"`
	WireFormat          WireFormat                 `json:"wireFormat,omitempty"`
	WorkspaceID         string                     `json:"workspaceId,omitempty"`
	Extra               map[string]json.RawMessage `json:",embed"`
}

// ProvidersSettings is the typed providers.* subset from settings.json.
type ProvidersSettings struct {
	Active          string                              `json:"active,omitempty"`
	OpenAI          *ProviderInstanceConfig             `json:"openai,omitzero"`
	GeminiAPIKey    *ProviderInstanceConfig             `json:"gemini-apikey,omitzero"`
	OpenAIResponses *ProviderInstanceConfig             `json:"openai-responses,omitzero"`
	Custom          map[string]CustomProviderDefinition `json:"custom,omitempty"`
	// Extra holds other provider instance blocks (e.g. gemini-vertex, local-vllm)
	// as raw JSON so round-trip does not drop keys Sagittarius does not model yet.
	Extra map[string]json.RawMessage `json:",embed"`
}

// Settings is the in-memory view of settings.json with typed providers and
// passthrough for all other top-level sections.
type Settings struct {
	Providers   *ProvidersSettings   `json:"providers,omitempty"`
	Sagittarius *SagittariusSettings `json:"sagittarius,omitempty"`
	Security    *SecuritySettings    `json:"security,omitempty"`
	// Raw preserves untouched top-level JSON keys (ui, general, mcp, …).
	Raw map[string]json.RawMessage `json:",embed"`
	// activeProviderPinned marks Providers.Active as an explicit in-process
	// routing override (subagents, mode switches, --model, aux evaluator) so
	// GEMINI_PROVIDER cannot hijack isolated provider targets.
	activeProviderPinned bool
}

// WithPinnedActiveProvider returns a shallow copy of s whose ActiveProvider is
// pinned to providerID, taking precedence over GEMINI_PROVIDER for targeted
// in-process callers (subagents, mode overrides, --model, aux evaluator).
func (s *Settings) WithPinnedActiveProvider(providerID string) *Settings {
	if s == nil {
		return nil
	}
	cp := *s
	if s.Providers != nil {
		ps := *s.Providers
		ps.Active = providerID
		cp.Providers = &ps
	} else {
		cp.Providers = &ProvidersSettings{Active: providerID}
	}
	cp.activeProviderPinned = true
	return &cp
}

// ActiveProvider returns the effective active provider id.
// Explicit in-process pins (WithPinnedActiveProvider) win over GEMINI_PROVIDER;
// otherwise GEMINI_PROVIDER overrides providers.active (fork config.ts / settingsSchema).
func (s *Settings) ActiveProvider() string {
	if s != nil && s.activeProviderPinned && s.Providers != nil && strings.TrimSpace(s.Providers.Active) != "" {
		return s.Providers.Active
	}
	if v := strings.TrimSpace(os.Getenv("GEMINI_PROVIDER")); v != "" {
		return v
	}
	if s != nil && s.Providers != nil {
		return s.Providers.Active
	}
	return ""
}

// ProviderInstance returns the provider instance config for id (after alias
// normalization), or nil when none is configured. Custom providers stored under
// providers.<id> round-trip through Extra.
func (s *Settings) ProviderInstance(id string) *ProviderInstanceConfig {
	if s == nil || s.Providers == nil {
		return nil
	}
	switch NormalizeProviderID(id) {
	case string(BuiltInOpenAI):
		return s.Providers.OpenAI
	case string(BuiltInGeminiAPIKey):
		return s.Providers.GeminiAPIKey
	case string(BuiltInOpenAIResponses):
		return s.Providers.OpenAIResponses
	default:
		if raw, ok := s.Providers.Extra[NormalizeProviderID(id)]; ok {
			if cfg, err := decodeConfigFragment[ProviderInstanceConfig](raw); err == nil {
				return cfg
			}
		}
		return nil
	}
}
