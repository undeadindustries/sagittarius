//go:build !unix

package remote

import "io/fs"

// isOwnedByCurrentUser fails closed on non-Unix platforms where OpenSSH
// ControlMaster Unix domain sockets are not used.
func isOwnedByCurrentUser(fs.FileInfo) bool {
	return false
}
