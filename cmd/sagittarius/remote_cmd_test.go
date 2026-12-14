package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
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
