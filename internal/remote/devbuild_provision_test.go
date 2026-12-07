package remote_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// devClientVersion is a git-describe style version with no release archive.
const devClientVersion = "v0.29.7-5-gabc1234"

// scrubbedPathEnv keeps a developer's installed sagittarius off the fake
// host's PATH so "missing" really means missing.
var scrubbedPathEnv = []string{"PATH=/usr/bin:/bin"}

func writeLocalBuild(t *testing.T, path, ver, marker string) {
	t.Helper()
	script := "#!/bin/sh\nif [ \"${1:-}\" = \"version\" ] || [ \"${1:-}\" = \"--version\" ]; then printf '{\"version\":\"" + ver + "\"}\\n'; exit 0; fi\necho " + marker + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write local build: %v", err)
	}
}

func TestProvisionDevBuildUploadsLocalBuildAndProbeDetectsRebuild(t *testing.T) {
	ctx := context.Background()
	remoteHome := filepath.Join(t.TempDir(), "remote-home")
	if err := os.MkdirAll(remoteHome, 0o755); err != nil {
		t.Fatal(err)
	}
	sshBin := writeBareFakeSSH(t, t.TempDir(), remoteHome)
	localBin := filepath.Join(t.TempDir(), "sagittarius-local")
	writeLocalBuild(t, localBin, devClientVersion, "first")
	resolver := func(string, string) (string, error) { return localBin, nil }
	prof := config.RemoteHostProfile{SSH: "devbox"}
	probeOpts := remote.ProbeOptions{
		Profile:            prof,
		ClientVersion:      devClientVersion,
		SSHBinary:          sshBin,
		ControlDir:         t.TempDir(),
		BaseEnv:            scrubbedPathEnv,
		LocalBuildResolver: resolver,
	}

	before, err := remote.ProbeHost(ctx, probeOpts)
	if err != nil {
		t.Fatalf("ProbeHost before install: %v", err)
	}
	if before.BinaryStatus != protocol.RemoteBinaryMissing || !before.NeedsProvision || !before.Installable ||
		before.ProvisionSource != "local-build:"+localBin {
		t.Fatalf("probe before install = %+v", before)
	}

	res, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:            prof,
		Confirm:            true,
		ClientVersion:      devClientVersion,
		SSHBinary:          sshBin,
		ControlDir:         t.TempDir(),
		BaseEnv:            scrubbedPathEnv,
		LocalBuildResolver: resolver,
	})
	if err != nil {
		t.Fatalf("Provision(dev build): %v", err)
	}
	if !res.OK || res.Method != "upload-local-build" || res.Version != devClientVersion {
		t.Fatalf("Provision result = %+v", res)
	}

	current, err := remote.ProbeHost(ctx, probeOpts)
	if err != nil {
		t.Fatalf("ProbeHost after install: %v", err)
	}
	if current.BinaryStatus != protocol.RemoteBinaryCurrent || current.NeedsProvision || current.RemoteSHA256 == "" {
		t.Fatalf("probe after install = %+v", current)
	}

	// A rebuild with the same version string must read as mismatch (different build).
	writeLocalBuild(t, localBin, devClientVersion, "second-rebuild")
	rebuilt, err := remote.ProbeHost(ctx, probeOpts)
	if err != nil {
		t.Fatalf("ProbeHost after rebuild: %v", err)
	}
	if rebuilt.BinaryStatus != protocol.RemoteBinaryMismatch || !rebuilt.NeedsProvision {
		t.Fatalf("probe after same-version rebuild = %+v, want mismatch", rebuilt)
	}
}

func TestProvisionDevBuildWithoutLocalBuildIsActionable(t *testing.T) {
	ctx := context.Background()
	remoteHome := filepath.Join(t.TempDir(), "remote-home")
	if err := os.MkdirAll(remoteHome, 0o755); err != nil {
		t.Fatal(err)
	}
	sshBin := writeBareFakeSSH(t, t.TempDir(), remoteHome)
	notFound := func(goos, goarch string) (string, error) {
		return "", remote.ErrLocalBuildNotFound
	}
	prof := config.RemoteHostProfile{SSH: "devbox"}

	probe, err := remote.ProbeHost(ctx, remote.ProbeOptions{
		Profile:            prof,
		ClientVersion:      devClientVersion,
		SSHBinary:          sshBin,
		ControlDir:         t.TempDir(),
		BaseEnv:            scrubbedPathEnv,
		LocalBuildResolver: notFound,
	})
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}
	if probe.Installable || probe.ProvisionSource != "local-binary-required" {
		t.Fatalf("probe = %+v, want not installable", probe)
	}

	_, err = remote.Provision(ctx, remote.ProvisionOptions{
		Profile:            prof,
		Confirm:            true,
		ClientVersion:      devClientVersion,
		SSHBinary:          sshBin,
		ControlDir:         t.TempDir(),
		BaseEnv:            scrubbedPathEnv,
		LocalBuildResolver: notFound,
	})
	if !errors.Is(err, remote.ErrLocalBuildNotFound) || !strings.Contains(err.Error(), "make desktop-app") {
		t.Fatalf("Provision err = %v, want actionable ErrLocalBuildNotFound", err)
	}
	if _, statErr := os.Stat(filepath.Join(remoteHome, ".sagittarius", "bin", "sagittarius")); !os.IsNotExist(statErr) {
		t.Fatalf("remote binary exists after failed provision (stat err %v)", statErr)
	}
}
