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
	seq           int
}

func newMultiWindowMockHost() *multiWindowMockHost {
	return &multiWindowMockHost{
		windowEvents: make(map[string][]winEmittedEvent),
		titles:       make(map[string]string),
	}
}

var _ bridge.MultiWindowHost = (*multiWindowMockHost)(nil)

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
	defer h.mu.Unlock()
	h.openedWindows = append(h.openedWindows, params)
	name := bridge.DefaultWindowName
	if params.Kind != bridge.WindowKindAll {
		h.seq++
		name = fmt.Sprintf("win-%d", h.seq)
	}
	return bridge.WindowSpec{
		Name:      name,
		Kind:      params.Kind,
		HostID:    params.HostID,
		Root:      params.Root,
		SessionID: params.SessionID,
	}, nil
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
	defer cancel()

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

		srvMu.Lock()
		serverConns = append(serverConns, sc)
		srvMu.Unlock()

		cli := client.New(c2)
		go func() { _ = cli.Serve(ctx) }()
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
