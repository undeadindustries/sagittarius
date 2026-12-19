//go:build windows

package toolhost

import (
	"os"
	"path/filepath"
)

// openFallbackScratchMount mounts os.TempDir() on Windows when
// <home>/.sagittarius/tmp cannot be created. Windows temp directories are
// already per-user, and POSIX os.Geteuid() is unsupported (-1).
func openFallbackScratchMount() (confinedMount, bool) {
	logicalFallback := filepath.Clean(os.TempDir())
	if logicalFallback == "" {
		return confinedMount{}, false
	}
	if err := os.MkdirAll(logicalFallback, 0o700); err != nil {
		return confinedMount{}, false
	}
	realFallback, err := filepath.EvalSymlinks(logicalFallback)
	if err != nil {
		realFallback = logicalFallback
	}
	r, err := os.OpenRoot(realFallback)
	if err != nil {
		return confinedMount{}, false
	}
	return confinedMount{
		abs:     realFallback,
		aliases: mountAliases(logicalFallback, realFallback),
		root:    r,
	}, true
}
