package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestDaemonChangesReviewLifecycleAndEvents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(workDir, "a.go")
	fileB := filepath.Join(workDir, "b.go")
	if err := os.WriteFile(fileA, []byte("package p\n\nfunc a() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("package p\n\nfunc b() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	eventsCh := make(chan protocol.Event, 64)
	cli.OnEvent(func(ev protocol.Event) {
		select {
		case eventsCh <- ev:
		default:
		}
	})
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "changes-test", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.Capabilities.Changes {
		t.Fatal("expected InitializeResult.Capabilities.Changes == true")
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: workDir})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	ms, err := srv.lookupSession(sess.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	snap := ms.snapshotManager()
	if snap == nil {
		t.Fatal("expected snapshots enabled on new session")
	}

	// Simulate Turn 1 writing a.go and b.go.
	snap.BeginTurn(1, "refactor a and b")
	snap.CaptureWrite(fileA)
	_ = os.WriteFile(fileA, []byte("package p\n\nfunc a() { println(1) }\n"), 0o644)
	snap.CommitWrite(fileA, "edit", "call-a1")

	snap.CaptureWrite(fileB)
	_ = os.WriteFile(fileB, []byte("package p\n\nfunc b() { println(2) }\n"), 0o644)
	snap.CommitWrite(fileB, "edit", "call-b1")

	// Debounced changes_updated event should arrive with pendingFiles=2.
	gotChangesEvent := false
	deadline := time.After(2 * time.Second)
	for !gotChangesEvent {
		select {
		case ev := <-eventsCh:
			if ev.Type == protocol.EventChangesUpdated && ev.PendingFiles != nil && *ev.PendingFiles == 2 {
				gotChangesEvent = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for EventChangesUpdated with pendingFiles=2")
		}
	}

	listRes, err := cli.ChangesList(ctx, protocol.ChangesListParams{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("ChangesList: %v", err)
	}
	if !listRes.Enabled || len(listRes.Files) != 2 || len(listRes.Turns) != 1 || !listRes.Turns[0].CanReject {
		t.Fatalf("unexpected ChangesList: %+v", listRes)
	}

	diffRes, err := cli.ChangesDiff(ctx, protocol.ChangesDiffParams{
		SessionID: sess.SessionID,
		Path:      "a.go",
	})
	if err != nil || len(diffRes.Hunks) != 1 {
		t.Fatalf("ChangesDiff a.go: res=%+v err=%v", diffRes, err)
	}

	// Simulate active turn holding lock on a.go -> ChangesReject fails fast with ErrCodeTurnActive.
	ms.mu.Lock()
	ms.activeTurnID = "turn-busy"
	ms.mu.Unlock()
	unlockA := ms.eng.Runtime.FileState().LockPath(fileA)
	_, err = cli.ChangesReject(ctx, protocol.ChangesRejectParams{
		SessionID: sess.SessionID,
		Path:      "a.go",
		HunkIDs:   []string{diffRes.Hunks[0].ID},
		IfHash:    diffRes.NewHash,
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeTurnActive) {
		unlockA()
		t.Fatalf("expected ErrCodeTurnActive while path locked mid-turn, got %v", err)
	}
	unlockA()
	ms.mu.Lock()
	ms.activeTurnID = ""
	ms.mu.Unlock()

	// Reject a.go hunk cleanly.
	rejRes, err := cli.ChangesReject(ctx, protocol.ChangesRejectParams{
		SessionID: sess.SessionID,
		Path:      "a.go",
		HunkIDs:   []string{diffRes.Hunks[0].ID},
		IfHash:    diffRes.NewHash,
	})
	if err != nil || len(rejRes.Paths) != 1 {
		t.Fatalf("ChangesReject a.go: res=%+v err=%v", rejRes, err)
	}
	gotA, _ := os.ReadFile(fileA)
	if string(gotA) != "package p\n\nfunc a() {}\n" {
		t.Fatalf("a.go after reject = %q", string(gotA))
	}

	// Undo the reject via changes/undo.
	undoRes, err := cli.ChangesUndo(ctx, protocol.ChangesUndoParams{
		SessionID: sess.SessionID,
		ExpectSeq: rejRes.Seq,
		Count:     rejRes.Count,
	})
	if err != nil || len(undoRes.Paths) != 1 {
		t.Fatalf("ChangesUndo: res=%+v err=%v", undoRes, err)
	}
	gotA, _ = os.ReadFile(fileA)
	if string(gotA) != "package p\n\nfunc a() { println(1) }\n" {
		t.Fatalf("a.go after ChangesUndo = %q", string(gotA))
	}

	// External modification causes ErrCodeFSConflict on reject.
	_ = os.WriteFile(fileA, []byte("user edit\n"), 0o644)
	_, err = cli.ChangesReject(ctx, protocol.ChangesRejectParams{
		SessionID: sess.SessionID,
		Path:      "a.go",
		IfHash:    diffRes.NewHash,
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeFSConflict) {
		t.Fatalf("expected ErrCodeFSConflict on external edit, got %v", err)
	}

	// Restore agent bytes, accept a.go, then reject b.go via AcceptAll.
	_ = os.WriteFile(fileA, []byte("package p\n\nfunc a() { println(1) }\n"), 0o644)
	if _, err := cli.ChangesAccept(ctx, protocol.ChangesAcceptParams{
		SessionID: sess.SessionID,
		Path:      "a.go",
	}); err != nil {
		t.Fatalf("ChangesAccept a.go: %v", err)
	}
	listRes, err = cli.ChangesList(ctx, protocol.ChangesListParams{SessionID: sess.SessionID})
	if err != nil || len(listRes.Files) != 1 || listRes.Files[0].Path != "b.go" {
		t.Fatalf("expected only b.go pending after accepting a.go, got %+v err=%v", listRes, err)
	}

	// RejectTurn(1) reverts both files back to pre-turn bytes.
	rtRes, err := cli.ChangesRejectTurn(ctx, protocol.ChangesRejectTurnParams{
		SessionID: sess.SessionID,
		Turn:      1,
	})
	if err != nil || len(rtRes.Paths) != 2 {
		t.Fatalf("ChangesRejectTurn(1): res=%+v err=%v", rtRes, err)
	}

	// fs/gitDiff on authorized non-repo workspace succeeds with IsRepo=false.
	gd, err := cli.FSGitDiff(ctx, protocol.FSGitDiffParams{Ref: protocol.FSRef{Root: workDir}})
	if err != nil || gd.IsRepo {
		t.Fatalf("FSGitDiff non-repo: res=%+v err=%v", gd, err)
	}

	// fs/gitDiff on unauthorized workspace fails closed with ErrCodeWorkspaceReq.
	unauthDir := t.TempDir()
	_, err = cli.FSGitDiff(ctx, protocol.FSGitDiffParams{Ref: protocol.FSRef{Root: unauthDir}})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeWorkspaceReq) {
		t.Fatalf("FSGitDiff unauthorized err=%v want ErrCodeWorkspaceReq", err)
	}
}
