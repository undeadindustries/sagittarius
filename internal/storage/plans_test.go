package storage

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEnsureProjectPlansDirCreatesMarkerAndChecksWritable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_DIR", filepath.Join(home, ".sagittarius"))
	project := t.TempDir()

	absDir, slug, err := EnsureProjectPlansDir(project)
	if err != nil {
		t.Fatalf("EnsureProjectPlansDir: %v", err)
	}
	if slug == "" {
		t.Fatal("expected non-empty project slug")
	}
	wantDir := filepath.Join(home, ".sagittarius", "plans", slug)
	if absDir != wantDir {
		t.Fatalf("absDir = %q, want %q", absDir, wantDir)
	}

	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected plans dir to exist: err=%v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("plans dir perm = %o, want 0700", perm)
		}
	}
	marker := filepath.Join(absDir, projectRootFile)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("expected .project_root marker in plans/<slug>: %v", err)
	}
}

func TestEnsureProjectPlansDirFailsWhenReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX non-root read-only directory test")
	}
	home := t.TempDir()
	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAGITTARIUS_DIR", sagDir)
	project := t.TempDir()

	// Pre-create plans dir as read-only so EnsureProjectPlansDir fails and
	// callers fall back to <wsRoot>/<projectDir>/plans/.
	plansBase := filepath.Join(sagDir, "plans")
	if err := os.MkdirAll(plansBase, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(plansBase, 0o700) })

	if _, _, err := EnsureProjectPlansDir(project); err == nil {
		t.Fatal("expected error when global plans directory is read-only")
	}
}

func TestMergeAliasSlugsLinksPlans(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink/hardlink alias merge test")
	}
	sagDir := filepath.Join(t.TempDir(), ".sagittarius")
	t.Setenv("SAGITTARIUS_DIR", sagDir)

	realProj, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	aliasParent := t.TempDir()
	aliasProj := filepath.Join(aliasParent, "alias-proj")
	if err := os.Symlink(realProj, aliasProj); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	reg, err := newProjectRegistry()
	if err != nil {
		t.Fatal(err)
	}
	aliasPlanDir := filepath.Join(reg.plansDir, "alias-slug")
	if err := os.MkdirAll(aliasPlanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aliasPlanDir, "feature.md"), []byte("# Feature\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aliasPlanDir, projectRootFile), []byte(aliasProj), 0o600); err != nil {
		t.Fatal(err)
	}

	data := registryData{
		Version: 0,
		Projects: map[string]string{
			realProj:  "primary-slug",
			aliasProj: "alias-slug",
		},
	}
	reg.mergeAliasSlugs(&data)

	primaryPlan := filepath.Join(reg.plansDir, "primary-slug", "feature.md")
	raw, err := os.ReadFile(primaryPlan)
	if err != nil {
		t.Fatalf("expected alias plan linked into primary slug: %v", err)
	}
	if string(raw) != "# Feature\n" {
		t.Fatalf("linked plan content = %q, want %q", string(raw), "# Feature\n")
	}
	if _, err := os.Stat(filepath.Join(reg.plansDir, "primary-slug", projectRootFile)); err == nil {
		t.Fatal("mergeAliasSlugs must not link alias .project_root marker into primary plans dir")
	}
}
