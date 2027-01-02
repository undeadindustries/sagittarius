package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSkillReadRootsReadOnlyAndSymlinkContainment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	sagHome := filepath.Join(home, ".sagittarius")
	skillsRoot := filepath.Join(sagHome, "skills")
	skillDir := filepath.Join(skillsRoot, "demo-skill")
	refDir := filepath.Join(skillDir, "references")
	if err := os.MkdirAll(refDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: demo-skill\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refFile := filepath.Join(refDir, "guide.md")
	if err := os.WriteFile(refFile, []byte("# Reference Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Sibling sensitive file and a non-skill folder without SKILL.md.
	credsFile := filepath.Join(sagHome, "sagittarius-credentials.json")
	if err := os.WriteFile(credsFile, []byte(`{"secret":"nope"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	notASkillDir := filepath.Join(skillsRoot, "not-a-skill")
	if err := os.MkdirAll(notASkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notASkillDir, "notes.txt"), []byte("not a skill"), 0o644); err != nil {
		t.Fatal(err)
	}

	wsRoot := t.TempDir()
	ws, err := NewWorkspace(wsRoot)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetSkillReadRoots([]SkillReadRoot{
		{Dir: skillsRoot, Host: LocalHost{}, RequireSkillFile: true},
	})

	rf := newReadFileTool(ws, "")
	ld := newListDirectoryTool(ws)
	wf := newWriteFileTool(ws)
	ef := newEditTool(ws)

	// 1. read_file succeeds on absolute and tilde paths inside a valid skill.
	for _, p := range []string{refFile, "~/.sagittarius/skills/demo-skill/references/guide.md"} {
		res, err := rf.Execute(context.Background(), map[string]any{ParamFilePath: p})
		if err != nil {
			t.Fatalf("read_file(%q) failed: %v", p, err)
		}
		if got, _ := res["content"].(string); got != "# Reference Guide\n" {
			t.Fatalf("read_file(%q) content = %q", p, got)
		}
	}

	// 2. list_directory succeeds on skill references dir AND the top-level
	// skills root itself (both tilde and absolute), while parent ~/.sagittarius
	// remains blocked and grep_search/read_file on the skills root stay blocked.
	for _, dir := range []string{
		"~/.sagittarius/skills/demo-skill/references",
		"~/.sagittarius/skills",
		skillsRoot,
	} {
		if _, err := ld.Execute(context.Background(), map[string]any{ParamDirPath: dir}); err != nil {
			t.Fatalf("list_directory(%q) failed: %v", dir, err)
		}
	}
	for _, forbiddenDir := range []string{sagHome, "~/.sagittarius"} {
		if _, err := ld.Execute(context.Background(), map[string]any{ParamDirPath: forbiddenDir}); err == nil {
			t.Errorf("list_directory MUST reject global dir root %q", forbiddenDir)
		}
	}
	if _, _, ok := ws.ResolveSkillReadPath(skillsRoot, true); ok {
		t.Error("ResolveSkillReadPath MUST NOT allow skills root itself (grep_search stays scoped to skill subdirs)")
	}

	// 3. write_file and edit MUST fail on skill paths (read-only invariant).
	if _, err := wf.Execute(context.Background(), map[string]any{
		ParamFilePath:         refFile,
		WriteFileParamContent: "pwned",
	}); err == nil {
		t.Fatal("write_file MUST reject writing to skill resource files")
	}
	if _, err := wf.Execute(context.Background(), map[string]any{
		ParamFilePath:         "~/.sagittarius/skills/demo-skill/SKILL.md",
		WriteFileParamContent: "pwned",
	}); err == nil {
		t.Fatal("write_file MUST reject writing to tilde skill paths")
	}
	if _, err := ef.Execute(context.Background(), map[string]any{
		ParamFilePath:      refFile,
		EditParamOldString: "Guide",
		EditParamNewString: "Pwned",
	}); err == nil {
		t.Fatal("edit MUST reject editing skill resource files")
	}

	// 4. Sibling credentials, traversal, and non-skill folders MUST fail.
	for _, forbidden := range []string{
		credsFile,
		"~/.sagittarius/sagittarius-credentials.json",
		"~/.sagittarius/skills/demo-skill/../../sagittarius-credentials.json",
		filepath.Join(notASkillDir, "notes.txt"),
	} {
		if _, err := rf.Execute(context.Background(), map[string]any{ParamFilePath: forbidden}); err == nil {
			t.Errorf("read_file MUST reject %q", forbidden)
		}
	}

	// 5. Symlinked skill folder works, while intra-skill symlink escape is blocked.
	if runtime.GOOS != "windows" {
		extSkill := filepath.Join(t.TempDir(), "external-skill")
		if err := os.MkdirAll(filepath.Join(extSkill, "references"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(extSkill, "SKILL.md"), []byte("---\nname: linked\n---\nbody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(extSkill, "references", "ok.md"), []byte("linked ok"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extSkill, filepath.Join(skillsRoot, "linked")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		res, err := rf.Execute(context.Background(), map[string]any{
			ParamFilePath: "~/.sagittarius/skills/linked/references/ok.md",
		})
		if err != nil {
			t.Fatalf("read_file on symlinked skill folder failed: %v", err)
		}
		if got, _ := res["content"].(string); got != "linked ok" {
			t.Fatalf("linked skill content = %q, want %q", got, "linked ok")
		}

		// Intra-skill symlink pointing out to credentials must be blocked.
		if err := os.Symlink(credsFile, filepath.Join(extSkill, "references", "leak.md")); err == nil {
			if _, err := rf.Execute(context.Background(), map[string]any{
				ParamFilePath: "~/.sagittarius/skills/linked/references/leak.md",
			}); err == nil {
				t.Fatal("read_file MUST block intra-skill symlink escaping to credentials")
			}
		}
	}

	// 6. Remote cached skill root (RequireSkillFile == false) allows reading synced files.
	cacheRoot := filepath.Join(t.TempDir(), "skills-cache")
	cachedSkill := filepath.Join(cacheRoot, "deploy-abcdef123456", "references")
	if err := os.MkdirAll(cachedSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	cachedDoc := filepath.Join(cachedSkill, "runbook.md")
	if err := os.WriteFile(cachedDoc, []byte("# Runbook\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws.SetSkillReadRoots([]SkillReadRoot{
		{Dir: cacheRoot, Host: LocalHost{}, RequireSkillFile: false},
	})
	res, err := rf.Execute(context.Background(), map[string]any{ParamFilePath: cachedDoc})
	if err != nil {
		t.Fatalf("read_file on cached skill root failed: %v", err)
	}
	if got, _ := res["content"].(string); got != "# Runbook\n" {
		t.Fatalf("cached doc content = %q", got)
	}
}
