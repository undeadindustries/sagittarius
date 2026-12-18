package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// remoteBinaryCheck decides, before a CLI/TUI ToolHost connection, whether
// the remote sagittarius binary must be installed or updated. It mirrors the
// daemon's remote gate (internal/daemon/remote_gate.go) for the in-process
// path: "ask" prompts on a TTY, "auto" installs silently when a matching
// build exists, and "never" skips the probe. The seams exist so tests can
// drive every branch without SSH.
type remoteBinaryCheck struct {
	probe     func(context.Context, remote.ProbeOptions) (protocol.RemoteTestResult, error)
	provision func(context.Context, remote.ProvisionOptions) (protocol.RemoteProvisionResult, error)
	in        io.Reader
	out       io.Writer
	isTTY     bool
	// clientVersion is the bare version ldflag used for release lookups.
	clientVersion string
}

// errRemoteBinaryMissing reports that the connection cannot proceed because
// the host has no sagittarius binary and none was installed.
var errRemoteBinaryMissing = errors.New("sagittarius is not installed on the remote host")

// run probes the host and installs, warns, or fails according to policy.
// Probe failures are reported and ignored: the connection attempt that
// follows surfaces the real SSH error with better context.
func (c remoteBinaryCheck) run(ctx context.Context, hostID string, prof config.RemoteHostProfile, localOverride string) error {
	policy := prof.EffectiveProvisioning()
	if policy == config.ProvisioningNever {
		return nil
	}
	res, err := c.probe(ctx, remote.ProbeOptions{
		Profile:       prof,
		ClientVersion: c.clientVersion,
		BatchMode:     !c.isTTY,
	})
	if err != nil || !res.OK {
		target := firstNonBlank(prof.TargetSummary(), hostID)
		c.printf("warning: could not check the sagittarius binary on %s: %s\n", target, firstNonBlank(errText(err), res.Error, "probe failed"))
		return nil
	}
	if !res.NeedsProvision {
		return nil
	}
	target := firstNonBlank(prof.TargetSummary(), hostID)
	missing := res.BinaryStatus == protocol.RemoteBinaryMissing || res.RemoteBinaryPath == ""
	newer := res.BinaryStatus == protocol.RemoteBinaryNewer
	summary := describeRemoteSkew(target, res, missing)

	install := false
	switch {
	case !res.Installable:
		c.printf("%s\n%s\n", summary, notInstallableHint(res.ProvisionSource))
	case newer && policy == config.ProvisioningAuto:
		c.printf("%s\nSkipping automatic downgrade; update Sagittarius on this machine, or run `sagittarius remote provision %s --yes` to downgrade.\n", summary, hostID)
	case policy == config.ProvisioningAuto:
		c.printf("%s\nInstalling from %s...\n", summary, res.ProvisionSource)
		install = true
	case c.isTTY:
		verb := "Update"
		switch {
		case missing:
			verb = "Install"
		case newer:
			verb = "Downgrade"
		case res.BinaryStatus == protocol.RemoteBinaryMismatch:
			verb = "Sync"
		}
		c.printf("%s\n%s from %s to %s/.sagittarius/bin/sagittarius? [y/N]: ", summary, verb, res.ProvisionSource, res.Home)
		install = readYes(c.in)
	default:
		if newer {
			c.printf("%s\nUpdate Sagittarius on this machine, or run `sagittarius remote provision %s --yes` to downgrade.\n", summary, hostID)
		} else {
			c.printf("%s\nRun `sagittarius remote provision %s --yes` to install a matching build.\n", summary, hostID)
		}
	}

	if install {
		pres, pErr := c.provision(ctx, remote.ProvisionOptions{
			Profile:             prof,
			Confirm:             true,
			ClientVersion:       c.clientVersion,
			LocalBinaryOverride: strings.TrimSpace(localOverride),
			BatchMode:           !c.isTTY,
		})
		if pErr != nil {
			return fmt.Errorf("install sagittarius on %s: %w", target, pErr)
		}
		c.printf("Installed %s at %s.\n", pres.Version, pres.InstalledPath)
		return nil
	}
	if missing {
		return fmt.Errorf("%w (%s)", errRemoteBinaryMissing, target)
	}
	c.printf("Continuing with the installed version; remote tools may misbehave if the versions disagree.\n")
	return nil
}

// describeRemoteSkew is the one-line reason shown before any prompt.
func describeRemoteSkew(ssh string, res protocol.RemoteTestResult, missing bool) string {
	switch {
	case missing:
		return fmt.Sprintf("Sagittarius is not installed on %s (%s/%s).", ssh, res.OS, res.Arch)
	case res.BinaryStatus == protocol.RemoteBinaryNewer:
		return fmt.Sprintf("%s runs a newer sagittarius (%s) than this client (%s).", ssh, firstNonBlank(res.RemoteVersion, "unknown"), res.ClientVersion)
	case res.RemoteVersion != "" && res.RemoteVersion == res.ClientVersion:
		return fmt.Sprintf("%s runs a different build of sagittarius %s than this one.", ssh, res.RemoteVersion)
	default:
		return fmt.Sprintf("%s runs sagittarius %s; this client is %s.", ssh, firstNonBlank(res.RemoteVersion, "unknown"), res.ClientVersion)
	}
}

// notInstallableHint explains how to get a matching binary when the probe
// found nothing to install.
func notInstallableHint(source string) string {
	switch {
	case source == "remote-path":
		return "This host uses a binary path you manage (proxyPath); update it yourself or clear proxyPath."
	case strings.HasPrefix(source, "local:"):
		return fmt.Sprintf("The upload source %s does not exist on this machine.", strings.TrimPrefix(source, "local:"))
	default:
		return "No matching build is available: this is a development build with no release archive. Run `make remote-binaries` or pass --proxy-binary <path>."
	}
}

// readYes reads one line and reports whether it is y or yes. A read error
// (EOF, closed stdin) counts as no, the safe answer.
func readYes(in io.Reader) bool {
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// printf writes progress text for the user. These lines are advisory: a
// failed write to the terminal must not abort the remote connection, so the
// write error is intentionally dropped.
func (c remoteBinaryCheck) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(c.out, format, args...)
}
