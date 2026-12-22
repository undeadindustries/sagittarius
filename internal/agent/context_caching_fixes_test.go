package agent

import (
	"context"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestApplyReasoningInfosCachesContextLimitsForAllSelectedModels(t *testing.T) {
	t.Parallel()
	s := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]config.CustomProviderDefinition{
				"openrouter": {WireFormat: config.WireFormatOpenAIChat, BaseURL: "https://openrouter.example/api/v1"},
			},
		},
	}
	infos := []provider.ModelInfo{
		{ID: "mistralai/mistral-5-nano", ContextLimit: 262_144},
		{ID: "qwen/qwen3.8-flash", ContextLimit: 524_288},
	}
	applyReasoningInfos(s, "openrouter", []string{"mistralai/mistral-5-nano", "qwen/qwen3.8-flash"}, infos, true)

	if got := provider.ResolveContextManagement(provider.WithActiveProvider(s, "openrouter"), "mistralai/mistral-5-nano").ContextLimit; got != 262_144 {
		t.Fatalf("mistral-5-nano ContextLimit = %d, want 262144", got)
	}
	if got := provider.ResolveContextManagement(provider.WithActiveProvider(s, "openrouter"), "qwen/qwen3.8-flash").ContextLimit; got != 524_288 {
		t.Fatalf("qwen3.8-flash ContextLimit = %d, want 524288", got)
	}
}

func TestSettingsForTargetBeatsGeminiProviderEnv(t *testing.T) {
	t.Setenv("GEMINI_PROVIDER", "gemini-apikey")
	s := &config.Settings{
		Providers: &config.ProvidersSettings{Active: "gemini-apikey"},
	}
	clone, err := settingsForTarget(s, "openrouter", "qwen/qwen3.8-flash")
	if err != nil {
		t.Fatalf("settingsForTarget: %v", err)
	}
	if got := clone.ActiveProvider(); got != "openrouter" {
		t.Fatalf("clone.ActiveProvider() = %q, want openrouter", got)
	}
}

func TestNewBtwRunnerInheritsEstimateScale(t *testing.T) {
	t.Parallel()
	s := &config.Settings{
		Providers: &config.ProvidersSettings{Active: string(config.BuiltInOpenAI)},
	}
	parent, err := NewRunner(RunnerConfig{
		Generator: &fakeGenerator{},
		Model:     "gpt-5",
		WorkDir:   t.TempDir(),
		Settings:  s,
		SubagentGenerator: func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
			return &fakeGenerator{}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	t.Cleanup(func() { _ = parent.Close() })

	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{Enabled: true, ContextLimit: 400_000})
	parent.SetContextManager(mgr)
	mgr.SeedCalibration(1.45)

	child, err := parent.newBtwRunner(context.Background())
	if err != nil {
		t.Fatalf("newBtwRunner: %v", err)
	}
	t.Cleanup(func() { _ = child.Close() })
	if got := child.contextManager().EstimateScale(); got != 1.45 {
		t.Fatalf("child EstimateScale = %v, want 1.45", got)
	}
}
