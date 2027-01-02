package agents

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func writeAgentFile(t *testing.T, dir, fileName, name, desc string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: " + desc + "\n---\nAgent body.\n"
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAgentRegistryPrecedenceProjectBeatsUserBeatsExtension(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SAGITTARIUS_DIR", "")

	ws := t.TempDir()
	writeAgentFile(t, filepath.Join(home, ".sagittarius", "agents"), "reviewer.md", "Reviewer", "from user")
	writeAgentFile(t, filepath.Join(ws, ".sagittarius", "agents"), "reviewer.md", "reviewer", "from project")
	writeAgentFile(t, filepath.Join(home, ".sagittarius", "agents"), "user-only.md", "UserOnly", "from user")

	exts := []Definition{
		{Name: "REVIEWER", Description: "from ext", Location: "/ext/reviewer.md"},
		{Name: "useronly", Description: "from ext", Location: "/ext/useronly.md"},
		{Name: "ext-only", Description: "from ext", Location: "/ext/ext-only.md"},
	}

	reg := NewRegistry(ws, true)
	if _, err := reg.Reload(context.Background(), exts); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	defs := reg.AllDefinitions()
	if len(defs) != 3 {
		t.Fatalf("got %d agents, want 3 (case-insensitive dedup): %+v", len(defs), defs)
	}
	byName := make(map[string]Definition, len(defs))
	for _, d := range defs {
		byName[d.Name] = d
	}
	if got := byName["reviewer"].Description; got != "from project" {
		t.Errorf("reviewer description = %q, want from project", got)
	}
	if got := byName["UserOnly"].Description; got != "from user" {
		t.Errorf("UserOnly description = %q, want from user", got)
	}
	if got := byName["ext-only"].Description; got != "from ext" {
		t.Errorf("ext-only description = %q, want from ext", got)
	}
}
