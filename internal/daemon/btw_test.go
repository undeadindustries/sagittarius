package daemon_test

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
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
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
