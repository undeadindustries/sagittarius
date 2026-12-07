//go:build linux

package fsservice

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// moveLocalPathToOSTrash implements the FreeDesktop.org Trash 1.0 specification
// in pure Go, writing an exclusive `.trashinfo` file before moving the payload
// into `$XDG_DATA_HOME/Trash/files` (or `~/.local/share/Trash/files`), and
// falling back to `os.RemoveAll` if the trash home sits on a different mount.
func moveLocalPathToOSTrash(_ context.Context, absPath string) error {
	trashHome, err := resolveLinuxTrashDir()
	if err != nil {
		return os.RemoveAll(absPath)
	}
	filesDir := filepath.Join(trashHome, "files")
	infoDir := filepath.Join(trashHome, "info")
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return os.RemoveAll(absPath)
	}
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return os.RemoveAll(absPath)
	}

	base := filepath.Base(absPath)
	delDate := time.Now().Format("2006-01-02T15:04:05")
	escapedPath := escapeFreeDesktopTrashPath(absPath)
	body := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n", escapedPath, delDate)

	for attempt := 0; attempt < 100; attempt++ {
		candidate := base
		if attempt > 0 {
			ext := filepath.Ext(base)
			stem := strings.TrimSuffix(base, ext)
			candidate = fmt.Sprintf("%s.%d%s", stem, attempt+1, ext)
		}
		infoPath := filepath.Join(infoDir, candidate+".trashinfo")
		f, oErr := os.OpenFile(infoPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if oErr != nil {
			if os.IsExist(oErr) {
				continue
			}
			return os.RemoveAll(absPath)
		}
		_, wErr := f.WriteString(body)
		cErr := f.Close()
		if wErr != nil || cErr != nil {
			_ = os.Remove(infoPath)
			return os.RemoveAll(absPath)
		}

		dstPath := filepath.Join(filesDir, candidate)
		if rErr := os.Rename(absPath, dstPath); rErr != nil {
			_ = os.Remove(infoPath)
			return os.RemoveAll(absPath)
		}
		return nil
	}
	return os.RemoveAll(absPath)
}

func resolveLinuxTrashDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "Trash"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("missing user home")
	}
	return filepath.Join(home, ".local", "share", "Trash"), nil
}

func escapeFreeDesktopTrashPath(p string) string {
	segs := strings.Split(filepath.ToSlash(p), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}
