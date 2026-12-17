package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// seedSplitRegistry recreates a pre-AD-210 registry for one directory: chats
// were saved under the symlink spelling's slug and snapshots under the
// resolved spelling's slug. It returns the sagittarius dir.
func seedSplitRegistry(t *testing.T, home string, spellings map[string]string) string {
	t.Helper()
	dir := filepath.Join(home, ".sagittarius")
	for root, slug := range spellings {
		for _, base := range []string{"tmp", "history"} {
			slugDir := filepath.Join(dir, base, slug)
			if err := os.MkdirAll(slugDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(slugDir, projectRootFile), []byte(root), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	raw, err := json.Marshal(registryData{Projects: spellings})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, projectsFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeChat(t *testing.T, dir, slug, name, body string) string {
	t.Helper()
	chats := filepath.Join(dir, "tmp", slug, ChatsDirName)
	if err := os.MkdirAll(chats, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(chats, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestProjectSlugMergesSplitSlugChats seeds both slugs of one directory and
// checks that chats saved under the alias slug become visible under the slug
// ProjectSlug returns. The alias files and registry keys must stay in place
// for older binaries.
func TestProjectSlugMergesSplitSlugChats(t *testing.T) {
	cases := []struct {
		name        string
		canonicalIn bool // registry already holds the resolved spelling
		wantPrimary string
	}{
		{name: "canonical entry wins", canonicalIn: true, wantPrimary: "repo"},
		{name: "smallest slug when no canonical entry", canonicalIn: false, wantPrimary: "aaa-link"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("SAGITTARIUS_HOME", home)
			target := filepath.Join(realTempDir(t), "repo")
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatal(err)
			}
			base := realTempDir(t)
			link := symlinkTo(t, target, base, "repo-link")

			spellings := map[string]string{link: "zzz-link"}
			aliasSlug := "zzz-link"
			if tc.canonicalIn {
				spellings[target] = "repo"
			} else {
				// A second symlink spelling with a smaller slug.
				link2 := symlinkTo(t, target, base, "repo-link2")
				spellings[link2] = "aaa-link"
			}
			dir := seedSplitRegistry(t, home, spellings)
			aliasChat := writeChat(t, dir, aliasSlug, "session-old.jsonl", `{"sessionId":"old"}`)
			primaryChat := writeChat(t, dir, tc.wantPrimary, "session-new.jsonl", `{"sessionId":"new"}`)

			for _, in := range []string{link, target} {
				got, err := ProjectSlug(in)
				if err != nil {
					t.Fatalf("ProjectSlug(%q): %v", in, err)
				}
				if got != tc.wantPrimary {
					t.Fatalf("ProjectSlug(%q) = %q, want %q", in, got, tc.wantPrimary)
				}
			}

			merged := filepath.Join(dir, "tmp", tc.wantPrimary, ChatsDirName, "session-old.jsonl")
			if !sameFile(aliasChat, merged) {
				t.Fatalf("alias chat not hard-linked into primary: %s", merged)
			}
			if _, err := os.Stat(primaryChat); err != nil {
				t.Fatalf("primary chat lost: %v", err)
			}
			if _, err := os.Stat(aliasChat); err != nil {
				t.Fatalf("alias chat removed: %v", err)
			}

			raw, err := os.ReadFile(filepath.Join(dir, projectsFileName))
			if err != nil {
				t.Fatal(err)
			}
			var after registryData
			if err := json.Unmarshal(raw, &after); err != nil {
				t.Fatal(err)
			}
			if after.Version != registryVersionAliasesMerged {
				t.Fatalf("registry version = %d, want %d", after.Version, registryVersionAliasesMerged)
			}
			if after.Projects[link] != aliasSlug {
				t.Fatalf("alias key rewritten: %v", after.Projects)
			}
			wantKey := registryKeyForOS(target)
			if after.Projects[wantKey] != tc.wantPrimary && after.Projects[target] != tc.wantPrimary {
				t.Fatalf("canonical key = %q (raw %q), want %q", after.Projects[wantKey], after.Projects[target], tc.wantPrimary)
			}
		})
	}
}

// TestMergeAliasSlugsIsIdempotentAndKeepsConflicts reruns the merge, as
// happens when an older binary drops the version field, and checks that a
// same-named but different file in the primary is never overwritten.
func TestMergeAliasSlugsIsIdempotentAndKeepsConflicts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	target := filepath.Join(realTempDir(t), "repo")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := symlinkTo(t, target, realTempDir(t), "repo-link")
	dir := seedSplitRegistry(t, home, map[string]string{link: "old", target: "repo"})
	writeChat(t, dir, "old", "session-a.jsonl", "alias")
	writeChat(t, dir, "old", "session-clash.jsonl", "alias-clash")
	keep := writeChat(t, dir, "repo", "session-clash.jsonl", "primary-clash")

	reg, err := newProjectRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		data := reg.load()
		reg.mergeAliasSlugs(&data)
		if data.Projects[target] != "repo" {
			t.Fatalf("run %d: canonical slug = %q", i, data.Projects[target])
		}
	}
	got, err := os.ReadFile(keep)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "primary-clash" {
		t.Fatalf("primary file overwritten: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "tmp", "repo", ChatsDirName, "session-a.jsonl")); err != nil {
		t.Fatalf("non-conflicting alias chat not merged: %v", err)
	}
}
