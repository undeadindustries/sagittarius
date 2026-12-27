package daemon_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	watchTestInterval = 20 * time.Millisecond
	watchTestDeadline = 5 * time.Second
)

func startWatchedDaemonWithOpts(t *testing.T, opts daemon.ServerOptions) (string, <-chan error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", filepath.Join(home, ".sagittarius"))
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	sockDir, err := os.MkdirTemp("", "sag-wd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	opts.SocketPath = sockPath
	opts.SkipLoginShellEnv = true
	if opts.WatchInterval <= 0 {
		opts.WatchInterval = watchTestInterval
	}

	srv, err := daemon.NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe(context.Background()) }()
	t.Cleanup(func() { _ = srv.Close() })

	deadline := time.Now().Add(watchTestDeadline)
	for {
		if _, err := os.Lstat(sockPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("socket %s never appeared", sockPath)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return sockPath, done
}

// startWatchedDaemon runs ListenAndServe with a fast watchdog and returns the
// socket path plus a channel closed when ListenAndServe returns.
func startWatchedDaemon(t *testing.T, idleExit time.Duration) (string, <-chan error) {
	t.Helper()
	return startWatchedDaemonWithOpts(t, daemon.ServerOptions{
		IdleExitAfter:    idleExit,
		IdleExitExplicit: idleExit > 0,
	})
}

func waitExit(t *testing.T, done <-chan error, why string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ListenAndServe returned error after %s: %v", why, err)
		}
	case <-time.After(watchTestDeadline):
		t.Fatalf("daemon still running %v after %s", watchTestDeadline, why)
	}
}

func assertRunning(t *testing.T, done <-chan error, d time.Duration, why string) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("daemon exited (%v) %s", err, why)
	case <-time.After(d):
	}
}

// TestWatchdogRebindsWhenSocketFileRemoved verifies that unlinking only the
// socket file (while its secure parent directory and <sock>.lock remain intact)
// recreates the socket in place without killing live sessions.
func TestWatchdogRebindsWhenSocketFileRemoved(t *testing.T) {
	sockPath, done := startWatchedDaemon(t, 0)

	ctx, cancel := context.WithTimeout(context.Background(), watchTestDeadline)
	defer cancel()

	cli1, err := pkgclient.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("initial Dial: %v", err)
	}
	defer func() { _ = cli1.Close() }()
	sess, err := cli1.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(watchTestDeadline)
	for {
		if _, err := os.Lstat(sockPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("watchdog did not recreate %s", sockPath)
		}
		time.Sleep(5 * time.Millisecond)
	}
	assertRunning(t, done, 2*watchTestInterval, "after recreating unlinked socket")

	cli2, err := pkgclient.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial after rebind: %v", err)
	}
	defer func() { _ = cli2.Close() }()
	snap, err := cli2.SessionSnapshot(ctx, sess.SessionID)
	if err != nil || snap.Session.SessionID != sess.SessionID {
		t.Fatalf("SessionSnapshot on rebound socket = %+v, err=%v", snap, err)
	}
}

// TestWatchdogExitsWhenSocketDirRemoved covers logout ($XDG_RUNTIME_DIR
// removal), temp-directory cleanup, and interrupted test directories: once the
// parent directory is gone, the daemon drains and exits rather than recreating
// deleted directories.
func TestWatchdogExitsWhenSocketDirRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot unlink an open lock file while the daemon holds it")
	}
	sockPath, done := startWatchedDaemon(t, 0)
	assertRunning(t, done, 3*watchTestInterval, "while its socket dir exists")
	if err := os.RemoveAll(filepath.Dir(sockPath)); err != nil {
		t.Fatal(err)
	}
	waitExit(t, done, "socket directory removal")
}

// TestWatchdogExitsWhenSocketAndLockRemoved ensures the daemon never rebinds
// without still owning <sock>.lock at its on-disk path.
func TestWatchdogExitsWhenSocketAndLockRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot unlink an open lock file while the daemon holds it")
	}
	sockPath, done := startWatchedDaemon(t, 0)
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sockPath + ".lock"); err != nil {
		t.Fatal(err)
	}
	waitExit(t, done, "socket and lock removal")
}

// TestWatchdogExitsWhenSocketReplacedAndKeepsNewSocket covers another listener
// sitting at the path: the old daemon must exit and must not unlink the newcomer.
func TestWatchdogExitsWhenSocketReplacedAndKeepsNewSocket(t *testing.T) {
	sockPath, done := startWatchedDaemon(t, 0)
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}
	other, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("bind replacement: %v", err)
	}
	t.Cleanup(func() { _ = other.Close() })
	before, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatal(err)
	}

	waitExit(t, done, "socket replacement")

	after, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatalf("replacement socket was deleted by the exiting daemon: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("replacement socket inode changed")
	}
}

// TestWatchdogDrainingRefusesNewTurnsAndExitsAfterInFlightTurn verifies that a
// draining daemon (`daemon/shutdown` with whenIdle=true or socket eviction)
// rejects new turns so shutdown cannot be starved, while letting the active
// turn finish cleanly before exiting.
func TestWatchdogDrainingRefusesNewTurnsAndExitsAfterInFlightTurn(t *testing.T) {
	inTurn := make(chan struct{})
	releaseTurn := make(chan struct{})
	sockPath, done := startWatchedDaemonWithOpts(t, daemon.ServerOptions{
		BeforeTurnHook: func(_ string) {
			close(inTurn)
			<-releaseTurn
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), watchTestDeadline)
	defer cancel()
	cli, err := pkgclient.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = cli.Close() }()

	sess1, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("SessionNew 1: %v", err)
	}
	sess2, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("SessionNew 2: %v", err)
	}

	if _, err := cli.Prompt(ctx, sess1.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "/help"},
	}); err != nil {
		t.Fatalf("SessionPrompt 1: %v", err)
	}
	<-inTurn

	sd, err := cli.DaemonShutdown(ctx, true)
	if err != nil {
		t.Fatalf("DaemonShutdown(whenIdle): %v", err)
	}
	if sd.ShuttingDown || !sd.RestartPending {
		t.Fatalf("DaemonShutdown(whenIdle) while busy = %+v, want ShuttingDown=false RestartPending=true", sd)
	}

	// A connected client must not be able to start another turn while draining.
	_, err = cli.Prompt(ctx, sess2.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "another turn"},
	})
	if !pkgclient.IsRPCErrorCode(err, protocol.ErrCodeDaemonDraining) {
		t.Fatalf("SessionPrompt while draining err = %v, want ErrCodeDaemonDraining", err)
	}

	assertRunning(t, done, 3*watchTestInterval, "while active turn is still running")
	close(releaseTurn)
	waitExit(t, done, "active turn finished during when-idle drain")
}

// TestWatchdogEvictionRefusesSessionsAndReleasesLockWhileDraining verifies that
// once the socket directory is removed during a turn, the daemon immediately
// rejects new session creation/resume on existing connections and exits as soon
// as the in-flight turn completes.
func TestWatchdogEvictionRefusesSessionsAndReleasesLockWhileDraining(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot unlink an open lock file while the daemon holds it")
	}
	inTurn := make(chan struct{})
	releaseTurn := make(chan struct{})
	sockPath, done := startWatchedDaemonWithOpts(t, daemon.ServerOptions{
		BeforeTurnHook: func(_ string) {
			close(inTurn)
			<-releaseTurn
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), watchTestDeadline)
	defer cancel()
	cli, err := pkgclient.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = cli.Close() }()

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if _, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "/help"},
	}); err != nil {
		t.Fatalf("SessionPrompt: %v", err)
	}
	<-inTurn

	if err := os.RemoveAll(filepath.Dir(sockPath)); err != nil {
		t.Fatal(err)
	}

	// Wait for the watchdog tick to mark the daemon evicted.
	deadline := time.Now().Add(watchTestDeadline)
	for {
		_, newErr := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir()})
		if pkgclient.IsRPCErrorCode(newErr, protocol.ErrCodeDaemonDraining) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected ErrCodeDaemonDraining after eviction, last err=%v", newErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, resErr := cli.SessionResume(ctx, protocol.SessionResumeParams{Root: t.TempDir(), Ref: sess.SessionID}); !pkgclient.IsRPCErrorCode(resErr, protocol.ErrCodeDaemonDraining) {
		t.Fatalf("SessionResume after eviction err = %v, want ErrCodeDaemonDraining", resErr)
	}

	assertRunning(t, done, 2*watchTestInterval, "while evicted daemon drains in-flight turn")
	close(releaseTurn)
	waitExit(t, done, "in-flight turn finished after eviction")
}

// TestWatchdogIdleExitWaitsForClients checks the idle timeout: a connected
// client keeps the daemon alive; once it leaves, the daemon exits.
func TestWatchdogIdleExitWaitsForClients(t *testing.T) {
	const idle = 100 * time.Millisecond
	sockPath, done := startWatchedDaemon(t, idle)

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	assertRunning(t, done, 4*idle, "while a client is connected")
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	waitExit(t, done, "the last client disconnected")
	if _, err := os.Lstat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("socket should be removed on clean exit, lstat err=%v", err)
	}
}

// TestWatchdogIdleExitWaitsForBackgroundProcesses verifies that a backgrounded
// shell job (`&`) keeps an unattended daemon alive until the job exits.
func TestWatchdogIdleExitWaitsForBackgroundProcesses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sleep & background shell test")
	}
	const idle = 100 * time.Millisecond
	sockPath, done := startWatchedDaemon(t, idle)

	ctx, cancel := context.WithTimeout(context.Background(), watchTestDeadline)
	defer cancel()
	cli, err := pkgclient.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir(), Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	turnDone := make(chan struct{}, 1)
	var eventsMu sync.Mutex
	var events []protocol.Event
	unsub := cli.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
		if ev.Type == protocol.EventTurnDone {
			select {
			case turnDone <- struct{}{}:
			default:
			}
		}
	})
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if _, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: `!trap '' HUP; sleep 30 </dev/null >/dev/null 2>&1 & echo "bg:$!"`},
	}); err != nil {
		t.Fatalf("SessionPrompt(background sleep): %v", err)
	}
	select {
	case <-turnDone:
	case <-ctx.Done():
		t.Fatal("timed out waiting for bang turn to finish")
	}
	unsub()

	var (
		bg    *protocol.BgProcListResult
		bgErr error
	)
	bgDeadline := time.Now().Add(500 * time.Millisecond)
	for {
		bg, bgErr = cli.BgProcList(ctx, sess.SessionID)
		if bgErr == nil && len(bg.Processes) > 0 {
			break
		}
		if time.Now().After(bgDeadline) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if bgErr != nil || bg == nil || len(bg.Processes) == 0 {
		eventsMu.Lock()
		snapshot := append([]protocol.Event(nil), events...)
		eventsMu.Unlock()
		t.Fatalf("expected tracked background process, got %+v err=%v events=%+v", bg, bgErr, snapshot)
	}
	pid := bg.Processes[0].PID
	t.Cleanup(func() {
		p, findErr := os.FindProcess(pid)
		if findErr == nil {
			_ = p.Kill()
		}
	})

	// Disconnect all clients while the background process is still running.
	if err := cli.Close(); err != nil {
		t.Fatal(err)
	}
	assertRunning(t, done, 4*idle, "while a background process is running with zero clients")

	// Reconnect and kill the background process; once no clients and no bgprocs
	// remain, the idle timer must reap the daemon.
	cli2, err := pkgclient.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("reconnect Dial: %v", err)
	}
	if err := cli2.BgProcKill(ctx, sess.SessionID, pid); err != nil {
		t.Fatalf("BgProcKill: %v", err)
	}
	if err := cli2.Close(); err != nil {
		t.Fatal(err)
	}
	// Allow bgproc's 1s reaper to observe the killed process before idle Exit.
	waitExit(t, done, "background process killed and client disconnected")
}

type memCAKeyStore struct {
	mu  sync.Mutex
	key string
}

func (m *memCAKeyStore) GetCAKey(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.key, nil
}

func (m *memCAKeyStore) SetCAKey(_ context.Context, k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.key = k
	return nil
}

func (m *memCAKeyStore) DeleteCAKey(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.key = ""
	return nil
}

// TestWatchdogImplicitIdleExitSkipsActiveTCPListener ensures the implicit
// auto-spawn idle timeout never tears down an opt-in TCP+mTLS listener that
// remote clients rely on.
func TestWatchdogImplicitIdleExitSkipsActiveTCPListener(t *testing.T) {
	store := tlsca.NewStore(t.TempDir(), &memCAKeyStore{})
	if _, err := store.Init(context.Background(), tlsca.InitOptions{
		Name: "test-ca",
		SANs: []string{"127.0.0.1"},
	}); err != nil {
		t.Fatalf("tlsca Init: %v", err)
	}
	const idle = 80 * time.Millisecond
	_, done := startWatchedDaemonWithOpts(t, daemon.ServerOptions{
		IdleExitAfter:    idle,
		IdleExitExplicit: false,
		TLSStore:         store,
		TCPConfig: &config.DaemonTCPSettings{
			Enabled: true,
			Listen:  "127.0.0.1:0",
		},
	})
	assertRunning(t, done, 4*idle, "with implicit idle exit and active TCP+mTLS listener")
}

// TestWatchdogNoIdleExitByDefault guards the explicit/service default: with
// IdleExitAfter unset an unattended daemon keeps running.
func TestWatchdogNoIdleExitByDefault(t *testing.T) {
	_, done := startWatchedDaemon(t, 0)
	assertRunning(t, done, 10*watchTestInterval, "with idle exit disabled")
}
