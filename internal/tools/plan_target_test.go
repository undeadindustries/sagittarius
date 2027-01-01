package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/modes"
)

func TestGlobalPlansDirEndToEndAndSecurityBoundaries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	sagHome := filepath.Join(home, ".sagittarius")
	plansDir := filepath.Join(sagHome, "plans", "demo-proj")
	otherSlugDir := filepath.Join(sagHome, "plans", "other-proj")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherSlugDir, 0o700); err != nil {
		t.Fatal(err)
	}
	credsFile := filepath.Join(sagHome, "sagittarius-credentials.json")
	if err := os.WriteFile(credsFile, []byte(`{"secret":"nope"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	otherPlan := filepath.Join(otherSlugDir, "secret.md")
	if err := os.WriteFile(otherPlan, []byte("# Other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, projectRootMarkerFile), []byte("/tmp/demo"), 0o600); err != nil {
		t.Fatal(err)
	}

	wsRoot := t.TempDir()
	ws, err := NewWorkspace(wsRoot)
	if err != nil {
		t.Fatal(err)
	}
	ws.ConfigurePlansDir(plansDir, "~/.sagittarius/plans/demo-proj", "demo-proj", LocalHost{}, false)

	tildePath := "~/.sagittarius/plans/demo-proj/feature.md"

	// 1. ProjectBoundaryAllow permits writes inside active global plans dir,
	//    but blocks sibling files in ~/.sagittarius/ and other project slugs.
	if ok, reason := ProjectBoundaryAllow(true, WriteFileToolName, map[string]any{
		ParamFilePath: tildePath,
	}, ws); !ok {
		t.Fatalf("ProjectBoundaryAllow blocked active global plan path: %s", reason)
	}
	for _, forbidden := range []string{
		credsFile,
		"~/.sagittarius/sagittarius-credentials.json",
		"~/.sagittarius/settings.json",
		otherPlan,
		"~/.sagittarius/plans/other-proj/secret.md",
		"~/.sagittarius/plans/demo-proj/.project_root",
		"~/.sagittarius/plans/demo-proj/../../settings.json",
	} {
		if ok, _ := ProjectBoundaryAllow(true, WriteFileToolName, map[string]any{
			ParamFilePath: forbidden,
		}, ws); ok {
			t.Errorf("ProjectBoundaryAllow MUST reject %q", forbidden)
		}
		if ok, _ := InteractionModeAllow(modes.ModePlan, WriteFileToolName, map[string]any{
			ParamFilePath:         forbidden,
			WriteFileParamContent: "evil",
		}, ws); ok {
			t.Errorf("PlanMode MUST reject write to %q", forbidden)
		}
	}

	// 2. write_file, edit, read_file, and list_directory operate cleanly on the global plans dir.
	wf := newWriteFileTool(ws)
	if _, err := wf.Execute(context.Background(), map[string]any{
		ParamFilePath:         tildePath,
		WriteFileParamContent: "# Feature Plan\n\nStep 1.\n",
	}); err != nil {
		t.Fatalf("write_file to global plans dir failed: %v", err)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(plansDir, "feature.md"))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != PlanFilePermGlobal {
			t.Errorf("global plan file perm = %o, want %o", perm, PlanFilePermGlobal)
		}
	}

	ef := newEditTool(ws)
	if _, err := ef.Execute(context.Background(), map[string]any{
		ParamFilePath:      tildePath,
		EditParamOldString: "Step 1.",
		EditParamNewString: "Step 1 (revised).",
	}); err != nil {
		t.Fatalf("edit on global plans dir failed: %v", err)
	}

	rf := newReadFileTool(ws, "")
	readRes, err := rf.Execute(context.Background(), map[string]any{
		ParamFilePath: tildePath,
	})
	if err != nil {
		t.Fatalf("read_file on global plans dir failed: %v", err)
	}
	if got, _ := readRes["content"].(string); got != "# Feature Plan\n\nStep 1 (revised).\n" {
		t.Fatalf("read_file content = %q", got)
	}
	// Sibling credentials file must still be rejected by read_file.
	if _, err := rf.Execute(context.Background(), map[string]any{
		ParamFilePath: "~/.sagittarius/sagittarius-credentials.json",
	}); err == nil {
		t.Fatal("read_file MUST reject ~/.sagittarius/sagittarius-credentials.json")
	}

	ld := newListDirectoryTool(ws)
	listRes, err := ld.Execute(context.Background(), map[string]any{
		ParamDirPath: "~/.sagittarius/plans/demo-proj",
	})
	if err != nil {
		t.Fatalf("list_directory on active global plans dir failed: %v", err)
	}
	entries, _ := listRes["entries"].([]string)
	for _, e := range entries {
		if e == projectRootMarkerFile {
			t.Fatal("list_directory on plans dir must hide .project_root marker")
		}
	}

	// 3. Symlink inside plans/<slug>/ pointing to credentials must be blocked.
	if runtime.GOOS != "windows" {
		escapeLink := filepath.Join(plansDir, "cred-link.md")
		if err := os.Symlink(credsFile, escapeLink); err == nil {
			if _, err := ws.ResolvePlanTarget("~/.sagittarius/plans/demo-proj/cred-link.md", PlanResolveOptions{AllowBareName: true}); err == nil {
				t.Fatal("ResolvePlanTarget MUST reject symlink escape to credentials")
			}
			if _, err := rf.Execute(context.Background(), map[string]any{
				ParamFilePath: "~/.sagittarius/plans/demo-proj/cred-link.md",
			}); err == nil {
				t.Fatal("read_file MUST reject symlink escape inside plans dir")
			}
		}
	}

	// 4. Post-migration remap: after switching globalDir to ~/.agents, a historical
	//    plan card path pointing to ~/.sagittarius/plans/demo-proj/feature.md
	//    remaps cleanly when the file lives in ~/.agents/plans/demo-proj/feature.md.
	migratedDir := filepath.Join(home, ".agents", "plans", "demo-proj")
	if err := os.MkdirAll(migratedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migratedDir, "migrated.md"), []byte("# Migrated"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws.ConfigurePlansDir(migratedDir, "~/.agents/plans/demo-proj", "demo-proj", LocalHost{}, false)

	rp, err := ws.ResolvePlanTarget("~/.sagittarius/plans/demo-proj/migrated.md", PlanResolveOptions{
		AllowBareName:      true,
		AllowMigratedRemap: true,
	})
	if err != nil {
		t.Fatalf("expected post-migration remap to succeed: %v", err)
	}
	if rp.DisplayPath != "~/.agents/plans/demo-proj/migrated.md" {
		t.Errorf("remapped DisplayPath = %q, want ~/.agents/plans/demo-proj/migrated.md", rp.DisplayPath)
	}
}

func TestSetProjectDirNameUpdatesFallbackPlansDirLive(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.PlansUsingFallback() || ws.PlansDisplayDir() != ".sagittarius/plans" {
		t.Fatalf("initial fallback = %v display = %q", ws.PlansUsingFallback(), ws.PlansDisplayDir())
	}

	ws.SetProjectDirName(".agents")
	if ws.PlansDisplayDir() != ".agents/plans" {
		t.Fatalf("after SetProjectDirName(.agents), PlansDisplayDir = %q, want .agents/plans", ws.PlansDisplayDir())
	}
	rp, err := ws.ResolvePlanTarget(".agents/plans/new.md", PlanResolveOptions{ForWrite: true})
	if err != nil {
		t.Fatalf("ResolvePlanTarget(.agents/plans/new.md): %v", err)
	}
	if rp.DisplayPath != ".agents/plans/new.md" {
		t.Errorf("DisplayPath = %q, want .agents/plans/new.md", rp.DisplayPath)
	}
}
