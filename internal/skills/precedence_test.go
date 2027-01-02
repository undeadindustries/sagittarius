package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkillBody(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	content := "---\nname: " + name + "\ndescription: desc for " + name + "\n---\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write skill %q: %v", name, err)
	}
}

func TestSkillPrecedenceSagittariusBeatsAgentsAndCaseInsensitiveDedup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SAGITTARIUS_DIR", "")

	ws := t.TempDir()

	// Seed colliding skill names across all tiers with mixed casing:
	// 1. extension: "golang"
	// 2. ~/.agents/skills/golang: "GoLang"
	// 3. ~/.sagittarius/skills/golang: "golang" (must beat ~/.agents!)
	// 4. <ws>/.agents/skills/proj-skill: "ProjSkill"
	// 5. <ws>/.sagittarius/skills/proj-skill: "proj-skill" / "projskill" (must beat <ws>/.agents!)
	writeSkillBody(t, filepath.Join(home, ".agents", "skills", "golang"), "GoLang", "from user .agents")
	writeSkillBody(t, filepath.Join(home, ".sagittarius", "skills", "golang"), "golang", "from user .sagittarius")

	writeSkillBody(t, filepath.Join(ws, ".agents", "skills", "proj-only"), "ProjOnly", "from project .agents")
	writeSkillBody(t, filepath.Join(ws, ".sagittarius", "skills", "proj-only"), "projonly", "from project .sagittarius")

	writeSkillBody(t, filepath.Join(ws, ".agents", "skills", "shared-case"), "SharedCase", "from project .agents")
	writeSkillBody(t, filepath.Join(home, ".sagittarius", "skills", "shared-case"), "sharedcase", "from user .sagittarius")

	extSkills := []Definition{
		{Name: "GOLANG", Description: "ext", Location: "/ext/golang/SKILL.md", Body: "from ext"},
	}

	m := NewManager(ws, true)
	if err := m.Discover(context.Background(), extSkills); err != nil {
		t.Fatalf("Discover: %v", err)
	}

	if got := len(m.Skills()); got != 3 {
		t.Fatalf("discovered %d skills, want 3 (case-insensitive dedup failed): %+v", got, m.Skills())
	}

	// User .sagittarius beats user .agents and extension.
	goSkill := m.Get("GOLANG")
	if goSkill == nil || goSkill.Body != "from user .sagittarius" {
		t.Fatalf("golang skill = %+v, want user .sagittarius body", goSkill)
	}
	if len(goSkill.OverriddenLocations) != 2 {
		t.Errorf("golang OverriddenLocations = %v, want 2 shadowed locations", goSkill.OverriddenLocations)
	}

	// Project .sagittarius beats project .agents.
	projSkill := m.Get("ProjOnly")
	if projSkill == nil || projSkill.Body != "from project .sagittarius" {
		t.Fatalf("projonly skill = %+v, want project .sagittarius body", projSkill)
	}
	if len(projSkill.OverriddenLocations) != 1 {
		t.Errorf("projonly OverriddenLocations = %v, want 1 shadowed location", projSkill.OverriddenLocations)
	}

	// Project .agents beats user .sagittarius.
	sharedSkill := m.Get("sharedcase")
	if sharedSkill == nil || sharedSkill.Body != "from project .agents" {
		t.Fatalf("sharedcase skill = %+v, want project .agents body", sharedSkill)
	}

	// Case-insensitive Activate / IsActive consistency.
	m.Activate("SHAREDCASE")
	if !m.IsActive("SharedCase") || !m.IsActive("sharedcase") {
		t.Fatal("IsActive must match case-insensitively after Activate")
	}
}

func TestLocalSkillResourceRewritingIsConditionalOnExistingFolders(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	// 1. Instruction-only skill mentioning repo's scripts/build.sh MUST NOT be rewritten.
	instrDir := filepath.Join(root, "instr-only")
	writeSkillBody(t, instrDir, "instr-only", "Inspect the repository's `scripts/build.sh` before deploying.")

	// 2. Skill with references/ folder MUST rewrite references/guide.md and emit [skill_dir: ...],
	//    while leaving scripts/repo.sh untouched because scripts/ does not exist in the skill dir.
	withRefDir := filepath.Join(root, "with-refs")
	writeSkillBody(t, withRefDir, "with-refs", "Read `references/guide.md` and inspect `scripts/repo.sh`.")
	if err := os.MkdirAll(filepath.Join(withRefDir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(withRefDir, "references", "guide.md"), []byte("# Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	defs, err := LoadFromDir(root)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	m := NewManager(t.TempDir(), false)
	m.skills = defs

	instrOut, err := m.Content("instr-only")
	if err != nil {
		t.Fatalf("Content(instr-only): %v", err)
	}
	if strings.Contains(instrOut, instrDir) {
		t.Fatalf("instruction-only skill must not rewrite repo-relative scripts/build.sh:\n%s", instrOut)
	}

	refOut, err := m.Content("with-refs")
	if err != nil {
		t.Fatalf("Content(with-refs): %v", err)
	}
	wantRef := filepath.Join(withRefDir, "references", "guide.md")
	if !strings.Contains(refOut, filepath.ToSlash(wantRef)) && !strings.Contains(refOut, wantRef) {
		t.Fatalf("expected references/guide.md rewritten to %q, got:\n%s", wantRef, refOut)
	}
	if strings.Contains(refOut, filepath.Join(withRefDir, "scripts", "repo.sh")) {
		t.Fatalf("non-existent skill scripts/ folder must not rewrite scripts/repo.sh:\n%s", refOut)
	}
	if !strings.Contains(refOut, "[skill_dir: "+withRefDir+"]") {
		t.Fatalf("expected [skill_dir: %s] in available_resources, got:\n%s", withRefDir, refOut)
	}
}
