package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func registryKeyForOS(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// realTempDir returns a symlink-free temp dir (macOS t.TempDir lives under the
// /var -> /private/var symlink).
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	return dir
}

// symlinkTo creates base/name -> target, skipping where symlinks are unavailable.
func symlinkTo(t *testing.T, target, base, name string) string {
	t.Helper()
	link := filepath.Join(base, name)
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	return link
}

func TestCanonicalRoot(t *testing.T) {
	target := realTempDir(t)
	link := symlinkTo(t, target, realTempDir(t), "link")
	missing := filepath.Join(target, "not-yet", "created")

	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "target dir unchanged", in: target, want: target},
		{name: "symlink resolved", in: link, want: target},
		{name: "unclean symlink resolved", in: link + string(filepath.Separator) + ".", want: target},
		{name: "child of symlink resolved", in: filepath.Join(link, "sub"), want: filepath.Join(target, "sub")},
		{name: "missing path falls back to clean", in: missing + string(filepath.Separator), want: missing},
		{name: "empty rejected", in: "  ", wantErr: true},
		{name: "relative rejected", in: "work/repo", wantErr: true},
	}
	if err := os.Mkdir(filepath.Join(target, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CanonicalRoot(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("CanonicalRoot(%q) = %q, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("CanonicalRoot(%q): %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("CanonicalRoot(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestProjectSlugSameForSymlinkAndTarget(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	target := filepath.Join(realTempDir(t), "repo")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := symlinkTo(t, target, realTempDir(t), "repo-link")

	viaLink, err := ProjectSlug(link)
	if err != nil {
		t.Fatalf("ProjectSlug(link): %v", err)
	}
	viaReal, err := ProjectSlug(target)
	if err != nil {
		t.Fatalf("ProjectSlug(target): %v", err)
	}
	if viaLink != viaReal {
		t.Fatalf("slug via symlink = %q, via target = %q; want one slug", viaLink, viaReal)
	}
}

// TestProjectSlugKeepsLegacySymlinkSlug covers registries written before roots
// were resolved: the entry and ownership markers hold the symlink spelling.
// The project must keep its slug (and so its chats and history) and no entry
// may be removed.
func TestProjectSlugKeepsLegacySymlinkSlug(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	target := filepath.Join(realTempDir(t), "repo")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := symlinkTo(t, target, realTempDir(t), "repo-link")

	const legacySlug = "legacy-repo"
	dir := filepath.Join(home, ".sagittarius")
	for _, base := range []string{"tmp", "history"} {
		slugDir := filepath.Join(dir, base, legacySlug)
		if err := os.MkdirAll(slugDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(slugDir, projectRootFile), []byte(link), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	legacy, err := json.Marshal(registryData{Projects: map[string]string{link: legacySlug}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, projectsFileName), legacy, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, in := range []string{link, target} {
		got, err := ProjectSlug(in)
		if err != nil {
			t.Fatalf("ProjectSlug(%q): %v", in, err)
		}
		if got != legacySlug {
			t.Fatalf("ProjectSlug(%q) = %q, want legacy slug %q", in, got, legacySlug)
		}
	}

	raw, err := os.ReadFile(filepath.Join(dir, projectsFileName))
	if err != nil {
		t.Fatal(err)
	}
	var after registryData
	if err := json.Unmarshal(raw, &after); err != nil {
		t.Fatal(err)
	}
	if after.Projects[link] != legacySlug {
		t.Fatalf("legacy entry %q lost: %v", link, after.Projects)
	}

	projects, err := ListProjects()
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	wantTarget := registryKeyForOS(target)
	if len(projects) != 1 || projects[wantTarget] != legacySlug {
		t.Fatalf("ListProjects = %v, want only %q -> %q", projects, wantTarget, legacySlug)
	}
}

// TestListProjectsPrefersCanonicalEntry covers a registry already split by the
// old behavior: two spellings of one directory with different slugs. The slug
// stored under the canonical spelling is the one ProjectSlug returns.
func TestListProjectsPrefersCanonicalEntry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	target := filepath.Join(realTempDir(t), "repo")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := symlinkTo(t, target, realTempDir(t), "repo-link")

	dir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	split, err := json.Marshal(registryData{Projects: map[string]string{link: "aaa-link", target: "repo"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, projectsFileName), split, 0o600); err != nil {
		t.Fatal(err)
	}

	projects, err := ListProjects()
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	wantTarget := registryKeyForOS(target)
	if len(projects) != 1 || projects[wantTarget] != "repo" {
		t.Fatalf("ListProjects = %v, want only %q -> repo", projects, wantTarget)
	}
}
