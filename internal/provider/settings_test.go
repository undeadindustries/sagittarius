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
