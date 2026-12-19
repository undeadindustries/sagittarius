package atmention

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
)

func waitForIndexFiles(t *testing.T, idx *Index) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if files := idx.files(); len(files) > 0 {
			paths := make([]string, len(files))
			for i, f := range files {
				paths[i] = f.path
			}
			return paths
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for atmention index files")
	return nil
}

func TestCompleteSkipsCustomAndDefaultProjectDirs(t *testing.T) {
	t.Parallel()

	ws := newWorkspace(t, map[string]string{
		"main.go":                      "package main\n",
		".agent/settings.json":         "{}\n",
		".agent/trash/t-1/payload":     "deleted\n",
		".sagittarius/settings.json":   "{}\n",
		".sagittarius/snapshots/s.log": "snap\n",
		".agentic/keep.go":             "package keep\n",
	})
	ws.SetProjectDirName(".agent")

	t.Run("follows Workspace.ProjectDirName", func(t *testing.T) {
		idx := NewIndex(ws, nil)
		files := waitForIndexFiles(t, idx)
		if !slices.Contains(files, "main.go") || !slices.Contains(files, ".agentic/keep.go") {
			t.Fatalf("expected non-project files in index, got %v", files)
		}
		for _, f := range files {
			if f == ".agent/settings.json" || f == ".agent/trash/t-1/payload" ||
				f == ".sagittarius/settings.json" || f == ".sagittarius/snapshots/s.log" {
				t.Fatalf("expected project metadata file %q to be skipped, got %v", f, files)
			}
		}
	})

	t.Run("explicit NewIndexWithProjectDir and SetProjectDirName", func(t *testing.T) {
		ws2 := newWorkspace(t, map[string]string{
			"app.go":                     "package app\n",
			".custom/MEMORY.md":          "mem\n",
			".other/MEMORY.md":           "mem2\n",
			".sagittarius/settings.json": "{}\n",
		})
		idx := NewIndexWithProjectDir(ws2, ".custom", nil)
		files := waitForIndexFiles(t, idx)
		if slices.Contains(files, ".custom/MEMORY.md") {
			t.Fatalf("expected .custom/MEMORY.md skipped, got %v", files)
		}
		if slices.Contains(files, ".sagittarius/settings.json") {
			t.Fatalf("expected .sagittarius/settings.json skipped, got %v", files)
		}
		if !slices.Contains(files, "app.go") || !slices.Contains(files, ".other/MEMORY.md") {
			t.Fatalf("expected app.go and .other/MEMORY.md in index, got %v", files)
		}

		idx.SetProjectDirName(".other")
		files = waitForIndexFiles(t, idx)
		if slices.Contains(files, ".other/MEMORY.md") {
			t.Fatalf("expected .other/MEMORY.md skipped after SetProjectDirName, got %v", files)
		}
		if !slices.Contains(files, ".custom/MEMORY.md") {
			t.Fatalf("expected .custom/MEMORY.md visible after switching projectDir, got %v", files)
		}
	})
}

func makeBenchIndex(tb testing.TB, count int) *Index {
	tb.Helper()
	ws := newWorkspaceBench(tb)
	paths := make([]string, count)
	for i := range count {
		paths[i] = fmt.Sprintf("internal/pkg%02d/sub%02d/File%05d.go", i%50, (i/50)%20, i)
	}
	idx := NewIndex(ws, nil)
	projDir := idx.effectiveProjectDir()
	idx.mu.Lock()
	idx.cached = indexFiles(paths)
	idx.cachedProjectDir = projDir
	idx.cachedAt = time.Now().Add(time.Hour)
	idx.mu.Unlock()
	return idx
}

func newWorkspaceBench(tb testing.TB) *tools.Workspace {
	tb.Helper()
	ws, err := tools.NewWorkspace(tb.TempDir())
	if err != nil {
		tb.Fatalf("NewWorkspace: %v", err)
	}
	return ws
}

func TestCompleteNoAtZeroAllocs(t *testing.T) {
	idx := makeBenchIndex(t, maxIndexEntries)
	input := "explain how the scheduler executes tool calls in parallel"
	allocs := testing.AllocsPerRun(100, func() {
		if comp := idx.Complete(input, len(input)); len(comp.Items) != 0 {
			t.Fatalf("expected no completions, got %d", len(comp.Items))
		}
	})
	if allocs != 0 {
		t.Fatalf("Complete(no-@) allocated %.1f allocs/op, want 0", allocs)
	}
}

func TestMatchOrderPrefixBeforeContains(t *testing.T) {
	t.Parallel()
	ws := newWorkspaceBench(t)
	idx := NewIndex(ws, nil)
	projDir := idx.effectiveProjectDir()
	idx.mu.Lock()
	idx.cached = indexFiles([]string{
		"z/alpha_long_contains.go",
		"a/alpha.go",
		"alpha_longer.go",
		"ALPHA.go",
		"b/sub/alpha.go",
	})
	idx.cachedProjectDir = projDir
	idx.cachedAt = time.Now().Add(time.Hour)
	idx.mu.Unlock()

	got := idx.match("Alpha")
	want := []string{
		"ALPHA.go",
		"alpha_longer.go",
		"a/alpha.go",
		"b/sub/alpha.go",
		"z/alpha_long_contains.go",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("match(Alpha) = %v, want %v", got, want)
	}
}

func BenchmarkComplete20k(b *testing.B) {
	idx := makeBenchIndex(b, maxIndexEntries)

	b.Run("no-at", func(b *testing.B) {
		input := "explain how the scheduler executes tool calls in parallel"
		b.ReportAllocs()
		for b.Loop() {
			_ = idx.Complete(input, len(input))
		}
	})

	b.Run("at-prefix", func(b *testing.B) {
		input := "explain @internal/pkg05/sub01/"
		b.ReportAllocs()
		for b.Loop() {
			_ = idx.Complete(input, len(input))
		}
	})

	b.Run("at-substring-mixedcase", func(b *testing.B) {
		input := "explain @File199"
		b.ReportAllocs()
		for b.Loop() {
			_ = idx.Complete(input, len(input))
		}
	})
}
