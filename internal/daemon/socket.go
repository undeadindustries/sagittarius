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
	"sync"
	"time"

	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
)

const (
	// unixSocketPathLimit is the conservative sun_path ceiling (macOS is 104,
	// Linux is 108).
	unixSocketPathLimit = pkgclient.UnixSocketPathLimit
	dialProbeTimeout    = 400 * time.Millisecond
	// lockAcquireWait lets a replacement daemon wait out the final microseconds
	// between an exiting daemon closing its socket and releasing <sock>.lock,
	// while still failing fast when a healthy daemon holds the lock.
	lockAcquireWait = 200 * time.Millisecond
	lockPollStep    = 10 * time.Millisecond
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

// socketLock holds an OS-level exclusive lock on <socket>.lock for the lifetime
// of a listening daemon. The file is never unlinked so contenders always lock
// the same inode; the kernel releases the lock automatically on crash/SIGKILL.
type socketLock struct {
	path          string
	file          *os.File
	info          os.FileInfo
	checkIdentity bool
	once          sync.Once
}

func acquireSocketLock(lockPath string, wait time.Duration) (*socketLock, error) {
	deadline := time.Now().Add(wait)
	for {
		f, err := openSocketLockFile(lockPath)
		if err != nil {
			return nil, fmt.Errorf("daemon: open socket lock %q: %w", lockPath, err)
		}
		lockErr := tryLockFile(f)
		if lockErr == nil {
			fInfo, err1 := f.Stat()
			pInfo, err2 := os.Lstat(lockPath)
			// Pin pInfo's Windows file ID now while lockPath still names f.
			sameID := err1 == nil && err2 == nil && (!os.SameFile(pInfo, pInfo) || os.SameFile(fInfo, pInfo))
			if sameID {
				return &socketLock{
					path:          lockPath,
					file:          f,
					info:          pInfo,
					checkIdentity: os.SameFile(pInfo, pInfo),
				}, nil
			}
			// lockPath was unlinked/replaced between open and flock; retry on
			// the current path inode.
			_ = unlockFile(f)
			_ = f.Close()
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("daemon: socket lock %q vanished during acquisition", lockPath)
			}
			continue
		}
		_ = f.Close()
		if !errors.Is(lockErr, errLockHeld) {
			return nil, fmt.Errorf("daemon: lock %q: %w", lockPath, lockErr)
		}
		if !time.Now().Before(deadline) {
			return nil, ErrDaemonAlreadyRunning
		}
		time.Sleep(lockPollStep)
	}
}

// stillOurs reports whether lockPath on disk still names the file descriptor
// this process locked.
func (l *socketLock) stillOurs() bool {
	if l == nil {
		return false
	}
	info, err := os.Lstat(l.path)
	if err != nil {
		return false
	}
	return !l.checkIdentity || os.SameFile(info, l.info)
}

func (l *socketLock) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		_ = unlockFile(l.file)
		_ = l.file.Close()
		runtime.KeepAlive(l.file)
	})
}

// daemonListener wraps the active Unix domain socket together with its
// lifetime <sock>.lock and inode identity. Close unlinks the socket only while
// it still matches our bound inode (under <sock>.lock) before releasing the
// lock, and tryRebind swaps in a fresh UnixListener without dropping existing
// connections if the socket entry alone was unlinked.
type daemonListener struct {
	path string

	mu     sync.Mutex
	cur    net.Listener
	sock   *boundSocket
	lock   *socketLock
	closed bool
}

func (l *daemonListener) Accept() (net.Conn, error) {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return nil, net.ErrClosed
		}
		cur := l.cur
		l.mu.Unlock()

		conn, err := cur.Accept()
		if err == nil {
			return conn, nil
		}
		l.mu.Lock()
		swapped := !l.closed && l.cur != cur
		l.mu.Unlock()
		if swapped {
			continue
		}
		return nil, err
	}
}

func (l *daemonListener) Addr() net.Addr {
	l.mu.Lock()
	cur := l.cur
	l.mu.Unlock()
	return cur.Addr()
}

func (l *daemonListener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	cur := l.cur
	sock := l.sock
	lock := l.lock
	l.lock = nil
	l.mu.Unlock()

	closeErr := cur.Close()
	var rmErr error
	if sock != nil {
		rmErr = sock.removeIfOurs()
	}
	if lock != nil {
		lock.Release()
	}
	if closeErr != nil {
		return closeErr
	}
	return rmErr
}

func (l *daemonListener) boundSocket() *boundSocket {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sock
}

func (l *daemonListener) tryRebind() error {
	l.mu.Lock()
	closed := l.closed
	lock := l.lock
	l.mu.Unlock()
	if closed || lock == nil {
		return net.ErrClosed
	}
	if err := verifyExistingSocketDir(filepath.Dir(l.path)); err != nil {
		return err
	}
	if !lock.stillOurs() {
		return errors.New("socket lock file removed or replaced")
	}
	if _, err := os.Lstat(l.path); err == nil {
		// Another inode appeared between state() and tryRebind; let the next
		// check classify it rather than clobbering it.
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	newLn, newSock, err := bindUnixSocket(l.path)
	if err != nil {
		return err
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = newLn.Close()
		_ = newSock.removeIfOurs()
		return net.ErrClosed
	}
	oldLn := l.cur
	l.cur = newLn
	l.sock = newSock
	l.mu.Unlock()

	_ = oldLn.Close()
	return nil
}

// Listen creates a 0600 Unix domain socket inside a verified 0700 directory,
// serialized across processes by an exclusive lock on <path>.lock held until
// the returned Listener is closed. If a live listener already owns the lock or
// answers on path, ErrDaemonAlreadyRunning is returned; if a stale socket inode
// remains from a crashed process, it is replaced cleanly under the lock.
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

	lock, err := acquireSocketLock(path+".lock", lockAcquireWait)
	if err != nil {
		return nil, err
	}

	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&fs.ModeSocket == 0 {
			lock.Release()
			return nil, fmt.Errorf("daemon: refusing to overwrite non-socket %q", path)
		}
		if probeConn, dialErr := net.DialTimeout("unix", path, dialProbeTimeout); dialErr == nil {
			_ = probeConn.Close()
			lock.Release()
			return nil, ErrDaemonAlreadyRunning
		}
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			lock.Release()
			return nil, fmt.Errorf("daemon: remove stale socket %q: %w", path, rmErr)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		lock.Release()
		return nil, fmt.Errorf("daemon: stat socket %q: %w", path, err)
	}

	rawLn, sock, err := bindUnixSocket(path)
	if err != nil {
		lock.Release()
		return nil, err
	}
	return &daemonListener{
		path: path,
		cur:  rawLn,
		sock: sock,
		lock: lock,
	}, nil
}

func bindUnixSocket(path string) (net.Listener, *boundSocket, error) {
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, fmt.Errorf("daemon: listen %q: %w", path, err)
	}
	disableUnlinkOnClose(ln)
	// On Windows os.Chmod only toggles FILE_ATTRIBUTE_READONLY; access is
	// governed by the owner-only DACL the socket inherits from its directory.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o600); err != nil {
			_ = ln.Close()
			_ = os.Remove(path)
			return nil, nil, fmt.Errorf("daemon: chmod socket %q: %w", path, err)
		}
	}
	sock, err := newBoundSocket(path)
	if err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, nil, fmt.Errorf("daemon: stat bound socket %q: %w", path, err)
	}
	return ln, sock, nil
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

// verifyExistingSocketDir checks that dir still exists and satisfies the same
// ownership and permission invariants as ensureSecureSocketDir without ever
// recreating a deleted directory (such as $XDG_RUNTIME_DIR after logout).
func verifyExistingSocketDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("daemon: socket parent %q is no longer a directory", dir)
	}
	if err := verifyDirOwner(dir, info); err != nil {
		return err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("daemon: socket parent %q has unsafe permissions %04o", dir, info.Mode().Perm())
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
