package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/prompt"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func seedDaemonSettingsWithURL(t *testing.T, home, baseURL string) {
	t.Helper()
	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{
  "providers": {
    "active": "local",
    "custom": {
      "local": {
        "displayName": "Local",
        "baseUrl": %q,
        "apiKeyEnvVar": "DAEMON_TEST_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "test-model"
      }
    }
  }
}`, baseURL)
	if err := os.WriteFile(filepath.Join(sagDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
}

type chatCompletionReq struct {
	Messages []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	} `json:"messages"`
}

func writeSSEChunk(w http.ResponseWriter, flusher http.Flusher, content, finishReason string) {
	delta := map[string]any{}
	if content != "" {
		delta["content"] = content
	}
	var fr any
	if finishReason != "" {
		fr = finishReason
	}
	payload := map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "test-model",
		"choices": []map[string]any{{
			"index":         0,
			"delta":         delta,
			"finish_reason": fr,
		}},
	}
	raw, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	flusher.Flush()
}

func newTestDaemonClient(t *testing.T, ctx context.Context, srv *daemon.Server) *pkgclient.Client {
	t.Helper()
	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli, _, err := pkgclient.DialStream(ctx, c2, protocol.PeerInfo{Name: "btw-test", Version: "1"})
	if err != nil {
		_ = c1.Close()
		_ = c2.Close()
		t.Fatalf("DialStream: %v", err)
	}
	t.Cleanup(func() {
		_ = cli.Close()
		_ = c1.Close()
	})
	return cli
}

func TestSessionForkMidTurnConcurrentStreaming(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	parentStarted := make(chan struct{})
	releaseParent := make(chan struct{})
	var parentOnce sync.Once

	var reqMu sync.Mutex
	var sideQuestionReq chatCompletionReq

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatCompletionReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastText := ""
		if len(req.Messages) > 0 {
			if s, ok := req.Messages[len(req.Messages)-1].Content.(string); ok {
				lastText = s
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(lastText, "Quick side question?") {
			reqMu.Lock()
			sideQuestionReq = req
			reqMu.Unlock()
			writeSSEChunk(w, flusher, "Side answer!", "")
			writeSSEChunk(w, flusher, "", "stop")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}

		// Parent turn: stream first chunk, signal, and wait until released.
		writeSSEChunk(w, flusher, "Parent part 1 ", "")
		parentOnce.Do(func() { close(parentStarted) })
		select {
		case <-releaseParent:
		case <-r.Context().Done():
			return
		}
		writeSSEChunk(w, flusher, "Parent part 2.", "")
		writeSSEChunk(w, flusher, "", "stop")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	parent, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	parentDone := make(chan struct{})
	unsubParent := cli.SubscribeSession(parent.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case <-parentDone:
			default:
				close(parentDone)
			}
		}
	})
	defer unsubParent()

	if _, err := cli.SessionAttach(ctx, parent.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach parent: %v", err)
	}
	if _, err := cli.Prompt(ctx, parent.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Main task prompt"},
	}); err != nil {
		t.Fatalf("Prompt parent: %v", err)
	}

	// Wait until parent is actively streaming mid-turn.
	select {
	case <-parentStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for parent turn to start streaming")
	}

	// Fork a Side Question while the parent turn is still in flight.
	forkRes, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID: parent.SessionID,
		SideQuestion:    true,
		Title:           "Mid-turn Q",
	})
	if err != nil {
		t.Fatalf("SessionFork mid-turn: %v", err)
	}
	child := forkRes.Session
	if !child.SideQuestion {
		t.Fatalf("forked session SideQuestion = false, want true")
	}
	if child.ParentSessionID != parent.SessionID {
		t.Fatalf("forked session ParentSessionID = %q, want %q", child.ParentSessionID, parent.SessionID)
	}
	if !child.BranchedDuringTurn {
		t.Fatalf("forked session BranchedDuringTurn = false, want true")
	}
	if child.BranchedFromPreview == "" {
		t.Fatalf("forked session BranchedFromPreview is empty, want parent snippet")
	}

	// Default session/list must hide the Side Question.
	defaultList, err := cli.SessionList(ctx, repo, "")
	if err != nil {
		t.Fatalf("SessionList default: %v", err)
	}
	for _, s := range defaultList.Sessions {
		if s.SessionID == child.SessionID {
			t.Fatalf("Side Question %s leaked into default session/list", child.SessionID)
		}
	}

	// session/list with ParentSessionID must return the Side Question.
	sqList, err := cli.SessionListFiltered(ctx, protocol.SessionListParams{
		Root:            repo,
		ParentSessionID: parent.SessionID,
	})
	if err != nil {
		t.Fatalf("SessionListFiltered ParentSessionID: %v", err)
	}
	if len(sqList.Sessions) != 1 || sqList.Sessions[0].SessionID != child.SessionID {
		t.Fatalf("ParentSessionID session/list = %+v, want [%s]", sqList.Sessions, child.SessionID)
	}

	// Resuming "latest" must return the parent, never the Side Question.
	latestHandle, err := cli.SessionResume(ctx, protocol.SessionResumeParams{
		Root: repo,
		Ref:  session.ResumeLatest,
	})
	if err != nil {
		t.Fatalf("SessionResume latest: %v", err)
	}
	if latestHandle.SessionID != parent.SessionID {
		t.Fatalf("SessionResume latest = %q, want parent %q", latestHandle.SessionID, parent.SessionID)
	}

	// Run a prompt on the Side Question concurrently while parent is still blocked.
	childDone := make(chan struct{})
	var childTextMu sync.Mutex
	var childText strings.Builder
	unsubChild := cli.SubscribeSession(child.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventText:
			childTextMu.Lock()
			childText.WriteString(ev.Text)
			childTextMu.Unlock()
		case protocol.EventTurnDone:
			select {
			case <-childDone:
			default:
				close(childDone)
			}
		}
	})
	defer unsubChild()

	if _, err := cli.SessionAttach(ctx, child.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach child: %v", err)
	}
	if _, err := cli.Prompt(ctx, child.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Quick side question?"},
	}); err != nil {
		t.Fatalf("Prompt child: %v", err)
	}

	select {
	case <-childDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Side Question turn to finish while parent is streaming")
	}

	childTextMu.Lock()
	gotChildText := childText.String()
	childTextMu.Unlock()
	if !strings.Contains(gotChildText, "Side answer!") {
		t.Fatalf("child text = %q, want substring %q", gotChildText, "Side answer!")
	}

	// Verify the Side Question request saw the forked parent context.
	reqMu.Lock()
	sawParentPrompt := false
	for _, m := range sideQuestionReq.Messages {
		if s, ok := m.Content.(string); ok && strings.Contains(s, "Main task prompt") {
			sawParentPrompt = true
			break
		}
	}
	reqMu.Unlock()
	if !sawParentPrompt {
		t.Fatalf("Side Question request did not contain forked parent prompt: %+v", sideQuestionReq.Messages)
	}

	// Release parent and verify parent completes cleanly without Side Question pollution.
	close(releaseParent)
	select {
	case <-parentDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for parent turn to complete")
	}

	parentSnap, err := cli.SessionSnapshot(ctx, parent.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot parent: %v", err)
	}
	for _, entry := range parentSnap.Transcript {
		if strings.Contains(entry.Text, "Quick side question?") || strings.Contains(entry.Text, "Side answer!") {
			t.Fatalf("parent transcript polluted by Side Question: %+v", entry)
		}
	}
}

func TestSessionPromoteRejectsWhileRunningAndSucceedsWhenIdle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	childStarted := make(chan struct{})
	releaseChild := make(chan struct{})
	var childOnce sync.Once

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatCompletionReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastText := ""
		if len(req.Messages) > 0 {
			if s, ok := req.Messages[len(req.Messages)-1].Content.(string); ok {
				lastText = s
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if strings.Contains(lastText, "Hold child turn") {
			writeSSEChunk(w, flusher, "Working...", "")
			childOnce.Do(func() { close(childStarted) })
			select {
			case <-releaseChild:
			case <-r.Context().Done():
				return
			}
			writeSSEChunk(w, flusher, " done.", "")
			writeSSEChunk(w, flusher, "", "stop")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}
		writeSSEChunk(w, flusher, "Parent reply.", "")
		writeSSEChunk(w, flusher, "", "stop")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	parent, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	parentDone := make(chan struct{})
	unsubParent := cli.SubscribeSession(parent.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case <-parentDone:
			default:
				close(parentDone)
			}
		}
	})
	defer unsubParent()

	if _, err := cli.SessionAttach(ctx, parent.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach parent: %v", err)
	}
	if _, err := cli.Prompt(ctx, parent.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Initial parent turn"},
	}); err != nil {
		t.Fatalf("Prompt parent: %v", err)
	}
	<-parentDone

	forkRes, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID: parent.SessionID,
		SideQuestion:    true,
		Title:           "Promote me",
	})
	if err != nil {
		t.Fatalf("SessionFork: %v", err)
	}
	child := forkRes.Session

	// project/list must count only the 1 main session, not the Side Question.
	projRes, err := cli.ProjectList(ctx)
	if err != nil {
		t.Fatalf("ProjectList before promote: %v", err)
	}
	for _, p := range projRes.Projects {
		if p.Root == repo && p.Sessions != 1 {
			t.Fatalf("project/list Sessions before promote = %d, want 1", p.Sessions)
		}
	}

	// Start a gated turn on the Side Question and verify promote is rejected.
	childDone := make(chan struct{})
	unsubChild := cli.SubscribeSession(child.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case <-childDone:
			default:
				close(childDone)
			}
		}
	})
	defer unsubChild()

	if _, err := cli.SessionAttach(ctx, child.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach child: %v", err)
	}
	if _, err := cli.Prompt(ctx, child.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Hold child turn"},
	}); err != nil {
		t.Fatalf("Prompt child: %v", err)
	}
	select {
	case <-childStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for child turn to start")
	}

	_, err = cli.SessionPromote(ctx, child.SessionID)
	wantRPCCode(t, err, protocol.ErrCodeTurnInProgress, "promote while running")

	// Finish child turn and promote.
	close(releaseChild)
	select {
	case <-childDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for child turn to finish")
	}

	promRes, err := cli.SessionPromote(ctx, child.SessionID)
	if err != nil {
		t.Fatalf("SessionPromote when idle: %v", err)
	}
	if promRes.Session.SideQuestion {
		t.Fatalf("promoted Session.SideQuestion = true, want false")
	}

	// Default session/list must now include the promoted session.
	defaultList, err := cli.SessionList(ctx, repo, "")
	if err != nil {
		t.Fatalf("SessionList after promote: %v", err)
	}
	found := false
	for _, s := range defaultList.Sessions {
		if s.SessionID == child.SessionID {
			found = true
			if s.SideQuestion {
				t.Fatalf("promoted session still has SideQuestion=true in session/list")
			}
		}
	}
	if !found {
		t.Fatalf("promoted session %s missing from default session/list: %+v", child.SessionID, defaultList.Sessions)
	}

	// ParentSessionID list must no longer include the promoted session.
	sqList, err := cli.SessionListFiltered(ctx, protocol.SessionListParams{
		Root:            repo,
		ParentSessionID: parent.SessionID,
	})
	if err != nil {
		t.Fatalf("SessionListFiltered after promote: %v", err)
	}
	if len(sqList.Sessions) != 0 {
		t.Fatalf("ParentSessionID list after promote = %+v, want empty", sqList.Sessions)
	}

	// project/list must now count 2 main sessions.
	projRes, err = cli.ProjectList(ctx)
	if err != nil {
		t.Fatalf("ProjectList after promote: %v", err)
	}
	for _, p := range projRes.Projects {
		if p.Root == repo && p.Sessions != 2 {
			t.Fatalf("project/list Sessions after promote = %d, want 2", p.Sessions)
		}
	}
}

func TestSessionForkTemporaryParentInheritsCleanup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	parent, err := cli.SessionNew(ctx, protocol.SessionNewParams{
		Root:      repo,
		Temporary: true,
	})
	if err != nil {
		t.Fatalf("SessionNew temporary: %v", err)
	}

	forkRes, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID: parent.SessionID,
		SideQuestion:    true,
	})
	if err != nil {
		t.Fatalf("SessionFork from temporary parent: %v", err)
	}
	if !forkRes.Session.Status.Temporary {
		t.Fatalf("forked child Status.Temporary = false, want true")
	}

	if err := cli.SessionClose(ctx, forkRes.Session.SessionID); err != nil {
		t.Fatalf("SessionClose child: %v", err)
	}
	if err := cli.SessionClose(ctx, parent.SessionID); err != nil {
		t.Fatalf("SessionClose parent: %v", err)
	}

	chatsDir, err := session.ChatsDir(repo)
	if err != nil {
		t.Fatalf("ChatsDir: %v", err)
	}
	entries, err := os.ReadDir(chatsDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir chatsDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl") {
			t.Fatalf("temporary session file left behind after close: %s", e.Name())
		}
	}
}

func TestSessionForkBrainRemoteProxiedSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX remote workspace test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var authMu sync.Mutex
	var authHeaders []string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatCompletionReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		authMu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		authMu.Unlock()

		lastText := ""
		if len(req.Messages) > 0 {
			if s, ok := req.Messages[len(req.Messages)-1].Content.(string); ok {
				lastText = s
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if strings.Contains(lastText, "REMOTE_SIDE_Q") {
			writeSSEChunk(w, flusher, "remote side answer", "")
		} else {
			writeSSEChunk(w, flusher, "remote parent answer", "")
		}
		writeSSEChunk(w, flusher, "", "stop")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer llm.Close()

	remoteHome := t.TempDir()
	remoteWorkspace := filepath.Join(remoteHome, "work", "repo")
	if err := os.MkdirAll(remoteWorkspace, 0o755); err != nil {
		t.Fatalf("mkdir remote workspace: %v", err)
	}
	remoteSagDir := filepath.Join(remoteHome, ".sagittarius")
	if err := os.MkdirAll(remoteSagDir, 0o700); err != nil {
		t.Fatalf("mkdir remote .sagittarius: %v", err)
	}
	remoteSettings := fmt.Sprintf(`{
  "sagittarius": {
    "sessions": { "autoTitle": "off" },
    "verify": { "autoCheckAfterWrite": false }
  },
  "providers": {
    "active": "remote-prov",
    "custom": {
      "remote-prov": {
        "displayName": "Remote vLLM",
        "wireFormat": "openai-chat",
        "baseUrl": %q,
        "apiKeyEnvVar": "REMOTE_FORK_API_KEY",
        "defaultModel": "qwen3-coder"
      }
    }
  }
}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(remoteSagDir, "settings.json"), []byte(remoteSettings), 0o600); err != nil {
		t.Fatalf("write remote settings.json: %v", err)
	}

	sockDir := shortTempSocketDir(t)
	remoteSock := filepath.Join(sockDir, "rem-fork.sock")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	remCmd := exec.CommandContext(ctx, exe, "--socket", remoteSock)
	remCmd.Env = append(os.Environ(),
		"SAGITTARIUS_DAEMON_TEST_ROLE=fake-remote-daemon",
		"HOME="+remoteHome,
		"SAGITTARIUS_HOME="+remoteHome,
		"SAGITTARIUS_FORCE_FILE_STORAGE=true",
		"REMOTE_FORK_API_KEY=sk-remote-fork-only",
	)
	remCmd.Stderr = os.Stderr
	if err := remCmd.Start(); err != nil {
		t.Fatalf("start remote daemon subprocess: %v", err)
	}
	t.Cleanup(func() {
		_ = remCmd.Process.Kill()
		_ = remCmd.Wait()
	})
	waitForUnixSocket(t, remoteSock, 5*time.Second)

	clientHome := t.TempDir()
	t.Setenv("HOME", clientHome)
	t.Setenv("SAGITTARIUS_HOME", clientHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	seedDaemonSettingsWithURL(t, clientHome, llm.URL+"/v1")
	t.Setenv("DAEMON_TEST_KEY", "sk-client-never-used")

	envDump := filepath.Join(t.TempDir(), "ssh_env.json")
	sshScript := installDaemonFakeSSH(t, t.TempDir(), remoteHome, envDump)

	localSock := filepath.Join(sockDir, "loc-fork.sock")
	localSrv, err := daemon.NewServer(daemon.ServerOptions{
		SocketPath:        localSock,
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
		SSHBinary:         sshScript,
		SSHBaseEnv:        os.Environ(),
		BrainExtraArgs:    []string{"--socket", remoteSock},
	})
	if err != nil {
		t.Fatalf("NewServer(local): %v", err)
	}
	srvCtx, srvCancel := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = localSrv.ListenAndServe(srvCtx)
	}()
	t.Cleanup(func() {
		srvCancel()
		_ = localSrv.Close()
		<-srvDone
	})
	waitForUnixSocket(t, localSock, 5*time.Second)

	cli, _, err := pkgclient.DialOrStartDaemon(ctx, pkgclient.DialOptions{
		SocketPath:    localSock,
		ClientName:    "brain-remote-fork-test",
		ClientVersion: "dev",
	})
	if err != nil {
		t.Fatalf("DialOrStartDaemon(local): %v", err)
	}
	defer func() { _ = cli.Close() }()

	brTrue := true
	if _, err := cli.RemoteSave(ctx, protocol.RemoteSaveParams{
		ID:                 "devbox",
		SSH:                "alice@buildbox",
		BrainRemoteEnabled: &brTrue,
		GrantBrainConsent:  true,
	}); err != nil {
		t.Fatalf("RemoteSave: %v", err)
	}

	parent, err := cli.SessionNew(ctx, protocol.SessionNewParams{
		HostID: "devbox",
		Root:   remoteWorkspace,
		Yolo:   true,
	})
	if err != nil {
		t.Fatalf("SessionNew(brain-remote): %v", err)
	}

	parentDone := make(chan struct{}, 1)
	unsubParent := cli.SubscribeSession(parent.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case parentDone <- struct{}{}:
			default:
			}
		}
	})
	defer unsubParent()

	if _, err := cli.SessionAttach(ctx, parent.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(parent): %v", err)
	}
	if _, err := cli.Prompt(ctx, parent.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "Parent remote question"},
	}); err != nil {
		t.Fatalf("Prompt(parent): %v", err)
	}
	select {
	case <-parentDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for brain-remote parent turn")
	}

	forkRes, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID:       parent.SessionID,
		SideQuestion:          true,
		Title:                 "Remote Side Q",
		AutoDenyConfirmations: true,
	})
	if err != nil {
		t.Fatalf("SessionFork(brain-remote): %v", err)
	}
	child := forkRes.Session
	if child.HostID != "devbox" || child.Status.HostID != "devbox" || !child.Status.BrainRemote {
		t.Fatalf("forked brain-remote handle stamping = %+v, want HostID=devbox BrainRemote=true", child)
	}
	if !child.SideQuestion || child.ParentSessionID != parent.SessionID {
		t.Fatalf("forked handle metadata = %+v, want SideQuestion=true ParentSessionID=%q", child, parent.SessionID)
	}

	childDone := make(chan struct{}, 1)
	var childMu sync.Mutex
	var childText strings.Builder
	unsubChild := cli.SubscribeSession(child.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventText:
			childMu.Lock()
			childText.WriteString(ev.Text)
			childMu.Unlock()
		case protocol.EventTurnDone:
			select {
			case childDone <- struct{}{}:
			default:
			}
		}
	})
	defer unsubChild()

	if _, err := cli.SessionAttach(ctx, child.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(child): %v", err)
	}
	if _, err := cli.Prompt(ctx, child.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "REMOTE_SIDE_Q"},
	}); err != nil {
		t.Fatalf("Prompt(child): %v", err)
	}
	select {
	case <-childDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for brain-remote child turn")
	}

	childMu.Lock()
	got := childText.String()
	childMu.Unlock()
	if !strings.Contains(got, "remote side answer") {
		t.Fatalf("brain-remote forked child text = %q, want substring %q", got, "remote side answer")
	}

	authMu.Lock()
	if len(authHeaders) < 2 {
		t.Fatalf("expected >= 2 remote LLM requests, got %d", len(authHeaders))
	}
	for i, hdr := range authHeaders {
		if hdr != "Bearer sk-remote-fork-only" {
			t.Fatalf("LLM request %d Authorization = %q, want remote key", i, hdr)
		}
	}
	authMu.Unlock()

	sqList, err := cli.SessionListFiltered(ctx, protocol.SessionListParams{
		HostID:          "devbox",
		Root:            remoteWorkspace,
		ParentSessionID: parent.SessionID,
	})
	if err != nil {
		t.Fatalf("SessionListFiltered(brain-remote): %v", err)
	}
	if len(sqList.Sessions) != 1 || sqList.Sessions[0].SessionID != child.SessionID || sqList.Sessions[0].HostID != "devbox" {
		t.Fatalf("brain-remote Side Questions list = %+v, want [%s on devbox]", sqList.Sessions, child.SessionID)
	}
}

func TestSessionForkAutoDenyConfirmations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	var step atomic.Int32
	var reqMu sync.Mutex
	var toolResponses []string

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, m := range body.Messages {
			if m.Role == "tool" {
				if s, ok := m.Content.(string); ok {
					reqMu.Lock()
					toolResponses = append(toolResponses, s)
					reqMu.Unlock()
				}
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		emit := func(chunk map[string]any) {
			b, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}

		switch step.Add(1) {
		case 1:
			// First tool call: read-only shell command (`pwd`) must succeed without prompting.
			args, _ := json.Marshal(map[string]string{"command": "pwd"})
			emit(toolCallChunk("call-ro-shell", "run_shell_command", string(args)))
		case 2:
			// Second tool call: mutating write_file must be auto-denied without prompting.
			args, _ := json.Marshal(map[string]string{"file_path": "denied.txt", "content": "nope"})
			emit(toolCallChunk("call-rw-write", "write_file", string(args)))
		default:
			writeSSEChunk(w, flusher, "done inspecting", "")
			writeSSEChunk(w, flusher, "", "stop")
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer llm.Close()

	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	parent, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	forkRes, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID:       parent.SessionID,
		SideQuestion:          true,
		AutoDenyConfirmations: true,
	})
	if err != nil {
		t.Fatalf("SessionFork: %v", err)
	}
	child := forkRes.Session

	var (
		evMu        sync.Mutex
		confirmReqs int
		shellResult *protocol.Event
		writeResult *protocol.Event
		childDone   = make(chan struct{}, 1)
	)
	unsub := cli.SubscribeSession(child.SessionID, func(ev protocol.Event) {
		evMu.Lock()
		switch ev.Type {
		case protocol.EventInteractionRequest:
			confirmReqs++
		case protocol.EventToolResult:
			cp := ev
			switch ev.ToolName {
			case "run_shell_command":
				shellResult = &cp
			case "write_file":
				writeResult = &cp
			}
		case protocol.EventTurnDone:
			select {
			case childDone <- struct{}{}:
			default:
			}
		}
		evMu.Unlock()
	})
	defer unsub()

	if _, err := cli.SessionAttach(ctx, child.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if _, err := cli.Prompt(ctx, child.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "check pwd then try write"},
	}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-childDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for AutoDenyConfirmations turn")
	}

	evMu.Lock()
	gotConfirms := confirmReqs
	gotShell := shellResult
	gotWrite := writeResult
	evMu.Unlock()

	if gotConfirms != 0 {
		t.Fatalf("emitted %d EventInteractionRequest events, want 0", gotConfirms)
	}
	if gotShell == nil || gotShell.IsError {
		t.Fatalf("VerdictReadOnly shell tool result = %+v, want allowed (IsError=false)", gotShell)
	}
	if gotWrite == nil || !gotWrite.IsError {
		t.Fatalf("write_file tool result = %+v, want auto-denied (IsError=true)", gotWrite)
	}
	if _, statErr := os.Stat(filepath.Join(repo, "denied.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("denied.txt was written despite AutoDenyConfirmations (statErr=%v)", statErr)
	}
	reqMu.Lock()
	sawAutoDenyMsg := false
	for _, r := range toolResponses {
		if strings.Contains(r, "side question (/btw) cannot prompt for tool approval") {
			sawAutoDenyMsg = true
			break
		}
	}
	reqMu.Unlock()
	if !sawAutoDenyMsg {
		t.Fatalf("expected auto-deny reason in tool responses, got %v", toolResponses)
	}
}

func TestSessionForkCleansOrphanHistoryOnOpenError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		writeSSEChunk(w, flusher, "parent reply", "")
		writeSSEChunk(w, flusher, "", "stop")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer llm.Close()
	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	parent, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	parentDone := make(chan struct{}, 1)
	unsub := cli.SubscribeSession(parent.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case parentDone <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()

	if _, err := cli.SessionAttach(ctx, parent.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if _, err := cli.Prompt(ctx, parent.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "seed parent history"},
	}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-parentDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for parent turn")
	}

	chatsDir, err := session.ChatsDir(repo)
	if err != nil {
		t.Fatalf("ChatsDir: %v", err)
	}
	countJSONL := func() []string {
		entries, rErr := os.ReadDir(chatsDir)
		if rErr != nil {
			t.Fatalf("ReadDir(%s): %v", chatsDir, rErr)
		}
		var names []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".jsonl") {
				names = append(names, e.Name())
			}
		}
		return names
	}
	before := countJSONL()
	if len(before) != 1 {
		t.Fatalf("expected 1 parent jsonl before fork error, got %v", before)
	}

	// Remove the workspace root so WriteHistoryWithMeta succeeds into chatsDir
	// and s.openManagedSession fails on storage.CanonicalRoot(repo).
	if err := os.RemoveAll(repo); err != nil {
		t.Fatalf("RemoveAll(%s): %v", repo, err)
	}

	if _, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID: parent.SessionID,
		SideQuestion:    true,
		Title:           "Should not orphan",
	}); err == nil {
		t.Fatal("expected SessionFork to fail after workspace removal, got nil")
	}

	after := countJSONL()
	if len(after) != 1 || after[0] != before[0] {
		t.Fatalf("orphaned JSONL left in chatsDir after fork failure: before=%v after=%v", before, after)
	}
}

func TestSessionPromotePersistenceFailurePreservesRunnerState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod read-only does not block root")
	}

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	var reqMu sync.Mutex
	var lastSystem string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatCompletionReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, m := range req.Messages {
			if m.Role == "system" {
				if s, ok := m.Content.(string); ok {
					reqMu.Lock()
					lastSystem = s
					reqMu.Unlock()
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		writeSSEChunk(w, flusher, "ok", "")
		writeSSEChunk(w, flusher, "", "stop")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer llm.Close()
	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cli := newTestDaemonClient(t, ctx, srv)

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	parent, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	parentDone := make(chan struct{}, 1)
	unsubParent := cli.SubscribeSession(parent.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case parentDone <- struct{}{}:
			default:
			}
		}
	})
	defer unsubParent()

	if _, err := cli.SessionAttach(ctx, parent.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(parent): %v", err)
	}
	if _, err := cli.Prompt(ctx, parent.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "parent turn"},
	}); err != nil {
		t.Fatalf("Prompt(parent): %v", err)
	}
	<-parentDone

	forkRes, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID: parent.SessionID,
		SideQuestion:    true,
		Title:           "Read-only jsonl child",
	})
	if err != nil {
		t.Fatalf("SessionFork: %v", err)
	}
	child := forkRes.Session

	chatsDir, err := session.ChatsDir(repo)
	if err != nil {
		t.Fatalf("ChatsDir: %v", err)
	}
	entries, err := os.ReadDir(chatsDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var childFile string
	for _, e := range entries {
		if strings.Contains(e.Name(), child.SessionID[:8]) && strings.HasSuffix(e.Name(), ".jsonl") {
			childFile = filepath.Join(chatsDir, e.Name())
			break
		}
	}
	if childFile == "" {
		t.Fatalf("could not locate child JSONL for %s in %s", child.SessionID, chatsDir)
	}
	if err := os.Chmod(childFile, 0o400); err != nil {
		t.Fatalf("Chmod(0400): %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(childFile, 0o600) })

	if _, err := cli.SessionPromote(ctx, child.SessionID); err == nil {
		t.Fatal("expected SessionPromote to fail when child JSONL is read-only")
	}

	// Restore file permissions so the next turn records cleanly, then confirm the
	// live Runner still carries SideQuestionSuffix and SideQuestion=true.
	if err := os.Chmod(childFile, 0o600); err != nil {
		t.Fatalf("Chmod(0600): %v", err)
	}

	snap, err := cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      child.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot(child): %v", err)
	}
	if !snap.Session.SideQuestion {
		t.Fatal("child SessionHandle.SideQuestion became false after failed promote")
	}

	childDone := make(chan struct{}, 1)
	unsubChild := cli.SubscribeSession(child.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case childDone <- struct{}{}:
			default:
			}
		}
	})
	defer unsubChild()

	if _, err := cli.SessionAttach(ctx, child.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(child): %v", err)
	}
	if _, err := cli.Prompt(ctx, child.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "still a side question?"},
	}); err != nil {
		t.Fatalf("Prompt(child): %v", err)
	}
	select {
	case <-childDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for child turn")
	}

	reqMu.Lock()
	gotSystem := lastSystem
	reqMu.Unlock()
	if !strings.Contains(gotSystem, prompt.SideQuestionSuffix()) {
		t.Fatalf("live Runner lost SideQuestionSuffix after failed promote:\n%s", gotSystem)
	}
}
