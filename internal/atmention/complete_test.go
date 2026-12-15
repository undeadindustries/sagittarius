package atmention

import (
	"slices"
	"testing"
	"time"
)

func waitForIndexFiles(t *testing.T, idx *Index) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if files := idx.files(); len(files) > 0 {
			return files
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
