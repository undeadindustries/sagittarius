package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiveRepoDocsManifestAndLinks(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	opts := options{
		RepoRoot: repoRoot,
		DocsDir:  "docs",
		RepoURL:  defaultRepoURL,
		Branch:   defaultBranch,
		Check:    true,
	}

	first, err := compileWiki(opts, wikiManifest, excludedDocs)
	if err != nil {
		t.Fatalf("compileWiki(first) failed: %v", err)
	}
	second, err := compileWiki(opts, wikiManifest, excludedDocs)
	if err != nil {
		t.Fatalf("compileWiki(second) failed: %v", err)
	}

	wantPageCount := len(wikiManifest) + 3 // Home.md, _Sidebar.md, _Footer.md
	if len(first.Pages) != wantPageCount {
		t.Fatalf("got %d pages, want %d", len(first.Pages), wantPageCount)
	}

	for name, body := range first.Pages {
		if second.Pages[name] != body {
			t.Errorf("non-deterministic output for %s", name)
		}
	}

	// Spot-check key link rewrites on real repo docs.
	snaps := first.Pages["Snapshots-and-Undo.md"]
	if !strings.Contains(snaps, "](https://github.com/undeadindustries/sagittarius/blob/master/SECURITY.md#project-boundary-enforcement)") {
		t.Errorf("Snapshots-and-Undo.md did not rewrite ../SECURITY.md link:\n%s", snaps)
	}
	if !strings.Contains(snaps, "](Agent-Testing)") {
		t.Errorf("Snapshots-and-Undo.md did not rewrite agent-testing.md to Agent-Testing")
	}

	cmds := first.Pages["Commands-and-Flags.md"]
	if !strings.Contains(cmds, "](Remote-Workspaces#per-workspace-elevation-sudo--u-user)") {
		t.Errorf("Commands-and-Flags.md did not rewrite ../remote.md#anchor link")
	}
	if !strings.Contains(cmds, "](https://github.com/undeadindustries/sagittarius/blob/master/docs/PARITY_CHECKLIST.md)") {
		t.Errorf("Commands-and-Flags.md did not rewrite excluded PARITY_CHECKLIST.md link to GitHub blob")
	}

	codeQuality := first.Pages["Code-Quality.md"]
	if !strings.Contains(codeQuality, "](https://github.com/undeadindustries/sagittarius/blob/master/docs/skills/verify-after-edit/SKILL.md)") {
		t.Errorf("Code-Quality.md did not rewrite SKILL.md link to GitHub blob")
	}

	agentTesting := first.Pages["Agent-Testing.md"]
	if !strings.Contains(agentTesting, "](https://github.com/undeadindustries/sagittarius/tree/master/tests/e2e)") {
		t.Errorf("Agent-Testing.md did not rewrite ../tests/e2e directory link to GitHub tree")
	}

	for _, page := range wikiManifest {
		body := first.Pages[page.Slug+".md"]
		if !strings.HasPrefix(body, "> Source: [`"+page.Source+"`](") {
			t.Errorf("%s.md missing provenance header", page.Slug)
		}
		afterHeader := strings.SplitN(body, "\n\n", 2)[1]
		if strings.HasPrefix(afterHeader, "# ") {
			t.Errorf("%s.md still starts with duplicate H1 after header: %q", page.Slug, strings.SplitN(afterHeader, "\n", 2)[0])
		}
	}
}

func TestStripLeadingH1(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "strips h1 and blank line",
			in:   "# Title\n\nBody paragraph.\n",
			want: "Body paragraph.\n",
		},
		{
			name: "strips h1 without blank line",
			in:   "# Title\nBody\n",
			want: "Body\n",
		},
		{
			name: "keeps h2",
			in:   "## Section\n\nText\n",
			want: "## Section\n\nText\n",
		},
		{
			name: "keeps plain text",
			in:   "Intro\n",
			want: "Intro\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stripLeadingH1(tc.in); got != tc.want {
				t.Errorf("stripLeadingH1(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRewriteLinksFencesSpansAndErrors(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	mustWrite(t, filepath.Join(tmp, "SECURITY.md"), "# Security\n")
	mustWrite(t, filepath.Join(tmp, "docs", "alpha.md"), "# Alpha\n")
	mustWrite(t, filepath.Join(tmp, "docs", "sub", "beta.md"), "# Beta\n")
	mustWrite(t, filepath.Join(tmp, "docs", "images", "demo.png"), "PNGDATA")
	if err := os.MkdirAll(filepath.Join(tmp, "tests", "e2e"), 0o755); err != nil {
		t.Fatalf("mkdir tests/e2e: %v", err)
	}

	root, err := os.OpenRoot(tmp)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	rc := &rewriteContext{
		root: root,
		slugBySource: map[string]string{
			"docs/alpha.md":    "Alpha-Page",
			"docs/sub/beta.md": "Beta-Page",
		},
		repoURL: "https://github.com/example/repo",
		branch:  "master",
		assets:  map[string][]byte{},
	}

	input := strings.Join([]string{
		"See [Alpha](../alpha.md#intro), [Sec](../../SECURITY.md), [E2E](../../tests/e2e), and ![Demo](../images/demo.png).",
		"External [Site](https://example.com/a(b)) and anchor [Here](#local) stay.",
		"Inline code `[Keep](../missing.md)` and ``[Keep2](../missing.md)`` stay untouched.",
		"```markdown",
		"[Inside Fence](../missing.md)",
		"```",
		"~~~",
		"[Inside Tilde](../missing.md)",
		"~~~",
		"After fence: [Alpha Again](../alpha.md \"Title\").",
	}, "\n")

	got, err := rewriteMarkdownLinks(input, "docs/sub/beta.md", rc)
	if err != nil {
		t.Fatalf("rewriteMarkdownLinks error: %v", err)
	}

	checks := []string{
		"[Alpha](Alpha-Page#intro)",
		"[Sec](https://github.com/example/repo/blob/master/SECURITY.md)",
		"[E2E](https://github.com/example/repo/tree/master/tests/e2e)",
		"![Demo](images/demo.png)",
		"[Site](https://example.com/a(b))",
		"[Here](#local)",
		"`[Keep](../missing.md)`",
		"``[Keep2](../missing.md)``",
		"[Inside Fence](../missing.md)",
		"[Inside Tilde](../missing.md)",
		"[Alpha Again](Alpha-Page \"Title\")",
	}
	for _, want := range checks {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q\nfull output:\n%s", want, got)
		}
	}
	if string(rc.assets["images/demo.png"]) != "PNGDATA" {
		t.Errorf("expected demo.png copied into assets, got %q", rc.assets["images/demo.png"])
	}

	t.Run("broken link fails", func(t *testing.T) {
		t.Parallel()
		_, err := rewriteMarkdownLinks("See [Nope](../does-not-exist.md).", "docs/sub/beta.md", rc)
		if err == nil {
			t.Fatal("expected error for broken relative link, got nil")
		}
	})

	t.Run("escaping link fails", func(t *testing.T) {
		t.Parallel()
		_, err := rewriteMarkdownLinks("See [Escape](../../../etc/passwd).", "docs/sub/beta.md", rc)
		if err == nil {
			t.Fatal("expected error for escaping relative link, got nil")
		}
	})
}

func TestSyncOutputDirPrunesStaleAndPreservesGit(t *testing.T) {
	t.Parallel()

	outDir := t.TempDir()
	mustWrite(t, filepath.Join(outDir, ".git", "HEAD"), "ref: refs/heads/master\n")
	mustWrite(t, filepath.Join(outDir, "Stale-Page.md"), "old content\n")
	mustWrite(t, filepath.Join(outDir, "images", "old.png"), "old")

	res := &buildResult{
		Pages: map[string]string{
			"Home.md": "new home\n",
		},
		Assets: map[string][]byte{
			"images/new.png": []byte("new"),
		},
	}

	if err := syncOutputDir(outDir, res); err != nil {
		t.Fatalf("syncOutputDir: %v", err)
	}

	if _, err := os.Stat(filepath.Join(outDir, ".git", "HEAD")); err != nil {
		t.Errorf(".git/HEAD should be preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "Stale-Page.md")); !os.IsNotExist(err) {
		t.Errorf("Stale-Page.md should have been pruned, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "images", "old.png")); !os.IsNotExist(err) {
		t.Errorf("images/old.png should have been pruned, err=%v", err)
	}
	gotHome, err := os.ReadFile(filepath.Join(outDir, "Home.md"))
	if err != nil || string(gotHome) != "new home\n" {
		t.Errorf("Home.md = %q, %v; want %q", gotHome, err, "new home\n")
	}
	gotImg, err := os.ReadFile(filepath.Join(outDir, "images", "new.png"))
	if err != nil || string(gotImg) != "new" {
		t.Errorf("images/new.png = %q, %v; want %q", gotImg, err, "new")
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}
