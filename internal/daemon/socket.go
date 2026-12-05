package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
)

const (
	// unixSocketPathLimit is the conservative sun_path ceiling (macOS is 104,
	// Linux is 108).
	unixSocketPathLimit = pkgclient.UnixSocketPathLimit
	dialProbeTimeout    = 400 * time.Millisecond
)

// ErrDaemonAlreadyRunning indicates a live daemon is already accepting
// connections on the target socket path.
var ErrDaemonAlreadyRunning = errors.New("daemon: already running on socket")

// ErrPeerUIDMismatch indicates the connecting peer's kernel UID does not match
// the daemon's effective UID.
var ErrPeerUIDMismatch = errors.New("daemon: permission denied (peer uid mismatch)")

// ErrUnsupportedPlatform indicates the host OS cannot verify socket peer
// credentials, so the daemon refuses to listen rather than accept any local
// user.
var ErrUnsupportedPlatform = errors.New("daemon: unsupported platform (no socket peer credential check)")

// ResolveSocketPath returns the canonical Unix domain socket path for the
// current user's daemon, falling back to a short UID-scoped directory under
// os.TempDir() when the primary path would exceed unixSocketPathLimit.
func ResolveSocketPath() (string, error) {
	return pkgclient.DefaultSocketPath()
}

// Listen creates a 0600 Unix domain socket inside a verified 0700 directory.
// If a live listener already answers on path, ErrDaemonAlreadyRunning is
// returned; if a stale socket inode remains from a crashed process, it is
// replaced cleanly.
func Listen(path string) (net.Listener, error) {
	if !peerCredSupported {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedPlatform, runtime.GOOS)
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("daemon: socket path is required")
	}
	if len(path) >= unixSocketPathLimit {
		return nil, fmt.Errorf("daemon: socket path %q (%d bytes) exceeds limit %d", path, len(path), unixSocketPathLimit)
	}
	dir := filepath.Dir(path)
	if err := ensureSecureSocketDir(dir); err != nil {
		return nil, err
	}

	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("daemon: refusing to overwrite non-socket %q", path)
		}
		if probeConn, dialErr := net.DialTimeout("unix", path, dialProbeTimeout); dialErr == nil {
			_ = probeConn.Close()
			return nil, ErrDaemonAlreadyRunning
		}
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return nil, fmt.Errorf("daemon: remove stale socket %q: %w", path, rmErr)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("daemon: stat socket %q: %w", path, err)
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("daemon: listen %q: %w", path, err)
	}
	// On Windows os.Chmod only toggles FILE_ATTRIBUTE_READONLY; access is
	// governed by the owner-only DACL the socket inherits from its directory.
	if runtime.GOOS == "windows" {
		return ln, nil
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("daemon: chmod socket %q: %w", path, err)
	}
	return ln, nil
}

func ensureSecureSocketDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("daemon: create socket dir %q: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("daemon: lstat socket dir %q: %w", dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("daemon: socket parent %q must be a real directory, not a symlink", dir)
	}
	if err := verifyDirOwner(dir, info); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("daemon: chmod socket dir %q: %w", dir, err)
	}
	return nil
}

// VerifyPeerUID checks the kernel peer credentials of conn against expectedUID,
// failing closed with ErrPeerUIDMismatch when the peer identity differs or
// cannot be extracted. On Unix the identity is the peer UID; on Windows it is
// the peer process's token user SID compared with this process's SID (UIDs do
// not exist there, so expectedUID only matters when a test overrides it).
func VerifyPeerUID(conn net.Conn, expectedUID int) error {
	return verifyPeer(conn, expectedUID)
}
