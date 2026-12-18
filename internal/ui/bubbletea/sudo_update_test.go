package bubbletea

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
)

type stubReconnectorApp struct {
	reconnectCalls int
	reconnectErr   error
}

func (s *stubReconnectorApp) HandleInput(context.Context, string) (<-chan ui.StreamEvent, error) {
	ch := make(chan ui.StreamEvent)
	close(ch)
	return ch, nil
}

func (s *stubReconnectorApp) ReconnectAfterDaemonRestart(context.Context) error {
	s.reconnectCalls++
	return s.reconnectErr
}

// collectCmdMsgs executes cmd and recursively expands any tea.BatchMsg so tests
// can inspect every emitted tea.Msg deterministically.
func collectCmdMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, sub := range batch {
			out = append(out, collectCmdMsgs(sub)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func hasEnableMouseCellMotion(msgs []tea.Msg) bool {
	want := tea.EnableMouseCellMotion()
	for _, msg := range msgs {
		if msg == want {
			return true
		}
	}
	return false
}

func TestModelExecSudoUpdateSuccessAndDaemonNotify(t *testing.T) {
	app := &stubReconnectorApp{}
	m := newModel(ui.Options{}, app, nil)
	m.ctx = context.Background()

	var (
		execCalled   bool
		gotTarget    string
		gotVersion   string
		notifyCalled bool
	)
	m.execSudoUpdateFn = func(targetPath, version string) tea.Cmd {
		execCalled = true
		gotTarget = targetPath
		gotVersion = version
		return func() tea.Msg {
			return sudoUpdateDoneMsg{version: version, targetPath: targetPath, err: nil}
		}
	}
	m.notifyDaemonUpdatedFn = func(_ context.Context, targetPath string) pkgclient.DaemonUpdateStatus {
		notifyCalled = true
		if targetPath != "/usr/local/bin/sagittarius" {
			t.Errorf("notifyDaemonUpdated targetPath = %q", targetPath)
		}
		return pkgclient.DaemonUpdateRestarted
	}

	reply := make(chan ui.ConfirmDecision, 1)
	m.handleStream(ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     "self_update",
		ToolCallID:   "self_update",
		Text:         "Run sudo?",
		ConfirmReply: reply,
		OneShotOnly:  true,
	})
	m.sendConfirm(ui.ConfirmOnce)

	_, execCmd := m.handleStream(ui.StreamEvent{
		Type:          ui.StreamExecSudoUpdate,
		ToolName:      "self_update",
		ToolCallID:    "self_update",
		Text:          "/usr/local/bin/sagittarius",
		UpdateVersion: "v0.30.2",
	})
	if !execCalled || gotTarget != "/usr/local/bin/sagittarius" || gotVersion != "v0.30.2" {
		t.Fatalf("execSudoUpdateFn not invoked properly: called=%v target=%q version=%q", execCalled, gotTarget, gotVersion)
	}

	// StreamDone arrives right after StreamExecSudoUpdate; model must remain busy
	// until sudo finishes and daemon notification completes.
	m.handleStream(ui.StreamEvent{Type: ui.StreamDone})
	if !m.busy || !m.sudoUpdateInFlight {
		t.Fatalf("expected busy=true and sudoUpdateInFlight=true after StreamDone, got busy=%v inFlight=%v", m.busy, m.sudoUpdateInFlight)
	}

	// Run injected exec command -> sudoUpdateDoneMsg -> returns batched mouse restore + notify tea.Cmd.
	doneMsg := execCmd()
	nextModel, notifyCmd := m.Update(doneMsg)
	m = nextModel.(*model)
	if notifyCmd == nil {
		t.Fatal("expected daemon notify tea.Cmd after successful sudo update")
	}
	if !m.busy {
		t.Fatal("expected model to stay busy while notifying daemon")
	}

	msgs := collectCmdMsgs(notifyCmd)
	if !hasEnableMouseCellMotion(msgs) {
		t.Fatal("expected tea.EnableMouseCellMotion after successful sudo update in fullscreen with mouse enabled")
	}
	if !notifyCalled {
		t.Fatal("expected notifyDaemonUpdatedFn to run inside tea.Cmd")
	}
	if app.reconnectCalls != 1 {
		t.Fatalf("expected ReconnectAfterDaemonRestart to be called once, got %d", app.reconnectCalls)
	}

	var notifiedMsg sudoDaemonNotifiedMsg
	var foundNotified bool
	for _, msg := range msgs {
		if n, ok := msg.(sudoDaemonNotifiedMsg); ok {
			notifiedMsg = n
			foundNotified = true
		}
	}
	if !foundNotified {
		t.Fatal("expected sudoDaemonNotifiedMsg from batched command")
	}
	nextModel, _ = m.Update(notifiedMsg)
	m = nextModel.(*model)
	if m.busy || m.sudoUpdateInFlight {
		t.Fatalf("expected idle after sudoDaemonNotifiedMsg, got busy=%v inFlight=%v", m.busy, m.sudoUpdateInFlight)
	}

	var sawSuccessInfo bool
	for _, b := range m.blocks {
		if b.role == roleInfo && strings.Contains(b.text, "Installed v0.30.2 and restarted the background daemon.") {
			sawSuccessInfo = true
		}
	}
	if !sawSuccessInfo {
		t.Fatalf("expected info block reporting installed version and daemon restart")
	}
}

func TestModelExecSudoUpdateReconnectErrorSurfaced(t *testing.T) {
	app := &stubReconnectorApp{reconnectErr: errors.New("socket refused")}
	m := newModel(ui.Options{}, app, nil)
	m.ctx = context.Background()

	m.execSudoUpdateFn = func(targetPath, version string) tea.Cmd {
		return func() tea.Msg {
			return sudoUpdateDoneMsg{version: version, targetPath: targetPath, err: nil}
		}
	}
	m.notifyDaemonUpdatedFn = func(context.Context, string) pkgclient.DaemonUpdateStatus {
		return pkgclient.DaemonUpdateRestarted
	}

	_, execCmd := m.handleStream(ui.StreamEvent{
		Type:          ui.StreamExecSudoUpdate,
		ToolName:      "self_update",
		ToolCallID:    "self_update",
		Text:          "/usr/local/bin/sagittarius",
		UpdateVersion: "v0.30.3",
	})
	m.handleStream(ui.StreamEvent{Type: ui.StreamDone})

	nextModel, cmd := m.Update(execCmd())
	m = nextModel.(*model)
	msgs := collectCmdMsgs(cmd)
	if app.reconnectCalls != 1 {
		t.Fatalf("expected ReconnectAfterDaemonRestart call count = 1, got %d", app.reconnectCalls)
	}

	var notifiedMsg sudoDaemonNotifiedMsg
	var found bool
	for _, msg := range msgs {
		if n, ok := msg.(sudoDaemonNotifiedMsg); ok {
			notifiedMsg = n
			found = true
		}
	}
	if !found {
		t.Fatal("expected sudoDaemonNotifiedMsg")
	}
	if notifiedMsg.reconnectErr == nil || !strings.Contains(notifiedMsg.reconnectErr.Error(), "socket refused") {
		t.Fatalf("expected reconnectErr to carry socket refused, got %v", notifiedMsg.reconnectErr)
	}

	nextModel, _ = m.Update(notifiedMsg)
	m = nextModel.(*model)
	var sawWarning bool
	for _, b := range m.blocks {
		if b.role == roleInfo &&
			strings.Contains(b.text, "Installed v0.30.3 and restarted the background daemon, but reconnecting failed (socket refused).") &&
			strings.Contains(b.text, "Restart sagittarius to reconnect.") {
			sawWarning = true
		}
	}
	if !sawWarning {
		t.Fatalf("expected info block explaining reconnect failure; blocks=%v", m.blocks)
	}
}

func TestModelExecSudoUpdateFailureSkipsDaemonNotifyAndRestoresMouse(t *testing.T) {
	cases := []struct {
		name      string
		opts      ui.Options
		wantMouse bool
	}{
		{
			name:      "fullscreen with mouse enabled restores mouse",
			opts:      ui.Options{Inline: false, MouseOff: false},
			wantMouse: true,
		},
		{
			name:      "fullscreen with mouse disabled skips mouse restore",
			opts:      ui.Options{Inline: false, MouseOff: true},
			wantMouse: false,
		},
		{
			name:      "inline mode skips mouse restore",
			opts:      ui.Options{Inline: true, MouseOff: false},
			wantMouse: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := &stubReconnectorApp{}
			m := newModel(tc.opts, app, nil)
			m.ctx = context.Background()

			notifyCalled := false
			m.execSudoUpdateFn = func(targetPath, version string) tea.Cmd {
				return func() tea.Msg {
					return sudoUpdateDoneMsg{version: version, targetPath: targetPath, err: errors.New("exit status 1")}
				}
			}
			m.notifyDaemonUpdatedFn = func(context.Context, string) pkgclient.DaemonUpdateStatus {
				notifyCalled = true
				return pkgclient.DaemonUpdateRestarted
			}

			_, execCmd := m.handleStream(ui.StreamEvent{
				Type:          ui.StreamExecSudoUpdate,
				ToolName:      "self_update",
				ToolCallID:    "self_update",
				Text:          "/usr/local/bin/sagittarius",
				UpdateVersion: "v0.30.2",
			})
			m.handleStream(ui.StreamEvent{Type: ui.StreamDone})

			doneMsg := execCmd()
			nextModel, doneCmd := m.Update(doneMsg)
			m = nextModel.(*model)
			msgs := collectCmdMsgs(doneCmd)
			if notifyCalled || app.reconnectCalls != 0 {
				t.Fatalf("daemon notify/reconnect must not run on sudo failure; notifyCalled=%v reconnectCalls=%d", notifyCalled, app.reconnectCalls)
			}
			if gotMouse := hasEnableMouseCellMotion(msgs); gotMouse != tc.wantMouse {
				t.Fatalf("hasEnableMouseCellMotion = %v, want %v", gotMouse, tc.wantMouse)
			}
			if m.busy || m.sudoUpdateInFlight {
				t.Fatalf("expected idle after sudo failure, got busy=%v inFlight=%v", m.busy, m.sudoUpdateInFlight)
			}
			var sawErrBlock bool
			for _, b := range m.blocks {
				if b.role == roleError && strings.Contains(b.text, "sudo update failed: exit status 1") {
					sawErrBlock = true
				}
			}
			if !sawErrBlock {
				t.Fatal("expected error block after failed sudo update")
			}
		})
	}
}

func TestModelExecSudoUpdateClearsPendingConfirmState(t *testing.T) {
	m := newModel(ui.Options{}, nil, nil)
	m.ctx = context.Background()
	m.execSudoUpdateFn = func(targetPath, version string) tea.Cmd {
		return func() tea.Msg {
			return sudoUpdateDoneMsg{version: version, targetPath: targetPath, err: nil}
		}
	}

	reply := make(chan ui.ConfirmDecision, 1)
	m.handleStream(ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     "self_update",
		ToolCallID:   "self_update",
		Text:         "Run sudo?",
		ConfirmReply: reply,
		OneShotOnly:  true,
	})
	m.confirmChoice = 1
	m.status.Left = "confirm tool"

	// Simulate StreamExecSudoUpdate arriving while local confirm state is still
	// populated (e.g., resolved remotely or out-of-band).
	m.handleStream(ui.StreamEvent{
		Type:          ui.StreamExecSudoUpdate,
		ToolName:      "self_update",
		ToolCallID:    "self_update",
		Text:          "/usr/local/bin/sagittarius",
		UpdateVersion: "v0.30.2",
	})

	if m.confirmReply != nil {
		t.Fatal("expected m.confirmReply to be cleared on StreamExecSudoUpdate")
	}
	if m.confirmChoice != 0 {
		t.Fatalf("expected m.confirmChoice = 0, got %d", m.confirmChoice)
	}
	if m.confirmOneShot {
		t.Fatal("expected m.confirmOneShot = false")
	}
	if m.status.Left != "" {
		t.Fatalf("expected m.status.Left to be cleared, got %q", m.status.Left)
	}
}
