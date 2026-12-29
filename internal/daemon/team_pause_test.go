package daemon_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestTeamLeadPauseDrainsMemberPersistsAcrossDaemonRestartAndResumes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repoA, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	memberStarted := make(chan struct{}, 1)
	releaseMember := make(chan struct{})
	var mu sync.Mutex
	resumedSawRestartNote := false
	leadStep := 0

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodyStr := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if !strings.Contains(bodyStr, "team_send") && strings.Contains(bodyStr, "[MEMBER_INSPECT]") {
			select {
			case memberStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseMember:
			case <-r.Context().Done():
				return
			}
			writeSSETextDone(w, flusher, "Member finished inspection.")
			return
		}
		if !strings.Contains(bodyStr, "team_send") {
			writeSSETextDone(w, flusher, "Short title")
			return
		}
		{
			mu.Lock()
			leadStep++
			step := leadStep
			mu.Unlock()

			switch step {
			case 1:
				args, _ := json.Marshal(map[string]any{
					"name":           "lead-coder",
					"workspace_root": repoA,
					"mode":           "ask",
				})
				writeSSEToolCall(w, flusher, "c-create", "team_create_member", string(args))
				return
			case 2:
				args, _ := json.Marshal(map[string]any{
					"member_id": "lead-coder",
					"prompt":    "[MEMBER_INSPECT] Inspect repoA.",
					"wait":      true,
				})
				writeSSEToolCall(w, flusher, "c-send", "team_send", string(args))
				return
			default:
				if strings.Contains(bodyStr, "restarted while paused") {
					mu.Lock()
					resumedSawRestartNote = true
					mu.Unlock()
				}
				writeSSETextDone(w, flusher, "Resumed after restart and completed cleanly.")
				return
			}
		}
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	// --- Boot 1: start Team Lead, trigger pause mid-member-turn, let it drain ---
	srv1, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx1, cancel1 := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel1()
	cli1 := newTestDaemonClient(t, ctx1, srv1)
	if _, err := cli1.ProjectOpen(ctx1, repoA); err != nil {
		t.Fatal(err)
	}

	lead1, err := cli1.SessionNew(ctx1, protocol.SessionNewParams{
		Root: repoA,
		Mode: "team-lead",
		Yolo: true,
	})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if _, err := cli1.SessionAttach(ctx1, lead1.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	turnDonePaused := make(chan bool, 1)
	cli1.OnEvent(func(ev protocol.Event) {
		if ev.SessionID == lead1.SessionID && ev.Type == protocol.EventTurnDone {
			select {
			case turnDonePaused <- ev.Paused:
			default:
			}
		}
	})

	turnID, err := cli1.Prompt(ctx1, lead1.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Coordinate inspection"},
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	select {
	case <-memberStarted:
	case <-ctx1.Done():
		t.Fatal("timed out waiting for member turn to start")
	}

	pauseState, err := cli1.Pause(ctx1, lead1.SessionID, turnID, "rebooting laptop")
	if err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if pauseState != "pausing" {
		t.Fatalf("Pause state = %q, want %q", pauseState, "pausing")
	}

	// Let the in-flight member turn finish; Lead should park without a 3rd LLM call.
	close(releaseMember)

	select {
	case wasPaused := <-turnDonePaused:
		if !wasPaused {
			t.Fatal("expected EventTurnDone.Paused = true")
		}
	case <-ctx1.Done():
		t.Fatal("timed out waiting for paused turn_done")
	}

	snap1, err := cli1.SessionSnapshot(ctx1, lead1.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if snap1.Session.Status.Team == nil || snap1.Session.Status.Team.PauseState != "paused" {
		t.Fatalf("expected PauseState=paused, got %+v", snap1.Session.Status.Team)
	}

	// Simulate full OS reboot: shut down daemon 1 completely.
	_ = srv1.Close()

	// --- Boot 2: fresh daemon with new bootID on same SAGITTARIUS_HOME ---
	srv2, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv2.Close() }()
	ctx2, cancel2 := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel2()
	cli2 := newTestDaemonClient(t, ctx2, srv2)

	listed, err := cli2.SessionList(ctx2, "", "")
	if err != nil {
		t.Fatalf("SessionList after restart: %v", err)
	}
	foundColdPaused := false
	for _, s := range listed.Sessions {
		if s.SessionID == lead1.SessionID {
			if !s.IsPaused || !s.IsTeamLead {
				t.Fatalf("expected cold SessionSummary IsPaused=true IsTeamLead=true, got %+v", s)
			}
			foundColdPaused = true
		}
	}
	if !foundColdPaused {
		t.Fatalf("lead session %s missing from cold SessionList", lead1.SessionID)
	}

	resumedLead, err := cli2.SessionResume(ctx2, protocol.SessionResumeParams{
		Root: repoA,
		Ref:  lead1.SessionID,
	})
	if err != nil {
		t.Fatalf("SessionResume: %v", err)
	}
	if !resumedLead.IsPaused || resumedLead.Status.Team == nil || resumedLead.Status.Team.PauseState != "paused" {
		t.Fatalf("expected resumed handle to remain paused, got %+v", resumedLead.Status.Team)
	}
	if len(resumedLead.Status.Team.Members) != 1 || resumedLead.Status.Team.Members[0].Name != "lead-coder" {
		t.Fatalf("expected lead-coder re-attached after restart, got %+v", resumedLead.Status.Team.Members)
	}
	if _, err := cli2.SessionAttach(ctx2, resumedLead.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach boot2: %v", err)
	}

	resumedDone := make(chan bool, 1)
	cli2.OnEvent(func(ev protocol.Event) {
		if ev.SessionID == resumedLead.SessionID && ev.Type == protocol.EventTurnDone {
			select {
			case resumedDone <- ev.Paused:
			default:
			}
		}
	})

	if _, err := cli2.ResumePaused(ctx2, protocol.ResumePausedParams{
		SessionID: resumedLead.SessionID,
	}); err != nil {
		t.Fatalf("ResumePaused: %v", err)
	}

	select {
	case wasPaused := <-resumedDone:
		if wasPaused {
			t.Fatal("expected resumed turn to finish normally, not paused")
		}
	case <-ctx2.Done():
		t.Fatal("timed out waiting for resumed turn to finish")
	}

	mu.Lock()
	sawRestart := resumedSawRestartNote
	mu.Unlock()
	if !sawRestart {
		t.Fatal("expected resumed Team Lead prompt to include host/daemon restart note")
	}
}

func TestTeamLeadPauseEscalateToStopNow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repoA, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	memberStarted := make(chan struct{}, 1)
	var mu sync.Mutex
	leadStep := 0

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodyStr := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if !strings.Contains(bodyStr, "team_send") && strings.Contains(bodyStr, "[MEMBER_BLOCK]") {
			select {
			case memberStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		if !strings.Contains(bodyStr, "team_send") {
			writeSSETextDone(w, flusher, "Short title")
			return
		}
		{
			mu.Lock()
			leadStep++
			step := leadStep
			mu.Unlock()
			if step == 1 {
				args, _ := json.Marshal(map[string]any{"name": "coder", "workspace_root": repoA, "mode": "ask"})
				writeSSEToolCall(w, flusher, "c-1", "team_create_member", string(args))
				return
			}
			args, _ := json.Marshal(map[string]any{"member_id": "coder", "prompt": "[MEMBER_BLOCK] Block forever", "wait": true})
			writeSSEToolCall(w, flusher, "c-2", "team_send", string(args))
			return
		}
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repoA); err != nil {
		t.Fatal(err)
	}

	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{
		Root: repoA,
		Mode: "team-lead",
		Yolo: true,
	})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if _, err := cli.SessionAttach(ctx, lead.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	turnDone := make(chan bool, 1)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.SessionID == lead.SessionID && ev.Type == protocol.EventTurnDone {
			select {
			case turnDone <- ev.Paused:
			default:
			}
		}
	})

	turnID, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Start stuck member"},
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	select {
	case <-memberStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for member turn")
	}

	if state, err := cli.Pause(ctx, lead.SessionID, turnID, ""); err != nil || state != "pausing" {
		t.Fatalf("Pause = (%q, %v), want pausing", state, err)
	}

	// Escalate to Stop Now!
	if err := cli.Cancel(ctx, lead.SessionID, turnID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	select {
	case wasPaused := <-turnDone:
		if wasPaused {
			t.Fatal("escalated Stop Now must NOT finish with Paused=true")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for escalated cancel turn_done")
	}

	snap, err := cli.SessionSnapshot(ctx, lead.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if snap.Session.IsPaused || (snap.Session.Status.Team != nil && snap.Session.Status.Team.PauseState != "") {
		t.Fatalf("expected cleared pause state after Stop Now, got %+v", snap.Session.Status.Team)
	}
}

func TestTeamLeadAsyncDrainStopNowAndCleanSteeredResumeTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repoA, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	asyncStarted := make(chan struct{}, 1)
	var mu sync.Mutex
	leadStep := 0

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodyStr := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if !strings.Contains(bodyStr, "team_send") && strings.Contains(bodyStr, "[ASYNC_MEMBER]") {
			select {
			case asyncStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		if !strings.Contains(bodyStr, "team_send") {
			writeSSETextDone(w, flusher, "Title")
			return
		}
		mu.Lock()
		leadStep++
		step := leadStep
		mu.Unlock()
		switch step {
		case 1:
			args, _ := json.Marshal(map[string]any{"name": "worker", "workspace_root": repoA, "mode": "ask"})
			writeSSEToolCall(w, flusher, "a-1", "team_create_member", string(args))
		case 2:
			args, _ := json.Marshal(map[string]any{"member_id": "worker", "prompt": "[ASYNC_MEMBER] long job", "wait": false})
			writeSSEToolCall(w, flusher, "a-2", "team_send", string(args))
		default:
			writeSSETextDone(w, flusher, "Dispatched async worker.")
		}
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repoA); err != nil {
		t.Fatal(err)
	}

	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repoA, Mode: "team-lead", Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Dispatch async"},
	}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, lead.SessionID)

	select {
	case <-asyncStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for async wait=false member")
	}

	// Lead's own turn is idle, async member is running: Pause enters async drain ("pausing").
	state, err := cli.Pause(ctx, lead.SessionID, "", "")
	if err != nil || state != "pausing" {
		t.Fatalf("Pause during async member = (%q, %v), want pausing", state, err)
	}

	// Escalate to Stop Now while Lead activeTurnID == "": must cancel drain and NOT turn into Paused!
	if err := cli.Cancel(ctx, lead.SessionID, ""); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	snapAfterStop, err := cli.SessionSnapshot(ctx, lead.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if snapAfterStop.Session.IsPaused || (snapAfterStop.Session.Status.Team != nil && snapAfterStop.Session.Status.Team.PauseState != "") {
		t.Fatalf("Stop Now during async drain must NOT convert to Paused, got %+v", snapAfterStop.Session.Status.Team)
	}

	// Now pause when completely idle, then send a steered user prompt (attempting Origin="harness" spoof)
	// and verify the visible transcript shows ONLY the clean user text, not internal harness metadata!
	state2, err := cli.Pause(ctx, lead.SessionID, "", "lunch")
	if err != nil || state2 != "paused" {
		t.Fatalf("idle Pause = (%q, %v), want paused", state2, err)
	}
	if _, err := cli.PromptWithMeta(ctx, lead.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "focus on QA next"},
	}, "client-1", "harness"); err != nil {
		t.Fatalf("steered PromptWithMeta: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, lead.SessionID)

	finalSnap, err := cli.SessionSnapshot(ctx, lead.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot(final): %v", err)
	}
	foundCleanUserBubble := false
	for _, entry := range finalSnap.Transcript {
		if entry.Role == "user" && strings.Contains(entry.Text, "[Session resumed after user pause]") {
			t.Fatalf("internal harness resume prompt leaked into visible user transcript: %q", entry.Text)
		}
		if entry.Role == "user" && entry.Text == "focus on QA next" {
			foundCleanUserBubble = true
		}
	}
	if !foundCleanUserBubble {
		t.Fatalf("expected clean 'focus on QA next' user bubble (Origin spoof scrubbed), got %+v", finalSnap.Transcript)
	}
}
