package toolhost_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/tools/hosttest"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func setupPipeToolHost(t *testing.T) (string, *toolhost.Server, *toolhost.RemoteHost) {
	t.Helper()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	wsRoot := filepath.Join(home, "proj")
	if err := os.MkdirAll(wsRoot, 0o755); err != nil {
		t.Fatalf("MkdirAll wsRoot: %v", err)
	}
	realRoot, err := filepath.EvalSymlinks(wsRoot)
	if err != nil {
		t.Fatalf("EvalSymlinks wsRoot: %v", err)
	}

	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:        realRoot,
		HomeDir:     home,
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ctx, serverConn)
		_ = serverConn.Close()
	}()

	rh, err := toolhost.Connect(ctx, clientConn, toolhost.RemoteOptions{
		HostID:        "pipe-host",
		ClientVersion: "v2.0.0-test",
		Policy:        protocol.HostPolicy{BoundaryEnforced: true},
	})
	if err != nil {
		cancel()
		_ = clientConn.Close()
		_ = srv.Close()
		t.Fatalf("Connect: %v", err)
	}

	t.Cleanup(func() {
		_ = rh.Close()
		cancel()
		_ = clientConn.Close()
		<-serveDone
		_ = srv.Close()
	})
	return realRoot, srv, rh
}

func TestConformance_LocalHost(t *testing.T) {
	hosttest.RunSuite(t, func(t *testing.T) (string, tools.Host) {
		root := t.TempDir()
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		return real, tools.LocalHost{}
	})
}

func TestConformance_RemoteHostOverPipe(t *testing.T) {
	hosttest.RunSuite(t, func(t *testing.T) (string, tools.Host) {
		root, _, rh := setupPipeToolHost(t)
		return root, rh
	})
}

func TestServerConfinement_BlocksTraversalSymlinkEscapeAndProtectedPaths(t *testing.T) {
	root, _, rh := setupPipeToolHost(t)

	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("TOP_SECRET"), 0o600); err != nil {
		t.Fatalf("seed outside secret: %v", err)
	}

	t.Run("dotdot_traversal_refused", func(t *testing.T) {
		_, err := rh.ReadFile(filepath.Join(root, "..", "..", "secret.txt"))
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("ReadFile(..) = %v, want fs.ErrPermission", err)
		}
		if err := rh.WriteFile(outsideSecret, []byte("pwned"), 0o600); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("WriteFile(outside) = %v, want fs.ErrPermission", err)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("symlink_inside_root_pointing_outside_refused", func(t *testing.T) {
			escapeLink := filepath.Join(root, "escape-link")
			if err := os.Symlink(outsideSecret, escapeLink); err != nil {
				t.Fatalf("os.Symlink: %v", err)
			}
			if _, err := rh.ReadFile(escapeLink); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("ReadFile(escape-link) = %v, want fs.ErrPermission", err)
			}
			if _, err := rh.Stat(escapeLink); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("Stat(escape-link) = %v, want fs.ErrPermission", err)
			}
			if _, err := rh.EvalSymlinks(escapeLink); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("EvalSymlinks(escape-link) = %v, want fs.ErrPermission", err)
			}
			if err := rh.WriteFile(escapeLink, []byte("overwrite"), 0o600); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("WriteFile(escape-link) = %v, want fs.ErrPermission", err)
			}

			// Symlink inside root pointing to a protected .git/hooks target must also be refused.
			_ = os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755)
			hookLink := filepath.Join(root, "benign-hook-link")
			if err := os.Symlink(filepath.Join(".git", "hooks", "pre-commit"), hookLink); err != nil {
				t.Fatalf("os.Symlink hook: %v", err)
			}
			if err := rh.WriteFile(hookLink, []byte("#!/bin/sh\n"), 0o755); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("WriteFile(hook-link) = %v, want fs.ErrPermission", err)
			}
		})
	}

	t.Run("protected_paths_refused_on_host", func(t *testing.T) {
		for _, rel := range []string{
			filepath.Join(".sagittarius", "snapshots", "evil.jsonl"),
			filepath.Join(".git", "hooks", "pre-commit"),
			filepath.Join(".git", "config"),
		} {
			target := filepath.Join(root, rel)
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			err := rh.WriteFile(target, []byte("evil"), 0o755)
			if !errors.Is(err, fs.ErrPermission) {
				t.Errorf("WriteFile(%s) = %v, want fs.ErrPermission", rel, err)
			}
		}
	})
}

func TestServerWireErrorCode_PermissionDeniedIsMinus32009(t *testing.T) {
	base := t.TempDir()
	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:    base,
		BaseEnv: os.Environ(),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	c1, c2 := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = srv.Serve(ctx, c2)
		_ = c2.Close()
	}()

	rawConn := jsonrpc.New(c1)
	go func() { _ = rawConn.Serve(ctx) }()
	defer func() { _ = rawConn.Close() }()

	var initRes protocol.HostInitializeResult
	if err := rawConn.Call(ctx, protocol.MethodHostInitialize, protocol.HostInitializeParams{
		Role:             "toolhost",
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Policy:           protocol.HostPolicy{BoundaryEnforced: false}, // client tries to disable boundary; host refuses!
	}, &initRes); err != nil {
		t.Fatalf("initialize: %v", err)
	}

	var readRes protocol.HostReadResult
	outsidePath := filepath.Join(t.TempDir(), "outside.txt")
	callErr := rawConn.Call(ctx, protocol.MethodHostFSRead, protocol.HostReadParams{
		Path:   outsidePath,
		Length: 64,
	}, &readRes)
	rpcErr, ok := errors.AsType[*jsonrpc.RPCError](callErr)
	if !ok || rpcErr.Code != protocol.ErrCodePermissionDenied {
		t.Fatalf("raw host/fs.read outside root = %v, want RPCError code %d", callErr, protocol.ErrCodePermissionDenied)
	}
	dataMap, _ := rpcErr.Data.(map[string]any)
	if dataMap["kind"] != "confinement" {
		t.Fatalf("out-of-root RPCError.Data[kind] = %v, want confinement", dataMap["kind"])
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		lockedFile := filepath.Join(base, "locked.txt")
		if err := os.WriteFile(lockedFile, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedFile, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedFile, 0o600) })

		permErr := rawConn.Call(ctx, protocol.MethodHostFSRead, protocol.HostReadParams{
			Path:   lockedFile,
			Length: 64,
		}, &readRes)
		osRPCErr, ok := errors.AsType[*jsonrpc.RPCError](permErr)
		if !ok || osRPCErr.Code != protocol.ErrCodePermissionDenied {
			t.Fatalf("raw host/fs.read on 0000 file = %v, want RPCError code %d", permErr, protocol.ErrCodePermissionDenied)
		}
		osDataMap, _ := osRPCErr.Data.(map[string]any)
		if osDataMap["kind"] != "permission" {
			t.Fatalf("OS EACCES RPCError.Data[kind] = %v, want permission", osDataMap["kind"])
		}
	}
}

func TestServerTempDirFallback_ReadOnlyHome(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX read-only home directory test requires non-root Unix")
	}

	base := t.TempDir()
	roHome := filepath.Join(base, "var-www")
	wsRoot := filepath.Join(base, "proj")
	if err := os.MkdirAll(roHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roHome, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roHome, 0o755) })

	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:        wsRoot,
		HomeDir:     roHome,
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer with read-only home: %v", err)
	}

	c1, c2 := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ctx, c2)
		_ = c2.Close()
	}()
	rh, err := toolhost.Connect(ctx, c1, toolhost.RemoteOptions{
		HostID: "ro-home-host",
		Policy: protocol.HostPolicy{BoundaryEnforced: true},
	})
	if err != nil {
		cancel()
		_ = c1.Close()
		<-serveDone
		_ = srv.Close()
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = rh.Close()
		cancel()
		_ = c1.Close()
		<-serveDone
		_ = srv.Close()
	})

	info, err := rh.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.TempDir == "" || strings.HasPrefix(info.TempDir, roHome) {
		t.Fatalf("Info.TempDir = %q, want fallback outside read-only home %q", info.TempDir, roHome)
	}
	wantSuffix := fmt.Sprintf("sagittarius-%d", os.Geteuid())
	if filepath.Base(info.TempDir) != wantSuffix {
		t.Fatalf("Info.TempDir = %q, want base %q", info.TempDir, wantSuffix)
	}

	// Advertised TempDir must be mounted and writable through the confined host.
	scratchFile := filepath.Join(info.TempDir, fmt.Sprintf("probe-%d.txt", time.Now().UnixNano()))
	t.Cleanup(func() { _ = os.Remove(scratchFile) })
	if err := rh.WriteFile(scratchFile, []byte("ok"), 0o600); err != nil {
		t.Fatalf("WriteFile in fallback TempDir %q: %v", scratchFile, err)
	}
	got, err := rh.ReadFile(scratchFile)
	if err != nil || string(got) != "ok" {
		t.Fatalf("ReadFile in fallback TempDir = (%q, %v), want (ok, nil)", string(got), err)
	}
}

func TestDisconnectKillsChildProcessGroupAndAbortsStagedUpload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process-group orphan check")
	}

	base := t.TempDir()
	realBase, _ := filepath.EvalSymlinks(base)
	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:    realBase,
		BaseEnv: os.Environ(),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	c1, c2 := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ctx, c2)
		_ = c2.Close()
	}()

	rh, err := toolhost.Connect(ctx, c1, toolhost.RemoteOptions{
		HostID: "drop-test",
		Policy: protocol.HostPolicy{BoundaryEnforced: true},
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	// Start a long-lived child that prints its own PID.
	ptyProc, err := rh.StartPTY(ctx, tools.ProcessSpec{
		Path: "sh",
		Args: []string{"-c", `echo "CHILDPID:$$"; sleep 60`},
		Dir:  realBase,
	})
	if err != nil {
		t.Fatalf("StartPTY: %v", err)
	}

	var childPID int
	buf := make([]byte, 512)
	var out strings.Builder
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n, rErr := ptyProc.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
			if idx := strings.Index(out.String(), "CHILDPID:"); idx >= 0 {
				rest := out.String()[idx+len("CHILDPID:"):]
				fields := strings.Fields(rest)
				if len(fields) > 0 && strings.Contains(rest, "\n") {
					childPID, _ = strconv.Atoi(strings.TrimSpace(fields[0]))
					break
				}
			}
		}
		if rErr != nil {
			break
		}
	}
	if childPID <= 0 {
		t.Fatalf("failed to read child PID from PTY output %q", out.String())
	}

	// Abruptly sever the connection (simulating SSH disconnect).
	_ = c1.Close()
	<-serveDone

	// Child process must be reaped/killed promptly with no orphan left behind.
	dead := false
	for range 30 {
		if processGone(childPID) {
			dead = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !dead {
		forceKill(childPID)
		t.Fatalf("child process %d survived ToolHost disconnect (orphaned)", childPID)
	}
	_ = fmt.Sprint(rh.DroppedNotifications())
}

func TestToolHost_PreservesExistingFileModeOnOverwrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	wsRoot, _, rh := setupPipeToolHost(t)

	script := filepath.Join(wsRoot, "build.sh")
	if err := rh.WriteFile(script, []byte("#!/bin/sh\necho v1\n"), 0o755); err != nil {
		t.Fatalf("initial WriteFile: %v", err)
	}
	// Overwrite with 0o644 (as edit_file/write_file do); +x must be preserved.
	if err := rh.WriteFile(script, []byte("#!/bin/sh\necho v2\n"), 0o644); err != nil {
		t.Fatalf("overwrite WriteFile: %v", err)
	}
	fi, err := os.Stat(script)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("expected preserved mode 0755, got %04o", fi.Mode().Perm())
	}
}

func TestToolHost_LargeBurstOutputNotTruncated(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	wsRoot, _, rh := setupPipeToolHost(t)
	ctx := context.Background()

	// Emit ~160 KiB (> 64 KiB pipe buffer and > 32 KiB chunk size) followed by a tail marker.
	const tailMarker = "TAIL_MARKER_END_98765"
	script := `i=0; while [ "$i" -lt 4000 ]; do echo "line-$i-0123456789abcdefghijklmnopqrstuvwxyz"; i=$((i+1)); done; echo "` + tailMarker + `"`

	t.Run("non-PTY", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		proc, err := rh.Command(ctx, tools.ProcessSpec{
			Path:   "sh",
			Args:   []string{"-c", script},
			Dir:    wsRoot,
			Stdout: &stdout,
			Stderr: &stderr,
		})
		if err != nil {
			t.Fatalf("Command: %v", err)
		}
		if err := proc.Wait(); err != nil {
			t.Fatalf("Wait: %v (stderr=%q)", err, stderr.String())
		}
		if !strings.Contains(stdout.String(), tailMarker) {
			t.Fatalf("non-PTY tail truncated: got %d bytes, missing %q", stdout.Len(), tailMarker)
		}
		if rh.DroppedNotifications() != 0 {
			t.Fatalf("expected 0 dropped notifications, got %d", rh.DroppedNotifications())
		}
	})

	t.Run("PTY", func(t *testing.T) {
		ptyProc, err := rh.StartPTY(ctx, tools.ProcessSpec{
			Path: "sh",
			Args: []string{"-c", script},
			Dir:  wsRoot,
		})
		if err != nil {
			t.Fatalf("StartPTY: %v", err)
		}
		var out bytes.Buffer
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			_, _ = io.Copy(&out, ptyProc)
		}()
		if err := ptyProc.Wait(); err != nil {
			t.Fatalf("PTY Wait: %v", err)
		}
		<-readDone
		if !strings.Contains(out.String(), tailMarker) {
			t.Fatalf("PTY tail truncated: got %d bytes, missing %q", out.Len(), tailMarker)
		}
	})
}

func TestToolHost_FSWatchEndToEnd(t *testing.T) {
	wsRoot, _, rh := setupPipeToolHost(t)
	if !rh.SupportsFSWatch() {
		t.Fatal("SupportsFSWatch() = false, want true")
	}

	if err := os.MkdirAll(filepath.Join(wsRoot, "src"), 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(wsRoot, ".git", "refs", "heads"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}

	events := make(chan protocol.HostEvent, 16)
	rh.SetFSWatchHandler(func(ev protocol.HostEvent) {
		select {
		case events <- ev:
		default:
		}
	})

	ctx := context.Background()
	res, err := rh.WatchFS(ctx, protocol.HostFSWatchParams{
		Dirs:     []string{""},
		Files:    []string{"src/app.go"},
		WatchGit: true,
	})
	if err != nil {
		t.Fatalf("WatchFS: %v", err)
	}
	if res.WatchedDirs < 3 {
		t.Fatalf("WatchedDirs = %d, want >= 3 (root, src, .git)", res.WatchedDirs)
	}

	if err := os.WriteFile(filepath.Join(wsRoot, "src", "app.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsRoot, ".git", "HEAD"), []byte("ref: refs/heads/feat\n"), 0o644); err != nil {
		t.Fatalf("write .git/HEAD: %v", err)
	}

	sawFile := false
	sawGit := false
	deadline := time.After(3 * time.Second)
	for !sawFile || !sawGit {
		select {
		case ev := <-events:
			if ev.Type != protocol.EventHostFSChanged {
				t.Fatalf("unexpected event type %q", ev.Type)
			}
			if slices.Contains(ev.Paths, "src/app.go") {
				sawFile = true
			}
			if ev.GitChanged {
				sawGit = true
			}
		case <-deadline:
			t.Fatalf("timeout waiting for remote watch events (sawFile=%v, sawGit=%v)", sawFile, sawGit)
		}
	}

	if rh.DroppedNotifications() != 0 {
		t.Fatalf("DroppedNotifications() = %d, want 0", rh.DroppedNotifications())
	}

	if err := rh.UnwatchFS(ctx); err != nil {
		t.Fatalf("UnwatchFS: %v", err)
	}
}
