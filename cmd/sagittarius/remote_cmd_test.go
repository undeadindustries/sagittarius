package main

import (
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
