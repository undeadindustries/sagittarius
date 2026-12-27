package bubbletea

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestDismissResolvedPromptMatchesInteractionIDOutOfOrder(t *testing.T) {
	t.Parallel()

	m := newModel(ui.Options{NoColor: true}, metricsApp{}, nil)
	replyA := make(chan ui.ConfirmDecision, 1)
	replyB := make(chan ui.ConfirmDecision, 1)

	m.activateConfirm(ui.StreamEvent{
		Type:            ui.StreamToolConfirm,
		InteractionID:   "int-A",
		ToolName:        wireShell,
		ToolCallID:      "call-A",
		Text:            "echo member-a",
		ConfirmReply:    replyA,
		MemberName:      "coder",
		MirroredConfirm: true,
	})
	m.pendingConfirms = append(m.pendingConfirms, ui.StreamEvent{
		Type:            ui.StreamToolConfirm,
		InteractionID:   "int-B",
		ToolName:        wireShell,
		ToolCallID:      "call-B",
		Text:            "echo member-b",
		ConfirmReply:    replyB,
		MemberName:      "qa",
		MirroredConfirm: true,
	})

	// Resolving int-B out of order (e.g. from Desktop GUI) must splice int-B
	// from pendingConfirms without disturbing int-A on screen.
	m.dismissResolvedPrompt(ui.StreamEvent{
		Type:             ui.StreamPromptResolved,
		InteractionID:    "int-B",
		ResolvedDecision: ui.ConfirmOnce,
		Text:             "Approved in Desktop.",
	})

	if m.confirmInteractionID != "int-A" || m.confirmReply != replyA {
		t.Fatalf("active confirm after resolving int-B = (%q, %v), want (int-A, replyA)", m.confirmInteractionID, m.confirmReply)
	}
	if len(m.pendingConfirms) != 0 {
		t.Fatalf("pendingConfirms len = %d, want 0", len(m.pendingConfirms))
	}

	// Resolving int-A next settles the active card cleanly.
	m.dismissResolvedPrompt(ui.StreamEvent{
		Type:             ui.StreamPromptResolved,
		InteractionID:    "int-A",
		ResolvedDecision: ui.ConfirmDeny,
		Text:             "Denied on takeover.",
	})
	if m.confirmReply != nil || m.confirmInteractionID != "" || m.confirmCard != nil {
		t.Fatalf("expected active confirm to clear after int-A resolved, got id=%q reply=%v card=%v", m.confirmInteractionID, m.confirmReply, m.confirmCard)
	}
}
