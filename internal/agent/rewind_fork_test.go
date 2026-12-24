package agent

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestSnapshotForForkUpToAndRewindLastTurns(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)
	rec := session.NewRecorder(dir, "runner-rewind-fork", hash, "main")

	rec.RecordUserMessage("first question")
	rec.RecordModelMessage("first answer", nil)
	rec.RecordUserMessage("second question")
	rec.RecordModelMessage("second answer", nil)
	rec.RecordUserMessage("third question")
	rec.RecordModelMessage("third answer", nil)

	full, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}

	r := &Runner{
		sessionRecorder: rec,
		history:         session.ConvertToProviderHistory(full),
		metrics:         newSessionMetrics(),
	}

	// Fork up through turn 1 must contain only turn 1's user + model messages.
	forkSnap, err := r.SnapshotForForkUpTo(full, 1, "")
	if err != nil {
		t.Fatalf("SnapshotForForkUpTo(1): %v", err)
	}
	if len(forkSnap.Messages) != 2 {
		t.Fatalf("len(forkSnap.Messages) = %d, want 2", len(forkSnap.Messages))
	}
	if forkSnap.Messages[0].Role != provider.RoleUser || forkSnap.Messages[0].Parts[0].Text != "first question" {
		t.Fatalf("unexpected forkSnap[0] = %+v", forkSnap.Messages[0])
	}

	// Rewinding to turn 1 (3 turns back) must be rejected (cap = 2).
	if _, err := r.RewindLastTurns(1, "", false); err == nil || !strings.Contains(err.Error(), "limited to the last 2 prompts") {
		t.Fatalf("RewindLastTurns(1) err = %v, want 2-prompt cap error", err)
	}

	// Rewinding to turn 2 (2 turns back) must succeed, trim turns 2 & 3, and return turn 2's prompt.
	res, err := r.RewindLastTurns(2, "", false)
	if err != nil {
		t.Fatalf("RewindLastTurns(2): %v", err)
	}
	if res.PromptText != "second question" || res.TurnsRemoved != 2 {
		t.Fatalf("RewindLastTurns(2) = %+v, want prompt=%q turnsRemoved=2", res, "second question")
	}
	if got := len(r.History()); got != 2 {
		t.Fatalf("len(r.History()) after rewind = %d, want 2", got)
	}
}
