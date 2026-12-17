package tools

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeFileEntry struct {
	data    []byte
	mode    fs.FileMode
	symlink string
}

type fakeFileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return f.size }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return nil }

type fakeHost struct {
	mu       sync.Mutex
	root     string
	env      []string
	binaries map[string]string
	files    map[string]fakeFileEntry
	calls    []string

	lastCmdSpec ProcessSpec
	cmdStdout   string
	cmdStderr   string
	cmdExitCode int

	lastPTYSpec ProcessSpec
	ptyOutput   string
	ptyExitCode int

	// goos overrides the reported HostInfo.OS; empty means "linux".
	goos string
}

func newFakeHost(root string) *fakeHost {
	root = filepath.Clean(root)
	return &fakeHost{
		root:     root,
		env:      []string{"PATH=/fake/bin", "CUSTOM_TOKEN=host-secret"},
		binaries: map[string]string{"rg": "/fake/bin/rg", "bash": "/fake/bin/bash"},
		files: map[string]fakeFileEntry{
			root: {mode: fs.ModeDir | 0o755},
		},
	}
}

func (h *fakeHost) record(op string) {
	h.mu.Lock()
	h.calls = append(h.calls, op)
	h.mu.Unlock()
}

func (h *fakeHost) hasCall(prefix string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func (h *fakeHost) Info(_ context.Context) (HostInfo, error) {
	h.record("Info")
	h.mu.Lock()
	defer h.mu.Unlock()
	_, hasGit := h.binaries["git"]
	_, hasRg := h.binaries["rg"]
	goos := h.goos
	if goos == "" {
		goos = "linux"
	}
	return HostInfo{
		OS:       goos,
		Arch:     "amd64",
		Hostname: "fakehost",
		Shell:    "/fake/bin/bash",
		Home:     "/home/fake",
		TempDir:  filepath.Join(h.root, ".tmp"),
		User:     "fake",
		HasGit:   hasGit,
		HasRg:    hasRg,
		IsRemote: true,
		HostID:   "fake",
	}, nil
}

func (h *fakeHost) Env(_ context.Context) ([]string, error) {
	h.record("Env")
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.env), nil
}

func (h *fakeHost) LookPath(_ []string, name string) (string, error) {
	h.record("LookPath:" + name)
	h.mu.Lock()
	defer h.mu.Unlock()
	if p, ok := h.binaries[name]; ok {
		return p, nil
	}
	return "", fs.ErrNotExist
}

func (h *fakeHost) ReadFile(path string) ([]byte, error) {
	clean := filepath.Clean(path)
	h.record("ReadFile:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[clean]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if ent.mode.IsDir() {
		return nil, fs.ErrInvalid
	}
	return slices.Clone(ent.data), nil
}

func (h *fakeHost) WriteFile(path string, data []byte, perm fs.FileMode) error {
	clean := filepath.Clean(path)
	h.record("WriteFile:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[clean] = fakeFileEntry{data: slices.Clone(data), mode: perm & fs.ModePerm}
	return nil
}

func (h *fakeHost) Stat(path string) (fs.FileInfo, error) {
	clean := filepath.Clean(path)
	h.record("Stat:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[clean]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if ent.symlink != "" {
		target, tok := h.files[filepath.Clean(ent.symlink)]
		if !tok {
			return nil, fs.ErrNotExist
		}
		ent = target
	}
	return fakeFileInfo{name: filepath.Base(clean), size: int64(len(ent.data)), mode: ent.mode}, nil
}

func (h *fakeHost) Lstat(path string) (fs.FileInfo, error) {
	clean := filepath.Clean(path)
	h.record("Lstat:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[clean]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return fakeFileInfo{name: filepath.Base(clean), size: int64(len(ent.data)), mode: ent.mode}, nil
}

func (h *fakeHost) ReadDir(path string) ([]fs.DirEntry, error) {
	clean := filepath.Clean(path)
	h.record("ReadDir:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	dirEnt, ok := h.files[clean]
	if !ok || !dirEnt.mode.IsDir() {
		return nil, fs.ErrNotExist
	}
	seen := map[string]fakeFileInfo{}
	prefix := clean + string(filepath.Separator)
	for p, ent := range h.files {
		if !strings.HasPrefix(p, prefix) {
			continue
		}
		rest := strings.TrimPrefix(p, prefix)
		if rest == "" {
			continue
		}
		child, _, isNested := strings.Cut(rest, string(filepath.Separator))
		mode := ent.mode
		if isNested {
			mode = fs.ModeDir | 0o755
		}
		seen[child] = fakeFileInfo{name: child, size: int64(len(ent.data)), mode: mode}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]fs.DirEntry, 0, len(names))
	for _, name := range names {
		out = append(out, fs.FileInfoToDirEntry(seen[name]))
	}
	return out, nil
}

func (h *fakeHost) MkdirAll(path string, perm fs.FileMode) error {
	clean := filepath.Clean(path)
	h.record("MkdirAll:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[clean] = fakeFileEntry{mode: fs.ModeDir | (perm & fs.ModePerm)}
	return nil
}

func (h *fakeHost) Remove(path string) error {
	clean := filepath.Clean(path)
	h.record("Remove:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.files[clean]; !ok {
		return fs.ErrNotExist
	}
	delete(h.files, clean)
	return nil
}

func (h *fakeHost) Rename(oldPath, newPath string) error {
	oldClean := filepath.Clean(oldPath)
	newClean := filepath.Clean(newPath)
	h.record("Rename:" + oldClean + "->" + newClean)
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[oldClean]
	if !ok {
		return fs.ErrNotExist
	}
	h.files[newClean] = ent
	delete(h.files, oldClean)
	return nil
}

func (h *fakeHost) EvalSymlinks(path string) (string, error) {
	clean := filepath.Clean(path)
	h.record("EvalSymlinks:" + clean)
	h.mu.Lock()
	defer h.mu.Unlock()
	ent, ok := h.files[clean]
	if !ok {
		return "", fs.ErrNotExist
	}
	if ent.symlink != "" {
		return filepath.Clean(ent.symlink), nil
	}
	return clean, nil
}

func (h *fakeHost) Command(_ context.Context, spec ProcessSpec) (Process, error) {
	h.record("Command:" + spec.Path)
	h.mu.Lock()
	h.lastCmdSpec = spec
	stdout := h.cmdStdout
	stderr := h.cmdStderr
	code := h.cmdExitCode
	h.mu.Unlock()

	if spec.Stdout != nil && stdout != "" {
		_, _ = io.WriteString(spec.Stdout, stdout)
	}
	if spec.Stderr != nil && stderr != "" {
		_, _ = io.WriteString(spec.Stderr, stderr)
	}
	return &fakeProc{code: code}, nil
}

func (h *fakeHost) StartPTY(_ context.Context, spec ProcessSpec) (PTYProcess, error) {
	h.record("StartPTY:" + spec.Path)
	h.mu.Lock()
	h.lastPTYSpec = spec
	out := h.ptyOutput
	code := h.ptyExitCode
	h.mu.Unlock()

	return &fakePTYProc{
		reader: bytes.NewReader([]byte(out)),
		code:   code,
	}, nil
}

type fakeProc struct {
	code int
}

func (p *fakeProc) Wait() error {
	if p.code == 0 {
		return nil
	}
	return &ExitStatusError{Code: p.code}
}

func (p *fakeProc) ExitCode() int { return p.code }

type fakePTYProc struct {
	mu     sync.Mutex
	reader *bytes.Reader
	stdin  bytes.Buffer
	closed bool
	code   int
}

func (p *fakePTYProc) Read(b []byte) (int, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, io.EOF
	}
	p.mu.Unlock()
	return p.reader.Read(b)
}

func (p *fakePTYProc) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stdin.Write(b)
}

func (p *fakePTYProc) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}

func (p *fakePTYProc) PID() int         { return 4242 }
func (p *fakePTYProc) ExitCode() int    { return p.code }
func (p *fakePTYProc) KillGroup() error { return p.Close() }

func (p *fakePTYProc) Wait() error {
	if p.code == 0 {
		return nil
	}
	return &ExitStatusError{Code: p.code}
}

func TestBuiltinToolsRouteThroughHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX /virtual/workspace root")
	}
	const virtualRoot = "/virtual/workspace"
	fh := newFakeHost(virtualRoot)
	ws, err := NewWorkspace(virtualRoot, fh)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	t.Run("write_file and read_file", func(t *testing.T) {
		writer := newWriteFileTool(ws)
		if _, err := writer.Execute(context.Background(), map[string]any{
			ParamFilePath:         "sub/hello.txt",
			WriteFileParamContent: "line1\nline2\n",
		}); err != nil {
			t.Fatalf("write_file: %v", err)
		}
		if !fh.hasCall("MkdirAll:/virtual/workspace/sub") || !fh.hasCall("WriteFile:/virtual/workspace/sub/hello.txt") {
			t.Fatalf("write_file did not route through fakeHost: %v", fh.calls)
		}

		reader := newReadFileTool(ws, "")
		res, err := reader.Execute(context.Background(), map[string]any{
			ParamFilePath: "sub/hello.txt",
		})
		if err != nil {
			t.Fatalf("read_file: %v", err)
		}
		if res["content"] != "line1\nline2\n" {
			t.Fatalf("read_file content = %q", res["content"])
		}
	})

	t.Run("edit updates via host", func(t *testing.T) {
		editor := newEditTool(ws)
		if _, err := editor.Execute(context.Background(), map[string]any{
			ParamFilePath:      "sub/hello.txt",
			EditParamOldString: "line2",
			EditParamNewString: "updated",
		}); err != nil {
			t.Fatalf("edit: %v", err)
		}
		data, err := fh.ReadFile("/virtual/workspace/sub/hello.txt")
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if string(data) != "line1\nupdated\n" {
			t.Fatalf("edited content = %q", string(data))
		}
	})

	t.Run("list_directory uses host ReadDir", func(t *testing.T) {
		lister := newListDirectoryTool(ws)
		res, err := lister.Execute(context.Background(), map[string]any{
			ParamDirPath: ".",
		})
		if err != nil {
			t.Fatalf("list_directory: %v", err)
		}
		entries, _ := res["entries"].([]string)
		if !slices.Contains(entries, "sub"+string(filepath.Separator)) {
			t.Fatalf("entries = %v, want sub/", entries)
		}
	})

	t.Run("grep uses host Env LookPath and Command", func(t *testing.T) {
		fh.cmdStdout = "/virtual/workspace/sub/hello.txt:2:updated\n"
		fh.cmdExitCode = 0
		grep := newGrepTool(ws, "")
		res, err := grep.Execute(context.Background(), map[string]any{
			ParamPattern: "updated",
		})
		if err != nil {
			t.Fatalf("grep_search: %v", err)
		}
		if got, _ := res["matches"].(string); got != "sub/hello.txt:2:updated" {
			t.Fatalf("grep matches = %q, want relative match", got)
		}
		if !slices.Contains(fh.lastCmdSpec.Env, "CUSTOM_TOKEN=host-secret") {
			t.Fatalf("grep Command did not receive Host.Env(): %v", fh.lastCmdSpec.Env)
		}
	})

	t.Run("shell constructs PTY env from Host.Env plus nested guard", func(t *testing.T) {
		fh.ptyOutput = "pty-hello\r\n"
		fh.ptyExitCode = 7
		sh := newShellTool(ws, nil, "")
		res, err := sh.Execute(context.Background(), map[string]any{
			ShellParamCommand: "echo hi",
		})
		if err != nil {
			t.Fatalf("run_shell_command: %v", err)
		}
		if !fh.hasCall("StartPTY:bash") {
			t.Fatalf("shell did not call StartPTY: %v", fh.calls)
		}
		if fh.lastPTYSpec.Dir != virtualRoot {
			t.Fatalf("StartPTY Dir = %q, want %q", fh.lastPTYSpec.Dir, virtualRoot)
		}
		if !slices.Contains(fh.lastPTYSpec.Env, "CUSTOM_TOKEN=host-secret") {
			t.Fatalf("StartPTY Env missing Host.Env() entry: %v", fh.lastPTYSpec.Env)
		}
		if !slices.Contains(fh.lastPTYSpec.Env, NestedAgentEnvVar+"=1") {
			t.Fatalf("StartPTY Env missing %s=1: %v", NestedAgentEnvVar, fh.lastPTYSpec.Env)
		}
		if res["exit_code"] != 7 {
			t.Fatalf("exit_code = %v, want 7", res["exit_code"])
		}
	})
}

func TestHostWorkspaceRejectsTraversalAndSymlinkEscape(t *testing.T) {
	const virtualRoot = "/virtual/workspace"
	fh := newFakeHost(virtualRoot)
	fh.files["/outside/secret.txt"] = fakeFileEntry{data: []byte("top-secret"), mode: 0o600}
	fh.files["/virtual/workspace/escape"] = fakeFileEntry{
		mode:    fs.ModeSymlink | 0o777,
		symlink: "/outside/secret.txt",
	}

	ws, err := NewWorkspace(virtualRoot, fh)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	cases := []struct {
		name string
		path string
	}{
		{name: "dotdot traversal", path: "../outside/secret.txt"},
		{name: "absolute outside", path: "/outside/secret.txt"},
		{name: "symlink escape", path: "escape"},
	}

	reader := newReadFileTool(ws, "")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ws.ResolvePath(tc.path); err == nil {
				t.Fatalf("ResolvePath(%q) succeeded, want boundary rejection", tc.path)
			}
			if _, err := reader.Execute(context.Background(), map[string]any{ParamFilePath: tc.path}); err == nil {
				t.Fatalf("read_file(%q) succeeded, want boundary rejection", tc.path)
			}
		})
	}

	if allowed, _ := ProjectBoundaryAllow(true, WriteFileToolName, map[string]any{ParamFilePath: "../outside/x"}, ws); allowed {
		t.Fatal("ProjectBoundaryAllow permitted ../outside/x")
	}
}

func TestLocalHostLookPathUsesProvidedEnvSlice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX chmod 0755 executable without .exe/.cmd extension")
	}
	customDir := t.TempDir()
	binPath := filepath.Join(customDir, "custom-host-tool")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var h LocalHost
	got, err := h.LookPath([]string{"PATH=" + customDir}, "custom-host-tool")
	if err != nil {
		t.Fatalf("LookPath with custom PATH failed: %v", err)
	}
	if got != binPath {
		t.Fatalf("LookPath = %q, want %q", got, binPath)
	}

	if _, err := h.LookPath([]string{"PATH=" + t.TempDir()}, "custom-host-tool"); err == nil {
		t.Fatal("LookPath succeeded against empty temp PATH, want not found")
	}
}
