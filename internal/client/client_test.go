package client_test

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func startMockLLM(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		chunk, _ := json.Marshal(map[string]any{
			"id":     "c-1",
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"role": "assistant", "content": "attached reply ok"},
				"finish_reason": "stop",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// startAttachTestDaemon serves an in-memory daemon whose only provider is the
// mock LLM at llmURL, and returns an initialized client plus a new session.
func startAttachTestDaemon(t *testing.T, ctx context.Context, llmURL string) (*pkgclient.Client, *protocol.SessionHandle) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("CLIENT_TEST_KEY", "test-key")

	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{
  "providers": {
    "active": "mock",
    "custom": {
      "mock": {
        "displayName": "Mock",
        "baseUrl": %q,
        "apiKeyEnvVar": "CLIENT_TEST_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "mock-model"
      }
    }
  },
  "sagittarius": { "sessions": { "autoTitle": "off" } }
}`, llmURL+"/v1")
	if err := os.WriteFile(filepath.Join(sagDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := pkgclient.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "test-tui", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	handle, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir(), Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	return cli, handle
}

func TestAttachedAppPromptSlashAndInMemoryCompletion(t *testing.T) {
	llm := startMockLLM(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cli, handle := startAttachTestDaemon(t, ctx, llm.URL)

	app, _, err := client.AttachSession(ctx, cli, handle.SessionID, "tui-1", nil)
	if err != nil {
		t.Fatalf("AttachSession: %v", err)
	}
	defer app.Close()

	// Completion runs from prefetched cache without blocking.
	comps := app.Complete("/hel")
	if len(comps.Items) == 0 || comps.Items[0].Label != "/help" {
		t.Fatalf("Complete(/hel) = %+v, want /help", comps)
	}

	// Slash command invocation over AttachedApp.
	slashCh, err := app.HandleInput(ctx, "/mode show")
	if err != nil {
		t.Fatalf("HandleInput(/mode show): %v", err)
	}
	var slashOut strings.Builder
	for ev := range slashCh {
		slashOut.WriteString(ev.Text)
	}
	if !strings.Contains(strings.ToLower(slashOut.String()), "agent") {
		t.Fatalf("/mode show output = %q", slashOut.String())
	}

	// Prompt turn over AttachedApp.
	turnCh, err := app.HandleInput(ctx, "hello daemon")
	if err != nil {
		t.Fatalf("HandleInput(prompt): %v", err)
	}
	var reply strings.Builder
	for ev := range turnCh {
		reply.WriteString(ev.Text)
	}
	if !strings.Contains(reply.String(), "attached reply ok") {
		t.Fatalf("prompt output = %q, want attached reply ok", reply.String())
	}
}

// startToolCallMockLLM asks for one write_file call on the first round of a
// turn and replies with text once the tool result is in the history.
func startToolCallMockLLM(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sawTool := len(body.Messages) > 0 && body.Messages[len(body.Messages)-1].Role == "tool"

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		delta := map[string]any{"role": "assistant", "content": "done"}
		finish := "stop"
		if !sawTool {
			args, _ := json.Marshal(map[string]string{"file_path": "shared.txt", "content": "x\n"})
			delta = map[string]any{
				"role": "assistant",
				"tool_calls": []map[string]any{{
					"index":    0,
					"id":       "call_shared_1",
					"type":     "function",
					"function": map[string]any{"name": "write_file", "arguments": string(args)},
				}},
			}
			finish = "tool_calls"
		}
		chunk, _ := json.Marshal(map[string]any{
			"id":      "c-tool",
			"object":  "chat.completion.chunk",
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestAttachedAppPromptAnsweredByAnotherClient verifies that when another
// client answers an approval this TUI is showing, the TUI's turn stream gets a
// StreamPromptResolved naming who answered, the turn still completes, and a
// late local answer is not sent.
func TestAttachedAppPromptAnsweredByAnotherClient(t *testing.T) {
	llm := startToolCallMockLLM(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cli, _ := startAttachTestDaemon(t, ctx, llm.URL)

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir(), Approval: "default"})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	app, _, err := client.AttachSession(ctx, cli, sess.SessionID, "tui-local", nil)
	if err != nil {
		t.Fatalf("AttachSession: %v", err)
	}
	defer app.Close()

	requests := make(chan string, 1)
	cli.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventInteractionRequest && ev.Interaction != nil {
			requests <- ev.Interaction.InteractionID
		}
	})

	turn, err := app.HandleInput(ctx, "write it")
	if err != nil {
		t.Fatalf("HandleInput: %v", err)
	}

	var confirm, resolved ui.StreamEvent
	sawDone := false
	for ev := range turn {
		switch ev.Type {
		case ui.StreamToolConfirm:
			confirm = ev
			var id string
			select {
			case id = <-requests:
			case <-ctx.Done():
				t.Fatal("no interaction_request seen by the other subscriber")
			}
			if err := cli.RespondInteraction(ctx, protocol.InteractionRespondParams{
				SessionID:     sess.SessionID,
				InteractionID: id,
				Decision:      protocol.DecisionOnce,
				ClientID:      "gui-other",
			}); err != nil {
				t.Fatalf("RespondInteraction(other client): %v", err)
			}
		case ui.StreamPromptResolved:
			resolved = ev
			// A late local answer must be dropped, not sent: the buffered
			// channel accepts it and nothing else should happen.
			confirm.ConfirmReply <- ui.ConfirmDeny
		case ui.StreamDone:
			sawDone = true
		}
	}

	if confirm.ConfirmReply == nil {
		t.Fatal("TUI never received StreamToolConfirm")
	}
	if resolved.Type != ui.StreamPromptResolved {
		t.Fatal("TUI never received StreamPromptResolved after another client answered")
	}
	if resolved.ResolvedDecision != ui.ConfirmOnce || !strings.Contains(resolved.Text, "gui-other") {
		t.Fatalf("StreamPromptResolved = %+v, want approved once by gui-other", resolved)
	}
	if !sawDone {
		t.Fatal("turn stream closed without StreamDone")
	}
}

// blockingUI is a ui.UI whose render and status calls block until release is
// closed, standing in for a stalled Bubble Tea program or a slow Google Chat
// request.
type blockingUI struct {
	release chan struct{}
	entered chan struct{}
	once    sync.Once
	renders atomic.Int64
}

func (b *blockingUI) wait() {
	b.once.Do(func() { close(b.entered) })
	<-b.release
}

func (b *blockingUI) Run(context.Context, ui.App) error { return ui.ErrNotRunning }
func (b *blockingUI) RenderStream(ui.StreamEvent) error {
	b.wait()
	b.renders.Add(1)
	return nil
}
func (b *blockingUI) SetStatus(ui.StatusBar) error { b.wait(); return nil }
func (b *blockingUI) PromptInput() (string, error) { return "", ui.ErrNotRunning }
func (b *blockingUI) ShowError(error) error        { return nil }

// startChattyMockLLM streams chunks deltas per reply, alternating reasoning
// and text so the daemon cannot coalesce them, so one turn produces more
// notifications than the JSON-RPC notification queue holds.
func startChattyMockLLM(t *testing.T, chunks int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for i := range chunks {
			finish := any(nil)
			if i == chunks-1 {
				finish = "stop"
			}
			delta := map[string]any{"role": "assistant", "content": "x"}
			if i%2 == 0 {
				delta = map[string]any{"role": "assistant", "reasoning_content": "r"}
			}
			chunk, _ := json.Marshal(map[string]any{
				"id":     "c-chatty",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         delta,
					"finish_reason": finish,
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
			// Trickle like a real model so the daemon's per-subscriber queue
			// keeps draining and the backlog builds up on the client instead.
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(chattyChunkDelay)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const chattyChunkDelay = 200 * time.Microsecond

// TestAttachedAppBlockedUIDoesNotStallCalls verifies that a target UI which
// stops consuming events cannot wedge the client connection: other RPCs still
// complete while thousands of events for another client's turn arrive.
func TestAttachedAppBlockedUIDoesNotStallCalls(t *testing.T) {
	const deltas = 3000
	llm := startChattyMockLLM(t, deltas)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cli, handle := startAttachTestDaemon(t, ctx, llm.URL)

	blocked := &blockingUI{release: make(chan struct{}), entered: make(chan struct{})}
	app, _, err := client.AttachSession(ctx, cli, handle.SessionID, "tui-blocked", blocked)
	if err != nil {
		t.Fatalf("AttachSession: %v", err)
	}
	defer app.Close()
	defer close(blocked.release)

	// A turn started by "another client" streams to the target UI, not to a
	// turn channel owned by this app.
	if _, err := cli.Prompt(ctx, handle.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "go"}}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-blocked.entered:
	case <-ctx.Done():
		t.Fatal("target UI never received an event")
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
		snap, err := cli.SessionSnapshot(callCtx, handle.SessionID)
		callCancel()
		if err != nil {
			t.Fatalf("SessionSnapshot while UI is blocked: %v", err)
		}
		if snap.ActiveTurn == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("turn did not finish while UI was blocked")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
