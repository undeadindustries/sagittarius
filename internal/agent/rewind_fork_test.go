package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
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

func TestRewindLastTurnsUsesResolvedTurnAndDetachesWithoutUndo(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	root := t.TempDir()
	chatsDir := t.TempDir()
	rec := session.NewRecorder(chatsDir, "rewind-resolved-turn", session.ProjectHash(root), "main")

	mgr, err := snapshot.NewManager(root, "rewind-resolved-turn", snapshot.Options{})
	if err != nil {
		t.Fatalf("snapshot.NewManager: %v", err)
	}

	turn2File := filepath.Join(root, "turn2.txt")
	turn3File := filepath.Join(root, "turn3.txt")
	if err := os.WriteFile(turn2File, []byte("base2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(turn3File, []byte("base3"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec.RecordUserMessage("turn 1")
	rec.RecordModelMessage("reply 1", nil)

	rec.RecordUserMessage("turn 2")
	mgr.BeginTurn(2, "turn 2")
	mgr.CaptureWrite(turn2File)
	_ = os.WriteFile(turn2File, []byte("edited-turn2"), 0o644)
	mgr.CommitWrite(turn2File, "edit", "c2")
	rec.RecordModelMessage("reply 2", nil)

	rec.RecordUserMessage("turn 3")
	mgr.BeginTurn(3, "turn 3")
	mgr.CaptureWrite(turn3File)
	_ = os.WriteFile(turn3File, []byte("edited-turn3"), 0o644)
	mgr.CommitWrite(turn3File, "edit", "c3")
	rec.RecordModelMessage("reply 3", nil)

	full, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	turn3MsgID := full.Messages[4].ID

	r := &Runner{
		sessionRecorder: rec,
		history:         session.ConvertToProviderHistory(full),
		userTurnCount:   3,
		snap:            mgr,
		metrics:         newSessionMetrics(),
	}

	// Pass stale targetTurn=1 alongside Turn 3's message ID; only Turn 3's file
	// must be reverted (resolvedTurn=3), leaving turn2.txt intact.
	res, err := r.RewindLastTurns(1, turn3MsgID, true)
	if err != nil {
		t.Fatalf("RewindLastTurns(stale targetTurn=1, msgID=turn3): %v", err)
	}
	if res.TurnsRemoved != 1 || len(res.RevertedFiles) != 1 || res.RevertedFiles[0] != "turn3.txt" {
		t.Fatalf("unexpected rewind result: %+v", res)
	}
	if got, _ := os.ReadFile(turn2File); string(got) != "edited-turn2" {
		t.Fatalf("turn2.txt = %q, want edited-turn2 preserved", string(got))
	}
	if got, _ := os.ReadFile(turn3File); string(got) != "base3" {
		t.Fatalf("turn3.txt = %q, want base3 reverted", string(got))
	}
	if r.userTurnCount != 2 {
		t.Fatalf("r.userTurnCount = %d, want 2", r.userTurnCount)
	}

	// Rewind Turn 2 with undoFiles=false: turn2.txt stays edited on disk,
	// turn 2 is detached from snapshot manager, and userTurnCount resets to 1.
	if _, err := r.RewindLastTurns(2, "", false); err != nil {
		t.Fatalf("RewindLastTurns(2, undoFiles=false): %v", err)
	}
	if got, _ := os.ReadFile(turn2File); string(got) != "edited-turn2" {
		t.Fatalf("turn2.txt = %q, want edited-turn2 kept when undoFiles=false", string(got))
	}
	if counts := mgr.TurnFileCounts(); counts[2] != 0 {
		t.Fatalf("TurnFileCounts()[2] = %d, want 0 after detach", counts[2])
	}
	if r.userTurnCount != 1 {
		t.Fatalf("r.userTurnCount = %d, want 1", r.userTurnCount)
	}
}

func TestCountUserTurnsExcludesHarnessAndSlashMessages(t *testing.T) {
	hist := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "first real prompt"}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "reply"}}},
		{Role: provider.RoleUser, Origin: session.OriginHarness, Parts: []provider.Part{{Text: "[Team Lead pause resume]"}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "/diff"}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &provider.FunctionResponse{Name: "read_file"}}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "second real prompt"}}},
	}
	if got := countUserTurns(hist); got != 2 {
		t.Fatalf("countUserTurns = %d, want 2", got)
	}
	if idx := providerUserTurnIndices(hist); len(idx) != 2 || idx[0] != 0 || idx[1] != 5 {
		t.Fatalf("providerUserTurnIndices = %v, want [0 5]", idx)
	}
}
