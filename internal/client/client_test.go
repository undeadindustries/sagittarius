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
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/protocol"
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

func TestAttachedAppPromptSlashAndInMemoryCompletion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("CLIENT_TEST_KEY", "test-key")

	llm := startMockLLM(t)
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
}`, llm.URL+"/v1")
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
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	defer func() { _ = cli.Close() }()

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "test-tui", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	repo := t.TempDir()
	handle, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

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
