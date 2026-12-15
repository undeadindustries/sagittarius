package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// HomePointerFileName is the bootstrap pointer file stored inside the
	// canonical <home>/.sagittarius directory so CLI, daemon, and desktop
	// clients discover a relocated global directory before reading settings.json.
	HomePointerFileName = "home.json"

	// GlobalDirEnvOverride is the environment variable that overrides both
	// home.json and the default <home>/.sagittarius global directory.
	GlobalDirEnvOverride = "SAGITTARIUS_DIR"

	// maxHomePointerBytes caps home.json reads during process startup so a
	// corrupt or hostile file cannot exhaust memory.
	maxHomePointerBytes = 64 * 1024
)

// HomePointer is the minimal bootstrap file stored at
// <canonicalHome>/.sagittarius/home.json so CLI, daemon, and desktop
// clients resolve a user-configured global directory override before
// reading settings.json.
type HomePointer struct {
	Version            int      `json:"version"`
	GlobalDir          string   `json:"globalDir"`
	ManagedEntries     []string `json:"managedEntries,omitempty"`
	PreexistingEntries []string `json:"preexistingEntries,omitempty"`
}

// CanonicalGlobalHomeDir returns the default global Sagittarius directory
// (<userHome>/.sagittarius), honoring SAGITTARIUS_HOME. This directory always
// anchors the home.json bootstrap pointer even when the active global
// directory has been redirected elsewhere.
func CanonicalGlobalHomeDir() (string, error) {
	home, err := resolveUserHome()
	if err != nil {
		return "", fmt.Errorf("client: resolve canonical global home dir: %w", err)
	}
	return filepath.Join(home, sagittariusDirName), nil
}

// HomePointerPath returns the canonical path to the bootstrap pointer file
// (<canonicalGlobalHomeDir>/home.json).
func HomePointerPath() (string, error) {
	canonical, err := CanonicalGlobalHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(canonical, HomePointerFileName), nil
}

// ResolveGlobalHomeDir resolves the active global Sagittarius directory in
// strict precedence order:
//  1. SAGITTARIUS_DIR environment variable (returns an error if set to an
//     invalid, relative, or bare "~" path).
//  2. <canonical>/.sagittarius/home.json bootstrap pointer (falls back to the
//     canonical directory if missing, unreadable, or corrupt).
//  3. <canonical>/.sagittarius.
func ResolveGlobalHomeDir() (string, error) {
	home, homeErr := resolveUserHome()
	return resolveGlobalHomeDirWith(home, homeErr, os.Getenv)
}

func resolveGlobalHomeDirWith(home string, homeErr error, getenv func(string) string) (string, error) {
	if getenv != nil {
		if env := strings.TrimSpace(getenv(GlobalDirEnvOverride)); env != "" {
			if isTildeSubdir(env) && homeErr != nil {
				return "", fmt.Errorf("client: expand %s %q: resolve user home: %w", GlobalDirEnvOverride, env, homeErr)
			}
			resolved, err := expandGlobalDir(env, home)
			if err != nil {
				return "", fmt.Errorf("client: invalid %s: %w", GlobalDirEnvOverride, err)
			}
			return resolved, nil
		}
	}
	if homeErr != nil {
		return "", fmt.Errorf("client: resolve global home dir: %w", homeErr)
	}
	if home == "" {
		return "", errors.New("client: empty user home directory")
	}
	canonical := filepath.Join(home, sagittariusDirName)
	if target, ok := readHomePointerTarget(filepath.Join(canonical, HomePointerFileName), home); ok {
		return target, nil
	}
	return canonical, nil
}

// readHomePointerTarget reads and validates a home.json pointer file. Any
// missing, oversized, unreadable, or malformed pointer returns ok=false so
// callers fall back safely to the canonical directory.
func readHomePointerTarget(pointerPath, userHome string) (string, bool) {
	raw, ok := readBoundedRegularFile(pointerPath, maxHomePointerBytes)
	if !ok {
		return "", false
	}
	var ptr HomePointer
	if err := json.Unmarshal(raw, &ptr); err != nil {
		return "", false
	}
	if strings.TrimSpace(ptr.GlobalDir) == "" {
		return "", false
	}
	resolved, err := expandGlobalDir(ptr.GlobalDir, userHome)
	if err != nil {
		return "", false
	}
	return resolved, true
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() {
		// Read-only file handle; close errors do not affect parsed bytes.
		_ = f.Close()
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, false
	}
	return data, true
}

func isTildeSubdir(raw string) bool {
	return strings.HasPrefix(raw, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(raw, `~\`))
}

// expandGlobalDir expands a leading "~/" (or "~\" on Windows) against userHome
// and enforces an absolute, control-character-free directory path.
func expandGlobalDir(raw, userHome string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", errors.New("global directory path is empty")
	}
	if strings.ContainsAny(v, "\x00\r\n") {
		return "", fmt.Errorf("global directory path %q contains invalid control characters", v)
	}
	if v == "~" {
		return "", fmt.Errorf("global directory path %q must be an absolute path or ~/subdir", v)
	}
	if isTildeSubdir(v) {
		rest := strings.TrimSpace(v[2:])
		if rest == "" {
			return "", fmt.Errorf("global directory path %q must name a subdirectory under ~", v)
		}
		if userHome == "" {
			return "", fmt.Errorf("cannot expand %q without a user home directory", v)
		}
		v = filepath.Join(userHome, filepath.FromSlash(rest))
	}
	if !filepath.IsAbs(v) {
		return "", fmt.Errorf("global directory path %q must be absolute", raw)
	}
	return filepath.Clean(v), nil
}
