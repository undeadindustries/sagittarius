package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelReasoningRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		wireFormat WireFormat
		model      string
		wantMatch  bool
		wantMech   ReasoningMechanism
		wantDyn    bool
		wantMand   bool
		wantEffort []string
	}{
		{"gemini-3 dynamic", WireFormatGemini, "gemini-3-pro", true, ReasoningMechanismGeminiDynamic, true, false, []string{"minimal", "low", "medium", "high"}},
		{"gemini-3.8 dynamic", WireFormatGemini, "gemini-3.8-flash", true, ReasoningMechanismGeminiDynamic, true, false, []string{"minimal", "low", "medium", "high"}},
		{"gemini-4 future dynamic", WireFormatGemini, "gemini-4-flash", true, ReasoningMechanismGeminiDynamic, true, false, []string{"minimal", "low", "medium", "high"}},
		{"gemini-4-hydrogen adds xhigh", WireFormatGemini, "models/gemini-4-hydrogen", true, ReasoningMechanismGeminiDynamic, true, false, []string{"minimal", "low", "medium", "high", "xhigh"}},
		{"gemini-4-carbon keeps the shared list", WireFormatGemini, "gemini-4-carbon", true, ReasoningMechanismGeminiDynamic, true, false, []string{"minimal", "low", "medium", "high"}},
		{"gemini-2.5 dynamic", WireFormatGemini, "models/gemini-2.5-flash", true, ReasoningMechanismGeminiDynamic, true, false, []string{"minimal", "low", "medium", "high"}},
		{"gemini-1.5 unmatched", WireFormatGemini, "gemini-1.5-pro", false, ReasoningMechanismNone, false, false, nil},
		{"gpt-6-pro mandatory", WireFormatOpenAIResponses, "gpt-6-pro", true, ReasoningMechanismFixedEffort, false, true, []string{"high"}},
		{"gpt-6 family", WireFormatOpenAIResponses, "gpt-6", true, ReasoningMechanismFixedEffort, false, false, []string{"none", "low", "medium", "high", "xhigh"}},
		{"gpt-5-chat non-reasoning", WireFormatOpenAIResponses, "gpt-5-chat-latest", false, ReasoningMechanismNone, false, false, nil},
		{"gpt-5-pro mandatory", WireFormatOpenAIResponses, "gpt-5-pro", true, ReasoningMechanismFixedEffort, false, true, []string{"high"}},
		{"gpt-5.4 xhigh family", WireFormatOpenAIResponses, "gpt-5.4-turbo", true, ReasoningMechanismFixedEffort, false, false, []string{"none", "low", "medium", "high", "xhigh"}},
		{"gpt-5.1 none-capable family", WireFormatOpenAIResponses, "gpt-5.1", true, ReasoningMechanismFixedEffort, false, false, []string{"none", "low", "medium", "high"}},
		{"gpt-5 base family", WireFormatOpenAIResponses, "gpt-5", true, ReasoningMechanismFixedEffort, false, false, []string{"minimal", "low", "medium", "high"}},
		{"o1 family", WireFormatOpenAIResponses, "o1", true, ReasoningMechanismFixedEffort, false, false, []string{"low", "medium", "high"}},
		{"o3 family", WireFormatOpenAIResponses, "o3-mini", true, ReasoningMechanismFixedEffort, false, false, []string{"low", "medium", "high"}},
		{"unmatched responses model", WireFormatOpenAIResponses, "text-davinci-003", false, ReasoningMechanismNone, false, false, nil},
		{"anthropic opus 5.5 mandatory", WireFormatAnthropic, "claude-opus-5-5", true, ReasoningMechanismAnthropic, true, true, []string{"low", "medium", "high", "xhigh", "max"}},
		{"anthropic opus 4.8 optional", WireFormatAnthropic, "claude-opus-4-8", true, ReasoningMechanismAnthropic, true, false, []string{"none", "low", "medium", "high", "xhigh", "max"}},
		{"anthropic sonnet 4.5 budget", WireFormatAnthropic, "claude-sonnet-4-5", true, ReasoningMechanismAnthropic, true, false, []string{"none", "low", "medium", "high"}},
		{"openai-chat never matches statically", WireFormatOpenAIChat, "openai/gpt-5", false, ReasoningMechanismNone, false, false, nil},
		{"empty model", WireFormatGemini, "", false, ReasoningMechanismNone, false, false, nil},
		{"case-insensitive + provider-prefixed", WireFormatGemini, "Google/GEMINI-3-Flash", true, ReasoningMechanismGeminiDynamic, true, false, []string{"minimal", "low", "medium", "high"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile, matched := ModelReasoningRule(tc.wireFormat, tc.model)
			if matched != tc.wantMatch {
				t.Fatalf("matched = %v, want %v", matched, tc.wantMatch)
			}
			if !matched {
				return
			}
			if profile.Mechanism != tc.wantMech {
				t.Errorf("mechanism = %q, want %q", profile.Mechanism, tc.wantMech)
			}
			if profile.SupportsDynamic != tc.wantDyn {
				t.Errorf("SupportsDynamic = %v, want %v", profile.SupportsDynamic, tc.wantDyn)
			}
			if profile.Mandatory != tc.wantMand {
				t.Errorf("Mandatory = %v, want %v", profile.Mandatory, tc.wantMand)
			}
			if len(profile.ValidEfforts) != len(tc.wantEffort) {
				t.Fatalf("ValidEfforts = %v, want %v", profile.ValidEfforts, tc.wantEffort)
			}
			for i, e := range tc.wantEffort {
				if profile.ValidEfforts[i] != e {
					t.Errorf("ValidEfforts[%d] = %q, want %q", i, profile.ValidEfforts[i], e)
				}
			}
		})
	}
}

func TestResolveReasoningRequestPrecedence(t *testing.T) {
	t.Parallel()

	openAISettings := func(inst *ProviderInstanceConfig) *Settings {
		return &Settings{Providers: &ProvidersSettings{Active: string(BuiltInOpenAIResponses), OpenAIResponses: inst}}
	}

	t.Run("session override wins over everything", func(t *testing.T) {
		t.Parallel()
		s := openAISettings(&ProviderInstanceConfig{ReasoningEffort: "low"})
		got := ResolveReasoningRequest(s, string(BuiltInOpenAIResponses), "gpt-5", "high")
		if got == nil || got.Effort != "high" {
			t.Fatalf("got %#v, want effort=high", got)
		}
	})

	t.Run("pinned model-level effort beats provider-level effort", func(t *testing.T) {
		t.Parallel()
		s := openAISettings(&ProviderInstanceConfig{
			ReasoningEffort: "low",
			Models:          map[string]ProviderModelConfig{"gpt-5": {ReasoningEffort: "high"}},
		})
		got := ResolveReasoningRequest(s, string(BuiltInOpenAIResponses), "gpt-5", "")
		if got == nil || got.Effort != "high" {
			t.Fatalf("got %#v, want effort=high", got)
		}
	})

	t.Run("pinned provider-level effort used when no model override", func(t *testing.T) {
		t.Parallel()
		s := openAISettings(&ProviderInstanceConfig{ReasoningEffort: "medium"})
		got := ResolveReasoningRequest(s, string(BuiltInOpenAIResponses), "gpt-5", "")
		if got == nil || got.Effort != "medium" {
			t.Fatalf("got %#v, want effort=medium", got)
		}
	})

	t.Run("gemini dynamic default when no pin", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{Active: string(BuiltInGeminiAPIKey), GeminiAPIKey: &ProviderInstanceConfig{}}}
		got := ResolveReasoningRequest(s, string(BuiltInGeminiAPIKey), "gemini-3-pro", "")
		if got == nil || got.Effort != "" || !got.Enabled {
			t.Fatalf("got %#v, want enabled dynamic (empty effort)", got)
		}
	})

	t.Run("openai-responses family default omits field", func(t *testing.T) {
		t.Parallel()
		s := openAISettings(&ProviderInstanceConfig{})
		got := ResolveReasoningRequest(s, string(BuiltInOpenAIResponses), "gpt-5", "")
		if got != nil {
			t.Fatalf("got %#v, want nil (let provider apply its own default)", got)
		}
	})

	t.Run("discovered openrouter capability enables reasoning", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]CustomProviderDefinition{
				"openrouter": {WireFormat: WireFormatOpenAIChat},
			},
			Extra: map[string]json.RawMessage{
				"openrouter": json.RawMessage(`{"models":{"anthropic/claude-4":{"reasoningSupported":true}}}`),
			},
		}}
		got := ResolveReasoningRequest(s, "openrouter", "anthropic/claude-4", "")
		if got == nil || !got.Enabled || got.Effort != "" {
			t.Fatalf("got %#v, want enabled with no pinned effort", got)
		}
	})

	t.Run("openrouter model without discovered support sends nothing", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]CustomProviderDefinition{
				"openrouter": {WireFormat: WireFormatOpenAIChat},
			},
		}}
		got := ResolveReasoningRequest(s, "openrouter", "meta/llama-3", "")
		if got != nil {
			t.Fatalf("got %#v, want nil", got)
		}
	})

	t.Run("nil settings resolves to nil", func(t *testing.T) {
		t.Parallel()
		if got := ResolveReasoningRequest(nil, "openrouter", "any", ""); got != nil {
			t.Fatalf("got %#v, want nil", got)
		}
	})
}

func TestDescribeReasoningCapability(t *testing.T) {
	t.Parallel()

	t.Run("gemini dynamic", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{Active: string(BuiltInGeminiAPIKey), GeminiAPIKey: &ProviderInstanceConfig{}}}
		got := DescribeReasoningCapability(s, string(BuiltInGeminiAPIKey), "gemini-3-pro")
		if !strings.Contains(got, "adaptive") {
			t.Errorf("got %q, want mention of adaptive", got)
		}
	})

	t.Run("fixed effort mandatory", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{Active: string(BuiltInOpenAIResponses), OpenAIResponses: &ProviderInstanceConfig{}}}
		got := DescribeReasoningCapability(s, string(BuiltInOpenAIResponses), "gpt-5-pro")
		if !strings.Contains(got, "mandatory") || !strings.Contains(got, "high") {
			t.Errorf("got %q, want mandatory + high", got)
		}
	})

	t.Run("fixed effort non-mandatory", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{Active: string(BuiltInOpenAIResponses), OpenAIResponses: &ProviderInstanceConfig{}}}
		got := DescribeReasoningCapability(s, string(BuiltInOpenAIResponses), "gpt-5")
		if !strings.Contains(got, "adaptive by default") || strings.Contains(got, "mandatory") {
			t.Errorf("got %q, want adaptive-by-default, no mandatory", got)
		}
	})

	t.Run("openrouter discovered supported", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]CustomProviderDefinition{"openrouter": {WireFormat: WireFormatOpenAIChat}},
			Extra: map[string]json.RawMessage{
				"openrouter": json.RawMessage(`{"models":{"anthropic/claude-4":{"reasoningSupported":true}}}`),
			},
		}}
		got := DescribeReasoningCapability(s, "openrouter", "anthropic/claude-4")
		if !strings.Contains(got, "enabled") {
			t.Errorf("got %q, want mention of enabled", got)
		}
	})

	t.Run("openrouter discovered unsupported", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]CustomProviderDefinition{"openrouter": {WireFormat: WireFormatOpenAIChat}},
			Extra: map[string]json.RawMessage{
				"openrouter": json.RawMessage(`{"models":{"meta/llama-3":{"reasoningSupported":false}}}`),
			},
		}}
		got := DescribeReasoningCapability(s, "openrouter", "meta/llama-3")
		if !strings.Contains(got, "not offered") {
			t.Errorf("got %q, want 'not offered'", got)
		}
	})

	t.Run("unknown model", func(t *testing.T) {
		t.Parallel()
		s := &Settings{Providers: &ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]CustomProviderDefinition{"openrouter": {WireFormat: WireFormatOpenAIChat}},
		}}
		got := DescribeReasoningCapability(s, "openrouter", "meta/llama-3")
		if !strings.Contains(got, "not supported") {
			t.Errorf("got %q, want 'not supported'", got)
		}
	})

	t.Run("nil settings does not panic", func(t *testing.T) {
		t.Parallel()
		got := DescribeReasoningCapability(nil, "openrouter", "any")
		if got == "" {
			t.Error("expected a non-empty fallback description")
		}
	})
}

func TestProviderModelConfigReasoningCapabilityRoundTrip(t *testing.T) {
	t.Parallel()
	tru := true
	fls := false
	mc := ProviderModelConfig{
		ReasoningSupported:     &tru,
		ReasoningMandatory:     &fls,
		ReasoningEfforts:       []string{"low", "medium", "high"},
		ReasoningDefaultEffort: "medium",
		ReasoningProbed:        true,
	}
	b, err := json.Marshal(mc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got ProviderModelConfig
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.ReasoningSupported == nil || !*got.ReasoningSupported {
		t.Fatalf("ReasoningSupported did not round-trip: %#v", got.ReasoningSupported)
	}
	if got.ReasoningMandatory == nil || *got.ReasoningMandatory {
		t.Fatalf("ReasoningMandatory did not round-trip: %#v", got.ReasoningMandatory)
	}
	if len(got.ReasoningEfforts) != 3 || got.ReasoningEfforts[1] != "medium" {
		t.Fatalf("ReasoningEfforts did not round-trip: %#v", got.ReasoningEfforts)
	}
	if got.ReasoningDefaultEffort != "medium" {
		t.Fatalf("ReasoningDefaultEffort = %q, want medium", got.ReasoningDefaultEffort)
	}
	if !got.ReasoningProbed {
		t.Fatal("ReasoningProbed did not round-trip")
	}
}

func TestModelReasoningOptionsProbedOnly(t *testing.T) {
	t.Parallel()
	s := &Settings{Providers: &ProvidersSettings{
		Active: "openrouter",
		Custom: map[string]CustomProviderDefinition{
			"openrouter": {WireFormat: WireFormatOpenAIChat, BaseURL: "https://openrouter.ai/api/v1"},
		},
		Extra: map[string]json.RawMessage{
			"openrouter": json.RawMessage(`{"models":{"local/qwen":{"reasoningProbed":true}}}`),
		},
	}}
	efforts, defaultEffort, mandatory, known := ModelReasoningOptions(s, "openrouter", "local/qwen")
	if known {
		t.Fatal("probed-only must keep known=false so the picker offers custom")
	}
	if len(efforts) != 0 || defaultEffort != "" || mandatory {
		t.Fatalf("unexpected options for probed-only: efforts=%v default=%q mandatory=%v", efforts, defaultEffort, mandatory)
	}
}

func TestModelReasoningOptionsAnthropicUsesDiscoveredFirst(t *testing.T) {
	t.Parallel()
	s := &Settings{Providers: &ProvidersSettings{
		Active: "anthropic",
		Custom: map[string]CustomProviderDefinition{
			"anthropic": {WireFormat: WireFormatAnthropic, BaseURL: "https://api.anthropic.com/v1/messages"},
		},
		Extra: map[string]json.RawMessage{
			"anthropic": json.RawMessage(`{"models":{"claude-custom":{"thinkingTypes":["adaptive","disabled"],"reasoningEfforts":["low","high"],"maxOutputTokens":64000}}}`),
		},
	}}
	efforts, _, mandatory, known := ModelReasoningOptions(s, "anthropic", "claude-custom")
	if !known || mandatory {
		t.Fatalf("known=%v mandatory=%v, want true/false", known, mandatory)
	}
	if len(efforts) != 3 || efforts[0] != "none" || efforts[1] != "low" || efforts[2] != "high" {
		t.Fatalf("efforts = %v, want [none low high]", efforts)
	}
	res := ResolveReasoningRequest(s, "anthropic", "claude-custom", "")
	if res == nil || !res.Enabled || res.Effort != "" {
		t.Fatalf("ResolveReasoningRequest = %#v, want enabled dynamic", res)
	}
}

func TestAnthropicModelConfigFieldsRoundTrip(t *testing.T) {
	t.Parallel()
	maxOut := 64000
	orig := ProviderModelConfig{
		ThinkingTypes:   []string{"adaptive", "disabled"},
		MaxOutputTokens: &maxOut,
	}
	b, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got ProviderModelConfig
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.ThinkingTypes) != 2 || got.ThinkingTypes[0] != "adaptive" || got.ThinkingTypes[1] != "disabled" {
		t.Fatalf("ThinkingTypes = %v, want [adaptive disabled]", got.ThinkingTypes)
	}
	if got.MaxOutputTokens == nil || *got.MaxOutputTokens != 64000 {
		t.Fatalf("MaxOutputTokens = %v, want 64000", got.MaxOutputTokens)
	}
}

func TestSubagentReasoningEffortResolutionValidationAndPreserve(t *testing.T) {
	t.Parallel()

	global := &Settings{
		Sagittarius: &SagittariusSettings{
			Subagents: &SagittariusSubagents{
				Default:  SagittariusSubagentConfig{ReasoningEffort: "medium"},
				Reviewer: &SagittariusSubagentClass{Provider: "openrouter", Model: "deepseek-v4.1-flash", ReasoningEffort: "high"},
				Coding:   &SagittariusSubagentClass{ReasoningEffort: "low"},
			},
		},
	}
	project := &Settings{
		Sagittarius: &SagittariusSettings{
			Subagents: &SagittariusSubagents{
				Coding: &SagittariusSubagentClass{ReasoningEffort: "xhigh"},
			},
		},
	}
	merged := mergeSettings(global, project)

	if got := ResolveSubagentReasoningEffort(SubagentReviewer, merged.Sagittarius); got != "high" {
		t.Errorf("reviewer effort = %q, want high", got)
	}
	if got := ResolveSubagentReasoningEffort(SubagentCoding, merged.Sagittarius); got != "xhigh" {
		t.Errorf("coding effort (project override) = %q, want xhigh", got)
	}
	if got := ResolveSubagentReasoningEffort(SubagentResearch, merged.Sagittarius); got != "medium" {
		t.Errorf("research effort (default fallback) = %q, want medium", got)
	}
	if got := ResolveSubagentReasoningEffort(SubagentResearch, nil); got != "" {
		t.Errorf("nil settings effort = %q, want empty", got)
	}

	// Clearing model routing must preserve ReasoningEffort on the class block.
	ClearSubagentOverride(merged, SubagentSlotReviewer)
	if merged.Sagittarius.Subagents.Reviewer == nil || merged.Sagittarius.Subagents.Reviewer.ReasoningEffort != "high" {
		t.Fatalf("ClearSubagentOverride dropped Reviewer.ReasoningEffort: %+v", merged.Sagittarius.Subagents.Reviewer)
	}
	if merged.Sagittarius.Subagents.Reviewer.Model != "" || merged.Sagittarius.Subagents.Reviewer.Provider != "" {
		t.Fatalf("ClearSubagentOverride failed to clear provider/model: %+v", merged.Sagittarius.Subagents.Reviewer)
	}

	// Validation rejects unknown effort values.
	bad := &SagittariusSettings{
		Subagents: &SagittariusSubagents{
			Reviewer: &SagittariusSubagentClass{ReasoningEffort: "turbo"},
		},
	}
	if err := ValidateSagittariusSettings(bad); err == nil {
		t.Fatal("expected ValidateSagittariusSettings error for invalid subagent reasoningEffort")
	}
	badDefault := &SagittariusSettings{
		Subagents: &SagittariusSubagents{
			Default: SagittariusSubagentConfig{ReasoningEffort: "invalid"},
		},
	}
	if err := ValidateSagittariusSettings(badDefault); err == nil {
		t.Fatal("expected ValidateSagittariusSettings error for invalid subagents.default.reasoningEffort")
	}

	// Explicit "default" on a class slot overrides global and stops fallback to subagents.default.
	projReset := &Settings{
		Sagittarius: &SagittariusSettings{
			Subagents: &SagittariusSubagents{
				Reviewer: &SagittariusSubagentClass{ReasoningEffort: SubagentReasoningEffortDefault},
			},
		},
	}
	mergedReset := mergeSettings(global, projReset)
	if err := ValidateSagittariusSettings(mergedReset.Sagittarius); err != nil {
		t.Fatalf("ValidateSagittariusSettings rejected explicit default: %v", err)
	}
	if got := ResolveSubagentReasoningEffort(SubagentReviewer, mergedReset.Sagittarius); got != "" {
		t.Fatalf("explicit default on reviewer resolved to %q, want empty (model default)", got)
	}
}

func TestResolveReasoningRequestClampsModelAgnosticOverride(t *testing.T) {
	t.Parallel()

	respSettings := &Settings{Providers: &ProvidersSettings{
		Active:          string(BuiltInOpenAIResponses),
		OpenAIResponses: &ProviderInstanceConfig{},
	}}
	gemSettings := &Settings{Providers: &ProvidersSettings{
		Active:       string(BuiltInGeminiAPIKey),
		GeminiAPIKey: &ProviderInstanceConfig{},
	}}
	anthSettings := &Settings{Providers: &ProvidersSettings{
		Active: "anthropic",
		Custom: map[string]CustomProviderDefinition{
			"anthropic": {WireFormat: WireFormatAnthropic},
		},
	}}
	orSettings := &Settings{Providers: &ProvidersSettings{
		Active: "openrouter",
		Custom: map[string]CustomProviderDefinition{
			"openrouter": {WireFormat: WireFormatOpenAIChat},
		},
		Extra: map[string]json.RawMessage{
			"openrouter": json.RawMessage(`{"models":{
				"no-think":{"reasoningSupported":false},
				"two-level":{"reasoningSupported":true,"reasoningEfforts":["low","high"]}
			}}`),
		},
	}}

	cases := []struct {
		name     string
		settings *Settings
		provider string
		model    string
		override string
		wantNil  bool
		wantEff  string
	}{
		{"gpt-5.4 clamps max to xhigh", respSettings, string(BuiltInOpenAIResponses), "gpt-5.4", "max", false, "xhigh"},
		{"gpt-5.4 clamps minimal to low (not none)", respSettings, string(BuiltInOpenAIResponses), "gpt-5.4", "minimal", false, "low"},
		{"gpt-5.4 keeps none", respSettings, string(BuiltInOpenAIResponses), "gpt-5.4", "none", false, "none"},
		{"gpt-5.2 clamps xhigh to high", respSettings, string(BuiltInOpenAIResponses), "gpt-5.2", "xhigh", false, "high"},
		{"gpt-5-pro mandatory clamps none to high", respSettings, string(BuiltInOpenAIResponses), "gpt-5-pro", "none", false, "high"},
		{"o3 clamps none to low", respSettings, string(BuiltInOpenAIResponses), "o3", "none", false, "low"},
		{"o3 clamps max to high", respSettings, string(BuiltInOpenAIResponses), "o3", "max", false, "high"},
		{"gpt-4o non-reasoning responses omits", respSettings, string(BuiltInOpenAIResponses), "gpt-4o", "high", true, ""},
		{"gemini-4-hydrogen clamps max to xhigh", gemSettings, string(BuiltInGeminiAPIKey), "gemini-4-hydrogen", "max", false, "xhigh"},
		{"gemini-4-carbon clamps max to high", gemSettings, string(BuiltInGeminiAPIKey), "gemini-4-carbon", "max", false, "high"},
		{"gemini-2.5-flash clamps xhigh to high", gemSettings, string(BuiltInGeminiAPIKey), "gemini-2.5-flash", "xhigh", false, "high"},
		{"gemini-2.0-flash non-thinking omits", gemSettings, string(BuiltInGeminiAPIKey), "gemini-2.0-flash", "high", true, ""},
		{"anthropic opus-5-5 mandatory clamps none to low", anthSettings, "anthropic", "claude-opus-5-5", "none", false, "low"},
		{"openrouter discovered non-reasoning omits", orSettings, "openrouter", "no-think", "high", true, ""},
		{"openrouter discovered discrete clamps max to high", orSettings, "openrouter", "two-level", "max", false, "high"},
		{"openrouter unknown passes through", orSettings, "openrouter", "deepseek/deepseek-v4.1-flash-1214", "high", false, "high"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ResolveReasoningRequest(tc.settings, tc.provider, tc.model, tc.override)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("got %#v, want nil", got)
				}
				return
			}
			if got == nil || !got.Enabled || got.Effort != tc.wantEff {
				t.Fatalf("got %#v, want enabled Effort=%q", got, tc.wantEff)
			}
		})
	}
}
