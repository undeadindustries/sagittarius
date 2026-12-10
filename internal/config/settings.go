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
	ContextLimit *int   `json:"contextLimit,omitempty"`
	// ContextLimitUserSet marks contextLimit as an explicit user pin so the
	// model-switch auto-discovery (provider.MaybeSetContextLimit) leaves it
	// alone. Auto-discovered limits set ContextLimit without this flag.
	ContextLimitUserSet  *bool      `json:"contextLimitUserSet,omitempty"`
	CompressionThreshold *float64   `json:"compressionThreshold,omitempty"`
	PreserveFraction     *float64   `json:"preserveFraction,omitempty"`
	PromptMode           PromptMode `json:"promptMode,omitempty"`
	EnableTools          *bool      `json:"enableTools,omitempty"`
	Timeout              *int       `json:"timeout,omitempty"`
	// ConnectTimeout and FirstTokenTimeout are stall budgets in seconds:
	// waiting for response headers, then for the first model output. Nil
	// uses the built-in default; an explicit 0 disables that stage.
	ConnectTimeout       *int                `json:"connectTimeout,omitempty"`
	FirstTokenTimeout    *int                `json:"firstTokenTimeout,omitempty"`
	Temperature          *float64            `json:"temperature,omitempty"`
	ToolCallParsing      ToolCallParsingMode `json:"toolCallParsing,omitempty"`
	SystemPromptOverride string              `json:"systemPromptOverride,omitempty"`
	ReasoningEffort      string              `json:"reasoningEffort,omitempty"`
	UseResponseChaining  *bool               `json:"useResponseChaining,omitempty"`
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
	WebGrounding *bool `json:"webGrounding,omitempty"`
	// ShowThinking reveals the model reasoning box for this provider. Nil
	// inherits the global ui.showThinking; per-model entries can override it.
	ShowThinking *bool `json:"showThinking,omitempty"`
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
	ToolOutputMaskingEnabled            *bool    `json:"toolOutputMaskingEnabled,omitempty"`
	ToolOutputMaskingProtectionFraction *float64 `json:"toolOutputMaskingProtectionFraction,omitempty"`
	ToolOutputMaskingPrunableFraction   *float64 `json:"toolOutputMaskingPrunableFraction,omitempty"`
	ToolOutputMaskingProtectLatestTurn  *bool    `json:"toolOutputMaskingProtectLatestTurn,omitempty"`

	Extra map[string]json.RawMessage `json:"-"`
}

// ProviderModelConfig holds per-model overrides under providers.<id>.models.<model>.
// Unknown keys round-trip via Extra.
type ProviderModelConfig struct {
	Personality string     `json:"personality,omitempty"`
	PromptMode  PromptMode `json:"promptMode,omitempty"`
	// Temperature overrides the provider-level temperature for this model only.
	// A nil value inherits the provider instance override (or the model-family rule).
	Temperature *float64 `json:"temperature,omitempty"`
	// ContextLimit overrides the provider-level context window size for this
	// model only. Nil inherits the provider instance value.
	ContextLimit *int `json:"contextLimit,omitempty"`
	// ReasoningEffort overrides the provider-level reasoning effort for this
	// model only (openai-responses wire only; empty inherits provider value).
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	// ShowThinking overrides the provider/global thinking-box visibility for
	// this model only. Nil inherits the provider instance value.
	ShowThinking *bool `json:"showThinking,omitempty"`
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
	ThinkingBudgetTokens *int `json:"thinkingBudgetTokens,omitempty"`
	// HardThinkingBudget enforces ThinkingBudgetTokens client-side for servers
	// that ignore the advertised budget: the round is cut short and re-issued
	// with thinking suppressed. Nil is false.
	HardThinkingBudget *bool `json:"hardThinkingBudget,omitempty"`
	// ReasoningSupported and ReasoningMandatory cache a model's reasoning
	// capability as discovered from the provider's models list (currently only
	// OpenRouter reports this). They are written by
	// provider.MaybeSetReasoningCapability and read by ResolveReasoningRequest;
	// both are nil until discovery runs at least once for this model. Neither
	// field pins an effort itself — ReasoningEffort above remains the explicit
	// user pin, which always wins over the discovered default.
	ReasoningSupported *bool `json:"reasoningSupported,omitempty"`
	ReasoningMandatory *bool `json:"reasoningMandatory,omitempty"`
	// ReasoningEfforts is the provider-advertised list of valid effort levels
	// for this model (e.g. OpenRouter supported_efforts, Anthropic capabilities.effort).
	// Empty until discovery caches it at activation time. Used by /models and validation.
	ReasoningEfforts []string `json:"reasoningEfforts,omitempty"`
	// ThinkingTypes caches Anthropic's capabilities.thinking.types values
	// ("adaptive", "enabled", "disabled", "between_tools").
	ThinkingTypes []string `json:"thinkingTypes,omitempty"`
	// MaxOutputTokens caches the provider-advertised output token cap when
	// known (e.g. Anthropic GET /v1/models max_tokens).
	MaxOutputTokens *int `json:"maxOutputTokens,omitempty"`
	// ReasoningDefaultEffort is the provider-advertised default effort for this
	// model (e.g. OpenRouter default_effort). Empty when unknown.
	ReasoningDefaultEffort string `json:"reasoningDefaultEffort,omitempty"`
	// ReasoningProbed is true when activation-time discovery queried the
	// provider catalog for this model and found no reasoning block. Distinct
	// from ReasoningSupported=false (explicitly not capable): a probed-only
	// model keeps ModelReasoningOptions known=false so the picker still offers
	// an unverified custom entry, while ReasoningCapabilityKnown becomes true
	// so we do not re-fetch the catalog on every save.
	ReasoningProbed bool                       `json:"reasoningProbed,omitempty"`
	Extra           map[string]json.RawMessage `json:"-"`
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
		!c.ReasoningProbed && c.Extra == nil
}

// UnmarshalJSON decodes the known per-model fields and preserves unknown keys.
func (c *ProviderModelConfig) UnmarshalJSON(data []byte) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	c.Extra = make(map[string]json.RawMessage)
	for key, val := range obj {
		switch key {
		case "personality":
			if err := json.Unmarshal(val, &c.Personality); err != nil {
				return err
			}
		case "promptMode":
			if err := json.Unmarshal(val, &c.PromptMode); err != nil {
				return err
			}
		case "temperature":
			var f float64
			if err := json.Unmarshal(val, &f); err != nil {
				return err
			}
			c.Temperature = &f
		case "contextLimit":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return err
			}
			c.ContextLimit = &n
		case "reasoningEffort":
			if err := json.Unmarshal(val, &c.ReasoningEffort); err != nil {
				return err
			}
		case "showThinking":
			if err := json.Unmarshal(val, &c.ShowThinking); err != nil {
				return err
			}
		case "reasoningHistory":
			if err := json.Unmarshal(val, &c.ReasoningHistory); err != nil {
				return err
			}
		case "chatTemplateKwargs":
			if err := json.Unmarshal(val, &c.ChatTemplateKwargs); err != nil {
				return err
			}
		case "thinkingBudgetTokens":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return err
			}
			c.ThinkingBudgetTokens = &n
		case "hardThinkingBudget":
			if err := json.Unmarshal(val, &c.HardThinkingBudget); err != nil {
				return err
			}
		case "reasoningSupported":
			if err := json.Unmarshal(val, &c.ReasoningSupported); err != nil {
				return err
			}
		case "reasoningMandatory":
			if err := json.Unmarshal(val, &c.ReasoningMandatory); err != nil {
				return err
			}
		case "reasoningEfforts":
			if err := json.Unmarshal(val, &c.ReasoningEfforts); err != nil {
				return err
			}
		case "thinkingTypes":
			if err := json.Unmarshal(val, &c.ThinkingTypes); err != nil {
				return err
			}
		case "maxOutputTokens":
			var n int
			if err := json.Unmarshal(val, &n); err != nil {
				return err
			}
			c.MaxOutputTokens = &n
		case "reasoningDefaultEffort":
			if err := json.Unmarshal(val, &c.ReasoningDefaultEffort); err != nil {
				return err
			}
		case "reasoningProbed":
			if err := json.Unmarshal(val, &c.ReasoningProbed); err != nil {
				return err
			}
		default:
			c.Extra[key] = val
		}
	}
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	return nil
}

// MarshalJSON emits the known per-model fields plus any preserved unknown keys.
func (c ProviderModelConfig) MarshalJSON() ([]byte, error) {
	obj := make(map[string]json.RawMessage)
	if c.Personality != "" {
		b, err := json.Marshal(c.Personality)
		if err != nil {
			return nil, err
		}
		obj["personality"] = b
	}
	if c.PromptMode != "" {
		b, err := json.Marshal(c.PromptMode)
		if err != nil {
			return nil, err
		}
		obj["promptMode"] = b
	}
	if c.Temperature != nil {
		b, err := json.Marshal(*c.Temperature)
		if err != nil {
			return nil, err
		}
		obj["temperature"] = b
	}
	if c.ContextLimit != nil {
		b, err := json.Marshal(*c.ContextLimit)
		if err != nil {
			return nil, err
		}
		obj["contextLimit"] = b
	}
	if c.ReasoningEffort != "" {
		b, err := json.Marshal(c.ReasoningEffort)
		if err != nil {
			return nil, err
		}
		obj["reasoningEffort"] = b
	}
	if c.ShowThinking != nil {
		b, err := json.Marshal(*c.ShowThinking)
		if err != nil {
			return nil, err
		}
		obj["showThinking"] = b
	}
	if c.ReasoningHistory != "" {
		b, err := json.Marshal(c.ReasoningHistory)
		if err != nil {
			return nil, err
		}
		obj["reasoningHistory"] = b
	}
	if len(c.ChatTemplateKwargs) > 0 {
		b, err := json.Marshal(c.ChatTemplateKwargs)
		if err != nil {
			return nil, err
		}
		obj["chatTemplateKwargs"] = b
	}
	if c.ThinkingBudgetTokens != nil {
		b, err := json.Marshal(*c.ThinkingBudgetTokens)
		if err != nil {
			return nil, err
		}
		obj["thinkingBudgetTokens"] = b
	}
	if c.HardThinkingBudget != nil {
		b, err := json.Marshal(*c.HardThinkingBudget)
		if err != nil {
			return nil, err
		}
		obj["hardThinkingBudget"] = b
	}
	if c.ReasoningSupported != nil {
		b, err := json.Marshal(*c.ReasoningSupported)
		if err != nil {
			return nil, err
		}
		obj["reasoningSupported"] = b
	}
	if c.ReasoningMandatory != nil {
		b, err := json.Marshal(*c.ReasoningMandatory)
		if err != nil {
			return nil, err
		}
		obj["reasoningMandatory"] = b
	}
	if len(c.ReasoningEfforts) > 0 {
		b, err := json.Marshal(c.ReasoningEfforts)
		if err != nil {
			return nil, err
		}
		obj["reasoningEfforts"] = b
	}
	if len(c.ThinkingTypes) > 0 {
		b, err := json.Marshal(c.ThinkingTypes)
		if err != nil {
			return nil, err
		}
		obj["thinkingTypes"] = b
	}
	if c.MaxOutputTokens != nil {
		b, err := json.Marshal(*c.MaxOutputTokens)
		if err != nil {
			return nil, err
		}
		obj["maxOutputTokens"] = b
	}
	if c.ReasoningDefaultEffort != "" {
		b, err := json.Marshal(c.ReasoningDefaultEffort)
		if err != nil {
			return nil, err
		}
		obj["reasoningDefaultEffort"] = b
	}
	if c.ReasoningProbed {
		b, err := json.Marshal(c.ReasoningProbed)
		if err != nil {
			return nil, err
		}
		obj["reasoningProbed"] = b
	}
	for key, val := range c.Extra {
		obj[key] = val
	}
	return json.Marshal(obj)
}

// CustomProviderDefinition is a user-defined OpenAI-compatible provider under
// providers.custom.<id> (fork CustomProviderDefinition).
type CustomProviderDefinition struct {
	DisplayName         string                     `json:"displayName"`
	BaseURL             string                     `json:"baseUrl"`
	DefaultModel        string                     `json:"defaultModel,omitempty"`
	DefaultContextLimit *int                       `json:"defaultContextLimit,omitempty"`
	APIKeyEnvVar        string                     `json:"apiKeyEnvVar,omitempty"`
	WireFormat          WireFormat                 `json:"wireFormat,omitempty"`
	WorkspaceID         string                     `json:"workspaceId,omitempty"`
	Extra               map[string]json.RawMessage `json:"-"`
}

// ProvidersSettings is the typed providers.* subset from settings.json.
type ProvidersSettings struct {
	Active          string                              `json:"active,omitempty"`
	OpenAI          *ProviderInstanceConfig             `json:"openai,omitempty"`
	GeminiAPIKey    *ProviderInstanceConfig             `json:"gemini-apikey,omitempty"`
	OpenAIResponses *ProviderInstanceConfig             `json:"openai-responses,omitempty"`
	Custom          map[string]CustomProviderDefinition `json:"custom,omitempty"`
	// Extra holds other provider instance blocks (e.g. openai-responses, local-vllm)
	// as raw JSON so round-trip does not drop keys Sagittarius does not model yet.
	Extra map[string]json.RawMessage `json:"-"`
}

// Settings is the in-memory view of settings.json with typed providers and
// passthrough for all other top-level sections.
type Settings struct {
	Providers   *ProvidersSettings
	Sagittarius *SagittariusSettings
	Security    *SecuritySettings
	// Raw preserves untouched top-level JSON keys (ui, general, mcp, …).
	Raw map[string]json.RawMessage
}

// ActiveProvider returns the effective active provider id.
// GEMINI_PROVIDER env var overrides providers.active (fork config.ts / settingsSchema).
func (s *Settings) ActiveProvider() string {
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
			var cfg ProviderInstanceConfig
			if err := json.Unmarshal(raw, &cfg); err == nil {
				return &cfg
			}
		}
		return nil
	}
}
