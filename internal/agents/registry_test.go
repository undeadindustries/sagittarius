package agents

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func writeTestAgent(t *testing.T, dir, filename, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	body := "---\nname: " + name + "\ndescription: test agent\n---\nYou are a test agent.\n"
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(body), 0o644); err != nil {
		t.Fatalf("write agent %q: %v", name, err)
	}
}

func TestProjectAgentsDirFor(t *testing.T) {
	t.Parallel()

	workDir := filepath.Join(string(filepath.Separator), "repo")
	cases := []struct {
		name       string
		projectDir string
		want       string
	}{
		{"blank defaults to .sagittarius", "", filepath.Join(workDir, ".sagittarius", "agents")},
		{"whitespace defaults to .sagittarius", "   ", filepath.Join(workDir, ".sagittarius", "agents")},
		{"custom .agent", ".agent", filepath.Join(workDir, ".agent", "agents")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProjectAgentsDirFor(workDir, tc.projectDir); got != tc.want {
				t.Fatalf("ProjectAgentsDirFor(%q, %q) = %q, want %q", workDir, tc.projectDir, got, tc.want)
			}
		})
	}
}

func TestRegistryReloadCustomProjectDir(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	t.Setenv("SAGITTARIUS_DIR", "")

	workDir := t.TempDir()
	writeTestAgent(t, filepath.Join(workDir, ".agent", "agents"), "reviewer.md", "custom-reviewer")
	writeTestAgent(t, filepath.Join(workDir, ".sagittarius", "agents"), "legacy.md", "legacy-reviewer")

	reg := NewRegistry(workDir, true)
	reg.SetProjectDirName(".agent")
	summary, err := reg.Reload(context.Background(), nil)
	if err != nil {
		t.Fatalf("Reload(.agent): %v", err)
	}
	if summary.TotalLoaded != 1 {
		t.Fatalf("TotalLoaded = %d, want 1", summary.TotalLoaded)
	}
	defs := reg.AllDefinitions()
	if len(defs) != 1 || defs[0].Name != "custom-reviewer" {
		t.Fatalf("AllDefinitions() = %+v, want [custom-reviewer]", defs)
	}

	// Resetting to empty restores default .sagittarius/agents discovery.
	reg.SetProjectDirName("")
	summary, err = reg.Reload(context.Background(), nil)
	if err != nil {
		t.Fatalf("Reload(default): %v", err)
	}
	if summary.TotalLoaded != 1 {
		t.Fatalf("TotalLoaded after reset = %d, want 1", summary.TotalLoaded)
	}
	defs = reg.AllDefinitions()
	if len(defs) != 1 || defs[0].Name != "legacy-reviewer" {
		t.Fatalf("AllDefinitions() after reset = %+v, want [legacy-reviewer]", defs)
	}
}
