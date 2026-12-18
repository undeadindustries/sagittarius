package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestRemoteBinaryCheck(t *testing.T) {
	missing := protocol.RemoteTestResult{
		OK: true, OS: "linux", Arch: "amd64", Home: "/home/dev", ClientVersion: "v1.2.3",
		NeedsProvision: true, BinaryStatus: protocol.RemoteBinaryMissing,
		Installable: true, ProvisionSource: "github-release",
	}
	outdated := missing
	outdated.BinaryStatus = protocol.RemoteBinaryOutdated
	outdated.RemoteBinaryPath = "/home/dev/.sagittarius/bin/sagittarius"
	outdated.RemoteVersion = "v1.2.2"
	newer := outdated
	newer.BinaryStatus = protocol.RemoteBinaryNewer
	newer.RemoteVersion = "v1.3.0"
	mismatch := outdated
	mismatch.BinaryStatus = protocol.RemoteBinaryMismatch
	mismatch.RemoteVersion = "v1.2.3"
	current := protocol.RemoteTestResult{OK: true, ClientVersion: "v1.2.3", BinaryStatus: protocol.RemoteBinaryCurrent}
	notInstallable := missing
	notInstallable.Installable = false
	notInstallable.ProvisionSource = "local-binary-required"

	tests := []struct {
		name          string
		policy        string
		tty           bool
		stdin         string
		probe         protocol.RemoteTestResult
		probeErr      error
		provisionErr  error
		wantProbe     bool
		wantProvision bool
		wantErr       error
		wantOut       string
	}{
		{name: "never skips probe", policy: config.ProvisioningNever, probe: missing},
		{name: "current passes", probe: current, wantProbe: true},
		{name: "probe error warns and continues", probe: protocol.RemoteTestResult{}, probeErr: errors.New("ssh down"), wantProbe: true, wantOut: "ssh down"},
		{name: "ask tty yes installs", tty: true, stdin: "y\n", probe: missing, wantProbe: true, wantProvision: true, wantOut: "Install from github-release"},
		{name: "ask tty no on missing fails", tty: true, stdin: "n\n", probe: missing, wantProbe: true, wantErr: errRemoteBinaryMissing},
		{name: "ask tty no on outdated continues", tty: true, stdin: "\n", probe: outdated, wantProbe: true, wantOut: "Continuing with the installed version"},
		{name: "ask tty eof is no", tty: true, stdin: "", probe: outdated, wantProbe: true, wantOut: "Update from"},
		{name: "auto installs without prompt", policy: config.ProvisioningAuto, probe: outdated, wantProbe: true, wantProvision: true},
		{name: "auto skips downgrade on newer remote", policy: config.ProvisioningAuto, probe: newer, wantProbe: true, wantProvision: false, wantOut: "Skipping automatic downgrade"},
		{name: "ask tty prompts Downgrade on newer remote", tty: true, stdin: "\n", probe: newer, wantProbe: true, wantProvision: false, wantOut: "Downgrade from"},
		{name: "ask tty prompts Sync on mismatch remote", tty: true, stdin: "\n", probe: mismatch, wantProbe: true, wantProvision: false, wantOut: "Sync from"},
		{name: "non tty missing fails with hint", probe: missing, wantProbe: true, wantErr: errRemoteBinaryMissing, wantOut: "remote provision devbox --yes"},
		{name: "non tty outdated warns", probe: outdated, wantProbe: true, wantOut: "runs sagittarius v1.2.2"},
		{name: "not installable missing fails with make hint", policy: config.ProvisioningAuto, probe: notInstallable, wantProbe: true, wantErr: errRemoteBinaryMissing, wantOut: "make remote-binaries"},
		{name: "provision failure is returned", policy: config.ProvisioningAuto, probe: missing, provisionErr: errors.New("upload failed"), wantProbe: true, wantProvision: true, wantOut: "Installing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var probed, provisioned bool
			var out bytes.Buffer
			check := remoteBinaryCheck{
				probe: func(context.Context, remote.ProbeOptions) (protocol.RemoteTestResult, error) {
					probed = true
					return tc.probe, tc.probeErr
				},
				provision: func(_ context.Context, o remote.ProvisionOptions) (protocol.RemoteProvisionResult, error) {
					provisioned = true
					if !o.Confirm {
						t.Error("provision called without Confirm")
					}
					return protocol.RemoteProvisionResult{OK: true, Version: "v1.2.3", InstalledPath: "/x"}, tc.provisionErr
				},
				in:            strings.NewReader(tc.stdin),
				out:           &out,
				isTTY:         tc.tty,
				clientVersion: "v1.2.3",
			}
			prof := config.RemoteHostProfile{SSH: "dev@devbox", Provisioning: tc.policy}
			err := check.run(context.Background(), "devbox", prof, "")

			if probed != tc.wantProbe {
				t.Errorf("probed = %v, want %v", probed, tc.wantProbe)
			}
			if provisioned != tc.wantProvision {
				t.Errorf("provisioned = %v, want %v", provisioned, tc.wantProvision)
			}
			switch {
			case tc.provisionErr != nil:
				if !errors.Is(err, tc.provisionErr) {
					t.Errorf("err = %v, want wrapping %v", err, tc.provisionErr)
				}
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("err = %v, want %v", err, tc.wantErr)
				}
			case err != nil:
				t.Errorf("unexpected err: %v", err)
			}
			if tc.wantOut != "" && !strings.Contains(out.String(), tc.wantOut) {
				t.Errorf("output %q does not contain %q", out.String(), tc.wantOut)
			}
		})
	}
}

func TestRemoteBinaryCheck_IAPTargetSummaryFormatting(t *testing.T) {
	iapProf := config.RemoteHostProfile{
		Transport: config.TransportGCPIAP,
		IAP: &config.GCPIAPConfig{
			Project:  "demo-proj",
			Zone:     "us-central1-b",
			Instance: "vm-01",
			Account:  "alice@example.com",
		},
		Provisioning: config.ProvisioningAsk,
	}
	wantTarget := "iap://alice@example.com@demo-proj/us-central1-b/vm-01"

	t.Run("probe error uses IAP TargetSummary", func(t *testing.T) {
		var out bytes.Buffer
		check := remoteBinaryCheck{
			probe: func(context.Context, remote.ProbeOptions) (protocol.RemoteTestResult, error) {
				return protocol.RemoteTestResult{}, errors.New("tunnel down")
			},
			in:            strings.NewReader(""),
			out:           &out,
			clientVersion: "v1.0.0",
		}
		if err := check.run(context.Background(), "vm-01", iapProf, ""); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !strings.Contains(out.String(), wantTarget) {
			t.Fatalf("probe warning %q missing IAP TargetSummary %q", out.String(), wantTarget)
		}
	})

	t.Run("missing binary error and skew summary use IAP TargetSummary", func(t *testing.T) {
		var out bytes.Buffer
		check := remoteBinaryCheck{
			probe: func(context.Context, remote.ProbeOptions) (protocol.RemoteTestResult, error) {
				return protocol.RemoteTestResult{
					OK: true, OS: "linux", Arch: "amd64", ClientVersion: "v1.0.0",
					NeedsProvision: true, BinaryStatus: protocol.RemoteBinaryMissing,
					Installable: true, ProvisionSource: "github-release",
				}, nil
			},
			in:            strings.NewReader(""),
			out:           &out,
			clientVersion: "v1.0.0",
		}
		err := check.run(context.Background(), "vm-01", iapProf, "")
		if !errors.Is(err, errRemoteBinaryMissing) || !strings.Contains(err.Error(), wantTarget) {
			t.Fatalf("missing binary err = %v, want wrapping errRemoteBinaryMissing with %q", err, wantTarget)
		}
		if !strings.Contains(out.String(), wantTarget) {
			t.Fatalf("skew summary %q missing IAP TargetSummary %q", out.String(), wantTarget)
		}
	})

	t.Run("install failure uses IAP TargetSummary", func(t *testing.T) {
		var out bytes.Buffer
		autoProf := iapProf
		autoProf.Provisioning = config.ProvisioningAuto
		check := remoteBinaryCheck{
			probe: func(context.Context, remote.ProbeOptions) (protocol.RemoteTestResult, error) {
				return protocol.RemoteTestResult{
					OK: true, OS: "linux", Arch: "amd64", ClientVersion: "v1.0.0",
					NeedsProvision: true, BinaryStatus: protocol.RemoteBinaryMissing,
					Installable: true, ProvisionSource: "github-release",
				}, nil
			},
			provision: func(context.Context, remote.ProvisionOptions) (protocol.RemoteProvisionResult, error) {
				return protocol.RemoteProvisionResult{}, errors.New("upload boom")
			},
			in:            strings.NewReader(""),
			out:           &out,
			clientVersion: "v1.0.0",
		}
		err := check.run(context.Background(), "vm-01", autoProf, "")
		if err == nil || !strings.Contains(err.Error(), wantTarget) {
			t.Fatalf("provision failure err = %v, want containing %q", err, wantTarget)
		}
	})

	t.Run("falls back to hostID when TargetSummary is empty", func(t *testing.T) {
		var out bytes.Buffer
		check := remoteBinaryCheck{
			probe: func(context.Context, remote.ProbeOptions) (protocol.RemoteTestResult, error) {
				return protocol.RemoteTestResult{}, errors.New("boom")
			},
			in:            strings.NewReader(""),
			out:           &out,
			clientVersion: "v1.0.0",
		}
		_ = check.run(context.Background(), "fallback-host", config.RemoteHostProfile{}, "")
		if !strings.Contains(out.String(), "fallback-host") {
			t.Fatalf("output %q missing hostID fallback", out.String())
		}
	})
}
