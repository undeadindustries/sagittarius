package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

// wailsHost adapts the Wails v3 App, WebviewWindow, SystemTray, and
// NotificationService to bridge.Host.
type wailsHost struct {
	app        *application.App
	window     *application.WebviewWindow
	notifSvc   *notifications.NotificationService
	updateTray func(pendingCount int)
}

var _ bridge.Host = (*wailsHost)(nil)

func (h *wailsHost) EmitEvent(name string, data any) {
	if h.app != nil {
		h.app.Event.Emit(name, data)
	}
}

func (h *wailsHost) ShowAndFocusWindow() {
	if h.window != nil {
		application.InvokeAsync(func() {
			h.window.Show()
			h.window.Focus()
		})
	}
}

func (h *wailsHost) IsWindowFocused() bool {
	if h.window == nil {
		return false
	}
	return h.window.IsFocused()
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
	if h.window != nil {
		dlg.AttachToWindow(h.window)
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
	if h.window != nil {
		dlg.AttachToWindow(h.window)
	}
	// A cancelled chooser returns (nil, nil); see PickDirectory.
	paths, err := dlg.PromptForMultipleSelection()
	if err != nil {
		return nil, fmt.Errorf("open image chooser: %w", err)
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
	if h.window != nil {
		dlg.AttachToWindow(h.window)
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
	if h.window != nil {
		dlg.AttachToWindow(h.window)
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
		return false, nil
	}
	return h.notifSvc.RequestNotificationAuthorization()
}

func (h *wailsHost) SendNotification(id, title, body, sessionID string) {
	if h.notifSvc == nil {
		return
	}
	_ = h.notifSvc.SendNotification(notifications.NotificationOptions{
		ID:    id,
		Title: title,
		Body:  body,
		Data: map[string]any{
			"sessionId":     sessionID,
			"interactionId": id,
		},
	})
}

func (h *wailsHost) RemoveNotification(id string) {
	if h.notifSvc != nil {
		_ = h.notifSvc.RemoveNotification(id)
	}
}

func (h *wailsHost) UpdateTrayPending(count int) {
	if h.updateTray != nil {
		h.updateTray(count)
	}
}
