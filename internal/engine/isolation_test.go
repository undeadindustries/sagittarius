package engine_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/diagnostics"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// TestMain serves as a tiny fake LSP server when invoked with
// SAG_FAKE_ISOLATION_LSP=1 so TestTwoSessionIsolation can exercise real
// Runtime.LSPPool subprocesses and verify their working directories without
// requiring gopls on the test host.
func TestMain(m *testing.M) {
	if os.Getenv("SAG_FAKE_ISOLATION_LSP") == "1" {
		runFakeIsolationLSP()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runFakeIsolationLSP() {
	if marker := os.Getenv("SAG_LSP_CWD_MARKER"); marker != "" {
		if wd, err := os.Getwd(); err == nil {
			_ = os.WriteFile(filepath.Join(wd, marker), []byte(wd), 0o600)
		}
	}
	r := bufio.NewReader(os.Stdin)
	for {
		length := 0
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if after, ok := strings.CutPrefix(strings.ToLower(line), "content-length:"); ok {
				length, _ = strconv.Atoi(strings.TrimSpace(after))
			}
		}
		if length <= 0 {
			continue
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(r, payload); err != nil {
			return
		}
		var msg struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			reply, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"capabilities": map[string]any{}},
			})
			_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(reply), reply)
		case "shutdown":
			reply, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  nil,
			})
			_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(reply), reply)
		case "exit":
			return
		}
	}
}

func newIsolationMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)

		sawTool := false
		lastUser := ""
		for i := len(body.Messages) - 1; i >= 0; i-- {
			if body.Messages[i].Role == "user" {
				lastUser = string(body.Messages[i].Content)
				for j := i + 1; j < len(body.Messages); j++ {
					if body.Messages[j].Role == "tool" {
						sawTool = true
					}
				}
				break
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		tag := "alpha"
		if strings.Contains(strings.ToLower(lastUser), "beta") {
			tag = "beta"
		}

		switch {
		case !sawTool && strings.Contains(lastUser, "WRITE_STEP"):
			args, _ := json.Marshal(map[string]string{
				"file_path": "artifact-" + tag + ".txt",
				"content":   tag + "-secret-payload\n",
			})
			writeSSEChunk(w, map[string]any{
				"id":     "iso-w-" + tag,
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_write_" + tag,
							"type":  "function",
							"function": map[string]any{
								"name":      "write_file",
								"arguments": string(args),
							},
						}},
					},
					"finish_reason": "tool_calls",
				}},
			})
		case !sawTool && strings.Contains(lastUser, "SPILL_STEP"):
			args, _ := json.Marshal(map[string]string{
				"command": "cat big-" + tag + ".txt",
			})
			writeSSEChunk(w, map[string]any{
				"id":     "iso-s-" + tag,
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_spill_" + tag,
							"type":  "function",
							"function": map[string]any{
								"name":      "run_shell_command",
								"arguments": string(args),
							},
						}},
					},
					"finish_reason": "tool_calls",
				}},
			})
		default:
			writeSSEChunk(w, map[string]any{
				"id":     "iso-done-" + tag,
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{"role": "assistant", "content": "completed-" + tag},
					"finish_reason": "stop",
				}},
			})
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeSSEChunk(w http.ResponseWriter, v any) {
	b, _ := json.Marshal(v)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := exec.LookPath("git"); err == nil {
		cmd := exec.Command("git", "init", "-q", dir)
		_ = cmd.Run()
	}
	return dir
}

func drainAppInput(ctx context.Context, app *agent.App, input string) error {
	ch, err := app.HandleInput(ctx, input)
	if err != nil {
		return err
	}
	var firstErr error
	for ev := range ch {
		if ev.Type == ui.StreamError && firstErr == nil {
			if ev.Err != nil {
				firstErr = ev.Err
			} else {
				firstErr = fmt.Errorf("stream error: %s", ev.Text)
			}
		}
	}
	return firstErr
}

// TestTwoSessionIsolation verifies two concurrent engine.OpenSession instances
// rooted at separate repositories in a single process produce zero cross-talk
// across written files, snapshots, checkpoints, /chat debug dumps, project
// MEMORY.md, spill directories, session JSONL files, runner histories, and LSP
// server working directories.
func TestTwoSessionIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("ISO_API_KEY", "test-isolation-key")
	withEmptyCredentials(t)

	unrelatedCwd := t.TempDir()
	t.Chdir(unrelatedCwd)

	mockSrv := newIsolationMockServer(t)
	globalSagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(globalSagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := fmt.Sprintf(`{
  "providers": {
    "active": "mock",
    "custom": {
      "mock": {
        "displayName": "Mock",
        "baseUrl": %q,
        "apiKeyEnvVar": "ISO_API_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "iso-model"
      }
    }
  },
  "sagittarius": {
    "sessions": { "autoTitle": "off" },
    "verify": { "autoCheckAfterWrite": false }
  }
}`, mockSrv.URL+"/v1")
	if err := os.WriteFile(filepath.Join(globalSagDir, "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	repoA := initTempGitRepo(t)
	repoB := initTempGitRepo(t)

	// Seed oversized files (>64 KiB) so run_shell_command spills output into each
	// session's per-project spill directory.
	bigA := strings.Repeat("ALPHA_SPILL_LINE_0123456789ABCDEF\n", 2400)
	bigB := strings.Repeat("BETA_SPILL_LINE_FEDCBA9876543210\n", 2400)
	if err := os.WriteFile(filepath.Join(repoA, "big-alpha.txt"), []byte(bigA), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoB, "big-beta.txt"), []byte(bigB), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	openFor := func(root, tag string) (*engine.Session, *agent.App) {
		host := tools.LocalHost{
			BaseEnv: append(os.Environ(),
				"SAG_FAKE_ISOLATION_LSP=1",
				"SAG_LSP_CWD_MARKER=.lsp-cwd-"+tag,
			),
		}
		sess, openErr := engine.OpenSession(ctx, engine.Options{
			Root:         root,
			SessionID:    engine.NewSessionID(),
			ApprovalMode: agent.ApprovalYolo,
			Host:         host,
		})
		if openErr != nil {
			t.Fatalf("OpenSession(%s): %v", root, openErr)
		}
		app := agent.NewApp(agent.AppConfig{
			Runner:         sess.Runner,
			Runtime:        sess.Runtime,
			ProviderLabel:  "Mock",
			Model:          sess.Runner.Model(),
			Loader:         sess.Docs.Loader(),
			Settings:       sess.Docs.Global,
			Documents:      sess.Docs,
			SessionID:      sess.SessionID,
			BaseProviderID: sess.BaseProviderID,
		})
		return sess, app
	}

	sessA, appA := openFor(repoA, "alpha")
	defer func() { _ = sessA.Close() }()
	sessB, appB := openFor(repoB, "beta")
	defer func() { _ = sessB.Close() }()

	if sessA.SessionID == sessB.SessionID {
		t.Fatalf("sessions received identical SessionID %q", sessA.SessionID)
	}

	lspSpec := &diagnostics.ServerSpec{Command: testExe, Args: []string{"-test.run=^$"}}

	driveOne := func(sess *engine.Session, app *agent.App, tag string) error {
		if err := drainAppInput(ctx, app, "WRITE_STEP "+tag); err != nil {
			return fmt.Errorf("%s write turn: %w", tag, err)
		}
		if err := drainAppInput(ctx, app, "SPILL_STEP "+tag); err != nil {
			return fmt.Errorf("%s spill turn: %w", tag, err)
		}
		if err := drainAppInput(ctx, app, "/chat save "+tag+"-cp"); err != nil {
			return fmt.Errorf("%s /chat save: %w", tag, err)
		}
		if err := drainAppInput(ctx, app, "/chat debug"); err != nil {
			return fmt.Errorf("%s /chat debug: %w", tag, err)
		}
		if err := drainAppInput(ctx, app, "/memory add --project "+tag+"-memory-fact"); err != nil {
			return fmt.Errorf("%s /memory add: %w", tag, err)
		}
		if _, err := sess.Runtime.LSPPool.GetOrCreate(ctx, sess.Root, lspSpec); err != nil {
			return fmt.Errorf("%s lsp start: %w", tag, err)
		}
		return nil
	}

	var g errgroup.Group
	g.Go(func() error { return driveOne(sessA, appA, "alpha") })
	g.Go(func() error { return driveOne(sessB, appB, "beta") })
	if err := g.Wait(); err != nil {
		t.Fatalf("concurrent session execution failed: %v", err)
	}

	// Process working directory must remain completely untouched.
	cwdEntries, err := os.ReadDir(unrelatedCwd)
	if err != nil {
		t.Fatalf("ReadDir(unrelatedCwd): %v", err)
	}
	if len(cwdEntries) != 0 {
		t.Fatalf("unrelated process cwd polluted with %d entries", len(cwdEntries))
	}

	assertRepoIsolated := func(sess *engine.Session, app *agent.App, ownTag, otherTag string) {
		t.Helper()
		root := sess.Root

		// 1. Written file & absence of sibling's file.
		ownFile := filepath.Join(root, "artifact-"+ownTag+".txt")
		if data, err := os.ReadFile(ownFile); err != nil || !strings.Contains(string(data), ownTag+"-secret-payload") {
			t.Fatalf("%s: written artifact missing or wrong: err=%v data=%q", ownTag, err, data)
		}
		if _, err := os.Stat(filepath.Join(root, "artifact-"+otherTag+".txt")); !os.IsNotExist(err) {
			t.Fatalf("%s: sibling artifact leaked into %s", ownTag, root)
		}

		// 2. Snapshot /diff isolated per session.
		diffCh, err := app.HandleInput(ctx, "/diff")
		if err != nil {
			t.Fatalf("%s /diff: %v", ownTag, err)
		}
		var diffOut strings.Builder
		for ev := range diffCh {
			diffOut.WriteString(ev.Text)
		}
		if !strings.Contains(diffOut.String(), ownTag+"-secret-payload") || strings.Contains(diffOut.String(), otherTag+"-secret-payload") {
			t.Fatalf("%s /diff cross-talk:\n%s", ownTag, diffOut.String())
		}

		// 3. Checkpoints isolated under each project's ChatsDir.
		chatsDir, err := session.ChatsDir(root)
		if err != nil {
			t.Fatalf("%s ChatsDir: %v", ownTag, err)
		}
		if _, err := os.Stat(filepath.Join(chatsDir, "checkpoints", "checkpoint-"+ownTag+"-cp.jsonl")); err != nil {
			t.Fatalf("%s checkpoint missing: %v", ownTag, err)
		}
		if _, err := os.Stat(filepath.Join(chatsDir, "checkpoints", "checkpoint-"+otherTag+"-cp.jsonl")); !os.IsNotExist(err) {
			t.Fatalf("%s chatsDir contains sibling checkpoint", ownTag)
		}

		// 4. /chat debug JSON written in session root and free of sibling text.
		matches, err := filepath.Glob(filepath.Join(root, "sagittarius-request-*.json"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("%s debug request dump missing in %s (err=%v)", ownTag, root, err)
		}
		for _, m := range matches {
			raw, err := os.ReadFile(m)
			if err != nil {
				t.Fatalf("read debug dump %s: %v", m, err)
			}
			if strings.Contains(strings.ToLower(string(raw)), otherTag+"-secret-payload") {
				t.Fatalf("%s debug dump leaked sibling payload", ownTag)
			}
		}

		// 5. Project MEMORY.md isolated.
		memRaw, err := os.ReadFile(filepath.Join(root, ".sagittarius", "MEMORY.md"))
		if err != nil {
			t.Fatalf("%s MEMORY.md missing: %v", ownTag, err)
		}
		if !strings.Contains(string(memRaw), ownTag+"-memory-fact") || strings.Contains(string(memRaw), otherTag+"-memory-fact") {
			t.Fatalf("%s MEMORY.md cross-talk: %q", ownTag, string(memRaw))
		}

		// 6. Spill files isolated under ProjectTmpDir(root)/spill.
		tmpDir, err := storage.ProjectTmpDir(root)
		if err != nil {
			t.Fatalf("%s ProjectTmpDir: %v", ownTag, err)
		}
		spills, err := filepath.Glob(filepath.Join(tmpDir, "spill", "sagittarius-spill-*.log"))
		if err != nil || len(spills) == 0 {
			t.Fatalf("%s spill file missing under %s/spill (err=%v)", ownTag, tmpDir, err)
		}
		upperOwn := strings.ToUpper(ownTag) + "_SPILL_LINE"
		upperOther := strings.ToUpper(otherTag) + "_SPILL_LINE"
		sawOwnSpill := false
		for _, sp := range spills {
			raw, err := os.ReadFile(sp)
			if err != nil {
				t.Fatalf("read spill %s: %v", sp, err)
			}
			if strings.Contains(string(raw), upperOwn) {
				sawOwnSpill = true
			}
			if strings.Contains(string(raw), upperOther) {
				t.Fatalf("%s spill file %s leaked sibling output", ownTag, sp)
			}
		}
		if !sawOwnSpill {
			t.Fatalf("%s spill files did not contain %s", ownTag, upperOwn)
		}

		// 7. Session JSONL files isolated.
		infos, err := session.ListSessions(chatsDir, "")
		if err != nil || len(infos) != 1 {
			t.Fatalf("%s ListSessions = %d (err=%v), want 1", ownTag, len(infos), err)
		}
		if infos[0].ID != sess.SessionID {
			t.Fatalf("%s recorded session ID = %q, want %q", ownTag, infos[0].ID, sess.SessionID)
		}
		sessRaw, err := os.ReadFile(filepath.Join(chatsDir, infos[0].FileName))
		if err != nil {
			t.Fatalf("read session file: %v", err)
		}
		if strings.Contains(strings.ToLower(string(sessRaw)), otherTag+"-secret-payload") {
			t.Fatalf("%s session JSONL leaked sibling content", ownTag)
		}

		// 8. In-memory Runner.History() isolated.
		histBytes, _ := json.Marshal(sess.Runner.History())
		if !strings.Contains(strings.ToLower(string(histBytes)), ownTag) || strings.Contains(strings.ToLower(string(histBytes)), otherTag) {
			t.Fatalf("%s runner history cross-talk: %s", ownTag, string(histBytes))
		}

		// 9. LSP server started in its own workspace root with its own Host.Env.
		lspCwd, err := os.ReadFile(filepath.Join(root, ".lsp-cwd-"+ownTag))
		if err != nil {
			t.Fatalf("%s LSP server did not start in %s: %v", ownTag, root, err)
		}
		if strings.TrimSpace(string(lspCwd)) != root {
			t.Fatalf("%s LSP cwd = %q, want %q", ownTag, string(lspCwd), root)
		}
		if _, err := os.Stat(filepath.Join(root, ".lsp-cwd-"+otherTag)); !os.IsNotExist(err) {
			t.Fatalf("%s repo contains sibling LSP marker", ownTag)
		}
	}

	assertRepoIsolated(sessA, appA, "alpha", "beta")
	assertRepoIsolated(sessB, appB, "beta", "alpha")
}
