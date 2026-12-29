package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/storage"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

type openAIToolCallReq struct {
	Messages []struct {
		Role       string `json:"role"`
		Content    any    `json:"content"`
		ToolCallID string `json:"tool_call_id"`
		ToolCalls  []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"messages"`
}

func firstUserPromptText(req openAIToolCallReq) string {
	for _, m := range req.Messages {
		if m.Role == "user" {
			if s, ok := m.Content.(string); ok {
				return s
			}
		}
	}
	return ""
}

func latestUserPromptText(req openAIToolCallReq) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			if s, ok := req.Messages[i].Content.(string); ok {
				return s
			}
		}
	}
	return ""
}

func writeSSEToolCall(w http.ResponseWriter, flusher http.Flusher, callID, toolName, argsJSON string) {
	payload := map[string]any{
		"id":      "chatcmpl-tool",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "test-model",
		"choices": []map[string]any{{
			"index": 0,
			"delta": map[string]any{
				"tool_calls": []map[string]any{{
					"index": 0,
					"id":    callID,
					"type":  "function",
					"function": map[string]any{
						"name":      toolName,
						"arguments": argsJSON,
					},
				}},
			},
			"finish_reason": nil,
		}},
	}
	raw, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	writeSSEChunk(w, flusher, "", "tool_calls")
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func writeSSETextDone(w http.ResponseWriter, flusher http.Flusher, text string) {
	writeSSEChunk(w, flusher, text, "")
	writeSSEChunk(w, flusher, "", "stop")
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func waitForTurnIdle(t *testing.T, ctx context.Context, cli *pkgclient.Client, sessionID string) *protocol.SessionSnapshotResult {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := cli.SessionSnapshot(ctx, sessionID)
		if err != nil {
			t.Fatalf("SessionSnapshot(%s): %v", sessionID, err)
		}
		if snap.ActiveTurn == "" {
			return snap
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for session %s turn to settle", sessionID)
	return nil
}

func TestTeamLeadWorkspaceGrantsPlanGateAndGitExclude(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	// Normal git repository (.git/info directory) + git worktree (.git file).
	gitRepo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gitRepo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	worktreeRepo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktreeRepo, ".git"), []byte("gitdir: /tmp/fake-gitdir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ungrantedRepo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	var step atomic.Int32
	var toolResultsMu sync.Mutex
	var toolResults []string

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastMsg := req.Messages[len(req.Messages)-1]
		latestUser := latestUserPromptText(req)
		isMemberReq := strings.Contains(latestUser, "[MEMBER_")
		if !isMemberReq && lastMsg.Role == "tool" {
			if s, ok := lastMsg.Content.(string); ok {
				toolResultsMu.Lock()
				toolResults = append(toolResults, s)
				toolResultsMu.Unlock()
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		// Distinguish Lead turns vs Member turns via the member's user message,
		// not assistant tool_call argument strings on the Lead!
		if strings.Contains(latestUser, "[MEMBER_PLAN_DRAFT]") {
			if lastMsg.Role == "tool" {
				writeSSETextDone(w, flusher, "Plan drafted cleanly.")
				return
			}
			args, _ := json.Marshal(map[string]any{
				"file_path": "docs/plans/movement.md",
				"content":   "# Movement Plan\n\nImplement deterministic 60Hz lane strafing and unit tests.\n",
			})
			writeSSEToolCall(w, flusher, "call-m-plan", "write_file", string(args))
			return
		}
		if strings.Contains(latestUser, "[MEMBER_EXEC_CODE]") {
			if lastMsg.Role == "tool" {
				writeSSETextDone(w, flusher, "Implemented src/move.lua.")
				return
			}
			args, _ := json.Marshal(map[string]any{
				"file_path": "src/move.lua",
				"content":   "return { speed = 24 }\n",
			})
			writeSSEToolCall(w, flusher, "call-m-code", "write_file", string(args))
			return
		}

		// Lead scripted workflow steps:
		switch step.Add(1) {
		case 1:
			// 1. Attempt to create member in ungrantedRepo -> MUST fail closed.
			args, _ := json.Marshal(map[string]any{
				"name":           "rogue",
				"workspace_root": ungrantedRepo,
			})
			writeSSEToolCall(w, flusher, "c-1", "team_create_member", string(args))
		case 2:
			// 2. Create member in auto-granted gitRepo (starts in plan mode).
			args, _ := json.Marshal(map[string]any{
				"name":        "luau-coder",
				"mode":        "plan",
				"role_prompt": "You are the senior Luau gameplay engineer.",
			})
			writeSSEToolCall(w, flusher, "c-2", "team_create_member", string(args))
		case 3:
			// Extract member_id from tool result and attempt to switch straight to agent WITHOUT plan -> MUST fail!
			var created struct {
				MemberID string `json:"member_id"`
			}
			_ = json.Unmarshal([]byte(fmt.Sprint(lastMsg.Content)), &created)
			args, _ := json.Marshal(map[string]any{
				"member_id": created.MemberID,
				"mode":      "agent",
			})
			writeSSEToolCall(w, flusher, "c-3", "team_configure_member", string(args))
		case 4:
			// Send member a prompt in plan mode to write docs/plans/movement.md.
			toolResultsMu.Lock()
			var created struct {
				MemberID string `json:"member_id"`
			}
			_ = json.Unmarshal([]byte(toolResults[1]), &created)
			toolResultsMu.Unlock()
			args, _ := json.Marshal(map[string]any{
				"member_id": created.MemberID,
				"prompt":    "[MEMBER_PLAN_DRAFT] Write movement plan.",
			})
			writeSSEToolCall(w, flusher, "c-4", "team_send", string(args))
		case 5:
			// Approve the written plan and switch member to agent mode -> MUST succeed!
			toolResultsMu.Lock()
			var created struct {
				MemberID string `json:"member_id"`
			}
			_ = json.Unmarshal([]byte(toolResults[1]), &created)
			toolResultsMu.Unlock()
			args, _ := json.Marshal(map[string]any{
				"member_id":         created.MemberID,
				"mode":              "agent",
				"approve_plan_path": "docs/plans/movement.md",
			})
			writeSSEToolCall(w, flusher, "c-5", "team_configure_member", string(args))
		case 6:
			// Execute code in agent mode and verify daemon_verified.changed_files!
			toolResultsMu.Lock()
			var created struct {
				MemberID string `json:"member_id"`
			}
			_ = json.Unmarshal([]byte(toolResults[1]), &created)
			toolResultsMu.Unlock()
			args, _ := json.Marshal(map[string]any{
				"member_id": created.MemberID,
				"prompt":    "[MEMBER_EXEC_CODE] Implement src/move.lua.",
			})
			writeSSEToolCall(w, flusher, "c-6", "team_send", string(args))
		default:
			writeSSETextDone(w, flusher, "All team steps verified.")
		}
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() { _ = srv.Close() }()

	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, gitRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ProjectOpen(ctx, worktreeRepo); err != nil {
		t.Fatal(err)
	}

	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{
		Root: gitRepo,
		Mode: "team-lead",
		Yolo: true,
	})
	if err != nil {
		t.Fatalf("SessionNew(team-lead): %v", err)
	}
	if lead.Status.Team == nil || len(lead.Status.Team.Grants) != 1 || lead.Status.Team.Grants[0].Root != gitRepo {
		t.Fatalf("expected own project %q auto-granted on team-lead open, got %+v", gitRepo, lead.Status.Team)
	}

	// Grant worktreeRepo too and create a member via TeamConfigure to verify .git file handling.
	worktreeChat, err := cli.SessionNew(ctx, protocol.SessionNewParams{
		Root: worktreeRepo,
		Yolo: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID: lead.SessionID,
		GrantRoot: worktreeRepo,
	}); err != nil {
		t.Fatalf("TeamConfigure(grant worktree): %v", err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       lead.SessionID,
		AttachSessionID: worktreeChat.SessionID,
		AttachRoleName:  "worktree-helper",
	}); err != nil {
		t.Fatalf("TeamConfigure(attach worktree chat): %v", err)
	}

	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "Coordinate the movement implementation.",
	}}); err != nil {
		t.Fatalf("Prompt(lead): %v", err)
	}
	waitForTurnIdle(t, ctx, cli, lead.SessionID)

	toolResultsMu.Lock()
	gotResults := append([]string(nil), toolResults...)
	toolResultsMu.Unlock()
	if len(gotResults) < 6 {
		t.Fatalf("expected 6 tool results, got %d: %v", len(gotResults), gotResults)
	}
	// Step 1: ungranted workspace rejected.
	if !strings.Contains(gotResults[0], "not granted") {
		t.Errorf("step 1 want ungranted error, got: %s", gotResults[0])
	}
	// Step 3: switching to agent without approved plan rejected even under Yolo!
	if !strings.Contains(gotResults[2], "approve_plan_path") {
		t.Errorf("step 3 want plan-gate rejection, got: %s", gotResults[2])
	}
	// Step 6: daemon_verified must report src/move.lua!
	if !strings.Contains(gotResults[5], "src/move.lua") || !strings.Contains(gotResults[5], "daemon_verified") {
		t.Errorf("step 6 want daemon_verified with src/move.lua, got: %s", gotResults[5])
	}

	// Verify .git/info/exclude was populated in gitRepo (.git dir), while worktreeRepo (.git file) did not error or overwrite .git!
	exclRaw, err := os.ReadFile(filepath.Join(gitRepo, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("expected .git/info/exclude in gitRepo: %v", err)
	}
	if !strings.Contains(string(exclRaw), "/.sagittarius/team/") {
		t.Errorf("expected /.sagittarius/team/ in .git/info/exclude, got:\n%s", exclRaw)
	}
	wtGitRaw, err := os.ReadFile(filepath.Join(worktreeRepo, ".git"))
	if err != nil || string(wtGitRaw) != "gitdir: /tmp/fake-gitdir\n" {
		t.Fatalf("worktree .git file was altered: err=%v body=%q", err, wtGitRaw)
	}
}

func TestTeamLeadProjectSerializationSiblingLockCancelAndTakeOver(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	var activeInRepo atomic.Int32
	var maxConcurrentInRepo atomic.Int32
	memberEnteredTurn := make(chan struct{}, 4)
	releaseSlowMember := make(chan struct{})

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		latestUser := latestUserPromptText(req)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(latestUser, "[SERIAL_MEMBER]") {
			cur := activeInRepo.Add(1)
			for {
				prev := maxConcurrentInRepo.Load()
				if cur <= prev || maxConcurrentInRepo.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer activeInRepo.Add(-1)
			time.Sleep(45 * time.Millisecond)
			writeSSETextDone(w, flusher, "Serial turn complete.")
			return
		}

		if strings.Contains(latestUser, "[BLOCKING_MEMBER]") {
			writeSSEChunk(w, flusher, "Working slowly...", "")
			select {
			case memberEnteredTurn <- struct{}{}:
			default:
			}
			select {
			case <-releaseSlowMember:
				writeSSETextDone(w, flusher, "Finished.")
			case <-r.Context().Done():
			}
			return
		}

		if strings.Contains(latestUser, "[RUN_PARALLEL_SAME_PROJECT]") {
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "tool" {
				idx := strings.Index(latestUser, "MEMBERS:")
				rest := latestUser[idx+len("MEMBERS:"):]
				parts := strings.SplitN(rest, ",", 2)
				m1 := strings.TrimSpace(parts[0])
				args, _ := json.Marshal(map[string]any{
					"member_id": m1,
					"prompt":    "[SERIAL_MEMBER] task 1",
					"wait":      false,
				})
				writeSSEToolCall(w, flusher, "p-1", "team_send", string(args))
				return
			}
			// Count how many tool messages exist since this turn's user message.
			toolCount := 0
			for i := len(req.Messages) - 1; i >= 0; i-- {
				if req.Messages[i].Role == "user" {
					break
				}
				if req.Messages[i].Role == "tool" {
					toolCount++
				}
			}
			idx := strings.Index(latestUser, "MEMBERS:")
			rest := latestUser[idx+len("MEMBERS:"):]
			parts := strings.SplitN(rest, ",", 2)
			m2 := strings.Fields(parts[1])[0]
			switch toolCount {
			case 1:
				args, _ := json.Marshal(map[string]any{
					"member_id": m2,
					"prompt":    "[SERIAL_MEMBER] task 2",
					"wait":      false,
				})
				writeSSEToolCall(w, flusher, "p-2", "team_send", string(args))
			case 2:
				args, _ := json.Marshal(map[string]any{
					"wait_for": "all",
				})
				writeSSEToolCall(w, flusher, "p-3", "team_wait", string(args))
			default:
				writeSSETextDone(w, flusher, "Both serialized members done.")
			}
			return
		}

		if strings.Contains(latestUser, "[RUN_BLOCKING_SEND]") {
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "tool" {
				writeSSETextDone(w, flusher, "Send returned.")
				return
			}
			idx := strings.Index(latestUser, "TARGET:")
			mID := strings.Fields(latestUser[idx+len("TARGET:"):])[0]
			args, _ := json.Marshal(map[string]any{
				"member_id": mID,
				"prompt":    "[BLOCKING_MEMBER] hold turn open",
				"wait":      true,
			})
			writeSSEToolCall(w, flusher, "b-1", "team_send", string(args))
			return
		}

		writeSSETextDone(w, flusher, "Read-only answer ok.")
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv:    true,
		TemporaryOrphanGrace: 60 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() { _ = srv.Close() }()

	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repo); err != nil {
		t.Fatal(err)
	}

	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "team-lead", Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	mem1, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask", Temporary: true})
	if err != nil {
		t.Fatal(err)
	}
	mem2, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	siblingAgent, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	siblingAsk, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}

	// Attach mem1 and mem2 to lead.
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       lead.SessionID,
		AttachSessionID: mem1.SessionID,
		AttachRoleName:  "researcher-1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       lead.SessionID,
		AttachSessionID: mem2.SessionID,
		AttachRoleName:  "researcher-2",
	}); err != nil {
		t.Fatal(err)
	}

	// Orphan reaper protection: detach mem1 (temporary) and wait > TemporaryOrphanGrace (60ms).
	// Because mem1 is leased by lead, it MUST survive!
	_ = cli.SessionDetach(ctx, mem1.SessionID)
	time.Sleep(110 * time.Millisecond)
	if _, err := cli.SessionSnapshot(ctx, mem1.SessionID); err != nil {
		t.Fatalf("leased temporary member was reaped prematurely: %v", err)
	}

	// Idle-aware locking: while Team Lead is idle, unleased ModeAgent sibling
	// chats have no ProjectLockedBy banner and can prompt freely, and attached
	// Team Members can also be prompted directly without detaching!
	sibSnapIdle, err := cli.SessionSnapshot(ctx, siblingAgent.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if sibSnapIdle.Session.Status.ProjectLockedBy != nil {
		t.Fatalf("expected ProjectLockedBy == nil while Team Lead is idle, got %+v", sibSnapIdle.Session.Status.ProjectLockedBy)
	}
	if _, err := cli.Prompt(ctx, siblingAgent.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "edit while lead idle"}}); err != nil {
		t.Fatalf("expected unleased ModeAgent sibling chat to succeed while Team Lead is idle, got: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, siblingAgent.SessionID)

	if _, err := cli.Prompt(ctx, mem1.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "direct user prompt while lead idle"}}); err != nil {
		t.Fatalf("expected human prompt on attached member to succeed while Team Lead is idle, got: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, mem1.SessionID)

	// Dispatch two wait=false sends in the SAME project and verify maxConcurrentInRepo == 1!
	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: fmt.Sprintf("[RUN_PARALLEL_SAME_PROJECT] MEMBERS:%s,%s", mem1.SessionID, mem2.SessionID),
	}}); err != nil {
		t.Fatal(err)
	}
	waitForTurnIdle(t, ctx, cli, lead.SessionID)
	if got := maxConcurrentInRepo.Load(); got != 1 {
		t.Fatalf("maxConcurrentInRepo = %d, want 1 (same-project turns must serialize)", got)
	}

	// Verify Origin="team_lead" was persisted on member transcript!
	mem1Snap, err := cli.SessionSnapshot(ctx, mem1.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	sawTeamLeadOrigin := false
	for _, entry := range mem1Snap.Transcript {
		if entry.Role == "user" && entry.Origin == "team_lead" {
			sawTeamLeadOrigin = true
		}
	}
	if !sawTeamLeadOrigin {
		t.Fatalf("expected user transcript entry with origin='team_lead', got %+v", mem1Snap.Transcript)
	}

	// Cascading STOP: start blocking member turn via lead, then cancel lead -> member must stop immediately!
	leadTurnID, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: fmt.Sprintf("[RUN_BLOCKING_SEND] TARGET:%s", mem2.SessionID),
	}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-memberEnteredTurn:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for blocking member turn to start")
	}

	// While Team Lead is actively running, ProjectLockedBy is active on
	// unleased ModeAgent sibling chats (ModeAsk still allowed), and direct
	// human prompts on attached members are rejected!
	sibSnapBusy, err := cli.SessionSnapshot(ctx, siblingAgent.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if sibSnapBusy.Session.Status.ProjectLockedBy == nil || sibSnapBusy.Session.Status.ProjectLockedBy.LeadSessionID != lead.SessionID {
		t.Fatalf("expected ProjectLockedBy=%q while Team Lead is active, got %+v", lead.SessionID, sibSnapBusy.Session.Status.ProjectLockedBy)
	}
	if _, err := cli.Prompt(ctx, siblingAgent.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "edit while lead busy"}}); err == nil {
		t.Fatal("expected unleased ModeAgent sibling chat to be rejected while Team Lead is active")
	}
	if _, err := cli.Prompt(ctx, mem1.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "direct prompt while lead busy"}}); err == nil {
		t.Fatal("expected human prompt on attached member to be rejected while Team Lead is active")
	}
	if _, err := cli.Prompt(ctx, siblingAsk.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "quick read-only question while busy"}}); err != nil {
		t.Fatalf("expected unleased ModeAsk sibling chat to be allowed while Team Lead is active, got: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, siblingAsk.SessionID)

	if err := cli.Cancel(ctx, lead.SessionID, leadTurnID); err != nil {
		t.Fatalf("Cancel(lead): %v", err)
	}
	waitForTurnIdle(t, ctx, cli, mem2.SessionID)
	waitForTurnIdle(t, ctx, cli, lead.SessionID)

	// Fenced TakeOver mid-turn: start blocking turn again, call TeamTakeOver on mem2 -> cancels turn and unlocks mem2 for human prompts!
	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: fmt.Sprintf("[RUN_BLOCKING_SEND] TARGET:%s", mem2.SessionID),
	}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-memberEnteredTurn:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second blocking member turn")
	}
	takeRes, err := cli.TeamTakeOver(ctx, protocol.TeamTakeOverParams{
		SessionID:  mem2.SessionID,
		CancelTurn: true,
	})
	if err != nil || !takeRes.OK {
		t.Fatalf("TeamTakeOver: res=%+v err=%v", takeRes, err)
	}
	close(releaseSlowMember)
	waitForTurnIdle(t, ctx, cli, mem2.SessionID)
	waitForTurnIdle(t, ctx, cli, lead.SessionID)

	// Human can now prompt mem2 (in Ask mode while mem1 still holds project lock)!
	if _, err := cli.Prompt(ctx, mem2.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "hello after takeover",
	}}); err != nil {
		t.Fatalf("expected human Ask prompt to succeed immediately after TeamTakeOver, got: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, mem2.SessionID)

	// Unlocking the project releases mem1 too, unlocking ModeAgent sibling chats!
	if _, err := cli.TeamTakeOver(ctx, protocol.TeamTakeOverParams{
		UnlockRoot: repo,
		CancelTurn: true,
	}); err != nil {
		t.Fatalf("TeamTakeOver(UnlockRoot): %v", err)
	}
	if _, err := cli.Prompt(ctx, siblingAgent.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "edit after project unlock",
	}}); err != nil {
		t.Fatalf("expected ModeAgent sibling chat to succeed after project unlock, got: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, siblingAgent.SessionID)
}

func TestTeamLeadAskRoutingAndHumanConfirmBubbling(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	planDir := filepath.Join(repo, "docs", "plans")
	if err := os.MkdirAll(planDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(planDir, "approved.md"), []byte("# Approved Plan\n\nRun echo verification check in shell.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		firstUser := firstUserPromptText(req)
		latestUser := latestUserPromptText(req)
		last := req.Messages[len(req.Messages)-1]
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(latestUser, "[MEMBER_ASK_FLOW]") {
			if last.Role == "tool" {
				writeSSETextDone(w, flusher, "Got answer: "+fmt.Sprint(last.Content))
				return
			}
			args, _ := json.Marshal(map[string]any{
				"question": "Which lighting style?",
				"options": []map[string]any{
					{"label": "Stylized", "description": "Hand-painted"},
					{"label": "Realistic", "description": "PBR"},
				},
			})
			writeSSEToolCall(w, flusher, "ask-call-1", "ask_user", string(args))
			return
		}

		if strings.Contains(latestUser, "[MEMBER_SHELL_CONFIRM]") {
			if last.Role == "tool" {
				writeSSETextDone(w, flusher, "Shell finished: "+fmt.Sprint(last.Content))
				return
			}
			// Mutating shell command under ApprovalDefault triggers ConfirmTool!
			args, _ := json.Marshal(map[string]any{
				"command": "touch confirmed.txt",
			})
			writeSSEToolCall(w, flusher, "sh-call-1", "run_shell_command", string(args))
			return
		}

		if strings.Contains(firstUser, "[LEAD_DRIVE_ASK_AND_CONFIRM]") {
			idx := strings.Index(firstUser, "MEMBER:")
			mID := strings.Fields(firstUser[idx+len("MEMBER:"):])[0]
			toolCount := 0
			for _, m := range req.Messages {
				if m.Role == "tool" {
					toolCount++
				}
			}
			switch toolCount {
			case 0:
				// 1. Trigger ask_user on member.
				args, _ := json.Marshal(map[string]any{
					"member_id": mID,
					"prompt":    "[MEMBER_ASK_FLOW] Clarify art direction.",
				})
				writeSSEToolCall(w, flusher, "l-1", "team_send", string(args))
			case 1:
				// Extract interaction_id from returned question payload and answer it!
				var res struct {
					Status   string `json:"status"`
					Question *struct {
						InteractionID string `json:"interaction_id"`
					} `json:"question"`
				}
				_ = json.Unmarshal([]byte(fmt.Sprint(last.Content)), &res)
				if res.Status != "question" || res.Question == nil {
					writeSSETextDone(w, flusher, "UNEXPECTED_STATUS:"+fmt.Sprint(last.Content))
					return
				}
				args, _ := json.Marshal(map[string]any{
					"member_id":      mID,
					"interaction_id": res.Question.InteractionID,
					"answer":         "Stylized",
				})
				writeSSEToolCall(w, flusher, "l-2", "team_send", string(args))
			case 2:
				// Approve plan and switch member to agent mode (member has ApprovalDefault, NOT yolo!).
				args, _ := json.Marshal(map[string]any{
					"member_id":         mID,
					"mode":              "agent",
					"approve_plan_path": "docs/plans/approved.md",
				})
				writeSSEToolCall(w, flusher, "l-3", "team_configure_member", string(args))
			case 3:
				// Trigger shell command on member -> blocks on human ConfirmTool!
				args, _ := json.Marshal(map[string]any{
					"member_id": mID,
					"prompt":    "[MEMBER_SHELL_CONFIRM] Create confirmed.txt",
				})
				writeSSEToolCall(w, flusher, "l-4", "team_send", string(args))
			default:
				writeSSETextDone(w, flusher, "Workflow complete.")
			}
			return
		}

		writeSSETextDone(w, flusher, "ok")
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() { _ = srv.Close() }()

	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repo); err != nil {
		t.Fatal(err)
	}

	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "team-lead", Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	// Member has Yolo: false (ApprovalDefault), so mutating shell requires human ConfirmTool!
	member, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "plan", Yolo: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       lead.SessionID,
		AttachSessionID: member.SessionID,
		AttachRoleName:  "builder",
	}); err != nil {
		t.Fatal(err)
	}

	mirroredConfirmCh := make(chan protocol.InteractionPayload, 2)
	unsub := cli.SubscribeSession(lead.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventInteractionRequest && ev.Interaction != nil && ev.Interaction.Kind == protocol.InteractionConfirm {
			select {
			case mirroredConfirmCh <- *ev.Interaction:
			default:
			}
		}
	})
	defer unsub()
	if _, err := cli.SessionAttach(ctx, lead.SessionID, lead.LatestSeq); err != nil {
		t.Fatal(err)
	}

	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: fmt.Sprintf("[LEAD_DRIVE_ASK_AND_CONFIRM] MEMBER:%s", member.SessionID),
	}}); err != nil {
		t.Fatal(err)
	}

	// Wait for member's ConfirmTool to bubble onto Team Lead's event stream & status.team.pendingConfirms!
	var bubbled protocol.InteractionPayload
	select {
	case bubbled = <-mirroredConfirmCh:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for member ConfirmTool to bubble to Team Lead")
	}
	if bubbled.SessionID != member.SessionID || bubbled.MemberName != "builder" {
		t.Fatalf("bubbled confirm metadata = %+v, want sessionId=%q memberName='builder'", bubbled, member.SessionID)
	}

	leadMidSnap, err := cli.SessionSnapshot(ctx, lead.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if leadMidSnap.Session.Status.Team == nil || len(leadMidSnap.Session.Status.Team.PendingConfirms) != 1 {
		t.Fatalf("expected 1 pending confirm in Status.Team.PendingConfirms, got %+v", leadMidSnap.Session.Status.Team)
	}

	// Human approves the bubbled interaction targeting bubbled.SessionID!
	if err := cli.RespondInteraction(ctx, protocol.InteractionRespondParams{
		SessionID:     bubbled.SessionID,
		InteractionID: bubbled.InteractionID,
		Decision:      protocol.DecisionOnce,
		ClientID:      "human-test",
	}); err != nil {
		t.Fatalf("RespondInteraction(confirm): %v", err)
	}

	finalLeadSnap := waitForTurnIdle(t, ctx, cli, lead.SessionID)
	if finalLeadSnap.Session.Status.Team != nil && len(finalLeadSnap.Session.Status.Team.PendingConfirms) != 0 {
		t.Fatalf("expected PendingConfirms cleared after human approval, got %+v", finalLeadSnap.Session.Status.Team.PendingConfirms)
	}
	if _, err := os.Stat(filepath.Join(repo, "confirmed.txt")); err != nil {
		t.Fatalf("expected confirmed.txt created after human approval: %v", err)
	}
}

func TestTeamLeadBugReviewRegressions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DAEMON_TEST_KEY", "test-key")
	repo := t.TempDir()

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		latestUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				if s, ok := req.Messages[i].Content.(string); ok {
					latestUser = s
					break
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(latestUser, "[CREATE_CUSTOM_PROVIDER_MEMBER]") {
			toolMsgs := 0
			for _, m := range req.Messages {
				if m.Role == "tool" {
					toolMsgs++
				}
			}
			if toolMsgs == 0 {
				args, _ := json.Marshal(map[string]any{
					"name":     "custom-coder",
					"mode":     "ask",
					"provider": "local",
					"model":    "test-model",
				})
				writeSSEToolCall(w, flusher, "c-1", "team_create_member", string(args))
				return
			}
			writeSSETextDone(w, flusher, "Created custom-provider member cleanly.")
			return
		}
		writeSSETextDone(w, flusher, "ok")
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() { _ = srv.Close() }()

	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repo); err != nil {
		t.Fatal(err)
	}

	// 1. Non-team-lead session MUST be rejected by team/configure.
	nonLead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID: nonLead.SessionID,
		GrantRoot: repo,
	}); err == nil {
		t.Fatal("expected team/configure on non-team-lead session to fail")
	}

	// 2. Team Lead creating a member with custom provider "mock" must NOT panic!
	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "team-lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "[CREATE_CUSTOM_PROVIDER_MEMBER]",
	}}); err != nil {
		t.Fatal(err)
	}
	leadSnap := waitForTurnIdle(t, ctx, cli, lead.SessionID)
	if leadSnap.Session.Status.Team == nil || len(leadSnap.Session.Status.Team.Members) != 1 {
		t.Fatalf("expected 1 created custom-provider member, got %+v\ntranscript=%+v", leadSnap.Session.Status.Team, leadSnap.Transcript)
	}
	memberID := leadSnap.Session.Status.Team.Members[0].SessionID

	// 3. Cooperative tuning: human can toggle session/yolo on an attached Team Member.
	if _, err := cli.SessionYolo(ctx, memberID); err != nil {
		t.Fatalf("expected session/yolo on attached Team Member to succeed, got: %v", err)
	}

	// 4. Unleased sibling in ModeAsk when Team Lead is idle is no longer write-locked.
	siblingAsk, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Prompt(ctx, siblingAsk.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "!echo idle-ok",
	}}); err != nil {
		t.Fatalf("expected !bang prompt on ModeAsk sibling when Team Lead is idle to succeed, got: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, siblingAsk.SessionID)
}

func TestPerChatSystemPromptsLockedTeamLeadPersonaAllowCreateAndRoster(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DAEMON_TEST_KEY", "test-key")
	repo := t.TempDir()

	var capturedSystemMu sync.Mutex
	var lastLeadSystem string

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req openAIToolCallReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		var sysPrompt string
		for _, m := range req.Messages {
			if m.Role == "system" {
				if s, ok := m.Content.(string); ok {
					sysPrompt = s
					break
				}
			}
		}
		latestUser := latestUserPromptText(req)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(sysPrompt, "You title a coding-assistant") {
			writeSSETextDone(w, flusher, "Team Lead Test")
			return
		}

		if strings.Contains(latestUser, "[TRY_BLOCKED_CREATE]") {
			capturedSystemMu.Lock()
			lastLeadSystem = sysPrompt
			capturedSystemMu.Unlock()

			toolMsgs := 0
			var lastToolOut string
			for _, m := range req.Messages {
				if m.Role == "tool" {
					toolMsgs++
					if s, ok := m.Content.(string); ok {
						lastToolOut = s
					}
				}
			}
			if toolMsgs == 0 {
				args, _ := json.Marshal(map[string]any{
					"name": "extra-coder",
					"mode": "ask",
				})
				writeSSEToolCall(w, flusher, "blk-1", "team_create_member", string(args))
				return
			}
			writeSSETextDone(w, flusher, "create result: "+lastToolOut)
			return
		}
		writeSSETextDone(w, flusher, "ok")
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() { _ = srv.Close() }()

	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repo); err != nil {
		t.Fatal(err)
	}

	// 1. Per-chat system prompt isolation between two chats in the same project!
	chatA, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	chatB, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}

	// Default scope ("") applies to Chat only.
	selRes, err := cli.PromptsSelect(ctx, protocol.PromptsSelectParams{
		SessionID: chatA.SessionID,
		PresetID:  "creative-assistant",
	})
	if err != nil {
		t.Fatalf("PromptsSelect(chatA): %v", err)
	}
	if selRes.Status.SystemPromptID != "creative-assistant" {
		t.Fatalf("chatA SystemPromptID = %q, want creative-assistant", selRes.Status.SystemPromptID)
	}
	// Run one turn on chatA so it has a persisted transcript on disk for close+resume testing.
	if _, err := cli.Prompt(ctx, chatA.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hello"}}); err != nil {
		t.Fatal(err)
	}
	_ = waitForTurnIdle(t, ctx, cli, chatA.SessionID)
	listA, err := cli.PromptsList(ctx, chatA.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	listB, err := cli.PromptsList(ctx, chatB.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if listA.ChatID != "creative-assistant" {
		t.Fatalf("listA.ChatID = %q, want creative-assistant", listA.ChatID)
	}
	if listB.ChatID != "" || listB.CurrentID != "" {
		t.Fatalf("expected chatB to have no prompt override, got ChatID=%q CurrentID=%q", listB.ChatID, listB.CurrentID)
	}
	chatBSnap, err := cli.SessionSnapshot(ctx, chatB.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if chatBSnap.Session.Status.SystemPromptID != "programmer" {
		t.Fatalf("chatB SystemPromptID = %q, want programmer", chatBSnap.Session.Status.SystemPromptID)
	}

	// 2. Team Lead uses locked "team-lead" prompt and rejects ScopeChat prompt overrides.
	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "team-lead"})
	if err != nil {
		t.Fatal(err)
	}
	if lead.Status.SystemPromptID != "team-lead" || !strings.Contains(lead.Status.Detail, "Team Lead") {
		t.Fatalf("expected Team Lead session to lock onto team-lead persona, got id=%q detail=%q", lead.Status.SystemPromptID, lead.Status.Detail)
	}
	if _, err := cli.PromptsSelect(ctx, protocol.PromptsSelectParams{
		SessionID: lead.SessionID,
		PresetID:  "sysadmin",
	}); err == nil {
		t.Fatal("expected PromptsSelect on Team Lead chat to be rejected")
	}

	// 3. Disable allowCreateMembers, attach chatA via human TeamConfigure with role + description,
	//    and verify (a) human attach succeeds, (b) roster + description appear in Lead's system prompt,
	//    and (c) model team_create_member is blocked!
	disallow := false
	cfgRes, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:             lead.SessionID,
		AllowCreateMembers:    &disallow,
		AttachSessionID:       chatA.SessionID,
		AttachRoleName:        "Creative Director",
		AttachRoleDescription: "Owns game feel, tone, and visual direction; follow docs/personas/creative.md.",
	})
	if err != nil {
		t.Fatalf("TeamConfigure(attach + allowCreateMembers=false): %v", err)
	}
	if cfgRes.Status.Team == nil || cfgRes.Status.Team.AllowCreateMembers {
		t.Fatalf("expected AllowCreateMembers=false, got %+v", cfgRes.Status.Team)
	}
	if len(cfgRes.Status.Team.Members) != 1 || cfgRes.Status.Team.Members[0].Name != "creative-director" || !strings.Contains(cfgRes.Status.Team.Members[0].Description, "docs/personas/creative.md") {
		t.Fatalf("unexpected attached member summary: %+v", cfgRes.Status.Team.Members)
	}

	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "[TRY_BLOCKED_CREATE]",
	}}); err != nil {
		t.Fatal(err)
	}
	leadAfter := waitForTurnIdle(t, ctx, cli, lead.SessionID)
	if len(leadAfter.Session.Status.Team.Members) != 1 {
		t.Fatalf("expected model team_create_member to be blocked when allowCreateMembers=false, got %d members", len(leadAfter.Session.Status.Team.Members))
	}

	capturedSystemMu.Lock()
	gotSys := lastLeadSystem
	capturedSystemMu.Unlock()
	if !strings.Contains(gotSys, "senior project and engineering manager") {
		t.Fatalf("expected Team Lead system prompt to use built-in team-lead persona, got:\n%s", gotSys)
	}
	if !strings.Contains(gotSys, "## Active Team Roster") || !strings.Contains(gotSys, "creative-director") || !strings.Contains(gotSys, "docs/personas/creative.md") {
		t.Fatalf("expected Active Team Roster with member description in Team Lead system prompt, got:\n%s", gotSys)
	}
	if strings.Contains(gotSys, "Create or adopt specialist Team Member chats") {
		t.Fatalf("expected live allowCreateMembers=false to suppress contradictory creation bullet in mode suffix, got:\n%s", gotSys)
	}

	// Verify prompts/list reports CurrentID="team-lead" while in ModeTeamLead.
	leadPrompts, err := cli.PromptsList(ctx, lead.SessionID)
	if err != nil {
		t.Fatalf("PromptsList(lead): %v", err)
	}
	if leadPrompts.CurrentID != "team-lead" {
		t.Fatalf("PromptsList(lead).CurrentID = %q, want %q", leadPrompts.CurrentID, "team-lead")
	}

	// 4. Verify editing member role/description via TeamConfigure updates both status and savedMemberMeta across close + re-attach!
	updatedDesc := "Leads narrative, level pacing, and UI critique."
	editRes, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:               lead.SessionID,
		UpdateMemberID:          chatA.SessionID,
		UpdateMemberName:        "Studio Creative Lead",
		UpdateMemberDescription: &updatedDesc,
	})
	if err != nil {
		t.Fatalf("TeamConfigure(UpdateMemberMeta): %v", err)
	}
	if editRes.Status.Team.Members[0].Name != "studio-creative-lead" || editRes.Status.Team.Members[0].Description != updatedDesc {
		t.Fatalf("unexpected updated member summary: %+v", editRes.Status.Team.Members[0])
	}

	// 5. Closing a leased member removes it from the Lead's live roster; resuming Lead preserves savedMemberMeta in JSONL!
	if err := cli.SessionClose(ctx, chatA.SessionID); err != nil {
		t.Fatalf("SessionClose(chatA): %v", err)
	}
	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "[TRY_BLOCKED_CREATE]",
	}}); err != nil {
		t.Fatal(err)
	}
	_ = waitForTurnIdle(t, ctx, cli, lead.SessionID)
	capturedSystemMu.Lock()
	afterCloseSys := lastLeadSystem
	capturedSystemMu.Unlock()
	if strings.Contains(afterCloseSys, "studio-creative-lead") {
		t.Fatalf("expected closed member to be removed from Active Team Roster, got:\n%s", afterCloseSys)
	}

	// Close & resume Lead and chatA, then re-attach chatA without passing name/desc: savedMemberMeta must survive!
	if err := cli.SessionClose(ctx, lead.SessionID); err != nil {
		t.Fatalf("SessionClose(lead): %v", err)
	}
	resumedLead, err := cli.SessionResume(ctx, protocol.SessionResumeParams{Ref: lead.SessionID, Root: repo})
	if err != nil {
		t.Fatalf("SessionResume(lead): %v", err)
	}
	// Verify freshly resumed Lead has ## Active Team Roster immediately on its first turn.
	if _, err := cli.Prompt(ctx, resumedLead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "[TRY_BLOCKED_CREATE]",
	}}); err != nil {
		t.Fatal(err)
	}
	_ = waitForTurnIdle(t, ctx, cli, resumedLead.SessionID)
	capturedSystemMu.Lock()
	afterResumeSys := lastLeadSystem
	capturedSystemMu.Unlock()
	if !strings.Contains(afterResumeSys, "## Active Team Roster") || !strings.Contains(afterResumeSys, "DISABLED") {
		t.Fatalf("expected freshly resumed ModeTeamLead to include Active Team Roster + DISABLED on first turn, got:\n%s", afterResumeSys)
	}
	resumedA, err := cli.SessionResume(ctx, protocol.SessionResumeParams{Ref: chatA.SessionID, Root: repo})
	if err != nil {
		t.Fatalf("SessionResume(chatA): %v", err)
	}
	if resumedA.Status.SystemPromptID != "creative-assistant" {
		t.Fatalf("expected resumed chatA to retain per-chat SystemPromptID=creative-assistant, got %q", resumedA.Status.SystemPromptID)
	}
	reattachRes, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       resumedLead.SessionID,
		AttachSessionID: resumedA.SessionID,
	})
	if err != nil {
		t.Fatalf("TeamConfigure(re-attach): %v", err)
	}
	if len(reattachRes.Status.Team.Members) != 1 || reattachRes.Status.Team.Members[0].Name != "studio-creative-lead" || reattachRes.Status.Team.Members[0].Description != updatedDesc {
		t.Fatalf("expected savedMemberMeta to survive resume + re-attach, got %+v", reattachRes.Status.Team.Members)
	}
}

func TestTeamLeadScenarioMatrixRegressions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("DAEMON_TEST_KEY", "test-key")
	repoA := t.TempDir()
	repoB := t.TempDir()

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		writeSSETextDone(w, flusher, "ok")
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() { _ = srv.Close() }()

	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repoA); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ProjectOpen(ctx, repoB); err != nil {
		t.Fatal(err)
	}

	// 1. Custom prompt fan-out + spectator Settings/Cancel gates on leased member.
	member, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repoA, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.PromptsSave(ctx, protocol.PromptsSaveParams{
		SessionID: member.SessionID,
		Name:      "specialist",
		Body:      "You are the original specialist.",
		Create:    true,
	}); err != nil {
		t.Fatalf("PromptsSave(create): %v", err)
	}
	if _, err := cli.PromptsSelect(ctx, protocol.PromptsSelectParams{
		SessionID: member.SessionID,
		PresetID:  "specialist",
		Scope:     "chat",
	}); err != nil {
		t.Fatalf("PromptsSelect(specialist): %v", err)
	}

	leadA, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repoA, Mode: "team-lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       leadA.SessionID,
		AttachSessionID: member.SessionID,
		AttachRoleName:  "coder",
	}); err != nil {
		t.Fatalf("TeamConfigure(attach): %v", err)
	}

	// Cooperative member tuning: idle Cancel, MemoryMutate(setReadOnly), and
	// ProvidersSwitch are allowed on attached Team Members, while switching an
	// attached member into team-lead mode remains rejected.
	if err := cli.Cancel(ctx, member.SessionID, ""); err != nil {
		t.Fatalf("expected idle Cancel on attached member to succeed, got: %v", err)
	}
	if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
		SessionID: member.SessionID,
		Action:    "setReadOnly",
		ReadOnly:  true,
	}); err != nil {
		t.Fatalf("expected MemoryMutate(setReadOnly) on attached member to succeed, got: %v", err)
	}
	if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
		SessionID: member.SessionID,
		Action:    "setReadOnly",
		ReadOnly:  false,
	}); err != nil {
		t.Fatalf("expected MemoryMutate(setReadOnly=false) on attached member to succeed, got: %v", err)
	}
	if _, err := cli.ProvidersSwitch(ctx, protocol.ProvidersSwitchParams{
		SessionID:  member.SessionID,
		ProviderID: "local",
	}); err != nil {
		t.Fatalf("expected ProvidersSwitch on attached member to succeed, got: %v", err)
	}
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: member.SessionID,
		Path:      []string{"mode"},
		Args:      "team-lead",
	}); err == nil {
		t.Fatal("expected switching an attached Team Member to team-lead mode to be rejected")
	}

	// Sibling chat in locked repoA must not be allowed to enter ModeTeamLead.
	if _, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repoA, Mode: "team-lead"}); err == nil {
		t.Fatal("expected SessionNew(mode=team-lead) in locked repoA to be rejected")
	}

	// Renaming & deleting custom prompt from Lead A must fan out to leased member's ScopeChat!
	if _, err := cli.PromptsSave(ctx, protocol.PromptsSaveParams{
		SessionID:  leadA.SessionID,
		RenameFrom: "specialist",
		Name:       "senior-specialist",
		Body:       "You are the renamed senior specialist.",
	}); err != nil {
		t.Fatalf("PromptsSave(rename): %v", err)
	}
	memPromptsAfterRename, err := cli.PromptsList(ctx, member.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if memPromptsAfterRename.ChatID != "senior-specialist" {
		t.Fatalf("expected leased member ChatID to fan out rename to senior-specialist, got %q", memPromptsAfterRename.ChatID)
	}
	if _, err := cli.PromptsDelete(ctx, leadA.SessionID, "senior-specialist"); err != nil {
		t.Fatalf("PromptsDelete(from leadA): %v", err)
	}
	memPromptsAfterDel, err := cli.PromptsList(ctx, member.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if memPromptsAfterDel.ChatID != "" {
		t.Fatalf("expected leased member ChatID to clear after custom prompt delete, got %q", memPromptsAfterDel.ChatID)
	}

	// 2. Switching Lead A out of team-lead mode -> agent mode:
	// (a) another Team Lead can adopt Lead A, and (b) closing + resuming Lead A stays in agent mode!
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: leadA.SessionID,
		Path:      []string{"agent"},
	}); err != nil {
		t.Fatalf("OpsInvoke(leadA -> agent): %v", err)
	}
	if _, err := cli.Prompt(ctx, leadA.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "normal agent turn"}}); err != nil {
		t.Fatal(err)
	}
	_ = waitForTurnIdle(t, ctx, cli, leadA.SessionID)

	// Close & resume Lead A: must stay in "agent" mode, NOT revert to "team-lead"!
	if err := cli.SessionClose(ctx, leadA.SessionID); err != nil {
		t.Fatal(err)
	}
	resumedFormerLead, err := cli.SessionResume(ctx, protocol.SessionResumeParams{Ref: leadA.SessionID, Root: repoA})
	if err != nil {
		t.Fatalf("SessionResume(former leadA): %v", err)
	}
	if resumedFormerLead.Status.Mode != "agent" {
		t.Fatalf("expected deactivated Team Lead to resume in agent mode, got %q", resumedFormerLead.Status.Mode)
	}

	// And a new Team Lead B in repoB (with repoA granted) can adopt resumedFormerLead!
	leadB, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repoB, Mode: "team-lead"})
	if err != nil {
		t.Fatal(err)
	}
	adoptFormerRes, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       leadB.SessionID,
		GrantRoot:       repoA,
		AttachSessionID: resumedFormerLead.SessionID,
		AttachRoleName:  "former-lead-worker",
	})
	if err != nil {
		t.Fatalf("expected adopting deactivated former Team Lead to succeed, got: %v", err)
	}
	if len(adoptFormerRes.Status.Team.Members) != 1 || adoptFormerRes.Status.Team.Members[0].Name != "former-lead-worker" {
		t.Fatalf("unexpected adopted former lead summary: %+v", adoptFormerRes.Status.Team.Members)
	}
}

func TestTeamMembersPersistAndReattachAcrossRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repoA, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoB, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		writeSSETextDone(w, flusher, "ok")
	}))
	defer llm.Close()
	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	// Daemon #1: create a Team Lead in repoA, grant repoB, attach memberA (repoA) and memberB (repoB).
	srv1, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx1, cancel1 := context.WithCancel(t.Context())
	cli1 := newTestDaemonClient(t, ctx1, srv1)

	lead, err := cli1.SessionNew(ctx1, protocol.SessionNewParams{Root: repoA, Mode: "team-lead"})
	if err != nil {
		t.Fatalf("SessionNew lead: %v", err)
	}
	memA, err := cli1.SessionNew(ctx1, protocol.SessionNewParams{Root: repoA, Mode: "plan"})
	if err != nil {
		t.Fatalf("SessionNew memA: %v", err)
	}
	memB, err := cli1.SessionNew(ctx1, protocol.SessionNewParams{Root: repoB, Mode: "plan"})
	if err != nil {
		t.Fatalf("SessionNew memB: %v", err)
	}
	// Persist a turn in each session so JSONL resume records are guaranteed to exist.
	for _, sid := range []string{lead.SessionID, memA.SessionID, memB.SessionID} {
		if _, err := cli1.Prompt(ctx1, sid, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "init"}}); err != nil {
			t.Fatalf("Prompt(%s): %v", sid, err)
		}
		waitForTurnIdle(t, ctx1, cli1, sid)
	}
	if _, err := cli1.TeamConfigure(ctx1, protocol.TeamConfigureParams{
		SessionID: lead.SessionID,
		GrantRoot: repoB,
	}); err != nil {
		t.Fatalf("grant repoB: %v", err)
	}
	if _, err := cli1.TeamConfigure(ctx1, protocol.TeamConfigureParams{
		SessionID:             lead.SessionID,
		AttachSessionID:       memA.SessionID,
		AttachRoleName:        "backend",
		AttachRoleDescription: "Owns server code in repoA.",
	}); err != nil {
		t.Fatalf("attach memA: %v", err)
	}
	if _, err := cli1.TeamConfigure(ctx1, protocol.TeamConfigureParams{
		SessionID:             lead.SessionID,
		AttachSessionID:       memB.SessionID,
		AttachRoleName:        "frontend",
		AttachRoleDescription: "Owns UI code in repoB.",
	}); err != nil {
		t.Fatalf("attach memB: %v", err)
	}

	// Shut down Daemon #1 cleanly (simulating app quit/restart).
	cancel1()
	_ = srv1.Close()

	// Daemon #2: fresh daemon instance. Before resuming anything, verify cold
	// SessionList already surfaces IsTeamLead and non-live member lease badges
	// (including cross-project repoB).
	srv2, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv2.Close() }()
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	cli2 := newTestDaemonClient(t, ctx2, srv2)

	coldList, err := cli2.SessionList(ctx2, "", "")
	if err != nil {
		t.Fatalf("cold SessionList on srv2: %v", err)
	}
	listByID := make(map[string]protocol.SessionSummary, len(coldList.Sessions))
	for _, s := range coldList.Sessions {
		listByID[s.SessionID] = s
	}
	if !listByID[lead.SessionID].IsTeamLead {
		t.Fatalf("expected cold SessionList IsTeamLead=true for lead, got %+v", listByID[lead.SessionID])
	}
	if got := listByID[memA.SessionID]; got.Live || got.LeasedBySessionID != lead.SessionID || got.TeamMemberName != "backend" {
		t.Fatalf("expected non-live backend badge on memA in cold SessionList, got %+v", got)
	}
	if got := listByID[memB.SessionID]; got.Live || got.LeasedBySessionID != lead.SessionID || got.TeamMemberName != "frontend" {
		t.Fatalf("expected non-live frontend badge on cross-project memB in cold SessionList, got %+v", got)
	}

	// Resume ONLY the Team Lead session.
	resumedLead, err := cli2.SessionResume(ctx2, protocol.SessionResumeParams{
		Root: repoA,
		Ref:  lead.SessionID,
	})
	if err != nil {
		t.Fatalf("SessionResume lead on srv2: %v", err)
	}
	if resumedLead.Status.Mode != "team-lead" || resumedLead.Status.Team == nil {
		t.Fatalf("expected team-lead mode and Team status on resume, got mode=%q team=%+v", resumedLead.Status.Mode, resumedLead.Status.Team)
	}
	if len(resumedLead.Status.Team.Members) != 2 {
		t.Fatalf("expected 2 re-attached team members after restart, got %d: %+v", len(resumedLead.Status.Team.Members), resumedLead.Status.Team.Members)
	}

	byID := make(map[string]protocol.TeamMemberSummary, 2)
	for _, m := range resumedLead.Status.Team.Members {
		byID[m.SessionID] = m
	}
	if got := byID[memA.SessionID]; got.Name != "backend" || got.Description != "Owns server code in repoA." {
		t.Fatalf("unexpected restored memA: %+v", got)
	}
	if got := byID[memB.SessionID]; got.Name != "frontend" || got.Description != "Owns UI code in repoB." {
		t.Fatalf("unexpected restored memB: %+v", got)
	}

	// Because leadMS is registered before RestorePersistedMembers runs, restored
	// members must immediately report a non-empty LeasedBy.LeadTitle.
	for _, mid := range []string{memA.SessionID, memB.SessionID} {
		snap, sErr := cli2.SessionSnapshot(ctx2, mid)
		if sErr != nil {
			t.Fatalf("SessionSnapshot(%s) on srv2: %v", mid, sErr)
		}
		if snap.Session.Status.LeasedBy == nil || snap.Session.Status.LeasedBy.LeadSessionID != lead.SessionID {
			t.Fatalf("expected LeasedBy.LeadSessionID=%q on %s, got %+v", lead.SessionID, mid, snap.Session.Status.LeasedBy)
		}
		if strings.TrimSpace(snap.Session.Status.LeasedBy.LeadTitle) == "" {
			t.Fatalf("expected non-empty LeasedBy.LeadTitle on %s after restart, got %+v", mid, snap.Session.Status.LeasedBy)
		}
	}

	// Explicitly release memB, restart again (Daemon #3), and resume memA FIRST
	// (before opening Team Lead). Verify the owning Lead auto-resumes, memA
	// receives LeasedBy immediately, and released memB stays detached.
	if _, err := cli2.TeamConfigure(ctx2, protocol.TeamConfigureParams{
		SessionID:     lead.SessionID,
		ReleaseMember: memB.SessionID,
	}); err != nil {
		t.Fatalf("release memB: %v", err)
	}
	cancel2()
	_ = srv2.Close()

	srv3, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv3.Close() }()
	ctx3, cancel3 := context.WithCancel(t.Context())
	defer cancel3()
	cli3 := newTestDaemonClient(t, ctx3, srv3)

	resumedMemA3, err := cli3.SessionResume(ctx3, protocol.SessionResumeParams{
		Root: repoA,
		Ref:  memA.SessionID,
	})
	if err != nil {
		t.Fatalf("SessionResume memA first on srv3: %v", err)
	}
	if resumedMemA3.Status.LeasedBy == nil || resumedMemA3.Status.LeasedBy.LeadSessionID != lead.SessionID || resumedMemA3.Status.LeasedBy.MemberName != "backend" {
		t.Fatalf("expected memA-first resume to auto-attach to lead, got LeasedBy=%+v", resumedMemA3.Status.LeasedBy)
	}
	if strings.TrimSpace(resumedMemA3.Status.LeasedBy.LeadTitle) == "" {
		t.Fatalf("expected non-empty LeadTitle on memA-first resume, got %+v", resumedMemA3.Status.LeasedBy)
	}

	snapLead3, err := cli3.SessionSnapshot(ctx3, lead.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot lead on srv3 after memA-first resume: %v", err)
	}
	if snapLead3.Session.Status.Team == nil || len(snapLead3.Session.Status.Team.Members) != 1 || snapLead3.Session.Status.Team.Members[0].SessionID != memA.SessionID {
		t.Fatalf("expected only memA after release+member-first restart, got %+v", snapLead3.Session.Status.Team)
	}
}

func TestTeamMemberHumanModelAndOrchestratorTuningAnytime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	var lastConfigureResp atomic.Value
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		latestUser := latestUserPromptText(req)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(latestUser, "[TRY_OVERWRITE_ADOPTED]") {
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "tool" {
				lastConfigureResp.Store(last.Content)
				writeSSETextDone(w, flusher, "Configured.")
				return
			}
			idx := strings.Index(latestUser, "TARGET:")
			mID := strings.Fields(latestUser[idx+len("TARGET:"):])[0]
			args, _ := json.Marshal(map[string]any{
				"member_id":     mID,
				"mode":          "plan",
				"orchestrator":  false,
				"system_prompt": "sysadmin",
			})
			writeSSEToolCall(w, flusher, "cfg-1", "team_configure_member", string(args))
			return
		}

		writeSSETextDone(w, flusher, "Done.")
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repo); err != nil {
		t.Fatal(err)
	}

	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "team-lead", Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       lead.SessionID,
		AttachSessionID: adopted.SessionID,
		AttachRoleName:  "lead-coder",
	}); err != nil {
		t.Fatal(err)
	}

	// Human can configure per-mode routes, toggle Orchestrator, switch System
	// Prompt, and toggle YOLO on an attached Team Member without detaching!
	if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
		SessionID:  adopted.SessionID,
		Target:     "modes",
		Slot:       "plan",
		ProviderID: "local",
		Model:      "test-model",
		Scope:      "chat",
	}); err != nil {
		t.Fatalf("ModesSet(plan route) on attached member failed: %v", err)
	}
	orchOn := true
	if _, err := cli.ModelsSelect(ctx, protocol.ModelsSelectParams{
		SessionID:    adopted.SessionID,
		Orchestrator: &orchOn,
		Scope:        "chat",
	}); err != nil {
		t.Fatalf("ModelsSelect(Orchestrator=true) on attached member failed: %v", err)
	}
	if _, err := cli.PromptsSelect(ctx, protocol.PromptsSelectParams{
		SessionID: adopted.SessionID,
		PresetID:  "creative-assistant",
		Scope:     "chat",
	}); err != nil {
		t.Fatalf("PromptsSelect on attached member failed: %v", err)
	}
	if _, err := cli.SessionYolo(ctx, adopted.SessionID); err != nil {
		t.Fatalf("SessionYolo on attached member failed: %v", err)
	}

	// Team Lead calls team_configure_member trying to switch mode + overwrite
	// orchestrator & system_prompt: mode must switch to "plan", while
	// orchestrator and system_prompt must remain untouched with an explanatory note!
	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: fmt.Sprintf("[TRY_OVERWRITE_ADOPTED] TARGET:%s", adopted.SessionID),
	}}); err != nil {
		t.Fatal(err)
	}
	waitForTurnIdle(t, ctx, cli, lead.SessionID)

	rawResp, _ := lastConfigureResp.Load().(string)
	if !strings.Contains(rawResp, "managed by the user") {
		t.Fatalf("expected team_configure_member note about user-managed config, got: %s", rawResp)
	}
	snap, err := cli.SessionSnapshot(ctx, adopted.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Session.Status.Mode != "plan" {
		t.Fatalf("expected mode=plan after team_configure_member, got %q", snap.Session.Status.Mode)
	}
	if snap.Session.Status.SystemPromptID != "creative-assistant" {
		t.Fatalf("expected user system prompt 'creative-assistant' preserved, got %q", snap.Session.Status.SystemPromptID)
	}
	if !snap.Session.Status.OrchestratorEnabled {
		t.Fatal("expected user Orchestrator=true preserved on adopted member")
	}
	if snap.Session.Status.LeasedBy == nil || !snap.Session.Status.LeasedBy.Adopted {
		t.Fatalf("expected LeasedBy.Adopted=true, got %+v", snap.Session.Status.LeasedBy)
	}
}

func TestTeamLeadWaitAndHandoffOnHumanMemberTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	humanTurnStarted := make(chan struct{}, 1)
	releaseHumanTurn := make(chan struct{})
	var leadSendOutcome atomic.Value

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		latestUser := latestUserPromptText(req)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(latestUser, "[SLOW_HUMAN_TURN]") {
			writeSSEChunk(w, flusher, "Answering human...", "")
			select {
			case humanTurnStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseHumanTurn:
				writeSSETextDone(w, flusher, "Human turn finished.")
			case <-r.Context().Done():
			}
			return
		}

		if strings.Contains(latestUser, "[LEAD_HANDOFF_SEND]") {
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "tool" {
				leadSendOutcome.Store(last.Content)
				writeSSETextDone(w, flusher, "Handoff succeeded.")
				return
			}
			idx := strings.Index(latestUser, "TARGET:")
			mID := strings.Fields(latestUser[idx+len("TARGET:"):])[0]
			args, _ := json.Marshal(map[string]any{
				"member_id": mID,
				"prompt":    "Now take over for Team Lead.",
				"wait":      true,
			})
			writeSSEToolCall(w, flusher, "h-1", "team_send", string(args))
			return
		}

		writeSSETextDone(w, flusher, "Team Lead turn completed cleanly.")
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")
	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)
	if _, err := cli.ProjectOpen(ctx, repo); err != nil {
		t.Fatal(err)
	}

	lead, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "team-lead", Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	mem, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       lead.SessionID,
		AttachSessionID: mem.SessionID,
		AttachRoleName:  "coder",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Human prompts the attached member while Team Lead is idle.
	if _, err := cli.Prompt(ctx, mem.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "[SLOW_HUMAN_TURN] explain this file",
	}}); err != nil {
		t.Fatalf("human prompt on idle attached member failed: %v", err)
	}
	select {
	case <-humanTurnStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for human turn to start")
	}

	// 2. While the human turn is still running, prompt Team Lead to send to mem!
	if _, err := cli.Prompt(ctx, lead.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: fmt.Sprintf("[LEAD_HANDOFF_SEND] TARGET:%s", mem.SessionID),
	}}); err != nil {
		t.Fatalf("lead prompt during human member turn failed: %v", err)
	}

	// Give Team Lead a moment to hit team_send and block on WaitForTurnIdle/gate.
	time.Sleep(120 * time.Millisecond)

	// 3. Release the human turn -> Team Lead must wake up, run its turn on mem,
	// and complete without any "already has an active turn" error!
	close(releaseHumanTurn)
	waitForTurnIdle(t, ctx, cli, lead.SessionID)
	waitForTurnIdle(t, ctx, cli, mem.SessionID)

	rawToolResp, _ := leadSendOutcome.Load().(string)
	if !strings.Contains(rawToolResp, `"status":"completed"`) || !strings.Contains(rawToolResp, "Team Lead turn completed cleanly") {
		t.Fatalf("expected seamless Team Lead handoff after human turn, got tool result: %s", rawToolResp)
	}
}
