package config

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	// SagittariusDir is the directory name under the user's home (or
	// SAGITTARIUS_HOME) where global Sagittarius settings live.
	SagittariusDir = ".sagittarius"

	settingsFileName = "settings.json"

	// AgentsFileName is the user-authored standards document read into the
	// system prompt. The memory subsystem never touches it — not to read,
	// write, or delete.
	AgentsFileName = "AGENTS.md"

	// MemoryFileName is the Sagittarius-owned file /memory add and the
	// save_memory tool append to.
	MemoryFileName = "MEMORY.md"
)

// ResolveHome returns the effective home directory.
// SAGITTARIUS_HOME overrides os.UserHomeDir, matching the fork homedir() seam.
func ResolveHome() (string, error) {
	if envHome := os.Getenv("SAGITTARIUS_HOME"); envHome != "" {
		return envHome, nil
	}
	return os.UserHomeDir()
}

// ResolveSagittariusDir returns the active global Sagittarius directory in
// strict precedence order:
//  1. SAGITTARIUS_DIR environment variable (errors if explicitly invalid).
//  2. <ResolveHome()>/.sagittarius/home.json bootstrap pointer (falls back to
//     canonical on missing/corrupt files).
//  3. Canonical <ResolveHome()>/.sagittarius.
func ResolveSagittariusDir() (string, error) {
	home, homeErr := ResolveHome()
	return resolveSagittariusDirWith(home, homeErr, os.Getenv)
}

// ResolveSettingsPath returns the path to the user settings.json file.
func ResolveSettingsPath() (string, error) {
	dir, err := ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, settingsFileName), nil
}

// ResolveGlobalAgentsPath returns ~/.sagittarius/AGENTS.md, the global
// user-authored standards file. It is read into the system prompt; the memory
// subsystem never touches it.
func ResolveGlobalAgentsPath() (string, error) {
	dir, err := ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, AgentsFileName), nil
}

// ResolveGlobalMemoryPath returns ~/.sagittarius/MEMORY.md, the global
// write target for /memory add and save_memory.
func ResolveGlobalMemoryPath() (string, error) {
	dir, err := ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, MemoryFileName), nil
}

// ProjectMemoryPathFor returns <workDir>/<dirName>/MEMORY.md, defaulting
// dirName to SagittariusDir when blank.
func ProjectMemoryPathFor(workDir, dirName string) string {
	return filepath.Join(ProjectSagittariusDirFor(workDir, dirName), MemoryFileName)
}

// ProjectMemoryPath returns <workDir>/.sagittarius/MEMORY.md, the
// project-scope write target for /memory add --project and save_memory.
func ProjectMemoryPath(workDir string) string {
	return ProjectMemoryPathFor(workDir, SagittariusDir)
}

// ProjectSagittariusDirFor returns <workDir>/<dirName>, defaulting dirName to
// SagittariusDir when blank.
func ProjectSagittariusDirFor(workDir, dirName string) string {
	name := strings.TrimSpace(dirName)
	if name == "" {
		name = SagittariusDir
	}
	return filepath.Join(workDir, name)
}

// ProjectSagittariusDir returns <workDir>/.sagittarius.
func ProjectSagittariusDir(workDir string) string {
	return ProjectSagittariusDirFor(workDir, SagittariusDir)
}

// ResolveProjectSettingsPathFor returns <workDir>/<dirName>/settings.json,
// defaulting dirName to SagittariusDir when blank.
func ResolveProjectSettingsPathFor(workDir, dirName string) string {
	return filepath.Join(ProjectSagittariusDirFor(workDir, dirName), settingsFileName)
}

// ResolveProjectSettingsPath returns <workDir>/.sagittarius/settings.json, the
// per-project settings file merged over the global one for trusted workspaces.
func ResolveProjectSettingsPath(workDir string) string {
	return ResolveProjectSettingsPathFor(workDir, SagittariusDir)
}

// ResolveSystemSettingsPath returns the system-wide settings path.
// Override via SAGITTARIUS_SYSTEM_SETTINGS_PATH.
func ResolveSystemSettingsPath() string {
	if p := os.Getenv("SAGITTARIUS_SYSTEM_SETTINGS_PATH"); p != "" {
		return p
	}
	return "/etc/sagittarius/settings.json"
}

// ResolveSystemDefaultsPath returns the system defaults path.
// Override via SAGITTARIUS_SYSTEM_DEFAULTS_PATH.
func ResolveSystemDefaultsPath() string {
	if p := os.Getenv("SAGITTARIUS_SYSTEM_DEFAULTS_PATH"); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(ResolveSystemSettingsPath()), "system-defaults.json")
}
