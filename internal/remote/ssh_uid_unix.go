//go:build unix

package remote

import (
	"io/fs"
	"os"
	"syscall"
)

// isOwnedByCurrentUser reports whether info belongs to the effective UID of
// the running process, rejecting pre-created /tmp directories owned by another
// local user on multi-user Unix systems.
func isOwnedByCurrentUser(info fs.FileInfo) bool {
	if info == nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return false
	}
	euid := os.Geteuid()
	if euid < 0 {
		return false
	}
	return st.Uid == uint32(euid)
}
