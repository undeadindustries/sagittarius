package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/creack/pty"

	"github.com/undeadindustries/sagittarius/internal/symbols"
)

const (
	defaultPTYRows = 24
	defaultPTYCols = 80
)

// ProcessSpec configures a child process started via Host.Command or
// Host.StartPTY.
type ProcessSpec struct {
	Path   string
	Args   []string
	Dir    string
	Env    []string
	Rows   uint16
	Cols   uint16
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Process represents a non-PTY child process started by Host.Command.
type Process interface {
	Wait() error
	ExitCode() int
}

// PTYProcess represents a PTY-attached child process started by Host.StartPTY.
type PTYProcess interface {
	io.ReadWriteCloser
	PID() int
	Wait() error
	ExitCode() int
	KillGroup() error
}

// PTYResizer is an optional interface implemented by PTYProcess values that can
// update the terminal window size of a live pseudo-terminal.
type PTYResizer interface {
	Resize(rows, cols uint16) error
}

// HostInfo describes the target operating system, user directories, and key
// tool presence of a Host. It drives prompt environment rendering, toolkit
// scans, and host-side temp/spill path selection without probing local globals.
type HostInfo struct {
	OS       string
	Arch     string
	Kernel   string
	Hostname string
	Shell    string
	Home     string
	TempDir  string
	User     string
	HasGit   bool
	HasRg    bool
	IsRemote bool
	HostID   string
}

// RangeReader is an optional Host capability for reading a bounded byte prefix
// or slice of a file without transferring the entire file over a remote link.
type RangeReader interface {
	ReadFileRange(path string, offset int64, length int) ([]byte, error)
}

// Walker is an optional Host accelerator that walks a workspace directory tree
// in a single batched call instead of issuing O(dirs) ReadDir round trips.
type Walker interface {
	WalkFiles(ctx context.Context, root string, skipDirs map[string]bool, maxEntries int) ([]string, error)
}

// SymbolFinder is an optional Host accelerator that runs tree-sitter symbol
// extraction next to the files in a single RPC.
type SymbolFinder interface {
	FindSymbols(ctx context.Context, searchPath, symbolQuery, kind string, maxResults int) (scannedFiles int, tags []symbols.Tag, truncated bool, err error)
}

// ProcessProbe is an optional Host capability for checking and signaling
// backgrounded PIDs on the execution host.
type ProcessProbe interface {
	ProcessAlive(pid int) bool
	KillProcess(pid, pgid int) error
}

// ExitCoder is implemented by errors carrying a child process exit code,
// allowing both stdlib *exec.ExitError and synthetic/remote process errors to
// report non-zero exits uniformly.
type ExitCoder interface {
	ExitCode() int
}

// ExitStatusError is a portable error carrying a non-zero process exit code
// for non-exec Host implementations and tests.
type ExitStatusError struct {
	Code int
}

func (e *ExitStatusError) Error() string {
	return fmt.Sprintf("exit status %d", e.Code)
}

// ExitCode returns the non-zero exit code recorded in e.
func (e *ExitStatusError) ExitCode() int {
	return e.Code
}

// ExitStatus extracts a process exit code from err when err represents a
// process exit (either *exec.ExitError or any ExitCoder).
func ExitStatus(err error) (int, bool) {
	if err == nil {
		return 0, true
	}
	var coder ExitCoder
	if errors.As(err, &coder) {
		return coder.ExitCode(), true
	}
	return -1, false
}

// Host abstracts filesystem, environment, and subprocess access for workspace
// tools so the same tool implementations run against LocalHost today and a
// remote protocol host in Phase 4.
type Host interface {
	Info(ctx context.Context) (HostInfo, error)
	Env(ctx context.Context) ([]string, error)
	LookPath(env []string, name string) (string, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm fs.FileMode) error
	Stat(path string) (fs.FileInfo, error)
	Lstat(path string) (fs.FileInfo, error)
	ReadDir(path string) ([]fs.DirEntry, error)
	MkdirAll(path string, perm fs.FileMode) error
	Remove(path string) error
	Rename(oldPath, newPath string) error
	EvalSymlinks(path string) (string, error)
	Command(ctx context.Context, spec ProcessSpec) (Process, error)
	StartPTY(ctx context.Context, spec ProcessSpec) (PTYProcess, error)
}

// LocalHost implements Host against the local operating system using os,
// os/exec, and creack/pty.
type LocalHost struct {
	// BaseEnv optionally overrides os.Environ() when non-nil, allowing sessions
	// or tests to supply an isolated environment snapshot without mutating
	// process-global environment variables.
	BaseEnv []string
	// EnvFunc dynamically supplies the environment slice when non-nil (for
	// example from a refreshable per-project login-shell EnvCache).
	EnvFunc func(ctx context.Context) ([]string, error)
}

// Info inspects the local operating system and active Host environment.
func (h LocalHost) Info(ctx context.Context) (HostInfo, error) {
	env, err := h.Env(ctx)
	if err != nil {
		return HostInfo{}, err
	}
	hostname, _ := os.Hostname()
	home, ok := lookupEnvSlice(env, "HOME")
	if !ok || home == "" {
		home, _ = os.UserHomeDir()
	}
	shell, _ := lookupEnvSlice(env, "SHELL")
	username, ok := lookupEnvSlice(env, "USER")
	if (!ok || username == "") && runtime.GOOS != "windows" {
		if u, uErr := user.Current(); uErr == nil {
			username = u.Username
		}
	}
	_, gitErr := h.LookPath(env, "git")
	_, rgErr := h.LookPath(env, "rg")
	return HostInfo{
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		Hostname: hostname,
		Shell:    shell,
		Home:     home,
		TempDir:  os.TempDir(),
		User:     username,
		HasGit:   gitErr == nil,
		HasRg:    rgErr == nil,
	}, nil
}

// ReadFileRange reads at most length bytes starting at offset from path.
func (LocalHost) ReadFileRange(path string, offset int64, length int) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	buf := make([]byte, length)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

// WalkFiles enumerates workspace-relative forward-slashed file paths under root,
// skipping directories in skipDirs and stopping at maxEntries.
func (LocalHost) WalkFiles(ctx context.Context, root string, skipDirs map[string]bool, maxEntries int) ([]string, error) {
	stopErr := errors.New("max entries reached")
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		out = append(out, filepath.ToSlash(rel))
		if maxEntries > 0 && len(out) >= maxEntries {
			return stopErr
		}
		return nil
	})
	if err != nil && !errors.Is(err, stopErr) {
		return nil, err
	}
	return out, nil
}

// Env returns the environment from EnvFunc when set, a defensive copy of
// BaseEnv when configured, or os.Environ().
func (h LocalHost) Env(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h.EnvFunc != nil {
		env, err := h.EnvFunc(ctx)
		if err != nil {
			return nil, err
		}
		return slices.Clone(env), nil
	}
	if h.BaseEnv != nil {
		return slices.Clone(h.BaseEnv), nil
	}
	return os.Environ(), nil
}

// LookPath resolves name to an executable path using the PATH entry in env
// (falling back to os.Getenv("PATH") only when env is nil) so resolution never
// consults a stale process-global PATH when a custom environment is active.
func (LocalHost) LookPath(env []string, name string) (string, error) {
	if name == "" {
		return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	if strings.ContainsRune(name, filepath.Separator) || (runtime.GOOS == "windows" && strings.ContainsRune(name, '/')) {
		if err := checkExecutable(name); err != nil {
			return "", &exec.Error{Name: name, Err: err}
		}
		return name, nil
	}

	pathEnv, hasPath := lookupEnvSlice(env, "PATH")
	if env == nil && !hasPath {
		pathEnv = os.Getenv("PATH")
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if runtime.GOOS == "windows" {
			if found, ok := matchWindowsExt(candidate, env); ok {
				return found, nil
			}
			continue
		}
		if checkExecutable(candidate) == nil {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// ReadFile reads path from the local filesystem.
func (LocalHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// WriteFile writes data to path on the local filesystem.
func (LocalHost) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return os.WriteFile(path, data, perm)
}

// Stat returns FileInfo for path, following symlinks.
func (LocalHost) Stat(path string) (fs.FileInfo, error) { return os.Stat(path) }

// Lstat returns FileInfo for path without following symlinks.
func (LocalHost) Lstat(path string) (fs.FileInfo, error) { return os.Lstat(path) }

// ReadDir reads directory entries for path.
func (LocalHost) ReadDir(path string) ([]fs.DirEntry, error) { return os.ReadDir(path) }

// MkdirAll creates path and any missing parents with perm.
func (LocalHost) MkdirAll(path string, perm fs.FileMode) error { return os.MkdirAll(path, perm) }

// Remove removes a file or empty directory at path.
func (LocalHost) Remove(path string) error { return os.Remove(path) }

// Rename renames oldPath to newPath.
func (LocalHost) Rename(oldPath, newPath string) error { return os.Rename(oldPath, newPath) }

// EvalSymlinks resolves symbolic links in path.
func (LocalHost) EvalSymlinks(path string) (string, error) { return filepath.EvalSymlinks(path) }

// Command starts a non-PTY subprocess bound to ctx.
func (h LocalHost) Command(ctx context.Context, spec ProcessSpec) (Process, error) {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = slices.Clone(spec.Env)
	} else if h.BaseEnv != nil {
		cmd.Env = slices.Clone(h.BaseEnv)
	}
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &localProcess{cmd: cmd}, nil
}

// StartPTY starts a subprocess attached to a new pseudo-terminal. Process
// lifetime is not tied to ctx so explicitly backgrounded processes can outlive
// the turn; callers cancel via KillGroup.
func (h LocalHost) StartPTY(ctx context.Context, spec ProcessSpec) (PTYProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = slices.Clone(spec.Env)
	} else if h.BaseEnv != nil {
		cmd.Env = slices.Clone(h.BaseEnv)
	}
	rows := spec.Rows
	if rows == 0 {
		rows = defaultPTYRows
	}
	cols := spec.Cols
	if cols == 0 {
		cols = defaultPTYCols
	}
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		return nil, err
	}
	return &localPTYProcess{cmd: cmd, pty: f}, nil
}

type localProcess struct {
	cmd      *exec.Cmd
	exitCode int
}

func (p *localProcess) Wait() error {
	err := p.cmd.Wait()
	if code, ok := ExitStatus(err); ok {
		p.exitCode = code
	} else {
		p.exitCode = -1
	}
	return err
}

func (p *localProcess) ExitCode() int { return p.exitCode }

type localPTYProcess struct {
	cmd      *exec.Cmd
	pty      *os.File
	exitCode int
}

func (p *localPTYProcess) Read(b []byte) (int, error)  { return p.pty.Read(b) }
func (p *localPTYProcess) Write(b []byte) (int, error) { return p.pty.Write(b) }
func (p *localPTYProcess) Close() error                { return p.pty.Close() }

func (p *localPTYProcess) PID() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *localPTYProcess) Wait() error {
	err := p.cmd.Wait()
	if code, ok := ExitStatus(err); ok {
		p.exitCode = code
	} else {
		p.exitCode = -1
	}
	return err
}

func (p *localPTYProcess) ExitCode() int { return p.exitCode }

func (p *localPTYProcess) KillGroup() error {
	pid := p.PID()
	if pid <= 0 {
		return nil
	}
	return killProcessGroup(pid)
}

func (p *localPTYProcess) Resize(rows, cols uint16) error {
	if p == nil || p.pty == nil {
		return os.ErrClosed
	}
	return pty.Setsize(p.pty, &pty.Winsize{Rows: rows, Cols: cols})
}

func lookupEnvSlice(env []string, key string) (string, bool) {
	prefix := key + "="
	found := false
	val := ""
	for _, entry := range env {
		if after, ok := strings.CutPrefix(entry, prefix); ok {
			val = after
			found = true
		}
	}
	return val, found
}

func checkExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fs.ErrPermission
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return fs.ErrPermission
	}
	return nil
}

func matchWindowsExt(candidate string, env []string) (string, bool) {
	pathExt, ok := lookupEnvSlice(env, "PATHEXT")
	if !ok || pathExt == "" {
		pathExt = ".COM;.EXE;.BAT;.CMD"
	}
	if filepath.Ext(candidate) != "" && checkExecutable(candidate) == nil {
		return candidate, true
	}
	for _, ext := range strings.Split(pathExt, ";") {
		if ext == "" {
			continue
		}
		withExt := candidate + ext
		if checkExecutable(withExt) == nil {
			return withExt, true
		}
	}
	return "", false
}
