package bridge

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// DefaultWindowName is the canonical name of the combined All-Projects window
// and the fallback window name for single-window hosts and unit tests.
const DefaultWindowName = "main"

// WindowKind distinguishes the combined All-Projects window from scoped
// single-project or single-chat windows.
type WindowKind string

const (
	WindowKindAll     WindowKind = "all"
	WindowKindProject WindowKind = "project"
	WindowKindChat    WindowKind = "chat"
)

// ParseWindowKind normalizes raw window-kind flags into a known WindowKind.
func ParseWindowKind(raw string) (WindowKind, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(WindowKindAll):
		return WindowKindAll, true
	case string(WindowKindProject):
		return WindowKindProject, true
	case string(WindowKindChat):
		return WindowKindChat, true
	default:
		return "", false
	}
}

// WindowSpec describes the scope of one open desktop window.
type WindowSpec struct {
	Name      string     `json:"name"`
	Kind      WindowKind `json:"kind"`
	HostID    string     `json:"hostId,omitempty"`
	Root      string     `json:"root,omitempty"`
	SessionID string     `json:"sessionId,omitempty"`
}

// OpenWindowParams requests opening (or focusing an existing matching) desktop
// window from either a WebView action or a CLI second-instance hand-off.
type OpenWindowParams struct {
	Kind      WindowKind `json:"kind"`
	HostID    string     `json:"hostId,omitempty"`
	Root      string     `json:"root,omitempty"`
	SessionID string     `json:"sessionId,omitempty"`
	Title     string     `json:"title,omitempty"`
}

// MultiWindowHost is an optional interface implemented by native Host shells
// that manage multiple WebviewWindows (such as desktop/window_manager.go).
// Single-window hosts and legacy test mocks fall back cleanly to the single
// DefaultWindowName window via Host.EmitEvent and Host.ShowAndFocusWindow.
type MultiWindowHost interface {
	WindowNameFromContext(ctx context.Context) string
	EmitWindowEvent(winName, name string, data any)
	OpenOrFocusWindow(params OpenWindowParams) (WindowSpec, error)
	FocusWindow(winName string)
	FocusWindowForSession(sessionID string) string
	SetWindowTitle(winName, title string)
	CloseWindow(winName string)
}

// windowSlot holds the independent daemon connection, backoff state, attached
// session set, dirty-editor count, and Hot Exit workspace claims for one open
// desktop window. Giving each window its own Unix-socket client isolates
// session/detach, fs/watch, terminal/*, and lsp/* teardown when any window closes.
type windowSlot struct {
	name string
	spec WindowSpec

	cli             *client.Client
	initRes         *protocol.InitializeResult
	unsubEvents     func()
	dialing         chan struct{}
	gen             uint64
	dialFailures    int
	lastDialErr     error
	nextDialAt      time.Time
	connectedBefore bool

	attachedSessions map[string]struct{}
	unsavedEditors   int
	allowClose       bool
	hotExitClaims    map[string]struct{}
}

func newWindowSlot(name string, spec WindowSpec) *windowSlot {
	if name == "" {
		name = DefaultWindowName
	}
	if spec.Name == "" {
		spec.Name = name
	}
	if spec.Kind == "" {
		spec.Kind = WindowKindAll
	}
	return &windowSlot{
		name:             name,
		spec:             spec,
		attachedSessions: make(map[string]struct{}),
		hotExitClaims:    make(map[string]struct{}),
	}
}

func (s *Service) windowName(ctx context.Context) string {
	s.mu.Lock()
	h := s.host
	s.mu.Unlock()
	if mw, ok := h.(MultiWindowHost); ok && ctx != nil {
		if name := strings.TrimSpace(mw.WindowNameFromContext(ctx)); name != "" {
			return name
		}
	}
	return DefaultWindowName
}

// slotLocked returns (creating if needed) the windowSlot for winName.
// Caller must hold s.mu.
func (s *Service) slotLocked(winName string) *windowSlot {
	if strings.TrimSpace(winName) == "" {
		winName = DefaultWindowName
	}
	if s.slots == nil {
		s.slots = make(map[string]*windowSlot)
	}
	slot, ok := s.slots[winName]
	if !ok {
		slot = newWindowSlot(winName, WindowSpec{Name: winName, Kind: WindowKindAll})
		s.slots[winName] = slot
	}
	return slot
}

func (s *Service) emitToWindow(winName, name string, data any) {
	s.mu.Lock()
	h := s.host
	s.mu.Unlock()
	if h == nil {
		return
	}
	if mw, ok := h.(MultiWindowHost); ok {
		mw.EmitWindowEvent(winName, name, data)
		return
	}
	h.EmitEvent(name, data)
}

func (s *Service) emitBroadcast(name string, data any) {
	s.mu.Lock()
	h := s.host
	s.mu.Unlock()
	if h == nil {
		return
	}
	h.EmitEvent(name, data)
}

// RegisterWindowSpec records the WindowSpec for a newly created native window
// so Bootstrap(ctx) returns its exact scope and initial target.
func (h *ShellHooks) RegisterWindowSpec(spec WindowSpec) {
	h.svc.registerWindowSpec(spec)
}

// CloseWindow tears down one window's daemon connection, Hot Exit claims, and
// unsaved-editor tracking without disturbing any other open window or active
// daemon turn.
func (h *ShellHooks) CloseWindow(winName string) error {
	return h.svc.closeWindow(winName)
}

// CheckCanCloseWindowOrEmitPrompt returns true when winName has no unsaved
// editor buffers (or AllowCloseWindow/AllowForceQuit was called). Otherwise it
// focuses winName, emits EventConfirmCloseWindow to winName, and returns false.
func (h *ShellHooks) CheckCanCloseWindowOrEmitPrompt(winName string) bool {
	return h.svc.checkCanCloseWindowOrEmitPrompt(winName)
}

// HandleFilesDroppedForWindow routes native OS dropped files to winName.
func (h *ShellHooks) HandleFilesDroppedForWindow(winName string, rawPaths []string, targetRel string) string {
	return h.svc.handleFilesDroppedForWindow(winName, rawPaths, targetRel)
}

// HandlePromptAttachmentsDroppedForWindow routes native OS prompt attachment
// drops to winName.
func (h *ShellHooks) HandlePromptAttachmentsDroppedForWindow(winName string, rawPaths []string) {
	h.svc.handlePromptAttachmentsDroppedForWindow(winName, rawPaths)
}

func (s *Service) registerWindowSpec(spec WindowSpec) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = DefaultWindowName
	}
	spec.Name = name
	if spec.Kind == "" {
		spec.Kind = WindowKindAll
	}
	s.mu.Lock()
	slot := s.slotLocked(name)
	slot.spec = spec
	slot.allowClose = false
	s.mu.Unlock()
}

func (s *Service) closeWindow(winName string) error {
	if strings.TrimSpace(winName) == "" {
		winName = DefaultWindowName
	}
	s.mu.Lock()
	slot, ok := s.slots[winName]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	delete(s.slots, winName)
	slot.gen++
	detached := s.detachSlotClientLocked(slot, false)
	detachedSessions := make([]string, 0, len(slot.attachedSessions))
	for sid := range slot.attachedSessions {
		detachedSessions = append(detachedSessions, sid)
	}

	// When the last open window closes while sessions are still attached (e.g.
	// macOS tray mode), promote its daemon connection to a headless tray
	// monitor so background approval requests still trigger the tray badge and
	// OS notifications instead of silently stalling.
	var prevTray detachedConn
	promotedToTray := false
	if len(s.slots) == 0 && !s.closed && detached.cli != nil && len(detachedSessions) > 0 {
		prevTray = s.detachTrayClientLocked()
		s.trayCli = detached.cli
		s.trayUnsub = s.trayCli.OnEvent(s.onTrayDaemonEvent)
		s.traySessions = make(map[string]struct{}, len(detachedSessions))
		for _, sid := range detachedSessions {
			s.traySessions[sid] = struct{}{}
		}
		promotedToTray = true
	}

	clear(slot.attachedSessions)
	clear(slot.hotExitClaims)
	totalUnsaved := 0
	for _, sl := range s.slots {
		totalUnsaved += sl.unsavedEditors
	}
	s.mu.Unlock()
	s.unsavedEditors.Store(int32(totalUnsaved))

	if promotedToTray {
		if detached.unsub != nil {
			detached.unsub()
		}
		closeDetachedClient(prevTray.cli, prevTray.unsub)
		return nil
	}
	closeDetachedClient(detached.cli, detached.unsub)
	for _, sid := range detachedSessions {
		s.clearSessionApprovalsIfUnattached(sid)
	}
	return nil
}

// sessionAttachedInAnyWindowLocked reports whether any open windowSlot (or the
// headless tray monitor) is still attached to sessionID. Caller must hold s.mu.
func (s *Service) sessionAttachedInAnyWindowLocked(sessionID string) bool {
	if _, ok := s.traySessions[sessionID]; ok {
		return true
	}
	for _, slot := range s.slots {
		if _, ok := slot.attachedSessions[sessionID]; ok {
			return true
		}
	}
	return false
}

func (s *Service) clearSessionApprovalsIfUnattached(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	stillAttached := s.sessionAttachedInAnyWindowLocked(sessionID)
	s.mu.Unlock()
	if !stillAttached {
		s.clearSessionApprovals(sessionID)
	}
}

// OpenWindow opens a new scoped desktop window (or focuses an existing matching
// window) for the requested kind, workspace, or session.
func (s *Service) OpenWindow(_ context.Context, params OpenWindowParams) (*WindowSpec, error) {
	if params.Kind == "" {
		params.Kind = WindowKindAll
	}
	s.mu.Lock()
	h := s.host
	s.mu.Unlock()
	mw, ok := h.(MultiWindowHost)
	if !ok || mw == nil {
		return nil, errors.New("multi-window host is unavailable")
	}
	spec, err := mw.OpenOrFocusWindow(params)
	if err != nil {
		return nil, err
	}
	return &spec, nil
}

// SetWindowTitle updates the calling window's native OS title bar.
func (s *Service) SetWindowTitle(ctx context.Context, title string) {
	winName := s.windowName(ctx)
	s.mu.Lock()
	h := s.host
	s.mu.Unlock()
	if mw, ok := h.(MultiWindowHost); ok && mw != nil {
		mw.SetWindowTitle(winName, title)
	}
}

// AllowCloseWindow permits the next WindowClosing hook on the calling window
// after the user confirms discarding or backing up unsaved editor changes.
func (s *Service) AllowCloseWindow(ctx context.Context) {
	winName := s.windowName(ctx)
	s.mu.Lock()
	slot := s.slotLocked(winName)
	slot.allowClose = true
	s.mu.Unlock()
}

// CloseCurrentWindow closes only the calling native window (without quitting
// the app when other windows remain open).
func (s *Service) CloseCurrentWindow(ctx context.Context) {
	winName := s.windowName(ctx)
	s.mu.Lock()
	slot := s.slotLocked(winName)
	slot.allowClose = true
	h := s.host
	s.mu.Unlock()
	if mw, ok := h.(MultiWindowHost); ok && mw != nil {
		mw.CloseWindow(winName)
	}
}

// ClaimHotExitWorkspace claims Hot Exit backup restoration for wsKey on the
// calling window, returning false if another currently open window already
// hydrated wsKey so untitled/dirty backups are never duplicated across windows.
func (s *Service) ClaimHotExitWorkspace(ctx context.Context, wsKey string) bool {
	key := strings.TrimSpace(wsKey)
	if key == "" {
		return false
	}
	winName := s.windowName(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, slot := range s.slots {
		if name == winName {
			continue
		}
		if _, claimed := slot.hotExitClaims[key]; claimed {
			return false
		}
	}
	slot := s.slotLocked(winName)
	slot.hotExitClaims[key] = struct{}{}
	return true
}

func (s *Service) checkCanCloseWindowOrEmitPrompt(winName string) bool {
	if s.forceQuit.Load() {
		return true
	}
	s.mu.Lock()
	slot := s.slotLocked(winName)
	if slot.allowClose || slot.unsavedEditors <= 0 {
		s.mu.Unlock()
		return true
	}
	count := slot.unsavedEditors
	h := s.host
	s.mu.Unlock()

	if h != nil {
		if mw, ok := h.(MultiWindowHost); ok {
			mw.FocusWindow(winName)
			mw.EmitWindowEvent(winName, EventConfirmCloseWindow, map[string]int{"count": count})
		} else {
			h.ShowAndFocusWindow()
			h.EmitEvent(EventConfirmUnsavedQuit, map[string]int{"count": count})
		}
	}
	return false
}
