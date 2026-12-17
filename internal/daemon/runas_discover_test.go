package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func startTestServerClient(t *testing.T, opts ServerOptions) (*Server, *client.Client) {
	t.Helper()
	opts.SkipLoginShellEnv = true
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	cConn, sConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	go srv.ServeStream(ctx, sConn)

	cli := client.New(cConn)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = cli.Close()
		_ = srv.Close()
	})
	if _, err := cli.Initialize(context.Background(), protocol.PeerInfo{Name: "test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return srv, cli
}

func TestRemoteDiscoverGCP(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GCLOUD_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("CLOUDSDK_CONFIG", filepath.Join(home, "no-gcloud"))

	var calledWith string
	srv, cli := startTestServerClient(t, ServerOptions{
		DiscoverGCPFunc: func(_ context.Context, project string, _ *config.GCPIAPConfig) ([]remote.DiscoveredGCEInstance, error) {
			calledWith = project
			return []remote.DiscoveredGCEInstance{
				{Name: "gpu-01", Zone: "us-central1-a", Project: project, Status: "RUNNING", MachineType: "g2-standard-8", InternalIP: "10.0.0.1"},
				{Name: "gpu-02", Zone: "us-west1-b", Project: project, Status: "RUNNING", MachineType: "n2-standard-4", InternalIP: "10.0.0.2"},
				{Name: "gpu-01", Zone: "europe-west4-a", Project: project, Status: "TERMINATED", MachineType: "g2-standard-8"},
			}, nil
		},
	})
	ctx := context.Background()

	// 1. Empty project and no default returns empty list without error.
	emptyRes, err := cli.RemoteDiscoverGCP(ctx, protocol.RemoteDiscoverGCPParams{})
	if err != nil {
		t.Fatalf("RemoteDiscoverGCP empty: %v", err)
	}
	if emptyRes.DefaultProject != "" || emptyRes.Project != "" || len(emptyRes.Instances) != 0 {
		t.Fatalf("empty discovery = %+v, want empty result", emptyRes)
	}
	if calledWith != "" {
		t.Fatalf("DiscoverGCPFunc should not be called when project is empty; got %q", calledWith)
	}

	// Seed two configured gcp-iap profiles: one pinned to us-central1-a, one zone-less.
	if _, _, err := srv.storeReg.Global().Mutate(0, func(gs *config.Settings) error {
		if err := gs.SetRemoteHost("gpu-1", config.RemoteHostProfile{
			Transport: config.TransportGCPIAP,
			IAP:       &config.GCPIAPConfig{Project: "demo-proj", Zone: "us-central1-a", Instance: "gpu-01"},
		}); err != nil {
			return err
		}
		return gs.SetRemoteHost("gpu-2", config.RemoteHostProfile{
			Transport: config.TransportGCPIAP,
			IAP:       &config.GCPIAPConfig{Project: "demo-proj", Instance: "gpu-02"},
		})
	}); err != nil {
		t.Fatalf("seed remote hosts: %v", err)
	}

	// 2. Default project from GOOGLE_CLOUD_PROJECT marks matching profiles as AlreadyConfigured.
	t.Setenv("GOOGLE_CLOUD_PROJECT", "demo-proj")
	res, err := cli.RemoteDiscoverGCP(ctx, protocol.RemoteDiscoverGCPParams{})
	if err != nil {
		t.Fatalf("RemoteDiscoverGCP default project: %v", err)
	}
	if res.Project != "demo-proj" || res.DefaultProject != "demo-proj" {
		t.Fatalf("Project/DefaultProject = (%q, %q), want (demo-proj, demo-proj)", res.Project, res.DefaultProject)
	}
	if len(res.Instances) != 3 {
		t.Fatalf("len(Instances) = %d, want 3", len(res.Instances))
	}
	if !res.Instances[0].AlreadyConfigured {
		t.Errorf("expected gpu-01/us-central1-a AlreadyConfigured=true")
	}
	if !res.Instances[1].AlreadyConfigured {
		t.Errorf("expected gpu-02/us-west1-b (zone-less profile) AlreadyConfigured=true")
	}
	if res.Instances[2].AlreadyConfigured {
		t.Errorf("expected gpu-01/europe-west4-a (different zone) AlreadyConfigured=false")
	}

	// 3. Explicit project overrides default while still reporting DefaultProject.
	res2, err := cli.RemoteDiscoverGCP(ctx, protocol.RemoteDiscoverGCPParams{Project: "other-proj"})
	if err != nil {
		t.Fatalf("RemoteDiscoverGCP explicit project: %v", err)
	}
	if res2.Project != "other-proj" || res2.DefaultProject != "demo-proj" || calledWith != "other-proj" {
		t.Fatalf("explicit project result = (%q, %q, called=%q)", res2.Project, res2.DefaultProject, calledWith)
	}
	for _, inst := range res2.Instances {
		if inst.AlreadyConfigured {
			t.Errorf("unexpected AlreadyConfigured=true for other-proj instance %+v", inst)
		}
	}
}

func TestProjectSetRunAsAndListings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local sudo -u is unsupported on Windows")
	}
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	srv, cli := startTestServerClient(t, ServerOptions{})
	ctx := context.Background()

	repoA := t.TempDir()
	repoB := t.TempDir()
	refA, err := cli.ProjectOpen(ctx, repoA)
	if err != nil {
		t.Fatalf("ProjectOpen repoA: %v", err)
	}
	if _, err := cli.ProjectOpen(ctx, repoB); err != nil {
		t.Fatalf("ProjectOpen repoB: %v", err)
	}

	// Invalid username is rejected before persisting.
	if _, err := cli.ProjectSetRunAs(ctx, protocol.ProjectSetRunAsParams{Root: refA.Root, User: "-bad;id"}); !client.IsRPCErrorCode(err, jsonrpc.ErrInvalidParams) {
		t.Fatalf("invalid user err = %v, want ErrInvalidParams", err)
	}

	// Open live sessions in both repoA and repoB.
	sessA, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: refA.Root})
	if err != nil {
		t.Fatalf("SessionNew repoA: %v", err)
	}
	sessB, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repoB})
	if err != nil {
		t.Fatalf("SessionNew repoB: %v", err)
	}

	// Active turn in repoA must reject project/setRunAs with ErrCodeTurnInProgress.
	srv.mu.Lock()
	msA := srv.sessions[sessA.SessionID]
	srv.mu.Unlock()
	msA.mu.Lock()
	msA.activeTurnID = "turn-busy"
	msA.mu.Unlock()

	if _, err := cli.ProjectSetRunAs(ctx, protocol.ProjectSetRunAsParams{Root: refA.Root, User: "appuser"}); !client.IsRPCErrorCode(err, protocol.ErrCodeTurnInProgress) {
		t.Fatalf("active turn setRunAs err = %v, want ErrCodeTurnInProgress", err)
	}

	msA.mu.Lock()
	msA.activeTurnID = ""
	msA.mu.Unlock()

	// Idle session in repoA is closed and counted in Reconnected; repoB stays live.
	setRes, err := cli.ProjectSetRunAs(ctx, protocol.ProjectSetRunAsParams{Root: refA.Root, User: "appuser"})
	if err != nil {
		t.Fatalf("ProjectSetRunAs set: %v", err)
	}
	if setRes.User != "appuser" || setRes.Reconnected != 1 {
		t.Fatalf("ProjectSetRunAs result = %+v, want User=appuser Reconnected=1", setRes)
	}

	srv.mu.Lock()
	_, aStillLive := srv.sessions[sessA.SessionID]
	_, bStillLive := srv.sessions[sessB.SessionID]
	srv.mu.Unlock()
	if aStillLive {
		t.Fatal("expected repoA session to be closed after project/setRunAs")
	}
	if !bStillLive {
		t.Fatal("expected unrelated repoB session to stay live")
	}

	// project/list reflects RunAsUser on repoA only.
	projList, err := cli.ProjectList(ctx)
	if err != nil {
		t.Fatalf("ProjectList: %v", err)
	}
	var gotRunAsA, gotRunAsB string
	for _, p := range projList.Projects {
		switch p.Root {
		case refA.Root:
			gotRunAsA = p.RunAsUser
		case sessB.Root:
			gotRunAsB = p.RunAsUser
		}
	}
	if gotRunAsA != "appuser" || gotRunAsB != "" {
		t.Fatalf("ProjectList RunAsUser = (A:%q, B:%q), want (appuser, empty)", gotRunAsA, gotRunAsB)
	}

	// Clearing runAsUser resets it cleanly.
	clrRes, err := cli.ProjectSetRunAs(ctx, protocol.ProjectSetRunAsParams{Root: refA.Root, User: ""})
	if err != nil {
		t.Fatalf("ProjectSetRunAs clear: %v", err)
	}
	if clrRes.User != "" || clrRes.Reconnected != 0 {
		t.Fatalf("clear result = %+v, want User='' Reconnected=0", clrRes)
	}
	if got := srv.resolveRunAsUser(refA.Root); got != "" {
		t.Fatalf("resolveRunAsUser after clear = %q, want empty", got)
	}
}

func TestPermissionErrorEnrichment(t *testing.T) {
	t.Parallel()

	// 1. Workspace escape errors (Data == nil) must NOT be turned into sudo hints.
	escapeErr := &jsonrpc.RPCError{Code: protocol.ErrCodePermissionDenied, Message: "path escapes workspace root"}
	gotEscape := enrichPermissionError(escapeErr, storage.Workspace{Root: "/tmp/repo"}, "../secret")
	var rpcEsc *jsonrpc.RPCError
	if !errors.As(gotEscape, &rpcEsc) || rpcEsc.Data != nil {
		t.Fatalf("escape error unexpectedly enriched: %+v", rpcEsc)
	}

	// 2. fs.ErrPermission on local root attaches PermissionErrorData with SuggestedUser on non-root Unix.
	rawPerm := fs.ErrPermission
	gotLocal := enrichPermissionError(rawPerm, storage.Workspace{Root: "/"}, "/")
	var rpcLocal *jsonrpc.RPCError
	if !errors.As(gotLocal, &rpcLocal) || rpcLocal.Code != protocol.ErrCodePermissionDenied {
		t.Fatalf("local perm err = %v, want ErrCodePermissionDenied", gotLocal)
	}
	dataLocal, ok := rpcLocal.Data.(protocol.PermissionErrorData)
	if !ok {
		t.Fatalf("local perm Data type = %T, want protocol.PermissionErrorData", rpcLocal.Data)
	}
	if dataLocal.Kind != "permission" || dataLocal.Root != "/" || dataLocal.Path != "/" {
		t.Fatalf("local perm Data = %+v", dataLocal)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 && dataLocal.SuggestedUser != "root" {
		t.Fatalf("local perm SuggestedUser for / = %q, want root", dataLocal.SuggestedUser)
	}

	// 3. Remote permission denied attaches Root & HostID without local owner lookup.
	gotRemote := enrichPermissionError(errors.New("ssh: permission denied"), storage.Workspace{HostID: "devbox", Root: "/srv/app"}, "/srv/app")
	var rpcRemote *jsonrpc.RPCError
	if !errors.As(gotRemote, &rpcRemote) || rpcRemote.Code != protocol.ErrCodePermissionDenied {
		t.Fatalf("remote perm err = %v, want ErrCodePermissionDenied", gotRemote)
	}
	dataRemote, ok := rpcRemote.Data.(protocol.PermissionErrorData)
	if !ok || dataRemote.Kind != "permission" || dataRemote.HostID != "devbox" || dataRemote.Root != "/srv/app" || dataRemote.SuggestedUser != "" {
		t.Fatalf("remote perm Data = %+v", rpcRemote.Data)
	}
}

func TestFSReadPermissionErrorCarriesStructuredData(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX chmod 0000 permission enforcement requires non-root Unix")
	}
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	_, cli := startTestServerClient(t, ServerOptions{})
	ctx := context.Background()

	repo := t.TempDir()
	secret := filepath.Join(repo, "locked.txt")
	if err := os.WriteFile(secret, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(secret, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(secret, 0o600) })

	ref, err := cli.ProjectOpen(ctx, repo)
	if err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}

	_, err = cli.FSRead(ctx, protocol.FSReadParams{
		Ref:  protocol.FSRef{Root: ref.Root},
		Path: "locked.txt",
	})
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodePermissionDenied {
		t.Fatalf("FSRead locked.txt err = %v, want ErrCodePermissionDenied", err)
	}
	rawData, mErr := json.Marshal(rpcErr.Data)
	if mErr != nil {
		t.Fatalf("marshal error data: %v", mErr)
	}
	var perm protocol.PermissionErrorData
	if err := json.Unmarshal(rawData, &perm); err != nil {
		t.Fatalf("unmarshal PermissionErrorData: %v (raw=%s)", err, string(rawData))
	}
	if perm.Kind != "permission" || perm.Path != "locked.txt" || perm.Root != ref.Root {
		t.Fatalf("PermissionErrorData = %+v, want kind=permission path=locked.txt root=%s", perm, ref.Root)
	}
}
