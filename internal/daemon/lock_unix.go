//go:build !windows

package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// errLockHeld reports that another live daemon holds the exclusive socket lock.
var errLockHeld = errors.New("daemon: socket lock held by another process")

// openSocketLockFile opens path without following a terminal symlink so an
// attacker or stray link inside the socket directory cannot redirect the lock.
func openSocketLockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("daemon: refusing symlinked lock file %q: %w", path, err)
		}
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("daemon: lock path %q is not a regular file (mode %v)", path, info.Mode()&fs.ModeType)
	}
	return f, nil
}

// tryLockFile takes a non-blocking exclusive flock on f. The kernel releases
// the lock automatically if the holder crashes or receives SIGKILL.
func tryLockFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return errLockHeld
	}
	return err
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
