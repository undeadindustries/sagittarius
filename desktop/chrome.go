package main

import (
	"fmt"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

func setupApplicationMenu(app *application.App, win *application.WebviewWindow) {
	menu := app.NewMenu()

	if runtime.GOOS == "darwin" {
		appSub := menu.AddSubmenu("Sagittarius")
		appSub.Add("About Sagittarius").OnClick(func(_ *application.Context) {
			app.Menu.ShowAbout()
		})
		appSub.Add("Check for Updates...").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(app, win, "app:check-updates")
		})
		appSub.AddSeparator()
		appSub.Add("Settings...").SetAccelerator("CmdOrCtrl+,").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(app, win, "open-settings")
		})
		appSub.Add("Providers...").SetAccelerator("CmdOrCtrl+Shift+P").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(app, win, "open-providers")
		})
		appSub.AddSeparator()
		appSub.Add("Hide Sagittarius").SetAccelerator("CmdOrCtrl+H").OnClick(func(_ *application.Context) {
			app.Hide()
		})
		appSub.Add("Quit Sagittarius").SetAccelerator("CmdOrCtrl+Q").OnClick(func(_ *application.Context) {
			app.Quit()
		})
	}

	fileMenu := menu.AddSubmenu("File")
	// On macOS, Cmd+N/O/P/S/K/M/Z never collide with POSIX Ctrl-based terminal
	// chords. On Linux and Windows, omit native menu accelerators for bare Ctrl
	// keys so the webview keydown router can pass them to a focused terminal
	// while still handling them everywhere else.
	newSessItem := fileMenu.Add("New Session")
	if runtime.GOOS == "darwin" {
		newSessItem.SetAccelerator("CmdOrCtrl+N")
	}
	newSessItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "new-session")
	})
	fileMenu.Add("New Temporary Chat").SetAccelerator("CmdOrCtrl+Shift+N").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "new-temp-session")
	})
	newUntitledItem := fileMenu.Add("New Untitled File")
	// On Windows and Linux, Ctrl+Alt+N collides with AltGr+N on international
	// keyboard layouts (for example "ñ" or "ń"), so omit the native menu
	// accelerator there; the webview handler still binds non-AltGr Ctrl+Alt+N.
	if runtime.GOOS == "darwin" {
		newUntitledItem.SetAccelerator("CmdOrCtrl+Alt+N")
	}
	newUntitledItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "file:new-untitled")
	})
	fileMenu.Add("New Workspace...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "new-workspace")
	})
	fileMenu.AddSeparator()
	openProjItem := fileMenu.Add("Open Project...")
	if runtime.GOOS == "darwin" {
		openProjItem.SetAccelerator("CmdOrCtrl+O")
	}
	openProjItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-project")
	})
	fileMenu.Add("Open Remote Project (SSH)...").SetAccelerator("CmdOrCtrl+Shift+O").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-remote-project")
	})
	fileMenu.Add("Remote SSH Hosts...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-remote-hosts")
	})
	fileMenu.AddSeparator()
	fileMenu.Add("Resume Session...").SetAccelerator("CmdOrCtrl+Shift+R").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-sessions")
	})
	fileMenu.AddSeparator()
	quickOpenItem := fileMenu.Add("Quick Open...")
	if runtime.GOOS == "darwin" {
		quickOpenItem.SetAccelerator("CmdOrCtrl+P")
	}
	quickOpenItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "quick-open")
	})
	saveItem := fileMenu.Add("Save")
	if runtime.GOOS == "darwin" {
		saveItem.SetAccelerator("CmdOrCtrl+S")
	}
	saveItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "file-save")
	})
	paletteItem := fileMenu.Add("Command Palette...")
	if runtime.GOOS == "darwin" {
		paletteItem.SetAccelerator("CmdOrCtrl+K")
	}
	paletteItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "command-palette")
	})
	if runtime.GOOS != "darwin" {
		fileMenu.AddSeparator()
		fileMenu.Add("Settings...").SetAccelerator("CmdOrCtrl+,").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(app, win, "open-settings")
		})
		// No accelerator here: Ctrl+Shift+P is the TUI's cycle-model-back key
		// on Linux and Windows, and the macOS Cmd+Shift+P has no clash.
		fileMenu.Add("Providers...").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(app, win, "open-providers")
		})
		fileMenu.Add("Quit").SetAccelerator("CmdOrCtrl+Q").OnClick(func(_ *application.Context) {
			app.Quit()
		})
	}

	appendEditMenu(menu, app, win)

	sessionMenu := menu.AddSubmenu("Session")
	switchModelItem := sessionMenu.Add("Switch Model...")
	if runtime.GOOS == "darwin" {
		switchModelItem.SetAccelerator("CmdOrCtrl+M")
	}
	switchModelItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-model-picker")
	})
	sessionMenu.Add("Per-Model Settings...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-models")
	})
	sessionMenu.Add("Mode & Subagent Routing...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-modes")
	})
	sessionMenu.Add("System Prompts & Memory...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-prompts")
	})
	sessionMenu.Add("MCP Servers & Skills...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-mcp")
	})
	sessionMenu.Add("Tools Inventory...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-tools")
	})
	sessionMenu.Add("Lifecycle Hooks...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-hooks")
	})
	sessionMenu.Add("Background Processes...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-bgproc")
	})
	sessionMenu.AddSeparator()
	// Keep Alt+R, Alt+Y, and Ctrl+T in the webview shortcut router rather than
	// native accelerators so POSIX shells and readline receive them inside the
	// integrated terminal while non-terminal focus still triggers the actions.
	sessionMenu.Add("Cycle Reasoning Effort").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "cycle-reasoning")
	})
	sessionMenu.Add("Toggle Session Yolo").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "toggle-yolo")
	})
	sessionMenu.Add("Toggle Show Thinking").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "toggle-thinking")
	})
	sessionMenu.Add("Cancel Active Turn").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "cancel-turn")
	})

	viewMenu := menu.AddSubmenu("View")
	togglePanelItem := viewMenu.Add("Toggle Right Panel")
	// Avoid registering Ctrl+Alt+B as a native menu accelerator on Windows/Linux
	// where AltGr+B uses Ctrl+Alt on international keyboard layouts.
	if runtime.GOOS == "darwin" {
		togglePanelItem.SetAccelerator("CmdOrCtrl+Alt+B")
	}
	togglePanelItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "toggle-right-panel")
	})
	viewMenu.Add("Focus Files Explorer").SetAccelerator("CmdOrCtrl+Shift+E").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "focus-files")
	})
	viewMenu.Add("Review Changes").SetAccelerator("CmdOrCtrl+Shift+G").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "focus-changes")
	})
	viewMenu.Add("Split Editor Right").SetAccelerator("CmdOrCtrl+\\").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "view:split-editor")
	})
	viewMenu.Add("Split Editor Down").SetAccelerator("CmdOrCtrl+Shift+\\").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "view:split-editor-down")
	})
	viewMenu.Add("Close Editor Group").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "view:close-editor-group")
	})
	viewMenu.Add("Join All Editor Groups").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "view:join-editor-groups")
	})
	viewMenu.Add("Toggle Terminal").SetAccelerator("Ctrl+`").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "focus-terminal")
	})
	viewMenu.Add("New Terminal").SetAccelerator("Ctrl+Shift+`").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "new-terminal")
	})
	viewMenu.AddSeparator()
	viewMenu.Add("Increase Font Size").SetAccelerator("CmdOrCtrl+=").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "zoom-in")
	})
	viewMenu.Add("Decrease Font Size").SetAccelerator("CmdOrCtrl+-").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "zoom-out")
	})
	viewMenu.Add("Reset Font Size").SetAccelerator("CmdOrCtrl+0").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "zoom-reset")
	})
	viewMenu.AddSeparator()
	fsAccel := "F11"
	if runtime.GOOS == "darwin" {
		fsAccel = "Ctrl+Cmd+F"
	}
	viewMenu.Add("Toggle Full Screen").SetAccelerator(fsAccel).OnClick(func(_ *application.Context) {
		if win != nil {
			win.ToggleFullscreen()
		}
	})
	menu.Append(application.NewMenuFromItems(application.NewWindowMenu()))

	if runtime.GOOS != "darwin" {
		helpMenu := menu.AddSubmenu("Help")
		helpMenu.Add("Check for Updates...").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(app, win, "app:check-updates")
		})
	}

	app.Menu.SetApplicationMenu(menu)
}

func setupSystemTray(app *application.App, win *application.WebviewWindow) func(pendingCount int) {
	tray := app.SystemTray.New()
	if runtime.GOOS == "darwin" {
		tray.SetTemplateIcon(buildTrayTemplateIcon())
	} else {
		// Linux and Windows do not recolour template icons, so the black-only
		// glyph would vanish on dark panels. Use the full-colour icon there.
		tray.SetIcon(trayColorIcon())
	}
	tray.SetTooltip("Sagittarius")

	trayMenu := app.NewMenu()
	statusItem := trayMenu.Add("No pending approvals")
	statusItem.SetEnabled(false)
	trayMenu.AddSeparator()
	trayMenu.Add("Show Sagittarius").OnClick(func(_ *application.Context) {
		win.Show()
		win.Focus()
	})
	trayMenu.Add("New Session").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "new-session")
	})
	trayMenu.Add("Open Project...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "open-project")
	})
	trayMenu.Add("Command Palette...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "command-palette")
	})
	trayMenu.AddSeparator()
	trayMenu.Add("Quit Sagittarius").OnClick(func(_ *application.Context) {
		app.Quit()
	})
	tray.SetMenu(trayMenu)

	return func(pendingCount int) {
		application.InvokeAsync(func() {
			if pendingCount > 0 {
				tray.SetLabel(fmt.Sprintf("%d", pendingCount))
				statusItem.SetLabel(fmt.Sprintf("%d approval(s) waiting", pendingCount))
				tray.SetTooltip(fmt.Sprintf("Sagittarius (%d pending)", pendingCount))
			} else {
				tray.SetLabel("")
				statusItem.SetLabel("No pending approvals")
				tray.SetTooltip("Sagittarius")
			}
			trayMenu.Update()
		})
	}
}

func setupNotificationClicks(app *application.App, win *application.WebviewWindow, notifSvc *notifications.NotificationService) {
	if notifSvc == nil {
		return
	}
	notifSvc.OnNotificationResponse(func(result notifications.NotificationResult) {
		if result.Error != nil {
			return
		}
		sid, _ := result.Response.UserInfo["sessionId"].(string)
		application.InvokeAsync(func() {
			win.Show()
			win.Focus()
			if sid != "" {
				app.Event.Emit(bridge.EventLaunchHandOff, LaunchFlags{SessionID: sid})
			}
		})
	})
}

func appendEditMenu(menu *application.Menu, app *application.App, win *application.WebviewWindow) {
	editMenu := menu.AddSubmenu("Edit")
	undoItem := editMenu.Add("Undo")
	redoItem := editMenu.Add("Redo")
	if runtime.GOOS == "darwin" {
		undoItem.SetAccelerator("CmdOrCtrl+Z")
		redoItem.SetAccelerator("CmdOrCtrl+Shift+Z")
	}
	undoItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "edit-undo")
	})
	redoItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(app, win, "edit-redo")
	})
	editMenu.AddSeparator()
	editMenu.AddRole(application.Cut)
	editMenu.AddRole(application.Copy)
	editMenu.AddRole(application.Paste)
	if runtime.GOOS == "darwin" {
		editMenu.AddRole(application.PasteAndMatchStyle)
		editMenu.AddRole(application.Delete)
		editMenu.AddRole(application.SelectAll)
		editMenu.AddSeparator()
		editMenu.AddRole(application.SpeechMenu)
	} else {
		editMenu.AddRole(application.Delete)
		editMenu.AddSeparator()
		editMenu.AddRole(application.SelectAll)
	}
}

func focusAndEmitMenu(app *application.App, win *application.WebviewWindow, action string) {
	if win != nil {
		win.Show()
		win.Focus()
	}
	if app != nil {
		app.Event.Emit(bridge.EventMenuAction, action)
	}
}
