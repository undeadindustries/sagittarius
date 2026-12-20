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
	if _, _, err := app.selectLiveModel(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeGlobal); err != nil {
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
	if _, _, err := app.selectLiveModel(ctx, string(config.BuiltInGeminiAPIKey), "gemini-4-carbon", config.ScopeGlobal); err != nil {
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
