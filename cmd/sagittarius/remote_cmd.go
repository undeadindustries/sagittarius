package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	localDaemonDialTimeout = time.Second
	remoteHomeProbeTimeout = 15 * time.Second
)

// tryDialRunningDaemon connects to an already-running local daemon without
// auto-spawning one so CLI remote subcommands route mutations through the
// daemon's live GlobalStore and transport pools. Returns nil when no daemon is
// listening for the active global home.
func tryDialRunningDaemon(ctx context.Context, clientName string) *client.Client {
	dialCtx, cancel := context.WithTimeout(ctx, localDaemonDialTimeout)
	defer cancel()

	sockPath := strings.TrimSpace(os.Getenv("SAGITTARIUS_DAEMON_SOCKET"))
	if sockPath == "" && strings.TrimSpace(os.Getenv("SAGITTARIUS_HOME")) != "" {
		// When SAGITTARIUS_HOME isolates this process, never fall back to
		// XDG_RUNTIME_DIR, LOCALAPPDATA, or /tmp where a user's unrelated live
		// daemon may be listening.
		homeDir, err := client.ResolveGlobalHomeDir()
		if err != nil || homeDir == "" {
			return nil
		}
		candidate := filepath.Join(homeDir, "run", "daemon.sock")
		if len(candidate) >= client.UnixSocketPathLimit {
			return nil
		}
		sockPath = candidate
	}

	cli, err := client.Dial(dialCtx, sockPath)
	if err != nil {
		return nil
	}
	if _, err := cli.Initialize(dialCtx, protocol.PeerInfo{
		Name:    clientName,
		Version: version.String(),
	}); err != nil {
		_ = cli.Close()
		return nil
	}
	return cli
}

func protocolIAPFromConfig(cfg *config.GCPIAPConfig) *protocol.GCPIAPConfig {
	if cfg == nil {
		return nil
	}
	return &protocol.GCPIAPConfig{
		Project:         cfg.Project,
		Zone:            cfg.Zone,
		Instance:        cfg.Instance,
		Account:         cfg.Account,
		SSHUser:         cfg.SSHUser,
		NIC:             cfg.NIC,
		CredentialsFile: cfg.CredentialsFile,
	}
}

func remoteHostItemTargetSummary(item protocol.RemoteHostItem) string {
	var iapCfg *config.GCPIAPConfig
	if item.IAP != nil {
		iapCfg = &config.GCPIAPConfig{
			Project:         item.IAP.Project,
			Zone:            item.IAP.Zone,
			Instance:        item.IAP.Instance,
			Account:         item.IAP.Account,
			SSHUser:         item.IAP.SSHUser,
			NIC:             item.IAP.NIC,
			CredentialsFile: item.IAP.CredentialsFile,
		}
	}
	return config.RemoteHostProfile{
		Transport: item.Transport,
		SSH:       item.SSH,
		IAP:       iapCfg,
	}.TargetSummary()
}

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
	case "import-compute-ini", "import-ini":
		return runRemoteImportComputeINI(args[1:])
	case "gcp-auth":
		return runRemoteGCPAuth(args[1:])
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
  sagittarius remote add <id> --iap --project ID --instance VM [--zone ZONE] [--account EMAIL] [--ssh-user USER] [--nic NIC] [--credentials-file PATH] [--default-root /abs/path] [--provisioning ask|auto|never]
  sagittarius remote import-compute-ini <path> [--dry-run] [--overwrite]
  sagittarius remote gcp-auth <account> (--file <json> | --clear)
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
			var protocolIAP *protocol.GCPIAPConfig
			if prof.IAP != nil {
				protocolIAP = &protocol.GCPIAPConfig{
					Project:         prof.IAP.Project,
					Zone:            prof.IAP.Zone,
					Instance:        prof.IAP.Instance,
					Account:         prof.IAP.Account,
					SSHUser:         prof.IAP.SSHUser,
					NIC:             prof.IAP.NIC,
					CredentialsFile: prof.IAP.CredentialsFile,
				}
			}
			items = append(items, protocol.RemoteHostItem{
				ID:                   id,
				Transport:            prof.EffectiveTransport(),
				SSH:                  prof.SSH,
				IAP:                  protocolIAP,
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
			line := fmt.Sprintf("  %-18s %s", id, prof.TargetSummary())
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
	iapFlag := fs.Bool("iap", false, "connect natively via Google Cloud IAP TCP forwarding")
	iapProject := fs.String("project", "", "GCP project ID for --iap")
	iapZone := fs.String("zone", "", "GCP zone for --iap (optional; auto-discovered if blank)")
	iapInstance := fs.String("instance", "", "GCE instance name for --iap (defaults to <id>)")
	iapAccount := fs.String("account", "", "Google account email for --iap")
	iapSSHUser := fs.String("ssh-user", "", "POSIX SSH username override when OS Login is disabled")
	iapNIC := fs.String("nic", "", "GCE network interface name (default nic0)")
	iapCredsFile := fs.String("credentials-file", "", "optional service account / credentials JSON path for --iap")

	// Allow flags either before or after positional arguments.
	pos, flagArgs := splitPositionalAndFlags(args, map[string]bool{
		"--port": true, "--label": true, "--default-root": true, "--proxy-path": true, "--provisioning": true,
		"-port": true, "-label": true, "-default-root": true, "-proxy-path": true, "-provisioning": true,
		"--project": true, "--zone": true, "--instance": true, "--account": true, "--ssh-user": true, "--nic": true, "--credentials-file": true,
		"-project": true, "-zone": true, "-instance": true, "-account": true, "-ssh-user": true, "-nic": true, "-credentials-file": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	pos = append(pos, fs.Args()...)

	var id, sshDest string
	var iapCfg *config.GCPIAPConfig
	if *iapFlag {
		if len(pos) != 1 {
			fmt.Fprintln(os.Stderr, "sagittarius remote add --iap: expected <id>")
			return 2
		}
		id = strings.TrimSpace(pos[0])
		inst := strings.TrimSpace(*iapInstance)
		if inst == "" {
			inst = id
		}
		iapCfg = &config.GCPIAPConfig{
			Project:         strings.TrimSpace(*iapProject),
			Zone:            strings.TrimSpace(*iapZone),
			Instance:        inst,
			Account:         strings.TrimSpace(*iapAccount),
			SSHUser:         strings.TrimSpace(*iapSSHUser),
			NIC:             strings.TrimSpace(*iapNIC),
			CredentialsFile: strings.TrimSpace(*iapCredsFile),
		}
		if err := config.ValidateGCPIAPConfig(iapCfg); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
			return 2
		}
	} else {
		if len(pos) != 2 {
			fmt.Fprintln(os.Stderr, "sagittarius remote add: expected <id> <ssh-dest> (or pass --iap --project ... --instance ...)")
			return 2
		}
		id = strings.TrimSpace(pos[0])
		sshDest = strings.TrimSpace(pos[1])
		if err := remote.ValidateSSHDestination(sshDest); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
			return 2
		}
	}

	root, err := config.NormalizeRemoteDefaultRoot(*defaultRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sagittarius remote add: --default-root: %v\n", err)
		return 2
	}

	previewProf := config.RemoteHostProfile{
		Transport: config.TransportSSH,
		SSH:       sshDest,
	}
	if iapCfg != nil {
		previewProf = config.RemoteHostProfile{
			Transport: config.TransportGCPIAP,
			IAP:       iapCfg,
		}
	}
	targetSummary := previewProf.TargetSummary()

	if cli := tryDialRunningDaemon(context.Background(), "sagittarius-remote-add"); cli != nil {
		defer func() { _ = cli.Close() }()
		rpcCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		existed := false
		if list, lErr := cli.RemoteList(rpcCtx); lErr == nil && list != nil {
			for _, h := range list.Hosts {
				if h.ID == id {
					existed = true
					break
				}
			}
		}
		saveParams := protocol.RemoteSaveParams{
			ID:           id,
			Transport:    previewProf.Transport,
			SSH:          sshDest,
			IAP:          protocolIAPFromConfig(iapCfg),
			Port:         *port,
			Label:        strings.TrimSpace(*label),
			DefaultRoot:  root,
			ProxyPath:    strings.TrimSpace(*proxyPath),
			Provisioning: strings.ToLower(strings.TrimSpace(*provisioning)),
		}
		if *brainRemote {
			saveParams.BrainRemoteEnabled = new(true)
			saveParams.GrantBrainConsent = *yes || *yesShort
		}
		if _, err := cli.RemoteSave(rpcCtx, saveParams); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
			return 1
		}
		if existed {
			fmt.Printf("Updated remote host %q (%s).\n", id, targetSummary)
		} else {
			fmt.Printf("Saved remote host %q (%s).\n", id, targetSummary)
		}
		return 0
	}

	gs, err := config.NewGlobalStore(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
		return 1
	}
	existed := false
	_, _, err = gs.Mutate(0, func(s *config.Settings) error {
		existing, _ := s.RemoteHosts()
		prev, ok := existing[id]
		existed = ok
		prof := prev
		if iapCfg != nil {
			prof.Transport = config.TransportGCPIAP
			prof.IAP = iapCfg
			prof.SSH = ""
		} else {
			prof.Transport = config.TransportSSH
			prof.SSH = sshDest
			prof.IAP = nil
		}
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
		targetSummary = prof.TargetSummary()
		return s.SetRemoteHost(id, prof)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote add:", err)
		return 1
	}
	if existed {
		fmt.Printf("Updated remote host %q (%s).\n", id, targetSummary)
	} else {
		fmt.Printf("Saved remote host %q (%s).\n", id, targetSummary)
	}
	return 0
}

func runRemoteImportComputeINI(args []string) int {
	fs := flag.NewFlagSet("sagittarius remote import-compute-ini", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dryRun := fs.Bool("dry-run", false, "parse and print what would be imported without saving")
	overwrite := fs.Bool("overwrite", false, "overwrite existing remote host profiles with matching IDs")
	pos, flagArgs := splitPositionalAndFlags(args, nil)
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "sagittarius remote import-compute-ini: expected <path>")
		return 2
	}
	raw, err := os.ReadFile(pos[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote import-compute-ini:", err)
		return 1
	}
	parsed, err := remote.ParseComputeINI(string(raw))
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote import-compute-ini:", err)
		return 1
	}
	for _, w := range parsed.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	if len(parsed.Entries) == 0 {
		fmt.Fprintln(os.Stderr, "No valid GCP IAP host sections found.")
		return 1
	}
	if *dryRun {
		for _, e := range parsed.Entries {
			fmt.Printf("  %-24s %s\n", e.ID, e.Profile.TargetSummary())
		}
		fmt.Printf("Dry run: %d host(s) ready to import.\n", len(parsed.Entries))
		return 0
	}

	if cli := tryDialRunningDaemon(context.Background(), "sagittarius-remote-import-ini"); cli != nil {
		defer func() { _ = cli.Close() }()
		rpcCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := cli.RemoteImportComputeINI(rpcCtx, protocol.RemoteImportComputeINIParams{
			Content:   string(raw),
			Overwrite: *overwrite,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius remote import-compute-ini:", err)
			return 1
		}
		fmt.Printf("Imported %d GCP IAP host(s)", len(res.Imported))
		if len(res.Skipped) > 0 {
			fmt.Printf(" (%d skipped; pass --overwrite to update existing profiles)", len(res.Skipped))
		}
		fmt.Println(".")
		return 0
	}

	gs, err := config.NewGlobalStore(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote import-compute-ini:", err)
		return 1
	}
	var imported, skipped int
	_, _, err = gs.Mutate(0, func(s *config.Settings) error {
		existing, _ := s.RemoteHosts()
		for _, e := range parsed.Entries {
			if _, exists := existing[e.ID]; exists && !*overwrite {
				skipped++
				continue
			}
			if sErr := s.SetRemoteHost(e.ID, e.Profile); sErr != nil {
				return sErr
			}
			imported++
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote import-compute-ini:", err)
		return 1
	}
	fmt.Printf("Imported %d GCP IAP host(s)", imported)
	if skipped > 0 {
		fmt.Printf(" (%d skipped; pass --overwrite to update existing profiles)", skipped)
	}
	fmt.Println(".")
	return 0
}

const maxGCPAuthFileBytes = 1 << 20 // 1 MiB safety cap for credential JSON files

func runRemoteGCPAuth(args []string) int {
	fs := flag.NewFlagSet("sagittarius remote gcp-auth", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	filePath := fs.String("file", "", "path to Google Cloud credentials JSON (authorized_user or service_account)")
	clearFlag := fs.Bool("clear", false, "remove stored Google Cloud credentials for this account")

	pos, flagArgs := splitPositionalAndFlags(args, map[string]bool{
		"--file": true, "-file": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "sagittarius remote gcp-auth: expected <account> (--file <json> | --clear)")
		return 2
	}
	account := strings.TrimSpace(pos[0])
	if account == "" || strings.ContainsAny(account, " \t\r\n\x00/?#") || !strings.Contains(account, "@") {
		fmt.Fprintf(os.Stderr, "sagittarius remote gcp-auth: invalid account %q (expected Google account email)\n", pos[0])
		return 2
	}
	trimmedFile := strings.TrimSpace(*filePath)
	if (trimmedFile != "") == *clearFlag {
		fmt.Fprintln(os.Stderr, "sagittarius remote gcp-auth: specify exactly one of --file <json> or --clear")
		return 2
	}

	ctx := context.Background()
	if *clearFlag {
		if err := credentials.DeleteGCPAccountCredentials(ctx, account); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius remote gcp-auth:", err)
			return 1
		}
		fmt.Printf("Cleared stored GCP credentials for %s.\n", account)
		return 0
	}

	info, err := os.Stat(trimmedFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote gcp-auth:", err)
		return 1
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxGCPAuthFileBytes {
		fmt.Fprintf(os.Stderr, "sagittarius remote gcp-auth: %q must be a non-empty regular file (<= %d bytes)\n", trimmedFile, maxGCPAuthFileBytes)
		return 2
	}
	raw, err := os.ReadFile(trimmedFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote gcp-auth:", err)
		return 1
	}
	var credMeta struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &credMeta); err != nil || strings.TrimSpace(credMeta.Type) == "" {
		fmt.Fprintf(os.Stderr, "sagittarius remote gcp-auth: %q is not a valid Google Cloud credentials JSON file (missing \"type\")\n", trimmedFile)
		return 2
	}
	if err := credentials.SetGCPAccountCredentials(ctx, account, strings.TrimSpace(string(raw))); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius remote gcp-auth:", err)
		return 1
	}
	fmt.Printf("Stored GCP credentials for %s.\n", account)
	return 0
}

func runRemoteRemove(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "sagittarius remote remove: expected <id>")
		return 2
	}
	id := strings.TrimSpace(args[0])
	if cli := tryDialRunningDaemon(context.Background(), "sagittarius-remote-remove"); cli != nil {
		defer func() { _ = cli.Close() }()
		rpcCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := cli.RemoteRemove(rpcCtx, id); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius remote remove:", err)
			return 1
		}
		fmt.Printf("Removed remote host %q.\n", id)
		return 0
	}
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
	if strings.HasPrefix(target, "iap://") {
		rt, err := remote.ParseSSHTarget(target+":/", nil)
		if err != nil {
			return config.RemoteHostProfile{}, "", err
		}
		return rt.Profile, rt.Workspace.HostID, nil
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
	if probeErr != nil && isSignalCanceled(ctx) {
		return 130
	}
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
	fmt.Printf("Host:    %s (%s/%s)\n", prof.TargetSummary(), res.OS, res.Arch)
	fmt.Printf("Home:    %s\n", res.Home)
	if res.RemoteBinaryPath == "" {
		fmt.Printf("Binary:  missing\n")
	} else {
		fmt.Printf("Binary:  %s (%s)\n", res.RemoteBinaryPath, res.RemoteVersion)
	}
	fmt.Printf("Client:  %s\n", res.ClientVersion)
	fmt.Printf("Status:  %s\n", firstNonBlank(res.BinaryStatus, "unknown"))
	if res.NeedsProvision {
		if res.Installable {
			fmt.Printf("Install: %s (run `sagittarius remote provision %s --yes`)\n", res.ProvisionSource, pos[0])
		} else {
			fmt.Printf("Install: unavailable. %s\n", notInstallableHint(res.ProvisionSource))
		}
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
		if isSignalCanceled(ctx) {
			return 130
		}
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
			version.String(), prof.TargetSummary(), probe.OS, probe.Arch, probe.Home, src)
		confirmed = readYes(os.Stdin)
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
		if isSignalCanceled(ctx) {
			return 130
		}
		fmt.Fprintln(os.Stderr, "sagittarius remote provision:", err)
		return 1
	}
	fmt.Printf("Installed %s on %s (%s, via %s).\n", res.Version, prof.TargetSummary(), res.InstalledPath, res.Method)
	return 0
}

func resolveRemoteHomeDir(ctx context.Context, prof config.RemoteHostProfile) (string, error) {
	controlMaster := true
	if prof.ControlMaster != nil {
		controlMaster = *prof.ControlMaster
	}
	stdout, stderr, err := remote.ExecSSH(ctx, remote.SSHDialOptions{
		Destination:   prof.SSH,
		IAP:           prof.IAP,
		Port:          prof.Port,
		RemoteCommand: `sh -c 'printf "%s\n" "${HOME:-}"'`,
		BatchMode:     !term.IsTerminal(int(os.Stdin.Fd())),
		ControlMaster: controlMaster,
	}, nil)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail != "" {
			return "", fmt.Errorf("resolve remote home for %s: %w (%s)", prof.TargetSummary(), err, detail)
		}
		return "", fmt.Errorf("resolve remote home for %s: %w", prof.TargetSummary(), err)
	}
	home := strings.TrimSpace(stdout)
	if home == "" || !strings.HasPrefix(home, "/") {
		return "", fmt.Errorf("resolve remote home for %s: unexpected remote HOME %q", prof.TargetSummary(), home)
	}
	return remote.CleanRemotePath(home), nil
}

func isHomeRelativeRemotePath(p string) bool {
	trimmed := strings.TrimSpace(p)
	return trimmed == "~" || strings.HasPrefix(trimmed, "~/")
}

func expandRemoteTildePath(
	rawPath string,
	prof config.RemoteHostProfile,
	homeFn func(context.Context, config.RemoteHostProfile) (string, error),
) (string, error) {
	norm, err := config.NormalizeRemoteDefaultRoot(rawPath)
	if err != nil {
		return "", err
	}
	if !isHomeRelativeRemotePath(norm) {
		return norm, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteHomeProbeTimeout)
	defer cancel()
	home, err := homeFn(ctx, prof)
	if err != nil {
		return "", err
	}
	if norm == "~" {
		return remote.CleanRemotePath(home), nil
	}
	after := strings.TrimPrefix(norm, "~/")
	return remote.CleanRemotePath(strings.TrimRight(home, "/") + "/" + after), nil
}

func resolveCLISSHTarget(spec, proxyBinOverride string) (remote.ResolvedTarget, error) {
	return resolveCLISSHTargetWithHome(spec, proxyBinOverride, resolveRemoteHomeDir)
}

func splitRemoteTargetSpec(raw string) (hostPart, pathPart string, hasColon bool) {
	searchFrom := 0
	if closeBracket := strings.LastIndexByte(raw, ']'); closeBracket >= 0 {
		searchFrom = closeBracket + 1
	}
	idx := strings.IndexByte(raw[searchFrom:], ':')
	if idx < 0 {
		return strings.TrimSpace(raw), "", false
	}
	splitAt := searchFrom + idx
	return strings.TrimSpace(raw[:splitAt]), strings.TrimSpace(raw[splitAt+1:]), true
}

func resolveCLISSHTargetWithHome(
	spec, proxyBinOverride string,
	homeFn func(context.Context, config.RemoteHostProfile) (string, error),
) (remote.ResolvedTarget, error) {
	var global *config.Settings
	if loader, err := config.NewLoader(); err == nil {
		global, _ = loader.Load()
	}

	raw := strings.TrimSpace(spec)
	var target remote.ResolvedTarget
	var err error

	switch {
	case strings.HasPrefix(raw, "iap://"):
		body := strings.TrimPrefix(raw, "iap://")
		targetPart, pathPart, hasColon := strings.Cut(body, ":")
		pathPart = strings.TrimSpace(pathPart)
		if hasColon && isHomeRelativeRemotePath(pathPart) {
			target, err = remote.ParseSSHTarget("iap://"+strings.TrimSpace(targetPart)+":/", global)
			if err != nil {
				return remote.ResolvedTarget{}, err
			}
			expanded, expErr := expandRemoteTildePath(pathPart, target.Profile, homeFn)
			if expErr != nil {
				return remote.ResolvedTarget{}, expErr
			}
			ws, wsErr := storage.NewRemoteWorkspace(target.Workspace.HostID, expanded)
			if wsErr != nil {
				return remote.ResolvedTarget{}, wsErr
			}
			target.Workspace = ws
		} else {
			target, err = remote.ParseSSHTarget(raw, global)
			if err != nil {
				return remote.ResolvedTarget{}, err
			}
		}
	default:
		hostPart, pathPart, hasColon := splitRemoteTargetSpec(raw)

		var configured map[string]config.RemoteHostProfile
		if global != nil {
			configured, _ = global.RemoteHosts()
		}
		if prof, ok := configured[hostPart]; ok {
			root := pathPart
			if !hasColon || root == "" {
				root = strings.TrimSpace(prof.DefaultRoot)
			}
			if isHomeRelativeRemotePath(root) {
				expanded, expErr := expandRemoteTildePath(root, prof, homeFn)
				if expErr != nil {
					return remote.ResolvedTarget{}, expErr
				}
				ws, wsErr := storage.NewRemoteWorkspace(hostPart, expanded)
				if wsErr != nil {
					return remote.ResolvedTarget{}, wsErr
				}
				target = remote.ResolvedTarget{
					Workspace: ws,
					Profile:   prof,
				}
			} else {
				target, err = remote.ParseSSHTarget(raw, global)
				if err != nil {
					return remote.ResolvedTarget{}, err
				}
			}
		} else if hasColon && isHomeRelativeRemotePath(pathPart) {
			target, err = remote.ParseSSHTarget(hostPart+":/", global)
			if err != nil {
				return remote.ResolvedTarget{}, err
			}
			expanded, expErr := expandRemoteTildePath(pathPart, target.Profile, homeFn)
			if expErr != nil {
				return remote.ResolvedTarget{}, expErr
			}
			ws, wsErr := storage.NewRemoteWorkspace(target.Workspace.HostID, expanded)
			if wsErr != nil {
				return remote.ResolvedTarget{}, wsErr
			}
			target.Workspace = ws
		} else {
			target, err = remote.ParseSSHTarget(raw, global)
			if err != nil {
				return remote.ResolvedTarget{}, err
			}
		}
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
	if cli := tryDialRunningDaemon(context.Background(), "sagittarius-cli-remote-save"); cli != nil {
		defer func() { _ = cli.Close() }()
		rpcCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return ensureEphemeralRemoteSavedWithClient(rpcCtx, cli, target)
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
			if existing.TargetSummary() != target.Profile.TargetSummary() {
				return fmt.Errorf("ephemeral host ID %q conflicts with saved remote host pointing to %q (wanted %q); add an explicit profile with `sagittarius remote add`",
					target.Workspace.HostID, existing.TargetSummary(), target.Profile.TargetSummary())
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

func ensureEphemeralRemoteSavedWithClient(ctx context.Context, cli *client.Client, target remote.ResolvedTarget) error {
	if !target.Ephemeral {
		return nil
	}
	if cli == nil {
		return ensureEphemeralRemoteSaved(target)
	}
	list, err := cli.RemoteList(ctx)
	if err != nil {
		return fmt.Errorf("list remote hosts for ephemeral target %q: %w", target.Workspace.HostID, err)
	}
	for _, h := range list.Hosts {
		if h.ID == target.Workspace.HostID {
			existingSummary := remoteHostItemTargetSummary(h)
			if existingSummary != target.Profile.TargetSummary() {
				return fmt.Errorf("ephemeral host ID %q conflicts with saved remote host pointing to %q (wanted %q); add an explicit profile with `sagittarius remote add`",
					target.Workspace.HostID, existingSummary, target.Profile.TargetSummary())
			}
			return nil
		}
	}
	_, err = cli.RemoteSave(ctx, protocol.RemoteSaveParams{
		ID:           target.Workspace.HostID,
		Transport:    target.Profile.EffectiveTransport(),
		SSH:          target.Profile.SSH,
		IAP:          protocolIAPFromConfig(target.Profile.IAP),
		Port:         target.Profile.Port,
		Label:        target.Profile.Label,
		DefaultRoot:  target.Profile.DefaultRoot,
		ProxyPath:    target.Profile.ProxyPath,
		Provisioning: target.Profile.Provisioning,
		CreateOnly:   true,
	})
	if err != nil {
		return fmt.Errorf("save ephemeral remote host %q: %w", target.Workspace.HostID, err)
	}
	return nil
}

func runCLIRemoteBinaryCheck(ctx context.Context, target remote.ResolvedTarget, proxyBinOverride string, interactive bool) error {
	isTTY := interactive && term.IsTerminal(int(os.Stdin.Fd()))
	check := remoteBinaryCheck{
		probe:         remote.ProbeHost,
		provision:     remote.Provision,
		in:            os.Stdin,
		out:           os.Stderr,
		isTTY:         isTTY,
		clientVersion: version.Version,
	}
	return check.run(ctx, target.Workspace.HostID, target.Profile, proxyBinOverride)
}

func openRemoteHostLease(ctx context.Context, target remote.ResolvedTarget, proxyBinOverride string, interactive bool) (*remote.Lease, func(), error) {
	isTTY := interactive && term.IsTerminal(int(os.Stdin.Fd()))
	var global *config.Settings
	if loader, err := config.NewLoader(); err == nil {
		global, _ = loader.Load()
	}
	wsKey := target.Workspace.Key()
	policy := protocol.HostPolicy{
		BoundaryEnforced: config.ProjectBoundaryEnforced(global, nil),
		ProjectDirName:   config.ResolveProjectDirName(global, wsKey),
	}
	pool := remote.NewPool(remote.PoolOptions{
		BatchMode:     !isTTY,
		ClientVersion: version.Version,
	})
	req := remote.AcquireRequest{
		HostID:    target.Workspace.HostID,
		Root:      target.Workspace.Root,
		RunAsUser: config.ResolveRunAsUser(global, wsKey),
		Profile:   target.Profile,
		Policy:    policy,
	}
	if err := runCLIRemoteBinaryCheck(ctx, target, proxyBinOverride, interactive); err != nil {
		// Close only tears down an unused pool here; its error adds nothing
		// to the binary-check failure being returned.
		_ = pool.Close()
		return nil, nil, err
	}
	lease, err := pool.Acquire(ctx, req)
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
	return ensureCLIBrainRemoteConsentWithClient(context.Background(), nil, target, interactive)
}

func ensureCLIBrainRemoteConsentWithClient(ctx context.Context, cli *client.Client, target *remote.ResolvedTarget, interactive bool) error {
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
			target.Profile.TargetSummary(),
		)
	}
	fmt.Fprintf(
		os.Stderr,
		"Brain-remote mode runs the full Sagittarius daemon on %s (%s) using that host's own credentials, settings, and sessions.\nRecord consent (v%d) for host %q and continue? [y/N]: ",
		target.Workspace.HostID,
		target.Profile.TargetSummary(),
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

	saveParams := protocol.RemoteSaveParams{
		ID:                 target.Workspace.HostID,
		Transport:          target.Profile.EffectiveTransport(),
		SSH:                target.Profile.SSH,
		IAP:                protocolIAPFromConfig(target.Profile.IAP),
		Port:               target.Profile.Port,
		Label:              target.Profile.Label,
		DefaultRoot:        target.Profile.DefaultRoot,
		ProxyPath:          target.Profile.ProxyPath,
		Provisioning:       target.Profile.Provisioning,
		BrainRemoteEnabled: new(true),
		GrantBrainConsent:  true,
	}
	if cli != nil {
		if _, err := cli.RemoteSave(ctx, saveParams); err != nil {
			return fmt.Errorf("persist brain-remote consent for %q: %w", target.Workspace.HostID, err)
		}
		return nil
	}
	if liveCli := tryDialRunningDaemon(ctx, "sagittarius-cli-brain-consent"); liveCli != nil {
		defer func() { _ = liveCli.Close() }()
		rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := liveCli.RemoteSave(rpcCtx, saveParams); err == nil {
			return nil
		}
	}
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
	if err := runCLIRemoteBinaryCheck(ctx, *opts.sshTarget, opts.proxyBinary, false); err != nil {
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
	if err := runCLIRemoteBinaryCheck(ctx, *opts.sshTarget, opts.proxyBinary, false); err != nil {
		if isSignalCanceled(ctx) {
			return 130
		}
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
		if isSignalCanceled(ctx) {
			return 130
		}
		writeStartupError(err)
		return 1
	}
	defer func() {
		_ = cli.Close()
		_ = stream.Close()
	}()

	handle, err := openBrainRemoteSessionHandle(ctx, cli, opts.sshTarget.Workspace.Root, opts)
	if err != nil {
		if isSignalCanceled(ctx) {
			return 130
		}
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
		if isSignalCanceled(ctx) {
			return 130
		}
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
