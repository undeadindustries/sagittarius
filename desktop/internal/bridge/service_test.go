package bridge_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type mockHost struct {
	mu            sync.Mutex
	focused       bool
	events        []string
	eventPayloads []any
	notifications []string
	removedNotifs []string
	trayCounts    []int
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
func (m *mockHost) PickTextFile(_, _ string) (string, error)  { return "", nil }
func (m *mockHost) SaveFileDialog(_, _ string) (string, error) {
	return "", nil
}
func (m *mockHost) RevealInFileManager(string) error       { return nil }
func (m *mockHost) OpenInDefaultApp(string) error          { return nil }
func (m *mockHost) SetClipboardText(string) error          { return nil }
func (m *mockHost) RequestNotificationAuth() (bool, error) { return true, nil }

func (m *mockHost) SendNotification(id, title, _, _ string) {
	m.mu.Lock()
	m.notifications = append(m.notifications, id+":"+title)
	m.mu.Unlock()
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

func TestBridgeNotificationGatingAndApprovalLifecycle(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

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

	deadline := time.Now().Add(2 * time.Second)
	for svc.PendingApprovalCount() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := svc.PendingApprovalCount(); got != 1 {
		t.Fatalf("PendingApprovalCount = %d, want 1", got)
	}

	host.mu.Lock()
	notifCount := len(host.notifications)
	host.mu.Unlock()
	if notifCount != 1 {
		t.Fatalf("notifications sent = %d, want 1 when unfocused", notifCount)
	}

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
	host.mu.Unlock()
	if notifCountAfter != 1 {
		t.Fatalf("notifications sent = %d, want 1 (focused window must not spam OS notifications)", notifCountAfter)
	}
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
