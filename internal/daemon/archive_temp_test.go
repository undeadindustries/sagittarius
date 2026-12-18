package daemon_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestSessionArchiveAndListFiltering(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cli := dialInMemoryServer(t, ctx, srv)
	if err := cli.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "test", Version: "1"},
	}, &protocol.InitializeResult{}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	// Open a live session so the project is registered.
	var live protocol.SessionHandle
	if err := cli.Call(ctx, protocol.MethodSessionNew, protocol.SessionNewParams{Root: repo}, &live); err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	chatsDir, err := session.ChatsDir(repo)
	if err != nil {
		t.Fatalf("ChatsDir: %v", err)
	}
	tmpDir, err := storage.ProjectTmpDir(repo)
	if err != nil {
		t.Fatalf("ProjectTmpDir: %v", err)
	}

	const savedID = "saved-archive-0001"
	savedRec := session.NewRecorder(chatsDir, savedID, session.ProjectHash(repo), "main")
	savedRec.RecordUserMessage("saved permanent chat")

	const standaloneID = "standalone-live-0002"
	standaloneRec := session.NewRecorder(chatsDir, standaloneID, session.ProjectHash(repo), "main")
	standaloneRec.RecordUserMessage("open in standalone tui")
	releaseStandalone := session.Acquire(tmpDir, session.LivenessInfo{SessionID: standaloneID})
	if releaseStandalone == nil {
		t.Fatal("failed to acquire standalone liveness lock")
	}
	defer releaseStandalone()

	const deadTempID = "dead-temp-0003"
	deadTempRec := session.NewRecorderWithConfig(chatsDir, deadTempID, session.ProjectHash(repo), "main", session.RecorderConfig{Temporary: true})
	deadTempRec.RecordUserMessage("crashed temp chat")

	var ok protocol.OKResult
	// 1. Unknown ID fails.
	err = cli.Call(ctx, protocol.MethodSessionArchive, protocol.SessionArchiveParams{Root: repo, SessionID: "does-not-exist", Archived: true}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeUnknownSession, "archive unknown id")

	// 2. Standalone live TUI session fails with ErrCodeSessionLive.
	err = cli.Call(ctx, protocol.MethodSessionArchive, protocol.SessionArchiveParams{Root: repo, SessionID: standaloneID, Archived: true}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeSessionLive, "archive standalone live session")

	// 3. Archive idle saved session succeeds.
	if err := cli.Call(ctx, protocol.MethodSessionArchive, protocol.SessionArchiveParams{Root: repo, SessionID: savedID, Archived: true}, &ok); err != nil {
		t.Fatalf("archive saved: %v", err)
	}

	// 4. session/list without IncludeArchived hides savedID and deadTempID.
	var list protocol.SessionListResult
	if err := cli.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{Root: repo}, &list); err != nil {
		t.Fatalf("SessionList default: %v", err)
	}
	for _, s := range list.Sessions {
		if s.SessionID == savedID {
			t.Fatalf("archived session listed by default: %+v", s)
		}
		if s.SessionID == deadTempID {
			t.Fatalf("non-live temp session listed: %+v", s)
		}
	}

	// 5. session/list with IncludeArchived returns savedID with Archived=true, still hides deadTempID.
	var listWithArchived protocol.SessionListResult
	if err := cli.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{Root: repo, IncludeArchived: true}, &listWithArchived); err != nil {
		t.Fatalf("SessionList includeArchived: %v", err)
	}
	foundArchived := false
	for _, s := range listWithArchived.Sessions {
		if s.SessionID == deadTempID {
			t.Fatalf("non-live temp session listed with IncludeArchived: %+v", s)
		}
		if s.SessionID == savedID {
			foundArchived = true
			if !s.Archived {
				t.Fatalf("expected Archived=true for %s", savedID)
			}
		}
	}
	if !foundArchived {
		t.Fatalf("archived session %s missing when IncludeArchived=true", savedID)
	}

	// 6. Unarchive restores savedID to default list.
	if err := cli.Call(ctx, protocol.MethodSessionArchive, protocol.SessionArchiveParams{Root: repo, SessionID: savedID, Archived: false}, &ok); err != nil {
		t.Fatalf("unarchive saved: %v", err)
	}
	var listRestored protocol.SessionListResult
	if err := cli.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{Root: repo}, &listRestored); err != nil {
		t.Fatalf("SessionList after unarchive: %v", err)
	}
	foundRestored := false
	for _, s := range listRestored.Sessions {
		if s.SessionID == savedID && !s.Archived {
			foundRestored = true
		}
	}
	if !foundRestored {
		t.Fatalf("unarchived session %s missing from default list: %+v", savedID, listRestored.Sessions)
	}

	// 7. Archiving a live-idle daemon session closes it and marks it archived.
	if err := cli.Call(ctx, protocol.MethodSessionArchive, protocol.SessionArchiveParams{Root: repo, SessionID: live.SessionID, Archived: true}, &ok); err != nil {
		t.Fatalf("archive live-idle: %v", err)
	}
	// Attempting to snapshot the closed live session must return UnknownSession.
	var snap protocol.SessionSnapshotResult
	err = cli.Call(ctx, protocol.MethodSessionSnapshot, protocol.SessionIDParams{SessionID: live.SessionID}, &snap)
	wantRPCCode(t, err, protocol.ErrCodeUnknownSession, "snapshot after live archive close")
}

func TestSessionArchiveRefusedWhileTurnRunning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	turnStarted := make(chan struct{})
	releaseTurn := make(chan struct{})
	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
		BeforeTurnHook: func(string) {
			close(turnStarted)
			<-releaseTurn
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() {
		close(releaseTurn)
		_ = srv.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cli := dialInMemoryServer(t, ctx, srv)
	if err := cli.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "test", Version: "1"},
	}, &protocol.InitializeResult{}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}
	var live protocol.SessionHandle
	if err := cli.Call(ctx, protocol.MethodSessionNew, protocol.SessionNewParams{Root: repo}, &live); err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	var promptRes protocol.PromptResult
	if err := cli.Call(ctx, protocol.MethodSessionPrompt, protocol.PromptParams{
		SessionID: live.SessionID,
		Content:   []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hello"}},
	}, &promptRes); err != nil {
		t.Fatalf("SessionPrompt: %v", err)
	}
	<-turnStarted

	var ok protocol.OKResult
	err = cli.Call(ctx, protocol.MethodSessionArchive, protocol.SessionArchiveParams{
		Root:      repo,
		SessionID: live.SessionID,
		Archived:  true,
	}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeTurnInProgress, "archive while turn active")
}

func TestTemporarySessionOrphanGraceAndReattach(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	const grace = 120 * time.Millisecond
	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv:    true,
		CoalesceWindow:       5 * time.Millisecond,
		TemporaryOrphanGrace: grace,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cli := dialInMemoryServer(t, ctx, srv)
	if err := cli.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "test", Version: "1"},
	}, &protocol.InitializeResult{}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}
	chatsDir, err := session.ChatsDir(repo)
	if err != nil {
		t.Fatalf("ChatsDir: %v", err)
	}

	// Create temp session and attach immediately.
	var h protocol.SessionHandle
	if err := cli.Call(ctx, protocol.MethodSessionNew, protocol.SessionNewParams{Root: repo, Temporary: true}, &h); err != nil {
		t.Fatalf("SessionNew(temp): %v", err)
	}
	if !h.Status.Temporary {
		t.Fatal("expected h.Status.Temporary == true")
	}
	var attachRes protocol.SessionAttachResult
	if err := cli.Call(ctx, protocol.MethodSessionAttach, protocol.SessionAttachParams{SessionID: h.SessionID}, &attachRes); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	// Verify session/list marks it Temporary=true while live.
	var list protocol.SessionListResult
	if err := cli.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{Root: repo}, &list); err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	foundLiveTemp := false
	for _, s := range list.Sessions {
		if s.SessionID == h.SessionID && s.Temporary && s.Live {
			foundLiveTemp = true
		}
	}
	if !foundLiveTemp {
		t.Fatalf("live temp session missing or not flagged in list: %+v", list.Sessions)
	}

	// Detach, wait half the grace period, then re-attach: must cancel the timer and survive.
	if err := cli.Call(ctx, protocol.MethodSessionDetach, protocol.SessionIDParams{SessionID: h.SessionID}, &map[string]bool{}); err != nil {
		t.Fatalf("SessionDetach: %v", err)
	}
	time.Sleep(grace / 3)
	if err := cli.Call(ctx, protocol.MethodSessionAttach, protocol.SessionAttachParams{SessionID: h.SessionID}, &attachRes); err != nil {
		t.Fatalf("SessionAttach reattach: %v", err)
	}
	time.Sleep(grace + 40*time.Millisecond)
	// Must still be alive because re-attach canceled the timer.
	var snap protocol.SessionSnapshotResult
	if err := cli.Call(ctx, protocol.MethodSessionSnapshot, protocol.SessionIDParams{SessionID: h.SessionID}, &snap); err != nil {
		t.Fatalf("temp session died despite re-attach: %v", err)
	}

	// Now detach and let the grace timer expire -> closed and deleted from disk.
	if err := cli.Call(ctx, protocol.MethodSessionDetach, protocol.SessionIDParams{SessionID: h.SessionID}, &map[string]bool{}); err != nil {
		t.Fatalf("SessionDetach final: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		err = cli.Call(ctx, protocol.MethodSessionSnapshot, protocol.SessionIDParams{SessionID: h.SessionID}, &snap)
		if err != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	wantRPCCode(t, err, protocol.ErrCodeUnknownSession, "temp session after orphan grace")

	// SessionSnapshot sees ErrCodeUnknownSession as soon as the session is
	// removed from s.sessions, while ms.Close() unlinks the temp JSONL file
	// immediately afterward (noticeable under Windows NTFS handle release).
	var entries []os.DirEntry
	fileDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(fileDeadline) {
		entries, err = os.ReadDir(chatsDir)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("ReadDir chatsDir: %v", err)
		}
		if len(entries) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(entries) != 0 {
		t.Fatalf("expected temp chat file deleted after orphan close, remaining: %d", len(entries))
	}
}
