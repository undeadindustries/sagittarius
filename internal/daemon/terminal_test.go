package daemon

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestDaemonTerminalLifecycleAuthzAndReplay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workDir := filepath.Join(t.TempDir(), "proj")
	subDir := filepath.Join(workDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "term-test", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.Capabilities.Terminal {
		t.Fatal("expected InitializeResult.Capabilities.Terminal == true")
	}

	ref := protocol.FSRef{Root: workDir}

	// Unregistered workspace must be rejected fail-closed.
	if _, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{Ref: ref}); err == nil {
		t.Fatal("expected unregistered workspace to fail TerminalCreate")
	}

	// Register workspace via project/open.
	if _, err := cli.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}

	// Parent traversal cwd must be rejected.
	if _, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{Ref: ref, Cwd: "../outside"}); err == nil {
		t.Fatal("expected traversal cwd to be rejected")
	}

	// Create terminal in subdirectory.
	created, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{
		Ref:  ref,
		Cwd:  "sub",
		Rows: 24,
		Cols: 80,
	})
	if err != nil {
		t.Fatalf("TerminalCreate: %v", err)
	}
	termID := created.Terminal.ID
	if !created.Terminal.Running || created.Terminal.Cwd != "sub" {
		t.Fatalf("unexpected TerminalInfo: %+v", created.Terminal)
	}

	// Collect live output events.
	var outMu sync.Mutex
	var outBuf bytes.Buffer
	outCh := make(chan struct{}, 32)
	unsub := cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventTerminalOutput && ev.TermID == termID {
			outMu.Lock()
			outBuf.Write(ev.TermData)
			outMu.Unlock()
			select {
			case outCh <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()

	att, err := cli.TerminalAttach(ctx, protocol.TerminalAttachParams{
		Ref:    ref,
		TermID: termID,
		Rows:   30,
		Cols:   100,
	})
	if err != nil {
		t.Fatalf("TerminalAttach: %v", err)
	}
	if att.Terminal.Rows != 30 || att.Terminal.Cols != 100 {
		t.Fatalf("expected resize on attach, got %dx%d", att.Terminal.Rows, att.Terminal.Cols)
	}

	// Send echo command and verify raw PTY output streams back.
	const marker = "SAG_TERM_OK_42"
	if _, err := cli.TerminalWrite(ctx, protocol.TerminalWriteParams{
		Ref:    ref,
		TermID: termID,
		Data:   []byte("echo " + marker + "\n"),
	}); err != nil {
		t.Fatalf("TerminalWrite: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		outMu.Lock()
		if strings.Contains(outBuf.String(), marker) {
			found = true
		}
		outMu.Unlock()
		if found {
			break
		}
		select {
		case <-outCh:
		case <-time.After(25 * time.Millisecond):
		}
	}
	if !found {
		outMu.Lock()
		got := outBuf.String()
		outMu.Unlock()
		t.Fatalf("did not receive %q in PTY output; got %q", marker, got)
	}

	// Ack bytes, rename, resize, list, and verify replay on a fresh attach.
	if _, err := cli.TerminalAck(ctx, protocol.TerminalAckParams{Ref: ref, TermID: termID, Bytes: 256}); err != nil {
		t.Fatalf("TerminalAck: %v", err)
	}
	renamed, err := cli.TerminalRename(ctx, protocol.TerminalRenameParams{Ref: ref, TermID: termID, Title: "build"})
	if err != nil {
		t.Fatalf("TerminalRename: %v", err)
	}
	if renamed.Title != "build" {
		t.Fatalf("Title = %q, want build", renamed.Title)
	}
	if _, err := cli.TerminalResize(ctx, protocol.TerminalResizeParams{Ref: ref, TermID: termID, Rows: 40, Cols: 120}); err != nil {
		t.Fatalf("TerminalResize: %v", err)
	}
	listed, err := cli.TerminalList(ctx, protocol.TerminalListParams{Ref: ref})
	if err != nil {
		t.Fatalf("TerminalList: %v", err)
	}
	if len(listed.Terminals) != 1 || listed.Terminals[0].Title != "build" {
		t.Fatalf("TerminalList = %+v", listed.Terminals)
	}

	// Re-attach must replay buffered output containing marker.
	att2, err := cli.TerminalAttach(ctx, protocol.TerminalAttachParams{Ref: ref, TermID: termID})
	if err != nil {
		t.Fatalf("re-Attach: %v", err)
	}
	if !strings.Contains(string(att2.Replay), marker) {
		t.Fatalf("re-Attach Replay missing %q: %q", marker, string(att2.Replay))
	}

	// Graceful app quit via TerminalKillClient reaps owned terminals immediately.
	if _, err := cli.TerminalKillClient(ctx); err != nil {
		t.Fatalf("TerminalKillClient: %v", err)
	}
	listedAfter, err := cli.TerminalList(ctx, protocol.TerminalListParams{Ref: ref})
	if err != nil {
		t.Fatalf("TerminalList after killClient: %v", err)
	}
	if len(listedAfter.Terminals) != 0 {
		t.Fatalf("expected 0 terminals after TerminalKillClient, got %+v", listedAfter.Terminals)
	}
}

func TestDaemonTerminalTCPRequiresAdminCap(t *testing.T) {
	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	approveOnly := withPrincipal(context.Background(), principal{
		transport: transportTCP,
		certName:  "approver",
		caps:      []tlsca.Cap{tlsca.CapRead, tlsca.CapPrompt, tlsca.CapApprove},
	})
	if err := srv.authorize(approveOnly, protocol.MethodTerminalCreate, []byte(`{"ref":{"root":"/tmp"}}`)); err == nil {
		t.Fatal("expected CapApprove-only TCP principal to be denied terminal/create")
	}

	adminOnly := withPrincipal(context.Background(), principal{
		transport: transportTCP,
		certName:  "admin",
		caps:      []tlsca.Cap{tlsca.CapRead, tlsca.CapPrompt, tlsca.CapAdmin},
	})
	if err := srv.authorize(adminOnly, protocol.MethodTerminalCreate, []byte(`{"ref":{"root":"/tmp"}}`)); err != nil {
		t.Fatalf("expected CapAdmin TCP principal to be allowed local terminal/create, got %v", err)
	}
	// Remote SSH workspace additionally requires CapApprove so admin-only cannot pivot to SSH.
	if err := srv.authorize(adminOnly, protocol.MethodTerminalCreate, []byte(`{"ref":{"hostId":"remote1","root":"/srv/app"}}`)); err == nil {
		t.Fatal("expected admin-only TCP principal without CapApprove to be denied remote terminal/create")
	}
}
