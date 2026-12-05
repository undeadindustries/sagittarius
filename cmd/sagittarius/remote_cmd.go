package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func runRemoteCommand(args []string) int {
	if len(args) == 0 {
		printRemoteUsage()
		return 2
	}
	switch args[0] {
	case "list", "ls":
		return runRemoteList(args[1:])
	case "add", "save":
		return runRemoteAdd(args[1:])
	case "remove", "rm", "delete":
		return runRemoteRemove(args[1:])
	case "test":
		return runRemoteTest(args[1:])
	case "provision":
		return runRemoteProvision(args[1:])
	case "-h", "--help", "help":
		printRemoteUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "sagittarius remote: unknown subcommand %q\n", args[0])
		printRemoteUsage()
		return 2
	}
}

func printRemoteUsage() {
	fmt.Fprintln(os.Stderr, `Usage:
  sagittarius remote list [--json]
  sagittarius remote add <id> <ssh-dest> [--port N] [--label NAME] [--default-root /abs/path] [--proxy-path PATH] [--provisioning ask|auto|never] [--brain-remote [--yes]]
  sagittarius remote remove <id>
  sagittarius remote test <id-or-ssh> [--json]
  sagittarius remote provision <id-or-ssh> [--yes] [--proxy-binary /local/path]`)
}

func runRemoteList(args []string) int {
	fs := flag.NewFlagSet("sagittarius remote list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	loader, err := config.NewLoader()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote list:", err)
		return 1
	}
	settings, err := loader.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote list:", err)
		return 1
	}
	hosts, err := settings.RemoteHosts()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote list:", err)
		return 1
	}

	ids := make([]string, 0, len(hosts))
	for id := range hosts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	aliases := remote.DiscoverSSHAliases("")

	if *jsonOut {
		items := make([]protocol.RemoteHostItem, 0, len(ids))
		for _, id := range ids {
			prof := hosts[id]
			items = append(items, protocol.RemoteHostItem{
				ID:                   id,
				SSH:                  prof.SSH,
				Port:                 prof.Port,
				Label:                prof.Label,
				DefaultRoot:          prof.DefaultRoot,
				ProxyPath:            prof.ProxyPath,
				Provisioning:         prof.EffectiveProvisioning(),
				BrainRemoteEnabled:   prof.BrainRemote.Enabled,
				BrainRemoteConsented: prof.BrainRemote.HasValidConsent(),
			})
		}
		b, _ := json.MarshalIndent(protocol.RemoteListResult{
			Hosts:      items,
			SSHAliases: aliases,
		}, "", "  ")
		fmt.Println(string(b))
		return 0
	}

	if len(ids) == 0 {
		fmt.Println("No remote host profiles configured.")
	} else {
		fmt.Println("Configured remote hosts:")
		for _, id := range ids {
			prof := hosts[id]
			line := fmt.Sprintf("  %-18s %s", id, prof.SSH)
			if prof.Port > 0 {
				line += fmt.Sprintf(" (port %d)", prof.Port)
			}
			if prof.DefaultRoot != "" {
				line += fmt.Sprintf("  defaultRoot=%s", prof.DefaultRoot)
			}
			if prof.BrainRemote.Enabled {
				line += "  [brain-remote]"
			}
			fmt.Println(line)
		}
	}
	if len(aliases) > 0 {
		fmt.Printf("\nSSH config aliases: %s\n", strings.Join(aliases, ", "))
	}
	return 0
}

func runRemoteAdd(args []string) int {
	fs := flag.NewFlagSet("sagittarius remote add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	port := fs.Int("port", 0, "SSH port override")
	label := fs.String("label", "", "display label")
	defaultRoot := fs.String("default-root", "", "default remote workspace path")
	proxyPath := fs.String("proxy-path", "", "remote binary path or local:<path> override")
	provisioning := fs.String("provisioning", "", "binary provisioning policy: ask|auto|never")
	brainRemote := fs.Bool("brain-remote", false, "enable opt-in brain-remote daemon mode for this host")
	yes := fs.Bool("yes", false, "record explicit per-host consent when --brain-remote is set")
	yesShort := fs.Bool("y", false, "shorthand for --yes")

	// Allow flags either before or after positional <id> <ssh-dest>.
	pos, flagArgs := splitPositionalAndFlags(args, map[string]bool{
		"--port": true, "--label": true, "--default-root": true, "--proxy-path": true, "--provisioning": true,
		"-port": true, "-label": true, "-default-root": true, "-proxy-path": true, "-provisioning": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 2 {
		fmt.Fprintln(os.Stderr, "sagittarius remote add: expected <id> <ssh-dest>")
		return 2
	}
	id := strings.TrimSpace(pos[0])
	sshDest := strings.TrimSpace(pos[1])
	if err := remote.ValidateSSHDestination(sshDest); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
		return 2
	}
	root := strings.TrimSpace(*defaultRoot)
	if root != "" {
		if !strings.HasPrefix(root, "/") {
			fmt.Fprintln(os.Stderr, "sagittarius remote add: --default-root must be an absolute path")
			return 2
		}
		root = remote.CleanRemotePath(root)
	}

	gs, err := config.NewGlobalStore(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
		return 1
	}
	_, _, err = gs.Mutate(0, func(s *config.Settings) error {
		existing, _ := s.RemoteHosts()
		prof := existing[id]
		prof.SSH = sshDest
		prof.Port = *port
		prof.Label = strings.TrimSpace(*label)
		prof.DefaultRoot = root
		prof.ProxyPath = strings.TrimSpace(*proxyPath)
		if strings.TrimSpace(*provisioning) != "" {
			prof.Provisioning = strings.ToLower(strings.TrimSpace(*provisioning))
		}
		if *brainRemote {
			prof.BrainRemote.Enabled = true
			if *yes || *yesShort {
				prof.BrainRemote.ConsentVersion = config.CurrentBrainRemoteConsentVersion
				prof.BrainRemote.ConsentedAt = time.Now().UTC().Format(time.RFC3339)
			}
		}
		return s.SetRemoteHost(id, prof)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
		return 1
	}
	fmt.Printf("Saved remote host %q (%s).\n", id, sshDest)
	return 0
}

func runRemoteRemove(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "sagittarius remote remove: expected <id>")
		return 2
	}
	id := strings.TrimSpace(args[0])
	gs, err := config.NewGlobalStore(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote remove:", err)
		return 1
	}
	_, _, err = gs.Mutate(0, func(s *config.Settings) error {
		return s.RemoveRemoteHost(id)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote remove:", err)
		return 1
	}
	fmt.Printf("Removed remote host %q.\n", id)
	return 0
}

func loadProfileOrAdHoc(target string) (config.RemoteHostProfile, string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return config.RemoteHostProfile{}, "", fmt.Errorf("remote host id or ssh destination is required")
	}
	var settings *config.Settings
	if loader, err := config.NewLoader(); err == nil {
		settings, _ = loader.Load()
	}
	if settings != nil {
		if hosts, err := settings.RemoteHosts(); err == nil {
			if prof, ok := hosts[target]; ok {
				return prof, target, nil
			}
		}
	}
	if err := remote.ValidateSSHDestination(target); err != nil {
		return config.RemoteHostProfile{}, "", err
	}
	return config.RemoteHostProfile{SSH: target}, remote.DeriveHostID(target), nil
}

func runRemoteTest(args []string) int {
	fs := flag.NewFlagSet("sagittarius remote test", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, flagArgs := splitPositionalAndFlags(args, nil)
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "sagittarius remote test: expected <id-or-ssh>")
		return 2
	}
	prof, _, err := loadProfileOrAdHoc(pos[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote test:", err)
		return 2
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	isTTY := term.IsTerminal(int(os.Stdin.Fd()))
	res, probeErr := remote.ProbeHost(ctx, remote.ProbeOptions{
		Profile:       prof,
		ClientVersion: version.Version,
		BatchMode:     !isTTY,
	})
	if *jsonOut {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		if !res.OK {
			return 1
		}
		return 0
	}
	if probeErr != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote test:", probeErr)
		return 1
	}
	fmt.Printf("Host:    %s (%s/%s)\n", prof.SSH, res.OS, res.Arch)
	fmt.Printf("Home:    %s\n", res.Home)
	if res.RemoteBinaryPath == "" {
		fmt.Printf("Binary:  missing (run `sagittarius remote provision %s`)\n", pos[0])
	} else {
		fmt.Printf("Binary:  %s (%s)\n", res.RemoteBinaryPath, res.RemoteVersion)
	}
	return 0
}

func runRemoteProvision(args []string) int {
	fs := flag.NewFlagSet("sagittarius remote provision", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	yes := fs.Bool("yes", false, "confirm binary installation without interactive prompt")
	yesShort := fs.Bool("y", false, "shorthand for --yes")
	proxyBin := fs.String("proxy-binary", "", "local cross-compiled binary to upload")

	pos, flagArgs := splitPositionalAndFlags(args, map[string]bool{
		"--proxy-binary": true, "-proxy-binary": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "sagittarius remote provision: expected <id-or-ssh>")
		return 2
	}
	prof, id, err := loadProfileOrAdHoc(pos[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote provision:", err)
		return 2
	}
	if prof.EffectiveProvisioning() == config.ProvisioningNever {
		fmt.Fprintf(os.Stderr, "sagittarius remote provision: provisioning is disabled (`provisioning: never`) for %q\n", id)
		return 1
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	isTTY := term.IsTerminal(int(os.Stdin.Fd()))

	probe, err := remote.ProbeHost(ctx, remote.ProbeOptions{
		Profile:       prof,
		ClientVersion: version.Version,
		BatchMode:     !isTTY,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote provision:", err)
		return 1
	}

	confirmed := *yes || *yesShort
	if !confirmed {
		if !isTTY {
			fmt.Fprintln(os.Stderr, "sagittarius remote provision: pass --yes to confirm non-interactive provisioning")
			return 2
		}
		src := probe.ProvisionSource
		if strings.TrimSpace(*proxyBin) != "" {
			src = "local:" + strings.TrimSpace(*proxyBin)
		}
		fmt.Fprintf(os.Stderr, "Install sagittarius (%s) on %s (%s/%s) at %s/.sagittarius/bin/sagittarius [source: %s]? [y/N]: ",
			version.String(), prof.SSH, probe.OS, probe.Arch, probe.Home, src)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		confirmed = ans == "y" || ans == "yes"
		if !confirmed {
			fmt.Fprintln(os.Stderr, "Canceled.")
			return 1
		}
	}

	res, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:             prof,
		Confirm:             true,
		ClientVersion:       version.Version,
		LocalBinaryOverride: strings.TrimSpace(*proxyBin),
		BatchMode:           !isTTY,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote provision:", err)
		return 1
	}
	fmt.Printf("Installed %s on %s (%s, via %s).\n", res.Version, prof.SSH, res.InstalledPath, res.Method)
	return 0
}

func resolveCLISSHTarget(spec, proxyBinOverride string) (remote.ResolvedTarget, error) {
	var global *config.Settings
	if loader, err := config.NewLoader(); err == nil {
		global, _ = loader.Load()
	}
	target, err := remote.ParseSSHTarget(spec, global)
	if err != nil {
		return remote.ResolvedTarget{}, err
	}
	if strings.TrimSpace(proxyBinOverride) != "" {
		target.Profile.ProxyPath = "local:" + strings.TrimSpace(proxyBinOverride)
	}
	return target, nil
}

func ensureEphemeralRemoteSaved(target remote.ResolvedTarget) error {
	if !target.Ephemeral {
		return nil
	}
	gs, err := config.NewGlobalStore(nil)
	if err != nil {
		return fmt.Errorf("open global settings for ephemeral remote host: %w", err)
	}
	_, _, err = gs.Mutate(0, func(s *config.Settings) error {
		hosts, rErr := s.RemoteHosts()
		if rErr != nil {
			return rErr
		}
		if existing, exists := hosts[target.Workspace.HostID]; exists {
			if strings.TrimSpace(existing.SSH) != strings.TrimSpace(target.Profile.SSH) {
				return fmt.Errorf("ephemeral host ID %q conflicts with saved remote host pointing to %q (wanted %q); add an explicit profile with `sagittarius remote add`",
					target.Workspace.HostID, existing.SSH, target.Profile.SSH)
			}
			return nil
		}
		return s.SetRemoteHost(target.Workspace.HostID, target.Profile)
	})
	if err != nil {
		return fmt.Errorf("save ephemeral remote host %q: %w", target.Workspace.HostID, err)
	}
	return nil
}

func openRemoteHostLease(ctx context.Context, target remote.ResolvedTarget, proxyBinOverride string, interactive bool) (*remote.Lease, func(), error) {
	isTTY := interactive && term.IsTerminal(int(os.Stdin.Fd()))
	var global *config.Settings
	if loader, err := config.NewLoader(); err == nil {
		global, _ = loader.Load()
	}
	policy := protocol.HostPolicy{
		BoundaryEnforced: config.ProjectBoundaryEnforced(global, nil),
	}
	pool := remote.NewPool(remote.PoolOptions{
		BatchMode:     !isTTY,
		ClientVersion: version.Version,
	})
	req := remote.AcquireRequest{
		HostID:  target.Workspace.HostID,
		Root:    target.Workspace.Root,
		Profile: target.Profile,
		Policy:  policy,
	}
	lease, err := pool.Acquire(ctx, req)
	if err != nil && isTTY && target.Profile.EffectiveProvisioning() == config.ProvisioningAsk {
		probe, pErr := remote.ProbeHost(ctx, remote.ProbeOptions{
			Profile:       target.Profile,
			ClientVersion: version.Version,
			BatchMode:     false,
		})
		if pErr == nil && probe.RemoteBinaryPath == "" {
			fmt.Fprintf(os.Stderr, "Sagittarius is not installed on %s (%s/%s).\nInstall to %s/.sagittarius/bin/sagittarius now? [y/N]: ",
				target.Profile.SSH, probe.OS, probe.Arch, probe.Home)
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			ans := strings.ToLower(strings.TrimSpace(line))
			if ans == "y" || ans == "yes" {
				if _, provErr := remote.Provision(ctx, remote.ProvisionOptions{
					Profile:             target.Profile,
					Confirm:             true,
					ClientVersion:       version.Version,
					LocalBinaryOverride: strings.TrimSpace(proxyBinOverride),
					BatchMode:           false,
				}); provErr == nil {
					lease, err = pool.Acquire(ctx, req)
				} else {
					err = provErr
				}
			}
		}
	}
	if err != nil {
		_ = pool.Close()
		return nil, nil, err
	}
	cleanup := func() {
		lease.Release()
		_ = pool.Close()
	}
	return lease, cleanup, nil
}

func ensureCLIBrainRemoteConsent(target *remote.ResolvedTarget, interactive bool) error {
	if target == nil || !target.Profile.BrainRemote.Enabled {
		return nil
	}
	if target.Profile.BrainRemote.HasValidConsent() {
		return nil
	}
	isTTY := interactive && term.IsTerminal(int(os.Stdin.Fd()))
	if !isTTY {
		return fmt.Errorf(
			"%w for host %q (run `sagittarius remote add %s %s --brain-remote --yes` or accept interactively)",
			remote.ErrBrainConsentRequired,
			target.Workspace.HostID,
			target.Workspace.HostID,
			target.Profile.SSH,
		)
	}
	fmt.Fprintf(
		os.Stderr,
		"Brain-remote mode runs the full Sagittarius daemon on %s (%s) using that host's own credentials, settings, and sessions.\nRecord consent (v%d) for host %q and continue? [y/N]: ",
		target.Workspace.HostID,
		target.Profile.SSH,
		config.CurrentBrainRemoteConsentVersion,
		target.Workspace.HostID,
	)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans != "y" && ans != "yes" {
		return fmt.Errorf("%w: declined by user", remote.ErrBrainConsentRequired)
	}
	target.Profile.BrainRemote.ConsentVersion = config.CurrentBrainRemoteConsentVersion
	target.Profile.BrainRemote.ConsentedAt = time.Now().UTC().Format(time.RFC3339)
	if gs, err := config.NewGlobalStore(nil); err == nil {
		_, _, _ = gs.Mutate(0, func(s *config.Settings) error {
			return s.SetRemoteHost(target.Workspace.HostID, target.Profile)
		})
	}
	return nil
}

func openBrainRemoteSessionHandle(
	ctx context.Context,
	cli *client.Client,
	root string,
	opts runnerOptions,
) (*protocol.SessionHandle, error) {
	modeStr := ""
	if opts.modeOverride != nil {
		modeStr = opts.modeOverride.String()
	}
	yolo := opts.approvalMode == agent.ApprovalYolo
	approvalStr := string(opts.approvalMode)
	readOnly := opts.readOnly != nil && *opts.readOnly

	if ref := strings.TrimSpace(opts.resume); ref != "" {
		return cli.SessionResume(ctx, protocol.SessionResumeParams{
			Root:     root,
			Ref:      ref,
			Mode:     modeStr,
			Model:    opts.modelOverride,
			Approval: approvalStr,
			Yolo:     yolo,
			ReadOnly: readOnly,
		})
	}
	return cli.SessionNew(ctx, protocol.SessionNewParams{
		Root:     root,
		Mode:     modeStr,
		Model:    opts.modelOverride,
		Approval: approvalStr,
		Yolo:     yolo,
		ReadOnly: readOnly,
	})
}

func runBrainRemoteHeadless(prompt string, opts runnerOptions, fmt_ outputFormat) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if err := ensureCLIBrainRemoteConsent(opts.sshTarget, false); err != nil {
		writeStartupError(err)
		return 1
	}

	cli, _, stream, err := remote.DialBrainRemote(ctx, remote.BrainDialOptions{
		HostID:        opts.sshTarget.Workspace.HostID,
		Profile:       opts.sshTarget.Profile,
		ClientName:    "sagittarius-cli-headless",
		ClientVersion: version.Version,
		BatchMode:     true,
	})
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() {
		_ = cli.Close()
		_ = stream.Close()
	}()

	handle, err := openBrainRemoteSessionHandle(ctx, cli, opts.sshTarget.Workspace.Root, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}

	doneCh := make(chan protocol.Event, 1)
	var textOut strings.Builder
	var lastErr string
	unsub := cli.SubscribeSession(handle.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventText:
			if fmt_ == outputFormatText {
				_, _ = os.Stdout.WriteString(ev.Text)
			}
			textOut.WriteString(ev.Text)
		case protocol.EventError:
			lastErr = ev.Text
		case protocol.EventInteractionRequest:
			if ev.Interaction != nil {
				dec := protocol.DecisionDeny
				if opts.approvalMode == agent.ApprovalYolo {
					dec = protocol.DecisionSession
				}
				go func(iid string) {
					_ = cli.RespondInteraction(ctx, protocol.InteractionRespondParams{
						SessionID:     handle.SessionID,
						InteractionID: iid,
						Decision:      dec,
					})
				}(ev.Interaction.InteractionID)
			}
		case protocol.EventTurnDone:
			select {
			case doneCh <- ev:
			default:
			}
		}
		if fmt_ == outputFormatStreamJSON {
			b, _ := json.Marshal(ev)
			fmt.Println(string(b))
		}
	})
	defer unsub()

	if _, err := cli.SessionAttach(ctx, handle.SessionID, 0); err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = cli.SessionDetach(context.Background(), handle.SessionID) }()

	if _, err := cli.Prompt(ctx, handle.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: prompt}}); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}

	select {
	case <-ctx.Done():
		return 130
	case <-cli.Done():
		fmt.Fprintln(os.Stderr, "sagittarius: remote daemon connection closed before turn completed")
		return 1
	case <-doneCh:
	}

	if fmt_ == outputFormatText && !strings.HasSuffix(textOut.String(), "\n") && textOut.Len() > 0 {
		fmt.Println()
	}
	if fmt_ == outputFormatJSON {
		b, _ := json.MarshalIndent(map[string]any{
			"sessionId": handle.SessionID,
			"response":  textOut.String(),
			"error":     lastErr,
		}, "", "  ")
		fmt.Println(string(b))
	}
	if lastErr != "" {
		fmt.Fprintln(os.Stderr, lastErr)
		return 1
	}
	return 0
}

func runBrainRemoteSlash(command string, opts runnerOptions) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if err := ensureCLIBrainRemoteConsent(opts.sshTarget, false); err != nil {
		writeStartupError(err)
		return 1
	}
	cli, _, stream, err := remote.DialBrainRemote(ctx, remote.BrainDialOptions{
		HostID:        opts.sshTarget.Workspace.HostID,
		Profile:       opts.sshTarget.Profile,
		ClientName:    "sagittarius-cli-slash",
		ClientVersion: version.Version,
		BatchMode:     true,
	})
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() {
		_ = cli.Close()
		_ = stream.Close()
	}()

	handle, err := openBrainRemoteSessionHandle(ctx, cli, opts.sshTarget.Workspace.Root, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(command), "/"))
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return 2
	}
	res, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: handle.SessionID,
		Op:        fields[0],
		Args:      strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0])),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	if res.Messages != "" {
		fmt.Println(res.Messages)
	}
	return 0
}

// splitPositionalAndFlags separates positional arguments from flags so Go's
// stdlib flag.FlagSet accepts flags placed after positional arguments.
func splitPositionalAndFlags(args []string, valueFlags map[string]bool) (positional, flags []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && valueFlags[a] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, a)
	}
	return positional, flags
}
