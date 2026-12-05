//go:build !windows

package tlsca

import (
	"fmt"
	"os"
)

// restrictDirToOwner sets dir to mode 0700 so only the owning user can list
// or open the private keys inside it.
func restrictDirToOwner(dir string) error {
	if err := os.Chmod(dir, secureDirMode); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	return nil
}
