package fswatch

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func waitBatch(t *testing.T, ch <-chan Batch, timeout time.Duration, pred func(Batch) bool) Batch {
	t.Helper()
	deadline := time.After(timeout)
	var seen []Batch
	for {
		select {
		case b := <-ch:
			seen = append(seen, b)
			if pred(b) {
				return b
			}
		case <-deadline:
			t.Fatalf("timed out waiting for matching batch; received: %+v", seen)
		}
	}
}

func TestWatcherCreateModifyAtomicRenameDelete(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sub := filepath.Join(root, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	batches := make(chan Batch, 16)
	w, err := New(Config{
		Root:     root,
		Debounce: 30 * time.Millisecond,
		MaxWait:  120 * time.Millisecond,
	}, func(b Batch) {
		batches <- b
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = w.Close() }()

	st, err := w.SetTargets([]string{""}, []string{"pkg/main.go"}, false)
	if err != nil {
		t.Fatalf("SetTargets: %v", err)
	}
	if st.WatchedDirs != 2 || st.Partial {
		t.Fatalf("Status = %+v, want WatchedDirs=2 Partial=false", st)
	}

	// 1. Create file in root.
	rootFile := filepath.Join(root, "hello.txt")
	if err := os.WriteFile(rootFile, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return slices.Contains(b.Paths, "hello.txt")
	})

	// 2. Atomic write+rename inside watched file's parent dir (pkg/).
	tmp := filepath.Join(sub, ".main.go.tmp")
	target := filepath.Join(sub, "main.go")
	if err := os.WriteFile(tmp, []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, target); err != nil {
		t.Fatal(err)
	}
	waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return slices.Contains(b.Paths, "pkg/main.go")
	})

	// 3. Remove file in root.
	if err := os.Remove(rootFile); err != nil {
		t.Fatal(err)
	}
	waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return slices.Contains(b.Paths, "hello.txt")
	})
}

func TestWatcherGitSentinelsAndNoiseFiltering(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	refsHeads := filepath.Join(root, ".git", "refs", "heads")
	trashDir := filepath.Join(root, ".sagittarius", "trash")
	if err := os.MkdirAll(refsHeads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(trashDir, 0o755); err != nil {
		t.Fatal(err)
	}

	batches := make(chan Batch, 16)
	w, err := New(Config{
		Root:     root,
		Debounce: 30 * time.Millisecond,
		MaxWait:  100 * time.Millisecond,
	}, func(b Batch) {
		batches <- b
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = w.Close() }()

	if _, err := w.SetTargets([]string{""}, nil, true); err != nil {
		t.Fatalf("SetTargets: %v", err)
	}

	// Noise files (.git/index.lock, .DS_Store) must not trigger events.
	if err := os.WriteFile(filepath.Join(root, ".git", "index.lock"), []byte("lock"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".DS_Store"), []byte("ds"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-batches:
		t.Fatalf("expected noise files to be ignored, got %+v", b)
	case <-time.After(150 * time.Millisecond):
	}

	// Updating .git/HEAD must emit GitChanged without leaking ".git/HEAD" in Paths.
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return b.GitChanged
	})
	if len(b.Paths) != 0 {
		t.Fatalf("expected empty Paths on git sentinel change, got %v", b.Paths)
	}
}

func TestWatcherConfinementCapsAndOverflow(t *testing.T) {
	t.Parallel()

	outside := t.TempDir()
	root := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	bigDir := filepath.Join(root, "big")
	if err := os.MkdirAll(bigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if err := os.WriteFile(filepath.Join(bigDir, fmt.Sprintf("f%d.txt", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	batches := make(chan Batch, 16)
	w, err := New(Config{
		Root:          root,
		Debounce:      40 * time.Millisecond,
		MaxWait:       150 * time.Millisecond,
		MaxDirs:       4,
		MaxBatchPaths: 2,
		MaxDirEntries: 4, // bigDir has 6 entries -> skipped with Partial=true
	}, func(b Batch) {
		batches <- b
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = w.Close() }()

	// Attempt to watch out-of-root paths, symlink escape, blocked paths, and bigDir.
	st, err := w.SetTargets([]string{
		"",
		"../outside",
		"/etc",
		"escape",
		".sagittarius/trash",
		"Library/CloudStorage",
		"big",
	}, nil, false)
	if err != nil {
		t.Fatalf("SetTargets: %v", err)
	}
	if st.WatchedDirs != 1 || !st.Partial {
		t.Fatalf("Status = %+v, want WatchedDirs=1 Partial=true", st)
	}

	// Burst 4 files in root -> exceeds MaxBatchPaths=2 -> Overflow=true.
	for i := range 4 {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("burst-%d.txt", i)), []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b := waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return b.Overflow
	})
	if len(b.Paths) > 2 {
		t.Fatalf("Paths len = %d, want <= 2", len(b.Paths))
	}
}

func TestWatcherRewatchesDeletedAndRecreatedDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sub := filepath.Join(root, "dist")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	batches := make(chan Batch, 32)
	w, err := New(Config{
		Root:     root,
		Debounce: 25 * time.Millisecond,
		MaxWait:  100 * time.Millisecond,
	}, func(b Batch) {
		batches <- b
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = w.Close() }()

	if st, err := w.SetTargets([]string{"", "dist"}, nil, false); err != nil || st.WatchedDirs != 2 {
		t.Fatalf("initial SetTargets = %+v, err=%v", st, err)
	}

	// Remove and recreate the watched directory (kernel drops the old watch).
	// Wait for the delete event first so fsnotify's loop processes IN_IGNORED
	// before recreating the directory (which on ext4/tmpfs can reuse the same inode).
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return slices.Contains(b.Paths, "dist")
	})
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Re-applying the same target list must detect the dropped watch and re-add dist.
	if st, err := w.SetTargets([]string{"", "dist"}, nil, false); err != nil || st.WatchedDirs != 2 {
		t.Fatalf("reconciled SetTargets = %+v, err=%v", st, err)
	}

	if err := os.WriteFile(filepath.Join(sub, "bundle.js"), []byte("console.log(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return slices.Contains(b.Paths, "dist/bundle.js")
	})
}

func TestWatcherCustomProjectDirBlocksTrashAndSnapshots(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, rel := range []string{
		".agent/trash",
		".agent/snapshots",
		".sagittarius/trash",
		".sagittarius/snapshots",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	batches := make(chan Batch, 16)
	w, err := New(Config{
		Root:           root,
		ProjectDirName: ".agent",
		Debounce:       25 * time.Millisecond,
		MaxWait:        100 * time.Millisecond,
	}, func(b Batch) {
		batches <- b
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = w.Close() }()

	// Explicit watches on .agent/{trash,snapshots} and .sagittarius/{trash,snapshots}
	// must all be rejected while watching .agent itself succeeds.
	st, err := w.SetTargets([]string{
		".agent",
		".agent/trash",
		".agent/snapshots",
		".sagittarius/trash",
		".sagittarius/snapshots",
	}, nil, false)
	if err != nil {
		t.Fatalf("SetTargets: %v", err)
	}
	if st.WatchedDirs != 1 {
		t.Fatalf("Status = %+v, want WatchedDirs=1 (only .agent)", st)
	}

	// Verify event-level suppression inside .agent/trash and .agent/snapshots.
	for _, tc := range []struct {
		rel  string
		want bool
	}{
		{".agent/trash", true},
		{".agent/trash/t-1/payload", true},
		{".AGENT/Snapshots/s.jsonl", true},
		{".sagittarius/trash/t-1/payload", true},
		{".sagittarius/snapshots/s.jsonl", true},
		{".agent/settings.json", false},
		{"src/main.go", false},
	} {
		if got := isBlockedRelPath(tc.rel, ".agent"); got != tc.want {
			t.Errorf("isBlockedRelPath(%q, .agent) = %v, want %v", tc.rel, got, tc.want)
		}
	}

	// Touching .agent/settings.json emits an event while creating/removing a
	// nested entry under .agent/trash must remain suppressed.
	if err := os.WriteFile(filepath.Join(root, ".agent", "trash", "noise.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agent", "snapshots", "snap.jsonl"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-batches:
		t.Fatalf("expected .agent/{trash,snapshots} writes to be suppressed, got %+v", b)
	case <-time.After(150 * time.Millisecond):
	}

	if err := os.WriteFile(filepath.Join(root, ".agent", "settings.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitBatch(t, batches, 2*time.Second, func(b Batch) bool {
		return slices.Contains(b.Paths, ".agent/settings.json")
	})
}
