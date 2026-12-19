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
		{"o3-mini", true, true, nil},
		{"o4-mini", true, true, nil},
		{"anthropic/claude-opus-4.8", true, true, nil},
		{"qwen3-coder-next", true, false, new(1.0)},
		{"qwen/qwen4-35b-a3b", true, false, new(1.0)},
		{"Qwen/Qwen4-35B-A3B-FP8", true, false, new(1.0)},
		{"qwen-4-35b", true, false, new(1.0)},
		{"deepseek/deepseek-v4.1-flash", true, false, new(1.0)},
		{"deepseek-v4-pro", true, false, new(1.0)},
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

	// No pin, no family opinion -> programmer personality default 0.35.
	if got := ResolveEffectiveTemperature(noPin, "openai", "gpt-4o"); got == nil || *got != 0.35 {
		t.Fatalf("programmer default expected: got %v", got)
	}

	// Creative assistant default for a generic model.
	creative := &Settings{Providers: &ProvidersSettings{
		Active: "openai",
		OpenAI: &ProviderInstanceConfig{Personality: PersonalityCreativeAssistant},
	}}
	if got := ResolveEffectiveTemperature(creative, "openai", "gpt-4o"); got == nil || *got != 0.85 {
		t.Fatalf("creative default expected: got %v", got)
	}
}
