package engine_test

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

type fakeRemoteFile struct {
	data []byte
	mode fs.FileMode
}

type fakeRemoteInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (f fakeRemoteInfo) Name() string       { return f.name }
func (f fakeRemoteInfo) Size() int64        { return f.size }
func (f fakeRemoteInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeRemoteInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (f fakeRemoteInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeRemoteInfo) Sys() any           { return nil }

type inMemRemoteHost struct {
	mu     sync.Mutex
	hostID string
	home   string
	files  map[string]fakeRemoteFile
}

func newInMemRemoteHost(hostID, home, root string) *inMemRemoteHost {
	h := &inMemRemoteHost{
		hostID: hostID,
		home:   home,
		files:  map[string]fakeRemoteFile{},
	}
	_ = h.MkdirAll(home, 0o700)
	_ = h.MkdirAll(root, 0o755)
	return h
}

func (h *inMemRemoteHost) Info(context.Context) (tools.HostInfo, error) {
	return tools.HostInfo{
		OS:       "linux",
		Arch:     "arm64",
		Hostname: h.hostID,
		Shell:    "/bin/zsh",
		Home:     h.home,
		TempDir:  filepath.Join(h.home, ".tmp"),
		User:     "remoteuser",
		IsRemote: true,
		HostID:   h.hostID,
	}, nil
}

func (h *inMemRemoteHost) Env(context.Context) ([]string, error) {
	return []string{"HOME=" + h.home, "SHELL=/bin/zsh", "PATH=/usr/bin:/bin"}, nil
}

func (h *inMemRemoteHost) LookPath(_ []string, name string) (string, error) {
	return "", fs.ErrNotExist
}

func (h *inMemRemoteHost) ReadFile(p string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[filepath.Clean(p)]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if ent.mode.IsDir() {
		return nil, fs.ErrInvalid
	}
	return append([]byte(nil), ent.data...), nil
}

func (h *inMemRemoteHost) WriteFile(p string, data []byte, perm fs.FileMode) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[filepath.Clean(p)] = fakeRemoteFile{data: append([]byte(nil), data...), mode: perm & fs.ModePerm}
	return nil
}

func (h *inMemRemoteHost) Stat(p string) (fs.FileInfo, error) {
	return h.Lstat(p)
}

func (h *inMemRemoteHost) Lstat(p string) (fs.FileInfo, error) {
	clean := filepath.Clean(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[clean]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return fakeRemoteInfo{name: filepath.Base(clean), size: int64(len(ent.data)), mode: ent.mode}, nil
}

func (h *inMemRemoteHost) ReadDir(p string) ([]fs.DirEntry, error) {
	clean := filepath.Clean(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	dirEnt, ok := h.files[clean]
	if !ok || !dirEnt.mode.IsDir() {
		return nil, fs.ErrNotExist
	}
	prefix := clean + string(filepath.Separator)
	seen := map[string]fakeRemoteInfo{}
	for k, ent := range h.files {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		if rest == "" {
			continue
		}
		first, _, hasMore := strings.Cut(rest, string(filepath.Separator))
		if hasMore {
			seen[first] = fakeRemoteInfo{name: first, mode: fs.ModeDir | 0o755}
		} else {
			seen[first] = fakeRemoteInfo{name: first, size: int64(len(ent.data)), mode: ent.mode}
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]fs.DirEntry, 0, len(names))
	for _, n := range names {
		out = append(out, fs.FileInfoToDirEntry(seen[n]))
	}
	return out, nil
}

func (h *inMemRemoteHost) MkdirAll(p string, perm fs.FileMode) error {
	clean := filepath.Clean(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	cur := clean
	for {
		if existing, ok := h.files[cur]; !ok || existing.mode.IsDir() {
			h.files[cur] = fakeRemoteFile{mode: fs.ModeDir | (perm & fs.ModePerm)}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

func (h *inMemRemoteHost) Remove(p string) error {
	clean := filepath.Clean(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.files[clean]; !ok {
		return fs.ErrNotExist
	}
	delete(h.files, clean)
	return nil
}

func (h *inMemRemoteHost) Rename(oldPath, newPath string) error {
	cleanOld := filepath.Clean(oldPath)
	cleanNew := filepath.Clean(newPath)
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[cleanOld]
	if !ok {
		return fs.ErrNotExist
	}
	h.files[cleanNew] = ent
	delete(h.files, cleanOld)
	return nil
}

func (h *inMemRemoteHost) EvalSymlinks(p string) (string, error) {
	clean := filepath.Clean(p)
	h.mu.Lock()
	_, ok := h.files[clean]
	h.mu.Unlock()
	if !ok {
		return "", fs.ErrNotExist
	}
	return clean, nil
}

func (h *inMemRemoteHost) Command(_ context.Context, spec tools.ProcessSpec) (tools.Process, error) {
	if spec.Stdout != nil {
		_, _ = io.Copy(spec.Stdout, bytes.NewReader(nil))
	}
	return &noopRemoteProc{}, nil
}

func (h *inMemRemoteHost) StartPTY(context.Context, tools.ProcessSpec) (tools.PTYProcess, error) {
	return nil, fs.ErrPermission
}

type noopRemoteProc struct{}

func (*noopRemoteProc) Wait() error   { return nil }
func (*noopRemoteProc) ExitCode() int { return 0 }

func TestOpenSession_RemoteHostSeamReadsRemoteMemorySkillsAndOS(t *testing.T) {
	clientHome := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", clientHome)

	remoteHome := "/remote/home/alice"
	remoteRoot := "/remote/home/alice/project"
	host := newInMemRemoteHost("devbox", remoteHome, remoteRoot)

	// Seed remote global AGENTS.md, remote project AGENTS.md, remote project MEMORY.md, and a remote project skill.
	_ = host.MkdirAll(filepath.Join(remoteHome, ".sagittarius"), 0o700)
	_ = host.WriteFile(filepath.Join(remoteHome, ".sagittarius", "AGENTS.md"), []byte("REMOTE_GLOBAL_HOST_RULES"), 0o600)
	_ = host.WriteFile(filepath.Join(remoteRoot, "AGENTS.md"), []byte("REMOTE_STANDARDS_MARKER"), 0o644)
	_ = host.MkdirAll(filepath.Join(remoteRoot, ".sagittarius", "skills", "remote-only"), 0o755)
	_ = host.WriteFile(filepath.Join(remoteRoot, ".sagittarius", "MEMORY.md"), []byte("- (2026-12-04) remote-memory-fact\n"), 0o600)
	_ = host.WriteFile(filepath.Join(remoteRoot, ".sagittarius", "skills", "remote-only", "SKILL.md"), []byte(
		"---\nname: remote-only\ndescription: Remote project skill\n---\nUse remote-only instructions.\n",
	), 0o644)

	wsIdent, err := storage.NewRemoteWorkspace("devbox", remoteRoot)
	if err != nil {
		t.Fatalf("NewRemoteWorkspace: %v", err)
	}

	sess, err := engine.OpenSession(context.Background(), engine.Options{
		Workspace:   wsIdent,
		SessionID:   "remote-seam-1",
		Interactive: true,
		Host:        host,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	if !sess.Workspace.IsRemote() || sess.Workspace.Key() != "ssh://devbox/remote/home/alice/project" {
		t.Fatalf("unexpected Session.Workspace: %+v", sess.Workspace)
	}

	sysPrompt := sess.Runner.SystemPrompt()
	for _, want := range []string{
		"REMOTE_GLOBAL_HOST_RULES",
		"REMOTE_STANDARDS_MARKER",
		"remote-memory-fact",
		"Host: devbox (linux/arm64)",
		"OS: Linux",
	} {
		if !strings.Contains(sysPrompt, want) {
			t.Errorf("system prompt missing %q:\n%s", want, sysPrompt)
		}
	}
	memFiles := sess.Runner.LoadedMemoryFiles()
	if len(memFiles) != 3 || memFiles[0] != "ssh://devbox/remote/home/alice/.sagittarius/AGENTS.md" {
		t.Fatalf("LoadedMemoryFiles = %v, want 3 files starting with ssh://devbox/.../.sagittarius/AGENTS.md", memFiles)
	}

	if got := sess.Runtime.Catalog.SkillManager().Get("remote-only"); got == nil {
		t.Fatal("expected remote project skill 'remote-only' to be discovered via Host")
	}
}
