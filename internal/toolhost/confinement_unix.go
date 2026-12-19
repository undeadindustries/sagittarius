//go:build !windows

package toolhost

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// openFallbackScratchMount creates and opens a private per-UID scratch mount
// under os.TempDir() when <home>/.sagittarius/tmp cannot be created (for
// example, service accounts whose home is root-owned 0755). Ownership is
// verified on the opened *os.Root handle so a pre-created directory owned by
// another user in a shared /tmp is never mounted.
func openFallbackScratchMount() (confinedMount, bool) {
	logicalFallback := filepath.Clean(filepath.Join(os.TempDir(), fmt.Sprintf("sagittarius-%d", os.Geteuid())))
	if err := os.MkdirAll(logicalFallback, 0o700); err != nil {
		return confinedMount{}, false
	}
	fi, err := os.Lstat(logicalFallback)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return confinedMount{}, false
	}
	realFallback, err := filepath.EvalSymlinks(logicalFallback)
	if err != nil {
		return confinedMount{}, false
	}
	r, err := os.OpenRoot(realFallback)
	if err != nil {
		return confinedMount{}, false
	}
	if !verifyScratchRootOwned(r) {
		_ = r.Close()
		return confinedMount{}, false
	}
	if err := r.Chmod(".", 0o700); err != nil {
		_ = r.Close()
		return confinedMount{}, false
	}
	return confinedMount{
		abs:     realFallback,
		aliases: mountAliases(logicalFallback, realFallback),
		root:    r,
	}, true
}

// verifyScratchRootOwned reports whether the directory referenced by r is owned
// by the current effective UID.
func verifyScratchRootOwned(r *os.Root) bool {
	info, err := r.Stat(".")
	if err != nil || !info.IsDir() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Uid == uint32(os.Geteuid())
}
