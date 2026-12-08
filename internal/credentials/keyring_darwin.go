//go:build darwin

package credentials

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

const darwinSecurityBinary = "/usr/bin/security"

// probeKeyringImpl checks macOS Keychain availability read-only without writing
// a dummy secret. Writing via `security add-generic-password` pops up a modal
// "Keychain Not Found" / "Reset To Defaults" GUI alert whenever the process has
// no default login keychain (for example, overridden HOME, sleep/wake lock, or
// headless SSH sessions).
func probeKeyringImpl(ctx context.Context, _ string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, keyringProbeTimeout)
	defer cancel()

	out, err := exec.CommandContext(probeCtx, darwinSecurityBinary, "default-keychain", "-d", "user").Output()
	if err != nil {
		return false
	}
	kcPath := parseDarwinDefaultKeychainPath(out)
	if kcPath == "" {
		return false
	}
	info, err := os.Stat(kcPath)
	return err == nil && !info.IsDir()
}

func parseDarwinDefaultKeychainPath(out []byte) string {
	line := strings.TrimSpace(string(out))
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = strings.TrimSpace(line[:nl])
	}
	return strings.Trim(line, "\"")
}
