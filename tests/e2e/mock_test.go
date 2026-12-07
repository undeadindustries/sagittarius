package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mockChatServer is a deterministic openai-chat endpoint with tool-call support.
// Decision rules per request:
//   - a prior tool result in the message history -> final assistant text;
//   - otherwise a "write"/"create" intent in the latest user message -> a
//     write_file tool call (fixed path e2e target);
//   - otherwise plain assistant text.
func mockChatServer(t *testing.T, model, writePath, writeContent string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data":   []map[string]any{{"id": model, "object": "model"}},
			})
			return
		}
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

		sawToolResult := false
		lastUser := ""
		for _, m := range body.Messages {
			switch m.Role {
			case "tool":
				sawToolResult = true
			case "user":
				lastUser = strings.ToLower(string(m.Content))
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		wantsWrite := !sawToolResult && (strings.Contains(lastUser, "write") || strings.Contains(lastUser, "create"))
		if wantsWrite {
			args, _ := json.Marshal(map[string]string{"file_path": writePath, "content": writeContent})
			emitSSE(w, map[string]any{
				"id":     "mock-1",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_1",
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
		} else {
			emitSSE(w, map[string]any{
				"id":      "mock-1",
				"object":  "chat.completion.chunk",
				"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": "done."}, "finish_reason": "stop"}},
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

func emitSSE(w http.ResponseWriter, chunk map[string]any) {
	data, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
}

// mockHome writes an isolated home with settings.json pointing the openai
// provider at the mock server, and returns the home path.
func mockHome(t *testing.T, baseURL, model string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	settings := map[string]any{
		"providers": map[string]any{
			"active": "openai",
			"openai": map[string]any{
				"baseUrl": baseURL + "/v1",
				"model":   model,
			},
		},
		"sagittarius": map[string]any{
			"debug": map[string]any{
				"assertPromptCache": true,
			},
		},
	}
	data, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	return home
}

func mockEnv(home, sessionID string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"SAGITTARIUS_HOME=" + home,
		// The macOS login keychain ignores HOME; keep mock runs off it.
		"SAGITTARIUS_FORCE_FILE_STORAGE=true",
		"OPENAI_API_KEY=mock-key",
		"TERM=dumb",
		"NO_COLOR=1",
		// A daemon whose test died before its cleanup ran (timeout panic,
		// Ctrl+C) keeps its socket dir, so the socket watchdog never fires.
		// The idle exit reaps it once no client is left.
		daemonIdleExitEnv + "=" + e2eDaemonIdleExit,
	}
	if sessionID != "" {
		env = append(env, "SAGITTARIUS_SESSION_ID="+sessionID)
	}
	return env
}

func skipUnlessMock(t *testing.T) {
	t.Helper()
	if !mockMode() {
		t.Skip("mock scenarios require SAGITTARIUS_E2E_MOCK=1")
	}
}

const mockModel = "gpt-mock"

const (
	// daemonIdleExitEnv mirrors cmd/sagittarius; the e2e package drives the
	// binary as a subprocess, so it cannot import the constant.
	daemonIdleExitEnv = "SAGITTARIUS_DAEMON_IDLE_EXIT"
	// e2eDaemonIdleExit is longer than any single test, so the idle exit
	// only reaps daemons whose test never reached its cleanup.
	e2eDaemonIdleExit = "2m"
)

func TestE2E_MockHeadlessRead(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	res := invoke(t, bin, work, mockEnv(home, ""),
		"--output-format", "stream-json", "-p", "list the files here")
	if res.exitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	if !strings.Contains(res.stdout, `"type":"text"`) {
		t.Fatalf("stream missing text:\n%s", res.stdout)
	}
}

func TestE2E_MockHeadlessWriteYolo(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	res := invoke(t, bin, work, mockEnv(home, ""),
		"--yolo", "--output-format", "stream-json", "-p", "write e2e.txt with content ok")
	if res.exitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	if !strings.Contains(res.stdout, `"type":"tool_start"`) || !strings.Contains(res.stdout, `"type":"tool_result"`) {
		t.Fatalf("stream missing tool events:\n%s", res.stdout)
	}
	if _, err := os.Stat(filepath.Join(work, "e2e.txt")); err != nil {
		t.Fatalf("e2e.txt not written: %v", err)
	}
}

func TestE2E_MockAskBlocksWrite(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "blocked.txt", "x")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	res := invoke(t, bin, work, mockEnv(home, ""),
		"--mode", "ask", "--yolo", "--output-format", "stream-json",
		"-p", "write blocked.txt with content x")
	if res.exitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(work, "blocked.txt")); err == nil {
		t.Fatalf("ask mode allowed a write:\n%s", res.stdout)
	}
}

func TestE2E_MockSlashModeShow(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	res := invoke(t, bin, work, mockEnv(home, ""), "--slash", "/mode show")
	if res.exitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	if !strings.Contains(strings.ToLower(res.stdout), "mode") {
		t.Fatalf("/mode show output unexpected:\n%s", res.stdout)
	}
}

func TestE2E_MockSlashToolsList(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	res := invoke(t, bin, work, mockEnv(home, ""), "--slash", "/tools list")
	if res.exitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	for _, want := range []string{"Built-in tools", "read_file", "run_shell_command"} {
		if !strings.Contains(res.stdout, want) {
			t.Fatalf("/tools list missing %q:\n%s", want, res.stdout)
		}
	}
}

func TestE2E_MockSlashMCPReloadDiscoversTool(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHomeWithMCP(t, srv.URL, mockModel)
	work := t.TempDir()
	env := mockEnv(home, "")

	reload := invoke(t, bin, work, env, "--slash", "/mcp reload")
	if reload.exitCode != 0 {
		t.Fatalf("reload exit=%d stderr=%s", reload.exitCode, reload.stderr)
	}

	list := invoke(t, bin, work, env, "--slash", "/tools desc")
	if list.exitCode != 0 {
		t.Fatalf("tools exit=%d stderr=%s", list.exitCode, list.stderr)
	}
	if !strings.Contains(list.stdout, "everything") {
		t.Fatalf("/tools desc missing the configured server group:\n%s", list.stdout)
	}
}

// mockHomeWithMCP writes an isolated home whose settings point the openai
// provider at the mock server and declare one stdio MCP server. The server
// command may fail to connect in CI; the test only asserts the server is listed.
func mockHomeWithMCP(t *testing.T, baseURL, model string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	settings := map[string]any{
		"providers": map[string]any{
			"active": "openai",
			"openai": map[string]any{"baseUrl": baseURL + "/v1", "model": model},
		},
		"mcpServers": map[string]any{
			"everything": map[string]any{"command": "true"},
		},
	}
	data, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	return home
}

func TestE2E_MockSlashDiffUndo(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "note.txt", "hello")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()
	session := fmt.Sprintf("e2e-mock-%d", os.Getpid())
	env := mockEnv(home, session)

	write := invoke(t, bin, work, env,
		"--yolo", "--output-format", "stream-json", "-p", "write note.txt with content hello")
	if write.exitCode != 0 {
		t.Fatalf("write exit=%d stderr=%s", write.exitCode, write.stderr)
	}
	if _, err := os.Stat(filepath.Join(work, "note.txt")); err != nil {
		t.Fatalf("note.txt not written: %v", err)
	}

	diff := invoke(t, bin, work, env, "--slash", "/diff")
	if diff.exitCode != 0 {
		t.Fatalf("diff exit=%d stderr=%s", diff.exitCode, diff.stderr)
	}
	if !strings.Contains(diff.stdout, "note.txt") {
		t.Fatalf("/diff missing note.txt:\n%s", diff.stdout)
	}

	undo := invoke(t, bin, work, env, "--slash", "/undo")
	if undo.exitCode != 0 {
		t.Fatalf("undo exit=%d stderr=%s", undo.exitCode, undo.stderr)
	}
	if _, err := os.Stat(filepath.Join(work, "note.txt")); !os.IsNotExist(err) {
		t.Fatalf("note.txt present after /undo (stat err=%v)", err)
	}
}

func TestE2E_MockSlashStatsCache(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	res := invoke(t, bin, work, mockEnv(home, ""), "--slash", "/stats cache")
	if res.exitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	if !strings.Contains(res.stdout, "Prompt cache:") || !strings.Contains(res.stdout, "Prefix breaks: 0") {
		t.Fatalf("/stats cache output unexpected:\n%s", res.stdout)
	}
}

func mockAnthropicServer(t *testing.T, model, writePath, writeContent string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("anthropic-version") == "" {
			http.Error(w, `{"error":{"message":"missing anthropic-version"}}`, http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":     []map[string]any{{"id": model, "max_input_tokens": 1000000, "max_tokens": 128000}},
				"has_more": false,
			})
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/messages") {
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
		sawToolResult := false
		for _, m := range body.Messages {
			if m.Role == "user" && strings.Contains(string(m.Content), `"tool_result"`) {
				sawToolResult = true
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		emitAnth := func(ev string, payload map[string]any) {
			data, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data)
		}
		emitAnth("message_start", map[string]any{
			"type":    "message_start",
			"message": map[string]any{"id": "msg_mock", "model": model, "usage": map[string]any{"input_tokens": 50, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 100, "output_tokens": 1}},
		})
		if !sawToolResult {
			args, _ := json.Marshal(map[string]string{"file_path": writePath, "content": writeContent})
			emitAnth("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "thinking", "thinking": "", "signature": ""}})
			emitAnth("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": "writing file"}})
			emitAnth("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "signature_delta", "signature": "sig-mock"}})
			emitAnth("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
			emitAnth("content_block_start", map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "toolu_mock_1", "name": "write_file", "input": map[string]any{}}})
			emitAnth("content_block_delta", map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(args)}})
			emitAnth("content_block_stop", map[string]any{"type": "content_block_stop", "index": 1})
			emitAnth("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]any{"output_tokens": 20}})
		} else {
			emitAnth("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			emitAnth("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done."}})
			emitAnth("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
			emitAnth("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": 5}})
		}
		emitAnth("message_stop", map[string]any{"type": "message_stop"})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestE2E_MockAnthropicToolCall(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockAnthropicServer(t, "claude-opus-5-5", "anth.txt", "from anthropic\n")

	home := t.TempDir()
	dir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	settings := map[string]any{
		"providers": map[string]any{
			"active": "anthropic",
			"custom": map[string]any{
				"anthropic": map[string]any{
					"displayName":  "Anthropic",
					"baseUrl":      srv.URL + "/v1/messages",
					"apiKeyEnvVar": "ANTHROPIC_API_KEY",
					"wireFormat":   "anthropic",
					"workspaceId":  "wrkspc_01MOCK",
					"defaultModel": "claude-opus-5-5",
				},
			},
			"anthropic": map[string]any{
				"model": "claude-opus-5-5",
			},
		},
	}
	data, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	work := t.TempDir()
	env := append(mockEnv(home, ""), "ANTHROPIC_API_KEY=sk-ant-mock-test-key")
	res := invoke(t, bin, work, env, "--yolo", "-p", "write anth.txt")
	if res.exitCode != 0 {
		t.Fatalf("exit=%d stderr=%s stdout=%s", res.exitCode, res.stderr, res.stdout)
	}
	got, err := os.ReadFile(filepath.Join(work, "anth.txt"))
	if err != nil {
		t.Fatalf("anth.txt missing: %v", err)
	}
	if string(got) != "from anthropic\n" {
		t.Fatalf("anth.txt = %q, want from anthropic", string(got))
	}
	if !strings.Contains(res.stdout, "done.") {
		t.Fatalf("stdout = %q, want done.", res.stdout)
	}
}

func TestE2E_MockCrossWireResumeSwitch(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	chatSrv := mockChatServer(t, mockModel, "chat.txt", "from chat")
	anthSrv := mockAnthropicServer(t, "claude-opus-5-5", "anth.txt", "from anth")

	home := t.TempDir()
	dir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	settings := map[string]any{
		"providers": map[string]any{
			"active": "openai",
			"openai": map[string]any{
				"baseUrl":      chatSrv.URL + "/v1",
				"model":        mockModel,
				"activeModels": []string{mockModel},
			},
			"custom": map[string]any{
				"anthropic": map[string]any{
					"displayName":  "Anthropic",
					"baseUrl":      anthSrv.URL + "/v1/messages",
					"apiKeyEnvVar": "ANTHROPIC_API_KEY",
					"wireFormat":   "anthropic",
					"defaultModel": "claude-opus-5-5",
				},
			},
			"anthropic": map[string]any{
				"model":        "claude-opus-5-5",
				"activeModels": []string{"claude-opus-5-5"},
			},
		},
	}
	data, _ := json.MarshalIndent(settings, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	work := t.TempDir()
	sessionID := fmt.Sprintf("e2e-xwire-%d", os.Getpid())
	env := append(mockEnv(home, sessionID), "ANTHROPIC_API_KEY=sk-ant-mock-test-key")

	// Turn 1 on openai-chat.
	r1 := invoke(t, bin, work, env, "--yolo", "-p", "hello")
	if r1.exitCode != 0 {
		t.Fatalf("turn 1 exit=%d stderr=%s", r1.exitCode, r1.stderr)
	}
	// Switch to Anthropic and resume same session.
	sw1 := invoke(t, bin, work, env, "--slash", "/model anthropic/claude-opus-5-5")
	if sw1.exitCode != 0 {
		t.Fatalf("switch to anthropic exit=%d stderr=%s", sw1.exitCode, sw1.stderr)
	}
	r2 := invoke(t, bin, work, env, "--yolo", "--resume", sessionID, "-p", "write anth.txt")
	if r2.exitCode != 0 {
		t.Fatalf("turn 2 anthropic exit=%d stderr=%s stdout=%s", r2.exitCode, r2.stderr, r2.stdout)
	}
	// Switch back to openai-chat and resume same session.
	sw2 := invoke(t, bin, work, env, "--slash", "/model openai/"+mockModel)
	if sw2.exitCode != 0 {
		t.Fatalf("switch back to openai exit=%d stderr=%s", sw2.exitCode, sw2.stderr)
	}
	r3 := invoke(t, bin, work, env, "--yolo", "--resume", sessionID, "-p", "follow up")
	if r3.exitCode != 0 {
		t.Fatalf("turn 3 openai exit=%d stderr=%s stdout=%s", r3.exitCode, r3.stderr, r3.stdout)
	}
}

func TestE2E_MockTempAndArchiveCLI(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "tmp.txt", "ok")

	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	// 1. --temp -p leaves no chat file on disk (not just hidden from --list-sessions).
	tempEnv := mockEnv(home, "e2e-temp-sess")
	rTemp := invoke(t, bin, work, tempEnv, "--yolo", "--temp", "-p", "quick question")
	if rTemp.exitCode != 0 {
		t.Fatalf("--temp run exit=%d stderr=%s", rTemp.exitCode, rTemp.stderr)
	}
	if files := findSessionFiles(t, home); len(files) != 0 {
		t.Fatalf("--temp run left session files on disk: %v", files)
	}
	listAfterTemp := invoke(t, bin, work, tempEnv, "--list-sessions")
	if listAfterTemp.exitCode != 0 {
		t.Fatalf("--list-sessions exit=%d stderr=%s", listAfterTemp.exitCode, listAfterTemp.stderr)
	}
	if strings.Contains(listAfterTemp.stdout, "e2e-temp") || strings.Contains(listAfterTemp.stdout, "quick question") {
		t.Fatalf("temporary chat appeared in --list-sessions:\n%s", listAfterTemp.stdout)
	}

	// 2. --temp combined with --resume or --attach or --gui fails with exit code 2.
	for _, badArgs := range [][]string{
		{"--temp", "--resume", "latest", "-p", "nope"},
		{"--temp", "--attach", "latest"},
		{"--temp", "--gui"},
	} {
		rBad := invoke(t, bin, work, tempEnv, badArgs...)
		if rBad.exitCode != 2 {
			t.Fatalf("%v exit=%d, want 2 (stderr=%s)", badArgs, rBad.exitCode, rBad.stderr)
		}
	}

	// 3. Permanent chat archived via --slash "/chat archive" hides from --list-sessions
	//    and shows up under --list-sessions --archived.
	permID := "e2e-arch-1111"
	permEnv := mockEnv(home, permID)
	rPerm := invoke(t, bin, work, permEnv, "--yolo", "-p", "remember this sprint")
	if rPerm.exitCode != 0 {
		t.Fatalf("perm run exit=%d stderr=%s", rPerm.exitCode, rPerm.stderr)
	}
	// Verify a promoted temporary chat with a >1 MiB line survives the startup
	// sweep while an unpromoted orphaned temporary file in the same chats dir is removed.
	permFiles := findSessionFiles(t, home)
	if len(permFiles) == 0 {
		t.Fatalf("expected permanent session file on disk after perm run")
	}
	chatsDir := filepath.Dir(permFiles[0])
	orphanPath := filepath.Join(chatsDir, "session-2026-01-01T00-00-orphan11.jsonl")
	orphanContent := "{\"sessionId\":\"orphan11-0000-4000-8000-000000000001\",\"projectHash\":\"h\",\"startTime\":\"2026-01-01T00:00:00Z\",\"lastUpdated\":\"2026-01-01T00:00:00Z\",\"temporary\":true}\n" +
		"{\"id\":\"m1\",\"timestamp\":\"2026-01-01T00:00:01Z\",\"type\":\"user\",\"content\":[{\"text\":\"abandoned temp\"}]}\n"
	if err := os.WriteFile(orphanPath, []byte(orphanContent), 0o600); err != nil {
		t.Fatalf("write orphan temp: %v", err)
	}
	keptPath := filepath.Join(chatsDir, "session-2026-01-01T00-00-keptbig1.jsonl")
	keptContent := "{\"sessionId\":\"keptbig1-0000-4000-8000-000000000002\",\"projectHash\":\"h\",\"startTime\":\"2026-01-01T00:00:00Z\",\"lastUpdated\":\"2026-01-01T00:00:00Z\",\"temporary\":true}\n" +
		"{\"id\":\"m1\",\"timestamp\":\"2026-01-01T00:00:01Z\",\"type\":\"user\",\"content\":[{\"text\":\"" + strings.Repeat("X", 1200*1024) + "\"}]}\n" +
		"{\"$set\":{\"temporary\":false,\"summary\":\"Kept With Large Image\"}}\n"
	if err := os.WriteFile(keptPath, []byte(keptContent), 0o600); err != nil {
		t.Fatalf("write kept temp: %v", err)
	}

	// Trigger startup sweep via a benign --slash invocation.
	rSweep := invoke(t, bin, work, mockEnv(home, "e2e-sweep"), "--slash", "/mode show")
	if rSweep.exitCode != 0 {
		t.Fatalf("sweep slash exit=%d stderr=%s", rSweep.exitCode, rSweep.stderr)
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Fatalf("orphaned temp session %s was not swept (stat err=%v)", orphanPath, err)
	}
	if _, err := os.Stat(keptPath); err != nil {
		t.Fatalf("promoted temp session with >1 MiB line was wrongly deleted: %v", err)
	}

	listBeforeArch := invoke(t, bin, work, mockEnv(home, "e2e-list-1"), "--list-sessions")
	if !strings.Contains(listBeforeArch.stdout, permID[:8]) {
		t.Fatalf("perm chat missing before archive:\n%s\nstderr=%s", listBeforeArch.stdout, listBeforeArch.stderr)
	}
	if !strings.Contains(listBeforeArch.stdout, "Kept With Large Image") {
		t.Fatalf("promoted large-line chat missing from --list-sessions:\n%s", listBeforeArch.stdout)
	}
	rArch := invoke(t, bin, work, mockEnv(home, "e2e-arch-cmd"), "--slash", "/chat archive "+permID)
	if rArch.exitCode != 0 {
		t.Fatalf("/chat archive exit=%d stderr=%s stdout=%s", rArch.exitCode, rArch.stderr, rArch.stdout)
	}
	listDef := invoke(t, bin, work, mockEnv(home, "e2e-list-2"), "--list-sessions")
	if listDef.exitCode != 0 {
		t.Fatalf("--list-sessions after archive exit=%d stderr=%s", listDef.exitCode, listDef.stderr)
	}
	if strings.Contains(listDef.stdout, permID[:8]) {
		t.Fatalf("archived chat still shown in default --list-sessions:\n%s", listDef.stdout)
	}
	listArch := invoke(t, bin, work, mockEnv(home, "e2e-list-3"), "--list-sessions", "--archived")
	if listArch.exitCode != 0 {
		t.Fatalf("--list-sessions --archived exit=%d stderr=%s", listArch.exitCode, listArch.stderr)
	}
	if !strings.Contains(listArch.stdout, permID[:8]) {
		t.Fatalf("archived chat missing from --list-sessions --archived:\n%s\narchive stdout=%s", listArch.stdout, rArch.stdout)
	}
}

func findSessionFiles(t *testing.T, home string) []string {
	t.Helper()
	tmpRoot := filepath.Join(home, ".sagittarius", "tmp")
	var out []string
	_ = filepath.WalkDir(tmpRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if filepath.Base(filepath.Dir(p)) == "chats" &&
			strings.HasPrefix(d.Name(), "session-") &&
			strings.HasSuffix(d.Name(), ".jsonl") {
			out = append(out, p)
		}
		return nil
	})
	return out
}
