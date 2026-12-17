package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureGlobalHomeCreatesDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	dir, err := EnsureGlobalHome()
	if err != nil {
		t.Fatalf("EnsureGlobalHome: %v", err)
	}
	want := filepath.Join(home, ".sagittarius")
	if dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected directory at %q, stat err=%v", dir, err)
	}

	// Idempotent: a second call must not error.
	if _, err := EnsureGlobalHome(); err != nil {
		t.Fatalf("second EnsureGlobalHome: %v", err)
	}
}

func TestProjectSlugCreatesMarkers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	if _, err := EnsureGlobalHome(); err != nil {
		t.Fatalf("EnsureGlobalHome: %v", err)
	}

	projectRoot := filepath.Join(home, "work", "my-cool-project")
	slug, err := ProjectSlug(projectRoot)
	if err != nil {
		t.Fatalf("ProjectSlug: %v", err)
	}
	if slug != "my-cool-project" {
		t.Fatalf("slug = %q, want my-cool-project", slug)
	}

	root := filepath.Join(home, ".sagittarius")
	for _, base := range []string{"tmp", "history"} {
		marker := filepath.Join(root, base, slug, ".project_root")
		raw, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read marker %q: %v", marker, err)
		}
		abs, _ := filepath.Abs(projectRoot)
		wantMarker := registryKeyForOS(abs)
		if string(raw) != wantMarker {
			t.Errorf("marker %q = %q, want %q", marker, string(raw), wantMarker)
		}
	}

	// projects.json records the mapping.
	if _, err := os.Stat(filepath.Join(root, "projects.json")); err != nil {
		t.Fatalf("projects.json missing: %v", err)
	}
}

func TestProjectSlugStableAndIdempotent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	projectRoot := filepath.Join(home, "repo")
	first, err := ProjectSlug(projectRoot)
	if err != nil {
		t.Fatalf("ProjectSlug first: %v", err)
	}
	second, err := ProjectSlug(projectRoot)
	if err != nil {
		t.Fatalf("ProjectSlug second: %v", err)
	}
	if first != second {
		t.Fatalf("slug not stable: %q vs %q", first, second)
	}
}

func TestProjectSlugCollisionGetsSuffix(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	a := filepath.Join(home, "a", "shared")
	b := filepath.Join(home, "b", "shared")
	slugA, err := ProjectSlug(a)
	if err != nil {
		t.Fatalf("ProjectSlug a: %v", err)
	}
	slugB, err := ProjectSlug(b)
	if err != nil {
		t.Fatalf("ProjectSlug b: %v", err)
	}
	if slugA == slugB {
		t.Fatalf("expected distinct slugs for distinct roots with same basename, got %q twice", slugA)
	}
	if slugA != "shared" || slugB != "shared-1" {
		t.Fatalf("slugs = %q, %q; want shared, shared-1", slugA, slugB)
	}
}

func TestProjectSlugRejectsEmptyAndRelativeInput(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	reg, err := newProjectRegistry()
	if err != nil {
		t.Fatalf("newProjectRegistry: %v", err)
	}

	cases := []struct {
		name        string
		path        string
		errContains string
	}{
		{name: "empty", path: "", errContains: "required"},
		{name: "whitespace", path: "   ", errContains: "required"},
		{name: "dot", path: ".", errContains: "absolute path"},
		{name: "relative", path: "work/repo", errContains: "absolute path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := reg.normalizePath(tc.path); err == nil {
				t.Fatalf("normalizePath(%q) = %q, want error containing %q", tc.path, got, tc.errContains)
			} else if !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("normalizePath(%q) error = %q, want substring %q", tc.path, err.Error(), tc.errContains)
			}

			if slug, err := ProjectSlug(tc.path); err == nil {
				t.Fatalf("ProjectSlug(%q) = %q, want error containing %q", tc.path, slug, tc.errContains)
			} else if !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("ProjectSlug(%q) error = %q, want substring %q", tc.path, err.Error(), tc.errContains)
			}
		})
	}
}

func TestForgetProjectRemovesEntryAndKeepsSlugRecoverable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	keep := filepath.Join(home, "keep")
	drop := filepath.Join(home, "drop")
	for _, dir := range []string{keep, drop} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if _, err := ProjectSlug(keep); err != nil {
		t.Fatalf("ProjectSlug keep: %v", err)
	}
	dropSlug, err := ProjectSlug(drop)
	if err != nil {
		t.Fatalf("ProjectSlug drop: %v", err)
	}
	chatsDir := filepath.Join(home, ".sagittarius", "tmp", dropSlug, "chats")
	if err := os.MkdirAll(chatsDir, 0o755); err != nil {
		t.Fatalf("mkdir chats: %v", err)
	}

	removed, err := ForgetProject(drop)
	if err != nil || !removed {
		t.Fatalf("ForgetProject = %v, %v; want true, nil", removed, err)
	}
	projects, err := ListProjects()
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	canonKeep, _ := CanonicalRoot(keep)
	canonDrop, _ := CanonicalRoot(drop)
	if _, ok := projects[registryKeyForOS(canonDrop)]; ok {
		t.Fatalf("forgotten project still listed: %v", projects)
	}
	if _, ok := projects[registryKeyForOS(canonKeep)]; !ok {
		t.Fatalf("unrelated project dropped: %v", projects)
	}
	if _, err := os.Stat(chatsDir); err != nil {
		t.Fatalf("chats dir must survive forget: %v", err)
	}

	again, err := ForgetProject(drop)
	if err != nil || again {
		t.Fatalf("second ForgetProject = %v, %v; want false, nil", again, err)
	}

	// Re-opening the folder rediscovers the original slug via its markers.
	slug, err := ProjectSlug(drop)
	if err != nil {
		t.Fatalf("ProjectSlug after forget: %v", err)
	}
	if slug != dropSlug {
		t.Fatalf("slug after forget = %q, want %q", slug, dropSlug)
	}
}

func TestForgetProjectDropsAliasSpellings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	realDir := filepath.Join(home, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	link := filepath.Join(home, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	slug, err := ProjectSlug(realDir)
	if err != nil {
		t.Fatalf("ProjectSlug: %v", err)
	}
	reg, err := newProjectRegistry()
	if err != nil {
		t.Fatalf("newProjectRegistry: %v", err)
	}
	data := reg.load()
	data.Projects[link] = slug // legacy unresolved spelling
	if err := reg.save(data); err != nil {
		t.Fatalf("save: %v", err)
	}

	if removed, err := ForgetProject(link); err != nil || !removed {
		t.Fatalf("ForgetProject(link) = %v, %v", removed, err)
	}
	if left := reg.load().Projects; len(left) != 0 {
		t.Fatalf("alias entries left behind: %v", left)
	}
}
