package session_test

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestRecorderRecordRewindPersistsAndTrimsOnLoad(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)
	rec := session.NewRecorder(dir, "rec-rewind-test", hash, "main")

	rec.RecordUserMessage("turn 1 prompt")
	rec.RecordModelMessage("turn 1 reply", nil)
	rec.RecordUserMessage("turn 2 prompt")
	rec.RecordModelMessage("turn 2 reply", nil)
	rec.RecordCompaction("<state_snapshot>summary</state_snapshot>", 2, "auto")
	rec.RecordUserMessage("turn 3 prompt")
	rec.RecordModelMessage("turn 3 reply", nil)

	full, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession(full): %v", err)
	}
	if len(full.Messages) != 6 {
		t.Fatalf("len(full.Messages) = %d, want 6", len(full.Messages))
	}
	if full.LastCompaction == nil {
		t.Fatal("expected LastCompaction before rewind")
	}

	// Rewind to turn 2 (index 2) — trims turns 2 & 3 and clears LastCompaction.
	if err := rec.RecordRewind(full.Messages[2].ID); err != nil {
		t.Fatalf("RecordRewind: %v", err)
	}

	trimmed, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession(trimmed): %v", err)
	}
	if len(trimmed.Messages) != 2 {
		t.Fatalf("len(trimmed.Messages) = %d, want 2", len(trimmed.Messages))
	}
	if trimmed.LastCompaction != nil {
		t.Fatalf("expected LastCompaction to be cleared by rewind, got %+v", trimmed.LastCompaction)
	}

	if err := rec.RecordRewind("   "); err == nil {
		t.Fatal("expected error for blank targetMessageID")
	}
}
