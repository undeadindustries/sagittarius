package e2e

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestE2E_MockDaemonTerminalFlow exercises the full workspace terminal
// lifecycle against a real sagittarius daemon subprocess:
// project/open -> terminal/create -> terminal/attach -> terminal/write ->
// live terminal_output -> terminal/ack -> disconnect + reconnect replay ->
// terminal/killClient reap.
func TestE2E_MockDaemonTerminalFlow(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)

	home := t.TempDir()
	workDir := filepath.Join(t.TempDir(), "termproj")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("", "sag-term-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var daemonErr bytes.Buffer
	env := append(mockEnv(home, ""), "SAGITTARIUS_DAEMON_SOCKET="+sockPath)
	cmd := exec.CommandContext(ctx, bin, "daemon", "run", "--socket", sockPath)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.Stderr = &daemonErr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = invoke(t, bin, workDir, env, "daemon", "stop", "--socket", sockPath)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	// Wait for daemon socket to become dialable.
	var cli *client.Client
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var dErr error
		cli, dErr = client.Dial(ctx, sockPath)
		if dErr == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if cli == nil {
		t.Fatalf("timed out connecting to daemon subprocess (stderr: %s)", daemonErr.String())
	}
	defer func() { _ = cli.Close() }()
	go func() { _ = cli.Serve(ctx) }()

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "e2e-terminal", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	if !initRes.Capabilities.Terminal {
		t.Fatal("expected daemon Capabilities.Terminal == true")
	}

	if _, err := cli.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	ref := protocol.FSRef{Root: workDir}

	created, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{
		Ref:  ref,
		Rows: 24,
		Cols: 80,
	})
	if err != nil {
		t.Fatalf("TerminalCreate: %v", err)
	}
	termID := created.Terminal.ID

	var mu sync.Mutex
	var buf bytes.Buffer
	gotCh := make(chan struct{}, 32)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventTerminalOutput && ev.TermID == termID {
			mu.Lock()
			buf.Write(ev.TermData)
			mu.Unlock()
			select {
			case gotCh <- struct{}{}:
			default:
			}
		}
	})

	if _, err := cli.TerminalAttach(ctx, protocol.TerminalAttachParams{
		Ref:    ref,
		TermID: termID,
		Rows:   30,
		Cols:   100,
	}); err != nil {
		t.Fatalf("TerminalAttach: %v", err)
	}

	const sentinel = "E2E_TERMINAL_MARKER_991"
	if _, err := cli.TerminalWrite(ctx, protocol.TerminalWriteParams{
		Ref:    ref,
		TermID: termID,
		Data:   []byte("echo " + sentinel + "\n"),
	}); err != nil {
		t.Fatalf("TerminalWrite: %v", err)
	}

	waitDeadline := time.Now().Add(8 * time.Second)
	seen := false
	for time.Now().Before(waitDeadline) {
		mu.Lock()
		if strings.Contains(buf.String(), sentinel) {
			seen = true
		}
		mu.Unlock()
		if seen {
			break
		}
		select {
		case <-gotCh:
		case <-time.After(30 * time.Millisecond):
		}
	}
	if !seen {
		mu.Lock()
		got := buf.String()
		mu.Unlock()
		t.Fatalf("sentinel %q not observed in PTY output: %q", sentinel, got)
	}

	// Simulate reconnect from a second client within orphan grace: replay contains sentinel.
	_ = cli.Close()
	cli2, err := client.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial reconnect: %v", err)
	}
	defer func() { _ = cli2.Close() }()
	go func() { _ = cli2.Serve(ctx) }()
	if _, err := cli2.Initialize(ctx, protocol.PeerInfo{Name: "e2e-terminal-2", Version: "1"}); err != nil {
		t.Fatalf("Initialize reconnect: %v", err)
	}

	att, err := cli2.TerminalAttach(ctx, protocol.TerminalAttachParams{Ref: ref, TermID: termID})
	if err != nil {
		t.Fatalf("reconnect TerminalAttach: %v", err)
	}
	if !strings.Contains(string(att.Replay), sentinel) {
		t.Fatalf("reconnect Replay missing %q: %q", sentinel, string(att.Replay))
	}

	if _, err := cli2.TerminalKillClient(ctx); err != nil {
		t.Fatalf("TerminalKillClient: %v", err)
	}
	listed, err := cli2.TerminalList(ctx, protocol.TerminalListParams{Ref: ref})
	if err != nil {
		t.Fatalf("TerminalList: %v", err)
	}
	if len(listed.Terminals) != 0 {
		t.Fatalf("expected 0 terminals after TerminalKillClient, got %+v", listed.Terminals)
	}
}
