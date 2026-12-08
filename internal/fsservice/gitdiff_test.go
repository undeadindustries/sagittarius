package fsservice

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
}

func TestLocalBackendGitDiffTrackedUntrackedAndExternalDiffHardening(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	root := t.TempDir()
	runGitTest(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "a.txt")
	runGitTest(t, root, "commit", "-m", "init")

	// Configure a hostile diff.external that would create a sentinel file if run.
	sentinel := filepath.Join(root, "pwned")
	runGitTest(t, root, "config", "diff.external", "touch "+sentinel)

	// Modify tracked file and create an untracked file.
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("one\nTWO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := OpenLocal(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	res, err := b.GitDiff(context.Background(), "", false)
	if err != nil {
		t.Fatalf("GitDiff: %v", err)
	}
	if !res.IsRepo {
		t.Fatal("expected IsRepo=true")
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("SECURITY FAILURE: git diff.external executed!")
	}
	if len(res.Files) != 2 {
		t.Fatalf("got %d files, want 2: %+v", len(res.Files), res.Files)
	}
	if res.Files[0].Path != "a.txt" || res.Files[0].Status != "modified" || len(res.Files[0].Hunks) != 1 {
		t.Fatalf("a.txt diff unexpected: %+v", res.Files[0])
	}
	if res.Files[1].Path != "new.txt" || res.Files[1].Status != "added" || res.Files[1].Additions != 2 {
		t.Fatalf("new.txt diff unexpected: %+v", res.Files[1])
	}

	// Single-file filter.
	filtered, err := b.GitDiff(context.Background(), "a.txt", false)
	if err != nil || len(filtered.Files) != 1 || filtered.Files[0].Path != "a.txt" {
		t.Fatalf("filtered GitDiff unexpected: %+v err=%v", filtered, err)
	}
}

func TestLocalBackendGitDiffNonRepo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	b, err := OpenLocal(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	res, err := b.GitDiff(context.Background(), "", false)
	if err != nil {
		t.Fatalf("GitDiff non-repo: %v", err)
	}
	if res.IsRepo || len(res.Files) != 0 {
		t.Fatalf("expected IsRepo=false and 0 files, got %+v", res)
	}
}

func TestLocalBackendGitDiffSubdirConfinementAndMnemonicPrefix(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	repo := t.TempDir()
	runGitTest(t, repo, "init")
	runGitTest(t, repo, "config", "diff.mnemonicPrefix", "true")
	appDir := filepath.Join(repo, "services", "app")
	secretDir := filepath.Join(repo, "services", "secret")
	_ = os.MkdirAll(appDir, 0o755)
	_ = os.MkdirAll(secretDir, 0o755)
	_ = os.WriteFile(filepath.Join(appDir, "main.go"), []byte("v1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(secretDir, "env.txt"), []byte("secret1\n"), 0o644)
	runGitTest(t, repo, "add", ".")
	runGitTest(t, repo, "commit", "-m", "init")

	// Modify both app and sibling secret dir outside the workspace root.
	_ = os.WriteFile(filepath.Join(appDir, "main.go"), []byte("v2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(secretDir, "env.txt"), []byte("secret2\n"), 0o644)

	b, err := OpenLocal(appDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	res, err := b.GitDiff(context.Background(), "", false)
	if err != nil {
		t.Fatalf("GitDiff subdir: %v", err)
	}
	if len(res.Files) != 1 || res.Files[0].Path != "main.go" {
		t.Fatalf("subdir GitDiff leaked outside root or kept mnemonic prefix: %+v", res.Files)
	}

	// Pathspec magic :(top)... must NOT read sibling directory outside appDir.
	magicRes, err := b.GitDiff(context.Background(), ":(top)services/secret/env.txt", false)
	if err == nil && len(magicRes.Files) != 0 {
		t.Fatalf("SECURITY FAILURE: pathspec magic leaked files outside workspace: %+v", magicRes.Files)
	}
}
