package host

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

const (
	unixPathLimit = 104 // macOS is the tighter of the two (Linux is 108)
	runDirName    = "run"
)

// SocketPath returns the Unix socket path for a session.
func SocketPath(root, sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("session id is required")
	}
	slug := "default"
	if strings.TrimSpace(root) != "" {
		if s, err := storage.ProjectSlug(root); err == nil && s != "" {
			slug = s
		}
	}
	home, err := storage.EnsureGlobalHome()
	if err != nil {
		return "", err
	}
	p := filepath.Join(home, runDirName, slug, sessionID+".sock")
	if len(p) < unixPathLimit {
		return p, nil
	}
	xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if xdg == "" {
		xdg = filepath.Join(os.TempDir(), "sagittarius-run")
	}
	return filepath.Join(xdg, slug+"-"+sessionID+".sock"), nil
}

// ListenSocket creates a 0600 Unix socket, ensuring the parent dir is 0700.
func ListenSocket(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return ln, nil
}

// FindSocket locates a live session socket by id or "latest".
func FindSocket(sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	paths, err := listSocketPaths()
	if err != nil {
		return "", err
	}
	if sessionID == "" || sessionID == "latest" {
		if len(paths) == 0 {
			return "", fmt.Errorf("no attach sockets found")
		}
		return paths[len(paths)-1], nil
	}
	suffix := sessionID + ".sock"
	for _, p := range paths {
		if strings.HasSuffix(p, suffix) || strings.Contains(filepath.Base(p), sessionID) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no socket for session %s", sessionID)
}

// PruneFreeSockets removes sockets whose session flock is ProbeFree.
// Only runtime artifacts are deleted, never session JSONL.
func PruneFreeSockets() (int, error) {
	paths, err := listSocketPaths()
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, p := range paths {
		sid := strings.TrimSuffix(filepath.Base(p), ".sock")
		tmpDir, err := tmpDirForSocket(p)
		if err != nil || tmpDir == "" {
			continue
		}
		st, _ := session.Probe(tmpDir, sid)
		if st != session.ProbeFree {
			continue
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func listSocketPaths() ([]string, error) {
	var out []string
	if home, err := storage.EnsureGlobalHome(); err == nil {
		run := filepath.Join(home, runDirName)
		_ = filepath.Walk(run, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			if strings.HasSuffix(path, ".sock") {
				out = append(out, path)
			}
			return nil
		})
	}
	xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if xdg != "" {
		ents, _ := os.ReadDir(xdg)
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".sock") && strings.Contains(e.Name(), "-") {
				out = append(out, filepath.Join(xdg, e.Name()))
			}
		}
	}
	return out, nil
}

func tmpDirForSocket(socketPath string) (string, error) {
	base := filepath.Base(socketPath)
	sid := strings.TrimSuffix(base, ".sock")
	dir := filepath.Dir(socketPath)
	slug := filepath.Base(dir)
	if home, err := storage.EnsureGlobalHome(); err == nil {
		if strings.HasPrefix(dir, filepath.Join(home, runDirName)) {
			return filepath.Join(home, "tmp", slug), nil
		}
	}
	if i := strings.Index(sid, "-"); i > 0 {
		slug = sid[:i]
		return filepath.Join(func() string {
			h, _ := storage.EnsureGlobalHome()
			return h
		}(), "tmp", slug), nil
	}
	return "", fmt.Errorf("cannot resolve tmp dir for %s", socketPath)
}
