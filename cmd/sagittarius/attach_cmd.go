package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/agent"
	tuiclient "github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/bubbletea"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func runBrainRemoteInteractive(screenReader, debug bool, opts runnerOptions) int {
	configureInteractiveLogging(debug)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if err := ensureCLIBrainRemoteConsent(opts.sshTarget, true); err != nil {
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

func runAttach(attachRef string, screenReader, debug bool, opts runnerOptions) int {
	configureInteractiveLogging(debug)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	attachRoot := opts.root
	attachHostID := ""
	if opts.sshTarget != nil {
		if err := ensureCLIBrainRemoteConsent(opts.sshTarget, true); err != nil {
			writeStartupError(err)
			return 1
		}
		attachRoot = opts.sshTarget.Workspace.Root
		attachHostID = opts.sshTarget.Workspace.HostID
		if opts.sshTarget.Ephemeral {
			if err := ensureEphemeralRemoteSaved(*opts.sshTarget); err != nil {
				writeStartupError(err)
				return 1
			}
		}
	} else if strings.TrimSpace(attachRoot) == "" {
		fmt.Fprintln(os.Stderr, "sagittarius: cannot determine working directory:", opts.rootErr)
		return 1
	}

	cli, _, err := client.DialOrStartDaemon(ctx, client.DialOptions{
		ClientName:    "sagittarius-tui-attach",
		ClientVersion: version.String(),
		AutoSpawn:     true,
	})
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = cli.Close() }()

	modeStr := ""
	if opts.modeOverride != nil {
		modeStr = opts.modeOverride.String()
	}
	yolo := opts.approvalMode == agent.ApprovalYolo
	approvalStr := string(opts.approvalMode)
	readOnly := opts.readOnly != nil && *opts.readOnly

	var handle *protocol.SessionHandle
	ref := strings.TrimSpace(attachRef)
	switch {
	case ref == "" || ref == session.ResumeLatest:
		handle, err = cli.SessionResume(ctx, protocol.SessionResumeParams{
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
	case strings.EqualFold(ref, "new"):
		handle, err = cli.SessionNew(ctx, protocol.SessionNewParams{
			Root:     attachRoot,
			HostID:   attachHostID,
			Mode:     modeStr,
			Model:    opts.modelOverride,
			Approval: approvalStr,
			Yolo:     yolo,
			ReadOnly: readOnly,
		})
	default:
		handle, err = cli.SessionResume(ctx, protocol.SessionResumeParams{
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
	if err != nil {
		writeStartupError(err)
		return 1
	}

	return runAttachedTUIWithHandle(ctx, cli, handle, screenReader, opts)
}

func runAttachedTUIWithHandle(ctx context.Context, cli *client.Client, handle *protocol.SessionHandle, screenReader bool, opts runnerOptions) int {
	uiDocsRoot := handle.Root
	if handle.HostID != "" {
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

	snap, err := cli.SessionSnapshot(ctx, handle.SessionID)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	scrollback := make([]ui.ScrollbackEntry, 0, len(snap.Transcript))
	for _, entry := range snap.Transcript {
		role := ui.ScrollbackUser
		if entry.Role == "assistant" {
			role = ui.ScrollbackAssistant
		}
		scrollback = append(scrollback, ui.ScrollbackEntry{Role: role, Text: entry.Text})
	}

	termUI := bubbletea.NewTerminal(ui.Options{
		ScreenReader:              screenReader,
		ScreenMode:                screenMode,
		MouseOff:                  mouseOff,
		SSHCopyTipShown:           uiCfg.SSHCopyTipShown,
		BannerTitle:               "Sagittarius",
		Version:                   version.String(),
		InitialStatus:             ui.StatusBar{Mode: handle.Status.Mode, Left: handle.Status.Left, Right: handle.Status.Right, Detail: handle.Status.Detail},
		Notice:                    handle.Notice,
		ThemeName:                 uiCfg.Theme,
		NoColor:                   noColorEnv(),
		HideBanner:                uiCfg.HideBanner,
		HideTips:                  uiCfg.HideTips,
		ToolkitChecklistDismissed: uiCfg.ToolkitChecklistDismissed,
		ShowThinking:              uiCfg.ShowThinking,
		WorkDir:                   handle.Root,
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
