package config

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestWithPinnedActiveProviderBeatsEnv(t *testing.T) {
	t.Setenv("GEMINI_PROVIDER", "gemini-apikey")
	s := &Settings{
		Providers: &ProvidersSettings{Active: "gemini-apikey"},
	}
	if got := s.ActiveProvider(); got != "gemini-apikey" {
		t.Fatalf("unpinned ActiveProvider = %q, want gemini-apikey", got)
	}
	pinned := s.WithPinnedActiveProvider("openrouter")
	if got := pinned.ActiveProvider(); got != "openrouter" {
		t.Fatalf("pinned ActiveProvider = %q, want openrouter", got)
	}
	if got := s.ActiveProvider(); got != "gemini-apikey" {
		t.Fatalf("original settings mutated: ActiveProvider = %q", got)
	}
}

func TestModelTemperatureRuleAdditions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		model     string
		wantOmit  bool
		wantTemp  float64
		wantMatch bool
	}{
		{"o1", true, 0, true},
		{"openai/o1-mini", true, 0, true},
		{"openai/gpt-5-chat-latest", false, 0, false},
		{"openai/gpt-6", true, 0, true},
		{"qwen/qwen3.8-flash", true, 0, true},
		{"mistralai/mistral-5-nano", true, 0, true},
		{"mistral-5-large", true, 0, true},
		{"deepseek/deepseek-flash", true, 0, true},
		{"moonshotai/kimi-k2.5", true, 0, true},
		{"anthropic/claude-opus-4-5", false, 0, false},
		{"anthropic/claude-sonnet-4.5", false, 0, false},
		{"anthropic/claude-opus-5-5", true, 0, true},
		{"anthropic/claude-sonnet-5", true, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			t.Parallel()
			temp, omit, matched := ModelTemperatureRule(tc.model)
			if matched != tc.wantMatch || omit != tc.wantOmit {
				t.Fatalf("ModelTemperatureRule(%q) = (temp=%v omit=%v matched=%v), want (omit=%v matched=%v)",
					tc.model, temp, omit, matched, tc.wantOmit, tc.wantMatch)
			}
			if !omit && matched && (temp == nil || *temp != tc.wantTemp) {
				t.Fatalf("ModelTemperatureRule(%q) temp = %v, want %v", tc.model, temp, tc.wantTemp)
			}
		})
	}
}

func TestModelReasoningOptionsClaude45WithThinkingTypes(t *testing.T) {
	t.Parallel()
	s := &Settings{
		Providers: &ProvidersSettings{
			Active: "anthropic",
			Extra: map[string]json.RawMessage{
				"anthropic": json.RawMessage(`{"models":{"claude-sonnet-4-5":{"thinkingTypes":["enabled","disabled"]}}}`),
			},
		},
	}
	efforts, _, mandatory, known := ModelReasoningOptions(s, "anthropic", "claude-sonnet-4-5")
	if !known || mandatory {
		t.Fatalf("got mandatory=%v known=%v, want false true", mandatory, known)
	}
	for _, want := range []string{"none", "low", "medium", "high"} {
		if !slices.Contains(efforts, want) {
			t.Fatalf("efforts = %v, missing %q", efforts, want)
		}
	}
}

func TestPresetDefaultContextLimitsForSingleVendorProviders(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]int{
		"deepseek": 1_048_576,
		"xai":      256_000,
		"zai":      131_072,
	} {
		p, ok := LookupProviderPreset(id)
		if !ok {
			t.Fatalf("preset %q missing", id)
		}
		if p.DefaultContextLimit != want {
			t.Fatalf("preset %q DefaultContextLimit = %d, want %d", id, p.DefaultContextLimit, want)
		}
	}
	if p, ok := LookupProviderPreset("deepseek"); !ok || p.DefaultModel != "deepseek-flash" {
		t.Fatalf("deepseek preset DefaultModel = %q, want deepseek-flash", p.DefaultModel)
	}
}

func TestModelReasoningOptionsOpenRouterSupportsMaxTokens(t *testing.T) {
	t.Parallel()
	s := &Settings{
		Providers: &ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]CustomProviderDefinition{
				"openrouter": {WireFormat: WireFormatOpenAIChat, BaseURL: "https://openrouter.example/api/v1"},
			},
			Extra: map[string]json.RawMessage{
				"openrouter": json.RawMessage(`{"models":{"qwen/qwen3.8-flash":{"reasoningSupported":true,"reasoningMandatory":false,"reasoningSupportsMaxTokens":true}}}`),
			},
		},
	}
	efforts, _, mandatory, known := ModelReasoningOptions(s, "openrouter", "qwen/qwen3.8-flash")
	if !known || mandatory {
		t.Fatalf("got mandatory=%v known=%v, want false true", mandatory, known)
	}
	want := []string{"none", "minimal", "low", "medium", "high", "xhigh"}
	if !slices.Equal(efforts, want) {
		t.Fatalf("efforts = %v, want %v", efforts, want)
	}
	res := ResolveReasoningRequest(s, "openrouter", "qwen/qwen3.8-flash", "low")
	if res == nil || !res.Enabled || res.Effort != "low" {
		t.Fatalf("ResolveReasoningRequest(low) = %+v, want Enabled=true Effort=low", res)
	}
}
