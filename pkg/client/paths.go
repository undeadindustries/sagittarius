package client

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// UnixSocketPathLimit is the conservative sun_path byte ceiling (macOS is
	// 104, Linux is 108).
	UnixSocketPathLimit = 104

	sagittariusDirName = ".sagittarius"
	socketFileName     = "daemon.sock"
	socketEnvOverride  = "SAGITTARIUS_DAEMON_SOCKET"
	cliBinEnvOverride  = "SAGITTARIUS_BIN"
)

// DefaultSocketPath returns the canonical Unix domain socket path for the
// current user's daemon, falling back to a short UID-scoped directory under
// os.TempDir() when the primary path would exceed UnixSocketPathLimit.
func DefaultSocketPath() (string, error) {
	if override := strings.TrimSpace(os.Getenv(socketEnvOverride)); override != "" {
		return filepath.Clean(override), nil
	}
	if runtime.GOOS == "linux" {
		if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" && filepath.IsAbs(xdg) {
			candidate := filepath.Join(xdg, "sagittarius", socketFileName)
			if len(candidate) < UnixSocketPathLimit {
				return candidate, nil
			}
		}
	}
	home, err := ensureGlobalHome()
	if err == nil && home != "" {
		candidate := filepath.Join(home, "run", socketFileName)
		if len(candidate) < UnixSocketPathLimit {
			return candidate, nil
		}
	}
	fallback := filepath.Join(os.TempDir(), fmt.Sprintf("sagittarius-%d", os.Geteuid()), socketFileName)
	if len(fallback) >= UnixSocketPathLimit {
		return "", fmt.Errorf("client: fallback socket path %q exceeds %d bytes", fallback, UnixSocketPathLimit)
	}
	return fallback, nil
}

// ResolveCLIBinary locates the `sagittarius` CLI executable used to spawn a
// background daemon when a non-CLI client (such as Sagittarius.app) connects
// with AutoSpawn enabled. Case-sensitive matching avoids mistaking the macOS
// GUI binary (`Sagittarius.app/Contents/MacOS/Sagittarius`) for the CLI.
func ResolveCLIBinary() string {
	if override := strings.TrimSpace(os.Getenv(cliBinEnvOverride)); override != "" && isExecutableFile(override) {
		return override
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		base := filepath.Base(exe)
		if base == "sagittarius" || base == "sagittarius.exe" {
			return exe
		}
		siblingName := "sagittarius"
		if runtime.GOOS == "windows" {
			siblingName = "sagittarius.exe"
		}
		sibling := filepath.Join(filepath.Dir(exe), siblingName)
		if isExecutableFile(sibling) {
			return sibling
		}
	}
	if p, err := exec.LookPath("sagittarius"); err == nil && p != "" {
		return p
	}
	candidates := []string{
		"/opt/homebrew/bin/sagittarius",
		"/usr/local/bin/sagittarius",
	}
	if home, err := resolveUserHome(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, sagittariusDirName, "bin", "sagittarius"))
	}
	for _, c := range candidates {
		if isExecutableFile(c) {
			return c
		}
	}
	return "sagittarius"
}

func resolveUserHome() (string, error) {
	if envHome := os.Getenv("SAGITTARIUS_HOME"); envHome != "" {
		return envHome, nil
	}
	return os.UserHomeDir()
}

func ensureGlobalHome() (string, error) {
	home, err := resolveUserHome()
	if err != nil {
		return "", fmt.Errorf("resolve home: %w", err)
	}
	dir := filepath.Join(home, sagittariusDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create sagittarius home %q: %w", dir, err)
	}
	return dir, nil
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}
