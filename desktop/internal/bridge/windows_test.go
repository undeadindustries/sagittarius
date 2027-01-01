package bridge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type winCtxKey struct{}

func ctxForWindow(winName string) context.Context {
	return context.WithValue(context.Background(), winCtxKey{}, winName)
}

type winEmittedEvent struct {
	name string
	data any
}

type multiWindowMockHost struct {
	mockHost

	mu            sync.Mutex
	windowEvents  map[string][]winEmittedEvent
	openedWindows []bridge.OpenWindowParams
	focusedWins   []string
	closedWins    []string
	titles        map[string]string
	updatedSpecs  []bridge.WindowSpec
	onOpen        func(spec bridge.WindowSpec, params bridge.OpenWindowParams)
	reuseSpec     *bridge.WindowSpec
	seq           int
}

func newMultiWindowMockHost() *multiWindowMockHost {
	return &multiWindowMockHost{
		windowEvents: make(map[string][]winEmittedEvent),
		titles:       make(map[string]string),
	}
}

var (
	_ bridge.MultiWindowHost   = (*multiWindowMockHost)(nil)
	_ bridge.WindowSpecUpdater = (*multiWindowMockHost)(nil)
)

func (h *multiWindowMockHost) WindowNameFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(winCtxKey{}).(string); ok {
		return v
	}
	return ""
}

func (h *multiWindowMockHost) EmitWindowEvent(winName, name string, data any) {
	h.mu.Lock()
	h.windowEvents[winName] = append(h.windowEvents[winName], winEmittedEvent{name: name, data: data})
	h.mu.Unlock()
}

func (h *multiWindowMockHost) OpenOrFocusWindow(params bridge.OpenWindowParams) (bridge.WindowSpec, error) {
	h.mu.Lock()
	h.openedWindows = append(h.openedWindows, params)
	if h.reuseSpec != nil {
		spec := *h.reuseSpec
		onOpen := h.onOpen
		h.mu.Unlock()
		if onOpen != nil {
			onOpen(spec, params)
		}
		return spec, nil
	}
	name := bridge.DefaultWindowName
	if params.Kind != bridge.WindowKindAll {
		h.seq++
		name = fmt.Sprintf("win-%d", h.seq)
	}
	spec := bridge.WindowSpec{
		Name:      name,
		Kind:      params.Kind,
		HostID:    params.HostID,
		Root:      params.Root,
		SessionID: params.SessionID,
	}
	onOpen := h.onOpen
	h.mu.Unlock()
	if onOpen != nil {
		onOpen(spec, params)
	}
	return spec, nil
}

func (h *multiWindowMockHost) UpdateWindowSpec(spec bridge.WindowSpec) {
	h.mu.Lock()
	h.updatedSpecs = append(h.updatedSpecs, spec)
	h.mu.Unlock()
}

func (h *multiWindowMockHost) FocusWindow(winName string) {
	h.mu.Lock()
	h.focusedWins = append(h.focusedWins, winName)
	h.mu.Unlock()
}

func (h *multiWindowMockHost) FocusWindowForSession(_ string) string {
	return bridge.DefaultWindowName
}

func (h *multiWindowMockHost) SetWindowTitle(winName, title string) {
	h.mu.Lock()
	h.titles[winName] = title
	h.mu.Unlock()
}

func (h *multiWindowMockHost) CloseWindow(winName string) {
	h.mu.Lock()
	h.closedWins = append(h.closedWins, winName)
	h.mu.Unlock()
}

func (h *multiWindowMockHost) eventsFor(winName string) []winEmittedEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]winEmittedEvent, len(h.windowEvents[winName]))
	copy(out, h.windowEvents[winName])
	return out
}

// TestMultiWindowSeparateConnectionsAndCloseIsolation verifies that two open
// windows dial independent daemon connections, receive live events for the same
// session simultaneously, and closing either window leaves the other streaming
// without interruption.
func TestMultiWindowSeparateConnectionsAndCloseIsolation(t *testing.T) {
	t.Parallel()

	var srvMu sync.Mutex
	var serverConns []*jsonrpc.Conn

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := newMultiWindowMockHost()
	shell := bridge.BindShell(svc)
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	svc.SetDialForTest(func(_ context.Context, _ client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		c1, c2 := net.Pipe()
		sc := jsonrpc.New(c1)
		sc.Handle(protocol.MethodSessionAttach, func(_ context.Context, raw json.RawMessage) (any, error) {
			var in protocol.SessionAttachParams
			_ = json.Unmarshal(raw, &in)
			return protocol.SessionAttachResult{
				Session: protocol.SessionHandle{SessionID: in.SessionID, Root: "/repo/a"},
			}, nil
		})
		go func() { _ = sc.Serve(ctx) }()
		t.Cleanup(func() { _ = sc.Close() })

		srvMu.Lock()
		serverConns = append(serverConns, sc)
		srvMu.Unlock()

		cli := client.New(c2)
		go func() { _ = cli.Serve(ctx) }()
		t.Cleanup(func() { _ = cli.Close() })
		return cli, &protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion}, nil
	}, nil)

	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "win-1", Kind: bridge.WindowKindChat, Root: "/repo/a", SessionID: "sess-1"})

	if _, err := svc.SessionAttach(ctxForWindow("main"), "sess-1", 0); err != nil {
		t.Fatalf("main SessionAttach: %v", err)
	}
	if _, err := svc.SessionAttach(ctxForWindow("win-1"), "sess-1", 0); err != nil {
		t.Fatalf("win-1 SessionAttach: %v", err)
	}

	srvMu.Lock()
	if len(serverConns) != 2 {
		t.Fatalf("expected 2 separate daemon connections (one per window), got %d", len(serverConns))
	}
	connMain, connWin1 := serverConns[0], serverConns[1]
	srvMu.Unlock()

	// Broadcast a live streaming chunk to both subscribed daemon connections.
	ev1 := protocol.Event{Type: protocol.EventText, SessionID: "sess-1", Text: "chunk-1"}
	_ = connMain.Notify(ctx, protocol.NotifyEvent, ev1)
	_ = connWin1.Notify(ctx, protocol.NotifyEvent, ev1)

	waitForCount := func(winName string, want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if len(host.eventsFor(winName)) >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("window %q received %d events, want >= %d", winName, len(host.eventsFor(winName)), want)
	}
	waitForCount("main", 1)
	waitForCount("win-1", 1)

	// Close the main window while win-1 stays open: win-1 must keep receiving events.
	if err := shell.CloseWindow("main"); err != nil {
		t.Fatalf("CloseWindow(main): %v", err)
	}
	ev2 := protocol.Event{Type: protocol.EventText, SessionID: "sess-1", Text: "chunk-after-main-closed"}
	_ = connWin1.Notify(ctx, protocol.NotifyEvent, ev2)
	waitForCount("win-1", 2)
}

func TestMultiWindowLaunchFlagsAndSecondInstanceRouting(t *testing.T) {
	t.Parallel()

	flags, err := bridge.ParseLaunchFlags([]string{
		"--socket", "/tmp/d.sock",
		"--session", "s-42",
		"--cwd", "/srv/app",
		"--host", "remote-a",
		"--new-window",
		"--window-kind", "project",
	})
	if err != nil {
		t.Fatalf("ParseLaunchFlags: %v", err)
	}
	if !flags.NewWindow || flags.HostID != "remote-a" || flags.WindowKind != bridge.WindowKindProject {
		t.Fatalf("parsed flags = %+v", flags)
	}

	roundTrip := bridge.LaunchFlagsFromSecondInstance(nil, flags.ToAdditionalData())
	if roundTrip != flags {
		t.Fatalf("roundTrip = %+v, want %+v", roundTrip, flags)
	}

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := newMultiWindowMockHost()
	shell := bridge.BindShell(svc)
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	shell.HandleSecondInstance(flags)
	host.mu.Lock()
	if len(host.openedWindows) != 1 || host.openedWindows[0].Kind != bridge.WindowKindProject || host.openedWindows[0].HostID != "remote-a" {
		t.Fatalf("openedWindows = %+v, want single remote project window", host.openedWindows)
	}
	host.mu.Unlock()
}

func TestMultiWindowUnsavedEditorsAndHotExitClaims(t *testing.T) {
	t.Parallel()

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := newMultiWindowMockHost()
	shell := bridge.BindShell(svc)
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "win-1", Kind: bridge.WindowKindProject, Root: "/repo/a"})

	// Dirty buffer in main must NOT block closing clean win-1.
	svc.SetUnsavedEditors(ctxForWindow("main"), 2)
	if !shell.CheckCanCloseWindowOrEmitPrompt("win-1") {
		t.Fatal("clean win-1 should close even when main has unsaved editors")
	}
	// Closing main itself must prompt main.
	if shell.CheckCanCloseWindowOrEmitPrompt("main") {
		t.Fatal("dirty main should block close and emit prompt")
	}
	if got := host.eventsFor("main"); len(got) != 1 || got[0].name != bridge.EventConfirmCloseWindow {
		t.Fatalf("main close events = %+v, want EventConfirmCloseWindow", got)
	}

	// Hot Exit workspace claim prevents duplicate untitled restoration across windows
	// and releases cleanly when the owning window closes.
	if !svc.ClaimHotExitWorkspace(ctxForWindow("main"), "/repo/a") {
		t.Fatal("first window should claim Hot Exit for /repo/a")
	}
	if svc.ClaimHotExitWorkspace(ctxForWindow("win-1"), "/repo/a") {
		t.Fatal("second window must not claim already-claimed Hot Exit workspace")
	}
	if err := shell.CloseWindow("main"); err != nil {
		t.Fatalf("CloseWindow(main): %v", err)
	}
	if !svc.ClaimHotExitWorkspace(ctxForWindow("win-1"), "/repo/a") {
		t.Fatal("win-1 should claim Hot Exit after main closes")
	}
}

func TestScopedWindowSaveUIStatePreservesMainState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := newMultiWindowMockHost()
	shell := bridge.BindShell(svc)
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "win-1", Kind: bridge.WindowKindProject, Root: "/repo/a"})

	// Main saves global collapse state and two workspaces' panel tabs.
	if err := svc.SaveUIState(ctxForWindow("main"), bridge.DesktopUIState{
		CollapsedProjects: []string{"/repo/b"},
		CollapsedHosts:    []string{"remote-x"},
		Panel: &bridge.PanelUIState{
			Collapsed: false,
			Workspaces: map[string]bridge.WorkspacePanelState{
				"/repo/a": {OpenTabs: []string{"file:a.go"}},
				"/repo/b": {OpenTabs: []string{"file:b.go"}},
			},
		},
	}); err != nil {
		t.Fatalf("main SaveUIState: %v", err)
	}

	// Scoped project window for /repo/a saves empty CollapsedProjects and updated /repo/a tabs.
	if err := svc.SaveUIState(ctxForWindow("win-1"), bridge.DesktopUIState{
		CollapsedProjects:    []string{},
		CollapsedHosts:       []string{},
		ShowArchivedProjects: []string{"/repo/a"},
		Panel: &bridge.PanelUIState{
			Collapsed: false,
			Workspaces: map[string]bridge.WorkspacePanelState{
				"/repo/a": {OpenTabs: []string{"file:a2.go"}},
			},
		},
	}); err != nil {
		t.Fatalf("scoped SaveUIState: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(home, ".sagittarius", "desktop-ui.json"))
	if err != nil {
		t.Fatalf("read desktop-ui.json: %v", err)
	}
	var persisted bridge.DesktopUIState
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("unmarshal desktop-ui.json: %v", err)
	}
	if !slices.Equal(persisted.CollapsedProjects, []string{"/repo/b"}) {
		t.Fatalf("CollapsedProjects = %v, want [/repo/b]", persisted.CollapsedProjects)
	}
	if !slices.Equal(persisted.CollapsedHosts, []string{"remote-x"}) {
		t.Fatalf("CollapsedHosts = %v, want [remote-x]", persisted.CollapsedHosts)
	}
	if !slices.Equal(persisted.ShowArchivedProjects, []string{"/repo/a"}) {
		t.Fatalf("ShowArchivedProjects = %v, want [/repo/a]", persisted.ShowArchivedProjects)
	}
	if persisted.Panel == nil {
		t.Fatal("expected Panel to be preserved")
	}
	if !slices.Equal(persisted.Panel.Workspaces["/repo/a"].OpenTabs, []string{"file:a2.go"}) {
		t.Fatalf("Workspaces[/repo/a] = %+v, want [file:a2.go]", persisted.Panel.Workspaces["/repo/a"])
	}
	if !slices.Equal(persisted.Panel.Workspaces["/repo/b"].OpenTabs, []string{"file:b.go"}) {
		t.Fatalf("Workspaces[/repo/b] = %+v, want [file:b.go]", persisted.Panel.Workspaces["/repo/b"])
	}

	// Main saves again with its stale boot-time /repo/a layout and a new /repo/b tab;
	// the 3-way merge must preserve win-1's newer /repo/a layout and archive toggle.
	if err := svc.SaveUIState(ctxForWindow("main"), bridge.DesktopUIState{
		CollapsedProjects:    []string{"/repo/b"},
		CollapsedHosts:       []string{"remote-x"},
		ShowArchivedProjects: []string{},
		Panel: &bridge.PanelUIState{
			Collapsed: false,
			Workspaces: map[string]bridge.WorkspacePanelState{
				"/repo/a": {OpenTabs: []string{"file:a.go"}},
				"/repo/b": {OpenTabs: []string{"file:b2.go"}},
			},
		},
	}); err != nil {
		t.Fatalf("main second SaveUIState: %v", err)
	}
	raw2, err := os.ReadFile(filepath.Join(home, ".sagittarius", "desktop-ui.json"))
	if err != nil {
		t.Fatalf("re-read desktop-ui.json: %v", err)
	}
	var persisted2 bridge.DesktopUIState
	if err := json.Unmarshal(raw2, &persisted2); err != nil {
		t.Fatalf("unmarshal desktop-ui.json (2): %v", err)
	}
	if !slices.Equal(persisted2.ShowArchivedProjects, []string{"/repo/a"}) {
		t.Fatalf("ShowArchivedProjects after main save = %v, want [/repo/a]", persisted2.ShowArchivedProjects)
	}
	if !slices.Equal(persisted2.Panel.Workspaces["/repo/a"].OpenTabs, []string{"file:a2.go"}) {
		t.Fatalf("Workspaces[/repo/a] after main save = %+v, want [file:a2.go]", persisted2.Panel.Workspaces["/repo/a"])
	}
	if !slices.Equal(persisted2.Panel.Workspaces["/repo/b"].OpenTabs, []string{"file:b2.go"}) {
		t.Fatalf("Workspaces[/repo/b] after main save = %+v, want [file:b2.go]", persisted2.Panel.Workspaces["/repo/b"])
	}
}

func TestMultiWindowQuitPromptsEveryDirtyWindow(t *testing.T) {
	t.Parallel()

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := newMultiWindowMockHost()
	shell := bridge.BindShell(svc)
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "win-1", Kind: bridge.WindowKindProject, Root: "/repo/a"})

	svc.SetUnsavedEditors(ctxForWindow("main"), 1)
	svc.SetUnsavedEditors(ctxForWindow("win-1"), 2)

	// First quit attempt prompts main and blocks quit.
	if shell.CheckCanCloseOrEmitPrompt() {
		t.Fatal("first quit attempt should be blocked while main and win-1 are dirty")
	}
	if got := host.eventsFor("main"); len(got) != 1 || got[0].name != bridge.EventConfirmUnsavedQuit {
		t.Fatalf("main quit events = %+v, want 1 EventConfirmUnsavedQuit", got)
	}
	if got := host.eventsFor("win-1"); len(got) != 0 {
		t.Fatalf("win-1 should not be prompted yet, got %+v", got)
	}

	// Main resolves its dirty buffers; quit must STILL block and now prompt win-1.
	svc.AllowForceQuit(ctxForWindow("main"))
	if shell.CheckCanCloseOrEmitPrompt() {
		t.Fatal("second quit attempt must still block while win-1 has unsaved editors")
	}
	if got := host.eventsFor("win-1"); len(got) != 1 || got[0].name != bridge.EventConfirmUnsavedQuit {
		t.Fatalf("win-1 quit events = %+v, want 1 EventConfirmUnsavedQuit", got)
	}

	// Once win-1 resolves too, quit is permitted.
	svc.AllowForceQuit(ctxForWindow("win-1"))
	if !shell.CheckCanCloseOrEmitPrompt() {
		t.Fatal("quit should be permitted once every dirty window has confirmed")
	}
}

func newBootstrapServiceForTest(t *testing.T, launch bridge.LaunchFlags) (*bridge.Service, *bridge.ShellHooks) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	svc := bridge.New(launch, "test")
	shell := bridge.BindShell(svc)
	t.Cleanup(func() { _ = shell.Close() })

	svc.SetDialForTest(func(_ context.Context, _ client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		c1, c2 := net.Pipe()
		sc := jsonrpc.New(c1)
		sc.Handle(protocol.MethodProjectList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return protocol.ProjectListResult{}, nil
		})
		sc.Handle(protocol.MethodSessionList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return protocol.SessionListResult{}, nil
		})
		sc.Handle(protocol.MethodRemoteList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return protocol.RemoteListResult{}, nil
		})
		go func() { _ = sc.Serve(ctx) }()
		t.Cleanup(func() { _ = sc.Close() })

		cli := client.New(c2)
		go func() { _ = cli.Serve(ctx) }()
		t.Cleanup(func() { _ = cli.Close() })

		return cli, &protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion}, nil
	}, nil)

	return svc, shell
}

func TestZeroWindowWakeupQueuesAndDrainsOnBootstrap(t *testing.T) {
	t.Parallel()

	svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
	host := newMultiWindowMockHost()
	shell.AttachHost(host)

	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})

	// Before Bootstrap, launch hand-offs and menu actions must queue instead of
	// emitting prematurely into an unmounted WebView.
	shell.DeliverWindowLaunch("main", bridge.LaunchFlags{SessionID: "s-notif"})
	shell.DeliverWindowMenuAction("main", "new-session")
	shell.DeliverWindowMenuAction("main", "command-palette")
	shell.DeliverWindowMenuAction("main", "   ") // whitespace ignored

	if got := host.eventsFor("main"); len(got) != 0 {
		t.Fatalf("events before Bootstrap = %+v, want none", got)
	}

	boot, err := svc.Bootstrap(ctxForWindow("main"))
	if err != nil {
		t.Fatalf("Bootstrap(main): %v", err)
	}
	if boot.InitialLaunch.SessionID != "s-notif" {
		t.Fatalf("InitialLaunch = %+v, want SessionID s-notif", boot.InitialLaunch)
	}
	if !slices.Equal(boot.PendingMenuActions, []string{"new-session", "command-palette"}) {
		t.Fatalf("PendingMenuActions = %v, want [new-session command-palette]", boot.PendingMenuActions)
	}

	// Re-registering spec on an already booted slot must not clobber bootstrapped.
	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})

	// After Bootstrap, deliveries emit directly via EmitWindowEvent.
	shell.DeliverWindowMenuAction("main", "open-settings")
	shell.DeliverWindowLaunch("main", bridge.LaunchFlags{SessionID: "s-live"})

	got := host.eventsFor("main")
	if len(got) != 2 {
		t.Fatalf("post-Bootstrap events = %+v, want 2", got)
	}
	if got[0].name != bridge.EventMenuAction || got[0].data != "open-settings" {
		t.Fatalf("event[0] = %+v, want EventMenuAction open-settings", got[0])
	}
	if launch, ok := got[1].data.(bridge.LaunchFlags); !ok || got[1].name != bridge.EventLaunchHandOff || launch.SessionID != "s-live" {
		t.Fatalf("event[1] = %+v, want EventLaunchHandOff s-live", got[1])
	}

	// Closing "main" (macOS zero-window state) resets its slot so the next
	// freshly opened "main" queues again until it completes Bootstrap.
	if err := shell.CloseWindow("main"); err != nil {
		t.Fatalf("CloseWindow(main): %v", err)
	}
	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
	shell.DeliverWindowMenuAction("main", "new-temp-session")

	if afterClose := host.eventsFor("main"); len(afterClose) != 2 {
		t.Fatalf("events after zero-window wakeup before Bootstrap = %+v, want still 2", afterClose)
	}
	boot2, err := svc.Bootstrap(ctxForWindow("main"))
	if err != nil {
		t.Fatalf("second Bootstrap(main): %v", err)
	}
	if !slices.Equal(boot2.PendingMenuActions, []string{"new-temp-session"}) {
		t.Fatalf("second PendingMenuActions = %v, want [new-temp-session]", boot2.PendingMenuActions)
	}
	if boot2.InitialLaunch.SessionID != "" {
		t.Fatalf("second InitialLaunch = %+v, want empty SessionID", boot2.InitialLaunch)
	}
}

func TestOpenWindowAllHandoffAndAction(t *testing.T) {
	t.Parallel()

	t.Run("already booted main emits handoff and action immediately", func(t *testing.T) {
		t.Parallel()

		svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
		host := newMultiWindowMockHost()
		shell.AttachHost(host)

		shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
		if _, err := svc.Bootstrap(ctxForWindow("main")); err != nil {
			t.Fatalf("Bootstrap(main): %v", err)
		}

		spec, err := svc.OpenWindow(ctxForWindow("win-1"), bridge.OpenWindowParams{
			Kind:      bridge.WindowKindAll,
			HostID:    "remote-a",
			Root:      "/srv/app",
			SessionID: "s-42",
			Action:    "new-session",
		})
		if err != nil {
			t.Fatalf("OpenWindow: %v", err)
		}
		if spec.Name != bridge.DefaultWindowName {
			t.Fatalf("spec.Name = %q, want %q", spec.Name, bridge.DefaultWindowName)
		}

		got := host.eventsFor("main")
		if len(got) != 2 {
			t.Fatalf("main events = %+v, want 2", got)
		}
		launch, ok := got[0].data.(bridge.LaunchFlags)
		if !ok || got[0].name != bridge.EventLaunchHandOff ||
			launch.HostID != "remote-a" || launch.WorkDir != "/srv/app" || launch.SessionID != "s-42" {
			t.Fatalf("event[0] = %+v, want EventLaunchHandOff{remote-a, /srv/app, s-42}", got[0])
		}
		if got[1].name != bridge.EventMenuAction || got[1].data != "new-session" {
			t.Fatalf("event[1] = %+v, want EventMenuAction new-session", got[1])
		}
	})

	t.Run("freshly created main drains handoff and action in BootstrapResult", func(t *testing.T) {
		t.Parallel()

		svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
		host := newMultiWindowMockHost()
		shell.AttachHost(host)

		spec, err := svc.OpenWindow(ctxForWindow("win-1"), bridge.OpenWindowParams{
			Kind:      bridge.WindowKindAll,
			HostID:    "remote-b",
			Root:      "/srv/beta",
			SessionID: "s-99",
			Action:    "open-sessions",
		})
		if err != nil {
			t.Fatalf("OpenWindow: %v", err)
		}
		if spec.Name != bridge.DefaultWindowName {
			t.Fatalf("spec.Name = %q, want %q", spec.Name, bridge.DefaultWindowName)
		}
		if got := host.eventsFor("main"); len(got) != 0 {
			t.Fatalf("events before Bootstrap = %+v, want none", got)
		}

		boot, err := svc.Bootstrap(ctxForWindow("main"))
		if err != nil {
			t.Fatalf("Bootstrap(main): %v", err)
		}
		if boot.InitialLaunch.HostID != "remote-b" || boot.InitialLaunch.WorkDir != "/srv/beta" || boot.InitialLaunch.SessionID != "s-99" {
			t.Fatalf("InitialLaunch = %+v, want {HostID:remote-b WorkDir:/srv/beta SessionID:s-99}", boot.InitialLaunch)
		}
		if !slices.Equal(boot.PendingMenuActions, []string{"open-sessions"}) {
			t.Fatalf("PendingMenuActions = %v, want [open-sessions]", boot.PendingMenuActions)
		}
	})

	t.Run("freshly created scoped window preserves NewWindow and WindowKind", func(t *testing.T) {
		t.Parallel()

		svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
		host := newMultiWindowMockHost()
		shell.AttachHost(host)

		spec, err := svc.OpenWindow(ctxForWindow("main"), bridge.OpenWindowParams{
			Kind:      bridge.WindowKindProject,
			HostID:    "h1",
			Root:      "/repo/a",
			SessionID: "s-7",
			Action:    "focus-files",
		})
		if err != nil {
			t.Fatalf("OpenWindow(project): %v", err)
		}
		// Mirror native windowManager.OpenOrFocus calling RegisterWindowSpec.
		shell.RegisterWindowSpec(*spec)

		boot, err := svc.Bootstrap(ctxForWindow(spec.Name))
		if err != nil {
			t.Fatalf("Bootstrap(%s): %v", spec.Name, err)
		}
		if !boot.InitialLaunch.NewWindow || boot.InitialLaunch.WindowKind != bridge.WindowKindProject {
			t.Fatalf("InitialLaunch scope = %+v, want NewWindow=true WindowKind=project", boot.InitialLaunch)
		}
		if boot.InitialLaunch.HostID != "h1" || boot.InitialLaunch.WorkDir != "/repo/a" || boot.InitialLaunch.SessionID != "s-7" {
			t.Fatalf("InitialLaunch target = %+v, want h1 /repo/a s-7", boot.InitialLaunch)
		}
		if !slices.Equal(boot.PendingMenuActions, []string{"focus-files"}) {
			t.Fatalf("PendingMenuActions = %v, want [focus-files]", boot.PendingMenuActions)
		}
	})

	t.Run("single-window host fallback delivers to DefaultWindowName", func(t *testing.T) {
		t.Parallel()

		svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
		host := &mockHost{}
		shell.AttachHost(host)

		// Before Bootstrap: queues for Bootstrap.
		if _, err := svc.OpenWindow(context.Background(), bridge.OpenWindowParams{
			Kind:      bridge.WindowKindAll,
			Root:      "/repo/single",
			SessionID: "s-single",
			Action:    "new-session",
		}); err != nil {
			t.Fatalf("OpenWindow(pre-boot): %v", err)
		}
		if !host.IsWindowFocused() {
			t.Fatal("expected single-window fallback to focus host window")
		}
		boot, err := svc.Bootstrap(context.Background())
		if err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}
		if boot.InitialLaunch.SessionID != "s-single" || boot.InitialLaunch.WorkDir != "/repo/single" {
			t.Fatalf("InitialLaunch = %+v, want s-single /repo/single", boot.InitialLaunch)
		}
		if !slices.Equal(boot.PendingMenuActions, []string{"new-session"}) {
			t.Fatalf("PendingMenuActions = %v, want [new-session]", boot.PendingMenuActions)
		}

		// After Bootstrap: emits directly via Host.EmitEvent.
		if _, err := svc.OpenWindow(context.Background(), bridge.OpenWindowParams{
			Kind:      bridge.WindowKindAll,
			SessionID: "s-after",
			Action:    "command-palette",
		}); err != nil {
			t.Fatalf("OpenWindow(post-boot): %v", err)
		}
		host.mu.Lock()
		events := slices.Clone(host.events)
		host.mu.Unlock()
		if !slices.Equal(events, []string{bridge.EventLaunchHandOff, bridge.EventMenuAction}) {
			t.Fatalf("single-window post-boot events = %v, want [%s %s]", events, bridge.EventLaunchHandOff, bridge.EventMenuAction)
		}
	})

	t.Run("Bootstrap racing inside OpenOrFocusWindow emits zero duplicate handoff", func(t *testing.T) {
		t.Parallel()

		svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
		host := newMultiWindowMockHost()
		shell.AttachHost(host)

		var bootDuringOpen *bridge.BootstrapResult
		var bootErr error
		host.onOpen = func(spec bridge.WindowSpec, params bridge.OpenWindowParams) {
			shell.RegisterWindowOpen(spec, params.Action)
			bootDuringOpen, bootErr = svc.BootstrapWindow(
				bridge.WithRuntimeClientID(ctxForWindow("main"), "cid-race"),
				spec.Name,
				"cid-race",
			)
		}

		spec, err := svc.OpenWindow(ctxForWindow("main"), bridge.OpenWindowParams{
			Kind:   bridge.WindowKindProject,
			HostID: "h1",
			Root:   "/repo/race",
			Action: "new-temp-session",
		})
		if err != nil {
			t.Fatalf("OpenWindow(race): %v", err)
		}
		if bootErr != nil {
			t.Fatalf("BootstrapWindow(race): %v", bootErr)
		}
		if bootDuringOpen.Window.Name != spec.Name || bootDuringOpen.Window.Kind != bridge.WindowKindProject {
			t.Fatalf("bootDuringOpen.Window = %+v, want %s project", bootDuringOpen.Window, spec.Name)
		}
		if bootDuringOpen.InitialLaunch.WorkDir != "/repo/race" || bootDuringOpen.InitialLaunch.HostID != "h1" {
			t.Fatalf("bootDuringOpen.InitialLaunch = %+v, want h1 /repo/race", bootDuringOpen.InitialLaunch)
		}
		if !slices.Equal(bootDuringOpen.PendingMenuActions, []string{"new-temp-session"}) {
			t.Fatalf("bootDuringOpen.PendingMenuActions = %v, want [new-temp-session]", bootDuringOpen.PendingMenuActions)
		}
		if got := host.eventsFor(spec.Name); len(got) != 0 {
			t.Fatalf("post-OpenWindow duplicate events = %+v, want none", got)
		}
	})

	t.Run("re-focusing already-booted project window skips redundant handoff", func(t *testing.T) {
		t.Parallel()

		svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
		host := newMultiWindowMockHost()
		shell.AttachHost(host)

		existingSpec := bridge.WindowSpec{
			Name:   "win-1",
			Kind:   bridge.WindowKindProject,
			HostID: "h1",
			Root:   "/repo/a",
		}
		shell.RegisterWindowSpec(existingSpec)
		if _, err := svc.Bootstrap(ctxForWindow("win-1")); err != nil {
			t.Fatalf("Bootstrap(win-1): %v", err)
		}
		host.reuseSpec = &existingSpec

		if _, err := svc.OpenWindow(ctxForWindow("main"), bridge.OpenWindowParams{
			Kind:   bridge.WindowKindProject,
			HostID: "h1",
			Root:   "/repo/a",
		}); err != nil {
			t.Fatalf("OpenWindow(re-focus): %v", err)
		}
		if got := host.eventsFor("win-1"); len(got) != 0 {
			t.Fatalf("re-focus events = %+v, want none", got)
		}

		// Explicit action on re-focus still delivers the menu action without resetting session.
		if _, err := svc.OpenWindow(ctxForWindow("main"), bridge.OpenWindowParams{
			Kind:   bridge.WindowKindProject,
			HostID: "h1",
			Root:   "/repo/a",
			Action: "new-temp-session",
		}); err != nil {
			t.Fatalf("OpenWindow(re-focus with action): %v", err)
		}
		got := host.eventsFor("win-1")
		if len(got) != 1 || got[0].name != bridge.EventMenuAction || got[0].data != "new-temp-session" {
			t.Fatalf("re-focus action events = %+v, want [EventMenuAction new-temp-session]", got)
		}
	})
}

func TestBootstrapWindowBindsRuntimeClientAndRejectsUnknownHint(t *testing.T) {
	t.Parallel()

	svc, shell := newBootstrapServiceForTest(t, bridge.LaunchFlags{})
	host := newMultiWindowMockHost()
	shell.AttachHost(host)

	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "win-1", Kind: bridge.WindowKindProject, Root: "/repo/scoped"})

	// Simulate Wails fallback where WindowNameFromContext returns "main" even
	// though the WebView was opened at /?window=win-1 with runtime client cid-1.
	fallbackCtx := bridge.WithRuntimeClientID(ctxForWindow("main"), "cid-1")
	boot, err := svc.BootstrapWindow(fallbackCtx, "win-1", "cid-1")
	if err != nil {
		t.Fatalf("BootstrapWindow(win-1): %v", err)
	}
	if boot.Window.Name != "win-1" || boot.Window.Kind != bridge.WindowKindProject || boot.Window.Root != "/repo/scoped" {
		t.Fatalf("boot.Window = %+v, want win-1 project /repo/scoped", boot.Window)
	}
	if boot.InitialLaunch.WorkDir != "/repo/scoped" || boot.InitialLaunch.WindowKind != bridge.WindowKindProject {
		t.Fatalf("boot.InitialLaunch = %+v, want /repo/scoped project", boot.InitialLaunch)
	}

	// Subsequent RPCs carrying cid-1 must route to win-1 even if ctx still says "main".
	svc.SetWindowTitle(fallbackCtx, "scoped — Sagittarius")
	host.mu.Lock()
	gotTitle := host.titles["win-1"]
	mainTitle := host.titles["main"]
	host.mu.Unlock()
	if gotTitle != "scoped — Sagittarius" || mainTitle != "" {
		t.Fatalf("titles = win-1:%q main:%q, want win-1 updated only", gotTitle, mainTitle)
	}

	// Unregistered hint must not fabricate a new slot; falls back to main.
	spoofCtx := bridge.WithRuntimeClientID(ctxForWindow("main"), "cid-spoof")
	spoofBoot, err := svc.BootstrapWindow(spoofCtx, "win-unregistered", "cid-spoof")
	if err != nil {
		t.Fatalf("BootstrapWindow(unregistered): %v", err)
	}
	if spoofBoot.Window.Name != "main" || spoofBoot.Window.Kind != bridge.WindowKindAll {
		t.Fatalf("spoofBoot.Window = %+v, want main all", spoofBoot.Window)
	}

	// Closing win-1 cleans up cid-1's binding.
	if err := shell.CloseWindow("win-1"); err != nil {
		t.Fatalf("CloseWindow(win-1): %v", err)
	}
	svc.SetWindowTitle(fallbackCtx, "main — Sagittarius")
	host.mu.Lock()
	afterCloseMainTitle := host.titles["main"]
	host.mu.Unlock()
	if afterCloseMainTitle != "main — Sagittarius" {
		t.Fatalf("main title after win-1 close = %q, want %q", afterCloseMainTitle, "main — Sagittarius")
	}
}

func TestProjectOpenRebindsCanonicalSymlinkWindowSpec(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := newMultiWindowMockHost()
	shell := bridge.BindShell(svc)
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	svc.SetDialForTest(func(_ context.Context, _ client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		c1, c2 := net.Pipe()
		sc := jsonrpc.New(c1)
		sc.Handle(protocol.MethodProjectOpen, func(_ context.Context, _ json.RawMessage) (any, error) {
			return protocol.ProjectRef{Root: "/private/tmp/real-repo"}, nil
		})
		go func() { _ = sc.Serve(ctx) }()
		t.Cleanup(func() { _ = sc.Close() })

		cli := client.New(c2)
		go func() { _ = cli.Serve(ctx) }()
		t.Cleanup(func() { _ = cli.Close() })
		return cli, &protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion}, nil
	}, nil)

	shell.RegisterWindowSpec(bridge.WindowSpec{
		Name: "win-1",
		Kind: bridge.WindowKindProject,
		Root: "/tmp/symlink-repo",
	})
	proj, err := svc.ProjectOpen(ctxForWindow("win-1"), "/tmp/symlink-repo")
	if err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}
	if proj.Root != "/private/tmp/real-repo" {
		t.Fatalf("proj.Root = %q, want /private/tmp/real-repo", proj.Root)
	}
	host.mu.Lock()
	updated := slices.Clone(host.updatedSpecs)
	host.mu.Unlock()
	if len(updated) != 1 || updated[0].Name != "win-1" || updated[0].Root != "/private/tmp/real-repo" {
		t.Fatalf("updatedSpecs = %+v, want win-1 rebound to /private/tmp/real-repo", updated)
	}
}

func TestSecondInstanceDefaultSocketPreservesLiveWindowClients(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	defaultSock, err := client.DefaultSocketPath()
	if err != nil {
		t.Fatalf("DefaultSocketPath: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := newMultiWindowMockHost()
	shell := bridge.BindShell(svc)
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	var dialMu sync.Mutex
	dialCount := 0
	svc.SetDialForTest(func(_ context.Context, _ client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		dialMu.Lock()
		dialCount++
		dialMu.Unlock()

		c1, c2 := net.Pipe()
		sc := jsonrpc.New(c1)
		sc.Handle(protocol.MethodProjectList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return protocol.ProjectListResult{}, nil
		})
		sc.Handle(protocol.MethodSessionList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return protocol.SessionListResult{}, nil
		})
		sc.Handle(protocol.MethodRemoteList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return protocol.RemoteListResult{}, nil
		})
		go func() { _ = sc.Serve(ctx) }()
		t.Cleanup(func() { _ = sc.Close() })

		cli := client.New(c2)
		go func() { _ = cli.Serve(ctx) }()
		t.Cleanup(func() { _ = cli.Close() })
		return cli, &protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion}, nil
	}, nil)

	shell.RegisterWindowSpec(bridge.WindowSpec{Name: "main", Kind: bridge.WindowKindAll})
	if _, err := svc.Bootstrap(ctxForWindow("main")); err != nil {
		t.Fatalf("Bootstrap(main): %v", err)
	}

	var raceSpecName string
	var bootErr error
	host.onOpen = func(spec bridge.WindowSpec, params bridge.OpenWindowParams) {
		raceSpecName = spec.Name
		shell.RegisterWindowOpen(spec, params.Action)
		_, bootErr = svc.BootstrapWindow(
			bridge.WithRuntimeClientID(ctxForWindow("main"), "cid-second"),
			spec.Name,
			"cid-second",
		)
	}

	// Simulate CLI hand-off passing the explicit default socket while main
	// booted from Finder with socketPath == "".
	shell.HandleSecondInstance(bridge.LaunchFlags{
		SocketPath: defaultSock,
		WorkDir:    "/repo/second",
		NewWindow:  true,
		WindowKind: bridge.WindowKindProject,
	})
	if bootErr != nil {
		t.Fatalf("BootstrapWindow during second-instance open: %v", bootErr)
	}

	// main's existing daemon client must stay alive (reused without re-dialing).
	if _, err := svc.ProjectList(ctxForWindow("main")); err != nil {
		t.Fatalf("main ProjectList after second instance: %v", err)
	}
	dialMu.Lock()
	gotDials := dialCount
	dialMu.Unlock()
	if gotDials != 2 {
		t.Fatalf("dialCount = %d, want 2 (main + win-1; main must not be disconnected)", gotDials)
	}
	if got := host.eventsFor(raceSpecName); len(got) != 0 {
		t.Fatalf("duplicate events on %s after second-instance race = %+v, want none", raceSpecName, got)
	}
}
