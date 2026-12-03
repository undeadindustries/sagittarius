// Command genicon writes the Sagittarius macOS app icon (.icns) for
// `make desktop-app`. It encodes the file directly so the build does not
// depend on `iconutil`. It is a build tool and is not shipped.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/undeadindustries/sagittarius/desktop/internal/appicon"
)

// icnsFileMode is world-readable because the icon is a public bundle resource.
const icnsFileMode = 0o644

func main() {
	out := flag.String("icns", "", "output .icns file path")
	flag.Parse()
	if err := run(*out); err != nil {
		fmt.Fprintln(os.Stderr, "genicon:", err)
		os.Exit(1)
	}
}

// run writes to a temp file in the target directory and then renames it, so
// an interrupted build never leaves a truncated icon behind that make would
// treat as up to date.
func run(path string) error {
	if path == "" || filepath.Ext(path) != ".icns" {
		return fmt.Errorf("-icns must name a file ending in .icns, got %q", path)
	}
	raw, err := appicon.ICNS()
	if err != nil {
		return fmt.Errorf("encode icns: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".genicon-*.icns")
	if err != nil {
		return fmt.Errorf("create temp icns: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		// Best-effort cleanup: after a successful rename the temp is gone and
		// Remove returns ErrNotExist, which is expected.
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close() // the write error is the one worth reporting
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Chmod(tmpName, icnsFileMode); err != nil {
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	return nil
}
