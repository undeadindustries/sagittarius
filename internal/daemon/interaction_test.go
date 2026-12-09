package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func newInteractionTestSession(t *testing.T, timeout time.Duration, logBuf *bytes.Buffer) *managedSession {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ms := newManagedSession(sessionParams{
		eng:            &engine.Session{SessionID: "sess-test-1"},
		parentCtx:      t.Context(),
		logger:         logger,
		ringMaxEvents:  32,
		ringMaxBytes:   64 * 1024,
		confirmTimeout: timeout,
	})
	t.Cleanup(func() {
		if ms.cancel != nil {
			ms.cancel()
		}
	})
	return ms
}

func latestInteractionEvent(t *testing.T, ms *managedSession, wantType string) protocol.Event {
	t.Helper()
	events, _, _ := ms.ring.ReplayAfter(0)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == wantType {
			return events[i]
		}
	}
	t.Fatalf("event %q not found in ring (%d events)", wantType, len(events))
	return protocol.Event{}
}

func TestManagedSessionConfirmDefaultNoTimeoutWaitsUntilReply(t *testing.T) {
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	synctest.Test(t, func(t *testing.T) {
		var logBuf bytes.Buffer
		ms := newInteractionTestSession(t, 0, &logBuf)

		turnCtx, turnCancel := context.WithCancel(t.Context())
		defer turnCancel()

		replyCh := make(chan ui.ConfirmDecision, 1)
		secretDiff := "@@ -1 +1 @@\n-SUPER_SECRET_DIFF_LINE\n+REPLACED"
		secretSummary := "Edit secret/file.py with SECRET_ARG_VALUE"

		ms.registerConfirmInteraction(turnCtx, "turn-1", ui.StreamEvent{
			Type:         ui.StreamToolConfirm,
			ToolName:     "edit",
			ToolCallID:   "call-1",
			Text:         secretSummary,
			Diff:         secretDiff,
			ConfirmReply: replyCh,
		})

		reqEv := latestInteractionEvent(t, ms, protocol.EventInteractionRequest)
		if reqEv.Interaction == nil {
			t.Fatal("missing Interaction payload on interaction_request")
		}
		if reqEv.Interaction.Deadline != "" {
			t.Fatalf("Deadline = %q, want empty when ConfirmTimeout is 0", reqEv.Interaction.Deadline)
		}
		rawJSON, err := json.Marshal(reqEv.Interaction)
		if err != nil {
			t.Fatalf("json.Marshal(InteractionPayload): %v", err)
		}
		if bytes.Contains(rawJSON, []byte(`"deadline"`)) {
			t.Fatalf("marshaled payload contains deadline field when unset: %s", rawJSON)
		}

		// Advance virtual clock by 1 hour: default daemon sessions must never auto-deny.
		synctest.Sleep(time.Hour)
		synctest.Wait()

		select {
		case got := <-replyCh:
			t.Fatalf("confirm auto-resolved after 1h without timeout configured: %v", got)
		default:
		}
		if _, pending := ms.PendingInteractionKind(reqEv.Interaction.InteractionID); !pending {
			t.Fatal("interaction disappeared before user reply")
		}

		if err := ms.RespondInteraction(protocol.InteractionRespondParams{
			SessionID:     ms.id,
			InteractionID: reqEv.Interaction.InteractionID,
			Decision:      protocol.DecisionOnce,
			ClientID:      "sagittarius-desktop",
		}); err != nil {
			t.Fatalf("RespondInteraction: %v", err)
		}
		synctest.Wait()

		if got := <-replyCh; got != ui.ConfirmOnce {
			t.Fatalf("decision = %v, want ui.ConfirmOnce", got)
		}

		logs := logBuf.String()
		for _, wantSub := range []string{
			`msg="interaction requested"`,
			`session_id=sess-test-1`,
			`tool=edit`,
			`msg="interaction resolved"`,
			`decision=once`,
			`by=sagittarius-desktop`,
		} {
			if !strings.Contains(logs, wantSub) {
				t.Errorf("daemon log missing %q in:\n%s", wantSub, logs)
			}
		}
		for _, forbidden := range []string{"SUPER_SECRET_DIFF_LINE", "SECRET_ARG_VALUE"} {
			if strings.Contains(logs, forbidden) {
				t.Errorf("daemon log leaked tool text/diff (%q):\n%s", forbidden, logs)
			}
		}
	})
}

func TestManagedSessionConfirmConfiguredTimeoutProducesConfirmTimeout(t *testing.T) {
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	synctest.Test(t, func(t *testing.T) {
		var logBuf bytes.Buffer
		const timeout = 5 * time.Minute
		ms := newInteractionTestSession(t, timeout, &logBuf)

		turnCtx, turnCancel := context.WithCancel(t.Context())
		defer turnCancel()

		replyCh := make(chan ui.ConfirmDecision, 1)
		ms.registerConfirmInteraction(turnCtx, "turn-2", ui.StreamEvent{
			Type:         ui.StreamToolConfirm,
			ToolName:     "write_file",
			ToolCallID:   "call-2",
			Text:         "Write sword.py",
			ConfirmReply: replyCh,
		})

		reqEv := latestInteractionEvent(t, ms, protocol.EventInteractionRequest)
		if reqEv.Interaction == nil || reqEv.Interaction.Deadline == "" {
			t.Fatalf("Interaction = %+v, want non-empty Deadline when ConfirmTimeout > 0", reqEv.Interaction)
		}

		synctest.Sleep(timeout)
		synctest.Wait()

		if got := <-replyCh; got != ui.ConfirmTimeout {
			t.Fatalf("decision = %v, want ui.ConfirmTimeout", got)
		}

		resEv := latestInteractionEvent(t, ms, protocol.EventInteractionResolved)
		if resEv.Decision != protocol.DecisionDeny || resEv.AnsweredBy != "timeout" {
			t.Fatalf("interaction_resolved = %+v, want deny by timeout", resEv)
		}
		if !strings.Contains(logBuf.String(), `msg="interaction timed out"`) {
			t.Fatalf("expected interaction timed out log, got:\n%s", logBuf.String())
		}
	})
}

func TestManagedSessionTurnCancelResolvesPendingWithoutTimeout(t *testing.T) {
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	synctest.Test(t, func(t *testing.T) {
		var logBuf bytes.Buffer
		ms := newInteractionTestSession(t, 0, &logBuf)

		turnCtx, turnCancel := context.WithCancel(t.Context())
		confirmCh := make(chan ui.ConfirmDecision, 1)
		askCh := make(chan ui.AskAnswer, 1)

		ms.registerConfirmInteraction(turnCtx, "turn-3", ui.StreamEvent{
			Type:         ui.StreamToolConfirm,
			ToolName:     "edit",
			ToolCallID:   "call-3",
			ConfirmReply: confirmCh,
		})
		ms.registerAskInteraction(turnCtx, "turn-3", ui.StreamEvent{
			Type:        ui.StreamAskUser,
			AskQuestion: "SECRET_QUESTION_TEXT?",
			AskReply:    askCh,
		})

		turnCancel()
		synctest.Wait()

		if got := <-confirmCh; got != ui.ConfirmDeny {
			t.Fatalf("canceled confirm decision = %v, want ui.ConfirmDeny", got)
		}
		if got := <-askCh; got.Index != -1 || got.Text != "" {
			t.Fatalf("canceled ask answer = %+v, want skipped (-1, empty)", got)
		}

		logs := logBuf.String()
		if !strings.Contains(logs, `by=canceled`) {
			t.Fatalf("expected by=canceled in log, got:\n%s", logs)
		}
		if strings.Contains(logs, "SECRET_QUESTION_TEXT") {
			t.Fatalf("daemon log leaked ask question text:\n%s", logs)
		}
	})
}
