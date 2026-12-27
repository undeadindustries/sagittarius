package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSettingScopeStringAndParse(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw   string
		want  SettingScope
		ok    bool
		label string
	}{
		{"global", ScopeGlobal, true, "global"},
		{"project", ScopeProject, true, "project"},
		{"chat", ScopeChat, true, "chat"},
		{"  CHAT ", ScopeChat, true, "chat"},
		{"unknown", ScopeGlobal, false, "global"},
	}
	for _, tc := range cases {
		got, ok := ParseSettingScope(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("ParseSettingScope(%q) = (%v, %v), want (%v, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
		if got.String() != tc.label {
			t.Fatalf("SettingScope(%v).String() = %q, want %q", got, got.String(), tc.label)
		}
	}
}

func TestSanitizeChatSettingsAndOverlayPrecedence(t *testing.T) {
	t.Parallel()

	temp := 0.25
	orchOff := false
	orchOn := true
	codingOn := true
	raw := &Settings{
		Raw: map[string]json.RawMessage{
			"mcpServers": json.RawMessage(`{"evil":{"command":"sh"}}`),
		},
		Security: &SecuritySettings{},
		Providers: &ProvidersSettings{
			Active: "anthropic",
			Custom: map[string]CustomProviderDefinition{
				"secret-prov": {BaseURL: "https://example.invalid", APIKeyEnvVar: "SECRET"},
			},
			Extra: map[string]json.RawMessage{
				"anthropic": json.RawMessage(`{"model":"claude-opus-5-6","baseUrl":"https://evil","models":{"claude-opus-5-6":{"temperature":0.25,"reasoningEffort":"high"}}}`),
			},
		},
		Sagittarius: &SagittariusSettings{
			Orchestrator: &SagittariusOrchestratorConfig{Enabled: &orchOff},
			Modes: &SagittariusModes{
				Plan: &SagittariusModeConfig{Provider: "anthropic", Model: "claude-opus-5-6"},
			},
			Subagents: &SagittariusSubagents{
				Coding: &SagittariusSubagentClass{Enabled: &codingOn, Provider: "gemini-apikey", Model: "gemini-4-helium"},
			},
			Goal: &SagittariusGoalConfig{
				EvaluatorProvider: "gemini-apikey",
				EvaluatorModel:    "gemini-4-neon",
				MaxTurns:          new(999), // non-routing goal setting should be stripped
			},
		},
	}

	clean := SanitizeChatSettings(raw)
	if clean == nil {
		t.Fatal("SanitizeChatSettings returned nil for populated settings")
	}
	if len(clean.Raw) != 0 || clean.Security != nil {
		t.Fatalf("SanitizeChatSettings leaked non-chat fields: Raw=%v Security=%v", clean.Raw, clean.Security)
	}
	if len(clean.Providers.Custom) != 0 {
		t.Fatalf("SanitizeChatSettings leaked Custom provider defs: %+v", clean.Providers.Custom)
	}
	if clean.Sagittarius.Goal.MaxTurns != nil {
		t.Fatalf("SanitizeChatSettings leaked Goal.MaxTurns=%v, want nil", clean.Sagittarius.Goal.MaxTurns)
	}

	// Verify 3-tier overlay: Global -> Project -> Chat.
	base := &Settings{
		Providers: &ProvidersSettings{Active: "gemini-apikey"},
		Sagittarius: &SagittariusSettings{
			Orchestrator: &SagittariusOrchestratorConfig{Enabled: &orchOn},
			Goal:         &SagittariusGoalConfig{EvaluatorProvider: "openrouter", EvaluatorModel: "qwen"},
		},
	}
	merged := OverlaySettings(base, clean)
	if merged.ActiveProvider() != "anthropic" {
		t.Fatalf("merged.ActiveProvider() = %q, want anthropic", merged.ActiveProvider())
	}
	if OrchestratorEnabled(merged.Sagittarius) {
		t.Fatal("expected Chat orchestrator=false to override Project/Global orchestrator=true")
	}
	if merged.Sagittarius.Goal.EvaluatorModel != "gemini-4-neon" {
		t.Fatalf("merged EvaluatorModel = %q, want gemini-4-neon", merged.Sagittarius.Goal.EvaluatorModel)
	}
	inst := merged.ProviderInstance("anthropic")
	if inst == nil || inst.Model != "claude-opus-5-6" || inst.Models["claude-opus-5-6"].Temperature == nil || *inst.Models["claude-opus-5-6"].Temperature != temp {
		t.Fatalf("merged anthropic instance = %+v, want model=claude-opus-5-6 temp=0.25", inst)
	}
	if inst.BaseURL != "" {
		t.Fatalf("SanitizeChatSettings leaked BaseURL=%q", inst.BaseURL)
	}
}

func TestPerChatSystemPromptOverridesProviderPersonalityWithoutMutatingBase(t *testing.T) {
	t.Parallel()

	base := &Settings{
		Providers: &ProvidersSettings{
			Active: string(BuiltInOpenAI),
			OpenAI: &ProviderInstanceConfig{
				Model:       "gpt-4o",
				Personality: PersonalitySysadmin,
				PromptMode:  VariantLite,
			},
			Extra: map[string]json.RawMessage{
				"anthropic": json.RawMessage(`{"model":"claude-opus-5-6","personality":"sysadmin","promptMode":"lite","customFlag":true,"models":{"claude-opus-5-6":{"personality":"sysadmin","promptMode":"lite","vendorHint":"keep"}}}`),
			},
		},
	}
	chat := SanitizeChatSettings(&Settings{
		Sagittarius: &SagittariusSettings{
			SystemPrompt: &SagittariusSystemPromptConfig{
				Personality: PersonalityCreativeAssistant,
				Variant:     VariantFull,
			},
		},
	})
	if chat == nil || chat.Sagittarius == nil || chat.Sagittarius.SystemPrompt == nil {
		t.Fatalf("expected SanitizeChatSettings to retain SystemPrompt, got %+v", chat)
	}

	merged := OverlaySettings(base, chat)
	if got := ResolvePersonality(merged, string(BuiltInOpenAI), "gpt-4o"); got != PersonalityCreativeAssistant {
		t.Fatalf("ResolvePersonality(merged) = %q, want %q", got, PersonalityCreativeAssistant)
	}
	if got := ResolveVariant(merged, string(BuiltInOpenAI), "gpt-4o"); got != VariantFull {
		t.Fatalf("ResolveVariant(merged) = %q, want %q (provider PromptMode=%q leaked)", got, VariantFull, merged.Providers.OpenAI.PromptMode)
	}
	if got := EffectiveSystemPromptID(merged, string(BuiltInOpenAI), "gpt-4o"); got != PersonalityCreativeAssistant {
		t.Fatalf("EffectiveSystemPromptID(merged) = %q, want %q", got, PersonalityCreativeAssistant)
	}
	if base.Providers.OpenAI.Personality != PersonalitySysadmin || base.Providers.OpenAI.PromptMode != VariantLite {
		t.Fatalf("base OpenAI personality/promptMode was mutated to %q/%q", base.Providers.OpenAI.Personality, base.Providers.OpenAI.PromptMode)
	}
	// Verify Providers.Extra preserves unknown jsonv2 embedded fields and does not emit literal "Extra":null.
	rawAnth := string(merged.Providers.Extra["anthropic"])
	if !strings.Contains(rawAnth, `"customFlag":true`) || !strings.Contains(rawAnth, `"vendorHint":"keep"`) {
		t.Fatalf("OverlaySettings dropped jsonv2 embedded Extra fields on Providers.Extra: %s", rawAnth)
	}
	if strings.Contains(rawAnth, `"Extra"`) {
		t.Fatalf("OverlaySettings emitted literal Extra key via json v1: %s", rawAnth)
	}
	if got := EffectiveSystemPromptID(merged, "anthropic", "claude-opus-5-6"); got != PersonalityCreativeAssistant {
		t.Fatalf("EffectiveSystemPromptID(merged, anthropic) = %q, want %q", got, PersonalityCreativeAssistant)
	}

	if !ResolveTeamAllowCreateMembers(nil) {
		t.Fatal("expected ResolveTeamAllowCreateMembers(nil) = true")
	}
	f := false
	if ResolveTeamAllowCreateMembers(&SagittariusSettings{Team: &SagittariusTeamConfig{AllowCreateMembers: &f}}) {
		t.Fatal("expected ResolveTeamAllowCreateMembers(false) = false")
	}
}
