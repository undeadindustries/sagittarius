package daemon_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestSessionSnapshotAndHistoryPaging resumes a long recorded chat and pages
// it back over RPC: the snapshot carries only the tail, session/history
// fills the rest without gaps, and omitTranscript skips the transcript.
func TestSessionSnapshotAndHistoryPaging(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true, CoalesceWindow: 5 * time.Millisecond})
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
	const turns = 150
	id := session.NewSessionID()
	rec := session.NewRecorder(chatsDir, id, session.ProjectHash(repo), "main")
	for i := range turns {
		rec.RecordUserMessage(fmt.Sprintf("question %d", i))
		rec.RecordModelMessage(fmt.Sprintf("answer %d", i), nil)
	}

	var h protocol.SessionHandle
	if err := cli.Call(ctx, protocol.MethodSessionResume, protocol.SessionResumeParams{Root: repo, Ref: id}, &h); err != nil {
		t.Fatalf("SessionResume: %v", err)
	}

	const tail = 40
	var snap protocol.SessionSnapshotResult
	if err := cli.Call(ctx, protocol.MethodSessionSnapshot, protocol.SessionSnapshotParams{SessionID: h.SessionID, Limit: tail}, &snap); err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	total := 2 * turns
	if snap.TotalTranscript != total || len(snap.Transcript) != tail || snap.TranscriptStart != total-tail {
		t.Fatalf("snapshot total=%d len=%d start=%d, want %d/%d/%d",
			snap.TotalTranscript, len(snap.Transcript), snap.TranscriptStart, total, tail, total-tail)
	}
	if got := snap.Transcript[tail-1].Text; got != fmt.Sprintf("answer %d", turns-1) {
		t.Fatalf("last entry = %q", got)
	}

	collected := append([]protocol.TranscriptEntry{}, snap.Transcript...)
	before := snap.TranscriptStart
	for before > 0 {
		var page protocol.SessionHistoryResult
		if err := cli.Call(ctx, protocol.MethodSessionHistory, protocol.SessionHistoryParams{SessionID: h.SessionID, Before: before, Limit: protocol.MaxTranscriptPageLimit}, &page); err != nil {
			t.Fatalf("SessionHistory: %v", err)
		}
		if page.End != before || page.Start != before-len(page.Entries) || len(page.Entries) == 0 || page.Total != total {
			t.Fatalf("bad page: start=%d end=%d len=%d total=%d (before %d)", page.Start, page.End, len(page.Entries), page.Total, before)
		}
		collected = append(append([]protocol.TranscriptEntry{}, page.Entries...), collected...)
		before = page.Start
	}
	for i := range turns {
		if collected[2*i].Text != fmt.Sprintf("question %d", i) || collected[2*i+1].Text != fmt.Sprintf("answer %d", i) {
			t.Fatalf("turn %d out of order: %q / %q", i, collected[2*i].Text, collected[2*i+1].Text)
		}
	}

	t.Run("cursor past end clamps", func(t *testing.T) {
		var page protocol.SessionHistoryResult
		if err := cli.Call(ctx, protocol.MethodSessionHistory, protocol.SessionHistoryParams{SessionID: h.SessionID, Before: total + 500, Limit: 5}, &page); err != nil {
			t.Fatalf("SessionHistory: %v", err)
		}
		if page.End != total || page.Start != total-5 {
			t.Fatalf("clamped page start=%d end=%d", page.Start, page.End)
		}
	})

	t.Run("omit transcript", func(t *testing.T) {
		var lite protocol.SessionSnapshotResult
		if err := cli.Call(ctx, protocol.MethodSessionSnapshot, protocol.SessionSnapshotParams{SessionID: h.SessionID, OmitTranscript: true}, &lite); err != nil {
			t.Fatalf("SessionSnapshot omit: %v", err)
		}
		if len(lite.Transcript) != 0 || lite.Session.SessionID != h.SessionID {
			t.Fatalf("omit snapshot = %d entries, session %q", len(lite.Transcript), lite.Session.SessionID)
		}
	})

	t.Run("legacy params get default tail", func(t *testing.T) {
		var legacy protocol.SessionSnapshotResult
		if err := cli.Call(ctx, protocol.MethodSessionSnapshot, protocol.SessionIDParams{SessionID: h.SessionID}, &legacy); err != nil {
			t.Fatalf("SessionSnapshot legacy: %v", err)
		}
		if len(legacy.Transcript) != protocol.DefaultTranscriptPageLimit || legacy.TotalTranscript != total {
			t.Fatalf("legacy snapshot len=%d total=%d", len(legacy.Transcript), legacy.TotalTranscript)
		}
	})
}
