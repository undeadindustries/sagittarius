package config

import "testing"

func TestModelTemperatureRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		model       string
		wantMatched bool
		wantOmit    bool
		wantVal     *float64
	}{
		{"gemini-3-pro", true, true, nil},
		{"google/gemini-3-pro-preview", true, true, nil},
		{"gemini-3.8-flash", true, true, nil},
		{"google/gemini-4-flash", true, true, nil},
		{"gemini-2.5-flash", true, true, nil},
		{"gpt-5-codex", true, true, nil},
		{"openai/gpt-5", true, true, nil},
		{"openai/gpt-6", true, true, nil},
		{"gpt-5-chat-latest", false, false, nil},
		{"o1-preview", true, true, nil},
		{"o3-mini", true, true, nil},
		{"o4-mini", true, true, nil},
		{"anthropic/claude-opus-4.8", true, true, nil},
		{"deepseek/deepseek-r1", true, true, nil},
		{"deepseek-reasoner", true, true, nil},
		{"deepseek-flash", true, true, nil},
		{"deepseek/deepseek-v4.1-flash-1214", true, true, nil},
		{"deepseek-v4-pro", true, true, nil},
		{"deepseek-chat", false, false, nil},
		{"deepseek/deepseek-v3", false, false, nil},
		{"qwen/qwq-32b", true, true, nil},
		{"qwen3-coder-next", true, true, nil},
		{"qwen/qwen4-35b-a3b", true, true, nil},
		{"Qwen/Qwen4-35B-A3B-FP8", true, true, nil},
		{"qwen-4-35b", true, true, nil},
		{"moonshotai/kimi-k2.5", true, true, nil},
		{"kimi-k3-thinking", true, true, nil},
		{"nvidia/NVIDIA-Nemotron-3-Nano-30B-A3B-FP8", true, true, nil},
		{"nvidia/nemotron-3-ultra", true, true, nil},
		{"nvidia/llama-3.3-nemotron-super-49b", true, true, nil},
		{"openbmb/MiniCPM5-15B-A2.5B", true, true, nil},
		{"openbmb/MiniCPM4.1-8B", true, true, nil},
		{"z-ai/glm-5", true, true, nil},
		{"z-ai/glm-4.7", true, true, nil},
		{"MiniMaxAI/MiniMax-M2.5", true, true, nil},
		{"google/gemma-4-31b-it", true, true, nil},
		{"meta-llama/llama-4-maverick", true, true, nil},
		{"meta-llama/llama-3.3-70b-instruct", false, false, nil},
		{"openai/gpt-oss-120b", true, true, nil},
		{"x-ai/grok-4", true, true, nil},
		{"mistralai/devstral-small", true, true, nil},
		{"mistralai/magistral-medium", true, true, nil},
		{"microsoft/phi-4-reasoning-plus", true, true, nil},
		{"microsoft/phi-4-mini-instruct", false, false, nil},
		{"ibm-granite/granite-4.0-tiny-preview", true, true, nil},
		{"allenai/Olmo-3-32B-Think", true, true, nil},
		{"stepfun/step-3.7-flash", true, true, nil},
		{"gpt-4o", false, false, nil},
		{"gpt-4o-mini", false, false, nil},
		{"", false, false, nil},
	}
	for _, tc := range cases {
		temp, omit, matched := ModelTemperatureRule(tc.model)
		if matched != tc.wantMatched || omit != tc.wantOmit {
			t.Errorf("%q: matched=%v omit=%v, want matched=%v omit=%v", tc.model, matched, omit, tc.wantMatched, tc.wantOmit)
		}
		if (temp == nil) != (tc.wantVal == nil) || (temp != nil && tc.wantVal != nil && *temp != *tc.wantVal) {
			t.Errorf("%q: temp=%v, want %v", tc.model, temp, tc.wantVal)
		}
	}
}

func TestResolveEffectiveTemperature(t *testing.T) {
	t.Parallel()
	pin := new(0.7)
	settings := &Settings{
		Providers: &ProvidersSettings{
			Active: "openai",
			OpenAI: &ProviderInstanceConfig{Temperature: pin},
		},
	}
	// User pin wins even for an omit-family model (e.g. gpt-5).
	if got := ResolveEffectiveTemperature(settings, "openai", "gpt-5-codex"); got == nil || *got != 0.7 {
		t.Fatalf("user pin should win for gpt-5: got %v", got)
	}

	// Gemini 3+ strictly omits temperature even with a user pin to avoid 400 errors.
	geminiSettings := &Settings{
		Providers: &ProvidersSettings{
			Active: "gemini-apikey",
			GeminiAPIKey: &ProviderInstanceConfig{
				Models: map[string]ProviderModelConfig{
					"gemini-3.8-flash": {Temperature: pin},
				},
			},
		},
	}
	if got := ResolveEffectiveTemperature(geminiSettings, "gemini-apikey", "gemini-3.8-flash"); got != nil {
		t.Fatalf("Gemini 3+ should strictly omit temperature even with a pin: got %v", got)
	}

	// No pin: omit family -> nil.
	noPin := &Settings{Providers: &ProvidersSettings{Active: "openai", OpenAI: &ProviderInstanceConfig{}}}
	if got := ResolveEffectiveTemperature(noPin, "openai", "gemini-2.5-flash"); got != nil {
		t.Fatalf("omit family should yield nil: got %v", got)
	}

	// Technical personas (programmer, sysadmin, team-lead) omit temperature so
	// providers and local inference servers use the model's calibrated default.
	for _, persona := range []string{"", PersonalityProgrammer, PersonalitySysadmin, PersonalityTeamLead} {
		s := &Settings{Providers: &ProvidersSettings{
			Active: "openai",
			OpenAI: &ProviderInstanceConfig{Personality: persona},
		}}
		if got := ResolveEffectiveTemperature(s, "openai", "gpt-4o"); got != nil {
			t.Fatalf("persona %q should omit temperature on generic models, got %v", persona, *got)
		}
	}

	// Personal and creative assistant personas keep warmer defaults on generic models.
	personal := &Settings{Providers: &ProvidersSettings{
		Active: "openai",
		OpenAI: &ProviderInstanceConfig{Personality: PersonalityPersonalAssistant},
	}}
	if got := ResolveEffectiveTemperature(personal, "openai", "gpt-4o"); got == nil || *got != 0.55 {
		t.Fatalf("personal assistant default expected 0.55: got %v", got)
	}

	creative := &Settings{Providers: &ProvidersSettings{
		Active: "openai",
		OpenAI: &ProviderInstanceConfig{Personality: PersonalityCreativeAssistant},
	}}
	if got := ResolveEffectiveTemperature(creative, "openai", "gpt-4o"); got == nil || *got != 0.85 {
		t.Fatalf("creative default expected 0.85: got %v", got)
	}

	// Omit-family reasoning models still omit temperature even under creative-assistant
	// so OpenAI-compatible gateways never 400 or loop on custom sampling.
	for _, model := range []string{"anthropic/claude-opus-5-5", "deepseek/deepseek-r1", "gpt-5-codex"} {
		if got := ResolveEffectiveTemperature(creative, "openai", model); got != nil {
			t.Fatalf("creative persona on omit-family %q should yield nil, got %v", model, *got)
		}
	}
}
