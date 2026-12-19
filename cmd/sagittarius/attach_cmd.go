package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/undeadindustries/sagittarius/internal/agent"
	tuiclient "github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/bubbletea"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func runBrainRemoteInteractive(screenReader, debug bool, opts runnerOptions) int {
	closeLog := configureInteractiveLogging(debug)
	defer func() { _ = closeLog() }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if err := ensureCLIBrainRemoteConsent(opts.sshTarget, true); err != nil {
		writeStartupError(err)
		return 1
	}
	if err := runCLIRemoteBinaryCheck(ctx, *opts.sshTarget, opts.proxyBinary, true); err != nil {
		writeStartupError(err)
		return 1
	}

	cli, _, stream, err := remote.DialBrainRemote(ctx, remote.BrainDialOptions{
		HostID:        opts.sshTarget.Workspace.HostID,
		Profile:       opts.sshTarget.Profile,
		ClientName:    "sagittarius-tui-brain-remote",
		ClientVersion: version.String(),
		BatchMode:     false,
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
	handle.HostID = opts.sshTarget.Workspace.HostID
	handle.Status.HostID = opts.sshTarget.Workspace.HostID
	handle.Status.BrainRemote = true

	return runAttachedTUIWithHandle(ctx, cli, handle, screenReader, opts)
}

func runAttachCommand(args []string) int {
	fs := flag.NewFlagSet("sagittarius attach", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	tlsAddr := fs.String("tls", "", "connect to a remote daemon TCP+mTLS listener (host:port)")
	identity := fs.String("identity", "", "client TLS identity name under ~/.sagittarius/client-tls/<name>")
	serverName := fs.String("server-name", "", "override TLS SNI server name (default: host from --tls)")
	rootFlag := fs.String("root", "", "workspace root path on the target daemon")
	sessionRef := fs.String("session", session.ResumeLatest, "session id, 'latest', or 'new'")
	promptFlag := fs.String("prompt", "", "send one non-interactive prompt over the attached daemon session and exit")
	promptShort := fs.String("p", "", "shorthand for --prompt")
	modelFlag := fs.String("model", "", "override model")
	modelShort := fs.String("m", "", "shorthand for --model")
	modeFlag := fs.String("mode", "", "interaction mode: agent|plan|ask|debug")
	approvalFlag := fs.String("approval-mode", "", "tool approval policy: default|autoEdit|yolo")
	yoloFlag := fs.Bool("yolo", false, "auto-approve all tools (requires approve capability over TCP)")
	yoloShort := fs.Bool("y", false, "shorthand for --yolo")
	readOnlyFlag := fs.Bool("read-only", false, "force read-only posture")
	screenReader := fs.Bool("screen-reader", false, "plain terminal mode for screen readers")
	debugFlag := fs.Bool("debug", false, "enable debug logging")
	debugShort := fs.Bool("d", false, "shorthand for --debug")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	addr := strings.TrimSpace(*tlsAddr)
	idName := strings.TrimSpace(*identity)
	if addr != "" && idName == "" {
		fmt.Fprintln(os.Stderr, "sagittarius attach: --identity is required when --tls is set")
		return 2
	}
	if idName != "" && addr == "" {
		fmt.Fprintln(os.Stderr, "sagittarius attach: --identity requires --tls")
		return 2
	}

	query := strings.TrimSpace(*promptFlag)
	if query == "" {
		query = strings.TrimSpace(*promptShort)
	}
	modelOverride := strings.TrimSpace(*modelFlag)
	if modelOverride == "" {
		modelOverride = strings.TrimSpace(*modelShort)
	}

	var modeOverride *modes.Mode
	if raw := strings.TrimSpace(*modeFlag); raw != "" {
		parsed, err := modes.ParseMode(raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius attach:", err)
			return 2
		}
		modeOverride = &parsed
	}

	approvalMode := agent.ApprovalDefault
	if *yoloFlag || *yoloShort {
		approvalMode = agent.ApprovalYolo
	} else if raw := strings.TrimSpace(*approvalFlag); raw != "" {
		parsed, err := agent.ParseApprovalMode(raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius attach:", err)
			return 2
		}
		approvalMode = parsed
	}

	root := strings.TrimSpace(*rootFlag)
	var cwdErr error
	if root == "" && addr == "" {
		root, cwdErr = os.Getwd()
	}

	opts := runnerOptions{
		root:          root,
		rootErr:       cwdErr,
		tlsAddr:       addr,
		tlsIdentity:   idName,
		tlsServerName: strings.TrimSpace(*serverName),
		modelOverride: modelOverride,
		approvalMode:  approvalMode,
		modeOverride:  modeOverride,
		readOnly:      readOnlyFlag,
		interactive:   query == "",
	}

	if query != "" {
		if addr == "" {
			fmt.Fprintln(os.Stderr, "sagittarius attach: -p/--prompt requires --tls (use 'sagittarius -p' for local headless runs)")
			return 2
		}
		return runAttachTLSHeadlessCommand(*sessionRef, query, *debugFlag || *debugShort, opts)
	}

	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		fmt.Fprintln(os.Stderr, "sagittarius attach: interactive attach requires a terminal (pass -p for a headless one-shot prompt)")
		return 1
	}
	return runAttach(*sessionRef, *screenReader, *debugFlag || *debugShort, opts)
}

func dialTLSClient(ctx context.Context, opts runnerOptions) (*client.Client, *protocol.InitializeResult, error) {
	if err := tlsca.ValidateName(opts.tlsIdentity); err != nil {
		return nil, nil, fmt.Errorf("invalid --identity %q: %w", opts.tlsIdentity, err)
	}
	home, err := storage.EnsureGlobalHome()
	if err != nil {
		return nil, nil, err
	}
	idDir := client.DefaultClientTLSDir(home, opts.tlsIdentity)
	id, err := client.LoadIdentity(idDir)
	if err != nil {
		return nil, nil, fmt.Errorf("load TLS identity %q (%s): %w", opts.tlsIdentity, idDir, err)
	}
	id.ServerName = opts.tlsServerName
	return client.DialTLS(ctx, opts.tlsAddr, id, protocol.PeerInfo{
		Name:    "sagittarius-tui-attach-tls",
		Version: version.String(),
	})
}

func resolveTLSAttachRoot(ctx context.Context, cli *client.Client, explicitRoot string) (string, error) {
	if r := strings.TrimSpace(explicitRoot); r != "" {
		return r, nil
	}
	res, err := cli.ProjectList(ctx)
	if err != nil {
		return "", fmt.Errorf("list remote daemon projects: %w", err)
	}
	if len(res.Projects) == 1 {
		return res.Projects[0].Root, nil
	}
	if len(res.Projects) == 0 {
		return "", fmt.Errorf("remote daemon has no registered projects; pass --root <remote-path>")
	}
	roots := make([]string, 0, len(res.Projects))
	for _, p := range res.Projects {
		roots = append(roots, p.Root)
	}
	return "", fmt.Errorf("remote daemon has multiple projects (%s); pass --root <remote-path>", strings.Join(roots, ", "))
}

func openAttachSessionHandle(ctx context.Context, cli *client.Client, attachRef, attachRoot, attachHostID string, opts runnerOptions) (*protocol.SessionHandle, error) {
	modeStr := ""
	if opts.modeOverride != nil {
		modeStr = opts.modeOverride.String()
	}
	yolo := opts.approvalMode == agent.ApprovalYolo
	approvalStr := string(opts.approvalMode)
	readOnly := opts.readOnly != nil && *opts.readOnly

	ref := strings.TrimSpace(attachRef)
	switch {
	case ref == "" || ref == session.ResumeLatest:
		handle, err := cli.SessionResume(ctx, protocol.SessionResumeParams{
			Root:     attachRoot,
			HostID:   attachHostID,
			Ref:      session.ResumeLatest,
			Mode:     modeStr,
			Model:    opts.modelOverride,
			Approval: approvalStr,
			Yolo:     yolo,
			ReadOnly: readOnly,
		})
		if err != nil {
			// Do not silently mask capability/permission errors by falling back
			// to SessionNew.
			if client.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) ||
				client.IsRPCErrorCode(err, protocol.ErrCodePermissionDenied) {
				return nil, err
			}
			handle, err = cli.SessionNew(ctx, protocol.SessionNewParams{
				Root:     attachRoot,
				HostID:   attachHostID,
				Mode:     modeStr,
				Model:    opts.modelOverride,
				Approval: approvalStr,
				Yolo:     yolo,
				ReadOnly: readOnly,
			})
		}
		return handle, err
	case strings.EqualFold(ref, "new"):
		return cli.SessionNew(ctx, protocol.SessionNewParams{
			Root:     attachRoot,
			HostID:   attachHostID,
			Mode:     modeStr,
			Model:    opts.modelOverride,
			Approval: approvalStr,
			Yolo:     yolo,
			ReadOnly: readOnly,
		})
	default:
		return cli.SessionResume(ctx, protocol.SessionResumeParams{
			Root:     attachRoot,
			HostID:   attachHostID,
			Ref:      ref,
			Mode:     modeStr,
			Model:    opts.modelOverride,
			Approval: approvalStr,
			Yolo:     yolo,
			ReadOnly: readOnly,
		})
	}
}

func runAttachTLSHeadlessCommand(attachRef, query string, debug bool, opts runnerOptions) int {
	closeLog := configureInteractiveLogging(debug)
	defer func() { _ = closeLog() }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	cli, _, err := dialTLSClient(ctx, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = cli.Close() }()

	attachRoot, err := resolveTLSAttachRoot(ctx, cli, opts.root)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	handle, err := openAttachSessionHandle(ctx, cli, attachRef, attachRoot, "", opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}

	doneCh := make(chan int, 1)
	unsub := cli.SubscribeSession(handle.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventText:
			_, _ = os.Stdout.WriteString(ev.Text)
		case protocol.EventError:
			if ev.Text != "" {
				fmt.Fprintln(os.Stderr, ev.Text)
			}
			select {
			case doneCh <- 1:
			default:
			}
		case protocol.EventInteractionRequest:
			fmt.Fprintln(os.Stderr, "sagittarius attach: interactive approval required; run without -p or use an approve-capable cert with --yolo")
			_ = cli.Cancel(ctx, handle.SessionID, ev.TurnID)
			select {
			case doneCh <- 1:
			default:
			}
		case protocol.EventTurnDone:
			select {
			case doneCh <- 0:
			default:
			}
		case protocol.EventSessionClosed:
			select {
			case doneCh <- 1:
			default:
			}
		}
	})
	defer unsub()

	if _, err := cli.SessionAttach(ctx, handle.SessionID, 0); err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() {
		detCtx, detCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = cli.SessionDetach(detCtx, handle.SessionID)
		detCancel()
	}()

	if _, err := cli.Prompt(ctx, handle.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: query}}); err != nil {
		writeStartupError(err)
		return 1
	}

	select {
	case code := <-doneCh:
		fmt.Println()
		return code
	case <-cli.Done():
		fmt.Fprintln(os.Stderr, "sagittarius attach: connection closed by daemon")
		return 1
	case <-ctx.Done():
		if isSignalCanceled(ctx) {
			return 130
		}
		return 1
	}
}

func runAttach(attachRef string, screenReader, debug bool, opts runnerOptions) int {
	closeLog := configureInteractiveLogging(debug)
	defer func() { _ = closeLog() }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	var (
		cli          *client.Client
		attachRoot   = opts.root
		attachHostID = ""
		err          error
	)

	if opts.tlsAddr != "" {
		cli, _, err = dialTLSClient(ctx, opts)
		if err != nil {
			writeStartupError(err)
			return 1
		}
		defer func() { _ = cli.Close() }()

		attachRoot, err = resolveTLSAttachRoot(ctx, cli, opts.root)
		if err != nil {
			writeStartupError(err)
			return 1
		}
	} else {
		if opts.sshTarget == nil && strings.TrimSpace(attachRoot) == "" {
			fmt.Fprintln(os.Stderr, "sagittarius: cannot determine working directory:", opts.rootErr)
			return 1
		}

		cli, _, err = client.DialOrStartDaemon(ctx, client.DialOptions{
			ClientName:    "sagittarius-tui-attach",
			ClientVersion: version.String(),
			AutoSpawn:     true,
		})
		if err != nil {
			writeStartupError(err)
			return 1
		}
		defer func() { _ = cli.Close() }()

		if opts.sshTarget != nil {
			if err := ensureCLIBrainRemoteConsentWithClient(ctx, cli, opts.sshTarget, true); err != nil {
				writeStartupError(err)
				return 1
			}
			attachRoot = opts.sshTarget.Workspace.Root
			attachHostID = opts.sshTarget.Workspace.HostID
			if opts.sshTarget.Ephemeral {
				if err := ensureEphemeralRemoteSavedWithClient(ctx, cli, *opts.sshTarget); err != nil {
					writeStartupError(err)
					return 1
				}
			}
		}
	}

	handle, err := openAttachSessionHandle(ctx, cli, attachRef, attachRoot, attachHostID, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}

	return runAttachedTUIWithHandle(ctx, cli, handle, screenReader, opts)
}

func runAttachedTUIWithHandle(ctx context.Context, cli *client.Client, handle *protocol.SessionHandle, screenReader bool, opts runnerOptions) int {
	uiDocsRoot := handle.Root
	if handle.HostID != "" || opts.tlsAddr != "" {
		uiDocsRoot = ""
	}
	docs, _ := config.LoadDocuments(uiDocsRoot)
	var uiCfg config.UISettings
	if docs != nil && docs.Merged() != nil {
		uiCfg = docs.Merged().UI()
	}
	screenMode := uiCfg.Screen
	if opts.screenOverride != "" {
		screenMode = opts.screenOverride
	}
	if parsed, pErr := config.ParseUIScreen(screenMode); pErr != nil {
		screenMode = config.UIScreenFullscreen
	} else {
		screenMode = parsed
	}
	mouseOff := uiCfg.Mouse != nil && !*uiCfg.Mouse
	hotExitEnabled := config.DefaultFilesHotExit == config.FilesHotExitOnExit
	if docs != nil && docs.Merged() != nil {
		hotExitEnabled = docs.Merged().EffectiveFilesHotExit() == config.FilesHotExitOnExit
	}

	snap, err := tuiclient.TranscriptSnapshot(ctx, cli, handle.SessionID)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	scrollback := tuiclient.ScrollbackEntries(snap)

	initialRunAs := strings.TrimSpace(handle.RunAsUser)
	if initialRunAs == "" {
		initialRunAs = strings.TrimSpace(handle.Status.RunAsUser)
	}

	termUI := bubbletea.NewTerminal(ui.Options{
		ScreenReader:              screenReader,
		ScreenMode:                screenMode,
		MouseOff:                  mouseOff,
		SSHCopyTipShown:           uiCfg.SSHCopyTipShown,
		HotExitEnabled:            hotExitEnabled,
		BannerTitle:               "Sagittarius",
		Version:                   version.String(),
		InitialStatus:             ui.StatusBar{Mode: handle.Status.Mode, Left: handle.Status.Left, Right: handle.Status.Right, Detail: handle.Status.Detail, RunAsUser: initialRunAs},
		Notice:                    handle.Notice,
		ThemeName:                 uiCfg.Theme,
		NoColor:                   noColorEnv(),
		HideBanner:                uiCfg.HideBanner,
		HideTips:                  uiCfg.HideTips,
		ToolkitChecklistDismissed: uiCfg.ToolkitChecklistDismissed,
		ShowThinking:              uiCfg.ShowThinking,
		WorkDir:                   handle.Root,
		HostID:                    handle.HostID,
		LoadedMemoryFiles:         handle.LoadedMemoryFiles,
		InitialScrollback:         scrollback,
	})

	attachedApp, _, err := tuiclient.AttachSession(ctx, cli, handle.SessionID, fmt.Sprintf("tui-%d", os.Getpid()), termUI)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer attachedApp.Close()

	if err := termUI.Run(ctx, attachedApp); err != nil {
		if ctx.Err() != nil {
			return 0
		}
		slog.Error("attached interactive session failed", "error", err)
		return 1
	}
	return 0
}
