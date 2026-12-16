package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type wmMockHost struct {
	mu           sync.Mutex
	windowEvents map[string][]string
	windowData   map[string][]any
}

func newWMMockHost() *wmMockHost {
	return &wmMockHost{
		windowEvents: make(map[string][]string),
		windowData:   make(map[string][]any),
	}
}

func (h *wmMockHost) EmitEvent(name string, data any) {
	h.EmitWindowEvent(bridge.DefaultWindowName, name, data)
}
func (h *wmMockHost) ShowAndFocusWindow()                        {}
func (h *wmMockHost) IsWindowFocused() bool                      { return true }
func (h *wmMockHost) PickDirectory(_, _ string) (string, error)  { return "", nil }
func (h *wmMockHost) PickImageFiles() ([]string, error)          { return nil, nil }
func (h *wmMockHost) PickAttachFiles() ([]string, error)         { return nil, nil }
func (h *wmMockHost) PickTextFile(_, _ string) (string, error)   { return "", nil }
func (h *wmMockHost) SaveFileDialog(_, _ string) (string, error) { return "", nil }
func (h *wmMockHost) RevealInFileManager(string) error           { return nil }
func (h *wmMockHost) OpenInDefaultApp(string) error              { return nil }
func (h *wmMockHost) OpenURL(string) error                       { return nil }
func (h *wmMockHost) SetClipboardText(string) error              { return nil }
func (h *wmMockHost) RequestNotificationAuth() (bool, error)     { return true, nil }
func (h *wmMockHost) SendNotification(_, _, _, _ string) error   { return nil }
func (h *wmMockHost) RemoveNotification(string)                  {}
func (h *wmMockHost) UpdateTrayPending(int)                      {}
func (h *wmMockHost) RequestUserAttention()                      {}

func (h *wmMockHost) WindowNameFromContext(_ context.Context) string { return bridge.DefaultWindowName }
func (h *wmMockHost) EmitWindowEvent(winName, name string, data any) {
	h.mu.Lock()
	h.windowEvents[winName] = append(h.windowEvents[winName], name)
	h.windowData[winName] = append(h.windowData[winName], data)
	h.mu.Unlock()
}
func (h *wmMockHost) OpenOrFocusWindow(params bridge.OpenWindowParams) (bridge.WindowSpec, error) {
	return bridge.WindowSpec{Name: bridge.DefaultWindowName, Kind: params.Kind}, nil
}
func (h *wmMockHost) FocusWindow(string)                  {}
func (h *wmMockHost) FocusWindowForSession(string) string { return bridge.DefaultWindowName }
func (h *wmMockHost) SetWindowTitle(string, string)       {}
func (h *wmMockHost) CloseWindow(string)                  {}

func startFakeBootstrapSocket(t *testing.T, ctx context.Context) string {
	t.Helper()
	// Keep the socket path short to stay within macOS's 104-byte sun_path limit.
	dir, err := os.MkdirTemp("", "sag-wm-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen(unix): %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			sc := jsonrpc.New(conn)
			sc.Handle(protocol.MethodInitialize, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.InitializeResult{
					ProtocolVersion: protocol.ProtocolVersion,
					Daemon:          protocol.DaemonDescriptor{Version: "test", PID: os.Getpid()},
				}, nil
			})
			sc.Handle(protocol.MethodProjectList, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.ProjectListResult{}, nil
			})
			sc.Handle(protocol.MethodSessionList, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.SessionListResult{}, nil
			})
			sc.Handle(protocol.MethodRemoteList, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.RemoteListResult{}, nil
			})
			go func() {
				_ = sc.Serve(ctx)
				_ = sc.Close()
			}()
		}
	}()
	return sockPath
}

func TestWindowManagerDeliverRoutesThroughShellHooks(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sockPath := startFakeBootstrapSocket(t, ctx)

	svc := bridge.New(bridge.LaunchFlags{SocketPath: sockPath}, "test")
	shell := bridge.BindShell(svc)
	host := newWMMockHost()
	shell.AttachHost(host)
	t.Cleanup(func() { _ = shell.Close() })

	wm := newWindowManager(nil, shell, 0)

	// Before Bootstrap, DeliverMenuAction and DeliverLaunch must queue in ShellHooks.
	wm.DeliverLaunch(bridge.DefaultWindowName, bridge.LaunchFlags{SessionID: "s-wake"})
	wm.DeliverMenuAction(bridge.DefaultWindowName, "new-session")
	wm.DeliverMenuAction(bridge.DefaultWindowName, "  ")

	host.mu.Lock()
	preEvents := slices.Clone(host.windowEvents[bridge.DefaultWindowName])
	host.mu.Unlock()
	if len(preEvents) != 0 {
		t.Fatalf("events before Bootstrap = %v, want none", preEvents)
	}

	boot, err := svc.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if boot.InitialLaunch.SessionID != "s-wake" {
		t.Fatalf("InitialLaunch = %+v, want SessionID s-wake", boot.InitialLaunch)
	}
	if !slices.Equal(boot.PendingMenuActions, []string{"new-session"}) {
		t.Fatalf("PendingMenuActions = %v, want [new-session]", boot.PendingMenuActions)
	}

	// After Bootstrap, DeliverMenuAction and DeliverLaunch emit directly.
	wm.DeliverMenuAction(bridge.DefaultWindowName, "command-palette")
	wm.DeliverLaunch(bridge.DefaultWindowName, bridge.LaunchFlags{SessionID: "s-focus"})

	host.mu.Lock()
	postEvents := slices.Clone(host.windowEvents[bridge.DefaultWindowName])
	postData := slices.Clone(host.windowData[bridge.DefaultWindowName])
	host.mu.Unlock()
	if !slices.Equal(postEvents, []string{bridge.EventMenuAction, bridge.EventLaunchHandOff}) {
		t.Fatalf("post-Bootstrap events = %v, want [%s %s]", postEvents, bridge.EventMenuAction, bridge.EventLaunchHandOff)
	}
	if postData[0] != "command-palette" {
		t.Fatalf("menu payload = %#v, want command-palette", postData[0])
	}
	if launch, ok := postData[1].(bridge.LaunchFlags); !ok || launch.SessionID != "s-focus" {
		t.Fatalf("launch payload = %#v, want SessionID s-focus", postData[1])
	}

	// Nil shell fallback must not panic when no native window exists.
	noShellWM := newWindowManager(nil, nil, 0)
	noShellWM.DeliverMenuAction("main", "new-session")
	noShellWM.DeliverLaunch("main", bridge.LaunchFlags{SessionID: "s-none"})
}
