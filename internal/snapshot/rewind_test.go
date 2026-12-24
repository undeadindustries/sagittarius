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
