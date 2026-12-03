package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

// BuildVersion is injected via -ldflags "-X main.BuildVersion=..." during
// desktop builds.
var BuildVersion = "dev"

func main() {
	launch := ParseLaunchFlags(os.Args[1:])

	assets, err := assetOptions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius-desktop: load embedded assets:", err)
		os.Exit(1)
	}

	svc := bridge.New(launch, BuildVersion)
	notifSvc := notifications.New()

	app := application.New(application.Options{
		Name:        "Sagittarius",
		Description: "Sagittarius Desktop Client",
		Icon:        buildTrayTemplateIcon(),
		Assets:      assets,
		LogLevel:    slog.LevelWarn,
		Services: []application.Service{
			application.NewService(svc),
			application.NewService(notifSvc),
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:       "com.undeadindustries.sagittarius",
			AdditionalData: launch.ToAdditionalData(),
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				flags := LaunchFlagsFromSecondInstance(data.Args, data.WorkingDir, data.AdditionalData)
				svc.HandleSecondInstance(flags)
			},
		},
		OnShutdown: func() {
			_ = svc.Close()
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
	})

	updateTray := setupSystemTray(app, win)
	setupApplicationMenu(app, win)
	setupNotificationClicks(app, win, notifSvc)
	svc.AttachHost(&wailsHost{
		app:        app,
		window:     win,
		notifSvc:   notifSvc,
		updateTray: updateTray,
	})

	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius-desktop:", err)
		os.Exit(1)
	}
}
