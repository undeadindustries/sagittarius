package daemon_test

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/daemon"
)

func TestListenPermissionsLiveConflictAndPeerCredentials(t *testing.T) {
	// A short prefix keeps the socket under the 104-byte sun_path limit even
	// with macOS's long per-user $TMPDIR.
	base, err := os.MkdirTemp("", "sag-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	sockPath := filepath.Join(base, "run", "daemon.sock")
	ln, err := daemon.Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen(%q): %v", sockPath, err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	dirInfo, err := os.Stat(filepath.Dir(sockPath))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if runtime.GOOS != "windows" {
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("dir perm = %04o, want 0700", got)
		}
	}

	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatalf("lstat sock: %v", err)
	}
	if sockInfo.Mode()&fs.ModeSocket == 0 {
		t.Fatalf("expected socket mode, got %v", sockInfo.Mode())
	}
	if runtime.GOOS != "windows" {
		if got := sockInfo.Mode().Perm(); got != 0o600 {
			t.Fatalf("socket perm = %04o, want 0600", got)
		}
	}

	// A second Listen while the first is live must return ErrDaemonAlreadyRunning.
	if ln2, err := daemon.Listen(sockPath); !errors.Is(err, daemon.ErrDaemonAlreadyRunning) {
		if ln2 != nil {
			_ = ln2.Close()
		}
		t.Fatalf("second Listen err = %v, want ErrDaemonAlreadyRunning", err)
	}

	// Peer-credential check: matching UID succeeds; mismatched expected UID fails closed.
	accepted := make(chan net.Conn, 1)
	go func() {
		c, aErr := ln.Accept()
		if aErr == nil {
			accepted <- c
		}
	}()

	clientConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = clientConn.Close() }()

	srvConn := <-accepted
	defer func() { _ = srvConn.Close() }()

	if err := daemon.VerifyPeerUID(srvConn, os.Geteuid()); err != nil {
		t.Fatalf("VerifyPeerUID(current euid) failed: %v", err)
	}
	if err := daemon.VerifyPeerUID(srvConn, os.Geteuid()+99999); !errors.Is(err, daemon.ErrPeerUIDMismatch) {
		t.Fatalf("VerifyPeerUID(wrong uid) = %v, want ErrPeerUIDMismatch", err)
	}

	// Non-Unix connections fail closed too.
	p1, p2 := net.Pipe()
	defer func() {
		_ = p1.Close()
		_ = p2.Close()
	}()
	if err := daemon.VerifyPeerUID(p1, os.Geteuid()); !errors.Is(err, daemon.ErrPeerUIDMismatch) {
		t.Fatalf("VerifyPeerUID(net.Pipe) = %v, want ErrPeerUIDMismatch", err)
	}
}

func TestListenLockFilePreventsTakeoverAndReleasesOnClose(t *testing.T) {
	base, err := os.MkdirTemp("", "sag-lock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	sockPath := filepath.Join(base, "run", "daemon.sock")
	ln, err := daemon.Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	lockInfo, err := os.Lstat(sockPath + ".lock")
	if err != nil {
		_ = ln.Close()
		t.Fatalf("lstat lock file: %v", err)
	}
	if !lockInfo.Mode().IsRegular() {
		_ = ln.Close()
		t.Fatalf("expected regular lock file, got %v", lockInfo.Mode())
	}

	// Even if the socket file itself is unlinked, the held <sock>.lock must
	// block a second Listen from taking over the path while ln is open.
	if err := os.Remove(sockPath); err != nil {
		_ = ln.Close()
		t.Fatalf("remove socket: %v", err)
	}
	if ln2, err := daemon.Listen(sockPath); !errors.Is(err, daemon.ErrDaemonAlreadyRunning) {
		if ln2 != nil {
			_ = ln2.Close()
		}
		_ = ln.Close()
		t.Fatalf("Listen while lock held = %v, want ErrDaemonAlreadyRunning", err)
	}

	// Closing ln releases <sock>.lock (leaving the lock inode in place) so a
	// replacement daemon can bind immediately.
	if err := ln.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	ln3, err := daemon.Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen after Close: %v", err)
	}
	if err := ln3.Close(); err != nil {
		t.Fatalf("Close ln3: %v", err)
	}
}

func TestResolveSocketPathFallsBackOnLongHome(t *testing.T) {
	t.Setenv("SAGITTARIUS_DAEMON_SOCKET", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	longHome := filepath.Join(t.TempDir(), strings.Repeat("very-long-segment-", 8))
	t.Setenv("SAGITTARIUS_HOME", longHome)

	p, err := daemon.ResolveSocketPath()
	if err != nil {
		t.Fatalf("ResolveSocketPath: %v", err)
	}
	if len(p) >= 104 {
		t.Fatalf("ResolveSocketPath = %q (len %d), want < 104", p, len(p))
	}
}
