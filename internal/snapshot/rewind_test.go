package snapshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUndoFromTurnBestEffortRevertsCleanAndSkipsExternallyModified(t *testing.T) {
	mgr, root := newTestManager(t)
	cleanPath := filepath.Join(root, "clean.txt")
	conflictPath := filepath.Join(root, "conflict.txt")
	writeFile(t, cleanPath, "v0-clean")
	writeFile(t, conflictPath, "v0-conflict")

	// Turn 1 writes clean.txt (should remain intact after rewinding from turn 2).
	mgr.BeginTurn(1, "turn 1")
	mgr.CaptureWrite(cleanPath)
	writeFile(t, cleanPath, "v1-clean")
	mgr.CommitWrite(cleanPath, "edit", "call-1")

	// Turn 2 writes clean.txt and conflict.txt.
	mgr.BeginTurn(2, "turn 2")
	mgr.CaptureWrite(cleanPath)
	writeFile(t, cleanPath, "v2-clean")
	mgr.CommitWrite(cleanPath, "edit", "call-2")

	mgr.CaptureWrite(conflictPath)
	writeFile(t, conflictPath, "v2-conflict")
	mgr.CommitWrite(conflictPath, "edit", "call-3")

	// Turn 3 writes clean.txt again.
	mgr.BeginTurn(3, "turn 3")
	mgr.CaptureWrite(cleanPath)
	writeFile(t, cleanPath, "v3-clean")
	mgr.CommitWrite(cleanPath, "edit", "call-4")

	// User manually edits conflict.txt after turn 2.
	writeFile(t, conflictPath, "manual-user-edit")

	if got := mgr.TurnChangeCountFrom(2); got != 2 {
		t.Fatalf("TurnChangeCountFrom(2) = %d, want 2", got)
	}
	counts := mgr.TurnFileCounts()
	if counts[1] != 1 || counts[2] != 2 || counts[3] != 1 {
		t.Fatalf("TurnFileCounts() = %+v, want {1:1, 2:2, 3:1}", counts)
	}

	reverted, warnings, err := mgr.UndoFromTurnBestEffort(2)
	if err != nil {
		t.Fatalf("UndoFromTurnBestEffort: %v", err)
	}
	if len(reverted) != 1 || reverted[0] != "clean.txt" {
		t.Fatalf("reverted = %v, want [clean.txt]", reverted)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "conflict.txt") {
		t.Fatalf("warnings = %v, want conflict.txt warning", warnings)
	}

	gotClean, _ := os.ReadFile(cleanPath)
	if string(gotClean) != "v1-clean" {
		t.Fatalf("clean.txt = %q, want %q (turn 1 state preserved)", string(gotClean), "v1-clean")
	}
	gotConflict, _ := os.ReadFile(conflictPath)
	if string(gotConflict) != "manual-user-edit" {
		t.Fatalf("conflict.txt = %q, want manual user edit preserved", string(gotConflict))
	}
}

func TestDetachTurnsFromPreventsRewindDrift(t *testing.T) {
	mgr, root := newTestManager(t)
	keepPath := filepath.Join(root, "keep.txt")
	newPath := filepath.Join(root, "new.txt")
	writeFile(t, keepPath, "v0")

	mgr.BeginTurn(1, "turn 1")
	mgr.CaptureWrite(keepPath)
	writeFile(t, keepPath, "v1")
	mgr.CommitWrite(keepPath, "edit", "c1")

	mgr.BeginTurn(2, "turn 2 old")
	mgr.CaptureWrite(keepPath)
	writeFile(t, keepPath, "v2-old")
	mgr.CommitWrite(keepPath, "edit", "c2")

	// Rewind turn 2 with undoFiles=false: edits stay on disk, turn ownership is detached.
	mgr.DetachTurnsFrom(2)
	if counts := mgr.TurnFileCounts(); counts[2] != 0 {
		t.Fatalf("TurnFileCounts()[2] after DetachTurnsFrom(2) = %d, want 0", counts[2])
	}

	// Starting a new Turn 2 must stay Turn 2 (not auto-increment to 3).
	mgr.BeginTurn(2, "turn 2 replacement")
	if got := mgr.CurrentTurn(); got != 2 {
		t.Fatalf("CurrentTurn() = %d, want 2", got)
	}
	mgr.CaptureWrite(newPath)
	writeFile(t, newPath, "fresh")
	mgr.CommitWrite(newPath, "write_file", "c3")

	// Rewinding Turn 2 with undoFiles=true must revert new.txt without touching keep.txt.
	reverted, warnings, err := mgr.UndoFromTurnBestEffort(2)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("UndoFromTurnBestEffort(2): reverted=%v warnings=%v err=%v", reverted, warnings, err)
	}
	if len(reverted) != 1 || reverted[0] != "new.txt" {
		t.Fatalf("reverted = %v, want [new.txt]", reverted)
	}
	if got, _ := os.ReadFile(keepPath); string(got) != "v2-old" {
		t.Fatalf("keep.txt = %q, want v2-old preserved", string(got))
	}
}

func TestUndoFromTurnBestEffortUnwindsRejectWithoutResurrection(t *testing.T) {
	mgr, root := newTestManager(t)
	f := filepath.Join(root, "app.go")
	writeFile(t, f, "orig\n")

	mgr.BeginTurn(1, "edit app.go")
	mgr.CaptureWrite(f)
	writeFile(t, f, "v1\n")
	mgr.CommitWrite(f, "edit", "c1")

	if _, err := mgr.Reject("app.go", nil, ""); err != nil {
		t.Fatalf("Reject: %v", err)
	}

	// Rewinding Turn 1 must unwind both the write and its reject record so
	// a later /undo cannot resurrect the rejected "v1" bytes.
	if _, warnings, err := mgr.UndoFromTurnBestEffort(1); err != nil || len(warnings) != 0 {
		t.Fatalf("UndoFromTurnBestEffort(1): warnings=%v err=%v", warnings, err)
	}
	if _, err := mgr.Undo(1); err == nil {
		t.Fatal("expected nothing to undo after rewinding rejected turn")
	}
	if got, _ := os.ReadFile(f); string(got) != "orig\n" {
		t.Fatalf("app.go = %q, want orig", string(got))
	}
}

func TestUndoWithOptionsPreFlightsSkippedAndMultiFileBatch(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	root := t.TempDir()
	mgr, err := NewManager(root, "preflight-test", Options{MaxFileBytes: 16})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	bigPath := filepath.Join(root, "big.bin")
	writeFile(t, bigPath, strings.Repeat("x", 64))
	mgr.BeginTurn(1, "big edit")
	mgr.CaptureWrite(bigPath)
	writeFile(t, bigPath, strings.Repeat("y", 64))
	mgr.CommitWrite(bigPath, "write_file", "c1")

	if _, err := mgr.Undo(1); err == nil {
		t.Fatal("expected ErrTooLarge on skipped file")
	}
	// Oversized entry must remain tracked rather than silently evicted from m.stack.
	if diffOut, err := mgr.Diff(""); err != nil || !strings.Contains(diffOut, "big.bin") {
		t.Fatalf("Diff after failed Undo on skipped file = %q (err=%v), want big.bin still tracked", diffOut, err)
	}

	// Multi-file pre-flight: file 2 external modification must prevent file 1 from being mutated.
	mgr2, root2 := newTestManager(t)
	f1 := filepath.Join(root2, "one.txt")
	f2 := filepath.Join(root2, "two.txt")
	writeFile(t, f1, "1-orig")
	writeFile(t, f2, "2-orig")

	mgr2.BeginTurn(1, "two edits")
	mgr2.CaptureWrite(f1)
	writeFile(t, f1, "1-agent")
	mgr2.CommitWrite(f1, "edit", "c1")

	mgr2.CaptureWrite(f2)
	writeFile(t, f2, "2-agent")
	mgr2.CommitWrite(f2, "edit", "c2")

	// Externally modify f1 (second in LIFO order).
	writeFile(t, f1, "1-manual")
	if _, err := mgr2.Undo(2); err == nil {
		t.Fatal("expected Undo(2) to fail on f1 external modification")
	}
	// f2 must NOT have been reverted because pre-flight failed before writes.
	if got, _ := os.ReadFile(f2); string(got) != "2-agent" {
		t.Fatalf("f2 = %q, want 2-agent untouched after failed Undo(2) pre-flight", string(got))
	}
}

func TestLatestUndoTargetRespectsAcceptAllAndPOSIXPaths(t *testing.T) {
	mgr, root := newTestManager(t)
	f := filepath.Join(root, "AGENTS.md")
	writeFile(t, f, "old\n")

	mgr.BeginTurn(3, "Trim AGENTS.md")
	mgr.CaptureWrite(f)
	writeFile(t, f, "new\n")
	mgr.CommitWrite(f, "write_file", "c1")

	target, ok := mgr.LatestUndoTarget()
	if !ok || target.Path != "AGENTS.md" || target.Turn != 3 || target.TurnLabel != "Trim AGENTS.md" {
		t.Fatalf("LatestUndoTarget() = %+v, %v", target, ok)
	}
	if _, err := mgr.AcceptAll(); err != nil {
		t.Fatalf("AcceptAll: %v", err)
	}
	if mgr.PendingCount() != 0 {
		t.Fatalf("PendingCount() after AcceptAll = %d, want 0", mgr.PendingCount())
	}
	if _, ok := mgr.LatestUndoTarget(); ok {
		t.Fatal("LatestUndoTarget() should return false after AcceptAll")
	}

	if got := joinRootRel("/home/rob/app", "docs/AGENTS.md"); got != "/home/rob/app/docs/AGENTS.md" {
		t.Fatalf("joinRootRel POSIX = %q", got)
	}
	if rel, ok := relUnder("/home/rob/app", "/home/rob/app/docs/AGENTS.md"); !ok || rel != "docs/AGENTS.md" {
		t.Fatalf("relUnder POSIX = %q, %v", rel, ok)
	}
}
