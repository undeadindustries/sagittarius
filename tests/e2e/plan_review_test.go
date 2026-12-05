package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestE2E_MockPlanReviewLifecycle drives the full plan review cycle against a
// real daemon subprocess: write_file + present_plan -> plan_ready event ->
// plan/get -> plan/respond(feedback) -> revised present_plan ->
// plan/respond(proceed) -> session/snapshot role reconstruction.
func TestE2E_MockPlanReviewLifecycle(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)

	var (
		mu          sync.Mutex
		seenPrompts []string
	)
	writeToolChunk := func(w http.ResponseWriter, callID, name string, args map[string]any) {
		rawArgs, _ := json.Marshal(args)
		chunk, _ := json.Marshal(map[string]any{
			"id":     "c-" + callID,
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"index": 0,
						"id":    callID,
						"type":  "function",
						"function": map[string]any{
							"name":      name,
							"arguments": string(rawArgs),
						},
					}},
				},
				"finish_reason": "tool_calls",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	writeTextChunk := func(w http.ResponseWriter, text string) {
		chunk, _ := json.Marshal(map[string]any{
			"id":     "c-txt",
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"role": "assistant", "content": text},
				"finish_reason": "stop",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data":   []map[string]any{{"id": mockModel, "object": "model"}},
			})
			return
		}
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Name    string          `json:"name"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)

		// Find the latest non-tool user message and count tool messages after it.
		lastUserIdx := -1
		lastUser := ""
		for i, m := range body.Messages {
			if m.Role == "user" {
				lastUserIdx = i
				var s string
				if err := json.Unmarshal(m.Content, &s); err == nil {
					lastUser = s
				} else {
					lastUser = string(m.Content)
				}
			}
		}
		toolsSinceUser := 0
		for i := lastUserIdx + 1; i < len(body.Messages); i++ {
			if body.Messages[i].Role == "tool" {
				toolsSinceUser++
			}
		}

		if lastUser != "" && !strings.HasPrefix(lastUser, "First user request:") {
			mu.Lock()
			seenPrompts = append(seenPrompts, lastUser)
			mu.Unlock()
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		switch {
		case strings.HasPrefix(lastUser, "Proceed with plan:"):
			writeTextChunk(w, "Implemented the plan.")
		case strings.HasPrefix(lastUser, "Feedback on plan:"):
			switch toolsSinceUser {
			case 0:
				writeToolChunk(w, "call-write-v2", "write_file", map[string]any{
					"file_path": "docs/plans/flag.md",
					"content":   "# Add Version Flag\n\n## Goal\n\nAdd --version and -v.\n",
				})
			case 1:
				writeToolChunk(w, "call-present-v2", "present_plan", map[string]any{
					"path":    "docs/plans/flag.md",
					"title":   "Add Version Flag",
					"summary": "Adds --version and -v alias.",
				})
			default:
				writeTextChunk(w, "Updated the plan based on your comments.")
			}
		case strings.Contains(lastUser, "version flag"):
			switch toolsSinceUser {
			case 0:
				writeToolChunk(w, "call-write-v1", "write_file", map[string]any{
					"file_path": "docs/plans/flag.md",
					"content":   "# Add Version Flag\n\n## Goal\n\nAdd --version.\n",
				})
			case 1:
				writeToolChunk(w, "call-present-v1", "present_plan", map[string]any{
					"path":    "docs/plans/flag.md",
					"title":   "Add Version Flag",
					"summary": "Adds --version flag.",
				})
			default:
				writeTextChunk(w, "Plan is ready for your review.")
			}
		default:
			writeTextChunk(w, "ok")
		}
	}))
	t.Cleanup(srv.Close)

	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()
	sockDir, err := os.MkdirTemp("", "sag-e2e-plan-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	env := append(mockEnv(home, ""), "SAGITTARIUS_DAEMON_SOCKET="+sockPath)
	daemonCtx, daemonCancel := context.WithCancel(context.Background())
	daemonCmd := exec.CommandContext(daemonCtx, bin, "daemon", "run", "--socket", sockPath)
	daemonCmd.Dir = work
	daemonCmd.Env = env
	if err := daemonCmd.Start(); err != nil {
		daemonCancel()
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = invoke(t, bin, work, env, "daemon", "stop", "--socket", sockPath)
		daemonCancel()
		_ = daemonCmd.Wait()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var cli *client.Client
	dialDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(dialDeadline) {
		var dErr error
		cli, dErr = client.Dial(ctx, sockPath)
		if dErr == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if cli == nil {
		t.Fatalf("daemon socket %s did not become ready in time", sockPath)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "e2e-plan", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: work, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	var (
		evMu      sync.Mutex
		planCards []protocol.PlanCard
		turnDones = make(chan string, 8)
	)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventPlanReady && ev.Plan != nil {
			evMu.Lock()
			planCards = append(planCards, *ev.Plan)
			evMu.Unlock()
		}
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

	// Switch to plan mode.
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: sess.SessionID, Path: []string{"mode"}, Args: "plan",
	}); err != nil {
		t.Fatalf("/mode plan: %v", err)
	}

	waitTurn := func(label string) {
		t.Helper()
		select {
		case <-turnDones:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s turn_done", label)
		}
	}

	// Turn 1: model writes plan and calls present_plan.
	if _, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Plan adding a version flag."},
	}); err != nil {
		t.Fatalf("Prompt turn 1: %v", err)
	}
	waitTurn("initial plan")

	evMu.Lock()
	gotCards1 := len(planCards)
	evMu.Unlock()
	if gotCards1 != 1 {
		t.Fatalf("expected 1 plan_ready event after turn 1, got %d", gotCards1)
	}

	// plan/get reads the written plan.
	doc, err := cli.PlanGet(ctx, sess.SessionID, "docs/plans/flag.md")
	if err != nil {
		t.Fatalf("PlanGet: %v", err)
	}
	if !strings.Contains(doc.Content, "Add --version.") {
		t.Fatalf("unexpected plan content: %q", doc.Content)
	}

	// Turn 2: plan/respond feedback with 2 comments stays in plan mode and triggers second present_plan.
	fbRes, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID,
		Path:      "docs/plans/flag.md",
		Action:    "feedback",
		Comments: []protocol.PlanComment{
			{HeadingTrail: "Add Version Flag › Goal", Quote: "Add --version.", Body: "Also support -v short alias."},
			{HeadingTrail: "Add Version Flag", Quote: "Goal", Body: "Mention unit tests."},
		},
	})
	if err != nil {
		t.Fatalf("PlanRespond(feedback): %v", err)
	}
	if fbRes.Mode != "plan" {
		t.Fatalf("feedback switched mode to %q, want plan", fbRes.Mode)
	}
	waitTurn("feedback revision")

	evMu.Lock()
	gotCards2 := len(planCards)
	evMu.Unlock()
	if gotCards2 != 2 {
		t.Fatalf("expected 2 plan_ready events after feedback turn, got %d", gotCards2)
	}

	// Turn 3: plan/respond proceed switches to agent mode.
	procRes, err := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: sess.SessionID,
		Path:      "docs/plans/flag.md",
		Action:    "proceed",
		Comments:  []protocol.PlanComment{{HeadingTrail: "Goal", Body: "Keep output single-line."}},
	})
	if err != nil {
		t.Fatalf("PlanRespond(proceed): %v", err)
	}
	if procRes.Mode != "agent" {
		t.Fatalf("proceed mode = %q, want agent", procRes.Mode)
	}
	waitTurn("proceed implementation")

	// Verify feedback quotes reached the provider.
	mu.Lock()
	allPrompts := strings.Join(seenPrompts, "\n---\n")
	mu.Unlock()
	for _, want := range []string{"Also support -v short alias.", "Mention unit tests.", "Keep output single-line."} {
		if !strings.Contains(allPrompts, want) {
			t.Errorf("provider never received comment %q", want)
		}
	}

	// Verify session/snapshot reconstructs plan, plan_feedback, plan, plan_proceed in order.
	snap, err := cli.SessionSnapshot(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	var planRoles []string
	for _, entry := range snap.Transcript {
		if strings.HasPrefix(entry.Role, "plan") {
			planRoles = append(planRoles, entry.Role)
		}
	}
	wantRoles := []string{"plan", "plan_feedback", "plan", "plan_proceed"}
	if strings.Join(planRoles, ",") != strings.Join(wantRoles, ",") {
		t.Fatalf("snapshot plan roles = %v, want %v (full transcript: %+v)", planRoles, wantRoles, snap.Transcript)
	}
}
