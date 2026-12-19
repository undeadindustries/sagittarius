package fsservice

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestValidateGitBranchName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "simple", input: "main"},
		{name: "slashed", input: "feat/branch-switcher_v2.1"},
		{name: "empty", input: "", wantErr: true},
		{name: "leading dash flag injection", input: "-f", wantErr: true},
		{name: "double dash flag", input: "--force", wantErr: true},
		{name: "reserved HEAD", input: "HEAD", wantErr: true},
		{name: "reserved at", input: "@", wantErr: true},
		{name: "double dot", input: "a..b", wantErr: true},
		{name: "reflog brace", input: "main@{1}", wantErr: true},
		{name: "space", input: "my branch", wantErr: true},
		{name: "newline", input: "main\nfoo", wantErr: true},
		{name: "tilde", input: "main~1", wantErr: true},
		{name: "caret", input: "main^2", wantErr: true},
		{name: "colon", input: "a:b", wantErr: true},
		{name: "wildcard", input: "feat/*", wantErr: true},
		{name: "backslash", input: `feat\bar`, wantErr: true},
		{name: "leading slash", input: "/main", wantErr: true},
		{name: "trailing slash", input: "main/", wantErr: true},
		{name: "double slash", input: "feat//bar", wantErr: true},
		{name: "leading dot segment", input: "feat/.hidden", wantErr: true},
		{name: "trailing dot segment", input: "feat/foo.", wantErr: true},
		{name: "dot lock suffix", input: "feat/foo.lock", wantErr: true},
		{name: "too long", input: strings.Repeat("a", maxGitBranchNameLen+1), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateGitBranchName(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateGitBranchName(%q) err = %v, wantErr = %v", tc.input, err, tc.wantErr)
			}
		})
	}
}

func TestValidateGitRemoteRef(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "origin main", input: "origin/main"},
		{name: "origin slashed branch", input: "origin/feat/ui-polish"},
		{name: "no slash", input: "main", wantErr: true},
		{name: "remote HEAD", input: "origin/HEAD", wantErr: true},
		{name: "flag injection", input: "--track/main", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateGitRemoteRef(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateGitRemoteRef(%q) err = %v, wantErr = %v", tc.input, err, tc.wantErr)
			}
		})
	}
}

func TestParseAheadBehind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		track      string
		wantAhead  int
		wantBehind int
	}{
		{"", 0, 0},
		{"gone", 0, 0},
		{"ahead 3", 3, 0},
		{"behind 2", 0, 2},
		{"ahead 4, behind 7", 4, 7},
	}
	for _, tc := range cases {
		a, b := ParseAheadBehind(tc.track)
		if a != tc.wantAhead || b != tc.wantBehind {
			t.Fatalf("ParseAheadBehind(%q) = (%d,%d), want (%d,%d)", tc.track, a, b, tc.wantAhead, tc.wantBehind)
		}
	}
}

func TestParseGitForEachRefOutput(t *testing.T) {
	t.Parallel()
	rec := func(ref, head, up, track, sha, unix, subj string) string {
		return strings.Join([]string{ref, head, up, track, sha, unix, subj}, "\x1f") + "\x1e\n"
	}
	raw := rec("refs/heads/older", " ", "", "", "1111111", "100", "older commit") +
		rec("refs/remotes/origin/HEAD", " ", "", "", "2222222", "500", "symref") +
		rec("refs/remotes/origin/feat/x", " ", "", "", "3333333", "400", "remote feat") +
		rec("refs/heads/current-br", "*", "origin/current-br", "ahead 2, behind 1", "4444444", "50", "active commit") +
		rec("refs/heads/newer", " ", "origin/newer", "ahead 1", "5555555", "300", "newer commit")

	got := ParseGitForEachRefOutput([]byte(raw))
	if len(got) != 4 {
		t.Fatalf("len(got) = %d, want 4 (%+v)", len(got), got)
	}
	if got[0].Name != "current-br" || !got[0].Current || got[0].Ahead != 2 || got[0].Behind != 1 {
		t.Fatalf("got[0] = %+v, want current-br ahead 2 behind 1", got[0])
	}
	if got[1].Name != "newer" || got[2].Name != "older" {
		t.Fatalf("local order = [%s, %s], want [newer, older]", got[1].Name, got[2].Name)
	}
	if got[3].Name != "origin/feat/x" || got[3].Remote != "origin" {
		t.Fatalf("got[3] = %+v, want remote origin/feat/x", got[3])
	}
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", "app.txt")
	runTestGit(t, dir, "commit", "-m", "initial commit")
	return dir
}

func TestLocalAndHostGitBranchesAndCheckout(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	t.Run("non-git directory", func(t *testing.T) {
		dir := t.TempDir()
		b, err := OpenLocal(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = b.Close() }()

		res, err := b.GitBranches(context.Background())
		if err != nil {
			t.Fatalf("GitBranches: %v", err)
		}
		if res.IsRepo {
			t.Fatalf("expected IsRepo=false for non-git dir")
		}
		_, err = b.GitCheckout(context.Background(), protocol.FSGitCheckoutParams{Branch: "main"})
		if rpc, ok := errors.AsType[*jsonrpc.RPCError](err); !ok || rpc.Code != jsonrpc.ErrInvalidParams {
			t.Fatalf("checkout non-git err = %v, want ErrInvalidParams", err)
		}
	})

	t.Run("unborn repo", func(t *testing.T) {
		dir := t.TempDir()
		runTestGit(t, dir, "init", "-b", "main")
		b, err := OpenLocal(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = b.Close() }()

		res, err := b.GitBranches(context.Background())
		if err != nil {
			t.Fatalf("GitBranches: %v", err)
		}
		if !res.IsRepo || res.Current != "main" || res.Detached || len(res.Branches) != 1 {
			t.Fatalf("unborn GitBranches = %+v", res)
		}
	})

	t.Run("switch, create, conflict refusal, in-progress op refusal, remote tracking", func(t *testing.T) {
		originDir := t.TempDir()
		runTestGit(t, originDir, "init", "--bare", "-b", "main")

		dir := initTestGitRepo(t)
		runTestGit(t, dir, "remote", "add", "origin", originDir)
		runTestGit(t, dir, "push", "-u", "origin", "main")

		// Push a second branch to origin and delete it locally so it exists only as origin/remote-only.
		runTestGit(t, dir, "checkout", "-b", "remote-only")
		if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v-remote\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "commit", "-am", "remote branch change")
		runTestGit(t, dir, "push", "-u", "origin", "remote-only")
		runTestGit(t, dir, "checkout", "main")
		runTestGit(t, dir, "branch", "-D", "remote-only")

		b, err := OpenLocal(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = b.Close() }()

		ctx := context.Background()

		// 1. Create a new local branch.
		created, err := b.GitCheckout(ctx, protocol.FSGitCheckoutParams{
			Branch: "feat/demo",
			Create: true,
		})
		if err != nil {
			t.Fatalf("create branch: %v", err)
		}
		if created.Branch != "feat/demo" || created.PreviousBranch != "main" || created.HeadSHA == "" {
			t.Fatalf("created = %+v", created)
		}
		if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v2-demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "commit", "-am", "demo change")

		// 2. Duplicate create returns ErrCodeFSConflict.
		_, err = b.GitCheckout(ctx, protocol.FSGitCheckoutParams{Branch: "feat/demo", Create: true})
		if rpc, ok := errors.AsType[*jsonrpc.RPCError](err); !ok || rpc.Code != protocol.ErrCodeFSConflict {
			t.Fatalf("duplicate create err = %v, want ErrCodeFSConflict", err)
		}

		// 3. Conflicting dirty edit refuses switch without losing local changes.
		if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("unsaved-local-edit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		listDirty, err := b.GitBranches(ctx)
		if err != nil {
			t.Fatalf("GitBranches dirty: %v", err)
		}
		if !listDirty.Dirty || listDirty.Current != "feat/demo" {
			t.Fatalf("listDirty = %+v, want Dirty=true Current=feat/demo", listDirty)
		}

		_, err = b.GitCheckout(ctx, protocol.FSGitCheckoutParams{Branch: "main"})
		if rpc, ok := errors.AsType[*jsonrpc.RPCError](err); !ok || rpc.Code != protocol.ErrCodeFSConflict {
			t.Fatalf("dirty conflict switch err = %v, want ErrCodeFSConflict", err)
		}
		// Local edit must still be intact on disk.
		gotBytes, err := os.ReadFile(filepath.Join(dir, "app.txt"))
		if err != nil || string(gotBytes) != "unsaved-local-edit\n" {
			t.Fatalf("local edit lost or corrupted: %q (err=%v)", string(gotBytes), err)
		}

		// Restore clean file so subsequent switches succeed.
		runTestGit(t, dir, "checkout", "--", "app.txt")

		// 4. Switch back to main via HostBackend (validates HostBackend parity).
		hb, err := OpenHost(ctx, dir, tools.LocalHost{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = hb.Close() }()

		switched, err := hb.GitCheckout(ctx, protocol.FSGitCheckoutParams{Branch: "main"})
		if err != nil {
			t.Fatalf("HostBackend GitCheckout main: %v", err)
		}
		if switched.Branch != "main" || switched.PreviousBranch != "feat/demo" {
			t.Fatalf("switched = %+v", switched)
		}

		// 5. Track remote-only branch via HostBackend.
		tracked, err := hb.GitCheckout(ctx, protocol.FSGitCheckoutParams{TrackRemote: "origin/remote-only"})
		if err != nil {
			t.Fatalf("HostBackend track remote: %v", err)
		}
		if tracked.Branch != "remote-only" || tracked.PreviousBranch != "main" {
			t.Fatalf("tracked = %+v", tracked)
		}

		// 6. Block during in-progress merge.
		mergeHead := filepath.Join(dir, ".git", "MERGE_HEAD")
		if err := os.WriteFile(mergeHead, []byte(tracked.HeadSHA+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Remove(mergeHead) }()

		listMerge, err := hb.GitBranches(ctx)
		if err != nil {
			t.Fatalf("HostBackend GitBranches merge: %v", err)
		}
		if listMerge.InProgressOp != "merge" {
			t.Fatalf("InProgressOp = %q, want merge", listMerge.InProgressOp)
		}
		_, err = b.GitCheckout(ctx, protocol.FSGitCheckoutParams{Branch: "main"})
		if rpc, ok := errors.AsType[*jsonrpc.RPCError](err); !ok || rpc.Code != protocol.ErrCodeFSConflict {
			t.Fatalf("merge-in-progress checkout err = %v, want ErrCodeFSConflict", err)
		}
	})
}
