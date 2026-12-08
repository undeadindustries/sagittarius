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
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestE2E_MockDaemonChangesFlow exercises the full Changes review lifecycle
// over a real daemon subprocess and mock LLM server:
// two agent turns writing two files -> changes/list -> changes/diff ->
// changes/reject hunk -> /undo restores it -> changes/accept ->
// changes/rejectTurn -> external edit conflict (-32016).
func TestE2E_MockDaemonChangesFlow(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)

	// Scripted OpenAI-compatible mock server:
	// Turn 1: write_file alpha.txt -> "Done turn 1."
	// Turn 2: write_file beta.txt  -> "Done turn 2."
	writeSSELine := func(w http.ResponseWriter, payload string) {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
	}
	var step atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"object":"list","data":[{"id":%q}]}`, mockModel)
			return
		}
		var req struct {
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		lastRole := ""
		if len(req.Messages) > 0 {
			lastRole = req.Messages[len(req.Messages)-1].Role
		}
		if lastRole == "tool" {
			writeSSELine(w, `{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"Done."},"finish_reason":null}]}`)
			writeSSELine(w, `{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}

		n := step.Add(1)
		var argsJSON string
		if n == 1 {
			argsJSON = `{"file_path":"alpha.txt","content":"line1\nALPHA_NEW\nline3\n"}`
		} else {
			argsJSON = `{"file_path":"beta.txt","content":"beta1\nBETA_NEW\n"}`
		}
		callID := fmt.Sprintf("call_%d", n)
		chunk, _ := json.Marshal(map[string]any{
			"id":     "c",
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
							"name":      "write_file",
							"arguments": argsJSON,
						},
					}},
				},
			}},
		})
		writeSSELine(w, string(chunk))
		writeSSELine(w, `{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(srv.Close)

	home := mockHome(t, srv.URL, mockModel)
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "alpha.txt"), []byte("line1\nalpha_old\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "beta.txt"), []byte("beta1\nbeta_old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "sag-e2e-chg-*")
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
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var dErr error
		cli, dErr = client.Dial(ctx, sockPath)
		if dErr == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if cli == nil {
		t.Fatalf("daemon socket %s not ready", sockPath)
	}
	t.Cleanup(func() { _ = cli.Close() })

	turnDone := make(chan string, 8)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case turnDone <- ev.TurnID:
			default:
			}
		}
	})

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "e2e-changes", Version: "1"})
	if err != nil || !initRes.Capabilities.Changes {
		t.Fatalf("Initialize: res=%+v err=%v", initRes, err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: work, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	runPrompt := func(text string) {
		t.Helper()
		turnID, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: text}})
		if err != nil {
			t.Fatalf("Prompt(%q): %v", text, err)
		}
		for {
			select {
			case tid := <-turnDone:
				if tid == turnID {
					return
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for turn %s", turnID)
			}
		}
	}

	runPrompt("edit alpha")
	runPrompt("edit beta")

	listRes, err := cli.ChangesList(ctx, protocol.ChangesListParams{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("ChangesList: %v", err)
	}
	if !listRes.Enabled || len(listRes.Files) != 2 || len(listRes.Turns) != 2 {
		t.Fatalf("expected 2 files across 2 turns, got %+v", listRes)
	}

	diffAlpha, err := cli.ChangesDiff(ctx, protocol.ChangesDiffParams{SessionID: sess.SessionID, Path: "alpha.txt"})
	if err != nil || len(diffAlpha.Hunks) != 1 {
		t.Fatalf("ChangesDiff alpha.txt: res=%+v err=%v", diffAlpha, err)
	}

	// Reject alpha hunk -> alpha.txt reverts.
	rejRes, err := cli.ChangesReject(ctx, protocol.ChangesRejectParams{
		SessionID: sess.SessionID,
		Path:      "alpha.txt",
		HunkIDs:   []string{diffAlpha.Hunks[0].ID},
		IfHash:    diffAlpha.NewHash,
	})
	if err != nil {
		t.Fatalf("ChangesReject alpha.txt: %v", err)
	}
	gotAlpha, _ := os.ReadFile(filepath.Join(work, "alpha.txt"))
	if string(gotAlpha) != "line1\nalpha_old\nline3\n" {
		t.Fatalf("alpha.txt after reject = %q", string(gotAlpha))
	}

	// /undo via ops/invoke restores the rejected write!
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: sess.SessionID,
		Path:      []string{"undo"},
	}); err != nil {
		t.Fatalf("OpsInvoke /undo: %v", err)
	}
	gotAlpha, _ = os.ReadFile(filepath.Join(work, "alpha.txt"))
	if string(gotAlpha) != "line1\nALPHA_NEW\nline3\n" {
		t.Fatalf("alpha.txt after /undo = %q", string(gotAlpha))
	}
	_ = rejRes

	// Accept alpha.txt -> only beta.txt remains pending.
	if _, err := cli.ChangesAccept(ctx, protocol.ChangesAcceptParams{SessionID: sess.SessionID, Path: "alpha.txt"}); err != nil {
		t.Fatalf("ChangesAccept alpha.txt: %v", err)
	}
	listRes, err = cli.ChangesList(ctx, protocol.ChangesListParams{SessionID: sess.SessionID})
	if err != nil || len(listRes.Files) != 1 || listRes.Files[0].Path != "beta.txt" {
		t.Fatalf("expected only beta.txt pending, got %+v err=%v", listRes, err)
	}

	// External edit on beta.txt triggers ErrCodeFSConflict on RejectTurn(2).
	if err := os.WriteFile(filepath.Join(work, "beta.txt"), []byte("user edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = cli.ChangesRejectTurn(ctx, protocol.ChangesRejectTurnParams{SessionID: sess.SessionID, Turn: 2})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeFSConflict) {
		t.Fatalf("expected ErrCodeFSConflict on externally edited beta.txt, got %v", err)
	}

	// Restore agent bytes and reject Turn 2 cleanly -> pending list empty.
	if err := os.WriteFile(filepath.Join(work, "beta.txt"), []byte("beta1\nBETA_NEW\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ChangesRejectTurn(ctx, protocol.ChangesRejectTurnParams{SessionID: sess.SessionID, Turn: 2}); err != nil {
		t.Fatalf("ChangesRejectTurn(2): %v", err)
	}
	listRes, err = cli.ChangesList(ctx, protocol.ChangesListParams{SessionID: sess.SessionID})
	if err != nil || len(listRes.Files) != 0 {
		t.Fatalf("expected 0 pending files after reject turn 2, got %+v err=%v", listRes, err)
	}
}
