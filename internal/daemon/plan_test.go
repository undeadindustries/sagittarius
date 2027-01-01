package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestBuildSnapshotTranscriptPlans(t *testing.T) {
	t.Parallel()

	feedbackText, err := planflow.FeedbackPrompt(
		planflow.Card{Path: "docs/plans/a.md", Title: "Plan A"},
		[]planflow.Comment{{HeadingTrail: "Goal", Quote: "old", Body: "change it"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	proceedText, err := planflow.ProceedPrompt(
		planflow.Card{Path: "docs/plans/a.md", Title: "Plan A"},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	hist := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "plan feature A"}}},
		{
			Role: provider.RoleModel,
			Parts: []provider.Part{
				{Text: "Drafted the plan."},
				{FunctionCall: &provider.ToolCall{
					ID:   "call-ok",
					Name: tools.PresentPlanToolName,
					Args: map[string]any{"path": "docs/plans/a.md", "title": "Plan A", "summary": "Summary A"},
				}},
				{FunctionCall: &provider.ToolCall{
					ID:   "call-fail",
					Name: tools.PresentPlanToolName,
					Args: map[string]any{"path": "docs/plans/missing.md", "title": "Bad", "summary": "Bad"},
				}},
			},
		},
		{
			Role: provider.RoleUser,
			Parts: []provider.Part{
				{FunctionResponse: &provider.FunctionResponse{
					CallID:   "call-ok",
					Name:     tools.PresentPlanToolName,
					Response: map[string]any{"status": "presented", "path": "docs/plans/a.md", "title": "Plan A", "summary": "Summary A"},
				}},
				{FunctionResponse: &provider.FunctionResponse{
					CallID:   "call-fail",
					Name:     tools.PresentPlanToolName,
					Response: map[string]any{"error": "plan file not found"},
				}},
			},
		},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: feedbackText}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: proceedText}}},
	}

	got := buildSnapshotTranscript(hist)
	if len(got) != 5 {
		t.Fatalf("len(transcript) = %d, want 5: %+v", len(got), got)
	}
	if got[0].Role != "user" || got[1].Role != "assistant" {
		t.Fatalf("unexpected leading roles: %+v", got[:2])
	}
	if got[2].Role != "plan" || got[2].Plan == nil || got[2].Plan.Path != "docs/plans/a.md" || got[2].Plan.Summary != "Summary A" {
		t.Fatalf("expected succeeded plan entry at [2], got %+v", got[2])
	}
	if got[3].Role != "plan_feedback" || got[3].Plan == nil || got[3].Plan.Comments != 1 {
		t.Fatalf("expected plan_feedback entry at [3], got %+v", got[3])
	}
	if got[4].Role != "plan_proceed" || got[4].Plan == nil || got[4].Plan.Comments != 0 {
		t.Fatalf("expected plan_proceed entry at [4], got %+v", got[4])
	}
}

func TestPlanGetAndRespondRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	var (
		reqMu       sync.Mutex
		seenPrompts []string
	)
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"id": "mock-plan"}},
			})
			return
		}
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for i := len(body.Messages) - 1; i >= 0; i-- {
			if body.Messages[i].Role != "user" {
				continue
			}
			switch v := body.Messages[i].Content.(type) {
			case string:
				reqMu.Lock()
				seenPrompts = append(seenPrompts, v)
				reqMu.Unlock()
			case []any:
				var parts []string
				for _, item := range v {
					if m, ok := item.(map[string]any); ok {
						if txt, ok := m["text"].(string); ok {
							parts = append(parts, txt)
						}
					}
				}
				if len(parts) > 0 {
					reqMu.Lock()
					seenPrompts = append(seenPrompts, strings.Join(parts, "\n"))
					reqMu.Unlock()
				}
			}
			break
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		chunk, _ := json.Marshal(map[string]any{
			"id":     "c-plan",
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"role": "assistant", "content": "acknowledged"},
				"finish_reason": "stop",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(llm.Close)

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	workDir := t.TempDir()
	plansDir := filepath.Join(workDir, tools.PlansDirRelative)
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "alpha.md"), []byte("# Alpha Plan\n\nBody text.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bigContent := "# Big Plan\n\n" + strings.Repeat("a", planflow.MaxPlanViewBytes+1024)
	if err := os.WriteFile(filepath.Join(plansDir, "big.md"), []byte(bigContent), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "plan-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if _, err := cli.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: workDir})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	prep, err := cli.OnboardingPrepare(ctx, protocol.OnboardingPrepareParams{
		SessionID: sess.SessionID,
		Kind:      "custom",
		BaseURL:   llm.URL + "/v1",
		APIKey:    "test-key",
	})
	if err != nil {
		t.Fatalf("OnboardingPrepare: %v", err)
	}
	if _, err := cli.OnboardingComplete(ctx, protocol.OnboardingCompleteParams{
		SessionID:  sess.SessionID,
		ProviderID: prep.ProviderID,
		Model:      "mock-plan",
	}); err != nil {
		t.Fatalf("OnboardingComplete: %v", err)
	}

	var (
		evMu      sync.Mutex
		events    []protocol.Event
		turnDones = make(chan string, 4)
	)
	cli.OnEvent(func(ev protocol.Event) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
		if ev.Type == protocol.EventTurnDone {
			select {
			case turnDones <- ev.TurnID:
			default:
			}
		}
	})
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	// Switch into plan mode first.
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{SessionID: sess.SessionID, Path: []string{"mode"}, Args: "plan"}); err != nil {
		t.Fatalf("/mode plan: %v", err)
	}

	// 1. plan/get happy path (legacy docs/plans compatibility).
	gotPlan, err := cli.PlanGet(ctx, sess.SessionID, "docs/plans/alpha.md")
	if err != nil {
		t.Fatalf("PlanGet: %v", err)
	}
	if gotPlan.Title != "Alpha Plan" || gotPlan.Path != "docs/plans/alpha.md" || gotPlan.Truncated {
		t.Fatalf("unexpected PlanGet result: %+v", gotPlan)
	}

	// 1b. plan/save + plan/get round-trip into active global plans dir.
	savedGlobal, err := cli.PlanSave(ctx, protocol.PlanSaveParams{
		SessionID: sess.SessionID,
		Path:      "global-plan.md",
		Content:   "# Global Home Plan\n\nStored under global plans dir.\n",
	})
	if err != nil {
		t.Fatalf("PlanSave(global): %v", err)
	}
	if savedGlobal.Title != "Global Home Plan" || !strings.HasSuffix(savedGlobal.Path, "/global-plan.md") {
		t.Fatalf("unexpected PlanSave result: %+v", savedGlobal)
	}
	readGlobal, err := cli.PlanGet(ctx, sess.SessionID, savedGlobal.Path)
	if err != nil {
		t.Fatalf("PlanGet(global): %v", err)
	}
	if readGlobal.Content != "# Global Home Plan\n\nStored under global plans dir.\n" {
		t.Fatalf("PlanGet(global) content = %q", readGlobal.Content)
	}
	// plan/save rejects creating a new file in legacy docs/plans/ and traversal paths.
	if _, err := cli.PlanSave(ctx, protocol.PlanSaveParams{
		SessionID: sess.SessionID,
		Path:      "docs/plans/brand-new.md",
		Content:   "# Disallowed",
	}); err == nil {
		t.Error("PlanSave should reject creating a new file under legacy docs/plans/")
	}
	if _, err := cli.PlanSave(ctx, protocol.PlanSaveParams{
		SessionID: sess.SessionID,
		Path:      "../escape.md",
		Content:   "# Escape",
	}); err == nil {
		t.Error("PlanSave should reject traversal path")
	}

	// 2. plan/get traversal + missing file rejected.
	if _, err := cli.PlanGet(ctx, sess.SessionID, "../secret.md"); err == nil {
		t.Error("PlanGet should reject traversal path")
	}
	if _, err := cli.PlanGet(ctx, sess.SessionID, "docs/plans/missing.md"); err == nil {
		t.Error("PlanGet should reject missing plan")
	}

	// 3. plan/get truncates oversized file.
	gotBig, err := cli.PlanGet(ctx, sess.SessionID, "docs/plans/big.md")
	if err != nil {
		t.Fatalf("PlanGet(big): %v", err)
	}
	if !gotBig.Truncated || len(gotBig.Content) > planflow.MaxPlanViewBytes {
		t.Errorf("expected Truncated=true and len<=%d, got truncated=%v len=%d",
			planflow.MaxPlanViewBytes, gotBig.Truncated, len(gotBig.Content))
	}

	// 4. plan/respond rejects invalid action, empty feedback, and over-cap comments.
	if _, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID, Path: "docs/plans/alpha.md", Action: "unknown",
	}); err == nil {
		t.Error("expected error for unknown action")
	}
	if _, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID, Path: "docs/plans/alpha.md", Action: planflow.ActionFeedback,
	}); err == nil {
		t.Error("expected error for feedback with 0 comments")
	}
	overCap := make([]protocol.PlanComment, planflow.MaxComments+1)
	for i := range overCap {
		overCap[i] = protocol.PlanComment{Body: "x"}
	}
	if _, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID, Path: "docs/plans/alpha.md", Action: planflow.ActionFeedback, Comments: overCap,
	}); err == nil {
		t.Error("expected error for > MaxComments")
	}

	// 5. plan/respond feedback keeps plan mode and includes comment quotes.
	fbRes, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID,
		Path:      "docs/plans/alpha.md",
		Action:    planflow.ActionFeedback,
		Comments: []protocol.PlanComment{
			{HeadingTrail: "Alpha Plan", Quote: "Body text.", Body: "Expand verification section."},
			{HeadingTrail: "Alpha Plan", Quote: "Alpha", Body: "Add rollback step."},
		},
	})
	if err != nil {
		t.Fatalf("PlanRespond(feedback): %v", err)
	}
	if fbRes.Mode != "plan" || fbRes.TurnID == "" {
		t.Fatalf("feedback response = %+v, want mode=plan and non-empty turnID", fbRes)
	}
	select {
	case <-turnDones:
	case <-ctx.Done():
		t.Fatal("timed out waiting for feedback turn_done")
	}

	// 6. plan/respond proceed switches mode to agent.
	procRes, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID,
		Path:      "docs/plans/alpha.md",
		Action:    planflow.ActionProceed,
		Comments:  []protocol.PlanComment{{HeadingTrail: "Alpha Plan", Body: "Keep it minimal."}},
	})
	if err != nil {
		t.Fatalf("PlanRespond(proceed): %v", err)
	}
	if procRes.Mode != "agent" || procRes.TurnID == "" {
		t.Fatalf("proceed response = %+v, want mode=agent and non-empty turnID", procRes)
	}
	select {
	case <-turnDones:
	case <-ctx.Done():
		t.Fatal("timed out waiting for proceed turn_done")
	}

	// Verify both prompts reached the provider with the comments intact
	// (ignoring any background session-summary prompt).
	reqMu.Lock()
	promptsCopy := append([]string(nil), seenPrompts...)
	reqMu.Unlock()
	var sawFeedbackPrompt, sawProceedPrompt bool
	for _, p := range promptsCopy {
		if strings.HasPrefix(p, "Feedback on plan: Alpha Plan") && strings.Contains(p, "Expand verification section.") {
			sawFeedbackPrompt = true
		}
		if strings.HasPrefix(p, "Proceed with plan: Alpha Plan") && strings.Contains(p, "Keep it minimal.") {
			sawProceedPrompt = true
		}
	}
	if !sawFeedbackPrompt || !sawProceedPrompt {
		t.Errorf("provider did not receive both plan prompts (feedback=%v proceed=%v): %q",
			sawFeedbackPrompt, sawProceedPrompt, promptsCopy)
	}

	// Verify snapshot reconstructs plan_feedback and plan_proceed roles.
	snap, err := cli.SessionSnapshot(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	var sawFeedback, sawProceed bool
	for _, entry := range snap.Transcript {
		if entry.Role == "plan_feedback" && entry.Plan != nil && entry.Plan.Comments == 2 {
			sawFeedback = true
		}
		if entry.Role == "plan_proceed" && entry.Plan != nil && entry.Plan.Comments == 1 {
			sawProceed = true
		}
	}
	if !sawFeedback || !sawProceed {
		t.Errorf("snapshot missing plan chips (feedback=%v proceed=%v): %+v", sawFeedback, sawProceed, snap.Transcript)
	}

	// Verify live scrollback events carried the plan chip metadata.
	evMu.Lock()
	evsCopy := append([]protocol.Event(nil), events...)
	evMu.Unlock()
	var evFeedback, evProceed bool
	for _, ev := range evsCopy {
		if ev.Type == protocol.EventScrollback && ev.ScrollbackRole == "plan_feedback" && ev.Plan != nil {
			evFeedback = true
		}
		if ev.Type == protocol.EventScrollback && ev.ScrollbackRole == "plan_proceed" && ev.Plan != nil {
			evProceed = true
		}
	}
	if !evFeedback || !evProceed {
		t.Errorf("live events missing plan scrollback chips (feedback=%v proceed=%v)", evFeedback, evProceed)
	}
}

func TestPlanBusyAndDrainingGuards(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	inStream := make(chan struct{}, 2)
	releaseStream := make(chan struct{})
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"mock-plan"}]}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case inStream <- struct{}{}:
		default:
		}
		select {
		case <-releaseStream:
		case <-r.Context().Done():
			return
		}
		chunk, _ := json.Marshal(map[string]any{
			"id":     "c-busy",
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"role": "assistant", "content": "done"},
				"finish_reason": "stop",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(llm.Close)

	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	workDir := t.TempDir()
	plansDir := filepath.Join(workDir, tools.PlansDirRelative)
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "alpha.md"), []byte("# Alpha Plan\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "plan-guard-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if _, err := cli.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	sessBusy, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: workDir})
	if err != nil {
		t.Fatalf("SessionNew(busy): %v", err)
	}
	prep, err := cli.OnboardingPrepare(ctx, protocol.OnboardingPrepareParams{
		SessionID: sessBusy.SessionID,
		Kind:      "custom",
		BaseURL:   llm.URL + "/v1",
		APIKey:    "test-key",
	})
	if err != nil {
		t.Fatalf("OnboardingPrepare: %v", err)
	}
	if _, err := cli.OnboardingComplete(ctx, protocol.OnboardingCompleteParams{
		SessionID:  sessBusy.SessionID,
		ProviderID: prep.ProviderID,
		Model:      "mock-plan",
	}); err != nil {
		t.Fatalf("OnboardingComplete: %v", err)
	}

	sessIdle, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: workDir})
	if err != nil {
		t.Fatalf("SessionNew(idle): %v", err)
	}

	var (
		evMu      sync.Mutex
		events    []protocol.Event
		turnDones = make(chan string, 4)
	)
	cli.OnEvent(func(ev protocol.Event) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
		if ev.Type == protocol.EventTurnDone {
			select {
			case turnDones <- ev.TurnID:
			default:
			}
		}
	})
	if _, err := cli.SessionAttach(ctx, sessBusy.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(busy): %v", err)
	}
	if _, err := cli.SessionAttach(ctx, sessIdle.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(idle): %v", err)
	}

	for _, sid := range []string{sessBusy.SessionID, sessIdle.SessionID} {
		if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{SessionID: sid, Path: []string{"mode"}, Args: "plan"}); err != nil {
			t.Fatalf("/mode plan (%s): %v", sid, err)
		}
	}

	// Start a streaming turn in sessBusy so it is mid-flight.
	if _, err := cli.Prompt(ctx, sessBusy.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText, Text: "draft plan",
	}}); err != nil {
		t.Fatalf("Prompt(busy): %v", err)
	}
	select {
	case <-inStream:
	case <-ctx.Done():
		t.Fatal("timed out waiting for streaming turn to start")
	}

	// 1. /proceed via ops/invoke during an active plan turn MUST fail with
	// TurnInProgress without switching sessBusy out of plan mode or emitting a chip.
	_, err = cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: sessBusy.SessionID,
		Path:      []string{"proceed"},
		Args:      "docs/plans/alpha.md",
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeTurnInProgress) {
		t.Fatalf("OpsInvoke(/proceed) while busy err = %v, want ErrCodeTurnInProgress", err)
	}
	snapBusy, err := cli.SessionSnapshot(ctx, sessBusy.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot(busy): %v", err)
	}
	if snapBusy.Session.Mode != "plan" {
		t.Errorf("busy session mode escalated to %q during active turn, want plan", snapBusy.Session.Mode)
	}

	// 2. PlanRespond(proceed) while busy also fails with TurnInProgress and stays in plan mode.
	_, err = cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sessBusy.SessionID,
		Path:      "docs/plans/alpha.md",
		Action:    planflow.ActionProceed,
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeTurnInProgress) {
		t.Fatalf("PlanRespond(proceed) while busy err = %v, want ErrCodeTurnInProgress", err)
	}

	// 3. Put daemon into whenIdle draining while sessBusy is still in flight;
	// sessIdle is idle, so PlanRespond and /proceed on sessIdle hit the draining
	// gate and must preserve plan mode without emitting any scrollback chip.
	sd, err := cli.DaemonShutdown(ctx, true)
	if err != nil {
		t.Fatalf("DaemonShutdown(whenIdle): %v", err)
	}
	if sd.ShuttingDown || !sd.RestartPending {
		t.Fatalf("DaemonShutdown(whenIdle) = %+v, want RestartPending=true", sd)
	}

	_, err = cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sessIdle.SessionID,
		Path:      "docs/plans/alpha.md",
		Action:    planflow.ActionProceed,
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeDaemonDraining) {
		t.Fatalf("PlanRespond while draining err = %v, want ErrCodeDaemonDraining", err)
	}
	_, err = cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: sessIdle.SessionID,
		Path:      []string{"proceed"},
		Args:      "docs/plans/alpha.md",
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeDaemonDraining) {
		t.Fatalf("OpsInvoke(/proceed) while draining err = %v, want ErrCodeDaemonDraining", err)
	}
	snapIdle, err := cli.SessionSnapshot(ctx, sessIdle.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot(idle): %v", err)
	}
	if snapIdle.Session.Mode != "plan" {
		t.Errorf("draining session mode mutated to %q, want plan", snapIdle.Session.Mode)
	}

	// Neither session may have emitted a phantom plan_proceed or plan_feedback chip.
	evMu.Lock()
	for _, ev := range events {
		if ev.Type == protocol.EventScrollback && (ev.ScrollbackRole == "plan_proceed" || ev.ScrollbackRole == "plan_feedback") {
			t.Errorf("unexpected phantom plan chip emitted on rejected request: %+v", ev)
		}
	}
	evMu.Unlock()

	close(releaseStream)
	select {
	case <-turnDones:
	case <-ctx.Done():
		t.Fatal("timed out waiting for in-flight turn to finish")
	}
}

func TestProxiedMethodStartsTurn(t *testing.T) {
	t.Parallel()
	if !proxiedMethodStartsTurn(protocol.MethodSessionPrompt, nil) {
		t.Error("session/prompt must be classified as starting a turn")
	}
	if !proxiedMethodStartsTurn(protocol.MethodPlanRespond, nil) {
		t.Error("plan/respond must be classified as starting a turn")
	}
	if !proxiedMethodStartsTurn(protocol.MethodOpsInvoke, []string{"proceed"}) {
		t.Error("ops/invoke [proceed] must be classified as starting a turn")
	}
	if proxiedMethodStartsTurn(protocol.MethodOpsInvoke, []string{"mode"}) {
		t.Error("ops/invoke [mode] must not be blocked by turn-draining check")
	}
	if proxiedMethodStartsTurn(protocol.MethodPlanGet, nil) {
		t.Error("plan/get is read-only and must not be blocked by turn-draining check")
	}
}

func TestPlanRespondModelSelectionAndGuards(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var (
		reqMu      sync.Mutex
		seenModels []string
	)
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "plan-model"},
					{"id": "agent-mode-model"},
					{"id": "override-model"},
					{"id": "no-tools-model"},
				},
			})
			return
		}
		var body struct {
			Model string `json:"model"`
			Tools []any  `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		// Main agent execution turns always send client-side tool declarations,
		// distinguishing them cleanly from background auto-title requests.
		if len(body.Tools) > 0 {
			reqMu.Lock()
			seenModels = append(seenModels, body.Model)
			reqMu.Unlock()
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		chunk, _ := json.Marshal(map[string]any{
			"id":     "c-model",
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(llm.Close)

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	workDir := t.TempDir()
	plansDir := filepath.Join(workDir, tools.PlansDirRelative)
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "beta.md"), []byte("# Beta Plan\n\nSteps.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "plan-model-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if _, err := cli.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: workDir})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	// Configure primary custom provider with three curated models.
	prepA, err := cli.OnboardingPrepare(ctx, protocol.OnboardingPrepareParams{
		SessionID: sess.SessionID,
		Kind:      "custom",
		BaseURL:   llm.URL + "/v1",
		APIKey:    "test-key-a",
	})
	if err != nil {
		t.Fatalf("OnboardingPrepare(A): %v", err)
	}
	if _, err := cli.OnboardingComplete(ctx, protocol.OnboardingCompleteParams{
		SessionID:  sess.SessionID,
		ProviderID: prepA.ProviderID,
		Model:      "plan-model",
	}); err != nil {
		t.Fatalf("OnboardingComplete(A): %v", err)
	}
	if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
		SessionID:  sess.SessionID,
		ProviderID: prepA.ProviderID,
		Models:     []string{"plan-model", "agent-mode-model", "override-model"},
		Scope:      "global",
	}); err != nil {
		t.Fatalf("ProvidersCurate(A): %v", err)
	}

	// Add a second custom provider with enableTools=false.
	provB, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
		SessionID:    sess.SessionID,
		ProviderID:   "notools",
		DisplayName:  "NoTools",
		BaseURL:      llm.URL + "/v1",
		WireFormat:   "openai-chat",
		DefaultModel: "no-tools-model",
		APIKey:       "test-key-b",
		Scope:        "global",
		IsNew:        true,
	})
	if err != nil {
		t.Fatalf("ProvidersSaveCustom(NoTools): %v", err)
	}
	if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
		SessionID:  sess.SessionID,
		ProviderID: provB.ProviderID,
		Models:     []string{"no-tools-model"},
		Scope:      "global",
	}); err != nil {
		t.Fatalf("ProvidersCurate(B): %v", err)
	}
	if _, err := cli.ProvidersSetting(ctx, protocol.ProvidersSettingParams{
		SessionID:  sess.SessionID,
		ProviderID: provB.ProviderID,
		Key:        "enableTools",
		Value:      "false",
		Scope:      "global",
	}); err != nil {
		t.Fatalf("ProvidersSetting(enableTools=false): %v", err)
	}

	// Configure distinct plan and agent mode overrides on Provider A.
	if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
		SessionID:  sess.SessionID,
		Target:     "modes",
		Slot:       "plan",
		ProviderID: prepA.ProviderID,
		Model:      "plan-model",
		Scope:      "global",
	}); err != nil {
		t.Fatalf("ModesSet(plan): %v", err)
	}
	if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
		SessionID:  sess.SessionID,
		Target:     "modes",
		Slot:       "agent",
		ProviderID: prepA.ProviderID,
		Model:      "agent-mode-model",
		Scope:      "global",
	}); err != nil {
		t.Fatalf("ModesSet(agent): %v", err)
	}

	turnDones := make(chan string, 4)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case turnDones <- ev.TurnID:
			default:
			}
		}
	})
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	// Switch to plan mode (live model becomes plan-model).
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{SessionID: sess.SessionID, Path: []string{"mode"}, Args: "plan"}); err != nil {
		t.Fatalf("/mode plan: %v", err)
	}

	// 1. ModelsList exposes true ModeAgent target and per-model ToolsEnabled.
	ml, err := cli.ModelsList(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("ModelsList: %v", err)
	}
	if ml.AgentTargetProviderID != prepA.ProviderID || ml.AgentTargetModel != "agent-mode-model" || !ml.AgentTargetFromMode {
		t.Fatalf("ModelsList agent target = (%q, %q, fromMode=%v), want (%q, %q, true)",
			ml.AgentTargetProviderID, ml.AgentTargetModel, ml.AgentTargetFromMode, prepA.ProviderID, "agent-mode-model")
	}
	foundA, foundB := false, false
	for _, m := range ml.Models {
		if m.ProviderID == prepA.ProviderID && m.Model == "override-model" {
			foundA = true
			if !m.ToolsEnabled {
				t.Errorf("provider A override-model ToolsEnabled = false, want true")
			}
		}
		if m.ProviderID == provB.ProviderID && m.Model == "no-tools-model" {
			foundB = true
			if m.ToolsEnabled {
				t.Errorf("provider B no-tools-model ToolsEnabled = true, want false")
			}
		}
	}
	if !foundA || !foundB {
		t.Fatalf("expected both providers in ModelsList (foundA=%v foundB=%v): %+v", foundA, foundB, ml.Models)
	}

	// 2. Feedback with providerId/model is rejected.
	if _, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID:  sess.SessionID,
		Path:       "docs/plans/beta.md",
		Action:     planflow.ActionFeedback,
		Comments:   []protocol.PlanComment{{Body: "fix"}},
		ProviderID: prepA.ProviderID,
		Model:      "override-model",
	}); err == nil {
		t.Error("expected error when passing providerId/model on feedback action")
	}

	// 3. Durable /readonly rejects proceed before switching out of plan mode.
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{SessionID: sess.SessionID, Path: []string{"readonly", "on"}}); err != nil {
		t.Fatalf("/readonly on: %v", err)
	}
	if _, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID,
		Path:      "docs/plans/beta.md",
		Action:    planflow.ActionProceed,
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("PlanRespond(proceed) while readonly err = %v, want read-only error", err)
	}
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{SessionID: sess.SessionID, Path: []string{"readonly", "off"}}); err != nil {
		t.Fatalf("/readonly off: %v", err)
	}

	// 4. Selecting a provider with enableTools=false is rejected without leaving plan mode.
	if _, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID:  sess.SessionID,
		Path:       "docs/plans/beta.md",
		Action:     planflow.ActionProceed,
		ProviderID: provB.ProviderID,
		Model:      "no-tools-model",
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "tools disabled") {
		t.Fatalf("PlanRespond(proceed, tools=false) err = %v, want tools disabled error", err)
	}
	snapAfterReject, err := cli.SessionSnapshot(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if snapAfterReject.Session.Mode != "plan" {
		t.Fatalf("mode after rejected tools=false proceed = %q, want plan", snapAfterReject.Session.Mode)
	}

	// 5. Explicit (providerId, model) overrides modes.agent for this session without mutating settings.json.
	procRes, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID:  sess.SessionID,
		Path:       "docs/plans/beta.md",
		Action:     planflow.ActionProceed,
		ProviderID: prepA.ProviderID,
		Model:      "override-model",
	})
	if err != nil {
		t.Fatalf("PlanRespond(proceed, override-model): %v", err)
	}
	if procRes.Mode != "agent" {
		t.Fatalf("procRes.Mode = %q, want agent", procRes.Mode)
	}
	select {
	case <-turnDones:
	case <-ctx.Done():
		t.Fatal("timed out waiting for override-model turn_done")
	}

	reqMu.Lock()
	if len(seenModels) != 1 || seenModels[0] != "override-model" {
		reqMu.Unlock()
		t.Fatalf("outbound model = %v, want [override-model]", seenModels)
	}
	reqMu.Unlock()

	// Verify settings.json was NOT rewritten with override-model.
	rawSettings, err := os.ReadFile(filepath.Join(home, ".sagittarius", "settings.json"))
	if err != nil {
		t.Fatalf("read global settings.json: %v", err)
	}
	if strings.Contains(string(rawSettings), `"model": "override-model"`) {
		t.Fatalf("one-off plan execution override leaked into settings.json:\n%s", string(rawSettings))
	}

	// 6. Returning to /mode plan clears the ephemeral override so a subsequent
	// default proceed uses modes.agent (agent-mode-model) again.
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{SessionID: sess.SessionID, Path: []string{"mode"}, Args: "plan"}); err != nil {
		t.Fatalf("/mode plan (second): %v", err)
	}
	ml2, err := cli.ModelsList(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("ModelsList (after returning to plan): %v", err)
	}
	if ml2.AgentTargetModel != "agent-mode-model" || !ml2.AgentTargetFromMode {
		t.Fatalf("ModelsList after returning to plan = (%q, fromMode=%v), want (agent-mode-model, true)",
			ml2.AgentTargetModel, ml2.AgentTargetFromMode)
	}
	if _, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID,
		Path:      "docs/plans/beta.md",
		Action:    planflow.ActionProceed,
	}); err != nil {
		t.Fatalf("PlanRespond(proceed, default): %v", err)
	}
	select {
	case <-turnDones:
	case <-ctx.Done():
		t.Fatal("timed out waiting for default agent-mode-model turn_done")
	}
	reqMu.Lock()
	if len(seenModels) != 2 || seenModels[1] != "agent-mode-model" {
		reqMu.Unlock()
		t.Fatalf("outbound models = %v, want [override-model agent-mode-model]", seenModels)
	}
	reqMu.Unlock()
}
