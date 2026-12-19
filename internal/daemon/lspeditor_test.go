package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/undeadindustries/sagittarius/internal/lsp"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	// lspTestWait bounds every wait for an asynchronous relay outcome.
	lspTestWait = 5 * time.Second
	// fakeLSPCommand is the server command name the fake starter answers to.
	fakeLSPCommand = "fakels"
)

// fakeLSPBehavior customizes the in-process fake language server.
type fakeLSPBehavior struct {
	// stderr is written to the session's stderr sink at start.
	stderr string
	// noRead makes the server never read stdin, so the daemon's write
	// queue backs up.
	noRead bool
	// onMessage, when set, runs for every message after the default
	// handling; it may write extra frames with srv.send.
	onMessage func(srv *fakeLSPServer, msg lspMessage)
}

// fakeLSPServer is an in-process stand-in for a language server process. It
// answers initialize, hover, and shutdown, and exits on the exit
// notification, which is all the relay needs to be exercised end to end.
type fakeLSPServer struct {
	behavior fakeLSPBehavior
	stdinR   *io.PipeReader
	stdinW   *io.PipeWriter
	stdoutR  *io.PipeReader
	stdoutW  *io.PipeWriter
	writeMu  sync.Mutex
	done     chan struct{}
	doneOnce sync.Once

	mu       sync.Mutex
	received []lspMessage
	rawInit  json.RawMessage
}

func newFakeLSPServer(b fakeLSPBehavior) *fakeLSPServer {
	srv := &fakeLSPServer{behavior: b, done: make(chan struct{})}
	srv.stdinR, srv.stdinW = io.Pipe()
	srv.stdoutR, srv.stdoutW = io.Pipe()
	return srv
}

func (srv *fakeLSPServer) handle() *lsp.ProcessHandle {
	return &lsp.ProcessHandle{
		Stdin:  srv.stdinW,
		Stdout: srv.stdoutR,
		Wait: func() error {
			<-srv.done
			return nil
		},
		Kill: func() error {
			srv.exit()
			return nil
		},
	}
}

// exit closes both pipes, as a process exiting would.
func (srv *fakeLSPServer) exit() {
	srv.doneOnce.Do(func() {
		close(srv.done)
		srv.stdoutW.CloseWithError(io.EOF)
		srv.stdinR.CloseWithError(io.ErrClosedPipe)
	})
}

// send writes one framed body to the daemon. Errors mean the daemon side is
// gone, which every test treats as the end of the conversation.
func (srv *fakeLSPServer) send(body string) {
	srv.writeMu.Lock()
	defer srv.writeMu.Unlock()
	if err := lsp.WriteFrame(srv.stdoutW, []byte(body)); err != nil {
		return
	}
}

// sendRaw writes bytes without framing (for malformed or oversized headers).
func (srv *fakeLSPServer) sendRaw(b string) {
	srv.writeMu.Lock()
	defer srv.writeMu.Unlock()
	if _, err := io.WriteString(srv.stdoutW, b); err != nil {
		return
	}
}

func (srv *fakeLSPServer) serve() {
	if srv.behavior.noRead {
		return
	}
	br := bufio.NewReader(srv.stdinR)
	for {
		body, err := lsp.ReadFrame(br, protocol.MaxLSPClientMessageBytes)
		if err != nil {
			srv.exit()
			return
		}
		var msg lspMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			srv.exit()
			return
		}
		srv.mu.Lock()
		srv.received = append(srv.received, msg)
		if msg.Method == "initialize" {
			srv.rawInit = append(json.RawMessage(nil), msg.Params...)
		}
		srv.mu.Unlock()
		switch msg.Method {
		case "initialize":
			srv.send(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":{"capabilities":{"hoverProvider":true}}}`)
		case "textDocument/hover":
			srv.send(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":{"contents":"fake hover"}}`)
		case "shutdown":
			srv.send(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":null}`)
		}
		if srv.behavior.onMessage != nil {
			srv.behavior.onMessage(srv, msg)
		}
		if msg.Method == "exit" {
			srv.exit()
			return
		}
	}
}

func (srv *fakeLSPServer) methods() []string {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	out := make([]string, 0, len(srv.received))
	for _, m := range srv.received {
		if m.Method != "" {
			out = append(out, m.Method)
		} else {
			out = append(out, "response:"+string(m.ID))
		}
	}
	return out
}

func (srv *fakeLSPServer) responseTo(id string) (lspMessage, bool) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, m := range srv.received {
		if m.Method == "" && string(m.ID) == id {
			return m, true
		}
	}
	return lspMessage{}, false
}

// fakeLSPStarter hands out fake servers and records them for inspection.
type fakeLSPStarter struct {
	behavior fakeLSPBehavior
	mu       sync.Mutex
	servers  []*fakeLSPServer
}

func (fs *fakeLSPStarter) newStarter(_ tools.Host, stderr io.Writer) lsp.StartProcessFunc {
	return func(_ context.Context, _ string, _ []string, command string, _ []string) (*lsp.ProcessHandle, error) {
		if command != fakeLSPCommand && !strings.HasPrefix(command, fakeLSPCommand) && !filepath.IsAbs(command) {
			return nil, fmt.Errorf("fake starter: unexpected command %q", command)
		}
		srv := newFakeLSPServer(fs.behavior)
		if fs.behavior.stderr != "" {
			if _, err := io.WriteString(stderr, fs.behavior.stderr); err != nil {
				return nil, fmt.Errorf("fake starter: stderr: %w", err)
			}
		}
		fs.mu.Lock()
		fs.servers = append(fs.servers, srv)
		fs.mu.Unlock()
		go srv.serve()
		return srv.handle(), nil
	}
}

func (fs *fakeLSPStarter) server(i int) *fakeLSPServer {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.servers[i]
}

func newTestLSPManager(t *testing.T, b fakeLSPBehavior) (*editorLSPManager, *fakeLSPStarter) {
	t.Helper()
	fs := &fakeLSPStarter{behavior: b}
	m := newEditorLSPManager(nil)
	m.newStarter = fs.newStarter
	m.stopGrace = 500 * time.Millisecond
	// Tests own sessions on "c1" and "c2"; the server lists a connection
	// when its serve loop starts.
	m.OpenConn("c1")
	m.OpenConn("c2")
	t.Cleanup(m.CloseAll)
	return m, fs
}

// lspTestSpawn builds a spawn spec for server name on conn with a fresh
// filter rooted at root.
func lspTestSpawn(conn *jsonrpc.Conn, connID, root, server string, releases *atomic.Int32) editorLSPSpawn {
	return editorLSPSpawn{
		key:     editorLSPKey{connID: connID, workspace: root, server: server},
		conn:    conn,
		root:    root,
		command: fakeLSPCommand,
		filter:  newLSPFilter(root, "", runtime.GOOS == "windows", nil),
		release: func() {
			if releases != nil {
				releases.Add(1)
			}
		},
	}
}

// waitLSPEvent returns the first event on ch that matches pred.
func waitLSPEvent(t *testing.T, ch <-chan protocol.Event, pred func(protocol.Event) bool) protocol.Event {
	t.Helper()
	deadline := time.After(lspTestWait)
	for {
		select {
		case ev := <-ch:
			if pred(ev) {
				return ev
			}
		case <-deadline:
			t.Fatal("timed out waiting for lsp event")
			return protocol.Event{}
		}
	}
}

func isLSPExit(id string) func(protocol.Event) bool {
	return func(ev protocol.Event) bool {
		return ev.Type == protocol.EventLSPExit && ev.LSPSessionID == id
	}
}

func isLSPMessageContaining(id, substr string) func(protocol.Event) bool {
	return func(ev protocol.Event) bool {
		return ev.Type == protocol.EventLSPMessage && ev.LSPSessionID == id && strings.Contains(ev.LSPMessage, substr)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(lspTestWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func mustSend(t *testing.T, sess *editorLSPSession, msg string) {
	t.Helper()
	if err := sess.Send([]byte(msg)); err != nil {
		t.Fatalf("Send(%s): %v", msg, err)
	}
}

const lspTestInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":1,"rootUri":"file:///","capabilities":{}}}`

func TestEditorLSPRoundTripAndGracefulStop(t *testing.T) {
	m, fs := newTestLSPManager(t, fakeLSPBehavior{})
	conn, events := newEventSinkConn(t)
	root := t.TempDir()
	var releases atomic.Int32

	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, "s", &releases))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	mustSend(t, sess, lspTestInitialize)
	waitLSPEvent(t, events, isLSPMessageContaining(sess.id, "hoverProvider"))

	srv := fs.server(0)
	srv.mu.Lock()
	var initParams map[string]any
	err = json.Unmarshal(srv.rawInit, &initParams)
	srv.mu.Unlock()
	if err != nil {
		t.Fatalf("decode initialize params: %v", err)
	}
	if initParams["rootUri"] != lspPathToURI(root, runtime.GOOS == "windows") || initParams["processId"] != nil {
		t.Fatalf("server saw unforced initialize: %v", initParams)
	}

	mustSend(t, sess, `{"jsonrpc":"2.0","method":"initialized","params":{}}`)
	uri := lspPathToURI(filepath.Join(root, "a.go"), runtime.GOOS == "windows")
	mustSend(t, sess, `{"jsonrpc":"2.0","id":2,"method":"textDocument/hover","params":{"textDocument":{"uri":"`+uri+`"},"position":{"line":0,"character":0}}}`)
	waitLSPEvent(t, events, isLSPMessageContaining(sess.id, "fake hover"))

	// A second Start for the same key reuses the live server.
	again, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, "s", nil))
	if err != nil || again != sess {
		t.Fatalf("Start reuse = %v, %v; want the same session", again, err)
	}

	sess.terminate(protocol.LSPExitStopped, "", true, true)
	ev := waitLSPEvent(t, events, isLSPExit(sess.id))
	if ev.LSPReason != protocol.LSPExitStopped {
		t.Fatalf("exit reason = %q, want %q", ev.LSPReason, protocol.LSPExitStopped)
	}
	got := strings.Join(srv.methods(), ",")
	if !strings.Contains(got, "shutdown,exit") {
		t.Fatalf("graceful stop did not send shutdown then exit: %s", got)
	}
	waitFor(t, "host lease release", func() bool { return releases.Load() == 1 })
	if m.ActiveCount() != 0 {
		t.Fatalf("ActiveCount = %d after stop", m.ActiveCount())
	}
	if err := sess.Send([]byte(`{"jsonrpc":"2.0","method":"exit"}`)); err == nil {
		t.Fatal("Send on a stopped session succeeded")
	}
}

func TestEditorLSPServerRequestsAnsweredInDaemon(t *testing.T) {
	m, fs := newTestLSPManager(t, fakeLSPBehavior{
		onMessage: func(srv *fakeLSPServer, msg lspMessage) {
			if msg.Method == "initialized" {
				srv.send(`{"jsonrpc":"2.0","id":100,"method":"workspace/applyEdit","params":{"edit":{}}}`)
				srv.send(`{"jsonrpc":"2.0","id":101,"method":"workspace/configuration","params":{"items":[{},{},{}]}}`)
				srv.send(`{"jsonrpc":"2.0","method":"window/logMessage","params":{"type":3,"message":"after requests"}}`)
			}
		},
	})
	conn, events := newEventSinkConn(t)
	root := t.TempDir()
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	mustSend(t, sess, lspTestInitialize)
	mustSend(t, sess, `{"jsonrpc":"2.0","method":"initialized","params":{}}`)
	// The log message is sent after both requests, so once it arrives any
	// leaked request would already have been delivered before it.
	for {
		ev := waitLSPEvent(t, events, func(ev protocol.Event) bool { return ev.Type == protocol.EventLSPMessage })
		if strings.Contains(ev.LSPMessage, "workspace/applyEdit") || strings.Contains(ev.LSPMessage, "workspace/configuration") {
			t.Fatalf("server request leaked to the editor: %s", ev.LSPMessage)
		}
		if strings.Contains(ev.LSPMessage, "after requests") {
			break
		}
	}
	srv := fs.server(0)
	waitFor(t, "daemon replies at the server", func() bool {
		_, a := srv.responseTo("100")
		_, b := srv.responseTo("101")
		return a && b
	})
	apply, _ := srv.responseTo("100")
	if !strings.Contains(string(apply.Result), `"applied":false`) {
		t.Fatalf("applyEdit reply = %s", apply.Result)
	}
	cfg, _ := srv.responseTo("101")
	if string(cfg.Result) != "[null,null,null]" {
		t.Fatalf("configuration reply = %s", cfg.Result)
	}
}

func TestEditorLSPServerFrameOverflowKills(t *testing.T) {
	m, _ := newTestLSPManager(t, fakeLSPBehavior{
		onMessage: func(srv *fakeLSPServer, msg lspMessage) {
			if msg.Method == "initialize" {
				srv.sendRaw(fmt.Sprintf("Content-Length: %d\r\n\r\n", protocol.MaxLSPServerMessageBytes+1))
			}
		},
	})
	conn, events := newEventSinkConn(t)
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", t.TempDir(), "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	mustSend(t, sess, lspTestInitialize)
	ev := waitLSPEvent(t, events, isLSPExit(sess.id))
	if ev.LSPReason != protocol.LSPExitOverflow {
		t.Fatalf("exit reason = %q, want overflow", ev.LSPReason)
	}
}

func TestEditorLSPWriteQueueOverflowKills(t *testing.T) {
	m, _ := newTestLSPManager(t, fakeLSPBehavior{noRead: true})
	conn, events := newEventSinkConn(t)
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", t.TempDir(), "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// The writer blocks on the first frame, so the queue fills after
	// editorLSPQueueDepth more.
	for i := 0; i < editorLSPQueueDepth+2 && !sess.isTerminating(); i++ {
		mustSend(t, sess, `{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":1}}`)
	}
	ev := waitLSPEvent(t, events, isLSPExit(sess.id))
	if ev.LSPReason != protocol.LSPExitOverflow {
		t.Fatalf("exit reason = %q, want overflow", ev.LSPReason)
	}
}

func TestEditorLSPCrashCarriesRedactedStderr(t *testing.T) {
	const secret = "sk-abcdefghijklmnopqrstuvwxyz0123"
	m, _ := newTestLSPManager(t, fakeLSPBehavior{
		stderr: "panic: boom\nusing key " + secret + "\n",
		onMessage: func(srv *fakeLSPServer, msg lspMessage) {
			if msg.Method == "initialize" {
				srv.exit()
			}
		},
	})
	conn, events := newEventSinkConn(t)
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", t.TempDir(), "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	mustSend(t, sess, lspTestInitialize)
	ev := waitLSPEvent(t, events, isLSPExit(sess.id))
	if ev.LSPReason != protocol.LSPExitCrashed {
		t.Fatalf("exit reason = %q, want crashed", ev.LSPReason)
	}
	if !strings.Contains(ev.Text, "panic: boom") {
		t.Fatalf("crash detail missing stderr tail: %q", ev.Text)
	}
	if strings.Contains(ev.Text, secret) {
		t.Fatalf("crash detail leaked a secret: %q", ev.Text)
	}
}

func TestEditorLSPMalformedServerJSONKills(t *testing.T) {
	m, _ := newTestLSPManager(t, fakeLSPBehavior{
		onMessage: func(srv *fakeLSPServer, msg lspMessage) {
			if msg.Method == "initialize" {
				srv.send(`{not json`)
			}
		},
	})
	conn, events := newEventSinkConn(t)
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", t.TempDir(), "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	mustSend(t, sess, lspTestInitialize)
	if ev := waitLSPEvent(t, events, isLSPExit(sess.id)); ev.LSPReason != protocol.LSPExitCrashed {
		t.Fatalf("exit reason = %q, want crashed", ev.LSPReason)
	}
}

func TestEditorLSPViolationKills(t *testing.T) {
	m, fs := newTestLSPManager(t, fakeLSPBehavior{})
	conn, events := newEventSinkConn(t)
	root := t.TempDir()
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	outside := lspPathToURI(filepath.Join(filepath.Dir(root), "elsewhere", "a.go"), runtime.GOOS == "windows")
	mustSend(t, sess, didOpen(outside))
	ev := waitLSPEvent(t, events, isLSPExit(sess.id))
	if ev.LSPReason != protocol.LSPExitViolation {
		t.Fatalf("exit reason = %q, want violation", ev.LSPReason)
	}
	for _, method := range fs.server(0).methods() {
		if method == "textDocument/didOpen" {
			t.Fatal("violating didOpen reached the server")
		}
	}
	if m.ActiveCount() != 0 {
		t.Fatalf("ActiveCount = %d after violation", m.ActiveCount())
	}
}

func TestEditorLSPClientResponseIsNotViolation(t *testing.T) {
	m, fs := newTestLSPManager(t, fakeLSPBehavior{})
	conn, _ := newEventSinkConn(t)
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", t.TempDir(), "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	mustSend(t, sess, `{"jsonrpc":"2.0","id":5,"error":{"code":-32601,"message":"Method not found"}}`)
	mustSend(t, sess, lspTestInitialize)
	waitFor(t, "initialize at the server", func() bool { return len(fs.server(0).methods()) > 0 })
	if sess.isTerminating() {
		t.Fatal("client response killed the session")
	}
	if got := fs.server(0).methods(); got[0] != "initialize" {
		t.Fatalf("client response was forwarded: %v", got)
	}
}

func TestEditorLSPCapAndLRUEviction(t *testing.T) {
	m, _ := newTestLSPManager(t, fakeLSPBehavior{})
	m.maxSessions = 2
	var (
		nowMu sync.Mutex
		now   = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	)
	m.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advanceNow := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}
	conn, events := newEventSinkConn(t)
	root := t.TempDir()
	ctx := context.Background()

	a, err := m.Start(ctx, lspTestSpawn(conn, "c1", root, "a", nil))
	if err != nil {
		t.Fatalf("Start a: %v", err)
	}
	advanceNow(time.Second)
	b, err := m.Start(ctx, lspTestSpawn(conn, "c1", root, "b", nil))
	if err != nil {
		t.Fatalf("Start b: %v", err)
	}
	// Reusing a makes b the least recently used idle server.
	advanceNow(time.Second)
	if again, err := m.Start(ctx, lspTestSpawn(conn, "c1", root, "a", nil)); err != nil || again != a {
		t.Fatalf("reuse a = %v, %v", again, err)
	}
	advanceNow(time.Second)
	c, err := m.Start(ctx, lspTestSpawn(conn, "c1", root, "c", nil))
	if err != nil {
		t.Fatalf("Start c: %v", err)
	}
	if ev := waitLSPEvent(t, events, isLSPExit(b.id)); ev.LSPReason != protocol.LSPExitEvicted {
		t.Fatalf("b exit reason = %q, want evicted", ev.LSPReason)
	}
	if m.lookup(a.id, "c1") == nil || m.lookup(c.id, "c1") == nil {
		t.Fatal("a or c missing after evicting b")
	}

	// With every slot holding open documents, a new server is refused.
	mustSend(t, a, didOpen(lspPathToURI(filepath.Join(root, "a.go"), runtime.GOOS == "windows")))
	mustSend(t, c, didOpen(lspPathToURI(filepath.Join(root, "c.go"), runtime.GOOS == "windows")))
	_, err = m.Start(ctx, lspTestSpawn(conn, "c1", root, "d", nil))
	if rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err); !ok || rpcErr.Code != protocol.ErrCodeLSPLimit {
		t.Fatalf("Start d err = %v, want ErrCodeLSPLimit", err)
	}
	if m.ActiveCount() != 2 {
		t.Fatalf("ActiveCount = %d, want 2", m.ActiveCount())
	}
}

func TestEditorLSPIdleStop(t *testing.T) {
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestLSPManager(t, fakeLSPBehavior{})
		m.idleTimeout = 200 * time.Millisecond
		conn, events := newEventSinkConn(t)
		sess, err := m.Start(t.Context(), lspTestSpawn(conn, "c1", root, "s", nil))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		uri := lspPathToURI(filepath.Join(root, "a.go"), runtime.GOOS == "windows")
		mustSend(t, sess, didOpen(uri))
		synctest.Wait()
		time.Sleep(3 * m.idleTimeout)
		synctest.Wait()
		if sess.isTerminating() {
			t.Fatal("session with an open document went idle")
		}
		mustSend(t, sess, `{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":"`+uri+`"}}}`)
		synctest.Wait()
		time.Sleep(m.idleTimeout)
		synctest.Wait()
		for {
			select {
			case ev := <-events:
				if isLSPExit(sess.id)(ev) {
					if ev.LSPReason != protocol.LSPExitIdle {
						t.Fatalf("exit reason = %q, want idle", ev.LSPReason)
					}
					return
				}
			default:
				t.Fatal("did not receive idle lsp_exit event")
			}
		}
	})
}

func TestEditorLSPStopConnAndOwnership(t *testing.T) {
	m, _ := newTestLSPManager(t, fakeLSPBehavior{})
	conn1, events1 := newEventSinkConn(t)
	conn2, _ := newEventSinkConn(t)
	root := t.TempDir()
	ctx := context.Background()
	var releases atomic.Int32

	s1, err := m.Start(ctx, lspTestSpawn(conn1, "c1", root, "a", &releases))
	if err != nil {
		t.Fatalf("Start c1: %v", err)
	}
	s2, err := m.Start(ctx, lspTestSpawn(conn2, "c2", root, "a", nil))
	if err != nil {
		t.Fatalf("Start c2: %v", err)
	}
	if s1 == s2 {
		t.Fatal("different connections shared a session")
	}
	if m.lookup(s1.id, "c2") != nil || m.lookup(s2.id, "c1") != nil {
		t.Fatal("lookup crossed connection ownership")
	}

	m.StopConn("c1")
	waitFor(t, "c1 sessions reaped", func() bool { return m.ActiveCount() == 1 && releases.Load() == 1 })
	if m.lookup(s2.id, "c2") == nil {
		t.Fatal("StopConn(c1) stopped c2's session")
	}
	// The dropped connection gets no lsp_exit; it is gone.
	select {
	case ev := <-events1:
		if ev.Type == protocol.EventLSPExit {
			t.Fatalf("lsp_exit sent to a dropped connection: %+v", ev)
		}
	case <-time.After(100 * time.Millisecond):
	}
}

func TestEditorLSPCloseAll(t *testing.T) {
	m, _ := newTestLSPManager(t, fakeLSPBehavior{})
	conn, _ := newEventSinkConn(t)
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if _, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, name, nil)); err != nil {
			t.Fatalf("Start %s: %v", name, err)
		}
	}
	done := make(chan struct{})
	go func() {
		m.CloseAll()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(lspTestWait):
		t.Fatal("CloseAll did not return")
	}
	if m.ActiveCount() != 0 {
		t.Fatalf("ActiveCount = %d after CloseAll", m.ActiveCount())
	}
	if _, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, "d", nil)); !errors.Is(err, errEditorLSPClosed) {
		t.Fatalf("Start after CloseAll err = %v, want errEditorLSPClosed", err)
	}
}

func TestLSPStderrRingKeepsTail(t *testing.T) {
	r := newLSPStderrRing(8)
	for _, s := range []string{"abc", "defgh", "ijk"} {
		if _, err := r.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.Tail(100); got != "defghijk" {
		t.Fatalf("Tail = %q, want defghijk", got)
	}
	if _, err := r.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if got := r.Tail(4); got != "6789" {
		t.Fatalf("Tail(4) = %q, want 6789", got)
	}
}

// TestEditorLSPConnDropDuringStartStopsServer covers a connection that drops
// while lsp/start is still spawning: StopConn runs before the session is
// registered, so Start itself must notice and kill the new server instead of
// leaving it running with no owner.
func TestEditorLSPConnDropDuringStartStopsServer(t *testing.T) {
	m, fs := newTestLSPManager(t, fakeLSPBehavior{})
	entered := make(chan struct{})
	gate := make(chan struct{})
	inner := fs.newStarter
	m.newStarter = func(h tools.Host, stderr io.Writer) lsp.StartProcessFunc {
		start := inner(h, stderr)
		return func(ctx context.Context, root string, env []string, command string, args []string) (*lsp.ProcessHandle, error) {
			close(entered)
			<-gate
			return start(ctx, root, env, command, args)
		}
	}
	conn, _ := newEventSinkConn(t)
	root := t.TempDir()
	var releases atomic.Int32
	errc := make(chan error, 1)
	go func() {
		_, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, "s", &releases))
		errc <- err
	}()
	<-entered
	m.StopConn("c1")
	close(gate)

	if err := <-errc; !errors.Is(err, errEditorLSPConnGone) {
		t.Fatalf("Start after the connection dropped = %v, want errEditorLSPConnGone", err)
	}
	select {
	case <-fs.server(0).done:
	case <-time.After(lspTestWait):
		t.Fatal("server spawned for a dropped connection is still running")
	}
	if n := m.ActiveCount(); n != 0 {
		t.Fatalf("ActiveCount = %d, want 0", n)
	}
	m.mu.Lock()
	_, stillLive := m.liveConns["c1"]
	reserved := m.reserved
	m.mu.Unlock()
	if stillLive || reserved != 0 {
		t.Fatalf("after StopConn: c1 live = %v, reserved = %d", stillLive, reserved)
	}
	// The host lease belongs to the lsp/start caller, which releases it when
	// Start fails; the manager must not release it a second time.
	if got := releases.Load(); got != 0 {
		t.Fatalf("manager released the caller's host lease %d times", got)
	}
}

func TestEditorLSPStartRefusesUnknownConn(t *testing.T) {
	m, fs := newTestLSPManager(t, fakeLSPBehavior{})
	conn, _ := newEventSinkConn(t)
	_, err := m.Start(context.Background(), lspTestSpawn(conn, "never-opened", t.TempDir(), "s", nil))
	if !errors.Is(err, errEditorLSPConnGone) {
		t.Fatalf("Start on an unlisted connection = %v, want errEditorLSPConnGone", err)
	}
	fs.mu.Lock()
	spawned := len(fs.servers)
	fs.mu.Unlock()
	if spawned != 0 {
		t.Fatalf("spawned %d servers for an unlisted connection", spawned)
	}
}

// TestEditorLSPOversizeServerMessagesKeepSession sends a response and a
// notification that fit the server budget but not one event frame once
// escaped ('<' becomes \u003c). The response must settle as a RequestFailed
// error, the notification must vanish, and the session must keep serving.
func TestEditorLSPOversizeServerMessagesKeepSession(t *testing.T) {
	big := strings.Repeat("<", 3<<20)
	m, _ := newTestLSPManager(t, fakeLSPBehavior{
		onMessage: func(srv *fakeLSPServer, msg lspMessage) {
			if msg.Method != "textDocument/definition" {
				return
			}
			srv.send(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":"` + big + `"}`)
			srv.send(`{"jsonrpc":"2.0","method":"window/logMessage","params":{"type":3,"message":"` + big + `"}}`)
			srv.send(`{"jsonrpc":"2.0","method":"window/logMessage","params":{"type":3,"message":"after big log"}}`)
		},
	})
	conn, events := newEventSinkConn(t)
	root := t.TempDir()
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", root, "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	mustSend(t, sess, lspTestInitialize)
	waitLSPEvent(t, events, isLSPMessageContaining(sess.id, "hoverProvider"))
	uri := lspPathToURI(filepath.Join(root, "a.go"), runtime.GOOS == "windows")
	pos := `"params":{"textDocument":{"uri":"` + uri + `"},"position":{"line":0,"character":0}}`
	mustSend(t, sess, `{"jsonrpc":"2.0","id":7,"method":"textDocument/definition",`+pos+`}`)

	ev := waitLSPEvent(t, events, isLSPMessageContaining(sess.id, `"id":7`))
	var reply struct {
		ID    int `json:"id"`
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(ev.LSPMessage), &reply); err != nil {
		t.Fatalf("decode replacement reply %q: %v", ev.LSPMessage, err)
	}
	if reply.ID != 7 || reply.Error.Code != lspCodeRequestFailed || reply.Error.Message != lspResponseTooLarge {
		t.Fatalf("oversize response became %s", ev.LSPMessage)
	}
	// The sink scanner caps frames at 1 MiB, so had the oversize
	// notification been sent, nothing after it could arrive.
	next := waitLSPEvent(t, events, func(ev protocol.Event) bool { return ev.LSPSessionID == sess.id })
	if next.Type != protocol.EventLSPMessage || !strings.Contains(next.LSPMessage, "after big log") {
		t.Fatalf("event after the oversize notification = %+v", next)
	}
	mustSend(t, sess, `{"jsonrpc":"2.0","id":8,"method":"textDocument/hover",`+pos+`}`)
	waitLSPEvent(t, events, isLSPMessageContaining(sess.id, "fake hover"))
	if sess.isTerminating() {
		t.Fatal("oversize server messages stopped the session")
	}
}

// TestEditorLSPWriteByteBudgetKills checks the byte cap on the client write
// queue trips well before the count cap when frames are large.
func TestEditorLSPWriteByteBudgetKills(t *testing.T) {
	const budget = 4 << 10
	m, _ := newTestLSPManager(t, fakeLSPBehavior{noRead: true})
	m.writeBudget = budget
	conn, events := newEventSinkConn(t)
	sess, err := m.Start(context.Background(), lspTestSpawn(conn, "c1", t.TempDir(), "s", nil))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	msg := `{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":"` + strings.Repeat("x", 3<<10) + `"}}`
	const maxSends = 10 // far below editorLSPQueueDepth
	sent := 0
	for ; sent < maxSends && !sess.isTerminating(); sent++ {
		mustSend(t, sess, msg)
	}
	ev := waitLSPEvent(t, events, isLSPExit(sess.id))
	if ev.LSPReason != protocol.LSPExitOverflow {
		t.Fatalf("exit reason = %q, want overflow", ev.LSPReason)
	}
	if sent >= maxSends {
		t.Fatalf("byte budget did not trip within %d sends", maxSends)
	}
}

func TestLSPEventPumpByteBudget(t *testing.T) {
	p := newLSPEventPump(nil, 100, nil)
	raw := json.RawMessage(strings.Repeat("a", 60))
	if !p.enqueue(raw) {
		t.Fatal("first 60-byte event refused under a 100-byte budget")
	}
	if p.enqueue(raw) {
		t.Fatal("second 60-byte event accepted over a 100-byte budget")
	}
	if got := p.queued.Load(); got != 60 {
		t.Fatalf("queued bytes = %d after a refused event, want 60", got)
	}
}

func TestLSPMessageEvent(t *testing.T) {
	big := strings.Repeat("<", 3<<20)
	tests := []struct {
		name      string
		msg       string
		wantErr   bool
		wantInMsg string
	}{
		{name: "small passes through", msg: `{"jsonrpc":"2.0","id":1,"result":"ok"}`, wantInMsg: `"result":"ok"`},
		{name: "oversize response becomes error", msg: `{"jsonrpc":"2.0","id":"r9","result":"` + big + `"}`, wantInMsg: `"id":"r9"`},
		{name: "oversize error response becomes error", msg: `{"jsonrpc":"2.0","id":3,"error":{"code":1,"message":"` + big + `"}}`, wantInMsg: `-32803`},
		{name: "oversize notification dropped", msg: `{"jsonrpc":"2.0","method":"window/logMessage","params":{"message":"` + big + `"}}`, wantErr: true},
		{name: "oversize server request dropped", msg: `{"jsonrpc":"2.0","id":4,"method":"x","params":"` + big + `"}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := lspMessageEvent("lsp_1", tt.msg)
			if tt.wantErr {
				if !errors.Is(err, errLSPEventTooLarge) {
					t.Fatalf("err = %v, want errLSPEventTooLarge", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("lspMessageEvent: %v", err)
			}
			if len(raw) > maxLSPEventBytes {
				t.Fatalf("event is %d bytes, over %d", len(raw), maxLSPEventBytes)
			}
			var ev protocol.Event
			if err := json.Unmarshal(raw, &ev); err != nil {
				t.Fatalf("decode event: %v", err)
			}
			if ev.Type != protocol.EventLSPMessage || ev.LSPSessionID != "lsp_1" || !strings.Contains(ev.LSPMessage, tt.wantInMsg) {
				t.Fatalf("event = %+v, want message containing %q", ev, tt.wantInMsg)
			}
		})
	}
}

// TestBrainLSPRelayRefusesClosedConn covers the brain-side race: a peer
// session whose lsp/start completes after the editor connection dropped must
// not be registered (the caller then stops it on the peer).
func TestBrainLSPRelayRefusesClosedConn(t *testing.T) {
	var r brainLSPRelay
	r.openConn("c1")
	first := &brainLSPSession{localID: "l1", remoteID: "r1", hostID: "host1", connID: "c1"}
	if got, err := r.insert(first); err != nil || got != nil {
		t.Fatalf("insert on a live connection = %v, %v", got, err)
	}
	owned := r.closeConn("c1")
	if len(owned) != 1 || owned[0] != first {
		t.Fatalf("closeConn returned %v, want the one owned session", owned)
	}
	late := &brainLSPSession{localID: "l2", remoteID: "r2", hostID: "host1", connID: "c1"}
	if _, err := r.insert(late); !errors.Is(err, errEditorLSPConnGone) {
		t.Fatalf("insert after closeConn = %v, want errEditorLSPConnGone", err)
	}
	if _, err := r.insert(&brainLSPSession{localID: "l3", remoteID: "r3", hostID: "host1", connID: "never"}); !errors.Is(err, errEditorLSPConnGone) {
		t.Fatalf("insert on an unlisted connection = %v, want errEditorLSPConnGone", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.liveConns) != 0 {
		t.Fatalf("liveConns = %v, want empty after closeConn", r.liveConns)
	}
	if r.byLocal["l2"] != nil || r.byLocal["l3"] != nil {
		t.Fatal("refused sessions were registered")
	}
}
