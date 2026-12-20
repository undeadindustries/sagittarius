package daemon_test

import (
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestOrchestratorSelectAndModesGet(t *testing.T) {
	h := newPendingTestHarness(t, 2)
	ctx := h.ctx

	// Configure a Plan override -> Orchestrator becomes active.
	if _, err := h.cli.ModesSet(ctx, protocol.ModesSetParams{
		SessionID:  h.sess.SessionID,
		Target:     "modes",
		Slot:       "plan",
		ProviderID: h.providerID,
		Model:      "model-beta",
		Scope:      "global",
	}); err != nil {
		t.Fatalf("ModesSet(plan): %v", err)
	}

	mg, err := h.cli.ModesGet(ctx, h.sess.SessionID)
	if err != nil {
		t.Fatalf("ModesGet: %v", err)
	}
	if !mg.OrchestratorEnabled || !mg.OrchestratorConfigured {
		t.Fatalf("ModesGet orchestrator = (%v, %v), want (true, true)", mg.OrchestratorEnabled, mg.OrchestratorConfigured)
	}
	if mg.ResearchEnabled || mg.CodingEnabled || mg.ReviewerEnabled {
		t.Fatalf("ModesGet subagents = (research=%v, coding=%v, reviewer=%v), want all false",
			mg.ResearchEnabled, mg.CodingEnabled, mg.ReviewerEnabled)
	}

	// Switch to Plan mode -> model-beta via Orchestrator.
	if _, err := h.cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: h.sess.SessionID,
		Path:      []string{"plan"},
	}); err != nil {
		t.Fatalf("OpsInvoke(plan): %v", err)
	}

	// Picking a concrete model pauses Orchestrator and switches immediately.
	sel, err := h.cli.ModelsSelect(ctx, protocol.ModelsSelectParams{
		SessionID:  h.sess.SessionID,
		ProviderID: h.providerID,
		Model:      "model-gamma",
		Scope:      "global",
	})
	if err != nil {
		t.Fatalf("ModelsSelect(model-gamma): %v", err)
	}
	if sel.Session.Model != "model-gamma" {
		t.Fatalf("Session.Model = %q, want model-gamma", sel.Session.Model)
	}
	if sel.Session.Status.OrchestratorEnabled || !sel.Session.Status.OrchestratorConfigured {
		t.Fatalf("Status orchestrator after single-model pick = (%v, %v), want (false, true)",
			sel.Session.Status.OrchestratorEnabled, sel.Session.Status.OrchestratorConfigured)
	}

	// Re-enabling Orchestrator via models/select restores model-beta in Plan mode.
	reEnabled, err := h.cli.ModelsSelect(ctx, protocol.ModelsSelectParams{
		SessionID:    h.sess.SessionID,
		Orchestrator: new(true),
		Scope:        "global",
	})
	if err != nil {
		t.Fatalf("ModelsSelect(orchestrator=true): %v", err)
	}
	if reEnabled.Session.Model != "model-beta" {
		t.Fatalf("Session.Model after Orchestrator re-enable = %q, want model-beta", reEnabled.Session.Model)
	}
	if !reEnabled.Session.Status.OrchestratorEnabled {
		t.Fatal("Status.OrchestratorEnabled = false, want true")
	}

	// Mid-turn Orchestrator pause stages cleanly via PendingConfig.Orchestrator.
	if _, err := h.cli.Prompt(ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "turn 1",
	}}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	h.llm.waitTurnStreaming(t, ctx, 0)

	deferred, err := h.cli.ModelsSelect(ctx, protocol.ModelsSelectParams{
		SessionID:    h.sess.SessionID,
		Orchestrator: new(false),
		Scope:        "global",
	})
	if err != nil {
		t.Fatalf("mid-turn ModelsSelect(orchestrator=false): %v", err)
	}
	if !deferred.Deferred {
		t.Fatal("expected Deferred=true during active turn")
	}
	if deferred.Session.Status.Pending == nil || deferred.Session.Status.Pending.Orchestrator == nil || *deferred.Session.Status.Pending.Orchestrator {
		t.Fatalf("Pending.Orchestrator = %+v, want false", deferred.Session.Status.Pending)
	}

	close(h.llm.gates[0])
}
