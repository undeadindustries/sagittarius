package skills

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

type countingFS struct {
	reads map[string]int
}

func (c *countingFS) Stat(p string) (fs.FileInfo, error) { return os.Stat(p) }
func (c *countingFS) ReadDir(p string) ([]fs.DirEntry, error) {
	c.reads[filepath.Clean(p)]++
	return os.ReadDir(p)
}
func (c *countingFS) ReadFile(p string) ([]byte, error) { return os.ReadFile(p) }

func TestProjectSkillsDirFor(t *testing.T) {
	t.Parallel()

	workDir := filepath.Join(string(filepath.Separator), "repo")
	cases := []struct {
		name       string
		projectDir string
		want       string
	}{
		{"blank defaults to .sagittarius", "", filepath.Join(workDir, ".sagittarius", "skills")},
		{"whitespace defaults to .sagittarius", "  ", filepath.Join(workDir, ".sagittarius", "skills")},
		{"custom .agent", ".agent", filepath.Join(workDir, ".agent", "skills")},
		{"trimmed custom", " .custom ", filepath.Join(workDir, ".custom", "skills")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProjectSkillsDirFor(workDir, tc.projectDir); got != tc.want {
				t.Fatalf("ProjectSkillsDirFor(%q, %q) = %q, want %q", workDir, tc.projectDir, got, tc.want)
			}
		})
	}
}

func TestManagerDiscoverCustomProjectDirAndAgentsDeduplication(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	t.Setenv("SAGITTARIUS_DIR", "")

	t.Run("custom .agent/skills discovered", func(t *testing.T) {
		workDir := t.TempDir()
		writeSkill(t, filepath.Join(workDir, ".agent", "skills", "custom-skill"), "custom-skill")
		writeSkill(t, filepath.Join(workDir, ".sagittarius", "skills", "legacy-skill"), "legacy-skill")

		mgr := NewManager(workDir, true)
		mgr.SetProjectDirName(".agent")
		if err := mgr.Discover(context.Background(), nil); err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if mgr.Get("custom-skill") == nil {
			t.Fatal("expected custom-skill from .agent/skills to be discovered")
		}
		if mgr.Get("legacy-skill") != nil {
			t.Fatal("did not expect legacy-skill from .sagittarius/skills when projectDir is .agent")
		}

		// Resetting to blank falls back to .sagittarius/skills.
		mgr.SetProjectDirName("")
		if err := mgr.Discover(context.Background(), nil); err != nil {
			t.Fatalf("Discover after reset: %v", err)
		}
		if mgr.Get("legacy-skill") == nil {
			t.Fatal("expected legacy-skill after resetting projectDir to default")
		}
		if mgr.Get("custom-skill") != nil {
			t.Fatal("did not expect custom-skill after resetting projectDir to default")
		}
	})

	t.Run("projectDir .agents deduplicates against .agents/skills", func(t *testing.T) {
		workDir := t.TempDir()
		agentsSkillsDir := filepath.Join(workDir, ".agents", "skills")
		writeSkill(t, filepath.Join(agentsSkillsDir, "shared-skill"), "shared-skill")

		cfs := &countingFS{reads: make(map[string]int)}
		mgr := NewManagerWithFS(workDir, true, cfs)
		mgr.SetProjectDirName(".agents")
		if err := mgr.Discover(context.Background(), nil); err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if got := mgr.Skills(); len(got) != 1 || got[0].Name != "shared-skill" {
			t.Fatalf("Skills() = %+v, want single shared-skill", got)
		}
		if count := cfs.reads[filepath.Clean(agentsSkillsDir)]; count != 1 {
			t.Fatalf("ReadDir(%q) count = %d, want 1 (deduplicated)", agentsSkillsDir, count)
		}
	})
}
