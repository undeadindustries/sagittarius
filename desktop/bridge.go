package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/dock"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

// wailsHost adapts the Wails v3 App, windowManager, SystemTray, DockService,
// and NotificationService to bridge.Host and bridge.MultiWindowHost.
type wailsHost struct {
	app        *application.App
	wm         *windowManager
	notifSvc   *notifications.NotificationService
	dockSvc    *dock.DockService
	updateTray func(pendingCount int)

	attentionMu   sync.Mutex
	desiredBadge  int
	badgeDirty    bool
	wantFlash     bool
	attentionBusy bool
}

var (
	_ bridge.Host              = (*wailsHost)(nil)
	_ bridge.MultiWindowHost   = (*wailsHost)(nil)
	_ bridge.WindowSpecUpdater = (*wailsHost)(nil)
)

func (h *wailsHost) EmitEvent(name string, data any) {
	if h.app != nil {
		h.app.Event.Emit(name, data)
	}
}

func (h *wailsHost) WindowNameFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if w, ok := ctx.Value(application.WindowKey).(application.Window); ok && w != nil {
		return w.Name()
	}
	return ""
}

func (h *wailsHost) EmitWindowEvent(winName, name string, data any) {
	if h.wm != nil {
		h.wm.EmitWindowEvent(winName, name, data)
		return
	}
	h.EmitEvent(name, data)
}

func (h *wailsHost) OpenOrFocusWindow(params bridge.OpenWindowParams) (bridge.WindowSpec, error) {
	if h.wm == nil {
		return bridge.WindowSpec{}, errors.New("window manager not initialized")
	}
	return h.wm.OpenOrFocus(params)
}

func (h *wailsHost) UpdateWindowSpec(spec bridge.WindowSpec) {
	if h.wm != nil {
		h.wm.UpdateWindowSpec(spec)
	}
}

func (h *wailsHost) FocusWindow(winName string) {
	if h.wm != nil {
		h.wm.FocusWindow(winName)
	}
}

func (h *wailsHost) FocusWindowForSession(sessionID string) string {
	if h.wm != nil {
		return h.wm.FocusWindowForSession(sessionID)
	}
	return ""
}

func (h *wailsHost) SetWindowTitle(winName, title string) {
	if h.wm != nil {
		h.wm.SetWindowTitle(winName, title)
	}
}

func (h *wailsHost) CloseWindow(winName string) {
	if h.wm != nil {
		h.wm.CloseWindow(winName)
	}
}

func (h *wailsHost) ShowAndFocusWindow() {
	if h.wm != nil {
		if w := h.wm.EnsureActiveOrMain(); w != nil {
			focusWindowAsync(w)
		}
	}
}

func (h *wailsHost) IsWindowFocused() bool {
	if h.wm == nil {
		return false
	}
	return h.wm.IsAnyWindowFocused()
}

func (h *wailsHost) activeWindow() *application.WebviewWindow {
	if h.wm == nil {
		return nil
	}
	return h.wm.ActiveWindow()
}

func (h *wailsHost) PickDirectory(title, button string) (string, error) {
	if h.app == nil {
		return "", errors.New("application not initialized")
	}
	dlg := h.app.Dialog.OpenFile().
		SetTitle(title).
		SetButtonText(button).
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true)
	if w := h.activeWindow(); w != nil {
		dlg.AttachToWindow(w)
	}
	// Wails v3.1.0 reports a cancelled chooser as ("", nil), so any error here
	// is a real failure (dialog could not open) that the UI must surface.
	path, err := dlg.PromptForSingleSelection()
	if err != nil {
		return "", fmt.Errorf("open directory chooser: %w", err)
	}
	return strings.TrimSpace(path), nil
}

func (h *wailsHost) PickImageFiles() ([]string, error) {
	if h.app == nil {
		return nil, errors.New("application not initialized")
	}
	dlg := h.app.Dialog.OpenFile().
		SetTitle("Attach Images").
		SetButtonText("Attach").
		CanChooseDirectories(false).
		CanChooseFiles(true).
		AddFilter("Images (PNG, JPEG, WebP, GIF)", "*.png;*.jpg;*.jpeg;*.webp;*.gif")
	if w := h.activeWindow(); w != nil {
		dlg.AttachToWindow(w)
	}
	// A cancelled chooser returns (nil, nil); see PickDirectory.
	paths, err := dlg.PromptForMultipleSelection()
	if err != nil {
		return nil, fmt.Errorf("open image chooser: %w", err)
	}
	return paths, nil
}

func (h *wailsHost) PickAttachFiles() ([]string, error) {
	if h.app == nil {
		return nil, errors.New("application not initialized")
	}
	dlg := h.app.Dialog.OpenFile().
		SetTitle("Attach Files").
		SetButtonText("Attach").
		CanChooseDirectories(false).
		CanChooseFiles(true)
	if w := h.activeWindow(); w != nil {
		dlg.AttachToWindow(w)
	}
	// A cancelled chooser returns (nil, nil); see PickDirectory.
	paths, err := dlg.PromptForMultipleSelection()
	if err != nil {
		return nil, fmt.Errorf("open attachment chooser: %w", err)
	}
	return paths, nil
}

func (h *wailsHost) PickTextFile(title, button string) (string, error) {
	if h.app == nil {
		return "", errors.New("application not initialized")
	}
	dlg := h.app.Dialog.OpenFile().
		SetTitle(title).
		SetButtonText(button).
		CanChooseDirectories(false).
		CanChooseFiles(true).
		AddFilter("Markdown or text", "*.md;*.markdown;*.txt")
	if w := h.activeWindow(); w != nil {
		dlg.AttachToWindow(w)
	}
	// A cancelled chooser returns ("", nil); see PickDirectory.
	path, err := dlg.PromptForSingleSelection()
	if err != nil {
		return "", fmt.Errorf("open file chooser: %w", err)
	}
	return strings.TrimSpace(path), nil
}

func (h *wailsHost) SaveFileDialog(title, defaultFilename string) (string, error) {
	if h.app == nil {
		return "", errors.New("application not initialized")
	}
	dlg := h.app.Dialog.SaveFile().
		SetMessage(title).
		SetButtonText("Save").
		SetFilename(defaultFilename).
		CanCreateDirectories(true)
	if w := h.activeWindow(); w != nil {
		dlg.AttachToWindow(w)
	}
	path, err := dlg.PromptForSingleSelection()
	if err != nil {
		return "", fmt.Errorf("open save dialog: %w", err)
	}
	return strings.TrimSpace(path), nil
}

func (h *wailsHost) RevealInFileManager(absPath string) error {
	if h.app == nil {
		return errors.New("application not initialized")
	}
	return h.app.Env.OpenFileManager(absPath, true)
}

func (h *wailsHost) OpenInDefaultApp(absPath string) error {
	if h.app == nil {
		return errors.New("application not initialized")
	}
	return h.app.Browser.OpenFile(absPath)
}

func (h *wailsHost) OpenURL(rawURL string) error {
	if h.app == nil {
		return errors.New("application not initialized")
	}
	return h.app.Browser.OpenURL(rawURL)
}

func (h *wailsHost) SetClipboardText(text string) error {
	if h.app == nil {
		return errors.New("application not initialized")
	}
	if !h.app.Clipboard.SetText(text) {
		return errors.New("clipboard write failed")
	}
	return nil
}

func (h *wailsHost) RequestNotificationAuth() (bool, error) {
	if h.notifSvc == nil {
		return false, errors.New("notification service unavailable")
	}
	granted, err := h.notifSvc.RequestNotificationAuthorization()
	if err != nil {
		slog.Warn("desktop notification authorization failed", slog.Any("error", err))
		return false, fmt.Errorf("request notification authorization: %w", err)
	}
	if !granted {
		slog.Info("desktop notification authorization denied")
	}
	return granted, nil
}

func (h *wailsHost) SendNotification(id, title, body, sessionID string) error {
	if h.notifSvc == nil {
		return errors.New("notification service unavailable")
	}
	err := h.notifSvc.SendNotification(notifications.NotificationOptions{
		ID:    id,
		Title: title,
		Body:  body,
		Data: map[string]any{
			"sessionId":     sessionID,
			"interactionId": id,
		},
	})
	if err != nil {
		slog.Warn("desktop send notification failed",
			slog.String("interaction_id", id),
			slog.Any("error", err),
		)
		return fmt.Errorf("send notification: %w", err)
	}
	return nil
}

func (h *wailsHost) RemoveNotification(id string) {
	if h.notifSvc == nil {
		return
	}
	if err := h.notifSvc.RemoveNotification(id); err != nil {
		slog.Debug("desktop remove notification failed",
			slog.String("interaction_id", id),
			slog.Any("error", err),
		)
	}
}

func (h *wailsHost) UpdateTrayPending(count int) {
	if h.updateTray != nil {
		h.updateTray(count)
	}
	h.enqueueAttention(count, true, false)
}

func (h *wailsHost) RequestUserAttention() {
	h.enqueueAttention(0, false, true)
}

// enqueueAttention serializes Dock/taskbar badge updates and window attention
// bounces onto a single non-UI Go goroutine. Wails' macOS cgo dock backend
// calls dispatch_sync(dispatch_get_main_queue(), ...) directly, so invoking it
// from inside application.InvokeAsync on the main thread would deadlock.
func (h *wailsHost) enqueueAttention(badge int, updateBadge, flash bool) {
	if h.dockSvc == nil && h.wm == nil {
		return
	}
	h.attentionMu.Lock()
	if updateBadge && h.dockSvc != nil {
		h.desiredBadge = badge
		h.badgeDirty = true
	}
	if flash && h.wm != nil {
		h.wantFlash = true
	}
	if h.attentionBusy || (!h.badgeDirty && !h.wantFlash) {
		h.attentionMu.Unlock()
		return
	}
	h.attentionBusy = true
	h.attentionMu.Unlock()

	go h.drainAttention()
}

func (h *wailsHost) drainAttention() {
	for {
		h.attentionMu.Lock()
		doBadge := h.badgeDirty
		targetBadge := h.desiredBadge
		h.badgeDirty = false
		doFlash := h.wantFlash
		h.wantFlash = false
		h.attentionMu.Unlock()

		if doBadge && h.dockSvc != nil {
			var err error
			if targetBadge > 0 {
				err = h.dockSvc.SetBadge(strconv.Itoa(targetBadge))
			} else {
				// RemoveBadge clears the Dock/taskbar overlay; SetBadge("")
				// renders an indeterminate dot in Wails v3.
				err = h.dockSvc.RemoveBadge()
			}
			if err != nil {
				slog.Warn("desktop dock badge update failed",
					slog.Int("count", targetBadge),
					slog.Any("error", err),
				)
			}
		}
		if doFlash {
			if w := h.activeWindow(); w != nil {
				w.Flash(true)
			}
		}

		h.attentionMu.Lock()
		if !h.badgeDirty && !h.wantFlash {
			h.attentionBusy = false
			h.attentionMu.Unlock()
			return
		}
		h.attentionMu.Unlock()
	}
}
