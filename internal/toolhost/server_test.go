package toolhost_test

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func setupPipeToolHostWithPolicy(t *testing.T, policy protocol.HostPolicy) (string, *toolhost.RemoteHost) {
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
		HostID:        "pipe-host-policy",
		ClientVersion: "v2.0.0-test",
		Policy:        policy,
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
	return realRoot, rh
}

func assertPermDeniedErr(t *testing.T, op string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s succeeded, want permission denied error", op)
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("%s err = %v, want errors.Is(..., fs.ErrPermission)", op, err)
	}
	if rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err); !ok || rpcErr.Code != protocol.ErrCodePermissionDenied {
		t.Fatalf("%s RPCError = %v, want code %d", op, err, protocol.ErrCodePermissionDenied)
	}
}

func TestWalkAndSymbolsFindRejectSymlinkEscapesAndProtectedMetadata(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink confinement test")
	}
	t.Parallel()

	wsRoot, rh := setupPipeToolHostWithPolicy(t, protocol.HostPolicy{
		BoundaryEnforced: true,
		ProjectDirName:   ".agent",
	})
	ctx := context.Background()

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.go")
	if err := os.WriteFile(outsideFile, []byte("package secret\n\nfunc OutsideLeakedSymbol() {}\n"), 0o600); err != nil {
		t.Fatalf("seed outside file: %v", err)
	}

	const tid = "t-0123456789abcdef0123456789abcdef"
	for _, seed := range []struct {
		rel  string
		body string
	}{
		{"pkg/valid.go", "package pkg\n\nfunc ValidWorkspaceSymbol() {}\n"},
		{".agent/settings.json", `{"mode":"agent"}`},
		{".agent/snapshots/snap.go", "package snap\n\nfunc CustomSnapshotSecret() {}\n"},
		{".agent/trash/" + tid + "/trashed.go", "package trash\n\nfunc CustomTrashSecret() {}\n"},
		{".sagittarius/snapshots/legacy.go", "package snap\n\nfunc DefaultSnapshotSecret() {}\n"},
	} {
		abs := filepath.Join(wsRoot, filepath.FromSlash(seed.rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(seed.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Plant escaping and protected-metadata symlinks inside the workspace.
	links := map[string]string{
		"outside_dir_link":      outsideDir,
		"outside_file_link.go":  outsideFile,
		"custom_snap_dir_link":  filepath.Join(".agent", "snapshots"),
		"custom_snap_file.go":   filepath.Join(".agent", "snapshots", "snap.go"),
		"custom_trash_dir_link": filepath.Join(".agent", "trash"),
		"default_snap_dir_link": filepath.Join(".sagittarius", "snapshots"),
		"valid_pkg_link":        "pkg",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(wsRoot, name)); err != nil {
			t.Fatalf("Symlink(%s -> %s): %v", name, target, err)
		}
	}

	rejectedTargets := []string{
		filepath.Join(wsRoot, "outside_dir_link"),
		filepath.Join(wsRoot, "outside_file_link.go"),
		filepath.Join(wsRoot, "custom_snap_dir_link"),
		filepath.Join(wsRoot, "custom_snap_file.go"),
		filepath.Join(wsRoot, "custom_trash_dir_link"),
		filepath.Join(wsRoot, "default_snap_dir_link"),
		filepath.Join(wsRoot, ".agent", "snapshots"),
		filepath.Join(wsRoot, ".agent", "trash"),
		filepath.Join(wsRoot, ".sagittarius", "snapshots"),
	}

	for _, bad := range rejectedTargets {
		_, wErr := rh.WalkFiles(ctx, bad, nil, 100)
		assertPermDeniedErr(t, "WalkFiles("+bad+")", wErr)

		_, _, _, sErr := rh.FindSymbols(ctx, bad, "", "definition", 50)
		assertPermDeniedErr(t, "FindSymbols("+bad+")", sErr)
	}

	// Walking the workspace root must include valid files while omitting
	// escaping symlinks and custom/default trash & snapshots trees.
	walked, err := rh.WalkFiles(ctx, wsRoot, nil, 200)
	if err != nil {
		t.Fatalf("WalkFiles(wsRoot): %v", err)
	}
	if !slices.Contains(walked, "pkg/valid.go") || !slices.Contains(walked, ".agent/settings.json") {
		t.Fatalf("WalkFiles(wsRoot) missing expected workspace files: %v", walked)
	}
	for _, p := range walked {
		if strings.HasPrefix(p, ".agent/snapshots") ||
			strings.HasPrefix(p, ".agent/trash") ||
			strings.HasPrefix(p, ".sagittarius/snapshots") ||
			p == "outside_dir_link" ||
			p == "outside_file_link.go" ||
			p == "custom_snap_dir_link" ||
			p == "custom_snap_file.go" ||
			p == "custom_trash_dir_link" ||
			p == "default_snap_dir_link" {
			t.Fatalf("WalkFiles(wsRoot) leaked forbidden entry %q (all=%v)", p, walked)
		}
	}

	// Walking an intra-workspace symlink to a valid directory remains permitted.
	validLinkWalk, err := rh.WalkFiles(ctx, filepath.Join(wsRoot, "valid_pkg_link"), nil, 50)
	if err != nil {
		t.Fatalf("WalkFiles(valid_pkg_link): %v", err)
	}
	if !slices.Equal(validLinkWalk, []string{"valid.go"}) {
		t.Fatalf("WalkFiles(valid_pkg_link) = %v, want [valid.go]", validLinkWalk)
	}

	info, err := rh.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.HasRg {
		_, tags, _, err := rh.FindSymbols(ctx, wsRoot, "", "definition", 100)
		if err != nil {
			t.Fatalf("FindSymbols(wsRoot): %v", err)
		}
		var names []string
		for _, tg := range tags {
			names = append(names, tg.Name)
		}
		if !slices.Contains(names, "ValidWorkspaceSymbol") {
			t.Fatalf("FindSymbols(wsRoot) missing ValidWorkspaceSymbol: %v", names)
		}
		for _, forbiddenSym := range []string{
			"OutsideLeakedSymbol",
			"CustomSnapshotSecret",
			"CustomTrashSecret",
			"DefaultSnapshotSecret",
		} {
			if slices.Contains(names, forbiddenSym) {
				t.Fatalf("FindSymbols(wsRoot) leaked forbidden symbol %q (all=%v)", forbiddenSym, names)
			}
		}
	}
}
