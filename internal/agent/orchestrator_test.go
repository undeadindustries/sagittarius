package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
)

func TestOrchestratorToggleAndSingleModelSwitchPreservesOverrides(t *testing.T) {
	app, docs := setupSwitchIntegrityApp(t, false)
	ctx := context.Background()

	// With no routing overrides, selecting a concrete model must NOT write
	// sagittarius.orchestrator.enabled=false into settings.json.
	if _, _, err := app.selectLiveModel(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeGlobal, true); err != nil {
		t.Fatalf("selectLiveModel without overrides: %v", err)
	}
	if docs.Global.Sagittarius != nil && docs.Global.Sagittarius.Orchestrator != nil {
		t.Fatalf("expected no orchestrator block when no overrides exist, got %+v", docs.Global.Sagittarius.Orchestrator)
	}

	// Configure Plan + Coding overrides -> Orchestrator becomes active.
	if err := app.setModeOverride(ctx, "plan", "anthropic", "claude-opus-5-5", config.ScopeGlobal); err != nil {
		t.Fatalf("setModeOverride(plan): %v", err)
	}
	if err := app.setSubagentOverride("coding", string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeGlobal); err != nil {
		t.Fatalf("setSubagentOverride(coding): %v", err)
	}
	active, configured, compact, _ := app.OrchestratorStatus()
	if !active || !configured {
		t.Fatalf("OrchestratorStatus = (active=%v, configured=%v), want (true, true)", active, configured)
	}
	if !strings.Contains(compact, "Plan: claude-opus-5-5") {
		t.Fatalf("compact summary = %q, want Plan: claude-opus-5-5", compact)
	}

	// Entering plan mode routes to anthropic/claude-opus-5-5 and decorates Status.Right.
	m, err := app.SetInteractionMode(ctx, modes.ModePlan)
	if err != nil {
		t.Fatalf("SetInteractionMode(plan): %v", err)
	}
	if m != "claude-opus-5-5" {
		t.Fatalf("plan model = %q, want claude-opus-5-5", m)
	}
	if right := app.Status().Right; !strings.HasPrefix(right, "Orchestrator · ") {
		t.Fatalf("Status.Right = %q, want Orchestrator prefix", right)
	}

	// Picking a concrete model switches to Single-Model mode WITHOUT erasing overrides.
	if _, _, err := app.selectLiveModel(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeGlobal, true); err != nil {
		t.Fatalf("selectLiveModel while active: %v", err)
	}
	active, configured, _, _ = app.OrchestratorStatus()
	if active || !configured {
		t.Fatalf("after single-model pick: (active=%v, configured=%v), want (false, true)", active, configured)
	}
	if right := app.Status().Right; strings.HasPrefix(right, "Orchestrator · ") {
		t.Fatalf("Status.Right = %q, want no Orchestrator prefix when paused", right)
	}
	if got := app.runner.Model(); got != "gemini-4-carbon" {
		t.Fatalf("runner model = %q, want gemini-4-carbon", got)
	}

	// Switching modes while paused stays on the single model.
	if m, err := app.SetInteractionMode(ctx, modes.ModeAgent); err != nil || m != "gemini-4-carbon" {
		t.Fatalf("SetInteractionMode(agent) paused = (%q, %v), want gemini-4-carbon", m, err)
	}
	if m, err := app.SetInteractionMode(ctx, modes.ModePlan); err != nil || m != "gemini-4-carbon" {
		t.Fatalf("SetInteractionMode(plan) paused = (%q, %v), want gemini-4-carbon", m, err)
	}

	// Re-enabling Orchestrator while in Plan mode immediately restores anthropic/claude-opus-5-5!
	resolved, err := app.SetOrchestratorEnabled(ctx, true, config.ScopeGlobal)
	if err != nil {
		t.Fatalf("SetOrchestratorEnabled(true): %v", err)
	}
	if resolved != "claude-opus-5-5" {
		t.Fatalf("re-enabled plan model = %q, want claude-opus-5-5", resolved)
	}
	if got := app.runner.ActiveProviderID(); got != "anthropic" {
		t.Fatalf("re-enabled plan provider = %q, want anthropic", got)
	}
	if right := app.Status().Right; !strings.HasPrefix(right, "Orchestrator · ") {
		t.Fatalf("Status.Right after re-enable = %q, want Orchestrator prefix", right)
	}

	// Pausing Orchestrator via SetOrchestratorEnabled(false) returns to base provider/model.
	resolved, err = app.SetOrchestratorEnabled(ctx, false, config.ScopeGlobal)
	if err != nil {
		t.Fatalf("SetOrchestratorEnabled(false): %v", err)
	}
	if resolved != "gemini-4-carbon" {
		t.Fatalf("paused model = %q, want gemini-4-carbon", resolved)
	}
}

func TestAuxEvaluatorTargetRespectsOrchestratorToggle(t *testing.T) {
	t.Parallel()

	s := &config.Settings{
		Sagittarius: &config.SagittariusSettings{
			Goal: &config.SagittariusGoalConfig{
				EvaluatorProvider: "openrouter",
				EvaluatorModel:    "fast-eval",
			},
		},
	}
	if p, m := auxEvaluatorTarget(s); p != "openrouter" || m != "fast-eval" {
		t.Fatalf("auxEvaluatorTarget enabled = (%q, %q), want (openrouter, fast-eval)", p, m)
	}
	s.Sagittarius.Orchestrator = &config.SagittariusOrchestratorConfig{Enabled: new(false)}
	if p, m := auxEvaluatorTarget(s); p != "" || m != "" {
		t.Fatalf("auxEvaluatorTarget disabled = (%q, %q), want empty", p, m)
	}
}

func TestOrchestratorSettingsSetRebuildResyncsModeProvider(t *testing.T) {
	app, docs := setupSwitchIntegrityApp(t, false)
	ctx := context.Background()

	// Base provider -> gemini-apikey, Plan -> anthropic/claude-opus-5-5.
	if _, _, err := app.selectLiveModel(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeGlobal, true); err != nil {
		t.Fatalf("selectLiveModel(gemini): %v", err)
	}
	if err := app.setModeOverride(ctx, "plan", "anthropic", "claude-opus-5-5", config.ScopeGlobal); err != nil {
		t.Fatalf("setModeOverride(plan): %v", err)
	}
	if m, err := app.SetInteractionMode(ctx, modes.ModePlan); err != nil || m != "claude-opus-5-5" {
		t.Fatalf("SetInteractionMode(plan) = (%q, %v), want claude-opus-5-5", m, err)
	}
	if got := app.runner.ActiveProviderID(); got != "anthropic" {
		t.Fatalf("plan provider = %q, want anthropic", got)
	}

	// Simulate Desktop General tab / external settings.set disabling Orchestrator,
	// followed only by RebuildRunner (no SetOrchestratorEnabled or SetInteractionMode).
	if _, err := ApplyScopedSettingWithResult(ctx, docs, config.ScopeGlobal, 0, "sagittarius.orchestrator.enabled", "false"); err != nil {
		t.Fatalf("ApplyScopedSettingWithResult(false): %v", err)
	}
	if _, resolved, err := app.RebuildRunner(ctx); err != nil {
		t.Fatalf("RebuildRunner after disable: %v", err)
	} else if resolved != "gemini-4-carbon" {
		t.Fatalf("resolved model after disable = %q, want gemini-4-carbon", resolved)
	}
	if got := app.runner.ActiveProviderID(); got != string(config.BuiltInGeminiAPIKey) {
		t.Fatalf("provider after disable = %q, want gemini-apikey", got)
	}
	if right := app.Status().Right; strings.HasPrefix(right, "Orchestrator · ") {
		t.Fatalf("Status.Right after disable = %q, want no Orchestrator prefix", right)
	}

	// Re-enabling via generic settings.set + RebuildRunner immediately restores
	// anthropic/claude-opus-5-5 in Plan mode.
	if _, err := ApplyScopedSettingWithResult(ctx, docs, config.ScopeGlobal, 0, "sagittarius.orchestrator.enabled", "true"); err != nil {
		t.Fatalf("ApplyScopedSettingWithResult(true): %v", err)
	}
	if _, resolved, err := app.RebuildRunner(ctx); err != nil {
		t.Fatalf("RebuildRunner after re-enable: %v", err)
	} else if resolved != "claude-opus-5-5" {
		t.Fatalf("resolved model after re-enable = %q, want claude-opus-5-5", resolved)
	}
	if got := app.runner.ActiveProviderID(); got != "anthropic" {
		t.Fatalf("provider after re-enable = %q, want anthropic", got)
	}
	if right := app.Status().Right; !strings.HasPrefix(right, "Orchestrator · ") {
		t.Fatalf("Status.Right after re-enable = %q, want Orchestrator prefix", right)
	}
}

func TestRemoveActiveCustomProviderPreservesOrchestrator(t *testing.T) {
	app, docs := setupSwitchIntegrityApp(t, false)
	ctx := context.Background()

	// Configure a surviving routing override on gemini-apikey while anthropic is active.
	if err := app.setSubagentOverride("coding", string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeGlobal); err != nil {
		t.Fatalf("setSubagentOverride(coding): %v", err)
	}
	active, configured, _, _ := app.OrchestratorStatus()
	if !active || !configured {
		t.Fatalf("initial OrchestratorStatus = (active=%v, configured=%v), want (true, true)", active, configured)
	}

	// Removing the active custom provider triggers an automatic fallback to
	// gemini-apikey, which must NOT pause Orchestrator auto-routing.
	if err := app.ProviderDialogDeps().RemoveCustomProvider(ctx, "anthropic"); err != nil {
		t.Fatalf("RemoveCustomProvider(anthropic): %v", err)
	}
	if got := app.runner.ActiveProviderID(); got != string(config.BuiltInGeminiAPIKey) {
		t.Fatalf("fallback provider = %q, want gemini-apikey", got)
	}
	active, configured, _, _ = app.OrchestratorStatus()
	if !active || !configured {
		t.Fatalf("OrchestratorStatus after RemoveCustomProvider = (active=%v, configured=%v), want (true, true)", active, configured)
	}
	if orch := docs.Global.Sagittarius.Orchestrator; orch != nil && orch.Enabled != nil && !*orch.Enabled {
		t.Fatalf("RemoveCustomProvider wrote orchestrator.enabled=false: %+v", orch)
	}
}

func TestRemoveGlobalActiveCustomProviderWhileChatPinnedElsewherePromotesFallback(t *testing.T) {
	app, docs := setupSwitchIntegrityApp(t, false)
	ctx := context.Background()

	// Global active is "anthropic" (custom). Pin the current chat to a different
	// provider ("gemini-apikey") so d.ActiveProviderID() != "anthropic".
	if _, _, err := app.selectLiveModel(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeChat, false); err != nil {
		t.Fatalf("selectLiveModel(chat): %v", err)
	}
	if got := docs.Global.ActiveProvider(); got != "anthropic" {
		t.Fatalf("precondition: global active = %q, want anthropic", got)
	}
	if got := app.ProviderDialogDeps().ActiveProviderID(); got != string(config.BuiltInGeminiAPIKey) {
		t.Fatalf("precondition: chat active = %q, want gemini-apikey", got)
	}

	// Removing the globally active custom provider must promote a surviving
	// configured provider into global settings.json instead of leaving
	// providers.active == "" and triggering First-Run Onboarding on next launch.
	if err := app.ProviderDialogDeps().RemoveCustomProvider(ctx, "anthropic"); err != nil {
		t.Fatalf("RemoveCustomProvider(anthropic): %v", err)
	}
	if got := docs.Global.ActiveProvider(); got != string(config.BuiltInGeminiAPIKey) {
		t.Fatalf("global active after remove = %q, want gemini-apikey", got)
	}
}
