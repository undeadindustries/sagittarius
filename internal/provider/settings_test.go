package provider

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestInstanceSettingValuesIncludesPersonality(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		personality string
		wantPresent bool
		wantVal     string
	}{
		{
			name:        "unset personality omitted",
			personality: "",
			wantPresent: false,
		},
		{
			name:        "set personality included",
			personality: config.PersonalitySysadmin,
			wantPresent: true,
			wantVal:     config.PersonalitySysadmin,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &config.Settings{Providers: &config.ProvidersSettings{
				Active: string(config.BuiltInOpenAI),
				OpenAI: &config.ProviderInstanceConfig{
					Personality: tc.personality,
					PromptMode:  config.PromptMode(config.VariantLite),
				},
			}}
			vals := InstanceSettingValues(s, string(config.BuiltInOpenAI))
			got, ok := vals["personality"]
			if ok != tc.wantPresent || got != tc.wantVal {
				t.Fatalf("InstanceSettingValues[personality] = (%q, %v), want (%q, %v)", got, ok, tc.wantVal, tc.wantPresent)
			}
			if vals["promptMode"] != config.VariantLite {
				t.Fatalf("InstanceSettingValues[promptMode] = %q, want %q", vals["promptMode"], config.VariantLite)
			}
		})
	}
}

func TestRemoveCustomProviderClearsLegacyTypedInstanceAndPreventsResurrection(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		id       string
		seed     func(*config.Settings)
		nilCheck func(*config.Settings) bool
	}{
		{
			name: "openai-responses",
			id:   string(config.BuiltInOpenAIResponses),
			seed: func(s *config.Settings) {
				s.Providers.OpenAIResponses = &config.ProviderInstanceConfig{
					ActiveModels: []string{"gpt-5-codex"},
				}
			},
			nilCheck: func(s *config.Settings) bool { return s.Providers.OpenAIResponses == nil },
		},
		{
			name: "openai",
			id:   string(config.BuiltInOpenAI),
			seed: func(s *config.Settings) {
				s.Providers.OpenAI = &config.ProviderInstanceConfig{
					ActiveModels: []string{"gpt-5"},
				}
			},
			nilCheck: func(s *config.Settings) bool { return s.Providers.OpenAI == nil },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			preset, ok := config.LookupProviderPreset(tc.id)
			if !ok {
				t.Fatalf("preset %q not found", tc.id)
			}
			s := &config.Settings{
				Providers: &config.ProvidersSettings{
					Active: tc.id,
					Custom: map[string]config.CustomProviderDefinition{
						tc.id: preset.ToCustomProviderDefinition(),
					},
				},
			}
			tc.seed(s)

			if err := RemoveCustomProvider(s, tc.id); err != nil {
				t.Fatalf("RemoveCustomProvider(%q): %v", tc.id, err)
			}
			if !tc.nilCheck(s) {
				t.Fatalf("typed instance block for %q was not cleared", tc.id)
			}
			if _, exists := s.Providers.Custom[tc.id]; exists {
				t.Fatalf("custom definition for %q still present after removal", tc.id)
			}
			if config.MigrateLegacyBuiltins(s) {
				t.Fatalf("MigrateLegacyBuiltins resurrected removed provider %q", tc.id)
			}
			if _, exists := s.Providers.Custom[tc.id]; exists {
				t.Fatalf("provider %q reappeared in Providers.Custom after reload migration", tc.id)
			}
		})
	}
}
