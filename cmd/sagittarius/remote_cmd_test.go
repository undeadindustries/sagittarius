package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

func TestRemoteSubcommands_AddListRemoveAndSSHTargetResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	if code := run([]string{"remote", "add", "devbox", "alice@buildbox", "--port", "2222", "--default-root", "/srv/app"}); code != 0 {
		t.Fatalf("remote add exited with %d", code)
	}
	if code := run([]string{"remote", "list", "--json"}); code != 0 {
		t.Fatalf("remote list --json exited with %d", code)
	}

	target, err := resolveCLISSHTarget("devbox", "/tmp/local-proxy")
	if err != nil {
		t.Fatalf("resolveCLISSHTarget(devbox): %v", err)
	}
	if target.Workspace.HostID != "devbox" || target.Workspace.Root != "/srv/app" {
		t.Fatalf("resolved workspace = %+v", target.Workspace)
	}
	if target.Profile.Port != 2222 || target.Profile.ProxyPath != "local:/tmp/local-proxy" {
		t.Fatalf("resolved profile = %+v", target.Profile)
	}

	// Ad-hoc user@host:/path synthesizes an ephemeral profile and persists cleanly when requested.
	ephem, err := resolveCLISSHTarget("ubuntu@devbox.internal:/srv/repo", "")
	if err != nil {
		t.Fatalf("resolveCLISSHTarget(ephemeral): %v", err)
	}
	if !ephem.Ephemeral || ephem.Profile.SSH != "ubuntu@devbox.internal" || ephem.Workspace.Root != "/srv/repo" {
		t.Fatalf("ephemeral target = %+v", ephem)
	}
	if err := ensureEphemeralRemoteSaved(ephem); err != nil {
		t.Fatalf("ensureEphemeralRemoteSaved: %v", err)
	}

	loader, err := config.NewLoader()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := loaded.RemoteHosts()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hosts[ephem.Workspace.HostID]; !ok {
		t.Fatalf("expected ephemeral host %q saved, got %+v", ephem.Workspace.HostID, hosts)
	}

	if code := run([]string{"remote", "remove", "devbox"}); code != 0 {
		t.Fatalf("remote remove exited with %d", code)
	}
	loadedAfter, _ := loader.Load()
	hostsAfter, _ := loadedAfter.RemoteHosts()
	if _, ok := hostsAfter["devbox"]; ok {
		t.Fatalf("expected devbox removed from %s, still present", filepath.Join(home, ".sagittarius", "settings.json"))
	}
}

func TestRemoteSubcommands_GCPIAPAddAndImportComputeINI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	if code := run([]string{
		"remote", "add", "vm-one", "--iap",
		"--project", "example-proj-123",
		"--zone", "us-central1-a",
		"--account", "alice@example.com",
		"--default-root", "/srv/work",
	}); code != 0 {
		t.Fatalf("remote add --iap exited with %d", code)
	}

	iniPath := filepath.Join(t.TempDir(), "compute.ini")
	iniContent := `
[vm-one]
project=other-proj-999
username=alice@example.com
connection=iap

[vm-two]
project=example-proj-456
username=bob@example.com
connection=iap
`
	if err := os.WriteFile(iniPath, []byte(iniContent), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := run([]string{"remote", "import-compute-ini", "--dry-run", iniPath}); code != 0 {
		t.Fatalf("remote import-compute-ini --dry-run exited with %d", code)
	}
	if code := run([]string{"remote", "import-compute-ini", iniPath}); code != 0 {
		t.Fatalf("remote import-compute-ini exited with %d", code)
	}

	loader, err := config.NewLoader()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := loaded.RemoteHosts()
	if err != nil {
		t.Fatal(err)
	}
	// vm-one should NOT have been overwritten without --overwrite.
	if hosts["vm-one"].IAP == nil || hosts["vm-one"].IAP.Project != "example-proj-123" {
		t.Fatalf("vm-one overwritten unexpectedly: %+v", hosts["vm-one"])
	}
	// vm-two imported with empty zone (auto-discover).
	if hosts["vm-two"].IAP == nil || !hosts["vm-two"].IsGCPIAP() || hosts["vm-two"].IAP.Zone != "" || hosts["vm-two"].IAP.Account != "bob@example.com" {
		t.Fatalf("unexpected vm-two profile: %+v", hosts["vm-two"])
	}

	// --overwrite updates vm-one cleanly.
	if code := run([]string{"remote", "import-compute-ini", "--overwrite", iniPath}); code != 0 {
		t.Fatalf("remote import-compute-ini --overwrite exited with %d", code)
	}
	reloaded, _ := loader.Load()
	hostsAfter, _ := reloaded.RemoteHosts()
	if hostsAfter["vm-one"].IAP.Project != "other-proj-999" {
		t.Fatalf("expected --overwrite to update vm-one project, got %+v", hostsAfter["vm-one"].IAP)
	}
}

func TestEnsureEphemeralRemoteSavedIAPAccountIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	alice, err := resolveCLISSHTarget("iap://alice@example.com@example-proj-123/us-central1-a/vm-1:/srv/app", "")
	if err != nil {
		t.Fatalf("resolve alice: %v", err)
	}
	bob, err := resolveCLISSHTarget("iap://bob@example.com@example-proj-123/us-central1-a/vm-1:/srv/app", "")
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	if alice.Workspace.HostID == bob.Workspace.HostID {
		t.Fatalf("alice and bob ad-hoc IAP targets shared HostID %q", alice.Workspace.HostID)
	}
	if err := ensureEphemeralRemoteSaved(alice); err != nil {
		t.Fatalf("save alice: %v", err)
	}
	if err := ensureEphemeralRemoteSaved(bob); err != nil {
		t.Fatalf("save bob: %v", err)
	}

	loader, err := config.NewLoader()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := loaded.RemoteHosts()
	if err != nil {
		t.Fatal(err)
	}
	if hosts[alice.Workspace.HostID].IAP.Account != "alice@example.com" {
		t.Fatalf("alice profile account = %q", hosts[alice.Workspace.HostID].IAP.Account)
	}
	if hosts[bob.Workspace.HostID].IAP.Account != "bob@example.com" {
		t.Fatalf("bob profile account = %q", hosts[bob.Workspace.HostID].IAP.Account)
	}

	// Even if a conflicting profile shares the same HostID under another account,
	// ensureEphemeralRemoteSaved must refuse to reuse it.
	conflict := bob
	conflict.Workspace.HostID = alice.Workspace.HostID
	if err := ensureEphemeralRemoteSaved(conflict); err == nil {
		t.Fatal("expected conflict error when reusing same HostID for different GCP account")
	}
}

func TestRemoteGCPAuthSubcommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	credJSON := `{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok"}`
	credFile := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(credFile, []byte(credJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// Store credentials.
	if code := run([]string{"remote", "gcp-auth", "alice@example.com", "--file", credFile}); code != 0 {
		t.Fatalf("remote gcp-auth --file exited with %d", code)
	}
	got, err := credentials.ResolveGCPAccountCredentials(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatalf("ResolveGCPAccountCredentials: %v", err)
	}
	if got != credJSON {
		t.Fatalf("stored credentials mismatch: got %q", got)
	}

	// Clear credentials.
	if code := run([]string{"remote", "gcp-auth", "alice@example.com", "--clear"}); code != 0 {
		t.Fatalf("remote gcp-auth --clear exited with %d", code)
	}
	after, err := credentials.ResolveGCPAccountCredentials(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatalf("ResolveGCPAccountCredentials after clear: %v", err)
	}
	if after != "" {
		t.Fatalf("expected cleared credentials, still got %q", after)
	}

	// Invalid usages return exit code 2.
	badJSONFile := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badJSONFile, []byte(`not-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"remote", "gcp-auth"},
		{"remote", "gcp-auth", "not-an-email", "--clear"},
		{"remote", "gcp-auth", "alice@example.com"},
		{"remote", "gcp-auth", "alice@example.com", "--file", credFile, "--clear"},
		{"remote", "gcp-auth", "alice@example.com", "--file", badJSONFile},
	} {
		if code := run(args); code != 2 {
			t.Fatalf("run(%v) = %d, want 2", args, code)
		}
	}
}

func TestEnsureCLIBrainRemoteConsentUsesTargetSummary(t *testing.T) {
	target := &remote.ResolvedTarget{
		Workspace: storage.Workspace{HostID: "vm-1", Root: "/srv/app"},
		Profile: config.RemoteHostProfile{
			Transport: config.TransportGCPIAP,
			IAP: &config.GCPIAPConfig{
				Project:  "example-proj-123",
				Zone:     "us-central1-a",
				Instance: "vm-1",
				Account:  "alice@example.com",
			},
			BrainRemote: config.BrainRemoteConfig{Enabled: true},
		},
	}
	err := ensureCLIBrainRemoteConsent(target, false)
	if err == nil {
		t.Fatal("expected ErrBrainConsentRequired")
	}
	if !strings.Contains(err.Error(), "iap://alice@example.com@example-proj-123/us-central1-a/vm-1") {
		t.Fatalf("expected IAP TargetSummary in consent error, got: %v", err)
	}
}

func TestRemoteTestInstallHintIncludesYesFlag(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("POSIX shell stub test")
	}
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	binDir := t.TempDir()
	fakeSSH := filepath.Join(binDir, "ssh")
	script := "#!/bin/sh\nprintf 'OS=linux\\nARCH=x86_64\\nHOME=/home/alice\\n'\n"
	if err := os.WriteFile(fakeSSH, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	localBin := filepath.Join(t.TempDir(), "sagittarius-linux")
	if err := os.WriteFile(localBin, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"remote", "add", "devbox", "alice@buildbox", "--proxy-path", "local:" + localBin}); code != 0 {
		t.Fatalf("remote add exited %d", code)
	}

	stdout := captureStdout(t, func() {
		if code := run([]string{"remote", "test", "devbox"}); code != 0 {
			t.Fatalf("remote test exited %d", code)
		}
	})
	const want = "(run `sagittarius remote provision devbox --yes`)"
	if !strings.Contains(stdout, want) {
		t.Fatalf("remote test output missing %q:\n%s", want, stdout)
	}
}

func TestResolveCLISSHTarget_ExpandsHomeRelativePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	if code := run([]string{"remote", "add", "tilde-home", "alice@box", "--default-root", "~"}); code != 0 {
		t.Fatalf("remote add tilde-home exited %d", code)
	}
	if code := run([]string{"remote", "add", "tilde-repo", "alice@box", "--default-root", "~/src/app"}); code != 0 {
		t.Fatalf("remote add tilde-repo exited %d", code)
	}

	fakeHome := func(_ context.Context, _ config.RemoteHostProfile) (string, error) {
		return "/home/alice", nil
	}

	tests := []struct {
		name     string
		spec     string
		wantHost string
		wantRoot string
		wantErr  bool
	}{
		{name: "profile defaultRoot bare tilde", spec: "tilde-home", wantHost: "tilde-home", wantRoot: "/home/alice"},
		{name: "profile defaultRoot tilde subdir", spec: "tilde-repo", wantHost: "tilde-repo", wantRoot: "/home/alice/src/app"},
		{name: "profile explicit tilde override", spec: "tilde-home:~/work", wantHost: "tilde-home", wantRoot: "/home/alice/work"},
		{name: "ad-hoc ssh tilde subdir", spec: "bob@buildbox:~/repo", wantHost: "bob-buildbox", wantRoot: "/home/alice/repo"},
		{name: "ad-hoc iap tilde subdir", spec: "iap://demo-proj/us-central1-a/vm-1:~/code", wantHost: "demo-proj-vm-1", wantRoot: "/home/alice/code"},
		{name: "tilde parent traversal rejected", spec: "tilde-home:~/../etc", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveCLISSHTargetWithHome(tc.spec, "", fakeHome)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveCLISSHTargetWithHome(%q) = %+v, want error", tc.spec, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveCLISSHTargetWithHome(%q): %v", tc.spec, err)
			}
			if got.Workspace.HostID != tc.wantHost || got.Workspace.Root != tc.wantRoot {
				t.Fatalf("workspace = %+v, want host=%q root=%q", got.Workspace, tc.wantHost, tc.wantRoot)
			}
		})
	}
}

func TestRemoteSubcommands_RouteThroughLiveDaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket daemon CLI routing test")
	}
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	sockDir, err := os.MkdirTemp("", "sag-cli-rem-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "d.sock")
	t.Setenv("SAGITTARIUS_DAEMON_SOCKET", sockPath)

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SocketPath:        sockPath,
		SkipLoginShellEnv: true,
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
		ClientName:    "verify-cli-sync",
		ClientVersion: "dev",
	})
	if err != nil {
		t.Fatalf("DialOrStartDaemon: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	// 1. remote add must immediately appear in the live daemon's RemoteList.
	if code := run([]string{"remote", "add", "livebox", "alice@livebox", "--default-root", "~/work"}); code != 0 {
		t.Fatalf("remote add exited %d", code)
	}
	list1, err := cli.RemoteList(ctx)
	if err != nil {
		t.Fatalf("RemoteList after add: %v", err)
	}
	foundLivebox := false
	for _, h := range list1.Hosts {
		if h.ID == "livebox" && h.SSH == "alice@livebox" && h.DefaultRoot == "~/work" {
			foundLivebox = true
		}
	}
	if !foundLivebox {
		t.Fatalf("live daemon did not see CLI remote add immediately: %+v", list1.Hosts)
	}

	// 2. remote import-compute-ini must immediately appear in the live daemon's RemoteList.
	iniPath := filepath.Join(t.TempDir(), "compute.ini")
	if err := os.WriteFile(iniPath, []byte("[ini-vm]\nproject=demo-proj-123\nusername=alice@example.com\nconnection=iap\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"remote", "import-compute-ini", iniPath}); code != 0 {
		t.Fatalf("remote import-compute-ini exited %d", code)
	}
	list2, err := cli.RemoteList(ctx)
	if err != nil {
		t.Fatalf("RemoteList after import: %v", err)
	}
	foundINI := false
	for _, h := range list2.Hosts {
		if h.ID == "ini-vm" && h.Transport == config.TransportGCPIAP {
			foundINI = true
		}
	}
	if !foundINI {
		t.Fatalf("live daemon did not see CLI import-compute-ini immediately: %+v", list2.Hosts)
	}

	// 3. ensureEphemeralRemoteSavedWithClient must save via RPC and detect conflicts.
	ephem, err := resolveCLISSHTarget("ubuntu@ephem.internal:/srv/repo", "")
	if err != nil {
		t.Fatalf("resolveCLISSHTarget(ephem): %v", err)
	}
	if err := ensureEphemeralRemoteSavedWithClient(ctx, cli, ephem); err != nil {
		t.Fatalf("ensureEphemeralRemoteSavedWithClient: %v", err)
	}
	conflict := ephem
	conflict.Profile.SSH = "other@different.internal"
	if err := ensureEphemeralRemoteSavedWithClient(ctx, cli, conflict); err == nil {
		t.Fatal("expected conflict error from ensureEphemeralRemoteSavedWithClient")
	}

	// 4. remote remove must immediately disappear from the live daemon's RemoteList.
	if code := run([]string{"remote", "remove", "livebox"}); code != 0 {
		t.Fatalf("remote remove exited %d", code)
	}
	list3, err := cli.RemoteList(ctx)
	if err != nil {
		t.Fatalf("RemoteList after remove: %v", err)
	}
	for _, h := range list3.Hosts {
		if h.ID == "livebox" {
			t.Fatalf("live daemon still listed livebox after CLI remote remove: %+v", list3.Hosts)
		}
	}
}
