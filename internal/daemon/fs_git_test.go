package daemon

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func runDaemonTestGit(t *testing.T, dir string, args ...string) {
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
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestDaemonFSGitBranchesCheckoutAndLiveSync(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runDaemonTestGit(t, workDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(workDir, "readme.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runDaemonTestGit(t, workDir, "add", "readme.txt")
	runDaemonTestGit(t, workDir, "commit", "-m", "initial")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	events := make(chan protocol.Event, 64)
	cli.OnEvent(func(ev protocol.Event) {
		select {
		case events <- ev:
		default:
		}
	})
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "fs-git-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: workDir})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	ref := protocol.FSRef{Root: workDir}
	listRes, err := cli.FSGitBranches(ctx, protocol.FSGitBranchesParams{Ref: ref})
	if err != nil {
		t.Fatalf("FSGitBranches: %v", err)
	}
	if !listRes.IsRepo || listRes.Current != "main" || len(listRes.Branches) != 1 {
		t.Fatalf("FSGitBranches = %+v", listRes)
	}

	// Simulate an active turn on the live session and confirm checkout is rejected.
	srv.mu.Lock()
	ms := srv.sessions[sess.SessionID]
	srv.mu.Unlock()
	if ms == nil {
		t.Fatalf("missing managedSession %q", sess.SessionID)
	}
	ms.mu.Lock()
	ms.activeTurnID = "turn-busy"
	ms.mu.Unlock()

	if _, err := cli.FSGitCheckout(ctx, protocol.FSGitCheckoutParams{
		Ref:    ref,
		Branch: "feat/new-branch",
		Create: true,
	}); !client.IsRPCErrorCode(err, protocol.ErrCodeTurnInProgress) {
		t.Fatalf("checkout during active turn err = %v, want ErrCodeTurnInProgress", err)
	}

	ms.mu.Lock()
	ms.activeTurnID = ""
	ms.mu.Unlock()

	// Create and switch to a new branch once idle.
	coRes, err := cli.FSGitCheckout(ctx, protocol.FSGitCheckoutParams{
		Ref:    ref,
		Branch: "feat/new-branch",
		Create: true,
	})
	if err != nil {
		t.Fatalf("FSGitCheckout create: %v", err)
	}
	if coRes.Branch != "feat/new-branch" || coRes.PreviousBranch != "main" {
		t.Fatalf("FSGitCheckout = %+v", coRes)
	}

	// Live session list must immediately reflect the newly checked-out branch.
	summaries, err := cli.SessionList(ctx, workDir, "")
	if err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	foundLive := false
	for _, s := range summaries.Sessions {
		if s.SessionID == sess.SessionID {
			foundLive = true
			if s.Branch != "feat/new-branch" {
				t.Fatalf("SessionList live branch = %q, want feat/new-branch", s.Branch)
			}
		}
	}
	if !foundLive {
		t.Fatalf("session %q missing from SessionList", sess.SessionID)
	}

	// Live subscribers must receive both an updated Status event and a GitChanged FilesChanged event.
	var sawStatus, sawFilesChanged bool
	deadline := time.After(3 * time.Second)
	for !sawStatus || !sawFilesChanged {
		select {
		case ev := <-events:
			if ev.SessionID != sess.SessionID {
				continue
			}
			if ev.Type == protocol.EventStatus && ev.Status != nil && ev.Status.Branch == "feat/new-branch" {
				sawStatus = true
			}
			if ev.Type == protocol.EventFilesChanged && ev.GitChanged && ev.Overflow {
				sawFilesChanged = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for git sync events (sawStatus=%v sawFilesChanged=%v)", sawStatus, sawFilesChanged)
		}
	}
}

func TestDaemonFSGitAuthzPolicies(t *testing.T) {
	pBranches, ok := daemonMethodPolicies[protocol.MethodFSGitBranches]
	if !ok || pBranches.kind != policyCap || pBranches.cap != tlsca.CapRead {
		t.Fatalf("MethodFSGitBranches policy = %+v (ok=%v), want CapRead", pBranches, ok)
	}
	pCheckout, ok := daemonMethodPolicies[protocol.MethodFSGitCheckout]
	if !ok || pCheckout.kind != policyCap || pCheckout.cap != tlsca.CapApprove {
		t.Fatalf("MethodFSGitCheckout policy = %+v (ok=%v), want CapApprove", pCheckout, ok)
	}

	srv := &Server{}
	localCaps, err := srv.requiredCapsForCall(protocol.MethodFSGitBranches, pBranches.cap, []byte(`{"ref":{"root":"/tmp/local"}}`))
	if err != nil {
		t.Fatalf("requiredCapsForCall local fs/gitBranches: %v", err)
	}
	if len(localCaps) != 1 || localCaps[0] != tlsca.CapRead {
		t.Fatalf("local fs/gitBranches caps = %v, want [read]", localCaps)
	}

	remoteCaps, err := srv.requiredCapsForCall(protocol.MethodFSGitBranches, pBranches.cap, []byte(`{"ref":{"hostId":"box","root":"/tmp/remote"}}`))
	if err != nil {
		t.Fatalf("requiredCapsForCall remote fs/gitBranches: %v", err)
	}
	if !tlsca.HasCap(remoteCaps, tlsca.CapApprove) {
		t.Fatalf("remote fs/gitBranches caps = %v, want CapApprove", remoteCaps)
	}

	coCaps, err := srv.requiredCapsForCall(protocol.MethodFSGitCheckout, pCheckout.cap, []byte(`{"ref":{"root":"/tmp/local"},"branch":"main"}`))
	if err != nil {
		t.Fatalf("requiredCapsForCall fs/gitCheckout: %v", err)
	}
	if !tlsca.HasCap(coCaps, tlsca.CapApprove) {
		t.Fatalf("fs/gitCheckout caps = %v, want CapApprove", coCaps)
	}
}
