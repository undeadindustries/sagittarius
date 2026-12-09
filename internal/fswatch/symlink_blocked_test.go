package fswatch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestWatcherRejectsSymlinksIntoBlockedSubtrees guards the post-resolution
// blocked-path check: a symlink whose own name looks harmless must not let a
// client spend OS watches on trash, snapshot, or cloud-storage subtrees, either
// as an expanded directory or as the parent of an open file.
func TestWatcherRejectsSymlinksIntoBlockedSubtrees(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target string // workspace-relative blocked directory the link points at
		dirs   []string
		files  []string
	}{
		{name: "dir link to trash", target: ".sagittarius/trash", dirs: []string{"link"}},
		{name: "dir link to snapshots child", target: ".sagittarius/snapshots/abc", dirs: []string{"link"}},
		{name: "dir link to cloud storage", target: "Library/CloudStorage", dirs: []string{"link"}},
		{name: "file parent via link to trash", target: ".sagittarius/trash", files: []string{"link/note.txt"}},
		{name: "nested path through link", target: ".sagittarius/trash", dirs: []string{"link/inner"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			blocked := filepath.Join(root, filepath.FromSlash(tc.target))
			if err := os.MkdirAll(filepath.Join(blocked, "inner"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(blocked, filepath.Join(root, "link")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}

			w, err := New(Config{Root: root, Debounce: 20 * time.Millisecond}, nil)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			defer func() { _ = w.Close() }()

			st, err := w.SetTargets(tc.dirs, tc.files, false)
			if err != nil {
				t.Fatalf("SetTargets: %v", err)
			}
			if st.WatchedDirs != 0 {
				t.Fatalf("Status = %+v, want WatchedDirs=0 (blocked subtree reached via symlink)", st)
			}
		})
	}
}

// TestWatcherAllowsSymlinkToOrdinaryDir ensures the resolved-path check does
// not over-block legitimate in-workspace symlinks.
func TestWatcherAllowsSymlinkToOrdinaryDir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	real := filepath.Join(root, "src")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	w, err := New(Config{Root: root, Debounce: 20 * time.Millisecond}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = w.Close() }()

	st, err := w.SetTargets([]string{"", "link"}, nil, false)
	if err != nil {
		t.Fatalf("SetTargets: %v", err)
	}
	if st.WatchedDirs != 2 {
		t.Fatalf("Status = %+v, want WatchedDirs=2", st)
	}
}
