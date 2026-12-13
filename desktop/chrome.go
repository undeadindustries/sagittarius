package main

import (
	"fmt"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

func setupApplicationMenu(app *application.App, wm *windowManager) {
	menu := app.NewMenu()

	if runtime.GOOS == "darwin" {
		appSub := menu.AddSubmenu("Sagittarius")
		appSub.Add("About Sagittarius").OnClick(func(_ *application.Context) {
			app.Menu.ShowAbout()
		})
		appSub.Add("Check for Updates...").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(wm, "app:check-updates")
		})
		appSub.AddSeparator()
		appSub.Add("Settings...").SetAccelerator("CmdOrCtrl+,").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(wm, "open-settings")
		})
		appSub.Add("Providers...").SetAccelerator("CmdOrCtrl+Shift+P").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(wm, "open-providers")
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
		focusAndEmitMenu(wm, "new-session")
	})
	fileMenu.Add("New Temporary Chat").SetAccelerator("CmdOrCtrl+Shift+N").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "new-temp-session")
	})
	newUntitledItem := fileMenu.Add("New Untitled File")
	// On Windows and Linux, Ctrl+Alt+N collides with AltGr+N on international
	// keyboard layouts (for example "ñ" or "ń"), so omit the native menu
	// accelerator there; the webview handler still binds non-AltGr Ctrl+Alt+N.
	if runtime.GOOS == "darwin" {
		newUntitledItem.SetAccelerator("CmdOrCtrl+Alt+N")
	}
	newUntitledItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "file:new-untitled")
	})
	fileMenu.Add("New Workspace...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "new-workspace")
	})
	fileMenu.AddSeparator()
	openProjItem := fileMenu.Add("Open Project...")
	if runtime.GOOS == "darwin" {
		openProjItem.SetAccelerator("CmdOrCtrl+O")
	}
	openProjItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-project")
	})
	fileMenu.Add("Open Remote Project (SSH)...").SetAccelerator("CmdOrCtrl+Shift+O").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-remote-project")
	})
	fileMenu.Add("Remote SSH Hosts...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-remote-hosts")
	})
	fileMenu.Add("Open Project in New Window").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-project-window")
	})
	fileMenu.Add("Open Chat in New Window").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-chat-window")
	})
	fileMenu.AddSeparator()
	fileMenu.Add("Resume Session...").SetAccelerator("CmdOrCtrl+Shift+R").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-sessions")
	})
	fileMenu.AddSeparator()
	quickOpenItem := fileMenu.Add("Quick Open...")
	if runtime.GOOS == "darwin" {
		quickOpenItem.SetAccelerator("CmdOrCtrl+P")
	}
	quickOpenItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "quick-open")
	})
	saveItem := fileMenu.Add("Save")
	if runtime.GOOS == "darwin" {
		saveItem.SetAccelerator("CmdOrCtrl+S")
	}
	saveItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "file-save")
	})
	paletteItem := fileMenu.Add("Command Palette...")
	if runtime.GOOS == "darwin" {
		paletteItem.SetAccelerator("CmdOrCtrl+K")
	}
	paletteItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "command-palette")
	})
	if runtime.GOOS != "darwin" {
		fileMenu.AddSeparator()
		fileMenu.Add("Settings...").SetAccelerator("CmdOrCtrl+,").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(wm, "open-settings")
		})
		// No accelerator here: Ctrl+Shift+P is the TUI's cycle-model-back key
		// on Linux and Windows, and the macOS Cmd+Shift+P has no clash.
		fileMenu.Add("Providers...").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(wm, "open-providers")
		})
		fileMenu.Add("Quit").SetAccelerator("CmdOrCtrl+Q").OnClick(func(_ *application.Context) {
			app.Quit()
		})
	}

	appendEditMenu(menu, wm)

	sessionMenu := menu.AddSubmenu("Session")
	switchModelItem := sessionMenu.Add("Switch Model...")
	if runtime.GOOS == "darwin" {
		switchModelItem.SetAccelerator("CmdOrCtrl+M")
	}
	switchModelItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-model-picker")
	})
	sessionMenu.Add("Per-Model Settings...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-models")
	})
	sessionMenu.Add("Mode & Subagent Routing...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-modes")
	})
	sessionMenu.Add("System Prompts & Memory...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-prompts")
	})
	sessionMenu.Add("MCP Servers & Skills...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-mcp")
	})
	sessionMenu.Add("Tools Inventory...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-tools")
	})
	sessionMenu.Add("Lifecycle Hooks...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-hooks")
	})
	sessionMenu.Add("Background Processes...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-bgproc")
	})
	sessionMenu.AddSeparator()
	// Keep Alt+R, Alt+Y, and Ctrl+T in the webview shortcut router rather than
	// native accelerators so POSIX shells and readline receive them inside the
	// integrated terminal while non-terminal focus still triggers the actions.
	sessionMenu.Add("Cycle Reasoning Effort").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "cycle-reasoning")
	})
	sessionMenu.Add("Toggle Session Yolo").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "toggle-yolo")
	})
	sessionMenu.Add("Toggle Show Thinking").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "toggle-thinking")
	})
	sessionMenu.Add("Cancel Active Turn").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "cancel-turn")
	})

	viewMenu := menu.AddSubmenu("View")
	togglePanelItem := viewMenu.Add("Toggle Right Panel")
	// Avoid registering Ctrl+Alt+B as a native menu accelerator on Windows/Linux
	// where AltGr+B uses Ctrl+Alt on international keyboard layouts.
	if runtime.GOOS == "darwin" {
		togglePanelItem.SetAccelerator("CmdOrCtrl+Alt+B")
	}
	togglePanelItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "toggle-right-panel")
	})
	viewMenu.Add("Focus Files Explorer").SetAccelerator("CmdOrCtrl+Shift+E").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "focus-files")
	})
	viewMenu.Add("Review Changes").SetAccelerator("CmdOrCtrl+Shift+G").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "focus-changes")
	})
	viewMenu.Add("Split Editor Right").SetAccelerator("CmdOrCtrl+\\").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "view:split-editor")
	})
	viewMenu.Add("Split Editor Down").SetAccelerator("CmdOrCtrl+Shift+\\").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "view:split-editor-down")
	})
	viewMenu.Add("Close Editor Group").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "view:close-editor-group")
	})
	viewMenu.Add("Join All Editor Groups").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "view:join-editor-groups")
	})
	viewMenu.Add("Toggle Terminal").SetAccelerator("Ctrl+`").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "focus-terminal")
	})
	viewMenu.Add("New Terminal").SetAccelerator("Ctrl+Shift+`").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "new-terminal")
	})
	viewMenu.AddSeparator()
	viewMenu.Add("Increase Font Size").SetAccelerator("CmdOrCtrl+=").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "zoom-in")
	})
	viewMenu.Add("Decrease Font Size").SetAccelerator("CmdOrCtrl+-").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "zoom-out")
	})
	viewMenu.Add("Reset Font Size").SetAccelerator("CmdOrCtrl+0").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "zoom-reset")
	})
	viewMenu.AddSeparator()
	fsAccel := "F11"
	if runtime.GOOS == "darwin" {
		fsAccel = "Ctrl+Cmd+F"
	}
	viewMenu.Add("Toggle Full Screen").SetAccelerator(fsAccel).OnClick(func(_ *application.Context) {
		if w := wm.ActiveWindow(); w != nil {
			w.ToggleFullscreen()
		}
	})
	winMenu := application.NewMenuFromItems(application.NewWindowMenu())
	if sub := winMenu.ItemAt(0); sub != nil && sub.GetSubmenu() != nil {
		sub.GetSubmenu().AddSeparator()
		sub.GetSubmenu().Add("All Projects Window").OnClick(func(_ *application.Context) {
			_, _ = wm.OpenOrFocus(bridge.OpenWindowParams{Kind: bridge.WindowKindAll})
		})
	}
	menu.Append(winMenu)

	if runtime.GOOS != "darwin" {
		helpMenu := menu.AddSubmenu("Help")
		helpMenu.Add("Check for Updates...").OnClick(func(_ *application.Context) {
			focusAndEmitMenu(wm, "app:check-updates")
		})
	}

	app.Menu.SetApplicationMenu(menu)
}

func setupSystemTray(app *application.App, wm *windowManager) func(pendingCount int) {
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
		if w := wm.EnsureActiveOrMain(); w != nil {
			w.Show()
			w.Focus()
		}
	})
	trayMenu.Add("All Projects Window").OnClick(func(_ *application.Context) {
		_, _ = wm.OpenOrFocus(bridge.OpenWindowParams{Kind: bridge.WindowKindAll})
	})
	trayMenu.Add("New Session").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "new-session")
	})
	trayMenu.Add("Open Project...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "open-project")
	})
	trayMenu.Add("Command Palette...").OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "command-palette")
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

func setupNotificationClicks(_ *application.App, wm *windowManager, notifSvc *notifications.NotificationService) {
	if notifSvc == nil {
		return
	}
	notifSvc.OnNotificationResponse(func(result notifications.NotificationResult) {
		if result.Error != nil {
			return
		}
		sid, _ := result.Response.UserInfo["sessionId"].(string)
		application.InvokeAsync(func() {
			targetName := wm.FocusWindowForSession(sid)
			if sid != "" && targetName != "" {
				wm.EmitWindowEvent(targetName, bridge.EventLaunchHandOff, LaunchFlags{SessionID: sid})
			}
		})
	})
}

func appendEditMenu(menu *application.Menu, wm *windowManager) {
	editMenu := menu.AddSubmenu("Edit")
	undoItem := editMenu.Add("Undo")
	redoItem := editMenu.Add("Redo")
	if runtime.GOOS == "darwin" {
		undoItem.SetAccelerator("CmdOrCtrl+Z")
		redoItem.SetAccelerator("CmdOrCtrl+Shift+Z")
	}
	undoItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "edit-undo")
	})
	redoItem.OnClick(func(_ *application.Context) {
		focusAndEmitMenu(wm, "edit-redo")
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

func focusAndEmitMenu(wm *windowManager, action string) {
	if wm == nil {
		return
	}
	w := wm.EnsureActiveOrMain()
	if w == nil {
		return
	}
	w.Show()
	w.Focus()
	w.EmitEvent(bridge.EventMenuAction, action)
}
