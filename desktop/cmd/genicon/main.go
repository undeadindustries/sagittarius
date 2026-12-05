// Command genicon writes the Sagittarius app icon for desktop packaging:
// .icns for the macOS bundle, .ico for Windows, and sized PNGs for the Linux
// hicolor theme. It encodes every format directly so builds never depend on
// iconutil or ImageMagick. It is a build tool and is not shipped.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/undeadindustries/sagittarius/desktop/internal/appicon"
)

// iconFileMode is world-readable because icons are public package resources.
const iconFileMode = 0o644

// iconDirMode lets packagers read the output directory.
const iconDirMode = 0o755

func main() {
	icns := flag.String("icns", "", "output .icns file path")
	ico := flag.String("ico", "", "output .ico file path")
	pngPath := flag.String("png", "", "output .png file path (requires -size)")
	size := flag.Int("size", 0, "edge length in pixels for -png")
	flag.Parse()
	if err := run(*icns, *ico, *pngPath, *size); err != nil {
		fmt.Fprintln(os.Stderr, "genicon:", err)
		os.Exit(1)
	}
}

// run encodes each requested format. At least one output is required so a
// mistyped make rule fails loudly instead of producing nothing.
func run(icns, ico, pngPath string, size int) error {
	if icns == "" && ico == "" && pngPath == "" {
		return errors.New("nothing to do: pass -icns, -ico, or -png with -size")
	}
	if icns != "" {
		if err := emit(icns, ".icns", appicon.ICNS); err != nil {
			return err
		}
	}
	if ico != "" {
		if err := emit(ico, ".ico", appicon.ICO); err != nil {
			return err
		}
	}
	if pngPath != "" {
		if size == 0 {
			return errors.New("-png requires -size")
		}
		if err := emit(pngPath, ".png", func() ([]byte, error) { return appicon.PNG(size) }); err != nil {
			return err
		}
	}
	return nil
}

// emit checks the extension, encodes, and installs the file atomically.
func emit(path, ext string, encode func() ([]byte, error)) error {
	if filepath.Ext(path) != ext {
		return fmt.Errorf("output must end in %s, got %q", ext, path)
	}
	raw, err := encode()
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	return writeAtomic(path, raw)
}

// writeAtomic writes to a temp file in the target directory and then renames
// it, so an interrupted build never leaves a truncated icon behind that make
// would treat as up to date.
func writeAtomic(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, iconDirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".genicon-*")
	if err != nil {
		return fmt.Errorf("create temp icon: %w", err)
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
	if err := os.Chmod(tmpName, iconFileMode); err != nil {
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	return nil
}
