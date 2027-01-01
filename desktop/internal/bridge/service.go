// Package bridge implements the Wails-bound Protocol v2 client service for the
// Sagittarius desktop UI. It has zero Wails or cgo imports so its event,
// notification-gating, and approval-badge state machines can be unit-tested
// directly against in-memory JSON-RPC streams.
package bridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// Event names emitted from Go to the WebView frontend.
const (
	EventDaemonNotification = "sagittarius:event"
	EventLaunchHandOff      = "sagittarius:handoff"
	EventMenuAction         = "sagittarius:menu"
	// EventDaemonReconnected fires after a lost daemon connection is re-established
	// so the frontend can resync attached sessions it may have missed events for.
	EventDaemonReconnected = "sagittarius:reconnected"
	// EventConfirmUnsavedQuit fires when the user attempts to quit the app
	// while one or more editor buffers have unsaved changes.
	EventConfirmUnsavedQuit = "sagittarius:confirm-quit"
	// EventConfirmCloseWindow fires when the user attempts to close a single
	// window that holds unsaved editor buffers.
	EventConfirmCloseWindow = "sagittarius:confirm-close-window"
	// EventListsChanged notifies all open windows to refresh their sidebar
	// project/session lists after any window mutates projects or chats.
	EventListsChanged = "sagittarius:lists-changed"
	// EventFilesDropped fires when OS files/folders are dropped onto a
	// `[data-file-drop-target]` element carrying `data-fs-path`.
	EventFilesDropped = "sagittarius:files-dropped"
	// EventPromptAttachmentsDropped fires when OS files are dropped onto a
	// `[data-file-drop-target]` element carrying `data-attach-drop="true"`.
	EventPromptAttachmentsDropped = "sagittarius:prompt-attachments-dropped"
	// EventUploadProgress streams byte/file progress for active staged drops.
	EventUploadProgress = "sagittarius:upload-progress"
	// EventNotificationWarning fires at most once when OS notification delivery
	// fails after startup, so the UI can warn the user instead of failing silently.
	EventNotificationWarning = "sagittarius:notification-warning"
)

// LaunchFlags holds startup arguments passed by internal/launcher.LaunchDesktop
// or a direct CLI invocation of the desktop binary.
type LaunchFlags struct {
	SocketPath     string     `json:"socketPath,omitempty"`
	SessionID      string     `json:"sessionId,omitempty"`
	WorkDir        string     `json:"workDir,omitempty"`
	HostID         string     `json:"hostId,omitempty"`
	NewWindow      bool       `json:"newWindow,omitempty"`
	WindowKind     WindowKind `json:"windowKind,omitempty"`
	SmokeBootstrap bool       `json:"-"`
}

// macOS-injected launch arguments that are not ours to parse.
const (
	macPSNArgPrefix         = "-psn_"
	macDocRevisionsDebugArg = "-NSDocumentRevisionsDebugMode"
)

// LaunchUsage lists the only arguments the desktop binary accepts. It is
// printed when ParseLaunchFlags rejects an invocation.
const LaunchUsage = "usage: Sagittarius [--socket PATH] [--session ID] [--cwd DIR] [--host ID] [--new-window] [--window-kind all|project|chat]"

// ParseLaunchFlags parses --socket, --session, and --cwd while ignoring macOS
// LaunchServices process-serial-number arguments (-psn_*) and Xcode's
// "-NSDocumentRevisionsDebugMode YES" pair.
//
// Parsing is strict on purpose: unknown flags and positional arguments are
// errors. The desktop binary used to ignore them, so when it was mistakenly
// exec'd as `<app> daemon --socket ...` it booted another GUI that handed off
// to the first instance and spawned again, an unbounded process storm. The
// caller must exit non-zero on error before creating the Wails application.
func ParseLaunchFlags(args []string) (LaunchFlags, error) {
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, macPSNArgPrefix):
			continue
		case a == macDocRevisionsDebugArg:
			i++ // skip its YES/NO value too
			continue
		case strings.HasPrefix(a, macDocRevisionsDebugArg+"="):
			continue
		}
		filtered = append(filtered, a)
	}

	var out LaunchFlags
	var rawKind string
	fs := flag.NewFlagSet("sagittarius-desktop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&out.SocketPath, "socket", "", "daemon Unix socket path")
	fs.StringVar(&out.SessionID, "session", "", "initial session ID to attach")
	fs.StringVar(&out.WorkDir, "cwd", "", "initial workspace root")
	fs.StringVar(&out.HostID, "host", "", "initial remote SSH host ID")
	fs.BoolVar(&out.NewWindow, "new-window", false, "open target project or chat in its own window")
	fs.StringVar(&rawKind, "window-kind", "", "scoped window layout: all|project|chat")
	fs.BoolVar(&out.SmokeBootstrap, "smoke-bootstrap", false, "verify daemon bootstrap/attach and exit")
	if err := fs.Parse(filtered); err != nil {
		return LaunchFlags{}, fmt.Errorf("parse desktop launch flags: %w", err)
	}
	if fs.NArg() > 0 {
		return LaunchFlags{}, fmt.Errorf("unexpected argument %q: the desktop app does not take subcommands", fs.Arg(0))
	}
	if rawKind != "" {
		parsedKind, ok := ParseWindowKind(rawKind)
		if !ok {
			return LaunchFlags{}, fmt.Errorf("invalid --window-kind %q (use: all|project|chat)", rawKind)
		}
		out.WindowKind = parsedKind
	}

	out.SocketPath = strings.TrimSpace(out.SocketPath)
	out.SessionID = strings.TrimSpace(out.SessionID)
	out.WorkDir = strings.TrimSpace(out.WorkDir)
	out.HostID = strings.TrimSpace(out.HostID)
	return out, nil
}

// ToAdditionalData encodes f for Wails SingleInstanceOptions hand-off.
func (f LaunchFlags) ToAdditionalData() map[string]string {
	m := map[string]string{}
	if f.SocketPath != "" {
		m["socket"] = f.SocketPath
	}
	if f.SessionID != "" {
		m["session"] = f.SessionID
	}
	if f.WorkDir != "" {
		m["cwd"] = f.WorkDir
	}
	if f.HostID != "" {
		m["host"] = f.HostID
	}
	if f.NewWindow {
		m["newWindow"] = "1"
	}
	if f.WindowKind != "" {
		m["windowKind"] = string(f.WindowKind)
	}
	return m
}

// LaunchFlagsFromSecondInstance extracts LaunchFlags from Wails single-instance
// IPC data. Wails passes the second process's full os.Args (argv[0] included),
// so it is stripped before parsing; unparseable args are ignored in favour of
// AdditionalData. There is deliberately no working-directory fallback: a
// Finder or Dock re-open arrives with cwd "/" and must only focus the window,
// never open "/" as a project.
func LaunchFlagsFromSecondInstance(args []string, data map[string]string) LaunchFlags {
	var parsed LaunchFlags
	if len(args) > 1 {
		if p, err := ParseLaunchFlags(args[1:]); err == nil {
			parsed = p
		}
	}
	parsed.SmokeBootstrap = false
	if v := strings.TrimSpace(data["socket"]); v != "" {
		parsed.SocketPath = v
	}
	if v := strings.TrimSpace(data["session"]); v != "" {
		parsed.SessionID = v
	}
	if v := strings.TrimSpace(data["cwd"]); v != "" {
		parsed.WorkDir = v
	}
	if v := strings.TrimSpace(data["host"]); v != "" {
		parsed.HostID = v
	}
	if data["newWindow"] == "1" {
		parsed.NewWindow = true
	}
	if v := strings.TrimSpace(data["windowKind"]); v != "" {
		if k, ok := ParseWindowKind(v); ok {
			parsed.WindowKind = k
		}
	}
	return parsed
}

// Host abstracts native OS window, dialog, clipboard, tray, and notification
// operations provided by the Wails shell.
type Host interface {
	EmitEvent(name string, data any)
	ShowAndFocusWindow()
	IsWindowFocused() bool
	PickDirectory(title, button string) (string, error)
	PickImageFiles() ([]string, error)
	PickAttachFiles() ([]string, error)
	// PickTextFile opens a single-file chooser for Markdown or text; a
	// cancelled chooser returns ("", nil).
	PickTextFile(title, button string) (string, error)
	// SaveFileDialog opens a native Save dialog seeded with defaultFilename; a
	// cancelled chooser returns ("", nil).
	SaveFileDialog(title, defaultFilename string) (string, error)
	// RevealInFileManager highlights absPath in Finder / Explorer / file manager.
	RevealInFileManager(absPath string) error
	// OpenInDefaultApp opens absPath using OS file associations.
	OpenInDefaultApp(absPath string) error
	// OpenURL opens an validated http(s) URL in the user's default browser.
	OpenURL(rawURL string) error
	SetClipboardText(text string) error
	RequestNotificationAuth() (bool, error)
	SendNotification(id, title, body, sessionID string) error
	RemoveNotification(id string)
	UpdateTrayPending(count int)
	RequestUserAttention()
}

// BootstrapResult returns the initial daemon handshake, project/session lists,
// persisted desktop UI state, and CLI hand-off flags when the frontend boots.
type BootstrapResult struct {
	Init               protocol.InitializeResult `json:"init"`
	Projects           []protocol.ProjectRef     `json:"projects"`
	Sessions           []protocol.SessionSummary `json:"sessions"`
	RemoteHosts        []protocol.RemoteHostItem `json:"remoteHosts,omitempty"`
	SSHAliases         []string                  `json:"sshAliases,omitempty"`
	InitialLaunch      LaunchFlags               `json:"initialLaunch"`
	PendingMenuActions []string                  `json:"pendingMenuActions,omitempty"`
	Window             WindowSpec                `json:"window"`
	ClientID           string                    `json:"clientId"`
	UIState            DesktopUIState            `json:"uiState"`
	UserHome           string                    `json:"userHome,omitempty"`
}

// Daemon connection tuning. Every frontend RPC funnels through ensureClient,
// so a failing dial must be shared (singleflight) and rate-limited (backoff);
// otherwise N parallel RPCs become N daemon spawns per refresh.
const (
	daemonDialTimeout  = 8 * time.Second
	dialBackoffInitial = time.Second
	dialBackoffMax     = 30 * time.Second
	// tempCloseBudget bounds how long Service.Close() waits while closing
	// tracked temporary sessions on app exit. The daemon's orphan grace timer
	// is the backstop if any close fails or exceeds this budget.
	tempCloseBudget = 3 * time.Second
)

// errServiceClosed is returned by RPCs issued after Close (app shutdown).
var errServiceClosed = errors.New("desktop bridge is shut down")

// dialFunc connects to (or starts) the daemon and completes initialize. It is
// a field so tests can substitute a counting fake for client.DialOrStartDaemon.
type dialFunc func(ctx context.Context, opts client.DialOptions) (*client.Client, *protocol.InitializeResult, error)

// Service is the Wails-bound Go service (`github.com/undeadindustries/sagittarius/desktop/internal/bridge.Service`)
// exposing Protocol v2 daemon operations and native OS pickers to the frontend.
type Service struct {
	version  string
	clientID string
	dial     dialFunc
	now      func() time.Time

	mu            sync.Mutex
	launchFlags   LaunchFlags
	socketPath    string
	host          Host
	slots         map[string]*windowSlot
	clientWindows map[string]string // Wails runtime clientId -> window name
	trayCli       *client.Client
	trayUnsub     func()
	traySessions  map[string]struct{}
	closed        bool
	tempSessions  map[string]struct{}

	// pendingMu guards pendingApprovals. Lock order: mu before pendingMu
	// (detachClientLocked nests them); never take mu while holding pendingMu.
	pendingMu        sync.Mutex
	pendingApprovals map[string]string // interactionId -> sessionId
	notifWarned      atomic.Bool

	uiStateMu      sync.Mutex
	mainUIBase     *DesktopUIState
	unsavedEditors atomic.Int32
	forceQuit      atomic.Bool

	hotExit        *hotExitStore
	composerDrafts *composerDraftStore

	transferMu sync.Mutex
	dropTokens map[string]*dropTokenEntry
	uploadJobs map[string]context.CancelFunc
}

// New constructs a Service seeded with initial CLI launch flags.
func New(launch LaunchFlags, version string) *Service {
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	s := &Service{
		version:          version,
		clientID:         fmt.Sprintf("desktop-%d", os.Getpid()),
		dial:             client.DialOrStartDaemon,
		now:              time.Now,
		launchFlags:      launch,
		socketPath:       launch.SocketPath,
		slots:            make(map[string]*windowSlot),
		clientWindows:    make(map[string]string),
		tempSessions:     make(map[string]struct{}),
		pendingApprovals: make(map[string]string),
	}
	s.hotExit = newHotExitStore(s.currentNow)
	s.composerDrafts = newComposerDraftStore(s.currentNow)
	return s
}

func (s *Service) currentNow() time.Time {
	s.mu.Lock()
	fn := s.now
	s.mu.Unlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

// ShellHooks exposes native OS lifecycle and file-drop callbacks to the Wails
// host shell (`desktop/main.go`) without exporting those methods on the
// WebView-bound *Service struct (AD-255).
type ShellHooks struct {
	svc *Service
}

// BindShell returns the native shell controller for svc. It is a package-level
// function rather than an exported *Service method so Wails reflection never
// exposes shell-only capabilities to WebView scripts.
func BindShell(svc *Service) *ShellHooks {
	return &ShellHooks{svc: svc}
}

// AttachHost wires the native OS Host implementation before Run().
func (h *ShellHooks) AttachHost(host Host) {
	h.svc.attachHost(host)
}

// Close closes tracked temporary sessions within a bounded 3-second budget and
// shuts down the underlying daemon connection on app exit.
func (h *ShellHooks) Close() error {
	return h.svc.closeService()
}

// HandleSecondInstance updates socket/launch state and notifies the frontend to
// open or focus the handed-off session.
func (h *ShellHooks) HandleSecondInstance(flags LaunchFlags) {
	h.svc.handleSecondInstance(flags)
}

// CheckCanCloseOrEmitPrompt returns true when no dirty editor buffers exist (or
// AllowForceQuit was called). Otherwise it focuses the window, emits
// EventConfirmUnsavedQuit to the frontend, and returns false to cancel closing.
func (h *ShellHooks) CheckCanCloseOrEmitPrompt() bool {
	return h.svc.checkCanCloseOrEmitPrompt()
}

// HandleFilesDropped inspects native OS dropped file paths, mints a short-lived
// random drop token, and emits EventFilesDropped to the frontend without
// exposing local filesystem paths to WebView scripts.
func (h *ShellHooks) HandleFilesDropped(rawPaths []string, targetRel string) string {
	return h.svc.handleFilesDropped(rawPaths, targetRel)
}

// PromptAttachmentsDroppedEvent delivers classified prompt attachment blocks
// (or a user-facing validation error) when OS files are dropped onto the
// composer or Attach dialog without exposing raw host paths to WebView JS.
type PromptAttachmentsDroppedEvent struct {
	Blocks []protocol.ContentBlock `json:"blocks,omitempty"`
	Error  string                  `json:"error,omitempty"`
}

// HandlePromptAttachmentsDropped classifies native OS files dropped onto a
// prompt attachment drop zone and emits EventPromptAttachmentsDropped.
func (h *ShellHooks) HandlePromptAttachmentsDropped(rawPaths []string) {
	h.svc.handlePromptAttachmentsDropped(rawPaths)
}

func (s *Service) handlePromptAttachmentsDropped(rawPaths []string) {
	s.handlePromptAttachmentsDroppedForWindow(DefaultWindowName, rawPaths)
}

func (s *Service) handlePromptAttachmentsDroppedForWindow(winName string, rawPaths []string) {
	if len(rawPaths) == 0 {
		return
	}
	blocks, err := ReadAttachmentBlocks(rawPaths)
	if err != nil {
		s.emitToWindow(winName, EventPromptAttachmentsDropped, PromptAttachmentsDroppedEvent{
			Error: err.Error(),
		})
		return
	}
	if len(blocks) == 0 {
		return
	}
	s.emitToWindow(winName, EventPromptAttachmentsDropped, PromptAttachmentsDroppedEvent{
		Blocks: blocks,
	})
}

func (s *Service) attachHost(h Host) {
	s.mu.Lock()
	s.host = h
	s.mu.Unlock()
}

func (s *Service) closeService() error {
	s.mu.Lock()
	s.closed = true
	detachedList := make([]detachedConn, 0, len(s.slots))
	for _, slot := range s.slots {
		slot.gen++
		d := s.detachSlotClientLocked(slot, false)
		if d.cli != nil || d.unsub != nil {
			detachedList = append(detachedList, d)
		}
		clear(slot.attachedSessions)
		clear(slot.hotExitClaims)
	}
	clear(s.slots)
	clear(s.clientWindows)
	if tray := s.detachTrayClientLocked(); tray.cli != nil || tray.unsub != nil {
		detachedList = append(detachedList, tray)
	}
	staleApprovals := s.dropAllApprovals()
	tempIDs := make([]string, 0, len(s.tempSessions))
	for id := range s.tempSessions {
		tempIDs = append(tempIDs, id)
	}
	clear(s.tempSessions)
	s.mu.Unlock()

	s.publishApprovalRemoval(staleApprovals)
	s.cancelAllUploads()

	var firstErr error
	for _, d := range detachedList {
		if d.unsub != nil {
			d.unsub()
		}
	}
	if len(detachedList) > 0 {
		closeCtx, cancel := context.WithTimeout(context.Background(), tempCloseBudget)
		var wg sync.WaitGroup
		var primaryCli *client.Client
		for _, d := range detachedList {
			if d.cli == nil {
				continue
			}
			if primaryCli == nil {
				primaryCli = d.cli
			}
			cli := d.cli
			wg.Go(func() {
				if _, err := cli.TerminalKillClient(closeCtx); err != nil && !client.IsRPCErrorCode(err, jsonrpc.ErrMethodNotFound) {
					slog.Warn("desktop: reap client terminals on exit failed", "error", err)
				}
			})
		}
		if primaryCli != nil {
			for _, id := range tempIDs {
				wg.Go(func() {
					if err := primaryCli.SessionClose(closeCtx, id); err != nil && !client.IsRPCErrorCode(err, protocol.ErrCodeUnknownSession) {
						slog.Warn("desktop: close temporary session on exit failed", "sessionId", id, "error", err)
					}
				})
			}
		}
		wg.Wait()
		cancel()
		for _, d := range detachedList {
			if d.cli != nil {
				if err := d.cli.Close(); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		}
	}
	return firstErr
}

func sameSocketTarget(a, b string) bool {
	resolve := func(raw string) string {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			return filepath.Clean(trimmed)
		}
		if def, err := client.DefaultSocketPath(); err == nil && def != "" {
			return filepath.Clean(def)
		}
		return ""
	}
	ra, rb := resolve(a), resolve(b)
	return ra != "" && ra == rb
}

func (s *Service) handleSecondInstance(flags LaunchFlags) {
	s.mu.Lock()
	var staleList []detachedConn
	var staleApprovals []string
	if flags.SocketPath != "" && !sameSocketTarget(flags.SocketPath, s.socketPath) {
		for _, slot := range s.slots {
			d := s.detachSlotClientLocked(slot, false)
			if d.cli != nil || d.unsub != nil {
				staleList = append(staleList, d)
			}
			slot.gen++
			s.resetSlotDialBackoffLocked(slot)
		}
		if tray := s.detachTrayClientLocked(); tray.cli != nil || tray.unsub != nil {
			staleList = append(staleList, tray)
		}
		staleApprovals = s.dropAllApprovals()
		s.socketPath = flags.SocketPath
	}
	s.launchFlags = flags
	host := s.host
	s.mu.Unlock()

	// Close old connections outside mu: Close does socket I/O.
	for _, d := range staleList {
		closeDetachedClient(d.cli, d.unsub)
	}
	s.publishApprovalRemoval(staleApprovals)

	if host == nil {
		return
	}
	if _, ok := host.(MultiWindowHost); ok {
		if flags.NewWindow {
			kind := flags.WindowKind
			if kind == "" || kind == WindowKindAll {
				if flags.SessionID != "" {
					kind = WindowKindChat
				} else {
					kind = WindowKindProject
				}
			}
			if _, err := s.OpenWindow(context.Background(), OpenWindowParams{
				Kind:      kind,
				HostID:    flags.HostID,
				Root:      flags.WorkDir,
				SessionID: flags.SessionID,
			}); err != nil {
				slog.Warn("desktop: second-instance open scoped window failed", "error", err)
			}
			return
		}
		// Dock / Finder re-open with no target: just focus an active window
		// (or open main if all windows were closed on macOS).
		if flags.SessionID == "" && flags.WorkDir == "" {
			host.ShowAndFocusWindow()
			return
		}
		if _, err := s.OpenWindow(context.Background(), OpenWindowParams{
			Kind:      WindowKindAll,
			HostID:    flags.HostID,
			Root:      flags.WorkDir,
			SessionID: flags.SessionID,
		}); err != nil {
			slog.Warn("desktop: second-instance open main window failed", "error", err)
		}
		return
	}

	host.ShowAndFocusWindow()
	s.deliverWindowLaunch(DefaultWindowName, flags)
}

// ensureClient returns the live daemon client for the calling window, dialing
// (and auto-spawning the daemon) only when that window has none. Concurrent
// callers in the same window share one in-flight dial, and failures back off
// exponentially (1s doubling to 30s).
func (s *Service) ensureClient(ctx context.Context) (*client.Client, *protocol.InitializeResult, error) {
	return s.ensureClientForWindow(ctx, s.windowName(ctx))
}

func (s *Service) ensureClientForWindow(ctx context.Context, winName string) (*client.Client, *protocol.InitializeResult, error) {
	winName = normalizeWindowName(winName)
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, nil, errServiceClosed
		}
		slot := s.slotLocked(winName)
		if slot.cli != nil {
			select {
			case <-slot.cli.Done():
				stale := s.detachSlotClientLocked(slot, true)
				s.mu.Unlock()
				s.closeDetached(stale)
				continue
			default:
				cli, initRes := slot.cli, slot.initRes
				s.mu.Unlock()
				return cli, initRes, nil
			}
		}
		if wait := slot.dialing; wait != nil {
			s.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, nil, fmt.Errorf("wait for daemon connection: %w", ctx.Err())
			}
		}
		if now := s.now(); now.Before(slot.nextDialAt) {
			retryIn := slot.nextDialAt.Sub(now).Round(100 * time.Millisecond)
			lastErr := slot.lastDialErr
			s.mu.Unlock()
			return nil, nil, fmt.Errorf("daemon unavailable; retrying in %s: %w", retryIn, lastErr)
		}

		done := make(chan struct{})
		slot.dialing = done
		gen := slot.gen
		sockPath := s.socketPath
		preserveLive := s.launchFlags.SessionID != "" || slot.spec.SessionID != ""
		s.mu.Unlock()

		cli, initRes, err := s.dialDaemon(sockPath, preserveLive)

		s.mu.Lock()
		slot.dialing = nil
		close(done)
		if gen != slot.gen || s.closed {
			s.mu.Unlock()
			if cli != nil {
				_ = cli.Close()
			}
			continue
		}
		if err != nil {
			slot.dialFailures++
			slot.lastDialErr = err
			slot.nextDialAt = s.now().Add(dialBackoff(slot.dialFailures))
			s.mu.Unlock()
			return nil, nil, fmt.Errorf("connect to sagittarius daemon: %w", err)
		}
		reconnected := slot.connectedBefore
		s.installSlotClientLocked(slot, cli, initRes)
		s.resetSlotDialBackoffLocked(slot)
		s.mu.Unlock()

		if reconnected {
			s.emitToWindow(winName, EventDaemonReconnected, initRes)
		}
		return cli, initRes, nil
	}
}

// dialDaemon runs one dial on a context detached from the caller: the result
// is shared by every waiter, so one frontend RPC cancelling must not abort the
// connection the others are waiting on.
func (s *Service) dialDaemon(sockPath string, preserveLiveSession bool) (*client.Client, *protocol.InitializeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), daemonDialTimeout)
	defer cancel()
	return s.dial(ctx, client.DialOptions{
		SocketPath:          sockPath,
		ClientName:          "sagittarius-desktop",
		ClientVersion:       s.version,
		AutoSpawn:           true,
		PreserveLiveSession: preserveLiveSession,
		Timeout:             daemonDialTimeout,
	})
}

// dialBackoff returns the wait after the n-th consecutive failed dial.
func dialBackoff(failures int) time.Duration {
	d := dialBackoffInitial
	for i := 1; i < failures && d < dialBackoffMax; i++ {
		d *= 2
	}
	return min(d, dialBackoffMax)
}

// installClientLocked makes cli the active connection on DefaultWindowName
// (used by single-window unit tests). Caller holds s.mu.
func (s *Service) installClientLocked(cli *client.Client, initRes *protocol.InitializeResult) {
	s.installSlotClientLocked(s.slotLocked(DefaultWindowName), cli, initRes)
}

func (s *Service) installSlotClientLocked(slot *windowSlot, cli *client.Client, initRes *protocol.InitializeResult) {
	slot.cli = cli
	slot.initRes = initRes
	winName := slot.name
	slot.unsubEvents = cli.OnEvent(func(ev protocol.Event) {
		s.onDaemonEventForWindow(winName, ev)
	})
	slot.connectedBefore = true
}

// detachedConn is a connection removed by detachClientLocked, along with the
// approval prompts that were tracked through it. The caller finishes the
// teardown with closeDetached after releasing s.mu.
type detachedConn struct {
	cli            *client.Client
	unsub          func()
	staleApprovals []string // interaction IDs dropped with the connection
}

func (s *Service) detachClientLocked() detachedConn {
	return s.detachSlotClientLocked(s.slotLocked(DefaultWindowName), true)
}

func (s *Service) detachSlotClientLocked(slot *windowSlot, pruneOrphanApprovals bool) detachedConn {
	d := detachedConn{cli: slot.cli, unsub: slot.unsubEvents}
	slot.cli, slot.initRes, slot.unsubEvents = nil, nil, nil
	if d.cli != nil && pruneOrphanApprovals {
		hasOtherConn := false
		for _, other := range s.slots {
			if other != slot && other.cli != nil {
				hasOtherConn = true
				break
			}
		}
		if !hasOtherConn {
			d.staleApprovals = s.dropAllApprovals()
		}
	}
	return d
}

// closeDetached finishes tearing down a connection returned by
// detachClientLocked: it unsubscribes, closes the socket, and clears the tray
// badge and notifications of the dropped approvals. Must be called without
// s.mu held.
func (s *Service) closeDetached(d detachedConn) {
	closeDetachedClient(d.cli, d.unsub)
	s.publishApprovalRemoval(d.staleApprovals)
}

func (s *Service) resetSlotDialBackoffLocked(slot *windowSlot) {
	slot.dialFailures = 0
	slot.lastDialErr = nil
	slot.nextDialAt = time.Time{}
}

// closeDetachedClient unsubscribes and closes a connection detached by
// detachClientLocked. Must be called without s.mu held.
func closeDetachedClient(cli *client.Client, unsub func()) {
	if unsub != nil {
		unsub()
	}
	if cli != nil {
		_ = cli.Close() // already detached/dead; a close error changes nothing
	}
}

func (s *Service) detachTrayClientLocked() detachedConn {
	d := detachedConn{cli: s.trayCli, unsub: s.trayUnsub}
	s.trayCli, s.trayUnsub = nil, nil
	s.traySessions = nil
	return d
}

func (s *Service) handleDaemonLifecycleEvent(ev protocol.Event) {
	switch ev.Type {
	case protocol.EventInteractionRequest:
		if ev.Interaction != nil && ev.Interaction.InteractionID != "" {
			if s.recordPendingApproval(ev.Interaction.InteractionID, ev.SessionID) {
				s.maybeNotifyInteraction(ev.SessionID, *ev.Interaction)
			}
		}
	case protocol.EventInteractionResolved:
		if ev.InteractionID != "" {
			s.clearPendingApproval(ev.InteractionID)
		}
	case protocol.EventSessionClosed:
		if ev.SessionID != "" {
			s.clearSessionApprovals(ev.SessionID)
			s.mu.Lock()
			delete(s.tempSessions, ev.SessionID)
			delete(s.traySessions, ev.SessionID)
			for _, slot := range s.slots {
				delete(slot.attachedSessions, ev.SessionID)
			}
			s.mu.Unlock()
		}
	case protocol.EventStatus:
		if ev.SessionID != "" && ev.Status != nil {
			s.mu.Lock()
			if ev.Status.Temporary {
				s.tempSessions[ev.SessionID] = struct{}{}
			} else {
				delete(s.tempSessions, ev.SessionID)
			}
			s.mu.Unlock()
		}
	}
}

func (s *Service) onTrayDaemonEvent(ev protocol.Event) {
	s.handleDaemonLifecycleEvent(ev)
}

func (s *Service) onDaemonEventForWindow(winName string, ev protocol.Event) {
	s.handleDaemonLifecycleEvent(ev)

	s.emitToWindow(winName, EventDaemonNotification, ev)
}

func (s *Service) recordPendingApproval(interactionID, sessionID string) bool {
	s.pendingMu.Lock()
	_, existed := s.pendingApprovals[interactionID]
	s.pendingApprovals[interactionID] = sessionID
	count := len(s.pendingApprovals)
	s.pendingMu.Unlock()

	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		host.UpdateTrayPending(count)
	}
	return !existed
}

func (s *Service) syncSessionApprovals(sessionID string, pending []protocol.InteractionPayload) {
	live := make(map[string]struct{}, len(pending))
	for _, p := range pending {
		if p.InteractionID != "" {
			live[p.InteractionID] = struct{}{}
		}
	}

	var removed []string
	s.pendingMu.Lock()
	for id, sid := range s.pendingApprovals {
		if sid == sessionID {
			if _, keep := live[id]; !keep {
				removed = append(removed, id)
				delete(s.pendingApprovals, id)
			}
		}
	}
	for id := range live {
		s.pendingApprovals[id] = sessionID
	}
	s.pendingMu.Unlock()

	s.updateApprovalHost(removed)
}

func (s *Service) clearPendingApproval(interactionID string) {
	s.pendingMu.Lock()
	delete(s.pendingApprovals, interactionID)
	count := len(s.pendingApprovals)
	s.pendingMu.Unlock()

	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		host.RemoveNotification(interactionID)
		host.UpdateTrayPending(count)
	}
}

// clearSessionApprovals forgets every pending prompt of sessionID and updates
// the tray badge and notifications. It runs whenever this client stops
// tracking the session (closed, detached, or unknown to the daemon) so the
// badge never counts prompts the user can no longer reach.
func (s *Service) clearSessionApprovals(sessionID string) {
	var removed []string
	s.pendingMu.Lock()
	for id, sid := range s.pendingApprovals {
		if sid == sessionID {
			removed = append(removed, id)
			delete(s.pendingApprovals, id)
		}
	}
	s.pendingMu.Unlock()

	s.updateApprovalHost(removed)
}

// dropAllApprovals empties pendingApprovals and returns the dropped
// interaction IDs. It does no host I/O so detachClientLocked can call it
// while holding s.mu (lock order mu -> pendingMu).
func (s *Service) dropAllApprovals() []string {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	removed := make([]string, 0, len(s.pendingApprovals))
	for id := range s.pendingApprovals {
		removed = append(removed, id)
	}
	clear(s.pendingApprovals)
	return removed
}

// publishApprovalRemoval reflects approvals dropped by dropAllApprovals in the
// tray badge and notification center. It is a no-op when nothing was dropped
// so tearing down an idle connection does not touch the tray.
func (s *Service) publishApprovalRemoval(removed []string) {
	if len(removed) == 0 {
		return
	}
	s.updateApprovalHost(removed)
}

// updateApprovalHost removes the delivered notifications for removed and sets
// the tray badge to the current pending count. Must be called without s.mu or
// pendingMu held: host calls cross into native UI code.
func (s *Service) updateApprovalHost(removed []string) {
	count := s.PendingApprovalCount()
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return
	}
	for _, id := range removed {
		host.RemoveNotification(id)
	}
	host.UpdateTrayPending(count)
}

// PendingApprovalCount reports the number of unresolved approval/ask prompts
// across attached sessions.
func (s *Service) PendingApprovalCount() int {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return len(s.pendingApprovals)
}

func (s *Service) maybeNotifyInteraction(sessionID string, p protocol.InteractionPayload) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil || host.IsWindowFocused() {
		return
	}

	title := "Tool approval needed"
	body := p.Text
	if p.Kind == protocol.InteractionAsk {
		title = "Sagittarius has a question"
		if p.Question != "" {
			body = p.Question
		}
	} else if p.ToolName != "" {
		title = fmt.Sprintf("Approve %s", p.ToolName)
	}
	if len(body) > 180 {
		body = body[:177] + "..."
	}
	host.RequestUserAttention()
	if err := host.SendNotification(p.InteractionID, title, body, sessionID); err != nil {
		slog.Warn("desktop approval notification failed",
			slog.String("session_id", sessionID),
			slog.String("interaction_id", p.InteractionID),
			slog.Any("error", err),
		)
		if s.notifWarned.CompareAndSwap(false, true) {
			host.EmitEvent(EventNotificationWarning, err.Error())
		}
	}
}

// Bootstrap connects to (or starts) the local daemon and returns initial
// workspace and session metadata for the calling window.
func (s *Service) Bootstrap(ctx context.Context) (*BootstrapResult, error) {
	return s.bootstrapForWindow(ctx, s.windowName(ctx))
}

// BootstrapWindow binds a WebView's Wails runtime clientId to its registered
// ?window=<name> slot before dialing the per-window daemon client, ensuring
// deterministic window scoping even if native window-header lookup falls back
// to DefaultWindowName during early WebView initialization.
func (s *Service) BootstrapWindow(ctx context.Context, windowHint, runtimeClientID string) (*BootstrapResult, error) {
	winName := s.resolveWindowName(ctx, windowHint)
	if strings.TrimSpace(runtimeClientID) == "" {
		runtimeClientID = RuntimeClientIDFromContext(ctx)
	}
	s.bindRuntimeClientWindow(runtimeClientID, winName)
	return s.bootstrapForWindow(ctx, winName)
}

func (s *Service) bootstrapForWindow(ctx context.Context, winName string) (*BootstrapResult, error) {
	winName = normalizeWindowName(winName)
	cli, initRes, err := s.ensureClientForWindow(ctx, winName)
	if err != nil {
		return nil, err
	}
	projRes, err := cli.ProjectList(ctx)
	if err != nil {
		return nil, err
	}
	sessRes, err := listAllSessions(ctx, cli)
	if err != nil {
		return nil, err
	}
	var remoteHosts []protocol.RemoteHostItem
	var sshAliases []string
	if remRes, rErr := cli.RemoteList(ctx); rErr == nil && remRes != nil {
		remoteHosts = remRes.Hosts
		sshAliases = remRes.SSHAliases
	}

	s.mu.Lock()
	slot := s.slotLocked(winName)
	slot.bootstrapped = true
	spec := slot.spec
	pendingActions := slot.pendingMenuActions
	slot.pendingMenuActions = nil
	var launch LaunchFlags
	if slot.pendingLaunch != nil {
		launch = *slot.pendingLaunch
		slot.pendingLaunch = nil
		if spec.Kind == WindowKindAll {
			slot.spec.SessionID = ""
			slot.spec.Root = ""
			slot.spec.HostID = ""
			s.launchFlags.SessionID = ""
		} else {
			launch.NewWindow = true
			launch.WindowKind = spec.Kind
		}
	} else if spec.Kind == WindowKindAll {
		if spec.SessionID != "" || spec.Root != "" || spec.HostID != "" {
			launch = LaunchFlags{
				SocketPath: s.launchFlags.SocketPath,
				SessionID:  spec.SessionID,
				WorkDir:    spec.Root,
				HostID:     spec.HostID,
			}
			slot.spec.SessionID = ""
			slot.spec.Root = ""
			slot.spec.HostID = ""
		} else {
			launch = s.launchFlags
		}
		s.launchFlags.SessionID = ""
	} else {
		launch = LaunchFlags{
			SessionID:  spec.SessionID,
			WorkDir:    spec.Root,
			HostID:     spec.HostID,
			NewWindow:  true,
			WindowKind: spec.Kind,
		}
	}
	s.mu.Unlock()

	userHome, _ := os.UserHomeDir()
	return &BootstrapResult{
		Init:               *initRes,
		Projects:           projRes.Projects,
		Sessions:           sessRes.Sessions,
		RemoteHosts:        remoteHosts,
		SSHAliases:         sshAliases,
		InitialLaunch:      launch,
		PendingMenuActions: pendingActions,
		Window:             spec,
		ClientID:           s.clientID,
		UIState:            s.loadUIStateForKind(spec.Kind),
		UserHome:           userHome,
	}, nil
}

func (s *Service) loadUIState() DesktopUIState {
	return s.loadUIStateForKind(WindowKindAll)
}

func (s *Service) loadUIStateForKind(kind WindowKind) DesktopUIState {
	s.uiStateMu.Lock()
	defer s.uiStateMu.Unlock()
	st, err := loadDesktopUIState()
	if err != nil {
		st = emptyUIState()
	}
	if kind == WindowKindAll {
		cloned := cloneDesktopUIState(st)
		s.mainUIBase = &cloned
	}
	return st
}

// SaveUIState atomically persists desktop presentation state to
// ~/.sagittarius/desktop-ui.json. Scoped project/chat windows merge only their
// own workspace's panel and archive state, and the All-Projects window performs
// a 3-way per-workspace merge so stale boot-time entries cannot clobber edits
// saved more recently by a scoped window.
func (s *Service) SaveUIState(ctx context.Context, state DesktopUIState) error {
	winName := s.windowName(ctx)
	s.mu.Lock()
	spec := s.slotLocked(winName).spec
	s.mu.Unlock()

	s.uiStateMu.Lock()
	defer s.uiStateMu.Unlock()
	path, err := desktopUIStatePath()
	if err != nil {
		return err
	}
	existing, loadErr := loadDesktopUIState()
	if loadErr != nil {
		existing = emptyUIState()
	}
	if spec.Kind != WindowKindAll && spec.Root != "" {
		state = mergeScopedWindowUIState(existing, state, spec)
	} else if spec.Kind == WindowKindAll {
		state = mergeMainWindowUIState(s.mainUIBase, existing, state)
		cloned := cloneDesktopUIState(state)
		s.mainUIBase = &cloned
	}
	return saveUIStateToPath(path, state)
}

// PickProjectFolder opens the native OS directory chooser.
func (s *Service) PickProjectFolder() (string, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return "", errors.New("host UI not initialized")
	}
	return host.PickDirectory("Open Project Directory", "Open Project")
}

// PickPromptImages opens the native OS file chooser for image attachments,
// validates the 5 MiB per-image limit, and returns base64 ContentBlocks.
func (s *Service) PickPromptImages() ([]protocol.ContentBlock, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return nil, errors.New("host UI not initialized")
	}
	paths, err := host.PickImageFiles()
	if err != nil {
		return nil, fmt.Errorf("pick images: %w", err)
	}
	if len(paths) == 0 {
		return nil, nil // the user cancelled the chooser
	}
	return ReadImageBlocks(paths)
}

// ReadImageBlocks loads image paths from disk, enforces the 5 MiB limit and
// MIME allowlist, and encodes them as base64 ContentBlocks.
func ReadImageBlocks(paths []string) ([]protocol.ContentBlock, error) {
	out := make([]protocol.ContentBlock, 0, len(paths))
	for _, p := range paths {
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return nil, fmt.Errorf("read %s: %w", filepath.Base(p), rErr)
		}
		if len(raw) > protocol.DefaultMaxImageBytes {
			return nil, fmt.Errorf("%s exceeds the 5 MiB image limit", filepath.Base(p))
		}
		mimeType := detectImageMIME(p)
		if mimeType == "" {
			return nil, fmt.Errorf("unsupported image format for %s", filepath.Base(p))
		}
		out = append(out, protocol.ContentBlock{
			Type:     protocol.ContentImage,
			MIMEType: mimeType,
			Data:     base64.StdEncoding.EncodeToString(raw),
			Text:     filepath.Base(p),
		})
	}
	return out, nil
}

func detectImageMIME(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".png":
		return protocol.MIMEPNG
	case ".jpg", ".jpeg":
		return protocol.MIMEJPEG
	case ".webp":
		return protocol.MIMEWebP
	case ".gif":
		return protocol.MIMEGIF
	default:
		t := mime.TypeByExtension(ext)
		if strings.HasPrefix(t, "image/") {
			return t
		}
		return ""
	}
}

const (
	// MaxInlineTextAttachmentBytes caps UTF-8 text attachments embedded directly
	// as <attached_file> prompt blocks; larger text files (up to 5 MiB) fall
	// back to binary staging so prompts do not blow past context windows.
	MaxInlineTextAttachmentBytes = 512 * 1024
)

// PickPromptAttachments opens the native OS file chooser allowing any file
// type and returns classified ContentBlocks (image, PDF, UTF-8 text, or binary).
func (s *Service) PickPromptAttachments() ([]protocol.ContentBlock, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return nil, errors.New("host UI not initialized")
	}
	paths, err := host.PickAttachFiles()
	if err != nil {
		return nil, fmt.Errorf("pick attachments: %w", err)
	}
	if len(paths) == 0 {
		return nil, nil
	}
	return ReadAttachmentBlocks(paths)
}

// ReadAttachmentBlocks loads arbitrary files from disk, enforces the 5 MiB per
// file ceiling, and classifies each into ContentImage (supported images) or
// ContentResource (native PDF, inline UTF-8 text <= 512 KiB, or binary data).
func ReadAttachmentBlocks(paths []string) ([]protocol.ContentBlock, error) {
	out := make([]protocol.ContentBlock, 0, len(paths))
	for _, p := range paths {
		base := filepath.Base(p)
		info, sErr := os.Stat(p)
		if sErr != nil {
			return nil, fmt.Errorf("stat %s: %w", base, sErr)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("%s is a directory; select files to attach", base)
		}
		if info.Size() <= 0 {
			return nil, fmt.Errorf("%s is empty", base)
		}
		if info.Size() > protocol.DefaultMaxImageBytes {
			return nil, fmt.Errorf("%s exceeds the 5 MiB attachment limit", base)
		}
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return nil, fmt.Errorf("read %s: %w", base, rErr)
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("%s is empty", base)
		}
		if len(raw) > protocol.DefaultMaxImageBytes {
			return nil, fmt.Errorf("%s exceeds the 5 MiB attachment limit", base)
		}

		if imgMIME := detectSupportedInlineImageMIME(p, raw); imgMIME != "" {
			out = append(out, protocol.ContentBlock{
				Type:     protocol.ContentImage,
				MIMEType: imgMIME,
				Data:     base64.StdEncoding.EncodeToString(raw),
				Text:     base,
			})
			continue
		}

		if isPDFAttachment(p, raw) {
			out = append(out, protocol.ContentBlock{
				Type:     protocol.ContentResource,
				MIMEType: "application/pdf",
				Data:     base64.StdEncoding.EncodeToString(raw),
				URI:      base,
				Text:     base,
			})
			continue
		}

		if len(raw) <= MaxInlineTextAttachmentBytes && !bytes.ContainsRune(raw, 0) && utf8.Valid(raw) {
			textMIME := detectAttachmentMIME(p, raw, "text/plain")
			safeBody := strings.ReplaceAll(string(raw), "</attached_file>", "&lt;/attached_file&gt;")
			formatted := fmt.Sprintf(
				`<attached_file name="%s" mime="%s">`+"\n%s\n</attached_file>",
				escapeAttachmentAttr(base),
				escapeAttachmentAttr(textMIME),
				safeBody,
			)
			out = append(out, protocol.ContentBlock{
				Type:     protocol.ContentResource,
				MIMEType: textMIME,
				URI:      base,
				Text:     formatted,
			})
			continue
		}

		binMIME := detectAttachmentMIME(p, raw, "application/octet-stream")
		out = append(out, protocol.ContentBlock{
			Type:     protocol.ContentResource,
			MIMEType: binMIME,
			Data:     base64.StdEncoding.EncodeToString(raw),
			URI:      base,
			Text:     base,
		})
	}
	return out, nil
}

func detectSupportedInlineImageMIME(path string, raw []byte) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".png":
		return protocol.MIMEPNG
	case ".jpg", ".jpeg":
		return protocol.MIMEJPEG
	case ".webp":
		return protocol.MIMEWebP
	case ".gif":
		return protocol.MIMEGIF
	}
	sniff := http.DetectContentType(raw)
	switch sniff {
	case protocol.MIMEPNG, protocol.MIMEJPEG, protocol.MIMEWebP, protocol.MIMEGIF:
		return sniff
	default:
		return ""
	}
}

func isPDFAttachment(path string, raw []byte) bool {
	if strings.EqualFold(filepath.Ext(path), ".pdf") {
		return true
	}
	return bytes.HasPrefix(raw, []byte("%PDF-"))
}

func detectAttachmentMIME(path string, raw []byte, fallback string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".html", ".htm":
		return "text/html"
	case ".md", ".markdown":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	case ".xml":
		return "application/xml"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".svg":
		return "image/svg+xml"
	}
	if byExt := mime.TypeByExtension(ext); byExt != "" {
		if semi := strings.IndexByte(byExt, ';'); semi >= 0 {
			byExt = strings.TrimSpace(byExt[:semi])
		}
		if byExt != "" {
			return byExt
		}
	}
	sniff := http.DetectContentType(raw)
	if semi := strings.IndexByte(sniff, ';'); semi >= 0 {
		sniff = strings.TrimSpace(sniff[:semi])
	}
	if sniff != "" && sniff != "application/octet-stream" {
		return sniff
	}
	return fallback
}

func escapeAttachmentAttr(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
		"\n", " ",
		"\r", " ",
	).Replace(s)
}

// CopyText copies text to the native OS clipboard.
func (s *Service) CopyText(text string) error {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return errors.New("host UI not initialized")
	}
	return host.SetClipboardText(text)
}

// OpenExternalURL opens an http:// or https:// URL in the system default
// browser, rejecting any other URI scheme so WebView callers cannot invoke
// arbitrary OS protocol handlers.
func (s *Service) OpenExternalURL(rawURL string) error {
	cleaned, err := validateExternalBrowserURL(rawURL)
	if err != nil {
		return err
	}
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return errors.New("host UI not initialized")
	}
	return host.OpenURL(cleaned)
}

func validateExternalBrowserURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", errors.New("invalid external URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid external URL %q", trimmed)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", fmt.Errorf("unsupported URL scheme %q (expected http or https)", u.Scheme)
	}
	return u.String(), nil
}

// RequestNotificationPermission requests OS notification permission once.
func (s *Service) RequestNotificationPermission() (bool, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return false, errors.New("host UI not initialized")
	}
	granted, err := host.RequestNotificationAuth()
	if err != nil || !granted {
		s.notifWarned.Store(true)
	}
	return granted, err
}

// --- Protocol v2 RPC passthroughs ---

func (s *Service) DaemonInfo(ctx context.Context) (*protocol.DaemonDescriptor, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.DaemonInfo(ctx)
}

// AppCheckUpdate queries the daemon for available release updates.
func (s *Service) AppCheckUpdate(ctx context.Context) (*protocol.AppCheckUpdateResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.AppCheckUpdate(ctx)
}

func (s *Service) ProjectList(ctx context.Context) (*protocol.ProjectListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProjectList(ctx)
}

func (s *Service) ProjectOpen(ctx context.Context, root string) (*protocol.ProjectRef, error) {
	return s.ProjectOpenWithHost(ctx, "", root)
}

func (s *Service) ProjectOpenWithHost(ctx context.Context, hostID, root string) (*protocol.ProjectRef, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.ProjectOpenWithHost(ctx, hostID, root)
	if err == nil {
		if res != nil && res.Root != "" {
			s.rebindCanonicalProjectWindowRoot(ctx, hostID, root, res.HostID, res.Root)
		}
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

func (s *Service) rebindCanonicalProjectWindowRoot(ctx context.Context, reqHostID, reqRoot, canonicalHostID, canonicalRoot string) {
	winName := s.windowName(ctx)
	reqHostID = strings.TrimSpace(reqHostID)
	reqRoot = strings.TrimSpace(reqRoot)
	effHost := strings.TrimSpace(canonicalHostID)
	if effHost == "" {
		effHost = reqHostID
	}
	var updated WindowSpec
	var host Host
	changed := false
	s.mu.Lock()
	if slot, ok := s.slots[winName]; ok &&
		slot.spec.Kind == WindowKindProject &&
		slot.spec.Root == reqRoot &&
		slot.spec.HostID == reqHostID &&
		(slot.spec.Root != canonicalRoot || slot.spec.HostID != effHost) {
		slot.spec.Root = canonicalRoot
		slot.spec.HostID = effHost
		updated = slot.spec
		host = s.host
		changed = true
	}
	s.mu.Unlock()
	if changed {
		if upd, ok := host.(WindowSpecUpdater); ok && upd != nil {
			upd.UpdateWindowSpec(updated)
		}
	}
}

// ProjectForget removes a project from the sidebar list. The daemon keeps its
// chats on disk, so opening the folder again restores them.
func (s *Service) ProjectForget(ctx context.Context, hostID, root string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.ProjectForget(ctx, protocol.ProjectForgetParams{Root: root, HostID: hostID})
	if err == nil {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

// ProjectSetRunAs configures or clears per-workspace `sudo -u <user>` elevation
// in global settings and notifies all open windows to refresh their badges and
// project lists.
func (s *Service) ProjectSetRunAs(ctx context.Context, p protocol.ProjectSetRunAsParams) (*protocol.ProjectSetRunAsResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.ProjectSetRunAs(ctx, p)
	if err == nil {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

// SessionDelete permanently deletes a saved session by exact ID. The daemon
// refuses while the session is live, so callers close it first.
func (s *Service) SessionDelete(ctx context.Context, hostID, root, sessionID string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.SessionDelete(ctx, protocol.SessionDeleteParams{Root: root, HostID: hostID, SessionID: sessionID})
	if err == nil {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

// SessionArchive archives or unarchives a session by exact ID. Archiving a live
// idle session closes it in the daemon.
func (s *Service) SessionArchive(ctx context.Context, hostID, root, sessionID string, archived bool) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.SessionArchive(ctx, protocol.SessionArchiveParams{
		Root:      root,
		HostID:    hostID,
		SessionID: sessionID,
		Archived:  archived,
	})
	if err == nil {
		if archived {
			s.clearSessionApprovals(sessionID)
			s.mu.Lock()
			delete(s.tempSessions, sessionID)
			for _, slot := range s.slots {
				delete(slot.attachedSessions, sessionID)
			}
			s.mu.Unlock()
		}
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

func (s *Service) ProjectCreate(ctx context.Context, path string, gitInit bool) (*protocol.ProjectRef, error) {
	return s.ProjectCreateWithHost(ctx, "", path, gitInit)
}

func (s *Service) ProjectCreateWithHost(ctx context.Context, hostID, path string, gitInit bool) (*protocol.ProjectRef, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.ProjectCreateWithHost(ctx, hostID, path, gitInit)
	if err == nil {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

func (s *Service) SessionList(ctx context.Context, root, scope string) (*protocol.SessionListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	if root == "" && scope == "" {
		return listAllSessions(ctx, cli)
	}
	return cli.SessionListFiltered(ctx, protocol.SessionListParams{
		Root:            root,
		Scope:           scope,
		IncludeArchived: true,
	})
}

// SessionListFiltered queries daemon sessions with full filter parameters
// (including ParentSessionID for listing a conversation's Side Questions).
func (s *Service) SessionListFiltered(ctx context.Context, p protocol.SessionListParams) (*protocol.SessionListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SessionListFiltered(ctx, p)
}

// SessionFork forks a live session into an isolated child session (such as a
// /btw Side Question) and tracks it for exit cleanup when temporary.
func (s *Service) SessionFork(ctx context.Context, p protocol.SessionForkParams) (*protocol.SessionForkResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.SessionFork(ctx, p)
	if err != nil {
		return nil, err
	}
	if res != nil && res.Session.Status.Temporary {
		s.mu.Lock()
		s.tempSessions[res.Session.SessionID] = struct{}{}
		s.mu.Unlock()
	}
	return res, nil
}

// SessionPromote promotes an idle Side Question into a standalone main
// conversation.
func (s *Service) SessionPromote(ctx context.Context, sessionID string) (*protocol.SessionPromoteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.SessionPromote(ctx, sessionID)
	if err == nil {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

// SessionRewind rewinds an idle session back to before TargetTurn (last 2
// prompts) and optionally performs a best-effort undo of agent file edits.
func (s *Service) SessionRewind(ctx context.Context, p protocol.SessionRewindParams) (*protocol.SessionRewindResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.SessionRewind(ctx, p)
	if err == nil {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

func (s *Service) SessionNew(ctx context.Context, p protocol.SessionNewParams) (*protocol.SessionHandle, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	h, err := cli.SessionNew(ctx, p)
	if err != nil {
		return nil, err
	}
	if h != nil && (p.Temporary || h.Status.Temporary) {
		s.mu.Lock()
		s.tempSessions[h.SessionID] = struct{}{}
		s.mu.Unlock()
	}
	s.emitBroadcast(EventListsChanged, nil)
	return h, nil
}

func (s *Service) SessionResume(ctx context.Context, p protocol.SessionResumeParams) (*protocol.SessionHandle, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	h, err := cli.SessionResume(ctx, p)
	if err == nil {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return h, err
}

func (s *Service) SessionAttach(ctx context.Context, sessionID string, afterSeq uint64) (*protocol.SessionAttachResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.SessionAttach(ctx, sessionID, afterSeq)
	if err != nil {
		s.forgetUnknownSession(sessionID, err)
		return nil, err
	}
	winName := s.windowName(ctx)
	s.mu.Lock()
	s.slotLocked(winName).attachedSessions[sessionID] = struct{}{}
	s.mu.Unlock()
	s.syncSessionApprovals(sessionID, res.Pending)
	return res, nil
}

// SessionDetach stops the calling window's subscription to sessionID. Pending
// approvals for sessionID are cleared only when no other open window remains
// attached to it.
func (s *Service) SessionDetach(ctx context.Context, sessionID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	err = cli.SessionDetach(ctx, sessionID)
	if err == nil || client.IsRPCErrorCode(err, protocol.ErrCodeUnknownSession) {
		winName := s.windowName(ctx)
		s.mu.Lock()
		delete(s.slotLocked(winName).attachedSessions, sessionID)
		s.mu.Unlock()
		if client.IsRPCErrorCode(err, protocol.ErrCodeUnknownSession) {
			s.clearSessionApprovals(sessionID)
		} else {
			s.clearSessionApprovalsIfUnattached(sessionID)
		}
	}
	return err
}

// forgetUnknownSession clears the pending approvals of sessionID when err
// reports that the daemon no longer knows it, so prompts from a session that
// ended while this client was not listening do not stay on the badge.
func (s *Service) forgetUnknownSession(sessionID string, err error) {
	if client.IsRPCErrorCode(err, protocol.ErrCodeUnknownSession) {
		s.clearSessionApprovals(sessionID)
	}
}

// SessionClose closes sessionID on the daemon. Pending approvals are cleared
// only once the session is known to be gone (success or unknown session): a
// transport failure leaves the session and its prompts alive, so the tray
// badge and notifications must keep pointing at them.
func (s *Service) SessionClose(ctx context.Context, sessionID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	err = cli.SessionClose(ctx, sessionID)
	if err == nil || client.IsRPCErrorCode(err, protocol.ErrCodeUnknownSession) {
		s.clearSessionApprovals(sessionID)
		s.mu.Lock()
		delete(s.tempSessions, sessionID)
		for _, slot := range s.slots {
			delete(slot.attachedSessions, sessionID)
		}
		s.mu.Unlock()
		s.emitBroadcast(EventListsChanged, nil)
	}
	return err
}

// SessionSnapshot returns the session state with the daemon's default
// transcript tail page.
func (s *Service) SessionSnapshot(ctx context.Context, sessionID string) (*protocol.SessionSnapshotResult, error) {
	return s.SessionSnapshotOpts(ctx, sessionID, 0, false)
}

// SessionSnapshotOpts returns the session state with a transcript tail of up
// to limit entries (0 = daemon default). omitTranscript skips the transcript
// for status-only refreshes (provider or prompt switches) so the frontend
// does not rebuild rows it already has.
func (s *Service) SessionSnapshotOpts(ctx context.Context, sessionID string, limit int, omitTranscript bool) (*protocol.SessionSnapshotResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	snap, err := cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      sessionID,
		Limit:          limit,
		OmitTranscript: omitTranscript,
	})
	if err != nil {
		s.forgetUnknownSession(sessionID, err)
		return nil, err
	}
	s.syncSessionApprovals(sessionID, snap.Pending)
	return snap, nil
}

// SessionHistory returns the transcript page ending just before the absolute
// index before, used when the user scrolls up past the loaded rows.
func (s *Service) SessionHistory(ctx context.Context, sessionID string, before, limit int) (*protocol.SessionHistoryResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SessionHistory(ctx, protocol.SessionHistoryParams{SessionID: sessionID, Before: before, Limit: limit})
}

func (s *Service) SessionYolo(ctx context.Context, sessionID string) (*protocol.SessionYoloResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SessionYolo(ctx, sessionID)
}

func (s *Service) Prompt(ctx context.Context, sessionID string, content []protocol.ContentBlock) (string, error) {
	return s.PromptWithClient(ctx, sessionID, content, "")
}

// PromptWithClient submits a user turn tagged with the originating window's
// client ID so peer Desktop windows, TUI --attach, and Google Chat cross-echo
// the prompt without self-duplicating it in the submitting window.
func (s *Service) PromptWithClient(ctx context.Context, sessionID string, content []protocol.ContentBlock, clientID string) (string, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return "", err
	}
	effClientID := strings.TrimSpace(clientID)
	if effClientID == "" {
		effClientID = s.clientID
	}
	return cli.PromptWithMeta(ctx, sessionID, content, effClientID, "")
}

func (s *Service) Cancel(ctx context.Context, sessionID, turnID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.Cancel(ctx, sessionID, turnID)
}

func (s *Service) Pause(ctx context.Context, sessionID, turnID, note string) (string, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return "", err
	}
	return cli.Pause(ctx, sessionID, turnID, note)
}

func (s *Service) ResumePaused(ctx context.Context, sessionID, note string) (string, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return "", err
	}
	return cli.ResumePaused(ctx, protocol.ResumePausedParams{
		SessionID: sessionID,
		Note:      note,
		ClientID:  s.clientID,
	})
}

// RespondInteraction answers a pending approval or question. The local pending
// entry is cleared only when the daemon accepted the answer or reports the
// interaction as already gone; on a transport failure the prompt is still
// live and the user must be able to retry from the tray or notification.
func (s *Service) RespondInteraction(ctx context.Context, p protocol.InteractionRespondParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	if p.ClientID == "" {
		p.ClientID = s.clientID
	}
	err = cli.RespondInteraction(ctx, p)
	if p.InteractionID != "" && interactionSettled(err) {
		s.clearPendingApproval(p.InteractionID)
	}
	return err
}

// interactionSettled reports whether a RespondInteraction outcome means the
// interaction no longer exists on the daemon.
func interactionSettled(err error) bool {
	return err == nil ||
		client.IsRPCErrorCode(err, protocol.ErrCodeAlreadyResolved) ||
		client.IsRPCErrorCode(err, protocol.ErrCodeUnknownSession)
}

func (s *Service) ShellInput(ctx context.Context, p protocol.ShellInputParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ShellInput(ctx, p)
}

func (s *Service) SubagentCancel(ctx context.Context, sessionID, toolCallID string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SubagentCancel(ctx, sessionID, toolCallID)
}

func (s *Service) OpsList(ctx context.Context, sessionID string) (*protocol.OpsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.OpsList(ctx, sessionID)
}

func (s *Service) OpsInvoke(ctx context.Context, p protocol.OpsInvokeParams) (*protocol.OpsInvokeResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.OpsInvoke(ctx, p)
	if err == nil && isChatListMutatingOp(p) {
		s.emitBroadcast(EventListsChanged, nil)
	}
	return res, err
}

// isChatListMutatingOp reports whether p invokes a /chat operation that alters
// sidebar session listings across open windows, handling both structured Path
// slices and raw Op strings (such as "chat keep" or "/chat rename").
func isChatListMutatingOp(p protocol.OpsInvokeParams) bool {
	path := p.Path
	if len(path) == 0 && strings.TrimSpace(p.Op) != "" {
		path = strings.Fields(strings.TrimPrefix(strings.TrimSpace(p.Op), "/"))
	}
	if len(path) < 2 || strings.ToLower(path[0]) != "chat" {
		return false
	}
	switch strings.ToLower(path[1]) {
	case "rename", "fork", "temp", "keep", "save":
		return true
	default:
		return false
	}
}

func (s *Service) Complete(ctx context.Context, p protocol.CompleteParams) (*protocol.CompleteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.Complete(ctx, p)
}

func (s *Service) SettingsSchema(ctx context.Context) (*protocol.SettingsSchemaResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsSchema(ctx)
}

func (s *Service) SettingsGet(ctx context.Context, scope, root string) (*protocol.SettingsGetResult, error) {
	return s.SettingsGetWithHost(ctx, scope, "", root)
}

func (s *Service) SettingsGetWithHost(ctx context.Context, scope, hostID, root string) (*protocol.SettingsGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsGetWithHost(ctx, scope, hostID, root)
}

func (s *Service) SettingsSet(ctx context.Context, p protocol.SettingsSetParams) (*protocol.SettingsWriteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsSet(ctx, p)
}

func (s *Service) SettingsClear(ctx context.Context, p protocol.SettingsClearParams) (*protocol.SettingsWriteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsClear(ctx, p)
}

func (s *Service) ProvidersList(ctx context.Context, sessionID string) (*protocol.ProvidersListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersList(ctx, sessionID)
}

func (s *Service) ProvidersSwitch(ctx context.Context, p protocol.ProvidersSwitchParams) (*protocol.StatusSnapshot, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSwitch(ctx, p)
}

func (s *Service) ProvidersSaveCustom(ctx context.Context, p protocol.ProvidersSaveCustomParams) (*protocol.ProvidersSaveCustomResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSaveCustom(ctx, p)
}

func (s *Service) ProvidersRemoveCustom(ctx context.Context, sessionID, providerID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ProvidersRemoveCustom(ctx, sessionID, providerID)
}

func (s *Service) ProvidersSecret(ctx context.Context, p protocol.ProvidersSecretParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSecret(ctx, p)
}

func (s *Service) ProvidersSetting(ctx context.Context, p protocol.ProvidersSettingParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSetting(ctx, p)
}

func (s *Service) ProvidersDiscover(ctx context.Context, sessionID, providerID string) (*protocol.ProvidersDiscoverResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersDiscover(ctx, sessionID, providerID)
}

func (s *Service) ProvidersCurate(ctx context.Context, p protocol.ProvidersCurateParams) (*protocol.ProvidersCurateResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersCurate(ctx, p)
}

func (s *Service) ProvidersTest(ctx context.Context, sessionID, providerID string) (*protocol.ProvidersTestResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersTest(ctx, sessionID, providerID)
}

func (s *Service) OnboardingPrepare(ctx context.Context, p protocol.OnboardingPrepareParams) (*protocol.OnboardingPrepareResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.OnboardingPrepare(ctx, p)
}

func (s *Service) OnboardingComplete(ctx context.Context, p protocol.OnboardingCompleteParams) (*protocol.SessionHandle, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.OnboardingComplete(ctx, p)
}

func (s *Service) ModelsList(ctx context.Context, sessionID string) (*protocol.ModelsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModelsList(ctx, sessionID)
}

func (s *Service) ModelsSelect(ctx context.Context, p protocol.ModelsSelectParams) (*protocol.ModelsSelectResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModelsSelect(ctx, p)
}

func (s *Service) ModelsSetting(ctx context.Context, p protocol.ModelsSettingParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ModelsSetting(ctx, p)
}

func (s *Service) ReasoningCycle(ctx context.Context, sessionID string) (*protocol.ReasoningCycleResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ReasoningCycle(ctx, sessionID)
}

func (s *Service) ModesGet(ctx context.Context, sessionID string) (*protocol.ModesGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModesGet(ctx, sessionID)
}

func (s *Service) ModesSet(ctx context.Context, p protocol.ModesSetParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModesSet(ctx, p)
}

func (s *Service) PlanGet(ctx context.Context, sessionID, planPath string) (*protocol.PlanGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PlanGet(ctx, sessionID, planPath)
}

func (s *Service) PlanSave(ctx context.Context, p protocol.PlanSaveParams) (*protocol.PlanSaveResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PlanSave(ctx, p)
}

func (s *Service) PlanRespond(ctx context.Context, p protocol.PlanRespondParams) (*protocol.PlanRespondResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PlanRespond(ctx, p)
}

func (s *Service) TeamConfigure(ctx context.Context, p protocol.TeamConfigureParams) (*protocol.TeamConfigureResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TeamConfigure(ctx, p)
}

func (s *Service) TeamTakeOver(ctx context.Context, p protocol.TeamTakeOverParams) (*protocol.TeamTakeOverResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TeamTakeOver(ctx, p)
}

func (s *Service) GoogleChatStatus(ctx context.Context) (*protocol.GoogleChatStatusResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.GoogleChatStatus(ctx)
}

func (s *Service) GoogleChatSet(ctx context.Context, p protocol.GoogleChatSetParams) (*protocol.GoogleChatStatusResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.GoogleChatSet(ctx, p)
}

func (s *Service) MCPList(ctx context.Context, sessionID string) (*protocol.MCPListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPList(ctx, sessionID)
}

func (s *Service) MCPSave(ctx context.Context, p protocol.MCPSaveParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.MCPSave(ctx, p)
}

func (s *Service) MCPRemove(ctx context.Context, sessionID, name string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.MCPRemove(ctx, sessionID, name)
}

func (s *Service) MCPToggle(ctx context.Context, p protocol.MCPToggleParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.MCPToggle(ctx, p)
}

func (s *Service) MCPReload(ctx context.Context, sessionID string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPReload(ctx, sessionID)
}

func (s *Service) MCPOAuthStart(ctx context.Context, sessionID, name string) (*protocol.MCPOAuthStartResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPOAuthStart(ctx, sessionID, name)
}

func (s *Service) MCPOAuthWait(ctx context.Context, sessionID, flowID string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPOAuthWait(ctx, sessionID, flowID)
}

func (s *Service) MCPOAuthComplete(ctx context.Context, sessionID, flowID, callbackURL string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPOAuthComplete(ctx, sessionID, flowID, callbackURL)
}

func (s *Service) MCPOAuthCancel(ctx context.Context, sessionID, flowID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.MCPOAuthCancel(ctx, sessionID, flowID)
}

func (s *Service) MCPOAuthLogout(ctx context.Context, sessionID, name string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPOAuthLogout(ctx, sessionID, name)
}

func (s *Service) ToolsList(ctx context.Context, sessionID string) (*protocol.ToolsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ToolsList(ctx, sessionID)
}

func (s *Service) ToolsToggle(ctx context.Context, p protocol.ToolsToggleParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ToolsToggle(ctx, p)
}

func (s *Service) ToolsReload(ctx context.Context, sessionID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ToolsReload(ctx, sessionID)
}

func (s *Service) PromptsList(ctx context.Context, sessionID string) (*protocol.PromptsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsList(ctx, sessionID)
}

func (s *Service) PromptsGet(ctx context.Context, sessionID, name string) (*protocol.PromptsGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsGet(ctx, sessionID, name)
}

func (s *Service) PromptsSelect(ctx context.Context, p protocol.PromptsSelectParams) (*protocol.PromptsSelectResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsSelect(ctx, p)
}

func (s *Service) PromptsSave(ctx context.Context, p protocol.PromptsSaveParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsSave(ctx, p)
}

func (s *Service) PromptsDelete(ctx context.Context, sessionID, name string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsDelete(ctx, sessionID, name)
}

func (s *Service) MemoryGet(ctx context.Context, sessionID string) (*protocol.MemoryGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MemoryGet(ctx, sessionID)
}

func (s *Service) MemoryMutate(ctx context.Context, p protocol.MemoryMutateParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MemoryMutate(ctx, p)
}

func (s *Service) HooksList(ctx context.Context, sessionID string) (*protocol.HooksListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.HooksList(ctx, sessionID)
}

func (s *Service) HooksMutate(ctx context.Context, p protocol.HooksMutateParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.HooksMutate(ctx, p)
}

func (s *Service) CatalogGet(ctx context.Context, sessionID string) (*protocol.CatalogGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.CatalogGet(ctx, sessionID)
}

func (s *Service) CatalogReload(ctx context.Context, sessionID, target string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.CatalogReload(ctx, sessionID, target)
}

func (s *Service) BgProcList(ctx context.Context, sessionID string) (*protocol.BgProcListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.BgProcList(ctx, sessionID)
}

func (s *Service) BgProcOutput(ctx context.Context, sessionID string, pid int) (*protocol.BgProcOutputResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.BgProcOutput(ctx, sessionID, pid)
}

func (s *Service) BgProcKill(ctx context.Context, sessionID string, pid int) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.BgProcKill(ctx, sessionID, pid)
}

func (s *Service) RemoteList(ctx context.Context) (*protocol.RemoteListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.RemoteList(ctx)
}

func (s *Service) RemoteSave(ctx context.Context, p protocol.RemoteSaveParams) (*protocol.RemoteHostItem, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.RemoteSave(ctx, p)
}

func (s *Service) RemoteRemove(ctx context.Context, id string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.RemoteRemove(ctx, id)
}

func (s *Service) RemoteTest(ctx context.Context, id string) (*protocol.RemoteTestResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.RemoteTest(ctx, id)
}

func (s *Service) RemoteProvision(ctx context.Context, id string, confirm bool) (*protocol.RemoteProvisionResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.RemoteProvision(ctx, id, confirm)
}

// RemoteAcceptSkew tells the daemon to keep using an outdated remote binary
// for this daemon lifetime, after the user declined to update it.
func (s *Service) RemoteAcceptSkew(ctx context.Context, id string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.RemoteAcceptSkew(ctx, id)
}

func (s *Service) RemoteBrowse(ctx context.Context, id, path string) (*protocol.RemoteBrowseResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.RemoteBrowse(ctx, id, path)
}

// RemoteDiscoverGCP lists GCE VM instances in a GCP project using the user's
// standard Google Cloud credentials (ADC, gcloud config, or stored OAuth account).
func (s *Service) RemoteDiscoverGCP(ctx context.Context, p protocol.RemoteDiscoverGCPParams) (*protocol.RemoteDiscoverGCPResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.RemoteDiscoverGCP(ctx, p)
}

func (s *Service) RemoteImportComputeINI(ctx context.Context, p protocol.RemoteImportComputeINIParams) (*protocol.RemoteImportComputeINIResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.RemoteImportComputeINI(ctx, p)
}
