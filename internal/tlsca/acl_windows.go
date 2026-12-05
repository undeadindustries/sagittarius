//go:build windows

package tlsca

import "github.com/undeadindustries/sagittarius/internal/winsec"

// restrictDirToOwner applies a protected owner-only DACL to dir. NTFS ignores
// chmod 0700, so without this the CA and client private keys would inherit
// the parent's ACL (often readable by every local user). The DACL's OICI
// ACEs are inherited by key files created inside dir.
func restrictDirToOwner(dir string) error {
	return winsec.RestrictToOwner(dir)
}
