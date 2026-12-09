package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// lspHandlerFixture is a daemon with a fake editor language server starter
// and one connected, initialized client.
type lspHandlerFixture struct {
	srv     *Server
	starter *fakeLSPStarter
	ctx     context.Context
}

func newLSPHandlerFixture(t *testing.T) *lspHandlerFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	starter := &fakeLSPStarter{}
	srv.editorLSP.newStarter = starter.newStarter
	srv.editorLSP.stopGrace = 500 * time.Millisecond
	return &lspHandlerFixture{srv: srv, starter: starter, ctx: ctx}
}

// connect opens a new client connection to the fixture daemon.
func (f *lspHandlerFixture) connect(t *testing.T) *client.Client {
	t.Helper()
	cli, _ := f.connectInit(t)
	return cli
}

// connectInit is connect that also returns the initialize result.
func (f *lspHandlerFixture) connectInit(t *testing.T) (*client.Client, *protocol.InitializeResult) {
	t.Helper()
	c1, c2 := net.Pipe()
	go f.srv.ServeStream(f.ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(f.ctx) }()
	t.Cleanup(func() { _ = cli.Close() })
	init, err := cli.Initialize(f.ctx, protocol.PeerInfo{Name: "lsp-test", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return cli, init
}

// useServer makes every languageId resolve to command with hint.
func (f *lspHandlerFixture) useServer(command, hint string) {
	f.srv.editorLSP.resolveServer = func(string) (editorLSPServer, bool) {
		return editorLSPServer{Command: command, InstallHint: hint}, true
	}
}

// openProject creates and registers a workspace, optionally with project
// settings, and returns its root.
func (f *lspHandlerFixture) openProject(t *testing.T, cli *client.Client, projectSettings string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(filepath.Join(dir, ".sagittarius"), 0o755); err != nil {
		t.Fatal(err)
	}
	if projectSettings != "" {
		if err := os.WriteFile(filepath.Join(dir, ".sagittarius", "settings.json"), []byte(projectSettings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cli.ProjectOpen(f.ctx, dir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	return dir
}

// subscribeLSP forwards lsp_* events from cli to a channel.
func subscribeLSP(t *testing.T, cli *client.Client) <-chan protocol.Event {
	t.Helper()
	ch := make(chan protocol.Event, 64)
	unsub := cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventLSPMessage || ev.Type == protocol.EventLSPExit {
			select {
			case ch <- ev:
			default:
			}
		}
	})
	t.Cleanup(unsub)
	return ch
}

func testExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

func TestLSPStartUnavailableOutcomes(t *testing.T) {
	f := newLSPHandlerFixture(t)
	cli, init := f.connectInit(t)
	if !init.Capabilities.EditorLSP {
		t.Fatal("Capabilities.EditorLSP = false")
	}

	enabledRoot := f.openProject(t, cli, "")
	disabledRoot := f.openProject(t, cli, `{"sagittarius":{"editorLsp":{"enabled":false}}}`)

	// The default registry has no server for an unknown language.
	res, err := cli.LSPStart(f.ctx, protocol.LSPStartParams{Ref: protocol.FSRef{Root: enabledRoot}, LanguageID: "cobol"})
	if err != nil {
		t.Fatalf("LSPStart cobol: %v", err)
	}
	if res.Available || res.Reason != protocol.LSPUnavailableNoServer {
		t.Fatalf("cobol result = %+v, want no_server", res)
	}

	f.useServer("sagittarius-test-no-such-language-server", "install it with the test hint")
	res, err = cli.LSPStart(f.ctx, protocol.LSPStartParams{Ref: protocol.FSRef{Root: enabledRoot}, LanguageID: "go"})
	if err != nil {
		t.Fatalf("LSPStart missing binary: %v", err)
	}
	if res.Available || res.Reason != protocol.LSPUnavailableNotInstalled || res.InstallHint != "install it with the test hint" {
		t.Fatalf("missing binary result = %+v, want not_installed with hint", res)
	}

	res, err = cli.LSPStart(f.ctx, protocol.LSPStartParams{Ref: protocol.FSRef{Root: disabledRoot}, LanguageID: "go"})
	if err != nil {
		t.Fatalf("LSPStart disabled: %v", err)
	}
	if res.Available || res.Reason != protocol.LSPUnavailableDisabled {
		t.Fatalf("disabled result = %+v, want disabled", res)
	}

	// An unregistered workspace is refused outright.
	if _, err := cli.LSPStart(f.ctx, protocol.LSPStartParams{Ref: protocol.FSRef{Root: t.TempDir()}, LanguageID: "go"}); err == nil {
		t.Fatal("LSPStart on an unregistered workspace succeeded")
	}
	if n := f.srv.editorLSP.ActiveCount(); n != 0 {
		t.Fatalf("ActiveCount = %d after unavailable starts", n)
	}
}

func TestLSPHandlersLifecycleAndOwnership(t *testing.T) {
	f := newLSPHandlerFixture(t)
	f.useServer(testExecutable(t), "")
	cli := f.connect(t)
	events := subscribeLSP(t, cli)
	root := f.openProject(t, cli, "")
	ref := protocol.FSRef{Root: root}

	res, err := cli.LSPStart(f.ctx, protocol.LSPStartParams{Ref: ref, LanguageID: "go"})
	if err != nil {
		t.Fatalf("LSPStart: %v", err)
	}
	if !res.Available || res.SessionID == "" || !strings.HasPrefix(res.RootURI, "file://") {
		t.Fatalf("LSPStart result = %+v", res)
	}
	again, err := cli.LSPStart(f.ctx, protocol.LSPStartParams{Ref: ref, LanguageID: "go"})
	if err != nil || again.SessionID != res.SessionID {
		t.Fatalf("repeat LSPStart = %+v, %v; want session reuse", again, err)
	}

	if _, err := cli.LSPSend(f.ctx, protocol.LSPSendParams{SessionID: res.SessionID, Message: lspTestInitialize}); err != nil {
		t.Fatalf("LSPSend initialize: %v", err)
	}
	waitLSPEvent(t, events, isLSPMessageContaining(res.SessionID, "hoverProvider"))

	// Oversized messages are rejected without killing the session.
	big := strings.Repeat("x", protocol.MaxLSPClientMessageBytes+1)
	if _, err := cli.LSPSend(f.ctx, protocol.LSPSendParams{SessionID: res.SessionID, Message: big}); !client.IsRPCErrorCode(err, jsonrpc.ErrInvalidParams) {
		t.Fatalf("oversized LSPSend err = %v, want InvalidParams", err)
	}
	if _, err := cli.LSPSend(f.ctx, protocol.LSPSendParams{SessionID: "lsp_nope", Message: lspTestInitialize}); !client.IsRPCErrorCode(err, protocol.ErrCodeUnknownLSPSession) {
		t.Fatalf("unknown session LSPSend err = %v, want ErrCodeUnknownLSPSession", err)
	}

	// Another connection cannot address this connection's session.
	other := f.connect(t)
	if _, err := other.LSPSend(f.ctx, protocol.LSPSendParams{SessionID: res.SessionID, Message: lspTestInitialize}); !client.IsRPCErrorCode(err, protocol.ErrCodeUnknownLSPSession) {
		t.Fatalf("cross-connection LSPSend err = %v, want ErrCodeUnknownLSPSession", err)
	}
	if _, err := other.LSPStop(f.ctx, protocol.LSPStopParams{SessionID: res.SessionID}); !client.IsRPCErrorCode(err, protocol.ErrCodeUnknownLSPSession) {
		t.Fatalf("cross-connection LSPStop err = %v, want ErrCodeUnknownLSPSession", err)
	}

	if _, err := cli.LSPStop(f.ctx, protocol.LSPStopParams{SessionID: res.SessionID}); err != nil {
		t.Fatalf("LSPStop: %v", err)
	}
	if ev := waitLSPEvent(t, events, isLSPExit(res.SessionID)); ev.LSPReason != protocol.LSPExitStopped {
		t.Fatalf("exit reason = %q, want stopped", ev.LSPReason)
	}
	if _, err := cli.LSPStop(f.ctx, protocol.LSPStopParams{SessionID: res.SessionID}); !client.IsRPCErrorCode(err, protocol.ErrCodeUnknownLSPSession) {
		t.Fatalf("second LSPStop err = %v, want ErrCodeUnknownLSPSession", err)
	}

	// Dropping the connection reaps its servers.
	if _, err := cli.LSPStart(f.ctx, protocol.LSPStartParams{Ref: ref, LanguageID: "go"}); err != nil {
		t.Fatalf("LSPStart after stop: %v", err)
	}
	if n := f.srv.editorLSP.ActiveCount(); n != 1 {
		t.Fatalf("ActiveCount = %d, want 1", n)
	}
	if err := cli.Close(); err != nil {
		t.Fatalf("client Close: %v", err)
	}
	waitFor(t, "connection-drop cleanup", func() bool { return f.srv.editorLSP.ActiveCount() == 0 })
}

func TestLSPMethodsAuthz(t *testing.T) {
	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	tcp := func(caps ...tlsca.Cap) context.Context {
		return withPrincipal(context.Background(), principal{transport: transportTCP, certName: "peer", caps: caps})
	}
	params := map[string]string{
		protocol.MethodLSPStart: `{"ref":{"root":"/srv/proj"},"languageId":"go"}`,
		protocol.MethodLSPSend:  `{"sessionId":"lsp_x","message":"{}"}`,
		protocol.MethodLSPStop:  `{"sessionId":"lsp_x"}`,
	}
	tests := []struct {
		name  string
		ctx   context.Context
		allow bool
	}{
		{name: "read and prompt only", ctx: tcp(tlsca.CapRead, tlsca.CapPrompt), allow: false},
		{name: "approve", ctx: tcp(tlsca.CapRead, tlsca.CapApprove), allow: true},
	}
	for _, tc := range tests {
		for method, raw := range params {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				err := srv.authorize(tc.ctx, method, []byte(raw))
				if (err == nil) != tc.allow {
					t.Fatalf("authorize(%s) err = %v, allow want %v", method, err, tc.allow)
				}
			})
		}
	}
}
