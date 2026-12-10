package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/dock"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

// BuildVersion is injected via -ldflags "-X main.BuildVersion=..." during
// desktop builds.
var BuildVersion = "dev"

// desktopAppID is the reverse-DNS identity shared by the single-instance
// lock, the GTK application id, and the packaged Linux .desktop file.
const desktopAppID = "com.undeadindustries.sagittarius"

func runSmokeBootstrap(launch LaunchFlags) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	svc := bridge.New(launch, BuildVersion)
	shell := bridge.BindShell(svc)
	defer func() { _ = shell.Close() }()

	boot, err := svc.Bootstrap(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "smoke bootstrap:", err)
		return 1
	}
	summary := map[string]any{
		"protocolVersion": boot.Init.ProtocolVersion,
		"projects":        len(boot.Projects),
		"sessions":        len(boot.Sessions),
	}
	if launch.SessionID != "" {
		attachRes, aErr := svc.SessionAttach(ctx, launch.SessionID, 0)
		if aErr != nil {
			fmt.Fprintln(os.Stderr, "smoke attach:", aErr)
			return 1
		}
		opsRes, oErr := svc.OpsList(ctx, launch.SessionID)
		if oErr != nil {
			fmt.Fprintln(os.Stderr, "smoke ops/list:", oErr)
			return 1
		}
		summary["attachedSession"] = attachRes.Session.SessionID
		summary["yolo"] = attachRes.Session.Yolo
		summary["opsCount"] = len(opsRes.Operations)
	}
	_ = json.NewEncoder(os.Stdout).Encode(summary)
	return 0
}

func main() {
	launch, err := ParseLaunchFlags(os.Args[1:])
	if err != nil {
		// Exit before application.New: a rejected invocation must never reach
		// the Wails single-instance hand-off (see bridge.ParseLaunchFlags).
		fmt.Fprintln(os.Stderr, "sagittarius-desktop:", err)
		fmt.Fprintln(os.Stderr, bridge.LaunchUsage)
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}
	if launch.SmokeBootstrap {
		os.Exit(runSmokeBootstrap(launch))
	}

	assets, err := assetOptions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius-desktop: load embedded assets:", err)
		os.Exit(1)
	}

	gpuPolicy, _, gpuErr := parseLinuxGPUPolicy(os.Getenv(linuxGPUEnv))
	if gpuErr != nil {
		// A bad override must not stop the app; fall back to Wails' default.
		fmt.Fprintln(os.Stderr, "sagittarius-desktop:", gpuErr)
	}

	svc := bridge.New(launch, BuildVersion)
	shell := bridge.BindShell(svc)
	notifSvc := notifications.New()
	dockSvc := dock.New()

	app := application.New(application.Options{
		Name:        "Sagittarius",
		Description: "Sagittarius Desktop Client",
		Icon:        dockIcon(),
		Assets:      assets,
		LogLevel:    slog.LevelWarn,
		Services: []application.Service{
			application.NewService(svc),
			application.NewService(notifSvc),
			application.NewService(dockSvc),
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:       desktopAppID,
			AdditionalData: launch.ToAdditionalData(),
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				flags := LaunchFlagsFromSecondInstance(data.Args, data.AdditionalData)
				shell.HandleSecondInstance(flags)
			},
		},
		OnShutdown: func() {
			_ = shell.Close()
		},
		ShouldQuit: func() bool {
			return shell.CheckCanCloseOrEmitPrompt()
		},
		// The GTK application id becomes the Wayland app_id, which must match
		// the packaged .desktop file name for the dock icon and window grouping.
		// Wails creates the GApplication NON_UNIQUE, so it does not compete
		// with the SingleInstance D-Bus name of the same spelling.
		Linux: application.LinuxOptions{
			ApplicationID: desktopAppID,
		},
	})

	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:               "main",
		Title:              "Sagittarius",
		Width:              1320,
		Height:             860,
		MinWidth:           920,
		MinHeight:          600,
		URL:                "/",
		EnableFileDrop:     true,
		UseApplicationMenu: true,
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHiddenInsetUnified,
		},
		// Linux has no bundle icon, so the window carries it for the taskbar
		// and alt-tab switcher.
		Linux: application.LinuxWindow{
			Icon:             dockIcon(),
			WebviewGpuPolicy: gpuPolicy,
		},
	})

	updateTray := setupSystemTray(app, win)
	setupApplicationMenu(app, win)
	setupNotificationClicks(app, win, notifSvc)
	win.RegisterHook(events.Common.WindowClosing, func(ev *application.WindowEvent) {
		if !shell.CheckCanCloseOrEmitPrompt() {
			ev.Cancel()
		}
	})
	win.OnWindowEvent(events.Common.WindowFilesDropped, func(ev *application.WindowEvent) {
		if ev == nil {
			return
		}
		details := ev.Context().DropTargetDetails()
		if details == nil {
			return
		}
		dropped := ev.Context().DroppedFiles()
		if len(dropped) == 0 {
			return
		}
		if details.Attributes["data-attach-drop"] == "true" {
			go shell.HandlePromptAttachmentsDropped(dropped)
			return
		}
		targetRel, ok := details.Attributes["data-fs-path"]
		if !ok {
			return
		}
		go shell.HandleFilesDropped(dropped, targetRel)
	})
	shell.AttachHost(&wailsHost{
		app:        app,
		window:     win,
		notifSvc:   notifSvc,
		dockSvc:    dockSvc,
		updateTray: updateTray,
	})

	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius-desktop:", err)
		os.Exit(1)
	}
}
