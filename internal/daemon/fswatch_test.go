package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestDaemonFSWatchLocalLifecycleAndEvents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, ".git", "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "fswatch-test", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.Capabilities.FSWatch {
		t.Fatal("InitializeResult.Capabilities.FSWatch = false, want true")
	}

	ref := protocol.FSRef{Root: workDir}
	if _, err := cli.FSWatch(ctx, protocol.FSWatchParams{Ref: ref, Dirs: []string{""}}); !client.IsRPCErrorCode(err, protocol.ErrCodeWorkspaceReq) {
		t.Fatalf("expected ErrCodeWorkspaceReq on unregistered workspace, got %v", err)
	}

	if _, err := cli.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}

	events := make(chan protocol.Event, 32)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventFilesChanged && ev.SessionID == "" {
			select {
			case events <- ev:
			default:
			}
		}
	})

	watchRes, err := cli.FSWatch(ctx, protocol.FSWatchParams{
		Ref:      ref,
		Dirs:     []string{""},
		Files:    []string{"src/app.go"},
		WatchGit: true,
	})
	if err != nil {
		t.Fatalf("FSWatch: %v", err)
	}
	if !watchRes.Active || watchRes.Mode != "fsnotify" {
		t.Fatalf("FSWatch = %+v, want active fsnotify", watchRes)
	}
	if watchRes.WatchedDirs < 3 {
		t.Fatalf("WatchedDirs = %d, want >= 3", watchRes.WatchedDirs)
	}
	if srv.ActiveWorkspaceWatchCount() != 1 {
		t.Fatalf("ActiveWorkspaceWatchCount() = %d, want 1", srv.ActiveWorkspaceWatchCount())
	}

	if err := os.WriteFile(filepath.Join(workDir, "src", "app.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".git", "HEAD"), []byte("ref: refs/heads/dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sawFile := false
	sawGit := false
	deadline := time.After(3 * time.Second)
	for !sawFile || !sawGit {
		select {
		case ev := <-events:
			if ev.Root != workDir {
				t.Fatalf("ev.Root = %q, want %q", ev.Root, workDir)
			}
			if slices.Contains(ev.Paths, "src/app.go") {
				sawFile = true
			}
			if ev.GitChanged {
				sawGit = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for watch events (sawFile=%v, sawGit=%v)", sawFile, sawGit)
		}
	}

	if err := cli.FSUnwatch(ctx, protocol.FSUnwatchParams{Ref: ref}); err != nil {
		t.Fatalf("FSUnwatch: %v", err)
	}
	if srv.ActiveWorkspaceWatchCount() != 0 {
		t.Fatalf("ActiveWorkspaceWatchCount() = %d after FSUnwatch, want 0", srv.ActiveWorkspaceWatchCount())
	}
}

func TestDaemonFSWatchMultiClientUnionDisconnectAndForget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, "b"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	dial := func() (*client.Client, chan protocol.Event) {
		p1, p2 := net.Pipe()
		go srv.ServeStream(ctx, p1)
		cli := client.New(p2)
		go func() { _ = cli.Serve(ctx) }()
		if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "multi-watch", Version: "1"}); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		ch := make(chan protocol.Event, 32)
		cli.OnEvent(func(ev protocol.Event) {
			if ev.Type == protocol.EventFilesChanged && ev.SessionID == "" {
				select {
				case ch <- ev:
				default:
				}
			}
		})
		return cli, ch
	}

	cli1, ch1 := dial()
	cli2, ch2 := dial()
	t.Cleanup(func() {
		_ = cli1.Close()
		_ = cli2.Close()
	})

	if _, err := cli1.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	ref := protocol.FSRef{Root: workDir}
	if _, err := cli1.FSWatch(ctx, protocol.FSWatchParams{Ref: ref, Dirs: []string{"a"}}); err != nil {
		t.Fatalf("cli1 FSWatch: %v", err)
	}
	if _, err := cli2.FSWatch(ctx, protocol.FSWatchParams{Ref: ref, Dirs: []string{"b"}}); err != nil {
		t.Fatalf("cli2 FSWatch: %v", err)
	}

	// Both clients share the single workspace watcher and receive events from a/ and b/.
	if err := os.WriteFile(filepath.Join(workDir, "a", "one.txt"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitPath := func(name string, ch <-chan protocol.Event, want string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-ch:
				if slices.Contains(ev.Paths, want) {
					return
				}
			case <-deadline:
				t.Fatalf("%s timed out waiting for %q", name, want)
			}
		}
	}
	waitPath("cli1", ch1, "a/one.txt")
	waitPath("cli2", ch2, "a/one.txt")

	// Disconnecting cli1 detaches its subscription while keeping cli2 subscribed on b/.
	_ = cli1.Close()
	detachDeadline := time.Now().Add(2 * time.Second)
	for {
		srv.fsWatchMgr.mu.Lock()
		var subCount int
		for _, ww := range srv.fsWatchMgr.workspaces {
			ww.subsMu.Lock()
			subCount += len(ww.subs)
			ww.subsMu.Unlock()
		}
		srv.fsWatchMgr.mu.Unlock()
		if subCount == 1 {
			break
		}
		if time.Now().After(detachDeadline) {
			t.Fatalf("fsWatch subscriber count = %d after cli1 close, want 1", subCount)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if srv.ActiveWorkspaceWatchCount() != 1 {
		t.Fatalf("ActiveWorkspaceWatchCount() = %d after cli1 close, want 1", srv.ActiveWorkspaceWatchCount())
	}
	if err := os.WriteFile(filepath.Join(workDir, "b", "two.txt"), []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitPath("cli2", ch2, "b/two.txt")

	// project/forget tears down the active workspace watcher cleanly.
	if _, err := cli2.ProjectForget(ctx, protocol.ProjectForgetParams{Root: workDir}); err != nil {
		t.Fatalf("ProjectForget: %v", err)
	}
	if srv.ActiveWorkspaceWatchCount() != 0 {
		t.Fatalf("ActiveWorkspaceWatchCount() = %d after ProjectForget, want 0", srv.ActiveWorkspaceWatchCount())
	}
}

func TestDaemonFSWatchTCPAuthz(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	readOnlyCtx := withPrincipal(context.Background(), principal{
		transport: transportTCP,
		certName:  "reader",
		caps:      []tlsca.Cap{tlsca.CapRead},
	})

	if err := srv.authorize(readOnlyCtx, protocol.MethodFSWatch, []byte(`{"ref":{"root":"/tmp/proj"}}`)); err != nil {
		t.Fatalf("CapRead should be allowed for local fs/watch, got %v", err)
	}
	if err := srv.authorize(readOnlyCtx, protocol.MethodFSUnwatch, []byte(`{"ref":{"root":"/tmp/proj"}}`)); err != nil {
		t.Fatalf("CapRead should be allowed for local fs/unwatch, got %v", err)
	}
	if err := srv.authorize(readOnlyCtx, protocol.MethodFSWatch, []byte(`{"ref":{"hostId":"gpu","root":"/srv/proj"}}`)); !client.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("CapRead remote fs/watch = %v, want ErrCodeCapabilityRequired", err)
	}
	if err := srv.authorize(readOnlyCtx, protocol.MethodFSUnwatch, []byte(`{"ref":{"hostId":"gpu","root":"/srv/proj"}}`)); !client.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("CapRead remote fs/unwatch = %v, want ErrCodeCapabilityRequired", err)
	}
}

func TestManagedSessionRespondInteractionCannotSpoofTimeout(t *testing.T) {
	replyCh := make(chan ui.ConfirmDecision, 1)
	ms := &managedSession{
		ring: newEventRing(16, 4096),
		interactions: map[string]*pendingInteraction{
			"int-1": {
				payload: protocol.InteractionPayload{
					InteractionID: "int-1",
					Kind:          protocol.InteractionConfirm,
				},
				confirmReply: replyCh,
			},
		},
	}

	// Client supplying clientId="timeout" with decision="deny" must produce
	// ConfirmDeny, never ConfirmTimeout.
	if err := ms.RespondInteraction(protocol.InteractionRespondParams{
		InteractionID: "int-1",
		Decision:      protocol.DecisionDeny,
		ClientID:      "timeout",
	}); err != nil {
		t.Fatalf("RespondInteraction: %v", err)
	}
	got := <-replyCh
	if got != ui.ConfirmDeny {
		t.Fatalf("decision = %v, want ui.ConfirmDeny (client must not spoof ConfirmTimeout)", got)
	}
}
