package agent

import (
	"context"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
)

func TestSwitchToAgentForPlanOverrideScopedToProviderAndClearedOnAgentMode(t *testing.T) {
	app, _ := setupSwitchIntegrityApp(t, false)
	ctx := t.Context()

	if _, err := app.SetInteractionMode(ctx, modes.ModePlan); err != nil {
		t.Fatalf("SetInteractionMode(plan): %v", err)
	}

	// Proceed with an explicit cross-provider model (gemini-apikey / gemini-4-carbon)
	// while the session base provider is anthropic.
	if _, err := app.SwitchToAgentForPlan(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon"); err != nil {
		t.Fatalf("SwitchToAgentForPlan(gemini): %v", err)
	}

	if got := config.NormalizeProviderID(app.runner.ActiveProviderID()); got != string(config.BuiltInGeminiAPIKey) {
		t.Fatalf("ActiveProviderID = %q, want %q", got, config.BuiltInGeminiAPIKey)
	}
	if got := app.runner.Model(); got != "gemini-4-carbon" {
		t.Fatalf("Model = %q, want gemini-4-carbon", got)
	}
	ovProv, ovModel := app.runner.AgentExecModelOverride()
	if ovProv != string(config.BuiltInGeminiAPIKey) || ovModel != "gemini-4-carbon" {
		t.Fatalf("AgentExecModelOverride = (%q, %q), want (%q, %q)", ovProv, ovModel, config.BuiltInGeminiAPIKey, "gemini-4-carbon")
	}

	// Defense in depth: resolveModeModel must never return gemini-4-carbon for
	// a different provider even while the override is set.
	if got := app.runner.resolveModeModel(modes.ModeAgent, "anthropic", "claude-opus-5-5"); got != "claude-opus-5-5" {
		t.Fatalf("resolveModeModel(anthropic) = %q, want claude-opus-5-5", got)
	}

	// Running /agent or /mode agent while already in ModeAgent must clear the
	// cross-provider override and return to the base provider with its own model.
	if _, err := app.SetInteractionMode(ctx, modes.ModeAgent); err != nil {
		t.Fatalf("SetInteractionMode(agent): %v", err)
	}
	if got := config.NormalizeProviderID(app.runner.ActiveProviderID()); got != "anthropic" {
		t.Fatalf("ActiveProviderID after /mode agent = %q, want anthropic", got)
	}
	if got := app.runner.Model(); got != "claude-opus-5-5" {
		t.Fatalf("Model after /mode agent = %q, want claude-opus-5-5", got)
	}
	if p, m := app.runner.AgentExecModelOverride(); p != "" || m != "" {
		t.Fatalf("AgentExecModelOverride after /mode agent = (%q, %q), want empty", p, m)
	}
}

func TestSwitchToAgentForPlanOverrideClearedWhenModesAgentEdited(t *testing.T) {
	app, _ := setupSwitchIntegrityApp(t, false)
	ctx := t.Context()

	if _, err := app.SetInteractionMode(ctx, modes.ModePlan); err != nil {
		t.Fatalf("SetInteractionMode(plan): %v", err)
	}
	if _, err := app.SwitchToAgentForPlan(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon"); err != nil {
		t.Fatalf("SwitchToAgentForPlan(gemini): %v", err)
	}

	// Editing modes.agent via setModeOverride triggers maybeRebuildActiveMode,
	// which must clear the ephemeral plan override and switch to the new target.
	if err := app.setModeOverride(ctx, "agent", "anthropic", "claude-opus-5-5", config.ScopeGlobal); err != nil {
		t.Fatalf("setModeOverride(agent): %v", err)
	}
	if got := config.NormalizeProviderID(app.runner.ActiveProviderID()); got != "anthropic" {
		t.Fatalf("ActiveProviderID after modes.agent edit = %q, want anthropic", got)
	}
	if got := app.runner.Model(); got != "claude-opus-5-5" {
		t.Fatalf("Model after modes.agent edit = %q, want claude-opus-5-5", got)
	}
	if p, m := app.runner.AgentExecModelOverride(); p != "" || m != "" {
		t.Fatalf("AgentExecModelOverride after modes.agent edit = (%q, %q), want empty", p, m)
	}
}

func TestSwitchToAgentForPlanStaleBaseProviderUsesMergedActive(t *testing.T) {
	app, docs := setupSwitchIntegrityApp(t, false)
	ctx := context.Background()

	// Base provider starts as anthropic.
	if got := app.baseProvider(); got != "anthropic" {
		t.Fatalf("initial baseProvider = %q, want anthropic", got)
	}

	// Simulate another daemon session switching global providers.active to
	// gemini-apikey, leaving this session's baseProviderID stale ("anthropic").
	if err := docs.MutateGlobal(func(s *config.Settings) error {
		s.Providers.Active = string(config.BuiltInGeminiAPIKey)
		return nil
	}); err != nil {
		t.Fatalf("MutateGlobal: %v", err)
	}

	// Proceeding with anthropic/claude-opus-5-5 must compare against merged
	// active (gemini-apikey) rather than stale baseProviderID (anthropic), so
	// runtimeProviderID is set to anthropic and the runner rebuilds on anthropic.
	if _, err := app.SwitchToAgentForPlan(ctx, "anthropic", "claude-opus-5-5"); err != nil {
		t.Fatalf("SwitchToAgentForPlan(anthropic): %v", err)
	}
	if got := app.runtimeProvider(); got != "anthropic" {
		t.Fatalf("runtimeProvider = %q, want anthropic", got)
	}
	if got := config.NormalizeProviderID(app.runner.ActiveProviderID()); got != "anthropic" {
		t.Fatalf("ActiveProviderID = %q, want anthropic", got)
	}
	if got := app.runner.Model(); got != "claude-opus-5-5" {
		t.Fatalf("Model = %q, want claude-opus-5-5", got)
	}
}
