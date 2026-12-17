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

func TestModelExecSudoUpdateSuccessAndDaemonNotify(t *testing.T) {
	m := newModel(ui.Options{}, nil, nil)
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

	// Run injected exec command -> sudoUpdateDoneMsg -> returns notify tea.Cmd.
	doneMsg := execCmd()
	nextModel, notifyCmd := m.Update(doneMsg)
	m = nextModel.(*model)
	if notifyCmd == nil {
		t.Fatal("expected daemon notify tea.Cmd after successful sudo update")
	}
	if !m.busy {
		t.Fatal("expected model to stay busy while notifying daemon")
	}

	notifiedMsg := notifyCmd()
	if !notifyCalled {
		t.Fatal("expected notifyDaemonUpdatedFn to run inside tea.Cmd")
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

func TestModelExecSudoUpdateFailureSkipsDaemonNotify(t *testing.T) {
	m := newModel(ui.Options{}, nil, nil)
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
	nextModel, notifyCmd := m.Update(doneMsg)
	m = nextModel.(*model)
	if notifyCmd != nil || notifyCalled {
		t.Fatalf("daemon notify must not run on sudo failure; cmd=%v called=%v", notifyCmd != nil, notifyCalled)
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
}
