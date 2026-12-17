package termservice_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/termservice"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

type fakePTY struct {
	mu       sync.Mutex
	pid      int
	readCh   chan []byte
	eofOnce  sync.Once
	closed   bool
	killed   atomic.Bool
	exitCode int
	waitCh   chan struct{}
	writes   bytes.Buffer
	resizes  [][2]uint16
}

func newFakePTY(pid int) *fakePTY {
	return &fakePTY{
		pid:    pid,
		readCh: make(chan []byte, 64),
		waitCh: make(chan struct{}),
	}
}

func (p *fakePTY) emit(data []byte) {
	cp := slices.Clone(data)
	p.readCh <- cp
}

func (p *fakePTY) finish(code int) {
	p.mu.Lock()
	p.exitCode = code
	p.mu.Unlock()
	p.eofOnce.Do(func() {
		close(p.readCh)
		close(p.waitCh)
	})
}

func (p *fakePTY) Read(b []byte) (int, error) {
	chunk, ok := <-p.readCh
	if !ok {
		return 0, io.EOF
	}
	n := copy(b, chunk)
	return n, nil
}

func (p *fakePTY) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, os.ErrClosed
	}
	return p.writes.Write(b)
}

func (p *fakePTY) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.eofOnce.Do(func() {
		close(p.readCh)
		close(p.waitCh)
	})
	return nil
}

func (p *fakePTY) PID() int { return p.pid }

func (p *fakePTY) Wait() error {
	<-p.waitCh
	p.mu.Lock()
	code := p.exitCode
	p.mu.Unlock()
	if code != 0 {
		return &tools.ExitStatusError{Code: code}
	}
	return nil
}

func (p *fakePTY) ExitCode() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitCode
}

func (p *fakePTY) KillGroup() error {
	p.killed.Store(true)
	p.finish(137)
	return nil
}

func (p *fakePTY) Resize(rows, cols uint16) error {
	p.mu.Lock()
	p.resizes = append(p.resizes, [2]uint16{rows, cols})
	p.mu.Unlock()
	return nil
}

type fakeHost struct {
	tools.LocalHost
	info         tools.HostInfo
	env          []string
	lookPaths    map[string]string
	statOK       map[string]bool
	confinedRoot string
	evalMap      map[string]string

	mu       sync.Mutex
	lastSpec tools.ProcessSpec
	ptys     []*fakePTY
}

func (h *fakeHost) Info(_ context.Context) (tools.HostInfo, error) { return h.info, nil }
func (h *fakeHost) Env(_ context.Context) ([]string, error)        { return slices.Clone(h.env), nil }

func (h *fakeHost) LookPath(_ []string, name string) (string, error) {
	if p, ok := h.lookPaths[name]; ok {
		return p, nil
	}
	return "", os.ErrNotExist
}

type fakeFileInfo struct {
	name string
	dir  bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return 0o755 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.dir }
func (f fakeFileInfo) Sys() any           { return nil }

func (h *fakeHost) Stat(p string) (fs.FileInfo, error) {
	if isDir, ok := h.statOK[p]; ok {
		return fakeFileInfo{name: filepath.Base(p), dir: isDir}, nil
	}
	if h.confinedRoot != "" && !strings.HasPrefix(p, h.confinedRoot) {
		return nil, fs.ErrPermission
	}
	return os.Stat(p)
}

func (h *fakeHost) EvalSymlinks(p string) (string, error) {
	if target, ok := h.evalMap[p]; ok {
		return target, nil
	}
	return filepath.EvalSymlinks(p)
}

func (h *fakeHost) StartPTY(_ context.Context, spec tools.ProcessSpec) (tools.PTYProcess, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastSpec = spec
	p := newFakePTY(1000 + len(h.ptys))
	h.ptys = append(h.ptys, p)
	return p, nil
}

func TestShellAndEnvResolution(t *testing.T) {
	t.Parallel()

	t.Run("POSIX login shell and TERM env", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		host := &fakeHost{
			info:   tools.HostInfo{OS: "darwin", Shell: "/bin/zsh"},
			env:    []string{"PATH=/opt/homebrew/bin:/usr/bin", "NO_COLOR=1"},
			statOK: map[string]bool{"/bin/zsh": false},
		}
		mgr := termservice.NewManager(termservice.ManagerOptions{})
		defer func() { _ = mgr.Close() }()

		info, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			Host:         host,
			Rows:         30,
			Cols:         120,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if info.Title != "zsh" || info.Shell != "zsh" || info.Rows != 30 || info.Cols != 120 {
			t.Fatalf("unexpected info: %+v", info)
		}
		if host.lastSpec.Path != "/bin/zsh" || !slices.Equal(host.lastSpec.Args, []string{"-l"}) {
			t.Fatalf("shell spec = %q %v, want /bin/zsh [-l]", host.lastSpec.Path, host.lastSpec.Args)
		}
		if !slices.Contains(host.lastSpec.Env, "TERM=xterm-256color") ||
			!slices.Contains(host.lastSpec.Env, "COLORTERM=truecolor") ||
			!slices.Contains(host.lastSpec.Env, "TERM_PROGRAM=Sagittarius") {
			t.Fatalf("missing terminal env vars: %v", host.lastSpec.Env)
		}
		for _, e := range host.lastSpec.Env {
			if strings.HasPrefix(strings.ToUpper(e), "NO_COLOR=") {
				t.Fatalf("NO_COLOR must be stripped for interactive PTY: %v", host.lastSpec.Env)
			}
		}
	})

	t.Run("Windows prefers pwsh -NoLogo", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		host := &fakeHost{
			info:      tools.HostInfo{OS: "windows"},
			env:       []string{"PATH=C:\\Windows\\System32"},
			lookPaths: map[string]string{"pwsh": `C:\Program Files\PowerShell\7\pwsh.exe`},
		}
		mgr := termservice.NewManager(termservice.ManagerOptions{})
		defer func() { _ = mgr.Close() }()

		info, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			Host:         host,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if info.Title != "pwsh" || host.lastSpec.Path != `C:\Program Files\PowerShell\7\pwsh.exe` || !slices.Equal(host.lastSpec.Args, []string{"-NoLogo"}) {
			t.Fatalf("unexpected windows shell: info=%+v spec=%+v", info, host.lastSpec)
		}
		for _, e := range host.lastSpec.Env {
			if strings.HasPrefix(e, "SHELL=") {
				t.Fatalf("Windows PTY must not inject Unix SHELL env: %v", host.lastSpec.Env)
			}
		}
	})

	t.Run("Confined remote Linux host resolves /bin/bash via LookPath and stamps SHELL", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		host := &fakeHost{
			info:         tools.HostInfo{OS: "linux", Shell: "/bin/bash"},
			env:          []string{"PATH=/usr/local/bin:/usr/bin:/bin"},
			confinedRoot: root,
			lookPaths:    map[string]string{"/bin/bash": "/bin/bash"},
		}
		mgr := termservice.NewManager(termservice.ManagerOptions{})
		defer func() { _ = mgr.Close() }()

		info, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			Host:         host,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if info.Title != "bash" || info.Shell != "bash" {
			t.Fatalf("unexpected info: %+v", info)
		}
		if host.lastSpec.Path != "/bin/bash" || !slices.Equal(host.lastSpec.Args, []string{"-l"}) {
			t.Fatalf("shell spec = %q %v, want /bin/bash [-l]", host.lastSpec.Path, host.lastSpec.Args)
		}
		if !slices.Contains(host.lastSpec.Env, "SHELL=/bin/bash") {
			t.Fatalf("expected SHELL=/bin/bash in env, got %v", host.lastSpec.Env)
		}
	})

	t.Run("Confined remote macOS host resolves /bin/zsh via LookPath", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		host := &fakeHost{
			info:         tools.HostInfo{OS: "darwin", Shell: "/bin/zsh"},
			env:          []string{"PATH=/opt/homebrew/bin:/usr/bin:/bin"},
			confinedRoot: root,
			lookPaths:    map[string]string{"/bin/zsh": "/bin/zsh"},
		}
		mgr := termservice.NewManager(termservice.ManagerOptions{})
		defer func() { _ = mgr.Close() }()

		info, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			Host:         host,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if info.Title != "zsh" || info.Shell != "zsh" {
			t.Fatalf("unexpected info: %+v", info)
		}
		if host.lastSpec.Path != "/bin/zsh" || !slices.Equal(host.lastSpec.Args, []string{"-l"}) {
			t.Fatalf("shell spec = %q %v, want /bin/zsh [-l]", host.lastSpec.Path, host.lastSpec.Args)
		}
		if !slices.Contains(host.lastSpec.Env, "SHELL=/bin/zsh") {
			t.Fatalf("expected SHELL=/bin/zsh in env, got %v", host.lastSpec.Env)
		}
	})

	t.Run("Skips nologin and false from info.Shell and env SHELL", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		host := &fakeHost{
			info:         tools.HostInfo{OS: "linux", Shell: "/usr/sbin/nologin"},
			env:          []string{"PATH=/usr/bin:/bin", "SHELL=/bin/false"},
			confinedRoot: root,
			lookPaths:    map[string]string{"/bin/bash": "/bin/bash"},
		}
		mgr := termservice.NewManager(termservice.ManagerOptions{})
		defer func() { _ = mgr.Close() }()

		info, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			Host:         host,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if info.Title != "bash" || host.lastSpec.Path != "/bin/bash" || !slices.Equal(host.lastSpec.Args, []string{"-l"}) {
			t.Fatalf("shell spec = %q %v (info=%+v), want /bin/bash [-l]", host.lastSpec.Path, host.lastSpec.Args, info)
		}
		if !slices.Contains(host.lastSpec.Env, "SHELL=/bin/bash") {
			t.Fatalf("expected SHELL=/bin/bash overriding /bin/false, got %v", host.lastSpec.Env)
		}
	})

	t.Run("Uses env SHELL when info.Shell is empty", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		host := &fakeHost{
			info:         tools.HostInfo{OS: "linux"},
			env:          []string{"PATH=/usr/bin:/bin", "SHELL=/usr/bin/zsh"},
			confinedRoot: root,
			lookPaths:    map[string]string{"/usr/bin/zsh": "/usr/bin/zsh"},
		}
		mgr := termservice.NewManager(termservice.ManagerOptions{})
		defer func() { _ = mgr.Close() }()

		info, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			Host:         host,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if info.Title != "zsh" || host.lastSpec.Path != "/usr/bin/zsh" || !slices.Equal(host.lastSpec.Args, []string{"-l"}) {
			t.Fatalf("shell spec = %q %v (info=%+v), want /usr/bin/zsh [-l]", host.lastSpec.Path, host.lastSpec.Args, info)
		}
		if !slices.Contains(host.lastSpec.Env, "SHELL=/usr/bin/zsh") {
			t.Fatalf("expected SHELL=/usr/bin/zsh in env, got %v", host.lastSpec.Env)
		}
	})

	t.Run("HasTerminal reports live workspace terminals without false positives", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		host := &fakeHost{
			info:         tools.HostInfo{OS: "linux", Shell: "/bin/bash"},
			confinedRoot: root,
			lookPaths:    map[string]string{"/bin/bash": "/bin/bash"},
		}
		mgr := termservice.NewManager(termservice.ManagerOptions{})
		defer func() { _ = mgr.Close() }()

		info, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			Host:         host,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if !mgr.HasTerminal(root, info.ID) {
			t.Fatalf("HasTerminal(%q, %q) = false, want true", root, info.ID)
		}
		if mgr.HasTerminal("other-ws", info.ID) {
			t.Fatalf("HasTerminal(other-ws, %q) = true, want false", info.ID)
		}
		if mgr.HasTerminal(root, "unknown-term") {
			t.Fatalf("HasTerminal(%q, unknown-term) = true, want false", root)
		}
	})
}

func TestCwdConfinementRejectsEscapes(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(root, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	host := &fakeHost{
		info:   tools.HostInfo{OS: "darwin", Shell: "/bin/sh"},
		statOK: map[string]bool{"/bin/sh": false},
	}
	mgr := termservice.NewManager(termservice.ManagerOptions{})
	defer func() { _ = mgr.Close() }()

	badCwds := []string{
		"../outside",
		"sub/../../outside",
		"/etc",
		"~/secret",
		`..\escape`,
		"C:/Windows",
		"escape",
		"sub\x00evil",
	}
	for _, cwd := range badCwds {
		var released atomic.Bool
		_, err := mgr.Create(context.Background(), termservice.CreateSpec{
			WorkspaceKey: root,
			Root:         root,
			CwdRel:       cwd,
			Host:         host,
			ReleaseHost:  func() { released.Store(true) },
		})
		if err == nil {
			t.Fatalf("cwd %q should be rejected", cwd)
		}
		if !released.Load() {
			t.Fatalf("cwd %q failure must release host lease", cwd)
		}
		if !errors.Is(err, termservice.ErrPermissionDenied) && !errors.Is(err, termservice.ErrInvalidArg) {
			t.Fatalf("cwd %q returned unexpected err: %v", cwd, err)
		}
	}

	// Valid workspace subdirectory succeeds.
	info, err := mgr.Create(context.Background(), termservice.CreateSpec{
		WorkspaceKey: root,
		Root:         root,
		CwdRel:       "sub",
		Host:         host,
	})
	if err != nil {
		t.Fatalf("valid subdir Create failed: %v", err)
	}
	if info.Cwd != "sub" {
		t.Fatalf("info.Cwd = %q, want sub", info.Cwd)
	}
}

func TestReplayRingSplitUTF8AndOrderedAttach(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	host := &fakeHost{
		info:   tools.HostInfo{OS: "linux", Shell: "/bin/sh"},
		statOK: map[string]bool{"/bin/sh": false},
	}
	mgr := termservice.NewManager(termservice.ManagerOptions{
		ReplayBytes: 32, // small ring to test wrap-around
	})
	defer func() { _ = mgr.Close() }()

	info, err := mgr.Create(context.Background(), termservice.CreateSpec{
		WorkspaceKey: root,
		Root:         root,
		Host:         host,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	pty := host.ptys[0]

	// Emit a 3-byte UTF-8 box-drawing character '─' (0xE2 0x94 0x80) split
	// across two reads, after overflowing the 32-byte ring.
	pty.emit([]byte(strings.Repeat("A", 30)))
	pty.emit([]byte{'B', 'C', 0xE2})
	pty.emit([]byte{0x94, 0x80})

	// Wait briefly for the reader goroutine to buffer those chunks.
	deadline := time.Now().Add(2 * time.Second)
	var attach termservice.AttachResult
	var liveBuf bytes.Buffer
	var liveMu sync.Mutex
	for time.Now().Before(deadline) {
		attach, err = mgr.Attach(root, info.ID, "conn-1", "sub-1", 0, 0, func(_ string, d []byte) {
			liveMu.Lock()
			liveBuf.Write(d)
			liveMu.Unlock()
		}, nil)
		if err != nil {
			t.Fatalf("Attach: %v", err)
		}
		if bytes.HasSuffix(attach.Replay, []byte{0xE2, 0x94, 0x80}) {
			break
		}
		_ = mgr.Detach(root, info.ID, "sub-1")
		time.Sleep(10 * time.Millisecond)
	}
	if len(attach.Replay) != 32 || !bytes.HasSuffix(attach.Replay, []byte("BC─")) {
		t.Fatalf("replay = %x (%q), want 32 bytes ending in BC─", attach.Replay, string(attach.Replay))
	}

	// Emit live output after attach and verify exact delivery + exit ordering.
	exitCh := make(chan termservice.Info, 1)
	_ = mgr.Detach(root, info.ID, "sub-1")
	_, err = mgr.Attach(root, info.ID, "conn-1", "sub-2", 40, 100, func(_ string, d []byte) {
		liveMu.Lock()
		liveBuf.Write(d)
		liveMu.Unlock()
	}, func(exitInfo termservice.Info) {
		exitCh <- exitInfo
	})
	if err != nil {
		t.Fatalf("re-Attach: %v", err)
	}
	pty.emit([]byte("final-line\r\n"))
	pty.finish(0)

	select {
	case exited := <-exitCh:
		if exited.Running || exited.ExitCode == nil || *exited.ExitCode != 0 {
			t.Fatalf("unexpected exit info: %+v", exited)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for exit event")
	}

	liveMu.Lock()
	gotLive := liveBuf.String()
	liveMu.Unlock()
	if !strings.Contains(gotLive, "final-line\r\n") {
		t.Fatalf("live output missing final-line before exit: %q", gotLive)
	}
}

func TestCreditBackpressureAndOrphanGraceReap(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	host := &fakeHost{
		info:   tools.HostInfo{OS: "linux", Shell: "/bin/sh"},
		statOK: map[string]bool{"/bin/sh": false},
	}
	var released atomic.Bool
	mgr := termservice.NewManager(termservice.ManagerOptions{
		CreditBytes: 16,
		OrphanGrace: 80 * time.Millisecond,
	})
	defer func() { _ = mgr.Close() }()

	info, err := mgr.Create(context.Background(), termservice.CreateSpec{
		WorkspaceKey: root,
		Root:         root,
		Host:         host,
		OwnerConnID:  "conn-A",
		ReleaseHost:  func() { released.Store(true) },
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	pty := host.ptys[0]

	received := make(chan []byte, 16)
	_, err = mgr.Attach(root, info.ID, "conn-A", "sub-A", 0, 0, func(_ string, d []byte) {
		received <- d
	}, nil)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}

	// Exhaust the 16-byte credit window.
	pty.emit([]byte("0123456789abcdef"))
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("did not receive first chunk")
	}

	// Queue a second chunk; reader should remain paused until Ack arrives.
	pty.emit([]byte("AFTER_ACK"))
	select {
	case d := <-received:
		t.Fatalf("expected backpressure pause before Ack, got %q", string(d))
	case <-time.After(40 * time.Millisecond):
	}

	if err := mgr.Ack(root, info.ID, "sub-A", 16); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	select {
	case d := <-received:
		if string(d) != "AFTER_ACK" {
			t.Fatalf("got %q, want AFTER_ACK", string(d))
		}
	case <-time.After(time.Second):
		t.Fatal("did not resume after Ack")
	}

	// Disconnect owner without graceful kill -> orphan grace timer reaps PTY and releases host.
	mgr.DetachConn("conn-A")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pty.killed.Load() && released.Load() && mgr.ActiveCount() == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("orphan terminal not reaped: killed=%v released=%v active=%d", pty.killed.Load(), released.Load(), mgr.ActiveCount())
}

func TestCapsAndHostDisconnect(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	host := &fakeHost{
		info:   tools.HostInfo{OS: "linux", Shell: "/bin/sh"},
		statOK: map[string]bool{"/bin/sh": false},
	}
	mgr := termservice.NewManager(termservice.ManagerOptions{
		MaxPerWorkspace: 2,
		MaxTotal:        4,
	})
	defer func() { _ = mgr.Close() }()

	hostDone := make(chan struct{})
	t1, err := mgr.Create(context.Background(), termservice.CreateSpec{
		WorkspaceKey: root,
		Root:         root,
		Host:         host,
		HostDone:     hostDone,
		OwnerConnID:  "conn-1",
	})
	if err != nil {
		t.Fatalf("Create 1: %v", err)
	}
	t2, err := mgr.Create(context.Background(), termservice.CreateSpec{
		WorkspaceKey: root,
		Root:         root,
		Host:         host,
		OwnerConnID:  "conn-1",
	})
	if err != nil {
		t.Fatalf("Create 2: %v", err)
	}
	if _, err := mgr.Create(context.Background(), termservice.CreateSpec{
		WorkspaceKey: root,
		Root:         root,
		Host:         host,
	}); !errors.Is(err, termservice.ErrLimitReached) {
		t.Fatalf("Create 3 err = %v, want ErrLimitReached", err)
	}

	// Simulate SSH transport drop on t1.
	exitCh := make(chan termservice.Info, 1)
	if _, err := mgr.Attach(root, t1.ID, "conn-1", "s1", 0, 0, nil, func(info termservice.Info) {
		exitCh <- info
	}); err != nil {
		t.Fatalf("Attach t1: %v", err)
	}
	close(hostDone)
	select {
	case ex := <-exitCh:
		if ex.ExitReason != "disconnected" {
			t.Fatalf("ExitReason = %q, want disconnected", ex.ExitReason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for disconnected exit")
	}

	// Graceful app quit via KillConn terminates remaining owned terminal t2 immediately.
	mgr.KillConn("conn-1")
	if !host.ptys[1].killed.Load() {
		t.Fatalf("expected KillConn to kill %s immediately", t2.ID)
	}
	if mgr.ActiveCount() != 0 {
		t.Fatalf("ActiveCount = %d, want 0", mgr.ActiveCount())
	}
}

func TestAckOverflowAndExitedEviction(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	host := &fakeHost{
		info:   tools.HostInfo{OS: "linux", Shell: "/bin/sh"},
		statOK: map[string]bool{"/bin/sh": false},
	}
	mgr := termservice.NewManager(termservice.ManagerOptions{
		CreditBytes: 16,
		OrphanGrace: 20 * time.Millisecond,
	})
	defer func() { _ = mgr.Close() }()

	info, err := mgr.Create(context.Background(), termservice.CreateSpec{
		WorkspaceKey: root,
		Root:         root,
		Host:         host,
		OwnerConnID:  "conn-A",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	gotCh := make(chan []byte, 4)
	exitCh := make(chan termservice.Info, 1)
	if _, err := mgr.Attach(root, info.ID, "conn-A", "sub-A", 0, 0, func(_ string, d []byte) {
		gotCh <- d
	}, func(ex termservice.Info) {
		exitCh <- ex
	}); err != nil {
		t.Fatalf("Attach: %v", err)
	}

	// Malicious huge Ack must clamp cleanly without signed integer overflow.
	if err := mgr.Ack(root, info.ID, "sub-A", math.MaxInt); err != nil {
		t.Fatalf("Ack(MaxInt): %v", err)
	}
	host.ptys[0].emit([]byte("still-flowing"))
	select {
	case chunk := <-gotCh:
		if string(chunk) != "still-flowing" {
			t.Fatalf("got %q, want still-flowing", string(chunk))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ack(MaxInt) overflowed credit and stalled output")
	}

	// Natural exit leaves exited entry visible until owner disconnects.
	host.ptys[0].finish(0)
	select {
	case <-exitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for natural exit")
	}
	if len(mgr.List(root)) != 1 {
		t.Fatalf("expected exited terminal to stay listed while owner connected")
	}
	mgr.DetachConn("conn-A")
	if got := mgr.List(root); len(got) != 0 {
		t.Fatalf("expected exited terminal evicted after owner disconnect, got %d", len(got))
	}
}
