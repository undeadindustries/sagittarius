package storage

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// SSHWorkspaceScheme prefixes canonical workspace keys for SSH-backed remote
// projects ("ssh://<host-id>/<posix-abs-root>"). Local workspaces use their
// plain OS path so existing slugs, ownership markers, and session files stay
// byte-for-byte compatible.
const SSHWorkspaceScheme = "ssh://"

var hostIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Workspace uniquely identifies a local or remote project directory.
// When HostID is empty, Root is a local filesystem path; when HostID is set,
// Root is an absolute POSIX path on that remote host.
type Workspace struct {
	HostID string
	Root   string
}

// ValidateHostID checks that id is a safe remote host profile identifier usable
// in workspace URIs, filesystem slugs, and settings map keys.
func ValidateHostID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("remote host id is required")
	}
	if strings.Contains(id, "..") || !hostIDPattern.MatchString(id) {
		return fmt.Errorf("invalid remote host id %q (allowed: letters, digits, '.', '_', '-')", id)
	}
	return nil
}

// NewRemoteWorkspace constructs and validates an SSH-backed Workspace.
func NewRemoteWorkspace(hostID, remoteRoot string) (Workspace, error) {
	hostID = strings.TrimSpace(hostID)
	if err := ValidateHostID(hostID); err != nil {
		return Workspace{}, err
	}
	cleanRoot, err := cleanRemoteRoot(remoteRoot)
	if err != nil {
		return Workspace{}, err
	}
	return Workspace{HostID: hostID, Root: cleanRoot}, nil
}

// ParseWorkspace parses either a local path or an "ssh://<host-id>/<abs-root>"
// workspace key into a normalized Workspace.
func ParseWorkspace(raw string) (Workspace, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Workspace{}, errors.New("workspace path is required")
	}
	if !strings.HasPrefix(s, SSHWorkspaceScheme) {
		if !filepath.IsAbs(s) {
			return Workspace{}, fmt.Errorf("workspace path %q must be an absolute path", s)
		}
		return Workspace{Root: filepath.Clean(s)}, nil
	}
	rest := strings.TrimPrefix(s, SSHWorkspaceScheme)
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return Workspace{}, fmt.Errorf("remote workspace %q must have form ssh://<host>/<abs-path>", raw)
	}
	hostID := rest[:slash]
	remoteRoot := rest[slash:]
	return NewRemoteWorkspace(hostID, remoteRoot)
}

// IsRemote reports whether w targets a remote SSH host rather than the local
// machine.
func (w Workspace) IsRemote() bool {
	return strings.TrimSpace(w.HostID) != ""
}

// Key returns the canonical persistence key for w: the cleaned OS path for a
// local workspace, or "ssh://<host-id><clean-posix-root>" for a remote one.
func (w Workspace) Key() string {
	if !w.IsRemote() {
		if strings.TrimSpace(w.Root) == "" {
			return ""
		}
		return filepath.Clean(w.Root)
	}
	cleanRoot := path.Clean("/" + strings.TrimPrefix(strings.TrimSpace(w.Root), "/"))
	return SSHWorkspaceScheme + strings.TrimSpace(w.HostID) + cleanRoot
}

// Display returns a compact human-facing label ("<host>:<root>" for remote
// workspaces, or Root for local ones).
func (w Workspace) Display() string {
	if !w.IsRemote() {
		return w.Root
	}
	return strings.TrimSpace(w.HostID) + ":" + path.Clean("/"+strings.TrimPrefix(strings.TrimSpace(w.Root), "/"))
}

// SlugBase returns the base string fed into project slug generation. Remote
// workspaces prefix the remote basename with HostID so local and remote
// checkouts of the same repo never collide on slug names.
func (w Workspace) SlugBase() string {
	if !w.IsRemote() {
		return filepath.Base(filepath.Clean(w.Root))
	}
	base := path.Base(path.Clean("/" + strings.TrimPrefix(w.Root, "/")))
	if base == "/" || base == "." || base == "" {
		return w.HostID
	}
	return w.HostID + "-" + base
}

// IsRemoteWorkspaceKey reports whether key uses the ssh:// workspace URI form.
func IsRemoteWorkspaceKey(key string) bool {
	return strings.HasPrefix(strings.TrimSpace(key), SSHWorkspaceScheme)
}

func cleanRemoteRoot(raw string) (string, error) {
	r := strings.TrimSpace(raw)
	if r == "" {
		return "", errors.New("remote workspace root is required")
	}
	if !strings.HasPrefix(r, "/") {
		return "", fmt.Errorf("remote workspace root %q must be an absolute POSIX path", raw)
	}
	if strings.ContainsRune(r, 0) {
		return "", fmt.Errorf("remote workspace root %q contains NUL byte", raw)
	}
	return path.Clean(r), nil
}
