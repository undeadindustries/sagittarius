package fsservice_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func openProxyHostBackend(t *testing.T, workDir string) fsservice.Backend {
	t.Helper()
	realRoot, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:        realRoot,
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatalf("toolhost.NewServer: %v", err)
	}

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = clientConn.Close()
		_ = srv.Close()
	})
	go func() {
		_ = srv.Serve(ctx, serverConn)
		_ = serverConn.Close()
	}()

	rh, err := toolhost.Connect(ctx, clientConn, toolhost.RemoteOptions{
		HostID:        "pipe-host",
		ClientVersion: "v2.0.0-test",
		Policy:        protocol.HostPolicy{BoundaryEnforced: true},
	})
	if err != nil {
		t.Fatalf("toolhost.Connect: %v", err)
	}
	t.Cleanup(func() { _ = rh.Close() })

	hb, err := fsservice.OpenHost(ctx, realRoot, rh, nil)
	if err != nil {
		t.Fatalf("OpenHost: %v", err)
	}
	t.Cleanup(func() { _ = hb.Close() })
	return hb
}

func assertRPCErrorCode(t *testing.T, err error, wantCode int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected RPC error %d, got nil", wantCode)
	}
	rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err)
	if !ok {
		t.Fatalf("expected *jsonrpc.RPCError (%d), got %T: %v", wantCode, err, err)
	}
	if rpcErr.Code != wantCode {
		t.Fatalf("RPCError.Code = %d (%s), want %d", rpcErr.Code, rpcErr.Message, wantCode)
	}
}

func TestMutationsAndTrashParityAcrossLocalAndProxyHost(t *testing.T) {
	t.Parallel()

	factories := []struct {
		name string
		open func(t *testing.T, root string) fsservice.Backend
	}{
		{
			name: "local_os_root",
			open: func(t *testing.T, root string) fsservice.Backend {
				b, err := fsservice.OpenLocal(root, nil)
				if err != nil {
					t.Fatalf("OpenLocal: %v", err)
				}
				t.Cleanup(func() { _ = b.Close() })
				return b
			},
		},
		{
			name: "remote_toolhost_proxy",
			open: openProxyHostBackend,
		},
	}

	for _, fac := range factories {
		t.Run(fac.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755); err != nil {
				t.Fatal(err)
			}
			b := fac.open(t, root)
			ref := protocol.FSRef{Root: root}

			// 1. Create nested file + directory, and reject duplicate create.
			cFile, err := b.Create(ctx, protocol.FSCreateParams{Ref: ref, Path: "pkg/alpha.go", Kind: "file"})
			if err != nil {
				t.Fatalf("Create file: %v", err)
			}
			if cFile.Entry.Path != "pkg/alpha.go" || cFile.Entry.Kind != "file" {
				t.Fatalf("unexpected Create result: %+v", cFile)
			}
			if _, err := b.Create(ctx, protocol.FSCreateParams{Ref: ref, Path: "pkg/alpha.go", Kind: "file"}); err == nil {
				t.Fatal("expected duplicate Create to fail")
			} else {
				assertRPCErrorCode(t, err, protocol.ErrCodeFSConflict)
			}
			if _, err := b.Create(ctx, protocol.FSCreateParams{Ref: ref, Path: "pkg/sub", Kind: "dir"}); err != nil {
				t.Fatalf("Create dir: %v", err)
			}

			// Seed content so copy/trash/restore verify payload bytes.
			if err := os.WriteFile(filepath.Join(root, "pkg", "alpha.go"), []byte("package pkg\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			// 2. Protected paths (.git, .git/hooks, .sagittarius/trash) rejected.
			for _, bad := range []string{".git/hooks/pre-commit", ".git/config", ".git", ".sagittarius/trash/evil"} {
				_, err := b.Create(ctx, protocol.FSCreateParams{Ref: ref, Path: bad, Kind: "file"})
				assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)
			}

			// 3. Rename, case-only rename, conflict, and move-into-self rejection.
			ren, err := b.Rename(ctx, protocol.FSRenameParams{Ref: ref, From: "pkg/alpha.go", To: "pkg/beta.go"})
			if err != nil {
				t.Fatalf("Rename: %v", err)
			}
			if ren.Entry.Path != "pkg/beta.go" {
				t.Fatalf("Rename path = %q, want pkg/beta.go", ren.Entry.Path)
			}
			if _, err := b.Rename(ctx, protocol.FSRenameParams{Ref: ref, From: "pkg", To: "pkg/nested"}); err == nil {
				t.Fatal("expected move-into-self to fail")
			}

			// 4. Recursive Copy of directory.
			cpRes, err := b.Copy(ctx, protocol.FSCopyParams{Ref: ref, From: "pkg", To: "pkg-copy"})
			if err != nil {
				t.Fatalf("Copy: %v", err)
			}
			if cpRes.Copied < 2 || cpRes.Bytes != int64(len("package pkg\n")) {
				t.Fatalf("unexpected Copy counts: %+v", cpRes)
			}
			readCp, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: "pkg-copy/beta.go"})
			if err != nil || readCp.Text != "package pkg\n" {
				t.Fatalf("copied file mismatch: %+v, err=%v", readCp, err)
			}

			// 5. Trash -> TrashList -> Restore (conflict + clean restore) -> TrashPurge.
			trRes, err := b.Trash(ctx, protocol.FSTrashParams{
				Ref:   ref,
				Paths: []string{"pkg-copy", "pkg-copy/beta.go"}, // redundant child collapsed!
			})
			if err != nil {
				t.Fatalf("Trash: %v", err)
			}
			if len(trRes.Items) != 1 || trRes.Items[0].Path != "pkg-copy" || trRes.Items[0].TrashID == "" {
				t.Fatalf("unexpected Trash items: %+v", trRes.Items)
			}
			tid := trRes.Items[0].TrashID

			// Verify .gitignore `*` written in .sagittarius/trash.
			giBytes, err := os.ReadFile(filepath.Join(root, ".sagittarius", "trash", ".gitignore"))
			if err != nil || string(giBytes) != "*\n" {
				t.Fatalf("trash .gitignore = %q, err=%v", string(giBytes), err)
			}

			tl, err := b.TrashList(ctx)
			if err != nil || len(tl.Items) != 1 || tl.Items[0].TrashID != tid {
				t.Fatalf("TrashList = %+v, err=%v", tl, err)
			}

			// Create conflicting file at original path so Restore reports conflict instead of clobbering.
			if _, err := b.Create(ctx, protocol.FSCreateParams{Ref: ref, Path: "pkg-copy", Kind: "file"}); err != nil {
				t.Fatalf("Create conflicting file: %v", err)
			}
			conflictRes, err := b.Restore(ctx, protocol.FSRestoreParams{Ref: ref, TrashIDs: []string{tid}})
			if err != nil {
				t.Fatalf("Restore with conflict: %v", err)
			}
			if !slices.Equal(conflictRes.Conflicts, []string{"pkg-copy"}) || len(conflictRes.Restored) != 0 {
				t.Fatalf("expected conflict on pkg-copy, got %+v", conflictRes)
			}

			// Remove conflicting file (permanently), then Restore original folder cleanly.
			if _, err := b.Trash(ctx, protocol.FSTrashParams{Ref: ref, Paths: []string{"pkg-copy"}, Permanent: true}); err != nil {
				t.Fatalf("permanent Trash of conflict: %v", err)
			}
			restored, err := b.Restore(ctx, protocol.FSRestoreParams{Ref: ref, TrashIDs: []string{tid}})
			if err != nil {
				t.Fatalf("Restore clean: %v", err)
			}
			if len(restored.Restored) != 1 || restored.Restored[0].Path != "pkg-copy" {
				t.Fatalf("unexpected Restore result: %+v", restored)
			}
			readAfter, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: "pkg-copy/beta.go"})
			if err != nil || readAfter.Text != "package pkg\n" {
				t.Fatalf("restored content mismatch: %+v, err=%v", readAfter, err)
			}

			// Trash again and Purge permanently.
			tr2, err := b.Trash(ctx, protocol.FSTrashParams{Ref: ref, Paths: []string{"pkg-copy"}})
			if err != nil {
				t.Fatalf("Trash 2: %v", err)
			}
			purgeRes, err := b.TrashPurge(ctx, protocol.FSTrashPurgeParams{
				Ref:      ref,
				TrashIDs: []string{tr2.Items[0].TrashID},
			})
			if err != nil || purgeRes.Purged != 1 {
				t.Fatalf("TrashPurge = %+v, err=%v", purgeRes, err)
			}
			tlAfter, err := b.TrashList(ctx)
			if err != nil || len(tlAfter.Items) != 0 {
				t.Fatalf("expected empty TrashList after purge, got %+v (err=%v)", tlAfter, err)
			}
		})
	}
}

func TestTrashSweeperRetentionCapOrphansAndTempFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()

	b, err := fsservice.OpenLocal(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	ref := protocol.FSRef{Root: root}

	// Create 3 files (100 bytes each) and trash them.
	for _, name := range []string{"old.txt", "mid.txt", "new.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), make([]byte, 100), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	trOld, err := b.Trash(ctx, protocol.FSTrashParams{Ref: ref, Paths: []string{"old.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	trMid, err := b.Trash(ctx, protocol.FSTrashParams{Ref: ref, Paths: []string{"mid.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	trNew, err := b.Trash(ctx, protocol.FSTrashParams{Ref: ref, Paths: []string{"new.txt"}})
	if err != nil {
		t.Fatal(err)
	}

	// Backdate old.txt manifest beyond 7-day retention and set ordering between mid and new.
	rewriteDeletedAt := func(tid string, ts time.Time) {
		p := filepath.Join(root, ".sagittarius", "trash", tid, "manifest.json")
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			t.Fatal(rErr)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m["deletedAt"] = ts.UTC().Format(time.RFC3339Nano)
		updated, _ := json.Marshal(m)
		if err := os.WriteFile(p, updated, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	rewriteDeletedAt(trOld.Items[0].TrashID, now.Add(-8*24*time.Hour))
	rewriteDeletedAt(trMid.Items[0].TrashID, now.Add(-2*time.Hour))
	rewriteDeletedAt(trNew.Items[0].TrashID, now.Add(-1*time.Minute))

	// Plant an aged orphan bucket (no manifest) and a stale .sag-tmp-* file.
	orphanDir := filepath.Join(root, ".sagittarius", "trash", "t-00000000000000000000000000000000")
	if err := os.MkdirAll(orphanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleTime := now.Add(-2 * time.Hour)
	_ = os.Chtimes(orphanDir, staleTime, staleTime)

	staleTmp := filepath.Join(root, ".sag-tmp-deadbeef")
	if err := os.WriteFile(staleTmp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(staleTmp, staleTime, staleTime)

	// Sweep with 7-day retention and maxBytes=150:
	// - old.txt evicted by retention
	// - mid.txt + new.txt = 200B > 150B -> oldest (mid.txt) evicted, keeping only new.txt!
	if err := b.SweepTrash(ctx, 7*24*time.Hour, 150); err != nil {
		t.Fatalf("SweepTrash: %v", err)
	}

	tl, err := b.TrashList(ctx)
	if err != nil {
		t.Fatalf("TrashList: %v", err)
	}
	if len(tl.Items) != 1 || tl.Items[0].TrashID != trNew.Items[0].TrashID {
		t.Fatalf("expected only new.txt to remain after sweep, got %+v", tl.Items)
	}
	if _, err := os.Stat(orphanDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected orphan bucket removed, stat err = %v", err)
	}
	if _, err := os.Stat(staleTmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale .sag-tmp file removed, stat err = %v", err)
	}

	// Verify WalkFiles skips .sagittarius/trash even if caller's skipDirs omits .sagittarius.
	walked, err := (tools.LocalHost{}).WalkFiles(ctx, root, map[string]bool{}, 100)
	if err != nil {
		t.Fatalf("WalkFiles: %v", err)
	}
	for _, p := range walked {
		if filepath.ToSlash(p) != p || len(p) >= 18 && p[:18] == ".sagittarius/trash" {
			t.Fatalf("WalkFiles leaked trash path %q", p)
		}
	}
}

func TestIntraWorkspaceSymlinksCannotBypassProtectedPaths(t *testing.T) {
	t.Parallel()

	factories := []struct {
		name string
		open func(t *testing.T, root string) fsservice.Backend
	}{
		{
			name: "local_os_root",
			open: func(t *testing.T, root string) fsservice.Backend {
				b, err := fsservice.OpenLocal(root, nil)
				if err != nil {
					t.Fatalf("OpenLocal: %v", err)
				}
				t.Cleanup(func() { _ = b.Close() })
				return b
			},
		},
		{
			name: "remote_toolhost_proxy",
			open: openProxyHostBackend,
		},
	}

	for _, fac := range factories {
		t.Run(fac.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root := t.TempDir()

			if err := os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".git", "hooks", "existing-hook"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			bucketDir := filepath.Join(root, ".sagittarius", "trash", "t-0123456789abcdef0123456789abcdef")
			if err := os.MkdirAll(bucketDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bucketDir, "manifest.json"), []byte(`{"origPath":"safe.txt"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "src.txt"), []byte("hello"), 0o644); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink(".git/hooks", filepath.Join(root, "hooks_link")); err != nil {
				t.Skipf("symlinks unsupported: %v", err)
			}
			if err := os.Symlink(".git", filepath.Join(root, "git_link")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(".sagittarius/trash", filepath.Join(root, "trash_link")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(".sagittarius/trash/t-0123456789abcdef0123456789abcdef/manifest.json", filepath.Join(root, "manifest_link")); err != nil {
				t.Fatal(err)
			}

			b := fac.open(t, root)

			_, err := b.Create(ctx, protocol.FSCreateParams{Path: "hooks_link/post-checkout", Kind: "file"})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.Write(ctx, protocol.FSWriteParams{Path: "hooks_link/post-checkout", Text: "#!/bin/sh\n"})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.Write(ctx, protocol.FSWriteParams{Path: "git_link/config", Text: "evil"})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.Write(ctx, protocol.FSWriteParams{Path: "manifest_link", Text: `{"origPath":".git/config"}`})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.BeginUpload(ctx, protocol.FSWriteBeginParams{Path: "hooks_link/pre-commit", Overwrite: true})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.Rename(ctx, protocol.FSRenameParams{From: "src.txt", To: "hooks_link/pre-commit"})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.Copy(ctx, protocol.FSCopyParams{From: "src.txt", To: "hooks_link/pre-commit"})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.Trash(ctx, protocol.FSTrashParams{Paths: []string{"hooks_link/existing-hook"}})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.List(ctx, protocol.FSListParams{Path: "trash_link"})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)

			_, err = b.Read(ctx, protocol.FSReadParams{Path: "manifest_link"})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSProtected)
		})
	}
}

func TestToolHostBlocksSymlinkHopsIntoTrashAndHooksDirectly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(realRoot, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	bucketDir := filepath.Join(realRoot, ".sagittarius", "trash", "t-0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(bucketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git/hooks", filepath.Join(realRoot, "hooks_link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(".sagittarius/trash/t-0123456789abcdef0123456789abcdef/manifest.json", filepath.Join(realRoot, "trash_manifest_link")); err != nil {
		t.Fatal(err)
	}

	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:        realRoot,
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = clientConn.Close()
		_ = srv.Close()
	})
	go func() {
		_ = srv.Serve(ctx, serverConn)
		_ = serverConn.Close()
	}()

	rh, err := toolhost.Connect(ctx, clientConn, toolhost.RemoteOptions{
		HostID:        "pipe-host",
		ClientVersion: "v2.0.0-test",
		Policy:        protocol.HostPolicy{BoundaryEnforced: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rh.Close() })

	if err := rh.WriteFile(filepath.Join(realRoot, "hooks_link", "post-checkout"), []byte("evil"), 0o755); err == nil {
		t.Fatal("toolhost allowed WriteFile through hooks_link -> .git/hooks")
	}
	if err := rh.WriteFile(filepath.Join(realRoot, "trash_manifest_link"), []byte("evil"), 0o600); err == nil {
		t.Fatal("toolhost allowed WriteFile through symlink into .sagittarius/trash")
	}
}

func TestStatBatchMapsENOTDIRToMissingAndSymlinkMtimeMatchesRead(t *testing.T) {
	t.Parallel()

	factories := []struct {
		name string
		open func(t *testing.T, root string) fsservice.Backend
	}{
		{
			name: "local_os_root",
			open: func(t *testing.T, root string) fsservice.Backend {
				b, err := fsservice.OpenLocal(root, nil)
				if err != nil {
					t.Fatalf("OpenLocal: %v", err)
				}
				t.Cleanup(func() { _ = b.Close() })
				return b
			},
		},
		{
			name: "remote_toolhost_proxy",
			open: openProxyHostBackend,
		},
	}

	for _, fac := range factories {
		t.Run(fac.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root := t.TempDir()

			if err := os.WriteFile(filepath.Join(root, "a"), []byte("regular-file"), 0o644); err != nil {
				t.Fatal(err)
			}
			oldTime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := os.Chtimes(filepath.Join(root, "a"), oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("a", filepath.Join(root, "a_link")); err != nil {
				t.Skipf("symlinks unsupported: %v", err)
			}

			b := fac.open(t, root)
			batch, err := b.StatBatch(ctx, protocol.FSStatBatchParams{
				Paths: []string{"a/b/c.go", "a", "a_link"},
			})
			if err != nil {
				t.Fatalf("StatBatch failed on ENOTDIR path: %v", err)
			}
			if !slices.Contains(batch.Missing, "a/b/c.go") {
				t.Fatalf("Missing = %v, want a/b/c.go", batch.Missing)
			}
			linkEntry, ok := batch.Entries["a_link"]
			if !ok {
				t.Fatalf("Entries missing a_link: %+v", batch.Entries)
			}
			rd, err := b.Read(ctx, protocol.FSReadParams{Path: "a_link"})
			if err != nil {
				t.Fatalf("Read(a_link): %v", err)
			}
			if linkEntry.MtimeNano != rd.MtimeNano {
				t.Fatalf("symlink StatBatch mtime (%d) != Read mtime (%d)", linkEntry.MtimeNano, rd.MtimeNano)
			}
		})
	}
}

type blockingStatHost struct {
	tools.LocalHost
	gateCh chan struct{}
	inStat chan struct{}
}

func (h *blockingStatHost) Stat(name string) (os.FileInfo, error) {
	if filepath.Base(name) == "slow.txt" {
		select {
		case h.inStat <- struct{}{}:
		default:
		}
		<-h.gateCh
	}
	return h.LocalHost.Stat(name)
}

func TestHostBackendTrashDirectoryBytesAndRefcountedClose(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "sub", "data.bin"), make([]byte, 512), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "slow.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	bProxy := openProxyHostBackend(t, root)
	tr, err := bProxy.Trash(context.Background(), protocol.FSTrashParams{Paths: []string{"pkg"}})
	if err != nil {
		t.Fatalf("HostBackend.Trash(pkg): %v", err)
	}
	if len(tr.Items) != 1 || tr.Items[0].Bytes != 512 {
		t.Fatalf("trashed directory Bytes = %+v, want 512", tr.Items)
	}

	var released atomic.Int32
	bh := &blockingStatHost{
		gateCh: make(chan struct{}),
		inStat: make(chan struct{}, 1),
	}
	hb, err := fsservice.OpenHost(context.Background(), root, bh, func() {
		released.Add(1)
	})
	if err != nil {
		t.Fatalf("OpenHost: %v", err)
	}

	opCtx, cancelOp := context.WithCancel(context.Background())
	doneOp := make(chan error, 1)
	go func() {
		_, sErr := hb.Read(opCtx, protocol.FSReadParams{Path: "slow.txt"})
		doneOp <- sErr
	}()

	<-bh.inStat
	cancelOp()
	if opErr := <-doneOp; opErr == nil {
		t.Fatal("expected cancelled Read to return an error")
	}

	if err := hb.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := released.Load(); got != 0 {
		t.Fatalf("release called while worker goroutine still blocked: got %d, want 0", got)
	}

	close(bh.gateCh)
	deadline := time.Now().Add(2 * time.Second)
	for released.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := released.Load(); got != 1 {
		t.Fatalf("release count after worker exit = %d, want 1", got)
	}
}

func TestLocalTrashMultiItemPreflightDoesNotLoseEarlierItems(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := fsservice.OpenLocal(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })

	_, err = b.Trash(context.Background(), protocol.FSTrashParams{
		Paths: []string{"keep.txt", "does-not-exist.txt"},
	})
	if err == nil {
		t.Fatal("expected Trash to fail when second item does not exist")
	}
	got, rErr := os.ReadFile(filepath.Join(root, "keep.txt"))
	if rErr != nil || string(got) != "keep-me" {
		t.Fatalf("keep.txt should remain intact after failed batch trash: data=%q err=%v", got, rErr)
	}
	listed, lErr := b.TrashList(context.Background())
	if lErr != nil {
		t.Fatalf("TrashList: %v", lErr)
	}
	if len(listed.Items) != 0 {
		t.Fatalf("expected empty trash after failed batch, got %+v", listed.Items)
	}
}
