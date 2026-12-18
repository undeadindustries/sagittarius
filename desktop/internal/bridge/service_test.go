package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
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

type mockHost struct {
	mu             sync.Mutex
	focused        bool
	authGranted    bool
	authGrantedSet bool
	authErr        error
	sendNotifErr   error
	events         []string
	eventPayloads  []any
	notifications  []string
	removedNotifs  []string
	trayCounts     []int
	attentionCalls int
}

func (m *mockHost) EmitEvent(name string, data any) {
	m.mu.Lock()
	m.events = append(m.events, name)
	m.eventPayloads = append(m.eventPayloads, data)
	m.mu.Unlock()
}

func (m *mockHost) ShowAndFocusWindow() {
	m.mu.Lock()
	m.focused = true
	m.mu.Unlock()
}

func (m *mockHost) IsWindowFocused() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.focused
}

func (m *mockHost) PickDirectory(_, _ string) (string, error) { return "", nil }
func (m *mockHost) PickImageFiles() ([]string, error)         { return nil, nil }
func (m *mockHost) PickAttachFiles() ([]string, error)        { return nil, nil }
func (m *mockHost) PickTextFile(_, _ string) (string, error)  { return "", nil }
func (m *mockHost) SaveFileDialog(_, _ string) (string, error) {
	return "", nil
}
func (m *mockHost) RevealInFileManager(string) error { return nil }
func (m *mockHost) OpenInDefaultApp(string) error    { return nil }
func (m *mockHost) OpenURL(string) error             { return nil }
func (m *mockHost) SetClipboardText(string) error    { return nil }
func (m *mockHost) RequestNotificationAuth() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.authErr != nil {
		return false, m.authErr
	}
	if !m.authGrantedSet {
		return true, nil
	}
	return m.authGranted, nil
}

func (m *mockHost) SendNotification(id, title, _, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendNotifErr != nil {
		return m.sendNotifErr
	}
	m.notifications = append(m.notifications, id+":"+title)
	return nil
}

func (m *mockHost) RemoveNotification(id string) {
	m.mu.Lock()
	m.removedNotifs = append(m.removedNotifs, id)
	m.mu.Unlock()
}

func (m *mockHost) UpdateTrayPending(count int) {
	m.mu.Lock()
	m.trayCounts = append(m.trayCounts, count)
	m.mu.Unlock()
}

func (m *mockHost) RequestUserAttention() {
	m.mu.Lock()
	m.attentionCalls++
	m.mu.Unlock()
}

func TestBridgeNotificationGatingAndApprovalLifecycle(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	c1, c2 := net.Pipe()
	serverConn := jsonrpc.New(c1)
	serverConn.Handle(protocol.MethodDaemonInfo, func(_ context.Context, _ json.RawMessage) (any, error) {
		return protocol.DaemonDescriptor{Version: "test", PID: 1}, nil
	})
	serverConn.Handle(protocol.MethodInteractionRespond, func(_ context.Context, _ json.RawMessage) (any, error) {
		return protocol.InteractionRespondResult{OK: true}, nil
	})
	go func() { _ = serverConn.Serve(ctx) }()
	t.Cleanup(func() { _ = serverConn.Close() })

	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	host := &mockHost{focused: false}
	svc := bridge.New(bridge.LaunchFlags{SessionID: "s-1"}, "test")
	bridge.BindShell(svc).AttachHost(host)
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	// 1. Unfocused window receives native notification + tray badge = 1.
	err := serverConn.Notify(ctx, protocol.NotifyEvent, protocol.Event{
		SessionID: "s-1",
		Seq:       1,
		Type:      protocol.EventInteractionRequest,
		Interaction: &protocol.InteractionPayload{
			InteractionID: "int-1",
			Kind:          protocol.InteractionConfirm,
			ToolName:      "write_file",
			Text:          "Write hello.txt",
		},
	})
	if err != nil {
		t.Fatalf("Notify(interaction_request): %v", err)
	}

	// Wait for both pending approval registration and async notification
	// delivery: handleDaemonLifecycleEvent updates pendingApprovals before
	// invoking maybeNotifyInteraction.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		n := len(host.notifications)
		a := host.attentionCalls
		host.mu.Unlock()
		if svc.PendingApprovalCount() == 1 && n == 1 && a == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := svc.PendingApprovalCount(); got != 1 {
		t.Fatalf("PendingApprovalCount = %d, want 1", got)
	}

	host.mu.Lock()
	notifCount := len(host.notifications)
	attCount := host.attentionCalls
	trayAfterFirst := slices.Clone(host.trayCounts)
	host.mu.Unlock()
	if notifCount != 1 {
		t.Fatalf("notifications sent = %d, want 1 when unfocused", notifCount)
	}
	if attCount != 1 {
		t.Fatalf("attentionCalls = %d, want 1 bounce when unfocused", attCount)
	}
	if !slices.Equal(trayAfterFirst, []int{1}) {
		t.Fatalf("trayCounts = %v, want [1]", trayAfterFirst)
	}

	// Replayed interaction_request for the same ID must not double-bounce or double-notify.
	if err := serverConn.Notify(ctx, protocol.NotifyEvent, protocol.Event{
		SessionID: "s-1",
		Seq:       1,
		Type:      protocol.EventInteractionRequest,
		Interaction: &protocol.InteractionPayload{
			InteractionID: "int-1",
			Kind:          protocol.InteractionConfirm,
			ToolName:      "write_file",
			Text:          "Write hello.txt",
		},
	}); err != nil {
		t.Fatalf("Notify(duplicate interaction_request): %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	host.mu.Lock()
	if host.attentionCalls != 1 || len(host.notifications) != 1 {
		t.Fatalf("duplicate interaction_request bounced/notified again: attention=%d notifs=%d", host.attentionCalls, len(host.notifications))
	}
	host.mu.Unlock()

	// 2. Resolving interaction clears badge and removes delivered notification.
	if err := serverConn.Notify(ctx, protocol.NotifyEvent, protocol.Event{
		SessionID:     "s-1",
		Seq:           2,
		Type:          protocol.EventInteractionResolved,
		InteractionID: "int-1",
		Decision:      protocol.DecisionOnce,
		AnsweredBy:    "tui-other",
	}); err != nil {
		t.Fatalf("Notify(interaction_resolved): %v", err)
	}
	for svc.PendingApprovalCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := svc.PendingApprovalCount(); got != 0 {
		t.Fatalf("PendingApprovalCount after resolve = %d, want 0", got)
	}

	// 3. Focused window suppresses native OS notification while still updating tray.
	host.ShowAndFocusWindow()
	if err := serverConn.Notify(ctx, protocol.NotifyEvent, protocol.Event{
		SessionID: "s-1",
		Seq:       3,
		Type:      protocol.EventInteractionRequest,
		Interaction: &protocol.InteractionPayload{
			InteractionID: "int-2",
			Kind:          protocol.InteractionConfirm,
			ToolName:      "edit",
			Text:          "Edit main.go",
		},
	}); err != nil {
		t.Fatalf("Notify(focused interaction_request): %v", err)
	}
	for svc.PendingApprovalCount() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	host.mu.Lock()
	notifCountAfter := len(host.notifications)
	attCountAfter := host.attentionCalls
	trayFinal := slices.Clone(host.trayCounts)
	host.mu.Unlock()
	if notifCountAfter != 1 {
		t.Fatalf("notifications sent = %d, want 1 (focused window must not spam OS notifications)", notifCountAfter)
	}
	if attCountAfter != 1 {
		t.Fatalf("attentionCalls = %d, want 1 (focused window must not bounce Dock)", attCountAfter)
	}
	if len(trayFinal) < 3 || trayFinal[len(trayFinal)-2] != 0 || trayFinal[len(trayFinal)-1] != 1 {
		t.Fatalf("trayCounts = %v, want resolve->0 then focused request->1", trayFinal)
	}
}

func TestBridgeSurfacesNotificationAuthAndSendErrorsOnce(t *testing.T) {
	t.Parallel()

	t.Run("auth error surfaced", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("notifications require a valid bundle identifier")
		host := &mockHost{authErr: wantErr}
		svc := bridge.New(bridge.LaunchFlags{}, "test")
		bridge.BindShell(svc).AttachHost(host)

		granted, err := svc.RequestNotificationPermission()
		if granted || !errors.Is(err, wantErr) {
			t.Fatalf("RequestNotificationPermission() = (%v, %v), want (false, %v)", granted, err, wantErr)
		}
	})

	t.Run("auth denied surfaced", func(t *testing.T) {
		t.Parallel()
		host := &mockHost{authGrantedSet: true, authGranted: false}
		svc := bridge.New(bridge.LaunchFlags{}, "test")
		bridge.BindShell(svc).AttachHost(host)

		granted, err := svc.RequestNotificationPermission()
		if err != nil || granted {
			t.Fatalf("RequestNotificationPermission() = (%v, %v), want (false, nil)", granted, err)
		}
	})

	t.Run("send failure still bounces dock and emits warning once", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)

		c1, c2 := net.Pipe()
		serverConn := jsonrpc.New(c1)
		go func() { _ = serverConn.Serve(ctx) }()
		t.Cleanup(func() { _ = serverConn.Close() })

		cli := client.New(c2)
		go func() { _ = cli.Serve(ctx) }()
		t.Cleanup(func() { _ = cli.Close() })

		host := &mockHost{
			focused:      false,
			sendNotifErr: errors.New("notification center unavailable"),
		}
		svc := bridge.New(bridge.LaunchFlags{SessionID: "s-warn"}, "test")
		bridge.BindShell(svc).AttachHost(host)
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		for i, iid := range []string{"int-a", "int-b"} {
			if err := serverConn.Notify(ctx, protocol.NotifyEvent, protocol.Event{
				SessionID: "s-warn",
				Seq:       uint64(i + 1),
				Type:      protocol.EventInteractionRequest,
				Interaction: &protocol.InteractionPayload{
					InteractionID: iid,
					Kind:          protocol.InteractionConfirm,
					ToolName:      "edit",
				},
			}); err != nil {
				t.Fatalf("Notify(%s): %v", iid, err)
			}
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			host.mu.Lock()
			att := host.attentionCalls
			warn := slices.Contains(host.events, bridge.EventNotificationWarning)
			host.mu.Unlock()
			if svc.PendingApprovalCount() == 2 && att == 2 && warn {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := svc.PendingApprovalCount(); got != 2 {
			t.Fatalf("PendingApprovalCount = %d, want 2", got)
		}

		host.mu.Lock()
		defer host.mu.Unlock()
		if host.attentionCalls != 2 {
			t.Fatalf("attentionCalls = %d, want 2 bounces despite notification failure", host.attentionCalls)
		}
		warnCount := 0
		for _, evName := range host.events {
			if evName == bridge.EventNotificationWarning {
				warnCount++
			}
		}
		if warnCount != 1 {
			t.Fatalf("EventNotificationWarning emitted %d times, want 1; events=%v", warnCount, host.events)
		}
	})
}

func TestReadImageBlocksValidatesLimitAndMIME(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	pngPath := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(pngPath, []byte{0x89, 'P', 'N', 'G'}, 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, err := bridge.ReadImageBlocks([]string{pngPath})
	if err != nil || len(blocks) != 1 || blocks[0].MIMEType != protocol.MIMEPNG {
		t.Fatalf("ReadImageBlocks(png) = %+v, err=%v", blocks, err)
	}

	badExt := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(badExt, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.ReadImageBlocks([]string{badExt}); err == nil {
		t.Fatal("ReadImageBlocks(.txt) succeeded, want unsupported format error")
	}
}

func TestOpsInvokeBroadcastsListsChanged(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		params        protocol.OpsInvokeParams
		rpcErr        error
		wantBroadcast bool
	}{
		{
			name:          "raw op chat keep with empty path",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "chat keep"},
			wantBroadcast: true,
		},
		{
			name:          "raw op chat rename with empty path",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "chat rename New Title"},
			wantBroadcast: true,
		},
		{
			name:          "leading slash op chat fork",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "/chat fork"},
			wantBroadcast: true,
		},
		{
			name:          "raw op chat temp",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "chat temp"},
			wantBroadcast: true,
		},
		{
			name:          "raw op chat save",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "chat save"},
			wantBroadcast: true,
		},
		{
			name:          "structured path chat rename",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Path: []string{"chat", "rename"}, Args: "Title"},
			wantBroadcast: true,
		},
		{
			name:          "non-mutating chat op",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "chat list"},
			wantBroadcast: false,
		},
		{
			name:          "unrelated op",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "/help"},
			wantBroadcast: false,
		},
		{
			name:          "mutating op that fails on daemon does not broadcast",
			params:        protocol.OpsInvokeParams{SessionID: "s-1", Op: "chat keep"},
			rpcErr:        &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: "boom"},
			wantBroadcast: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Cleanup(cancel)

			c1, c2 := net.Pipe()
			sc := jsonrpc.New(c1)
			sc.Handle(protocol.MethodOpsInvoke, func(_ context.Context, _ json.RawMessage) (any, error) {
				if tc.rpcErr != nil {
					return nil, tc.rpcErr
				}
				return protocol.OpsInvokeResult{Handled: true}, nil
			})
			go func() { _ = sc.Serve(ctx) }()
			t.Cleanup(func() { _ = sc.Close() })

			cli := client.New(c2)
			go func() { _ = cli.Serve(ctx) }()
			t.Cleanup(func() { _ = cli.Close() })

			host := &mockHost{focused: true}
			svc := bridge.New(bridge.LaunchFlags{}, "test")
			shell := bridge.BindShell(svc)
			shell.AttachHost(host)
			t.Cleanup(func() { _ = shell.Close() })
			svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion})

			_, err := svc.OpsInvoke(ctx, tc.params)
			if (err != nil) != (tc.rpcErr != nil) {
				t.Fatalf("OpsInvoke err = %v, want rpcErr=%v", err, tc.rpcErr)
			}

			host.mu.Lock()
			broadcasted := slices.Contains(host.events, bridge.EventListsChanged)
			events := slices.Clone(host.events)
			host.mu.Unlock()
			if broadcasted != tc.wantBroadcast {
				t.Fatalf("EventListsChanged broadcasted=%v (events=%v), want %v", broadcasted, events, tc.wantBroadcast)
			}
		})
	}
}

func TestOpenExternalURLRejectsUnsafeSchemes(t *testing.T) {
	t.Parallel()

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	shell := bridge.BindShell(svc)
	shell.AttachHost(&mockHost{focused: true})
	t.Cleanup(func() { _ = shell.Close() })

	for _, bad := range []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"smb://attacker/share",
		"https://example.com/with space",
	} {
		if err := svc.OpenExternalURL(bad); err == nil {
			t.Errorf("OpenExternalURL(%q) succeeded, want error", bad)
		}
	}
	for _, good := range []string{
		"https://mcp.clickup.com/oauth/authorize?client_id=1&state=abc",
		"http://127.0.0.1:54321/callback",
	} {
		if err := svc.OpenExternalURL(good); err != nil {
			t.Errorf("OpenExternalURL(%q) error = %v", good, err)
		}
	}
}
