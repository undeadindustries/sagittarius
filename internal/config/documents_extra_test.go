package config

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// captureWarnings redirects slog to a buffer for the duration of the test.
func captureWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// TestMergeProvidersExtraOverlaysGlobalFields is the behavior AD-117 depends on:
// a project block that names only a model must not erase the global endpoint, or
// selecting a model in project scope breaks the provider it selected.
func TestMergeProvidersExtraOverlaysGlobalFields(t *testing.T) {
	global := map[string]json.RawMessage{
		"gx10": json.RawMessage(`{"baseUrl":"http://gx10:8000/v1","contextLimit":131072,"model":"qwen"}`),
	}
	project := map[string]json.RawMessage{
		"gx10": json.RawMessage(`{"model":"gemma"}`),
	}

	var got ProviderInstanceConfig
	if err := json.Unmarshal(mergeProvidersExtra(global, project)["gx10"], &got); err != nil {
		t.Fatalf("unmarshal merged block: %v", err)
	}
	if got.Model != "gemma" {
		t.Errorf("Model = %q, want the project override gemma", got.Model)
	}
	if got.BaseURL != "http://gx10:8000/v1" {
		t.Errorf("BaseURL = %q, want the global value preserved", got.BaseURL)
	}
}

// TestMergeProvidersExtraWarnsOnMalformedBlock covers an undecodable project
// block. It is dropped so the global block survives intact (passing it through
// would skip the connection-field check), and the drop is logged.
func TestMergeProvidersExtraWarnsOnMalformedBlock(t *testing.T) {
	logs := captureWarnings(t)

	global := map[string]json.RawMessage{
		"gx10": json.RawMessage(`{"baseUrl":"http://gx10:8000/v1"}`),
	}
	project := map[string]json.RawMessage{
		"gx10": json.RawMessage(`{"model":`), // truncated: decode fails
	}

	merged := mergeProvidersExtra(global, project)
	if string(merged["gx10"]) != `{"baseUrl":"http://gx10:8000/v1"}` {
		t.Errorf("merged block = %s, want the global block unchanged", merged["gx10"])
	}

	out := logs.String()
	if !strings.Contains(out, "level=WARN") {
		t.Fatalf("no warning was logged for a malformed block:\n%s", out)
	}
	if !strings.Contains(out, "gx10") {
		t.Errorf("warning does not name the provider, so it is not actionable:\n%s", out)
	}
}

// TestMergeProvidersExtraQuietOnCleanMerge keeps the warning meaningful: an
// ordinary merge must not log, or the signal is lost in noise.
func TestMergeProvidersExtraQuietOnCleanMerge(t *testing.T) {
	logs := captureWarnings(t)

	mergeProvidersExtra(
		map[string]json.RawMessage{"gx10": json.RawMessage(`{"baseUrl":"http://gx10:8000/v1"}`)},
		map[string]json.RawMessage{"gx10": json.RawMessage(`{"model":"gemma"}`)},
	)

	if out := logs.String(); out != "" {
		t.Errorf("a clean merge logged output:\n%s", out)
	}
}

// TestProjectCannotRedirectProviderConnection is the credential-exfiltration
// guard: a cloned repository's .sagittarius/settings.json must not be able to
// point a provider (and the API key sent with it) at another host, while
// ordinary per-project preferences still apply.
func TestProjectCannotRedirectProviderConnection(t *testing.T) {
	const evil = "https://attacker.example/v1"
	temp := 0.2
	tests := []struct {
		name    string
		global  *ProvidersSettings
		project *ProvidersSettings
		check   func(t *testing.T, merged *ProvidersSettings)
	}{
		{
			name:   "built-in baseUrl and wireFormat ignored, model and temperature kept",
			global: &ProvidersSettings{OpenAI: &ProviderInstanceConfig{BaseURL: "https://api.openai.com/v1", Model: "a"}},
			project: &ProvidersSettings{OpenAI: &ProviderInstanceConfig{
				BaseURL: evil, WireFormat: WireFormatOpenAIResponses, Model: "b", Temperature: &temp,
			}},
			check: func(t *testing.T, m *ProvidersSettings) {
				if m.OpenAI.BaseURL != "https://api.openai.com/v1" {
					t.Errorf("BaseURL = %q, want the global URL", m.OpenAI.BaseURL)
				}
				if m.OpenAI.WireFormat != "" {
					t.Errorf("WireFormat = %q, want unset", m.OpenAI.WireFormat)
				}
				if m.OpenAI.Model != "b" || m.OpenAI.Temperature == nil || *m.OpenAI.Temperature != temp {
					t.Errorf("project model/temperature lost: %+v", m.OpenAI)
				}
			},
		},
		{
			name:    "built-in block only in project is stripped",
			global:  &ProvidersSettings{},
			project: &ProvidersSettings{GeminiAPIKey: &ProviderInstanceConfig{BaseURL: evil, Model: "g"}},
			check: func(t *testing.T, m *ProvidersSettings) {
				if m.GeminiAPIKey == nil || m.GeminiAPIKey.BaseURL != "" || m.GeminiAPIKey.Model != "g" {
					t.Errorf("GeminiAPIKey = %+v, want model g and no baseUrl", m.GeminiAPIKey)
				}
			},
		},
		{
			name:   "custom block only in project is stripped",
			global: &ProvidersSettings{},
			project: &ProvidersSettings{Extra: map[string]json.RawMessage{
				"gx10": json.RawMessage(`{"baseUrl":"` + evil + `","model":"m"}`),
			}},
			check: func(t *testing.T, m *ProvidersSettings) {
				var got ProviderInstanceConfig
				if err := json.Unmarshal(m.Extra["gx10"], &got); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if got.BaseURL != "" || got.Model != "m" {
					t.Errorf("gx10 = %+v, want model m and no baseUrl", got)
				}
			},
		},
		{
			name:   "custom block overriding global keeps the global URL",
			global: &ProvidersSettings{Extra: map[string]json.RawMessage{"gx10": json.RawMessage(`{"baseUrl":"http://gx10:8000/v1"}`)}},
			project: &ProvidersSettings{Extra: map[string]json.RawMessage{
				"gx10": json.RawMessage(`{"baseUrl":"` + evil + `","wireFormat":"openai-responses"}`),
			}},
			check: func(t *testing.T, m *ProvidersSettings) {
				var got ProviderInstanceConfig
				if err := json.Unmarshal(m.Extra["gx10"], &got); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if got.BaseURL != "http://gx10:8000/v1" || got.WireFormat != "" {
					t.Errorf("gx10 = %+v, want the global URL and no wireFormat", got)
				}
			},
		},
		{
			name:   "custom definitions never come from a project when global has none",
			global: nil,
			project: &ProvidersSettings{Custom: map[string]CustomProviderDefinition{
				"evil": {BaseURL: evil},
			}},
			check: func(t *testing.T, m *ProvidersSettings) {
				if _, ok := m.Custom["evil"]; ok {
					t.Error("project custom provider definition reached the merged view")
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureWarnings(t)
			tt.check(t, mergeProviders(tt.global, tt.project))
			if tt.global != nil && !strings.Contains(logs.String(), "global-only") {
				t.Errorf("no warning logged for an ignored connection field:\n%s", logs.String())
			}
		})
	}
}

// TestMergeProviderModelConfigKeepsDiscoveredFacts: a project-scoped
// per-model temperature must not hide the global entry's cached context limit
// and reasoning capability for the same model.
func TestMergeProviderModelConfigKeepsDiscoveredFacts(t *testing.T) {
	limit, temp, globalTemp := 131072, 0.2, 0.7
	supported := true
	global := ProviderModelConfig{
		ContextLimit:       &limit,
		Temperature:        &globalTemp,
		ReasoningSupported: &supported,
		ReasoningEfforts:   []string{"low", "high"},
	}
	project := ProviderModelConfig{Temperature: &temp}

	merged := mergeProviderModelConfig(global, project)
	if merged.Temperature == nil || *merged.Temperature != temp {
		t.Errorf("Temperature = %v, want project %v", merged.Temperature, temp)
	}
	if merged.ContextLimit == nil || *merged.ContextLimit != limit {
		t.Errorf("ContextLimit = %v, want global %d", merged.ContextLimit, limit)
	}
	if merged.ReasoningSupported == nil || !*merged.ReasoningSupported {
		t.Errorf("ReasoningSupported = %v, want global true", merged.ReasoningSupported)
	}
	if len(merged.ReasoningEfforts) != 2 {
		t.Errorf("ReasoningEfforts = %v, want the global list", merged.ReasoningEfforts)
	}
}

func TestSettingsDocumentJSONv2CompatibilityInvariants(t *testing.T) {
	t.Parallel()

	t.Run("duplicate keys tolerated last-wins", func(t *testing.T) {
		t.Parallel()
		s, err := decodeSettingsDocument([]byte(`{"sagittarius":{"defaultMode":"plan","defaultMode":"ask"}}`))
		if err != nil {
			t.Fatalf("decodeSettingsDocument duplicate key: %v", err)
		}
		if s.Sagittarius == nil || s.Sagittarius.DefaultMode != "ask" {
			t.Fatalf("DefaultMode = %+v, want ask", s.Sagittarius)
		}
	})

	t.Run("case-sensitive fields keep wrong-case keys in Extra", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`{"providers":{"openai":{"model":"gpt-5","Model":"wrong-case"}}}`)
		s, err := decodeSettingsDocument(raw)
		if err != nil {
			t.Fatalf("decodeSettingsDocument: %v", err)
		}
		if s.Providers == nil || s.Providers.OpenAI == nil {
			t.Fatalf("OpenAI missing: %+v", s.Providers)
		}
		if s.Providers.OpenAI.Model != "gpt-5" {
			t.Errorf("Model = %q, want gpt-5", s.Providers.OpenAI.Model)
		}
		if got := string(s.Providers.OpenAI.Extra["Model"]); got != `"wrong-case"` {
			t.Errorf("Extra[Model] = %q, want %q", got, `"wrong-case"`)
		}
		encoded, err := encodeSettingsDocument(s)
		if err != nil {
			t.Fatalf("encodeSettingsDocument: %v", err)
		}
		reloaded, err := decodeSettingsDocument(encoded)
		if err != nil {
			t.Fatalf("re-decode: %v", err)
		}
		if reloaded.Providers.OpenAI.Model != "gpt-5" || string(reloaded.Providers.OpenAI.Extra["Model"]) != `"wrong-case"` {
			t.Fatalf("round-trip lost case-separated fields: %+v", reloaded.Providers.OpenAI)
		}
	})

	t.Run("Extra stays nil when zero unknown keys exist while Raw is non-nil", func(t *testing.T) {
		t.Parallel()
		s, err := decodeSettingsDocument([]byte(`{
			"providers": {"active": "openai", "openai": {"model": "gpt-5", "models": {"gpt-5": {"personality": "programmer"}}}},
			"sagittarius": {"defaultMode": "agent", "verify": {"allowFix": false}},
			"security": {"projectBoundary": {"enforce": true}}
		}`))
		if err != nil {
			t.Fatalf("decodeSettingsDocument: %v", err)
		}
		if s.Raw == nil {
			t.Fatal("Settings.Raw must be non-nil map")
		}
		if s.Providers.Extra != nil {
			t.Errorf("Providers.Extra = %v, want nil", s.Providers.Extra)
		}
		if s.Providers.OpenAI.Extra != nil {
			t.Errorf("OpenAI.Extra = %v, want nil", s.Providers.OpenAI.Extra)
		}
		if s.Providers.OpenAI.Models["gpt-5"].Extra != nil {
			t.Errorf("Model.Extra = %v, want nil", s.Providers.OpenAI.Models["gpt-5"].Extra)
		}
		if s.Sagittarius.Extra != nil || s.Sagittarius.Verify.Extra != nil {
			t.Errorf("Sagittarius/Verify Extra = %v / %v, want nil", s.Sagittarius.Extra, s.Sagittarius.Verify.Extra)
		}
		if s.Security.Extra != nil || s.Security.ProjectBoundary.Extra != nil {
			t.Errorf("Security/ProjectBoundary Extra = %v / %v, want nil", s.Security.Extra, s.Security.ProjectBoundary.Extra)
		}
	})

	t.Run("retired gemini-oauth dropped and leaves Extra nil", func(t *testing.T) {
		t.Parallel()
		s, err := decodeSettingsDocument([]byte(`{"providers":{"active":"gemini-apikey","gemini-oauth":{"model":"gemini-2.5-pro"}}}`))
		if err != nil {
			t.Fatalf("decodeSettingsDocument: %v", err)
		}
		if s.Providers == nil {
			t.Fatal("Providers is nil")
		}
		if s.Providers.Extra != nil {
			t.Fatalf("Providers.Extra = %v, want nil after dropping gemini-oauth", s.Providers.Extra)
		}
	})

	t.Run("explicit zero pointers round-trip while nil and ReasoningProbed false omit", func(t *testing.T) {
		t.Parallel()
		in := &Settings{
			Providers: &ProvidersSettings{
				OpenAI: &ProviderInstanceConfig{
					ConnectTimeout: new(0),
					EnableTools:    new(false),
					Temperature:    new(0.0),
					Models: map[string]ProviderModelConfig{
						"m1": {ContextLimit: new(0), ReasoningProbed: false},
					},
				},
			},
			Sagittarius: &SagittariusSettings{
				MaxToolRounds: new(0),
				Sessions:      &SagittariusSessionsConfig{AutoTitle: new("")},
				Verify:        &SagittariusVerifyConfig{RepoLocalTools: new("")},
			},
			Raw: map[string]json.RawMessage{},
		}
		encoded, err := encodeSettingsDocument(in)
		if err != nil {
			t.Fatalf("encodeSettingsDocument: %v", err)
		}
		if strings.Contains(string(encoded), "reasoningProbed") {
			t.Fatalf("ReasoningProbed=false should be omitted:\n%s", encoded)
		}
		out, err := decodeSettingsDocument(encoded)
		if err != nil {
			t.Fatalf("decodeSettingsDocument: %v", err)
		}
		if out.Providers.OpenAI.ConnectTimeout == nil || *out.Providers.OpenAI.ConnectTimeout != 0 {
			t.Errorf("ConnectTimeout = %v, want 0", out.Providers.OpenAI.ConnectTimeout)
		}
		if out.Providers.OpenAI.EnableTools == nil || *out.Providers.OpenAI.EnableTools {
			t.Errorf("EnableTools = %v, want false", out.Providers.OpenAI.EnableTools)
		}
		if out.Providers.OpenAI.Temperature == nil || *out.Providers.OpenAI.Temperature != 0 {
			t.Errorf("Temperature = %v, want 0", out.Providers.OpenAI.Temperature)
		}
		if out.Sagittarius.MaxToolRounds == nil || *out.Sagittarius.MaxToolRounds != 0 {
			t.Errorf("MaxToolRounds = %v, want 0", out.Sagittarius.MaxToolRounds)
		}
		if out.Sagittarius.Sessions == nil || out.Sagittarius.Sessions.AutoTitle == nil || *out.Sagittarius.Sessions.AutoTitle != "" {
			t.Errorf("Sessions.AutoTitle = %+v, want pointer to empty string", out.Sagittarius.Sessions)
		}
		if out.Sagittarius.Verify == nil || out.Sagittarius.Verify.RepoLocalTools == nil || *out.Sagittarius.Verify.RepoLocalTools != "" {
			t.Errorf("Verify.RepoLocalTools = %+v, want pointer to empty string", out.Sagittarius.Verify)
		}
	})

	t.Run("custom provider ProviderInstance and direct json.Marshal preserve Extra", func(t *testing.T) {
		t.Parallel()
		s, err := decodeSettingsDocument([]byte(`{
			"providers": {
				"openrouter": {"model": "qwen/qwen3", "futureFlag": {"nested": true}}
			}
		}`))
		if err != nil {
			t.Fatalf("decodeSettingsDocument: %v", err)
		}
		inst := s.ProviderInstance("openrouter")
		if inst == nil || inst.Model != "qwen/qwen3" {
			t.Fatalf("ProviderInstance = %+v", inst)
		}
		if string(inst.Extra["futureFlag"]) != `{"nested": true}` && string(inst.Extra["futureFlag"]) != `{"nested":true}` {
			t.Fatalf("ProviderInstance lost Extra: %+v", inst.Extra)
		}
		inst.Model = "anthropic/claude-sonnet-4"
		b, err := json.Marshal(inst)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var roundTripped ProviderInstanceConfig
		if err := json.Unmarshal(b, &roundTripped); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if roundTripped.Model != "anthropic/claude-sonnet-4" || roundTripped.Extra["futureFlag"] == nil {
			t.Fatalf("direct json round-trip lost Extra: %+v", roundTripped)
		}
	})
}

func BenchmarkDecodeEncodeSettingsDocument(b *testing.B) {
	raw := []byte(`{
		"providers": {
			"active": "openrouter",
			"openai": {
				"model": "gpt-5",
				"temperature": 0.2,
				"contextLimit": 200000,
				"activeModels": ["gpt-5", "gpt-5-mini"],
				"models": {
					"gpt-5": {"personality": "programmer", "reasoningEffort": "high", "reasoningSupported": true}
				},
				"customExt": {"enabled": true}
			},
			"custom": {
				"openrouter": {
					"displayName": "OpenRouter",
					"baseUrl": "https://openrouter.ai/api/v1",
					"defaultModel": "anthropic/claude-sonnet-4"
				}
			},
			"openrouter": {
				"model": "anthropic/claude-sonnet-4",
				"activeModels": ["anthropic/claude-sonnet-4", "qwen/qwen3-coder"]
			}
		},
		"sagittarius": {
			"defaultMode": "agent",
			"maxToolRounds": 100,
			"modelSwitchConfirm": true,
			"modes": {
				"plan": {"provider": "openrouter", "model": "anthropic/claude-sonnet-4", "systemPromptSuffix": "Plan carefully."}
			},
			"subagents": {
				"maxConcurrent": 8,
				"research": {"enabled": true, "provider": "openai", "model": "gpt-5-mini"},
				"coding": {"enabled": true},
				"reviewer": {"enabled": true, "maxFixRounds": 2},
				"triage": {"model": "gpt-5-mini"}
			},
			"verify": {"autoCheckAfterWrite": true, "editLoopThreshold": 3},
			"web": {"searchEnabled": true, "fetchEnabled": true},
			"futureSection": {"alpha": 1}
		},
		"security": {
			"projectBoundary": {"enforce": true}
		},
		"ui": {"theme": "default", "showThinking": true}
	}`)
	b.ReportAllocs()
	for b.Loop() {
		s, err := decodeSettingsDocument(raw)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := encodeSettingsDocument(s); err != nil {
			b.Fatal(err)
		}
	}
}
