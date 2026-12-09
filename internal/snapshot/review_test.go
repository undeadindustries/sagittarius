package snapshot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLegacyV1IndexReplay(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	abs := filepath.Join(root, "legacy.txt")
	if err := os.WriteFile(abs, []byte("after\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m1, err := NewManager(root, "legacy-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Write a raw v1 JSONL record (no kind, no turn, no afterExisted).
	v1Line := `{"path":"legacy.txt","tool":"write_file","before":"before\n","after":"after\n","existed":true,"seq":1,"time":"2026-01-01T00:00:00Z"}` + "\n"
	if err := os.WriteFile(m1.IndexPath(), []byte(v1Line), 0o600); err != nil {
		t.Fatal(err)
	}

	m2, err := NewManager(root, "legacy-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	files := m2.Files()
	if len(files) != 1 || files[0].Path != "legacy.txt" || !files[0].Pending {
		t.Fatalf("unexpected replayed files: %+v", files)
	}
	fd, err := m2.FileDiff("legacy.txt", View{Mode: ViewSession})
	if err != nil || len(fd.Hunks) != 1 {
		t.Fatalf("FileDiff err=%v hunks=%d", err, len(fd.Hunks))
	}
	res, err := m2.Reject("legacy.txt", []string{fd.Hunks[0].ID}, fd.NewHash)
	if err != nil {
		t.Fatalf("Reject legacy hunk: %v", err)
	}
	if res.Seq != 2 {
		t.Fatalf("got seq=%d want 2", res.Seq)
	}
	got, _ := os.ReadFile(abs)
	if string(got) != "before\n" {
		t.Fatalf("disk content = %q, want %q", string(got), "before\n")
	}
}

func TestRejectAndAcceptHunkByteExactAndUndo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	abs := filepath.Join(root, "crlf.txt")

	// UTF-8 BOM + CRLF + two separated hunks + no trailing newline.
	before := "\xef\xbb\xbf1\r\n2\r\n3\r\n4\r\n5\r\n6\r\n7\r\n8\r\n9\r\n10\r\n11\r\n12"
	after := "\xef\xbb\xbf1\r\nTWO\r\n3\r\n4\r\n5\r\n6\r\n7\r\n8\r\n9\r\n10\r\nELEVEN\r\n12"
	if err := os.WriteFile(abs, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := NewManager(root, "hunk-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	var changeCalls atomic.Int32
	m.OnChange(func() { changeCalls.Add(1) })

	m.BeginTurn(1, "update two lines\nwith newline")
	m.CaptureWrite(abs)
	if err := os.WriteFile(abs, []byte(after), 0o644); err != nil {
		t.Fatal(err)
	}
	m.CommitWrite(abs, "edit", "call-1")

	files, turns, _ := m.ListSummary()
	if len(files) != 1 || len(files[0].CallIDs) != 1 || files[0].CallIDs[0] != "call-1" {
		t.Fatalf("unexpected files: %+v", files)
	}
	if len(turns) != 1 || turns[0].Label != "update two lines with newline" || !turns[0].CanReject {
		t.Fatalf("unexpected turns: %+v", turns)
	}

	fd, err := m.FileDiff("crlf.txt", View{Mode: ViewSession})
	if err != nil || len(fd.Hunks) != 2 {
		t.Fatalf("FileDiff err=%v len=%d", err, len(fd.Hunks))
	}

	// Reject only hunk 0: line 2 reverts to "2", line 11 stays "ELEVEN", BOM/CRLF/no-EOL exact.
	rej, err := m.Reject("crlf.txt", []string{fd.Hunks[0].ID}, fd.NewHash)
	if err != nil {
		t.Fatalf("Reject hunk 0: %v", err)
	}
	gotBytes, _ := os.ReadFile(abs)
	wantAfterPartialReject := "\xef\xbb\xbf1\r\n2\r\n3\r\n4\r\n5\r\n6\r\n7\r\n8\r\n9\r\n10\r\nELEVEN\r\n12"
	if string(gotBytes) != wantAfterPartialReject {
		t.Fatalf("partial reject bytes = %q, want %q", string(gotBytes), wantAfterPartialReject)
	}

	// UndoSeq with wrong seq fails cleanly.
	if _, err := m.UndoSeq(rej.Seq-1, 1); !errors.Is(err, ErrStaleHunk) {
		t.Fatalf("UndoSeq wrong seq err=%v, want ErrStaleHunk", err)
	}
	// UndoSeq with matching seq restores the rejected hunk.
	if _, err := m.UndoSeq(rej.Seq, 1); err != nil {
		t.Fatalf("UndoSeq: %v", err)
	}
	gotBytes, _ = os.ReadFile(abs)
	if string(gotBytes) != after {
		t.Fatalf("after UndoSeq = %q, want %q", string(gotBytes), after)
	}

	// Accept hunk 0 only: leaves hunk 1 pending, disk untouched.
	if _, err := m.Accept("crlf.txt", []string{fd.Hunks[0].ID}); err != nil {
		t.Fatalf("Accept hunk 0: %v", err)
	}
	fd2, err := m.FileDiff("crlf.txt", View{Mode: ViewSession})
	if err != nil || len(fd2.Hunks) != 1 {
		t.Fatalf("after accept hunk 0: err=%v hunks=%d", err, len(fd2.Hunks))
	}
	if m.PendingCount() != 1 {
		t.Fatalf("PendingCount = %d, want 1", m.PendingCount())
	}

	// Accept remaining file -> pending count becomes 0, survives reload.
	if _, err := m.Accept("crlf.txt", nil); err != nil {
		t.Fatalf("Accept file: %v", err)
	}
	if m.PendingCount() != 0 {
		t.Fatalf("PendingCount = %d, want 0", m.PendingCount())
	}

	mReload, err := NewManager(root, "hunk-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if mReload.PendingCount() != 0 {
		t.Fatalf("reloaded PendingCount = %d, want 0", mReload.PendingCount())
	}

	// Add a second write, then Undo past accept.upto -> accept dropped, file pending again.
	after2 := after + "\r\nextra"
	m.CaptureWrite(abs)
	if err := os.WriteFile(abs, []byte(after2), 0o644); err != nil {
		t.Fatal(err)
	}
	m.CommitWrite(abs, "edit", "call-2")
	if m.PendingCount() != 1 {
		t.Fatalf("after write 2 PendingCount = %d, want 1", m.PendingCount())
	}
	// Undo write 2 (seq 3 > accept.upto 1): accept still covers seq 1, so pending drops back to 0.
	if _, err := m.Undo(1); err != nil {
		t.Fatalf("Undo write 2: %v", err)
	}
	if m.PendingCount() != 0 {
		t.Fatalf("after undoing post-accept write PendingCount = %d, want 0", m.PendingCount())
	}
	// Wait: add write 2 again, accept it (upto=3), then undo write 2 (seq 3 <= upto 3) -> accept dropped -> seq 1 is pending again!
	m.CaptureWrite(abs)
	if err := os.WriteFile(abs, []byte(after2), 0o644); err != nil {
		t.Fatal(err)
	}
	m.CommitWrite(abs, "edit", "call-3")
	if _, err := m.AcceptAll(); err != nil {
		t.Fatalf("AcceptAll: %v", err)
	}
	if m.PendingCount() != 0 {
		t.Fatalf("after AcceptAll PendingCount = %d, want 0", m.PendingCount())
	}
	if _, err := m.Undo(1); err != nil {
		t.Fatalf("Undo accepted write: %v", err)
	}
	if m.PendingCount() != 1 {
		t.Fatalf("undoing accepted write should drop accept and restore pending, got %d", m.PendingCount())
	}
	if changeCalls.Load() == 0 {
		t.Fatal("expected OnChange callbacks to fire")
	}
}

func TestRejectNewFileRemovesAndUndoRestores(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	abs := filepath.Join(root, "new.go")

	m, err := NewManager(root, "new-file-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	m.BeginTurn(1, "create new.go")
	m.CaptureWrite(abs)
	if err := os.WriteFile(abs, []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.CommitWrite(abs, "write_file", "c1")

	fd, err := m.FileDiff("new.go", View{Mode: ViewSession})
	if err != nil || fd.Status != "added" || len(fd.Hunks) != 1 {
		t.Fatalf("unexpected diff: %+v err=%v", fd, err)
	}
	rej, err := m.Reject("new.go", []string{fd.Hunks[0].ID}, fd.NewHash)
	if err != nil {
		t.Fatalf("Reject new file: %v", err)
	}
	if _, err := os.Stat(abs); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected new.go removed, stat err=%v", err)
	}
	if m.PendingCount() != 0 {
		t.Fatalf("PendingCount = %d, want 0", m.PendingCount())
	}
	if _, err := m.UndoSeq(rej.Seq, 1); err != nil {
		t.Fatalf("UndoSeq restore: %v", err)
	}
	got, err := os.ReadFile(abs)
	if err != nil || string(got) != "package p\n" {
		t.Fatalf("restored = %q err=%v", string(got), err)
	}
}

func TestRejectTurnSupersededAndExternalConflict(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	a := filepath.Join(root, "a.txt")
	b := filepath.Join(root, "b.txt")
	if err := os.WriteFile(a, []byte("a0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("b0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := NewManager(root, "turn-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Turn 1 edits a and b.
	m.BeginTurn(1, "turn one")
	m.CaptureWrite(a)
	_ = os.WriteFile(a, []byte("a1\n"), 0o644)
	m.CommitWrite(a, "edit", "c1")
	m.CaptureWrite(b)
	_ = os.WriteFile(b, []byte("b1\n"), 0o644)
	m.CommitWrite(b, "edit", "c2")

	// Turn 2 also edits a.
	m.BeginTurn(2, "turn two")
	m.CaptureWrite(a)
	_ = os.WriteFile(a, []byte("a2\n"), 0o644)
	m.CommitWrite(a, "edit", "c3")

	_, turns, _ := m.ListSummary()
	if len(turns) != 2 || turns[0].CanReject || !turns[1].CanReject {
		t.Fatalf("expected turn 1 non-rejectable and turn 2 rejectable: %+v", turns)
	}
	if _, err := m.RejectTurn(1); !errors.Is(err, ErrTurnSuperseded) {
		t.Fatalf("RejectTurn(1) err=%v want ErrTurnSuperseded", err)
	}

	// External edit on a blocks RejectTurn(2).
	_ = os.WriteFile(a, []byte("user-edit\n"), 0o644)
	if _, err := m.RejectTurn(2); !errors.Is(err, ErrExternalModification) {
		t.Fatalf("RejectTurn(2) with external edit err=%v want ErrExternalModification", err)
	}

	// Restore agent bytes and reject Turn 2 cleanly.
	_ = os.WriteFile(a, []byte("a2\n"), 0o644)
	res, err := m.RejectTurn(2)
	if err != nil || len(res.Paths) != 1 || res.Paths[0] != "a.txt" {
		t.Fatalf("RejectTurn(2) res=%+v err=%v", res, err)
	}
	gotA, _ := os.ReadFile(a)
	if string(gotA) != "a1\n" {
		t.Fatalf("a.txt = %q, want a1", string(gotA))
	}
}

type failingWriteFS struct {
	osFS
	failOnSuffix string
}

func (f failingWriteFS) WriteFile(path string, data []byte, perm fs.FileMode) error {
	if f.failOnSuffix != "" && strings.HasSuffix(path, f.failOnSuffix) {
		return errors.New("simulated SSH drop")
	}
	return f.osFS.WriteFile(path, data, perm)
}

func TestRejectTurnRollsBackOnMidBatchHostFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	a := filepath.Join(root, "a.txt")
	b := filepath.Join(root, "b.txt")
	_ = os.WriteFile(a, []byte("a0\n"), 0o644)
	_ = os.WriteFile(b, []byte("b0\n"), 0o644)

	ff := failingWriteFS{failOnSuffix: "b.txt"}
	m, err := NewManager(root, "fail-batch-sess", Options{FileSystem: ff})
	if err != nil {
		t.Fatal(err)
	}
	m.BeginTurn(1, "edit two files")
	m.CaptureWrite(a)
	_ = os.WriteFile(a, []byte("a1\n"), 0o644)
	m.CommitWrite(a, "edit", "c1")
	m.CaptureWrite(b)
	_ = os.WriteFile(b, []byte("b1\n"), 0o644)
	m.CommitWrite(b, "edit", "c2")

	seqBefore := len(m.Files())
	if _, err := m.RejectTurn(1); err == nil {
		t.Fatal("expected RejectTurn to fail when b.txt write fails")
	}
	// a.txt must have been rolled back to a1 and ZERO phantom reject records committed.
	gotA, _ := os.ReadFile(a)
	if string(gotA) != "a1\n" {
		t.Fatalf("a.txt not rolled back: got %q want a1", string(gotA))
	}
	if got := len(m.Files()); got != seqBefore {
		t.Fatalf("pending files changed after failed reject: got %d want %d", got, seqBefore)
	}
}

func TestBinaryAndOversizedFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	bin := filepath.Join(root, "data.bin")
	big := filepath.Join(root, "big.txt")

	_ = os.WriteFile(bin, []byte{0x00, 0x01, 0x02}, 0o644)
	m, err := NewManager(root, "bin-big-sess", Options{MaxFileBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	m.BeginTurn(1, "binary and big")
	m.CaptureWrite(bin)
	_ = os.WriteFile(bin, []byte{0x00, 0x09, 0x08}, 0o644)
	m.CommitWrite(bin, "write_file", "c1")

	m.CaptureWrite(big)
	_ = os.WriteFile(big, []byte(strings.Repeat("x", 128)), 0o644)
	m.CommitWrite(big, "write_file", "c2")

	fdBin, err := m.FileDiff("data.bin", View{Mode: ViewSession})
	if err != nil || !fdBin.Binary || len(fdBin.Hunks) != 0 {
		t.Fatalf("binary diff unexpected: %+v err=%v", fdBin, err)
	}
	if _, err := m.Reject("data.bin", []string{"fake"}, fdBin.NewHash); !errors.Is(err, ErrBinaryUnsupported) {
		t.Fatalf("hunk reject on binary err=%v, want ErrBinaryUnsupported", err)
	}
	// Full-file reject on binary restores original bytes.
	if _, err := m.Reject("data.bin", nil, fdBin.NewHash); err != nil {
		t.Fatalf("full-file binary reject: %v", err)
	}
	gotBin, _ := os.ReadFile(bin)
	if string(gotBin) != string([]byte{0x00, 0x01, 0x02}) {
		t.Fatalf("binary bytes not restored: %x", gotBin)
	}

	fdBig, err := m.FileDiff("big.txt", View{Mode: ViewSession})
	if err != nil || !fdBig.TooLarge {
		t.Fatalf("big diff unexpected: %+v err=%v", fdBig, err)
	}
	if _, err := m.Reject("big.txt", nil, ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("reject big err=%v, want ErrTooLarge", err)
	}
}

func TestConcurrentRejectAndCommitWriteRace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	f1 := filepath.Join(root, "f1.txt")
	f2 := filepath.Join(root, "f2.txt")
	_ = os.WriteFile(f1, []byte("init1\n"), 0o644)
	_ = os.WriteFile(f2, []byte("init2\n"), 0o644)

	m, err := NewManager(root, "race-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	m.BeginTurn(1, "race")
	m.CaptureWrite(f1)
	_ = os.WriteFile(f1, []byte("edit1\n"), 0o644)
	m.CommitWrite(f1, "edit", "c1")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			m.CaptureWrite(f2)
			_ = os.WriteFile(f2, []byte(fmt.Sprintf("v%d\n", i)), 0o644)
			m.CommitWrite(f2, "edit", fmt.Sprintf("c-%d", i))
			_, _, _ = m.ListSummary()
		}
	}()
	go func() {
		defer wg.Done()
		fd, err := m.FileDiff("f1.txt", View{Mode: ViewSession})
		if err == nil && len(fd.Hunks) > 0 {
			_, _ = m.Reject("f1.txt", []string{fd.Hunks[0].ID}, fd.NewHash)
		}
		_, _ = m.Accept("f2.txt", nil)
	}()
	wg.Wait()
}

func TestCaptureWithoutCommitDoesNotPoisonFirstBefore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	abs := filepath.Join(root, "main.go")
	orig := "package main\nfunc main() {}\n"
	if err := os.WriteFile(abs, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := NewManager(root, "capture-fail-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	m.BeginTurn(1, "failed edit then real edit")
	// Simulate failed edit tool: CaptureWrite called, CommitWrite skipped.
	m.CaptureWrite(abs)

	if m.PendingCount() != 0 || len(m.Files()) != 0 {
		t.Fatalf("failed CaptureWrite poisoned pending changes: count=%d files=%+v", m.PendingCount(), m.Files())
	}
	if _, err := m.AcceptAll(); err != nil {
		t.Fatalf("AcceptAll: %v", err)
	}

	// Now a real edit succeeds; Reject must restore orig, NOT delete main.go!
	m.CaptureWrite(abs)
	if err := os.WriteFile(abs, []byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.CommitWrite(abs, "edit", "c1")

	if _, err := m.Reject("main.go", nil, ""); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	got, err := os.ReadFile(abs)
	if err != nil || string(got) != orig {
		t.Fatalf("main.go after reject = %q err=%v, want %q", string(got), err, orig)
	}
}

func TestRejectTurnReconcilesAcceptsAndUndoSeqWrapsConflict(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	abs := filepath.Join(root, "a.go")
	_ = os.WriteFile(abs, []byte("v0\n"), 0o644)

	m, err := NewManager(root, "accept-turn-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	m.BeginTurn(1, "edit a")
	m.CaptureWrite(abs)
	_ = os.WriteFile(abs, []byte("v1\n"), 0o644)
	m.CommitWrite(abs, "edit", "c1")

	if _, err := m.Accept("a.go", nil); err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if m.PendingCount() != 0 {
		t.Fatalf("PendingCount = %d, want 0", m.PendingCount())
	}
	rej, err := m.RejectTurn(1)
	if err != nil {
		t.Fatalf("RejectTurn(1): %v", err)
	}
	// Accept baseline must be reconciled so no inverted pending diff appears.
	if m.PendingCount() != 0 {
		t.Fatalf("after Accept+RejectTurn PendingCount = %d, want 0", m.PendingCount())
	}
	// Reload from disk to verify index rewrite persisted reconciled accepts.
	mReload, err := NewManager(root, "accept-turn-sess", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if mReload.PendingCount() != 0 {
		t.Fatalf("reloaded PendingCount = %d, want 0", mReload.PendingCount())
	}

	// External edit before UndoSeq must return wrapped ErrExternalModification.
	_ = os.WriteFile(abs, []byte("external\n"), 0o644)
	if _, err := m.UndoSeq(rej.Seq, rej.Count); !errors.Is(err, ErrExternalModification) {
		t.Fatalf("UndoSeq on external edit err=%v, want ErrExternalModification", err)
	}
}

// TestRejectNonPendingFileIsStale covers a stale review UI rejecting a file
// whose change was already accepted or reverted: Reject must fail with
// ErrStaleHunk before touching disk and must not push a reject record.
func TestRejectNonPendingFileIsStale(t *testing.T) {
	tests := []struct {
		name    string
		resolve func(t *testing.T, m *Manager)
	}{
		{
			name: "accepted",
			resolve: func(t *testing.T, m *Manager) {
				t.Helper()
				if _, err := m.Accept("f.txt", nil); err != nil {
					t.Fatalf("Accept: %v", err)
				}
			},
		},
		{
			name: "already rejected",
			resolve: func(t *testing.T, m *Manager) {
				t.Helper()
				if _, err := m.Reject("f.txt", nil, ""); err != nil {
					t.Fatalf("first Reject: %v", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			root := t.TempDir()
			abs := filepath.Join(root, "f.txt")
			if err := os.WriteFile(abs, []byte("before\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(root, "stale-reject-sess", Options{})
			if err != nil {
				t.Fatal(err)
			}
			m.BeginTurn(1, "edit f.txt")
			m.CaptureWrite(abs)
			if err := os.WriteFile(abs, []byte("after\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			m.CommitWrite(abs, "edit", "c1")
			tt.resolve(t, m)

			// An external edit proves Reject returns before reading disk:
			// otherwise it would report ErrExternalModification instead.
			const external = "external\n"
			if err := os.WriteFile(abs, []byte(external), 0o644); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			stackLen := len(m.stack)
			m.mu.Unlock()

			_, err = m.Reject("f.txt", nil, "")
			if !errors.Is(err, ErrStaleHunk) {
				t.Fatalf("Reject non-pending err = %v, want ErrStaleHunk", err)
			}
			got, readErr := os.ReadFile(abs)
			if readErr != nil || string(got) != external {
				t.Fatalf("disk = %q err=%v, want untouched %q", string(got), readErr, external)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(m.stack) != stackLen {
				t.Fatalf("undo stack grew from %d to %d on a stale reject", stackLen, len(m.stack))
			}
		})
	}
}
