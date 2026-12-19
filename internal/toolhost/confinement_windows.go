//go:build windows

package toolhost

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/winsec"
)

// openFallbackScratchMount creates and opens a dedicated owner-only
// %TEMP%\sagittarius scratch subdirectory on Windows when
// <home>\.sagittarius\tmp cannot be created, rather than exposing all of
// os.TempDir() to confined model tools.
func openFallbackScratchMount() (confinedMount, bool) {
	baseTemp := strings.TrimSpace(os.TempDir())
	if baseTemp == "" {
		return confinedMount{}, false
	}
	logicalFallback := filepath.Clean(filepath.Join(baseTemp, "sagittarius"))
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
	if err := winsec.VerifyOwner(realFallback); err != nil {
		return confinedMount{}, false
	}
	if err := winsec.RestrictToOwner(realFallback); err != nil {
		return confinedMount{}, false
	}
	r, err := os.OpenRoot(realFallback)
	if err != nil {
		return confinedMount{}, false
	}
	if info, sErr := r.Stat("."); sErr != nil || !info.IsDir() {
		_ = r.Close()
		return confinedMount{}, false
	}
	return confinedMount{
		abs:     realFallback,
		aliases: mountAliases(logicalFallback, realFallback),
		root:    r,
	}, true
}
