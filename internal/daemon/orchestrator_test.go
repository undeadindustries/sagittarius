package daemon_test

import (
	"net/http"
	"net/http/httptest"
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

	// Watch for turn_done to verify mid-turn staged Orchestrator pause applies after turn ends.
	doneCh := make(chan struct{}, 4)
	unsub := h.cli.SubscribeSession(h.sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case doneCh <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()

	// Mid-turn: subscribe/prompt, stage Orchestrator pause, and toggle Coding subagent via SettingsSet.
	if _, err := h.cli.Prompt(ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "turn 1",
	}}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	h.llm.waitTurnStreaming(t, ctx, 0)

	// Flipping coding.enabled mid-turn via SettingsSet must immediately be visible in ModesGet!
	if _, err := h.cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "sagittarius.subagents.coding.enabled",
		Value: "true",
	}); err != nil {
		t.Fatalf("mid-turn SettingsSet(coding=true): %v", err)
	}
	mgMid, err := h.cli.ModesGet(ctx, h.sess.SessionID)
	if err != nil {
		t.Fatalf("mid-turn ModesGet: %v", err)
	}
	if !mgMid.CodingEnabled {
		t.Fatal("mid-turn ModesGet CodingEnabled = false, want true immediately after SettingsSet")
	}
	if mgMid.CodingProjectOwned {
		t.Fatal("mid-turn ModesGet CodingProjectOwned = true, want false")
	}

	// Flipping it off mid-turn also reflects immediately.
	if _, err := h.cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "sagittarius.subagents.coding.enabled",
		Value: "false",
	}); err != nil {
		t.Fatalf("mid-turn SettingsSet(coding=false): %v", err)
	}
	mgMidOff, err := h.cli.ModesGet(ctx, h.sess.SessionID)
	if err != nil {
		t.Fatalf("mid-turn ModesGet(off): %v", err)
	}
	if mgMidOff.CodingEnabled {
		t.Fatal("mid-turn ModesGet CodingEnabled = true, want false immediately after SettingsSet(false)")
	}

	// Project-owned coding toggle sets CodingProjectOwned and overrides global=true.
	if _, err := h.cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "sagittarius.subagents.coding.enabled",
		Value: "true",
	}); err != nil {
		t.Fatalf("SettingsSet(global coding=true): %v", err)
	}
	if _, err := h.cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "project",
		Root:  h.sess.Root,
		Key:   "sagittarius.subagents.coding.enabled",
		Value: "false",
	}); err != nil {
		t.Fatalf("SettingsSet(project coding=false): %v", err)
	}
	mgProj, err := h.cli.ModesGet(ctx, h.sess.SessionID)
	if err != nil {
		t.Fatalf("mid-turn ModesGet(project owned): %v", err)
	}
	if mgProj.CodingEnabled || !mgProj.CodingProjectOwned {
		t.Fatalf("ModesGet project-owned coding = (enabled=%v, projectOwned=%v), want (false, true)",
			mgProj.CodingEnabled, mgProj.CodingProjectOwned)
	}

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
	select {
	case <-doneCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for turn 1 completion")
	}

	// Staged orchestrator=false must have applied cleanly onto the idle session.
	snap, err := h.cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot after turn: %v", err)
	}
	if snap.Session.Status.OrchestratorEnabled {
		t.Fatal("Status.OrchestratorEnabled = true after staged pause applied, want false")
	}
	if snap.Session.Status.Pending != nil && snap.Session.Status.Pending.Orchestrator != nil {
		t.Fatalf("expected Pending.Orchestrator cleared after turn, got %+v", snap.Session.Status.Pending)
	}
}

func TestOrchestratorSettingsSetResyncsCrossProviderMode(t *testing.T) {
	h := newPendingTestHarness(t, 1)
	ctx := h.ctx

	// Save a second custom provider so Plan mode can route across providers.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv2.Close)

	saved2, err := h.cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
		SessionID:    h.sess.SessionID,
		ProviderID:   "plan-prov",
		DisplayName:  "Plan Prov",
		BaseURL:      srv2.URL + "/v1",
		WireFormat:   "openai-chat",
		APIKey:       "secret-key",
		DefaultModel: "plan-model",
		IsNew:        true,
	})
	if err != nil {
		t.Fatalf("ProvidersSaveCustom(plan-prov): %v", err)
	}
	if _, err := h.cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
		SessionID:  h.sess.SessionID,
		ProviderID: saved2.ProviderID,
		Scope:      "global",
		Models:     []string{"plan-model"},
	}); err != nil {
		t.Fatalf("ProvidersCurate(plan-prov): %v", err)
	}

	// Configure Plan override on plan-prov/plan-model and enter Plan mode.
	if _, err := h.cli.ModesSet(ctx, protocol.ModesSetParams{
		SessionID:  h.sess.SessionID,
		Target:     "modes",
		Slot:       "plan",
		ProviderID: saved2.ProviderID,
		Model:      "plan-model",
		Scope:      "global",
	}); err != nil {
		t.Fatalf("ModesSet(plan-prov): %v", err)
	}
	if _, err := h.cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: h.sess.SessionID,
		Path:      []string{"plan"},
	}); err != nil {
		t.Fatalf("OpsInvoke(plan): %v", err)
	}
	snapPlan, err := h.cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot(plan): %v", err)
	}
	if snapPlan.Session.Status.Provider != saved2.ProviderID || snapPlan.Session.Status.Model != "plan-model" {
		t.Fatalf("plan status = (%s, %s), want (%s, plan-model)",
			snapPlan.Session.Status.Provider, snapPlan.Session.Status.Model, saved2.ProviderID)
	}

	// Disabling Orchestrator via generic SettingsSet must revert to base provider/model immediately.
	if _, err := h.cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "sagittarius.orchestrator.enabled",
		Value: "false",
	}); err != nil {
		t.Fatalf("SettingsSet(orchestrator=false): %v", err)
	}
	snapOff, err := h.cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot(off): %v", err)
	}
	if snapOff.Session.Status.Provider != h.providerID || snapOff.Session.Status.Model != "model-alpha" {
		t.Fatalf("status after SettingsSet(off) = (%s, %s), want (%s, model-alpha)",
			snapOff.Session.Status.Provider, snapOff.Session.Status.Model, h.providerID)
	}

	// Re-enabling via SettingsSet restores plan-prov/plan-model immediately.
	if _, err := h.cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "sagittarius.orchestrator.enabled",
		Value: "true",
	}); err != nil {
		t.Fatalf("SettingsSet(orchestrator=true): %v", err)
	}
	snapOn, err := h.cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot(on): %v", err)
	}
	if snapOn.Session.Status.Provider != saved2.ProviderID || snapOn.Session.Status.Model != "plan-model" {
		t.Fatalf("status after SettingsSet(on) = (%s, %s), want (%s, plan-model)",
			snapOn.Session.Status.Provider, snapOn.Session.Status.Model, saved2.ProviderID)
	}
}
