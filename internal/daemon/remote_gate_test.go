package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// fakeBinaryState drives the injected probe and provision hooks so the gate
// can be tested without real version strings (tests run as "dev").
type fakeBinaryState struct {
	mu          sync.Mutex
	status      map[string]string
	installable map[string]bool
	probes      map[string]int
	provisions  map[string]int
}

func newFakeBinaryState() *fakeBinaryState {
	return &fakeBinaryState{
		status:      map[string]string{},
		installable: map[string]bool{},
		probes:      map[string]int{},
		provisions:  map[string]int{},
	}
}

func (f *fakeBinaryState) set(host, status string, installable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[host] = status
	f.installable[host] = installable
}

func (f *fakeBinaryState) counts(host string) (probes, provisions int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.probes[host], f.provisions[host]
}

func (f *fakeBinaryState) probe(_ context.Context, opts remote.ProbeOptions) (protocol.RemoteTestResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	host := opts.Profile.SSH
	f.probes[host]++
	st := f.status[host]
	if st == "" {
		st = protocol.RemoteBinaryCurrent
	}
	res := protocol.RemoteTestResult{
		OK:             true,
		OS:             "linux",
		Arch:           "amd64",
		ClientVersion:  "v9.9.9",
		RemoteVersion:  "v9.9.8",
		BinaryStatus:   st,
		NeedsProvision: st != protocol.RemoteBinaryCurrent,
		Installable:    f.installable[host],
	}
	if st != protocol.RemoteBinaryMissing {
		res.RemoteBinaryPath = "/home/dev/.sagittarius/bin/sagittarius"
	}
	return res, nil
}

func (f *fakeBinaryState) provision(_ context.Context, _ string, prof config.RemoteHostProfile) (protocol.RemoteProvisionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.provisions[prof.SSH]++
	f.status[prof.SSH] = protocol.RemoteBinaryCurrent
	return protocol.RemoteProvisionResult{OK: true, Method: "fake"}, nil
}

func startGateDaemon(t *testing.T, fake *fakeBinaryState) (*client.Client, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX remote workspace test")
	}
	clientHome := t.TempDir()
	remoteHome := filepath.Join(t.TempDir(), "remote-home")
	if err := os.MkdirAll(filepath.Join(remoteHome, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	sshBin := installDaemonFakeSSH(t, t.TempDir(), remoteHome, filepath.Join(t.TempDir(), "env.json"))
	t.Setenv("SAGITTARIUS_HOME", clientHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	sockDir, err := os.MkdirTemp("", "sag-gate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "d.sock")
	srv, err := daemon.NewServer(daemon.ServerOptions{
		SocketPath:        sockPath,
		SkipLoginShellEnv: true,
		SSHBinary:         sshBin,
		SSHBaseEnv:        []string{"HOME=" + clientHome, "PATH=" + os.Getenv("PATH")},
		ProbeFunc:         fake.probe,
		ProvisionFunc:     fake.provision,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln, err := daemon.Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeListener(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		<-done
	})
	cli, _, err := client.DialOrStartDaemon(ctx, client.DialOptions{
		SocketPath:    sockPath,
		ClientName:    "gate-test",
		ClientVersion: "dev",
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli, filepath.Join(remoteHome, "proj")
}

func saveGateHost(t *testing.T, cli *client.Client, id, provisioning string) {
	t.Helper()
	if _, err := cli.RemoteSave(context.Background(), protocol.RemoteSaveParams{
		ID:           id,
		SSH:          id,
		Provisioning: provisioning,
	}); err != nil {
		t.Fatalf("RemoteSave(%s): %v", id, err)
	}
}

func openGateSession(cli *client.Client, host, root string) error {
	ctx := context.Background()
	h, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root, HostID: host})
	if err != nil {
		return err
	}
	return cli.SessionClose(ctx, h.SessionID)
}

func skewData(t *testing.T, err error) protocol.RemoteSkewData {
	t.Helper()
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeHostVersionSkew {
		t.Fatalf("want ErrCodeHostVersionSkew, got %v", err)
	}
	raw, mErr := json.Marshal(rpcErr.Data)
	if mErr != nil {
		t.Fatal(mErr)
	}
	var data protocol.RemoteSkewData
	if uErr := json.Unmarshal(raw, &data); uErr != nil {
		t.Fatalf("decode skew data %s: %v", raw, uErr)
	}
	return data
}

func TestRemoteBinaryGate_AskReportsSkewAndAcceptBypasses(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "askbox", "")
	fake.set("askbox", protocol.RemoteBinaryOutdated, true)

	data := skewData(t, openGateSession(cli, "askbox", root))
	if data.HostID != "askbox" || data.Reason != protocol.RemoteBinaryOutdated || !data.Installable ||
		data.RemoteVersion != "v9.9.8" || data.ClientVersion != "v9.9.9" {
		t.Fatalf("skew data = %+v", data)
	}
	if _, prov := fake.counts("askbox"); prov != 0 {
		t.Fatalf("ask policy must not provision, got %d", prov)
	}

	if err := cli.RemoteAcceptSkew(context.Background(), "askbox"); err != nil {
		t.Fatalf("RemoteAcceptSkew: %v", err)
	}
	if err := openGateSession(cli, "askbox", root); err != nil {
		t.Fatalf("open after accept: %v", err)
	}
	probes, _ := fake.counts("askbox")
	if err := openGateSession(cli, "askbox", root); err != nil {
		t.Fatalf("second open after accept: %v", err)
	}
	if again, _ := fake.counts("askbox"); again != probes {
		t.Fatalf("accepted host re-probed: %d -> %d", probes, again)
	}
}

func TestRemoteBinaryGate_MissingCannotBeAccepted(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "emptybox", "ask")
	fake.set("emptybox", protocol.RemoteBinaryMissing, false)

	if err := cli.RemoteAcceptSkew(context.Background(), "emptybox"); err != nil {
		t.Fatalf("RemoteAcceptSkew: %v", err)
	}
	data := skewData(t, openGateSession(cli, "emptybox", root))
	if data.Reason != protocol.RemoteBinaryMissing || data.Installable {
		t.Fatalf("skew data = %+v", data)
	}
}

func TestRemoteBinaryGate_AutoProvisionsOnce(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "autobox", "auto")
	fake.set("autobox", protocol.RemoteBinaryOutdated, true)

	for i := range 2 {
		if err := openGateSession(cli, "autobox", root); err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
	}
	probes, prov := fake.counts("autobox")
	if prov != 1 || probes != 1 {
		t.Fatalf("auto: probes=%d provisions=%d, want 1/1", probes, prov)
	}
}

func TestRemoteBinaryGate_AutoWithoutInstallableAsks(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "nobuild", "auto")
	fake.set("nobuild", protocol.RemoteBinaryOutdated, false)

	data := skewData(t, openGateSession(cli, "nobuild", root))
	if data.Installable {
		t.Fatalf("skew data = %+v", data)
	}
}

func TestRemoteBinaryGate_NeverSkipsProbe(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "neverbox", "never")
	fake.set("neverbox", protocol.RemoteBinaryOutdated, true)

	if err := openGateSession(cli, "neverbox", root); err != nil {
		t.Fatalf("open: %v", err)
	}
	if probes, prov := fake.counts("neverbox"); probes != 0 || prov != 0 {
		t.Fatalf("never: probes=%d provisions=%d", probes, prov)
	}
}

func TestRemoteBinaryGate_ProvisionRPCClearsSkew(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "fixbox", "ask")
	fake.set("fixbox", protocol.RemoteBinaryOutdated, true)

	skewData(t, openGateSession(cli, "fixbox", root))
	if _, err := cli.RemoteProvision(context.Background(), "fixbox", true); err != nil {
		t.Fatalf("RemoteProvision: %v", err)
	}
	if err := openGateSession(cli, "fixbox", root); err != nil {
		t.Fatalf("open after provision: %v", err)
	}
}

func TestRemoteBinaryGate_TestRefreshesCheck(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "drift", "ask")

	if err := openGateSession(cli, "drift", root); err != nil {
		t.Fatalf("open current: %v", err)
	}
	// The host binary goes stale behind the daemon's back; remote/test must
	// invalidate the cached pass so the next open re-checks.
	fake.set("drift", protocol.RemoteBinaryOutdated, true)
	res, err := cli.RemoteTest(context.Background(), "drift")
	if err != nil || res.BinaryStatus != protocol.RemoteBinaryOutdated {
		t.Fatalf("RemoteTest = %+v, %v", res, err)
	}
	skewData(t, openGateSession(cli, "drift", root))
}

func TestRemoteBinaryGate_AutoNeverDowngradesNewerHost(t *testing.T) {
	fake := newFakeBinaryState()
	cli, root := startGateDaemon(t, fake)
	saveGateHost(t, cli, "newerbox", "auto")
	fake.set("newerbox", protocol.RemoteBinaryNewer, true)

	// Even under provisioning="auto", a newer remote binary must not be silently
	// downgraded; the daemon returns ErrCodeHostVersionSkew with reason="newer".
	data := skewData(t, openGateSession(cli, "newerbox", root))
	if data.Reason != protocol.RemoteBinaryNewer || !data.Installable {
		t.Fatalf("skew data = %+v, want reason=newer installable=true", data)
	}
	if _, prov := fake.counts("newerbox"); prov != 0 {
		t.Fatalf("provisions = %d, want 0 (must not auto-downgrade)", prov)
	}

	// Accepting skew ("Connect Anyway") allows connecting without downgrading.
	if err := cli.RemoteAcceptSkew(context.Background(), "newerbox"); err != nil {
		t.Fatalf("RemoteAcceptSkew: %v", err)
	}
	if err := openGateSession(cli, "newerbox", root); err != nil {
		t.Fatalf("open after acceptSkew: %v", err)
	}
	if _, prov := fake.counts("newerbox"); prov != 0 {
		t.Fatalf("provisions after acceptSkew = %d, want 0", prov)
	}
}
