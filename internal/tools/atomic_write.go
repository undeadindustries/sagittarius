package tools

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// maxWriteSymlinkHops bounds trailing symlink resolution during atomic
	// writes so a symlink cycle fails fast instead of looping indefinitely.
	maxWriteSymlinkHops = 40
	// atomicTempPrefix matches internal/toolhost's staged upload prefix so
	// stale-temp sweepers and ignore rules treat local and remote temps alike.
	atomicTempPrefix = ".sag-tmp-"
)

// ErrTooManySymlinks reports a symlink cycle encountered while resolving an
// atomic write target.
var ErrTooManySymlinks = errors.New("too many levels of symbolic links")

// AtomicWriteFile writes data to path atomically via a sibling temporary file,
// fsync, and rename so an interrupted save or crash never leaves a truncated
// destination file. When path is a symbolic link, AtomicWriteFile writes
// through the link to its target (preserving the symlink itself) and preserves
// the existing target file's permission bits, matching os.WriteFile semantics.
func AtomicWriteFile(path string, data []byte, perm fs.FileMode) error {
	if path == "" {
		return &fs.PathError{Op: "open", Path: path, Err: fs.ErrInvalid}
	}
	target, err := resolveAtomicWriteTarget(path)
	if err != nil {
		return err
	}

	existingFI, statErr := os.Stat(target)
	existed := statErr == nil
	if existed {
		if existingFI.IsDir() {
			// Delegate to os.OpenFile so callers receive the platform-native
			// directory write PathError (EISDIR on Unix, access error on Windows).
			f, openErr := os.OpenFile(target, os.O_WRONLY, 0)
			if openErr != nil {
				return openErr
			}
			_ = f.Close()
			return &fs.PathError{Op: "open", Path: path, Err: fs.ErrInvalid}
		}
		perm = existingFI.Mode().Perm()
	} else if perm&fs.ModePerm == 0 {
		perm = 0o644
	}

	tmpName, err := newAtomicTempName()
	if err != nil {
		return fmt.Errorf("atomic write temp name: %w", err)
	}
	dir := filepath.Dir(target)
	tmpPath := filepath.Join(dir, tmpName)

	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if len(data) > 0 {
		if _, err := f.Write(data); err != nil {
			return fmt.Errorf("atomic write %q: %w", path, err)
		}
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("atomic fsync %q: %w", path, err)
	}
	if err := f.Close(); err != nil {
		f = nil
		return fmt.Errorf("atomic close %q: %w", path, err)
	}
	f = nil

	if existed {
		// Re-apply the existing file's exact permission bits in case the process
		// umask masked bits during O_CREATE (for example 0755 executable scripts).
		if err := os.Chmod(tmpPath, perm); err != nil {
			return fmt.Errorf("atomic chmod %q: %w", path, err)
		}
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("atomic rename %q: %w", path, err)
	}
	committed = true
	return nil
}

func resolveAtomicWriteTarget(path string) (string, error) {
	cur := filepath.Clean(path)
	for range maxWriteSymlinkHops {
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			break
		}
		link, err := os.Readlink(cur)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(link) {
			cur = filepath.Clean(link)
		} else {
			cur = filepath.Clean(filepath.Join(filepath.Dir(cur), link))
		}
	}
	// Verify we terminated rather than exhausting maxWriteSymlinkHops on a cycle.
	if fi, err := os.Lstat(cur); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return "", &fs.PathError{Op: "open", Path: path, Err: ErrTooManySymlinks}
	}
	if realDir, err := filepath.EvalSymlinks(filepath.Dir(cur)); err == nil {
		cur = filepath.Join(realDir, filepath.Base(cur))
	}
	return cur, nil
}

func newAtomicTempName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return atomicTempPrefix + hex.EncodeToString(b[:]), nil
}
