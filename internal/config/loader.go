package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ProjectFS abstracts filesystem reads and atomic writes for a project's
// .sagittarius/settings.json so remote workspaces can read and persist project
// settings through tools.Host without importing internal/tools.
type ProjectFS interface {
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm fs.FileMode) error
	MkdirAll(path string, perm fs.FileMode) error
	Remove(path string) error
	Rename(oldPath, newPath string) error
}

type osProjectFS struct{}

func (osProjectFS) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }
func (osProjectFS) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return os.WriteFile(path, data, perm)
}
func (osProjectFS) MkdirAll(path string, perm fs.FileMode) error { return os.MkdirAll(path, perm) }
func (osProjectFS) Remove(path string) error                     { return os.Remove(path) }
func (osProjectFS) Rename(oldPath, newPath string) error         { return os.Rename(oldPath, newPath) }
func (osProjectFS) ReadDir(path string) ([]fs.DirEntry, error)   { return os.ReadDir(path) }
func (osProjectFS) Stat(path string) (fs.FileInfo, error)        { return os.Stat(path) }

// Loader reads and writes settings.json with fork-compatible paths and behavior.
type Loader struct {
	path     string
	notifier *ReloadNotifier
}

// LoaderOption configures a Loader.
type LoaderOption func(*Loader)

// WithSettingsPath overrides the settings file path (for tests).
func WithSettingsPath(path string) LoaderOption {
	return func(l *Loader) {
		l.path = path
	}
}

// WithReloadNotifier attaches a reload notifier invoked after successful Load/Reload.
func WithReloadNotifier(n *ReloadNotifier) LoaderOption {
	return func(l *Loader) {
		l.notifier = n
	}
}

// NewLoader constructs a Loader using ResolveSettingsPath unless overridden.
func NewLoader(opts ...LoaderOption) (*Loader, error) {
	l := &Loader{}
	for _, opt := range opts {
		opt(l)
	}
	if l.path == "" {
		path, err := ResolveSettingsPath()
		if err != nil {
			return nil, fmt.Errorf("resolve settings path: %w", err)
		}
		l.path = path
	}
	return l, nil
}

// Path returns the settings file path this loader uses.
func (l *Loader) Path() string {
	return l.path
}

// Load reads settings.json, strips secrets, applies legacy migration stubs, and
// returns typed settings. ErrSecretsInSettings is returned (via errors.Join) when
// secrets were stripped from the file.
func (l *Loader) Load() (*Settings, error) {
	raw, err := os.ReadFile(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			s := &Settings{Raw: map[string]json.RawMessage{}}
			migration := MigrateLegacyLocalSettings(s)
			if migration.Migrated {
				if saveErr := l.saveDocument(s); saveErr != nil {
					return s, saveErr
				}
			}
			return s, nil
		}
		return nil, fmt.Errorf("read settings %q: %w", l.path, err)
	}

	cleaned, stripped, err := StripSecretsFromDocument(raw)
	if err != nil {
		return nil, err
	}

	s, err := decodeSettingsDocument(cleaned)
	if err != nil {
		return nil, err
	}

	migratedLocal := MigrateLegacyLocalSettings(s).Migrated
	migratedBuiltins := MigrateLegacyBuiltins(s)
	migratedAnthropic := MigrateAnthropicPreset(s)
	if migratedLocal || migratedBuiltins || migratedAnthropic {
		if err := l.saveDocument(s); err != nil {
			return s, fmt.Errorf("persist legacy migration: %w", err)
		}
	}

	if l.notifier != nil {
		l.notifier.Notify()
	}

	if len(stripped) > 0 {
		return s, fmt.Errorf("%w: stripped %v", ErrSecretsInSettings, stripped)
	}
	return s, nil
}

// Save writes settings to disk, rejecting documents that still contain secrets.
func (l *Loader) Save(s *Settings) error {
	if s == nil {
		return errors.New("save settings: nil settings")
	}
	out, err := encodeSettingsDocument(s)
	if err != nil {
		return err
	}
	found, err := FindSecretFields(out)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return fmt.Errorf("%w: %v", ErrSecretsInSettings, found)
	}
	return l.writeFile(out)
}

// Reload re-reads settings from disk and notifies subscribers.
func (l *Loader) Reload() (*Settings, error) {
	return l.Load()
}

// LoadProjectSettings reads <workDir>/.sagittarius/settings.json when present.
// It returns (nil, nil) when the file does not exist. Secrets are stripped (and
// ignored) so a project file cannot leak credentials into the global document.
// mergeSettings decides which sections reach the effective view; provider
// connection fields (baseUrl, wireFormat) and custom provider definitions are
// never taken from the project tier.
func LoadProjectSettings(workDir string) (*Settings, error) {
	return LoadProjectSettingsWithFS(workDir, nil)
}

// LoadProjectSettingsWithFS reads <workDir>/.sagittarius/settings.json through
// pfs (or the local OS when nil).
func LoadProjectSettingsWithFS(workDir string, pfs ProjectFS) (*Settings, error) {
	return LoadProjectSettingsWithFSAndDir(workDir, SagittariusDir, pfs)
}

// LoadProjectSettingsWithFSAndDir reads <workDir>/<dirName>/settings.json
// through pfs (or the local OS when nil). A blank dirName defaults to
// SagittariusDir.
func LoadProjectSettingsWithFSAndDir(workDir, dirName string, pfs ProjectFS) (*Settings, error) {
	if pfs == nil {
		pfs = osProjectFS{}
	}
	path := ResolveProjectSettingsPathFor(workDir, dirName)
	raw, err := pfs.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read project settings %q: %w", path, err)
	}
	cleaned, _, err := StripSecretsFromDocument(raw)
	if err != nil {
		return nil, err
	}
	return decodeSettingsDocument(cleaned)
}

// SaveProjectSettingsWithFS atomically persists s to
// <workDir>/.sagittarius/settings.json through pfs (or the local OS when nil).
func SaveProjectSettingsWithFS(workDir string, pfs ProjectFS, s *Settings) error {
	return SaveProjectSettingsWithFSAndDir(workDir, SagittariusDir, pfs, s)
}

// SaveProjectSettingsWithFSAndDir atomically persists s to
// <workDir>/<dirName>/settings.json through pfs (or the local OS when nil). A
// blank dirName defaults to SagittariusDir.
func SaveProjectSettingsWithFSAndDir(workDir, dirName string, pfs ProjectFS, s *Settings) error {
	return writeProjectSettingsAtomicWithFSAndDir(workDir, dirName, s, pfs)
}

func (l *Loader) saveDocument(s *Settings) error {
	out, err := encodeSettingsDocument(s)
	if err != nil {
		return err
	}
	return l.writeFile(out)
}

func (l *Loader) writeFile(data []byte) error {
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create settings dir %q: %w", dir, err)
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write temp settings %q: %w", tmp, err)
	}
	if err := os.Rename(tmp, l.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename settings file: %w", err)
	}
	return nil
}
