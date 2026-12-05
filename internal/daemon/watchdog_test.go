package daemon_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
)

const (
	watchTestInterval = 20 * time.Millisecond
	watchTestDeadline = 5 * time.Second
)

// startWatchedDaemon runs ListenAndServe with a fast watchdog and returns the
// socket path plus a channel closed when ListenAndServe returns.
func startWatchedDaemon(t *testing.T, idleExit time.Duration) (string, <-chan error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", filepath.Join(home, ".sagittarius"))

	sockDir, err := os.MkdirTemp("", "sag-wd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SocketPath:        sockPath,
		SkipLoginShellEnv: true,
		IdleExitAfter:     idleExit,
		WatchInterval:     watchTestInterval,
	})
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

// TestWatchdogExitsWhenSocketRemoved covers the orphan seen after interrupted
// e2e runs and temp reapers: once the socket path is deleted no client can
// reach the daemon, so it must exit instead of running forever.
func TestWatchdogExitsWhenSocketRemoved(t *testing.T) {
	sockPath, done := startWatchedDaemon(t, 0)
	assertRunning(t, done, 5*watchTestInterval, "while its socket still exists")
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}
	waitExit(t, done, "socket removal")
}

// TestWatchdogExitsWhenSocketReplacedAndKeepsNewSocket covers a second daemon
// binding the path: the old one must exit and must not unlink the newcomer.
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

// TestWatchdogIdleExitWaitsForClients checks the opt-in idle timeout: a
// connected client keeps the daemon alive; once it leaves, the daemon exits.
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

// TestWatchdogNoIdleExitByDefault guards the default: with IdleExitAfter unset
// an unattended daemon keeps running (sessions outlive their clients).
func TestWatchdogNoIdleExitByDefault(t *testing.T) {
	_, done := startWatchedDaemon(t, 0)
	assertRunning(t, done, 10*watchTestInterval, "with idle exit disabled")
}
