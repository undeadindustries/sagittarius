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

	// Sibling lock: mutating ModeAgent chat in the locked project is blocked, while ModeAsk chat is allowed!
	if _, err := cli.Prompt(ctx, siblingAgent.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "edit files"}}); err == nil {
		t.Fatal("expected unleased ModeAgent sibling chat in locked project to be rejected")
	}
	if _, err := cli.Prompt(ctx, siblingAsk.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "quick read-only question"}}); err != nil {
		t.Fatalf("expected unleased ModeAsk sibling chat to be allowed in locked project, got: %v", err)
	}
	waitForTurnIdle(t, ctx, cli, siblingAsk.SessionID)

	// Direct human prompt on leased member MUST be rejected!
	if _, err := cli.Prompt(ctx, mem1.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "direct user prompt"}}); err == nil {
		t.Fatal("expected human prompt on leased member to be rejected")
	}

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

	// 3. Spectator mutation bypasses on leased member must be rejected (session/yolo).
	if _, err := cli.SessionYolo(ctx, memberID); err == nil {
		t.Fatal("expected session/yolo on leased Team Member to be rejected")
	}

	// 4. Unleased sibling in ModeAsk in a locked project must still block !bang prompts!
	siblingAsk, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Prompt(ctx, siblingAsk.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "!echo blocked",
	}}); err == nil {
		t.Fatal("expected !bang prompt on ModeAsk sibling in locked project to be rejected")
	}
}
