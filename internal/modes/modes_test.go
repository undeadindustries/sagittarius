package modes

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestModeSelectsModel(t *testing.T) {
	t.Parallel()

	cfg := &config.SagittariusSettings{
		DefaultModel: "global-default",
		Modes: &config.SagittariusModes{
			Plan: &config.SagittariusModeConfig{Model: "plan-model"},
			Ask:  &config.SagittariusModeConfig{Model: "ask-model"},
		},
	}
	providerDefault := "provider-default"

	tests := []struct {
		mode Mode
		want string
	}{
		// No mode model and no provider-scoped default: the provider default wins
		// over the legacy global default.
		{ModeAgent, "provider-default"},
		{ModePlan, "plan-model"},
		{ModeAsk, "ask-model"},
		{ModeDebug, "provider-default"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.mode.String(), func(t *testing.T) {
			t.Parallel()
			if got := ResolveModel(tc.mode, cfg, "openai", providerDefault); got != tc.want {
				t.Fatalf("ResolveModel(%v) = %q, want %q", tc.mode, got, tc.want)
			}
		})
	}
}

// TestModeOverrideBeatsAllDefaults pins the core guarantee: a per-mode model
// override wins over the provider-scoped default, the provider default, and the
// legacy global default.
func TestModeOverrideBeatsAllDefaults(t *testing.T) {
	t.Parallel()

	cfg := &config.SagittariusSettings{
		DefaultModel:  "legacy-global",
		DefaultModels: map[string]string{"openai": "provider-scoped"},
		Modes: &config.SagittariusModes{
			Plan:  &config.SagittariusModeConfig{Model: "plan-model"},
			Ask:   &config.SagittariusModeConfig{Model: "ask-model"},
			Debug: &config.SagittariusModeConfig{Model: "debug-model"},
			Agent: &config.SagittariusModeConfig{Model: "agent-model"},
		},
	}

	tests := []struct {
		mode Mode
		want string
	}{
		{ModePlan, "plan-model"},
		{ModeAsk, "ask-model"},
		{ModeDebug, "debug-model"},
		{ModeAgent, "agent-model"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.mode.String(), func(t *testing.T) {
			t.Parallel()
			if got := ResolveModel(tc.mode, cfg, "openai", "provider-default"); got != tc.want {
				t.Fatalf("ResolveModel(%v) = %q, want %q (mode override must win)", tc.mode, got, tc.want)
			}
		})
	}
}

// TestDefaultModelsPerProvider checks that a provider-scoped default applies only
// to its matching provider id, beats the provider default, but yields to a mode
// model. It also tolerates the short "gemini" alias.
func TestDefaultModelsPerProvider(t *testing.T) {
	t.Parallel()

	cfg := &config.SagittariusSettings{
		DefaultModel: "legacy-global",
		DefaultModels: map[string]string{
			"openai":        "gpt-4o-mini",
			"gemini-apikey": "gemini-2.5-flash",
		},
	}

	tests := []struct {
		name       string
		mode       Mode
		providerID string
		want       string
	}{
		{"openai scoped beats provider default", ModeAgent, "openai", "gpt-4o-mini"},
		{"gemini canonical id", ModeAgent, "gemini-apikey", "gemini-2.5-flash"},
		{"gemini short alias resolves", ModeAgent, "gemini", "gemini-2.5-flash"},
		{"unlisted provider falls back to provider default", ModeAgent, "my-vllm", "provider-default"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ResolveModel(tc.mode, cfg, tc.providerID, "provider-default"); got != tc.want {
				t.Fatalf("ResolveModel(%q) = %q, want %q", tc.providerID, got, tc.want)
			}
		})
	}
}

// TestGlobalDefaultFallbackWhenProviderUnset confirms the legacy global default
// is only used when neither a mode model, a provider-scoped default, nor a
// provider default is available.
func TestGlobalDefaultFallbackWhenProviderUnset(t *testing.T) {
	t.Parallel()

	cfg := &config.SagittariusSettings{DefaultModel: "legacy-global"}

	if got := ResolveModel(ModeAgent, cfg, "openai", ""); got != "legacy-global" {
		t.Fatalf("ResolveModel with empty provider default = %q, want legacy-global", got)
	}
	if got := ResolveModel(ModeAgent, cfg, "openai", "provider-default"); got != "provider-default" {
		t.Fatalf("ResolveModel with provider default = %q, want provider-default", got)
	}
}

func TestGlobalDefaultWhenUnset(t *testing.T) {
	t.Parallel()

	providerDefault := "provider-default"

	tests := []struct {
		name string
		cfg  *config.SagittariusSettings
		mode Mode
		want string
	}{
		{
			name: "nil settings uses provider default",
			cfg:  nil,
			mode: ModeAgent,
			want: providerDefault,
		},
		{
			name: "empty sagittarius uses provider default",
			cfg:  &config.SagittariusSettings{},
			mode: ModePlan,
			want: providerDefault,
		},
		{
			name: "provider default wins over global default",
			cfg:  &config.SagittariusSettings{DefaultModel: "global-default"},
			mode: ModeAgent,
			want: providerDefault,
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ResolveModel(tc.mode, tc.cfg, "openai", providerDefault); got != tc.want {
				t.Fatalf("ResolveModel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUtilityModelsDefaultToLiveModel(t *testing.T) {
	t.Parallel()

	live := "live-model"

	// No overrides: every auxiliary role follows the live model.
	if got := ResolveCompressionModel(nil, live); got != live {
		t.Fatalf("ResolveCompressionModel default = %q, want %q", got, live)
	}
	if got := ResolveToolsModel(&config.SagittariusSettings{}, live); got != live {
		t.Fatalf("ResolveToolsModel default = %q, want %q", got, live)
	}

	// Overrides win over the live model.
	cfg := &config.SagittariusSettings{
		Compression: &config.SagittariusUtilityConfig{Model: "compressor-model"},
		Tools:       &config.SagittariusUtilityConfig{Model: "tools-model"},
	}
	if got := ResolveCompressionModel(cfg, live); got != "compressor-model" {
		t.Fatalf("ResolveCompressionModel override = %q, want compressor-model", got)
	}
	if got := ResolveToolsModel(cfg, live); got != "tools-model" {
		t.Fatalf("ResolveToolsModel override = %q, want tools-model", got)
	}

	// An empty override Model falls back to the live model.
	empty := &config.SagittariusSettings{Compression: &config.SagittariusUtilityConfig{}}
	if got := ResolveCompressionModel(empty, live); got != live {
		t.Fatalf("ResolveCompressionModel empty override = %q, want %q", got, live)
	}
}

func TestSystemPromptSuffixBuiltinReadOnlyModes(t *testing.T) {
	t.Parallel()

	plan := SystemPromptSuffix(ModePlan, nil)
	if plan == "" || !strings.Contains(plan, "CRITICAL") || !strings.Contains(plan, "~/.sagittarius/plans/") {
		t.Fatalf("plan suffix = %q, want CRITICAL read-only framing with plans dir", plan)
	}
	planCustom := SystemPromptSuffixWithPaths(ModePlan, nil, true, PromptPaths{
		PlansDirDisplay: "~/.agents/plans/myproj",
		ProjectDirName:  ".agents",
	})
	if !strings.Contains(planCustom, "~/.agents/plans/myproj/") || !strings.Contains(planCustom, ".agents/team/") {
		t.Fatalf("planCustom suffix missing custom paths: %q", planCustom)
	}

	ask := SystemPromptSuffix(ModeAsk, nil)
	if ask == "" || !strings.Contains(ask, "STRICTLY FORBIDDEN") {
		t.Fatalf("ask suffix = %q, want STRICTLY FORBIDDEN framing", ask)
	}

	if got := SystemPromptSuffix(ModeAgent, nil); got != "" {
		t.Fatalf("agent suffix = %q, want empty", got)
	}

	custom := SystemPromptSuffix(ModePlan, &config.SagittariusSettings{
		Modes: &config.SagittariusModes{
			Plan: &config.SagittariusModeConfig{SystemPromptSuffix: "User custom."},
		},
	})
	if !strings.Contains(custom, "CRITICAL") || !strings.Contains(custom, "User custom.") {
		t.Fatalf("custom+plan suffix = %q", custom)
	}
}

func TestSystemPromptSuffixWithToolsDisabled(t *testing.T) {
	t.Parallel()

	plan := SystemPromptSuffixWithTools(ModePlan, nil, false)
	if plan == "" || !strings.Contains(plan, "Markdown implementation plan") {
		t.Fatalf("tools-disabled plan suffix = %q, want direct Markdown plan instruction", plan)
	}
	for _, forbidden := range []string{"present_plan", "docs/plans", "write_file", "run_shell_command"} {
		if strings.Contains(plan, forbidden) {
			t.Errorf("tools-disabled plan suffix must not mention %q:\n%s", forbidden, plan)
		}
	}

	ask := SystemPromptSuffixWithTools(ModeAsk, nil, false)
	if ask == "" || !strings.Contains(ask, "Ask mode ACTIVE") {
		t.Fatalf("tools-disabled ask suffix = %q, want Ask mode framing", ask)
	}
	for _, forbidden := range []string{"read_file", "grep_search", "list_directory", "find_symbol", "google_web_search", "web_fetch"} {
		if strings.Contains(ask, forbidden) {
			t.Errorf("tools-disabled ask suffix must not mention %q:\n%s", forbidden, ask)
		}
	}

	for _, mode := range []Mode{ModeAgent, ModeDebug} {
		if got := SystemPromptSuffixWithTools(mode, nil, false); got != "" {
			t.Errorf("SystemPromptSuffixWithTools(%s, nil, false) = %q, want empty", mode, got)
		}
	}

	cfg := &config.SagittariusSettings{
		Modes: &config.SagittariusModes{
			Plan: &config.SagittariusModeConfig{SystemPromptSuffix: "Custom plan note."},
		},
	}
	withCustom := SystemPromptSuffixWithTools(ModePlan, cfg, false)
	if !strings.Contains(withCustom, "Custom plan note.") || strings.Contains(withCustom, "present_plan") {
		t.Fatalf("tools-disabled custom plan suffix = %q", withCustom)
	}
	if got, want := SystemPromptSuffix(ModePlan, cfg), SystemPromptSuffixWithTools(ModePlan, cfg, true); got != want {
		t.Fatalf("SystemPromptSuffix != SystemPromptSuffixWithTools(..., true)")
	}
}

func TestParseMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want Mode
	}{
		{"agent", ModeAgent},
		{"plan", ModePlan},
		{"ASK", ModeAsk},
		{"", ModeAgent},
	}
	for _, tc := range tests {
		got, err := ParseMode(tc.in)
		if err != nil {
			t.Fatalf("ParseMode(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseMode(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestOrchestratorDisabledBypassesModeOverrides(t *testing.T) {
	t.Parallel()

	cfg := &config.SagittariusSettings{
		Orchestrator: &config.SagittariusOrchestratorConfig{Enabled: new(false)},
		Modes: &config.SagittariusModes{
			Plan: &config.SagittariusModeConfig{
				Provider:           "gemini-apikey",
				Model:              "gemini-4-neon",
				SystemPromptSuffix: "Always list rollback steps.",
			},
			Agent: &config.SagittariusModeConfig{
				Provider: "gemini-apikey",
				Model:    "gemini-4-carbon",
			},
		},
	}

	if prov, model := ResolveModeOverride(ModePlan, cfg); prov != "" || model != "" {
		t.Fatalf("ResolveModeOverride(ModePlan) = (%q, %q), want empty when orchestrator disabled", prov, model)
	}
	if got := ResolveModel(ModePlan, cfg, "gemini-apikey", "live-default"); got != "live-default" {
		t.Fatalf("ResolveModel(ModePlan) = %q, want live-default", got)
	}
	if got := ResolveModel(ModeAgent, cfg, "gemini-apikey", "live-default"); got != "live-default" {
		t.Fatalf("ResolveModel(ModeAgent) = %q, want live-default", got)
	}

	// Read-only mode guidance and custom systemPromptSuffix must remain active.
	suffix := SystemPromptSuffix(ModePlan, cfg)
	if !strings.Contains(suffix, "CRITICAL") || !strings.Contains(suffix, "Always list rollback steps.") {
		t.Fatalf("SystemPromptSuffix(ModePlan) lost safety/custom suffix: %q", suffix)
	}
}
