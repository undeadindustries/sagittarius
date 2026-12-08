package e2e

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestE2E_MockDaemonWorkspaceFSFlow exercises the full workspace-scoped fs/*
// Protocol v2 lifecycle against a real `sagittarius daemon run` subprocess:
// capabilities.fs -> list -> create -> write (CRLF+BOM) -> stale ifHash conflict
// -> staged upload -> rename -> copy -> trash -> trashList -> restore -> purge.
func TestE2E_MockDaemonWorkspaceFSFlow(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "fs-e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)

	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("", "sag-e2e-fs-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	env := append(mockEnv(home, ""), "SAGITTARIUS_DAEMON_SOCKET="+sockPath)
	daemonCtx, daemonCancel := context.WithCancel(context.Background())
	daemonCmd := exec.CommandContext(daemonCtx, bin, "daemon", "run", "--socket", sockPath)
	daemonCmd.Dir = work
	daemonCmd.Env = env
	if err := daemonCmd.Start(); err != nil {
		daemonCancel()
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = invoke(t, bin, work, env, "daemon", "stop", "--socket", sockPath)
		daemonCancel()
		_ = daemonCmd.Wait()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var cli *client.Client
	dialDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(dialDeadline) {
		var dErr error
		cli, dErr = client.Dial(ctx, sockPath)
		if dErr == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if cli == nil {
		t.Fatalf("daemon socket %s did not become ready in time", sockPath)
	}
	t.Cleanup(func() { _ = cli.Close() })

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "e2e-fs-test", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.Capabilities.FS {
		t.Fatal("InitializeResult.Capabilities.FS = false, want true")
	}
	if !initRes.Capabilities.FSWatch {
		t.Fatal("InitializeResult.Capabilities.FSWatch = false, want true")
	}

	if _, err := cli.ProjectOpen(ctx, work); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	ref := protocol.FSRef{Root: work}

	// 1. Create file and write CRLF + BOM content.
	if _, err := cli.FSCreate(ctx, protocol.FSCreateParams{
		Ref:  ref,
		Path: "src/hello.ts",
		Kind: "file",
	}); err != nil {
		t.Fatalf("FSCreate: %v", err)
	}

	writeRes, err := cli.FSWrite(ctx, protocol.FSWriteParams{
		Ref:  ref,
		Path: "src/hello.ts",
		Text: "export const greeting = 'hi';\n",
		EOL:  "crlf",
		BOM:  true,
	})
	if err != nil {
		t.Fatalf("FSWrite: %v", err)
	}
	diskRaw, err := os.ReadFile(filepath.Join(work, "src", "hello.ts"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	wantRaw := []byte("\xEF\xBB\xBFexport const greeting = 'hi';\r\n")
	if !bytes.Equal(diskRaw, wantRaw) {
		t.Fatalf("on-disk bytes = %x, want exact BOM+CRLF %x", diskRaw, wantRaw)
	}

	// 2. External edit triggers ErrCodeFSConflict (-32016) when saving with stale IfHash.
	if err := os.WriteFile(filepath.Join(work, "src", "hello.ts"), []byte("external change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, conflictErr := cli.FSWrite(ctx, protocol.FSWriteParams{
		Ref:    ref,
		Path:   "src/hello.ts",
		Text:   "stale client edit\n",
		IfHash: writeRes.Hash,
	})
	if !client.IsRPCErrorCode(conflictErr, protocol.ErrCodeFSConflict) {
		t.Fatalf("stale FSWrite err = %v, want ErrCodeFSConflict (-32016)", conflictErr)
	}

	// 3. Staged multi-chunk upload.
	beginRes, err := cli.FSWriteBegin(ctx, protocol.FSWriteBeginParams{
		Ref:       ref,
		Path:      "assets/data.bin",
		Mode:      0o644,
		Overwrite: false,
	})
	if err != nil {
		t.Fatalf("FSWriteBegin: %v", err)
	}
	if err := cli.FSWriteChunk(ctx, protocol.FSWriteChunkParams{
		Ref:      ref,
		UploadID: beginRes.UploadID,
		Offset:   0,
		Data:     []byte{0x00, 0x01, 0x02},
	}); err != nil {
		t.Fatalf("FSWriteChunk(1): %v", err)
	}
	if err := cli.FSWriteChunk(ctx, protocol.FSWriteChunkParams{
		Ref:      ref,
		UploadID: beginRes.UploadID,
		Offset:   3,
		Data:     []byte{0x03, 0x04},
	}); err != nil {
		t.Fatalf("FSWriteChunk(2): %v", err)
	}
	if _, err := cli.FSWriteCommit(ctx, protocol.FSWriteCommitParams{
		Ref:      ref,
		UploadID: beginRes.UploadID,
	}); err != nil {
		t.Fatalf("FSWriteCommit: %v", err)
	}

	// 4. Rename + Copy + Trash -> TrashList -> Restore -> TrashPurge.
	if _, err := cli.FSRename(ctx, protocol.FSRenameParams{
		Ref:  ref,
		From: "src/hello.ts",
		To:   "src/welcome.ts",
	}); err != nil {
		t.Fatalf("FSRename: %v", err)
	}
	if _, err := cli.FSCopy(ctx, protocol.FSCopyParams{
		Ref:  ref,
		From: "src/welcome.ts",
		To:   "src/welcome copy.ts",
	}); err != nil {
		t.Fatalf("FSCopy: %v", err)
	}

	trashRes, err := cli.FSTrash(ctx, protocol.FSTrashParams{
		Ref:   ref,
		Paths: []string{"src/welcome.ts"},
	})
	if err != nil || len(trashRes.Items) != 1 || trashRes.Items[0].TrashID == "" {
		t.Fatalf("FSTrash = %+v, err=%v", trashRes, err)
	}
	tid := trashRes.Items[0].TrashID

	// Verify .sagittarius/trash never leaks into fs/index!
	idxRes, err := cli.FSIndex(ctx, protocol.FSIndexParams{Ref: ref})
	if err != nil {
		t.Fatalf("FSIndex: %v", err)
	}
	for _, p := range idxRes.Paths {
		if filepath.ToSlash(p) == "src/welcome.ts" || slices.Contains([]string{".sagittarius/trash"}, p) {
			t.Fatalf("unexpected trashed path in FSIndex: %q", p)
		}
	}

	tList, err := cli.FSTrashList(ctx, protocol.FSTrashListParams{Ref: ref})
	if err != nil || len(tList.Items) != 1 || tList.Items[0].TrashID != tid {
		t.Fatalf("FSTrashList = %+v, err=%v", tList, err)
	}

	restRes, err := cli.FSRestore(ctx, protocol.FSRestoreParams{
		Ref:      ref,
		TrashIDs: []string{tid},
	})
	if err != nil || len(restRes.Restored) != 1 || restRes.Restored[0].Path != "src/welcome.ts" {
		t.Fatalf("FSRestore = %+v, err=%v", restRes, err)
	}

	// Trash welcome copy.ts and purge permanently.
	trashCopy, err := cli.FSTrash(ctx, protocol.FSTrashParams{
		Ref:   ref,
		Paths: []string{"src/welcome copy.ts"},
	})
	if err != nil || len(trashCopy.Items) != 1 {
		t.Fatalf("FSTrash(copy) = %+v, err=%v", trashCopy, err)
	}
	purgeRes, err := cli.FSTrashPurge(ctx, protocol.FSTrashPurgeParams{
		Ref:      ref,
		TrashIDs: []string{trashCopy.Items[0].TrashID},
	})
	if err != nil || purgeRes.Purged != 1 {
		t.Fatalf("FSTrashPurge = %+v, err=%v", purgeRes, err)
	}

	// Verify live fs/watch pushes workspace-scoped files_changed notifications
	// for external filesystem writes outside RPC mutations.
	watchEvents := make(chan protocol.Event, 16)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventFilesChanged && ev.SessionID == "" {
			select {
			case watchEvents <- ev:
			default:
			}
		}
	})
	watchRes, err := cli.FSWatch(ctx, protocol.FSWatchParams{
		Ref:      ref,
		Dirs:     []string{""},
		Files:    []string{"src/welcome.ts"},
		WatchGit: true,
	})
	if err != nil {
		t.Fatalf("FSWatch: %v", err)
	}
	if !watchRes.Active || watchRes.Mode != "fsnotify" {
		t.Fatalf("FSWatch = %+v, want active fsnotify", watchRes)
	}
	if err := os.WriteFile(filepath.Join(work, "external-watch.txt"), []byte("hello watch\n"), 0o644); err != nil {
		t.Fatalf("write external-watch.txt: %v", err)
	}
	watchDeadline := time.After(4 * time.Second)
	sawExternal := false
	for !sawExternal {
		select {
		case ev := <-watchEvents:
			if slices.Contains(ev.Paths, "external-watch.txt") {
				sawExternal = true
			}
		case <-watchDeadline:
			t.Fatal("timed out waiting for live fs/watch files_changed event")
		}
	}
	if err := cli.FSUnwatch(ctx, protocol.FSUnwatchParams{Ref: ref}); err != nil {
		t.Fatalf("FSUnwatch: %v", err)
	}
}
