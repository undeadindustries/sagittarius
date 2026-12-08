package snapshot

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestManager builds a Manager rooted at a temp dir, redirecting the
// Sagittarius home so the session index is isolated per test.
func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	mgr, err := NewManager(root, "test-session", Options{MaxFileBytes: 1024})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return mgr, root
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotReplayFromIndex(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	// First "process": record a write.
	mgr1, err := NewManager(root, "shared-session", Options{MaxFileBytes: 1024})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	abs := filepath.Join(root, "hello.txt")
	mgr1.CaptureWrite(abs)
	writeFile(t, abs, "first\n")
	mgr1.CommitWrite(abs, "write_file", "")

	// Second "process": a fresh Manager with the same session id replays the
	// index and sees the change.
	mgr2, err := NewManager(root, "shared-session", Options{MaxFileBytes: 1024})
	if err != nil {
		t.Fatalf("NewManager (replay): %v", err)
	}
	diff, err := mgr2.Diff("")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diff, "hello.txt") || !strings.Contains(diff, "+first") {
		t.Fatalf("replayed diff missing change:\n%s", diff)
	}

	// And it can undo the replayed change, removing the file.
	restored, err := mgr2.Undo(1)
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if len(restored) != 1 || restored[0] != "hello.txt" {
		t.Fatalf("Undo restored = %v, want [hello.txt]", restored)
	}
	if _, statErr := os.Stat(abs); !os.IsNotExist(statErr) {
		t.Fatalf("file still exists after undo (stat err = %v)", statErr)
	}

	// A third "process" replays the post-undo (empty) index: nothing to undo.
	mgr3, err := NewManager(root, "shared-session", Options{MaxFileBytes: 1024})
	if err != nil {
		t.Fatalf("NewManager (post-undo): %v", err)
	}
	if _, err := mgr3.Undo(1); err == nil {
		t.Fatal("expected nothing-to-undo after replaying post-undo index")
	}
}

func TestSnapshotTracksNewFile(t *testing.T) {
	mgr, root := newTestManager(t)
	abs := filepath.Join(root, "new.txt")

	mgr.CaptureWrite(abs) // file does not exist yet
	writeFile(t, abs, "hello\nworld\n")
	mgr.CommitWrite(abs, "write_file", "")

	got := mgr.ChangedFiles()
	if len(got) != 1 || got[0] != "new.txt" {
		t.Fatalf("ChangedFiles = %v, want [new.txt]", got)
	}

	diff, err := mgr.Diff("")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diff, "+hello") || !strings.Contains(diff, "+world") {
		t.Fatalf("diff missing added lines:\n%s", diff)
	}
}

func TestSnapshotDiffEditExistingFile(t *testing.T) {
	mgr, root := newTestManager(t)
	abs := filepath.Join(root, "a.txt")
	writeFile(t, abs, "one\ntwo\nthree\n")

	mgr.CaptureWrite(abs)
	writeFile(t, abs, "one\nTWO\nthree\n")
	mgr.CommitWrite(abs, "write_file", "")

	diff, err := mgr.Diff("")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diff, "-two") || !strings.Contains(diff, "+TWO") {
		t.Fatalf("unexpected diff:\n%s", diff)
	}
	if !strings.Contains(diff, " one") || !strings.Contains(diff, " three") {
		t.Fatalf("diff missing context lines:\n%s", diff)
	}
}

func TestSnapshotUndoRestoresBytes(t *testing.T) {
	mgr, root := newTestManager(t)
	abs := filepath.Join(root, "edit.txt")
	writeFile(t, abs, "original\n")

	mgr.CaptureWrite(abs)
	writeFile(t, abs, "changed\n")
	mgr.CommitWrite(abs, "write_file", "")

	restored, err := mgr.Undo(1)
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if len(restored) != 1 || restored[0] != "edit.txt" {
		t.Fatalf("restored = %v, want [edit.txt]", restored)
	}
	data, _ := os.ReadFile(abs)
	if string(data) != "original\n" {
		t.Fatalf("file content = %q, want original", string(data))
	}
	// After full undo, /diff shows no changes.
	diff, _ := mgr.Diff("")
	if diff != "" {
		t.Fatalf("expected empty diff after undo, got:\n%s", diff)
	}
}

func TestSnapshotUndoNewFileRemovesIt(t *testing.T) {
	mgr, root := newTestManager(t)
	abs := filepath.Join(root, "created.txt")

	mgr.CaptureWrite(abs)
	writeFile(t, abs, "data\n")
	mgr.CommitWrite(abs, "write_file", "")

	if _, err := mgr.Undo(1); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if _, err := os.Stat(abs); !os.IsNotExist(err) {
		t.Fatalf("expected file removed, stat err = %v", err)
	}
}

func TestSnapshotUndoEmptyStack(t *testing.T) {
	mgr, _ := newTestManager(t)
	if _, err := mgr.Undo(1); err == nil {
		t.Fatal("expected error undoing empty stack")
	}
}

func TestSnapshotOversizedFileSkipped(t *testing.T) {
	mgr, root := newTestManager(t)
	abs := filepath.Join(root, "big.txt")
	big := strings.Repeat("x", 2048) // exceeds the 1024 cap

	mgr.CaptureWrite(abs)
	writeFile(t, abs, big)
	mgr.CommitWrite(abs, "write_file", "")

	diff, err := mgr.Diff("")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diff, "too large") {
		t.Fatalf("expected oversize note, got:\n%s", diff)
	}
	// Undo of an oversized (metadata-only) change reports it cannot revert.
	if _, err := mgr.Undo(1); err == nil {
		t.Fatal("expected error undoing oversized change")
	}
}

func TestSnapshotDiffPathFilter(t *testing.T) {
	mgr, root := newTestManager(t)
	a := filepath.Join(root, "src", "a.txt")
	b := filepath.Join(root, "docs", "b.txt")
	mgr.CaptureWrite(a)
	writeFile(t, a, "a\n")
	mgr.CommitWrite(a, "write_file", "")
	mgr.CaptureWrite(b)
	writeFile(t, b, "b\n")
	mgr.CommitWrite(b, "write_file", "")

	diff, err := mgr.Diff("docs")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if strings.Contains(diff, "src/a.txt") || !strings.Contains(diff, "docs/b.txt") {
		t.Fatalf("filter did not scope to docs:\n%s", diff)
	}
}

func TestUnifiedDiffIdentical(t *testing.T) {
	if got := UnifiedDiff("same\n", "same\n", "f"); got != "" {
		t.Fatalf("expected empty diff, got %q", got)
	}
}

// TestSnapshotRootCanonicalized verifies the manager root is symlink-resolved
// like tools.NewWorkspace, so captures keyed on the real (EvalSymlinks'd) path
// the scheduler produces are tracked even when the project is opened via a
// symlinked working directory.
func TestSnapshotRootCanonicalized(t *testing.T) {
	// t.TempDir can itself sit under a symlink (macOS /var -> /private/var).
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	mgr, err := NewManager(link, "test-session", Options{MaxFileBytes: 1024})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	// The scheduler resolves write targets through Workspace.ResolvePath, which
	// returns the real path — simulate that by using realDir, not the symlink.
	abs := filepath.Join(realDir, "f.txt")
	mgr.CaptureWrite(abs)
	writeFile(t, abs, "hi\n")
	mgr.CommitWrite(abs, "write_file", "")

	got := mgr.ChangedFiles()
	if len(got) != 1 || got[0] != "f.txt" {
		t.Fatalf("ChangedFiles = %v, want [f.txt] (capture rejected by uncanonical root)", got)
	}
}

// TestSnapshotUndoFailurePreservesStack verifies that a failed restore leaves
// the change on the undo stack so the user can retry after fixing the cause,
// rather than silently dropping it.
func TestSnapshotUndoFailurePreservesStack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses file permission checks")
	}
	mgr, root := newTestManager(t)
	abs := filepath.Join(root, "edit.txt")
	writeFile(t, abs, "original\n")

	mgr.CaptureWrite(abs)
	writeFile(t, abs, "changed\n")
	mgr.CommitWrite(abs, "write_file", "")

	// Make the file unwritable so restore (os.WriteFile) fails.
	if err := os.Chmod(abs, 0o400); err != nil {
		t.Fatal(err)
	}
	restored, err := mgr.Undo(1)
	if err == nil {
		t.Fatal("expected undo error when restore fails")
	}
	if len(restored) != 0 {
		t.Fatalf("restored = %v, want none", restored)
	}

	// The change must still be tracked and retryable.
	if files := mgr.ChangedFiles(); len(files) != 1 || files[0] != "edit.txt" {
		t.Fatalf("ChangedFiles = %v, want [edit.txt] still tracked", files)
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err = mgr.Undo(1)
	if err != nil {
		t.Fatalf("retry Undo: %v", err)
	}
	if len(restored) != 1 || restored[0] != "edit.txt" {
		t.Fatalf("retry restored = %v, want [edit.txt]", restored)
	}
	if data, _ := os.ReadFile(abs); string(data) != "original\n" {
		t.Fatalf("content = %q, want original after retry", string(data))
	}
}

func TestNewManagerRejectsEmptyAndRelativeRoot(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	cases := []struct {
		name        string
		root        string
		errContains string
	}{
		{name: "empty", root: "", errContains: "required"},
		{name: "whitespace", root: "   ", errContains: "required"},
		{name: "dot", root: ".", errContains: "absolute path"},
		{name: "relative", root: "relative/project", errContains: "absolute path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, err := NewManager(tc.root, "sess", Options{})
			if err == nil {
				t.Fatalf("NewManager(%q) = %v, want error containing %q", tc.root, mgr, tc.errContains)
			}
			if !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("NewManager(%q) error = %q, want substring %q", tc.root, err.Error(), tc.errContains)
			}
		})
	}
}

type recordingSnapshotFS struct {
	osFS
	ops []string
}

func (r *recordingSnapshotFS) ReadFile(p string) ([]byte, error) {
	r.ops = append(r.ops, "ReadFile")
	return r.osFS.ReadFile(p)
}

func (r *recordingSnapshotFS) WriteFile(p string, d []byte, perm fs.FileMode) error {
	r.ops = append(r.ops, "WriteFile")
	return r.osFS.WriteFile(p, d, perm)
}

func (r *recordingSnapshotFS) Remove(p string) error {
	r.ops = append(r.ops, "Remove")
	return r.osFS.Remove(p)
}

func (r *recordingSnapshotFS) Stat(p string) (fs.FileInfo, error) {
	r.ops = append(r.ops, "Stat")
	return r.osFS.Stat(p)
}

func (r *recordingSnapshotFS) MkdirAll(p string, perm fs.FileMode) error {
	r.ops = append(r.ops, "MkdirAll")
	return r.osFS.MkdirAll(p, perm)
}

func TestManagerRoutesWorkspaceOpsThroughFileSystem(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	recFS := &recordingSnapshotFS{}
	mgr, err := NewManager(root, "fs-seam", Options{MaxFileBytes: 1024, FileSystem: recFS})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	target := filepath.Join(root, "created.txt")
	mgr.CaptureWrite(target)
	writeFile(t, target, "created\n")
	mgr.CommitWrite(target, "write_file", "")

	if _, err := mgr.Undo(1); err != nil {
		t.Fatalf("Undo: %v", err)
	}

	joined := strings.Join(recFS.ops, ",")
	for _, want := range []string{"Stat", "ReadFile", "Remove"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("FileSystem ops = %v, missing %s", recFS.ops, want)
		}
	}
}

func TestDiscardAndRemoveIndex(t *testing.T) {
	mgr, root := newTestManager(t)
	abs := filepath.Join(root, "tmp.txt")
	mgr.CaptureWrite(abs)
	writeFile(t, abs, "hello\n")
	mgr.CommitWrite(abs, "write_file", "")

	indexPath := mgr.IndexPath()
	if _, err := os.Stat(indexPath); err != nil {
		t.Fatalf("expected index file at %s: %v", indexPath, err)
	}

	if err := mgr.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("expected index file removed after Discard, stat err = %v", err)
	}
	if got := mgr.ChangedFiles(); len(got) != 0 {
		t.Fatalf("ChangedFiles after Discard = %v, want empty", got)
	}
	// Second Discard is idempotent.
	if err := mgr.Discard(); err != nil {
		t.Fatalf("second Discard: %v", err)
	}

	// Test RemoveIndex by workspace key + session id.
	mgr2, err := NewManager(root, "sweep-sess-1", Options{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	mgr2.CaptureWrite(abs)
	writeFile(t, abs, "hello2\n")
	mgr2.CommitWrite(abs, "write_file", "")
	if _, err := os.Stat(mgr2.IndexPath()); err != nil {
		t.Fatalf("expected index2 at %s: %v", mgr2.IndexPath(), err)
	}
	if err := RemoveIndex(root, "sweep-sess-1"); err != nil {
		t.Fatalf("RemoveIndex: %v", err)
	}
	if _, err := os.Stat(mgr2.IndexPath()); !os.IsNotExist(err) {
		t.Fatalf("expected index2 removed by RemoveIndex, stat err = %v", err)
	}
	// Missing file is a no-op.
	if err := RemoveIndex(root, "nonexistent-sess"); err != nil {
		t.Fatalf("RemoveIndex nonexistent: %v", err)
	}
}

func TestManagerPreexisting(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)

	root := t.TempDir()
	abs := filepath.Join(root, "file.txt")
	writeFile(t, abs, "v1\n")

	m1, err := NewManager(root, "pinned-1", Options{})
	if err != nil {
		t.Fatalf("NewManager m1: %v", err)
	}
	if m1.Preexisting() {
		t.Fatal("m1.Preexisting() = true on brand-new session, want false")
	}
	m1.CaptureWrite(abs)
	writeFile(t, abs, "v2\n")
	m1.CommitWrite(abs, "write_file", "")

	// Opening a second manager with the same pinned session ID must see Preexisting=true.
	m2, err := NewManager(root, "pinned-1", Options{})
	if err != nil {
		t.Fatalf("NewManager m2: %v", err)
	}
	if !m2.Preexisting() {
		t.Fatal("m2.Preexisting() = false for existing index file, want true")
	}
}

func TestUndoExternalModificationGuards(t *testing.T) {
	t.Run("user edit after agent write refuses without force and preserves user bytes", func(t *testing.T) {
		mgr, root := newTestManager(t)
		abs := filepath.Join(root, "app.go")
		writeFile(t, abs, "before\n")

		mgr.CaptureWrite(abs)
		writeFile(t, abs, "agent-v1\n")
		mgr.CommitWrite(abs, "write_file", "")

		// User edits the file in an editor after the agent wrote it.
		writeFile(t, abs, "user-edit\n")

		restored, err := mgr.Undo(1)
		if err == nil {
			t.Fatal("expected Undo to refuse clobbering user edit")
		}
		if !strings.Contains(err.Error(), ErrExternalModification.Error()) {
			t.Fatalf("err = %v, want %q", err, ErrExternalModification)
		}
		if len(restored) != 0 {
			t.Fatalf("restored = %v, want empty", restored)
		}
		got, readErr := os.ReadFile(abs)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(got) != "user-edit\n" {
			t.Fatalf("disk content = %q, want %q", got, "user-edit\n")
		}
		// Entry stays on the stack so --force can still revert it.
		restored, err = mgr.UndoWithOptions(1, UndoOptions{Force: true})
		if err != nil {
			t.Fatalf("UndoWithOptions(Force): %v", err)
		}
		if len(restored) != 1 || restored[0] != "app.go" {
			t.Fatalf("restored = %v, want [app.go]", restored)
		}
		got, readErr = os.ReadFile(abs)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(got) != "before\n" {
			t.Fatalf("disk content after force undo = %q, want %q", got, "before\n")
		}
	})

	t.Run("same-length external edit still detected by content comparison", func(t *testing.T) {
		mgr, root := newTestManager(t)
		abs := filepath.Join(root, "same_len.txt")
		writeFile(t, abs, "0000\n")

		mgr.CaptureWrite(abs)
		writeFile(t, abs, "AAAA\n")
		mgr.CommitWrite(abs, "write_file", "")

		writeFile(t, abs, "BBBB\n")
		if _, err := mgr.Undo(1); err == nil {
			t.Fatal("expected same-length edit to be rejected")
		}
	})

	t.Run("file deleted externally after agent write refuses without force", func(t *testing.T) {
		mgr, root := newTestManager(t)
		abs := filepath.Join(root, "gone.txt")
		writeFile(t, abs, "initial\n")

		mgr.CaptureWrite(abs)
		writeFile(t, abs, "updated\n")
		mgr.CommitWrite(abs, "write_file", "")

		if err := os.Remove(abs); err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Undo(1); err == nil {
			t.Fatal("expected external deletion to be rejected without force")
		}
		if _, err := mgr.UndoWithOptions(1, UndoOptions{Force: true}); err != nil {
			t.Fatalf("Force undo after external deletion: %v", err)
		}
		got, err := os.ReadFile(abs)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "initial\n" {
			t.Fatalf("restored = %q, want %q", got, "initial\n")
		}
	})

	t.Run("already reverted or already deleted created file succeeds without force", func(t *testing.T) {
		mgr, root := newTestManager(t)
		created := filepath.Join(root, "created.txt")
		mgr.CaptureWrite(created)
		writeFile(t, created, "new-body\n")
		mgr.CommitWrite(created, "write_file", "")
		if err := os.Remove(created); err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Undo(1); err != nil {
			t.Fatalf("Undo on already-deleted created file: %v", err)
		}

		edited := filepath.Join(root, "edited.txt")
		writeFile(t, edited, "v0\n")
		mgr.CaptureWrite(edited)
		writeFile(t, edited, "v1-agent\n")
		mgr.CommitWrite(edited, "write_file", "")
		writeFile(t, edited, "v0\n") // user already reverted manually
		if _, err := mgr.Undo(1); err != nil {
			t.Fatalf("Undo on manually-reverted file: %v", err)
		}
	})
}
