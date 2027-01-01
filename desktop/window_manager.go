package main

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

type windowEntry struct {
	win  *application.WebviewWindow
	spec bridge.WindowSpec
}

// windowManager owns all live Wails WebviewWindows in the desktop process,
// tracks focus history for targeted menu/dialog routing, deduplicates scoped
// project/chat windows, and isolates per-window close teardown.
type windowManager struct {
	app       *application.App
	shell     *bridge.ShellHooks
	gpuPolicy application.WebviewGpuPolicy

	mu          sync.Mutex
	windows     map[string]*windowEntry
	lastFocused string
	nextSeq     uint64
}

func newWindowManager(app *application.App, shell *bridge.ShellHooks, gpuPolicy application.WebviewGpuPolicy) *windowManager {
	return &windowManager{
		app:       app,
		shell:     shell,
		gpuPolicy: gpuPolicy,
		windows:   make(map[string]*windowEntry),
	}
}

// OpenInitial creates the single startup window dictated by launch flags.
// Launching with --new-window opens ONLY that scoped project or chat window
// (never spawning the combined All-Projects window alongside it).
func (wm *windowManager) OpenInitial(launch LaunchFlags) (*application.WebviewWindow, error) {
	params := bridge.OpenWindowParams{
		Kind:      bridge.WindowKindAll,
		HostID:    launch.HostID,
		Root:      launch.WorkDir,
		SessionID: launch.SessionID,
	}
	if launch.NewWindow {
		kind := launch.WindowKind
		if kind == "" || kind == bridge.WindowKindAll {
			if launch.SessionID != "" {
				kind = bridge.WindowKindChat
			} else {
				kind = bridge.WindowKindProject
			}
		}
		params.Kind = kind
	}
	spec, err := wm.OpenOrFocus(params)
	if err != nil {
		return nil, err
	}
	return wm.windowByName(spec.Name), nil
}

// OpenOrFocus focuses an existing matching window or creates a new WebviewWindow
// registered with bridge.ShellHooks.
func (wm *windowManager) OpenOrFocus(params bridge.OpenWindowParams) (bridge.WindowSpec, error) {
	if wm.app == nil {
		return bridge.WindowSpec{}, errors.New("application not initialized")
	}
	kind := params.Kind
	if kind == "" {
		kind = bridge.WindowKindAll
	}
	hostID := strings.TrimSpace(params.HostID)
	root := strings.TrimSpace(params.Root)
	sessionID := strings.TrimSpace(params.SessionID)
	title := strings.TrimSpace(params.Title)

	wm.mu.Lock()
	if existing := wm.findMatchingLocked(kind, hostID, root, sessionID); existing != nil {
		spec := existing.spec
		win := existing.win
		wm.lastFocused = spec.Name
		wm.mu.Unlock()
		focusWindowAsync(win)
		return spec, nil
	}

	var name string
	if kind == bridge.WindowKindAll {
		name = bridge.DefaultWindowName
	} else {
		wm.nextSeq++
		name = fmt.Sprintf("win-%d", wm.nextSeq)
	}
	spec := bridge.WindowSpec{
		Name:      name,
		Kind:      kind,
		HostID:    hostID,
		Root:      root,
		SessionID: sessionID,
	}
	wm.mu.Unlock()

	if wm.shell != nil {
		wm.shell.RegisterWindowOpen(spec, params.Action)
	}

	if title == "" {
		title = defaultWindowTitle(spec)
	}
	w, h, minW, minH := windowDimensionsForKind(kind)
	win := wm.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:               name,
		Title:              title,
		Width:              w,
		Height:             h,
		MinWidth:           minW,
		MinHeight:          minH,
		URL:                "/?window=" + url.QueryEscape(name),
		EnableFileDrop:     true,
		UseApplicationMenu: true,
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHiddenInsetUnified,
		},
		Linux: application.LinuxWindow{
			Icon:             dockIcon(),
			WebviewGpuPolicy: wm.gpuPolicy,
		},
	})

	wm.mu.Lock()
	wm.windows[name] = &windowEntry{win: win, spec: spec}
	wm.lastFocused = name
	wm.mu.Unlock()

	wm.bindWindowEvents(name, win)
	return spec, nil
}

func (wm *windowManager) bindWindowEvents(name string, win *application.WebviewWindow) {
	win.OnWindowEvent(events.Common.WindowFocus, func(_ *application.WindowEvent) {
		wm.mu.Lock()
		if _, ok := wm.windows[name]; ok {
			wm.lastFocused = name
		}
		wm.mu.Unlock()
	})

	win.RegisterHook(events.Common.WindowClosing, func(ev *application.WindowEvent) {
		if wm.shell != nil && !wm.shell.CheckCanCloseWindowOrEmitPrompt(name) {
			ev.Cancel()
			return
		}
		wm.mu.Lock()
		delete(wm.windows, name)
		if wm.lastFocused == name {
			wm.lastFocused = ""
		}
		wm.mu.Unlock()
		if wm.shell != nil {
			go func() {
				_ = wm.shell.CloseWindow(name)
			}()
		}
	})

	win.OnWindowEvent(events.Common.WindowFilesDropped, func(ev *application.WindowEvent) {
		if ev == nil || wm.shell == nil {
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
			go wm.shell.HandlePromptAttachmentsDroppedForWindow(name, dropped)
			return
		}
		targetRel, ok := details.Attributes["data-fs-path"]
		if !ok {
			return
		}
		go wm.shell.HandleFilesDroppedForWindow(name, dropped, targetRel)
	})
}

func (wm *windowManager) findMatchingLocked(kind bridge.WindowKind, hostID, root, sessionID string) *windowEntry {
	switch kind {
	case bridge.WindowKindAll:
		return wm.windows[bridge.DefaultWindowName]
	case bridge.WindowKindProject:
		if root == "" {
			return nil
		}
		for _, entry := range wm.windows {
			if entry.spec.Kind == bridge.WindowKindProject &&
				entry.spec.HostID == hostID &&
				entry.spec.Root == root {
				return entry
			}
		}
	case bridge.WindowKindChat:
		if sessionID == "" {
			return nil
		}
		for _, entry := range wm.windows {
			if entry.spec.Kind == bridge.WindowKindChat && entry.spec.SessionID == sessionID {
				return entry
			}
		}
	}
	return nil
}

func (wm *windowManager) windowByName(name string) *application.WebviewWindow {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	if entry, ok := wm.windows[name]; ok {
		return entry.win
	}
	return nil
}

func (wm *windowManager) UpdateWindowSpec(spec bridge.WindowSpec) {
	wm.mu.Lock()
	if entry, ok := wm.windows[spec.Name]; ok {
		entry.spec = spec
	}
	wm.mu.Unlock()
}

// ActiveWindow returns the currently focused window, falling back to the most
// recently focused open window, then "main", then any open window.
func (wm *windowManager) ActiveWindow() *application.WebviewWindow {
	if wm.app != nil {
		if cur := wm.app.Window.Current(); cur != nil {
			if w := wm.windowByName(cur.Name()); w != nil {
				return w
			}
		}
	}
	wm.mu.Lock()
	defer wm.mu.Unlock()
	if wm.lastFocused != "" {
		if entry, ok := wm.windows[wm.lastFocused]; ok {
			return entry.win
		}
	}
	if entry, ok := wm.windows[bridge.DefaultWindowName]; ok {
		return entry.win
	}
	for _, entry := range wm.windows {
		return entry.win
	}
	return nil
}

// EnsureActiveOrMain returns ActiveWindow() if any window is open, or creates
// the All-Projects "main" window when zero windows are open (for example after
// closing all windows on macOS and clicking the Dock icon or tray menu).
func (wm *windowManager) EnsureActiveOrMain() *application.WebviewWindow {
	if w := wm.ActiveWindow(); w != nil {
		return w
	}
	spec, err := wm.OpenOrFocus(bridge.OpenWindowParams{Kind: bridge.WindowKindAll})
	if err != nil {
		return nil
	}
	return wm.windowByName(spec.Name)
}

func (wm *windowManager) FocusWindow(name string) {
	if w := wm.windowByName(name); w != nil {
		focusWindowAsync(w)
	}
}

func (wm *windowManager) FocusWindowForSession(sessionID string) string {
	wm.mu.Lock()
	var target *windowEntry
	if sessionID != "" {
		for _, entry := range wm.windows {
			if entry.spec.Kind == bridge.WindowKindChat && entry.spec.SessionID == sessionID {
				target = entry
				break
			}
		}
	}
	if target == nil {
		target = wm.windows[bridge.DefaultWindowName]
	}
	wm.mu.Unlock()

	if target != nil {
		focusWindowAsync(target.win)
		return target.spec.Name
	}
	// Never hijack an unrelated scoped project/chat window with a notification
	// for another session; open or focus the All-Projects main window instead.
	spec, err := wm.OpenOrFocus(bridge.OpenWindowParams{Kind: bridge.WindowKindAll})
	if err != nil {
		return ""
	}
	return spec.Name
}

func (wm *windowManager) EmitWindowEvent(winName, eventName string, data any) {
	if w := wm.windowByName(winName); w != nil {
		w.DispatchWailsEvent(&application.CustomEvent{
			Name:   eventName,
			Data:   data,
			Sender: winName,
		})
	}
}

// DeliverMenuAction routes a native menu or tray action through ShellHooks so
// newly created windows queue it until their WebView completes Bootstrap.
func (wm *windowManager) DeliverMenuAction(winName, action string) {
	action = strings.TrimSpace(action)
	if action == "" {
		return
	}
	if wm.shell != nil {
		wm.shell.DeliverWindowMenuAction(winName, action)
		return
	}
	wm.EmitWindowEvent(winName, bridge.EventMenuAction, action)
}

// DeliverLaunch routes a session or workspace hand-off through ShellHooks so
// newly created windows receive it via Bootstrap instead of dropping an early
// WebView event.
func (wm *windowManager) DeliverLaunch(winName string, launch bridge.LaunchFlags) {
	if wm.shell != nil {
		wm.shell.DeliverWindowLaunch(winName, launch)
		return
	}
	wm.EmitWindowEvent(winName, bridge.EventLaunchHandOff, launch)
}

func (wm *windowManager) SetWindowTitle(winName, title string) {
	if strings.TrimSpace(title) == "" {
		return
	}
	if w := wm.windowByName(winName); w != nil {
		application.InvokeAsync(func() {
			w.SetTitle(title)
		})
	}
}

func (wm *windowManager) CloseWindow(winName string) {
	if w := wm.windowByName(winName); w != nil {
		application.InvokeAsync(func() {
			w.Close()
		})
	}
}

func (wm *windowManager) IsAnyWindowFocused() bool {
	wm.mu.Lock()
	wins := make([]*application.WebviewWindow, 0, len(wm.windows))
	for _, entry := range wm.windows {
		wins = append(wins, entry.win)
	}
	wm.mu.Unlock()
	for _, w := range wins {
		if w != nil && w.IsFocused() {
			return true
		}
	}
	return false
}

func focusWindowAsync(win *application.WebviewWindow) {
	if win == nil {
		return
	}
	application.InvokeAsync(func() {
		win.Show()
		win.Focus()
	})
}

func defaultWindowTitle(spec bridge.WindowSpec) string {
	if spec.Kind == bridge.WindowKindAll || spec.Root == "" {
		return "Sagittarius"
	}
	base := filepath.Base(strings.TrimRight(spec.Root, "/\\"))
	if base == "" || base == "." || base == "/" {
		return "Sagittarius"
	}
	return base + " — Sagittarius"
}

func windowDimensionsForKind(kind bridge.WindowKind) (w, h, minW, minH int) {
	switch kind {
	case bridge.WindowKindChat:
		return 980, 800, 680, 540
	case bridge.WindowKindProject:
		return 1180, 820, 820, 560
	default:
		return 1320, 860, 920, 600
	}
}
