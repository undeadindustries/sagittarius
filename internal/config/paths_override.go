package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

const (
	// HomePointerFileName is the bootstrap pointer file stored inside the
	// canonical <home>/.sagittarius directory so CLI, daemon, and desktop
	// clients discover a relocated global directory before reading settings.json.
	HomePointerFileName = "home.json"

	// GlobalDirEnvOverride is the environment variable that overrides both
	// home.json and the default <home>/.sagittarius global directory.
	GlobalDirEnvOverride = "SAGITTARIUS_DIR"

	// GlobalDirSettingKey is the global-only dotted settings key for overriding
	// ~/.sagittarius with a custom global directory.
	GlobalDirSettingKey = "paths.globalDir"

	// ProjectDirSettingKey is the dotted settings key for overriding the
	// per-project .sagittarius directory name (either globally or per workspace).
	ProjectDirSettingKey = "paths.projectDir"

	// HomePointerVersion is the current schema version written to home.json.
	HomePointerVersion = 1

	pathsSectionKey      = "paths"
	maxHomePointerBytes  = 64 * 1024
	maxProjectDirNameLen = 64
	sshWorkspacePrefix   = "ssh://"
)

// HomePointer is the minimal bootstrap file stored at
// <canonicalHome>/.sagittarius/home.json so CLI, daemon, and desktop
// clients resolve a user-configured global directory override before
// reading settings.json. Must stay byte-for-byte compatible with
// pkg/client.HomePointer.
type HomePointer struct {
	Version        int      `json:"version"`
	GlobalDir      string   `json:"globalDir"`
	ManagedEntries []string `json:"managedEntries,omitempty"`
}

// PathsConfig models the top-level "paths" object in global settings.json.
// Project settings files are never allowed to supply or override this section.
type PathsConfig struct {
	GlobalDir            string            `json:"globalDir,omitempty"`
	ProjectDir           string            `json:"projectDir,omitempty"`
	ProjectDirOverrides  map[string]string `json:"projectDirOverrides,omitempty"`
	RunAsUserByWorkspace map[string]string `json:"runAsUserByWorkspace,omitempty"`
}

// CanonicalSagittariusDir returns the default global Sagittarius directory
// (<ResolveHome()>/.sagittarius). This directory always anchors home.json even
// when the active global directory has been redirected elsewhere.
func CanonicalSagittariusDir() (string, error) {
	home, err := ResolveHome()
	if err != nil {
		return "", fmt.Errorf("resolve canonical sagittarius dir: %w", err)
	}
	if home == "" {
		return "", errors.New("resolve canonical sagittarius dir: empty user home directory")
	}
	return filepath.Join(home, SagittariusDir), nil
}

// HomePointerPath returns the canonical path to the bootstrap pointer file
// (<CanonicalSagittariusDir()>/home.json).
func HomePointerPath() (string, error) {
	canonical, err := CanonicalSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(canonical, HomePointerFileName), nil
}

// FormatGlobalDirDisplay formats an absolute global directory path for UI
// display, abbreviating paths under ResolveHome() with a leading "~/" (for
// example "/Users/rob/.agent" -> "~/.agent").
func FormatGlobalDirDisplay(dir string) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return "~/" + SagittariusDir
	}
	cleanDir := filepath.Clean(trimmed)
	home, err := ResolveHome()
	if err != nil || strings.TrimSpace(home) == "" {
		return cleanDir
	}
	cleanHome := filepath.Clean(home)
	if cleanDir == cleanHome {
		return "~"
	}
	rel, relErr := filepath.Rel(cleanHome, cleanDir)
	if relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "~/" + filepath.ToSlash(rel)
	}
	// Handle symlinked home directories (e.g. macOS /var vs /private/var).
	if resolvedHome, errH := filepath.EvalSymlinks(cleanHome); errH == nil {
		if resolvedDir, errD := resolveExistingAncestor(cleanDir); errD == nil {
			if resolvedDir == resolvedHome {
				return "~"
			}
			if rel2, errR := filepath.Rel(resolvedHome, resolvedDir); errR == nil && rel2 != "." && rel2 != ".." && !strings.HasPrefix(rel2, ".."+string(filepath.Separator)) {
				return "~/" + filepath.ToSlash(rel2)
			}
		}
	}
	return cleanDir
}

// ValidateGlobalDirOverride validates and normalizes a user-configured global
// directory override. An empty (or whitespace-only) string returns ("", nil),
// meaning reset to the canonical ~/.sagittarius default.
//
// It expands a leading "~/" (and "~\" on Windows) against ResolveHome() and
// rejects bare "~", relative paths, control characters, filesystem roots, and
// ResolveHome() itself so a misconfiguration can never treat $HOME as a
// Sagittarius data folder.
func ValidateGlobalDirOverride(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	home, homeErr := ResolveHome()
	if isTildeSubdir(trimmed) && homeErr != nil {
		return "", fmt.Errorf("expand %q: resolve user home: %w", raw, homeErr)
	}
	clean, err := expandGlobalDir(trimmed, home)
	if err != nil {
		return "", err
	}
	if filepath.Dir(clean) == clean {
		return "", fmt.Errorf("global directory path %q cannot be a filesystem root", raw)
	}
	if homeErr == nil && strings.TrimSpace(home) != "" && sameDirPath(clean, home) {
		return "", fmt.Errorf("global directory path %q cannot be the user home directory itself", raw)
	}
	return clean, nil
}

// ValidateProjectDirName validates a single per-project Sagittarius directory
// name (for example ".agent"). An empty (or whitespace-only) string returns
// ("", nil), meaning reset to the default (".sagittarius").
//
// It enforces a single clean path segment safe across POSIX and Windows:
// rejecting path separators, ".", "..", ".git" (case-insensitive), ":", trailing
// dots or whitespace, NUL/control characters, Windows reserved device names
// (including dotted forms like "CON.foo"), and names longer than 64 bytes.
func ValidateProjectDirName(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	if strings.TrimRightFunc(raw, unicode.IsSpace) != raw {
		return "", fmt.Errorf("project directory name %q must not have trailing whitespace", raw)
	}
	name := strings.TrimSpace(raw)
	if len(name) > maxProjectDirNameLen {
		return "", fmt.Errorf("project directory name %q exceeds maximum length of %d bytes", raw, maxProjectDirNameLen)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("project directory name %q contains invalid control characters", raw)
		}
	}
	if strings.ContainsAny(name, `/\:`) {
		return "", fmt.Errorf("project directory name %q must be a single directory name without '/', '\\', or ':'", raw)
	}
	if name == "." || name == ".." {
		return "", fmt.Errorf("project directory name %q is not allowed", raw)
	}
	if strings.HasSuffix(name, ".") {
		return "", fmt.Errorf("project directory name %q must not end with '.'", raw)
	}
	if strings.EqualFold(name, ".git") {
		return "", fmt.Errorf("project directory name %q is reserved", raw)
	}
	if isWindowsReservedDeviceName(name) {
		return "", fmt.Errorf("project directory name %q uses a reserved Windows device name", raw)
	}
	if filepath.Base(name) != name {
		return "", fmt.Errorf("project directory name %q must be a single directory segment", raw)
	}
	return name, nil
}

func isWindowsReservedDeviceName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func resolveSagittariusDirWith(home string, homeErr error, getenv func(string) string) (string, error) {
	if getenv != nil {
		if env := strings.TrimSpace(getenv(GlobalDirEnvOverride)); env != "" {
			if isTildeSubdir(env) && homeErr != nil {
				return "", fmt.Errorf("expand %s %q: resolve user home: %w", GlobalDirEnvOverride, env, homeErr)
			}
			resolved, err := expandGlobalDir(env, home)
			if err != nil {
				return "", fmt.Errorf("invalid %s: %w", GlobalDirEnvOverride, err)
			}
			return resolved, nil
		}
	}
	if homeErr != nil {
		return "", fmt.Errorf("resolve global home dir: %w", homeErr)
	}
	if home == "" {
		return "", errors.New("empty user home directory")
	}
	canonical := filepath.Join(home, SagittariusDir)
	if target, ok := readHomePointerTarget(filepath.Join(canonical, HomePointerFileName), home); ok {
		return target, nil
	}
	return canonical, nil
}

func readHomePointer(pointerPath string) (*HomePointer, bool) {
	raw, ok := readBoundedRegularFile(pointerPath, maxHomePointerBytes)
	if !ok {
		return nil, false
	}
	var ptr HomePointer
	if err := json.Unmarshal(raw, &ptr); err != nil {
		return nil, false
	}
	return &ptr, true
}

func readHomePointerTarget(pointerPath, userHome string) (string, bool) {
	ptr, ok := readHomePointer(pointerPath)
	if !ok {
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

func readBoundedRegularFile(filePath string, maxBytes int64) ([]byte, bool) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, false
	}
	defer func() {
		// Read-only handle; close errors do not invalidate already-read bytes.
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
// and enforces an absolute, control-character-free directory path. Mirrors
// pkg/client.expandGlobalDir byte-for-byte.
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

// sameDirPath reports whether a and b refer to the same directory path,
// resolving symlinks through existing ancestors so symlinked roots (such as
// macOS /var -> /private/var) compare equal even when the leaf does not exist.
func sameDirPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == cb {
		return true
	}
	ai, errA := os.Stat(ca)
	bi, errB := os.Stat(cb)
	if errA == nil && errB == nil && os.SameFile(ai, bi) {
		return true
	}
	ra, errRA := resolveExistingAncestor(ca)
	rb, errRB := resolveExistingAncestor(cb)
	return errRA == nil && errRB == nil && ra == rb
}

// resolveExistingAncestor walks upward from p until it finds an existing path
// component, runs filepath.EvalSymlinks on that component, and re-attaches the
// remaining non-existent suffix.
func resolveExistingAncestor(p string) (string, error) {
	clean := filepath.Clean(p)
	var suffix []string
	cur := clean
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, err
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

// canonicalWorkspaceKey normalizes a workspace key for ProjectDirOverrides
// lookups: remote "ssh://<host>/<root>" keys clean their POSIX root, and local
// keys use filepath.Clean.
func canonicalWorkspaceKey(wsKey string) string {
	trimmed := strings.TrimSpace(wsKey)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, sshWorkspacePrefix) {
		rest := strings.TrimPrefix(trimmed, sshWorkspacePrefix)
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 {
			return trimmed
		}
		hostID := rest[:slash]
		root := path.Clean("/" + strings.TrimPrefix(rest[slash:], "/"))
		return sshWorkspacePrefix + hostID + root
	}
	return filepath.Clean(trimmed)
}

func workspaceKeyForHost(workDir, hostID string) string {
	workDir = strings.TrimSpace(workDir)
	hostID = strings.TrimSpace(hostID)
	if workDir == "" {
		return ""
	}
	if hostID != "" {
		return sshWorkspacePrefix + hostID + path.Clean("/"+strings.TrimPrefix(workDir, "/"))
	}
	return filepath.Clean(workDir)
}

func workspaceKeysMatch(storedKey, queryKey string) bool {
	if storedKey == queryKey {
		return true
	}
	cStored := canonicalWorkspaceKey(storedKey)
	cQuery := canonicalWorkspaceKey(queryKey)
	if cStored != "" && cStored == cQuery {
		return true
	}
	if strings.HasPrefix(cStored, sshWorkspacePrefix) || strings.HasPrefix(cQuery, sshWorkspacePrefix) {
		return false
	}
	if filepath.IsAbs(cStored) && filepath.IsAbs(cQuery) {
		return sameDirPath(cStored, cQuery)
	}
	return false
}

// GetPaths decodes the top-level "paths" section from s.Raw. It always returns
// a non-nil *PathsConfig (with a cloned ProjectDirOverrides map) so callers can
// read fields safely without nil checks or aliasing internal state.
func (s *Settings) GetPaths() *PathsConfig {
	out := &PathsConfig{}
	if s == nil || len(s.Raw) == 0 {
		return out
	}
	raw, ok := s.Raw[pathsSectionKey]
	if !ok || len(raw) == 0 {
		return out
	}
	var cfg PathsConfig
	// Malformed user JSON falls back to empty defaults so startup never fails.
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return out
	}
	out.GlobalDir = strings.TrimSpace(cfg.GlobalDir)
	out.ProjectDir = strings.TrimSpace(cfg.ProjectDir)
	if len(cfg.ProjectDirOverrides) > 0 {
		out.ProjectDirOverrides = make(map[string]string, len(cfg.ProjectDirOverrides))
		for k, v := range cfg.ProjectDirOverrides {
			if tk, tv := strings.TrimSpace(k), strings.TrimSpace(v); tk != "" && tv != "" {
				out.ProjectDirOverrides[tk] = tv
			}
		}
		if len(out.ProjectDirOverrides) == 0 {
			out.ProjectDirOverrides = nil
		}
	}
	if len(cfg.RunAsUserByWorkspace) > 0 {
		out.RunAsUserByWorkspace = make(map[string]string, len(cfg.RunAsUserByWorkspace))
		for k, v := range cfg.RunAsUserByWorkspace {
			if tk, tv := strings.TrimSpace(k), strings.TrimSpace(v); tk != "" && tv != "" {
				out.RunAsUserByWorkspace[tk] = tv
			}
		}
		if len(out.RunAsUserByWorkspace) == 0 {
			out.RunAsUserByWorkspace = nil
		}
	}
	return out
}

// SetGlobalDir validates and stores raw under paths.globalDir in s.Raw.
// Passing an empty string clears paths.globalDir.
func (s *Settings) SetGlobalDir(raw string) error {
	clean, err := ValidateGlobalDirOverride(raw)
	if err != nil {
		return err
	}
	if clean == "" {
		return s.ClearGlobalDir()
	}
	encoded, err := json.Marshal(clean)
	if err != nil {
		return fmt.Errorf("encode %s: %w", GlobalDirSettingKey, err)
	}
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		m["globalDir"] = encoded
		return nil
	})
}

// ClearGlobalDir removes paths.globalDir from s.Raw, pruning the "paths"
// object when no other path overrides remain.
func (s *Settings) ClearGlobalDir() error {
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		delete(m, "globalDir")
		return nil
	})
}

// SetProjectDir validates and stores raw under paths.projectDir in s.Raw.
// Passing an empty string clears paths.projectDir.
func (s *Settings) SetProjectDir(raw string) error {
	clean, err := ValidateProjectDirName(raw)
	if err != nil {
		return err
	}
	if clean == "" {
		return s.ClearProjectDir()
	}
	encoded, err := json.Marshal(clean)
	if err != nil {
		return fmt.Errorf("encode %s: %w", ProjectDirSettingKey, err)
	}
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		m["projectDir"] = encoded
		return nil
	})
}

// ClearProjectDir removes paths.projectDir from s.Raw, pruning the "paths"
// object when no other path overrides remain.
func (s *Settings) ClearProjectDir() error {
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		delete(m, "projectDir")
		return nil
	})
}

// ProjectDirOverride returns the per-workspace project directory override for
// wsKey from paths.projectDirOverrides, matching exact, filepath.Clean, and
// symlink-resolved local spellings. Invalid hand-edited values are ignored.
func (s *Settings) ProjectDirOverride(wsKey string) (string, bool) {
	if s == nil || strings.TrimSpace(wsKey) == "" {
		return "", false
	}
	overrides := s.GetPaths().ProjectDirOverrides
	if len(overrides) == 0 {
		return "", false
	}
	if v, ok := overrides[wsKey]; ok {
		if clean, err := ValidateProjectDirName(v); err == nil && clean != "" {
			return clean, true
		}
	}
	canon := canonicalWorkspaceKey(wsKey)
	if canon != "" && canon != wsKey {
		if v, ok := overrides[canon]; ok {
			if clean, err := ValidateProjectDirName(v); err == nil && clean != "" {
				return clean, true
			}
		}
	}
	for k, v := range overrides {
		if workspaceKeysMatch(k, wsKey) {
			if clean, err := ValidateProjectDirName(v); err == nil && clean != "" {
				return clean, true
			}
		}
	}
	return "", false
}

// SetProjectDirOverride validates dirName and stores a per-workspace override
// under paths.projectDirOverrides[wsKey]. Passing an empty dirName clears the
// override for wsKey.
func (s *Settings) SetProjectDirOverride(wsKey, dirName string) error {
	canonKey := canonicalWorkspaceKey(wsKey)
	if canonKey == "" {
		return errors.New("set project dir override: workspace key is required")
	}
	cleanDir, err := ValidateProjectDirName(dirName)
	if err != nil {
		return err
	}
	if cleanDir == "" {
		return s.ClearProjectDirOverride(wsKey)
	}
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		overrides := make(map[string]string)
		if raw, ok := m["projectDirOverrides"]; ok && len(raw) > 0 {
			if err := json.Unmarshal(raw, &overrides); err != nil {
				return fmt.Errorf("parse paths.projectDirOverrides: %w", err)
			}
		}
		for existing := range overrides {
			if existing != canonKey && workspaceKeysMatch(existing, canonKey) {
				delete(overrides, existing)
			}
		}
		overrides[canonKey] = cleanDir
		encoded, err := json.Marshal(overrides)
		if err != nil {
			return fmt.Errorf("encode paths.projectDirOverrides: %w", err)
		}
		m["projectDirOverrides"] = encoded
		return nil
	})
}

// ClearProjectDirOverride removes any per-workspace override matching wsKey
// from paths.projectDirOverrides, pruning empty maps and sections.
func (s *Settings) ClearProjectDirOverride(wsKey string) error {
	canonKey := canonicalWorkspaceKey(wsKey)
	if canonKey == "" {
		return nil
	}
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		raw, ok := m["projectDirOverrides"]
		if !ok || len(raw) == 0 {
			return nil
		}
		overrides := make(map[string]string)
		if err := json.Unmarshal(raw, &overrides); err != nil {
			return fmt.Errorf("parse paths.projectDirOverrides: %w", err)
		}
		for existing := range overrides {
			if workspaceKeysMatch(existing, canonKey) {
				delete(overrides, existing)
			}
		}
		if len(overrides) == 0 {
			delete(m, "projectDirOverrides")
			return nil
		}
		encoded, err := json.Marshal(overrides)
		if err != nil {
			return fmt.Errorf("encode paths.projectDirOverrides: %w", err)
		}
		m["projectDirOverrides"] = encoded
		return nil
	})
}

// ResolveProjectDirName returns the effective project directory name for wsKey
// in strict precedence order:
//  1. global paths.projectDirOverrides[wsKey] (matching raw, cleaned, and
//     symlink-resolved local keys).
//  2. global paths.projectDir.
//  3. SagittariusDir (".sagittarius").
func ResolveProjectDirName(global *Settings, wsKey string) string {
	if global != nil {
		if strings.TrimSpace(wsKey) != "" {
			if ov, ok := global.ProjectDirOverride(wsKey); ok && ov != "" {
				return ov
			}
		}
		if pd := global.GetPaths().ProjectDir; pd != "" {
			if clean, err := ValidateProjectDirName(pd); err == nil && clean != "" {
				return clean
			}
		}
	}
	return SagittariusDir
}

// ValidateRunAsUser validates a target POSIX username for per-workspace
// `sudo -u <user>` elevation. An empty string is valid and clears the override.
// Only standard POSIX login names (`^[a-z_][a-z0-9_-]{0,31}$`) are accepted so
// flags, whitespace, colons, or shell metacharacters can never reach sudo.
func ValidateRunAsUser(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", nil
	}
	if len(u) > 32 {
		return "", fmt.Errorf("invalid runAsUser %q: exceeds 32 characters", raw)
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLower && c != '_' {
				return "", fmt.Errorf("invalid runAsUser %q: must start with a lowercase letter or '_'", raw)
			}
			continue
		}
		if !isLower && !isDigit && c != '_' && c != '-' {
			return "", fmt.Errorf("invalid runAsUser %q: allowed characters are lowercase letters, digits, '_', and '-'", raw)
		}
	}
	return u, nil
}

// RunAsUserForWorkspace returns the configured sudo -u target user for wsKey
// from global paths.runAsUserByWorkspace, matching exact, cleaned, and
// symlink-resolved workspace keys. Invalid hand-edited values are ignored.
func (s *Settings) RunAsUserForWorkspace(wsKey string) string {
	if s == nil || strings.TrimSpace(wsKey) == "" {
		return ""
	}
	overrides := s.GetPaths().RunAsUserByWorkspace
	if len(overrides) == 0 {
		return ""
	}
	if v, ok := overrides[wsKey]; ok {
		if clean, err := ValidateRunAsUser(v); err == nil && clean != "" {
			return clean
		}
	}
	canon := canonicalWorkspaceKey(wsKey)
	if canon != "" && canon != wsKey {
		if v, ok := overrides[canon]; ok {
			if clean, err := ValidateRunAsUser(v); err == nil && clean != "" {
				return clean
			}
		}
	}
	for k, v := range overrides {
		if workspaceKeysMatch(k, wsKey) {
			if clean, err := ValidateRunAsUser(v); err == nil && clean != "" {
				return clean
			}
		}
	}
	return ""
}

// ResolveRunAsUser returns the effective global-only sudo -u user for wsKey,
// or "" when workspace elevation is not enabled.
func ResolveRunAsUser(global *Settings, wsKey string) string {
	if global == nil {
		return ""
	}
	return global.RunAsUserForWorkspace(wsKey)
}

// SetRunAsUserForWorkspace validates user and stores it under global
// paths.runAsUserByWorkspace[wsKey]. Passing an empty string clears it.
func (s *Settings) SetRunAsUserForWorkspace(wsKey, user string) error {
	canonKey := canonicalWorkspaceKey(wsKey)
	if canonKey == "" {
		return errors.New("set runAsUser: workspace key is required")
	}
	cleanUser, err := ValidateRunAsUser(user)
	if err != nil {
		return err
	}
	if cleanUser == "" {
		return s.ClearRunAsUserForWorkspace(wsKey)
	}
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		overrides := make(map[string]string)
		if raw, ok := m["runAsUserByWorkspace"]; ok && len(raw) > 0 {
			if err := json.Unmarshal(raw, &overrides); err != nil {
				return fmt.Errorf("parse paths.runAsUserByWorkspace: %w", err)
			}
		}
		for existing := range overrides {
			if existing != canonKey && workspaceKeysMatch(existing, canonKey) {
				delete(overrides, existing)
			}
		}
		overrides[canonKey] = cleanUser
		encoded, err := json.Marshal(overrides)
		if err != nil {
			return fmt.Errorf("encode paths.runAsUserByWorkspace: %w", err)
		}
		m["runAsUserByWorkspace"] = encoded
		return nil
	})
}

// ClearRunAsUserForWorkspace removes any per-workspace sudo -u user matching
// wsKey from paths.runAsUserByWorkspace, pruning empty maps and sections.
func (s *Settings) ClearRunAsUserForWorkspace(wsKey string) error {
	canonKey := canonicalWorkspaceKey(wsKey)
	if canonKey == "" {
		return nil
	}
	return s.mutatePathsSection(func(m map[string]json.RawMessage) error {
		raw, ok := m["runAsUserByWorkspace"]
		if !ok || len(raw) == 0 {
			return nil
		}
		overrides := make(map[string]string)
		if err := json.Unmarshal(raw, &overrides); err != nil {
			return fmt.Errorf("parse paths.runAsUserByWorkspace: %w", err)
		}
		for existing := range overrides {
			if workspaceKeysMatch(existing, canonKey) {
				delete(overrides, existing)
			}
		}
		if len(overrides) == 0 {
			delete(m, "runAsUserByWorkspace")
			return nil
		}
		encoded, err := json.Marshal(overrides)
		if err != nil {
			return fmt.Errorf("encode paths.runAsUserByWorkspace: %w", err)
		}
		m["runAsUserByWorkspace"] = encoded
		return nil
	})
}

func (s *Settings) mutatePathsSection(fn func(m map[string]json.RawMessage) error) error {
	if s == nil {
		return errors.New("mutate paths section: nil settings")
	}
	if s.Raw == nil {
		s.Raw = make(map[string]json.RawMessage)
	}
	pathsObj := make(map[string]json.RawMessage)
	if raw, ok := s.Raw[pathsSectionKey]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &pathsObj); err != nil {
			return fmt.Errorf("parse paths section: %w", err)
		}
	}
	if err := fn(pathsObj); err != nil {
		return err
	}
	if len(pathsObj) == 0 {
		delete(s.Raw, pathsSectionKey)
		return nil
	}
	encoded, err := json.Marshal(pathsObj)
	if err != nil {
		return fmt.Errorf("encode paths section: %w", err)
	}
	s.Raw[pathsSectionKey] = encoded
	return nil
}
