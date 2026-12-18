package bubbletea

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
)

const (
	sudoDaemonNotifyTimeout    = 5 * time.Second
	sudoDaemonReconnectTimeout = 10 * time.Second
)

// defaultExecSudoUpdateCmd validates targetPath locally and returns a
// tea.ExecProcess command that suspends Bubble Tea so sudo owns the real TTY
// and prompts for the user's password directly.
func defaultExecSudoUpdateCmd(targetPath, version string) tea.Cmd {
	cleanPath, err := selfupdate.ValidateSudoTarget(targetPath)
	if err != nil {
		return func() tea.Msg {
			return sudoUpdateDoneMsg{version: version, targetPath: targetPath, err: err}
		}
	}
	sudoBin, err := exec.LookPath("sudo")
	if err != nil {
		return func() tea.Msg {
			return sudoUpdateDoneMsg{
				version:    version,
				targetPath: cleanPath,
				err:        fmt.Errorf("sudo not found in PATH: %w", err),
			}
		}
	}
	cmd := exec.Command(sudoBin, "--", cleanPath, "--self-update", "--skip-daemon-notify")
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return sudoUpdateDoneMsg{
			version:    version,
			targetPath: cleanPath,
			err:        err,
		}
	})
}

func defaultNotifyDaemonUpdated(ctx context.Context, targetPath string) pkgclient.DaemonUpdateStatus {
	return pkgclient.NotifyDaemonUpdated(ctx, "", targetPath)
}

func (m *model) execSudoUpdate(targetPath, version string) tea.Cmd {
	fn := m.execSudoUpdateFn
	if fn == nil {
		fn = defaultExecSudoUpdateCmd
	}
	return fn(targetPath, version)
}

func (m *model) restoreMouseAfterSudoCmd() tea.Cmd {
	if !m.inline && m.mouseEnabled {
		return tea.EnableMouseCellMotion
	}
	return nil
}

func batchNonNilCmds(cmds ...tea.Cmd) tea.Cmd {
	var nonNil []tea.Cmd
	for _, c := range cmds {
		if c != nil {
			nonNil = append(nonNil, c)
		}
	}
	switch len(nonNil) {
	case 0:
		return nil
	case 1:
		return nonNil[0]
	default:
		return tea.Batch(nonNil...)
	}
}

func (m *model) handleSudoUpdateDone(msg sudoUpdateDoneMsg) (tea.Model, tea.Cmd) {
	mouseCmd := m.restoreMouseAfterSudoCmd()
	if msg.err != nil {
		m.sudoUpdateInFlight = false
		m.busy = false
		if m.sudoUpdateCard != nil {
			m.sudoUpdateCard.phase = toolError
			m.sudoUpdateCard.body = msg.err.Error()
			m.sudoUpdateCard = nil
		}
		m.activeCard = nil
		m.status = m.idleStatus
		m.addBlock(roleError, "sudo update failed: "+msg.err.Error())
		m.syncViewportContent()
		return m, batchNonNilCmds(mouseCmd, m.flushQueue())
	}
	m.busy = true
	m.setWorkingLabel("Restarting background daemon…")
	m.syncViewportContent()
	return m, batchNonNilCmds(mouseCmd, m.notifyDaemonUpdatedCmd(msg.targetPath, msg.version))
}

func (m *model) notifyDaemonUpdatedCmd(targetPath, version string) tea.Cmd {
	fn := m.notifyDaemonUpdatedFn
	if fn == nil {
		fn = defaultNotifyDaemonUpdated
	}
	reconnector, _ := m.app.(ui.DaemonUpdateReconnector)
	parentCtx := m.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parentCtx, sudoDaemonNotifyTimeout)
		status := fn(ctx, targetPath)
		cancel()

		var reconnectErr error
		if status == pkgclient.DaemonUpdateRestarted && reconnector != nil {
			rCtx, rCancel := context.WithTimeout(parentCtx, sudoDaemonReconnectTimeout)
			reconnectErr = reconnector.ReconnectAfterDaemonRestart(rCtx)
			rCancel()
		}
		return sudoDaemonNotifiedMsg{
			version:      version,
			daemonStatus: status,
			reconnectErr: reconnectErr,
		}
	}
}

func (m *model) handleSudoDaemonNotified(msg sudoDaemonNotifiedMsg) (tea.Model, tea.Cmd) {
	m.sudoUpdateInFlight = false
	m.busy = false
	ver := strings.TrimSpace(msg.version)
	if ver == "" {
		ver = "the latest update"
	}
	text := fmt.Sprintf("Installed %s. Restart sagittarius to use it.", ver)
	switch msg.daemonStatus {
	case pkgclient.DaemonUpdateRestarted:
		if msg.reconnectErr != nil {
			text = fmt.Sprintf(
				"Installed %s and restarted the background daemon, but reconnecting failed (%v). Restart sagittarius to reconnect.",
				ver, msg.reconnectErr,
			)
		} else {
			text = fmt.Sprintf("Installed %s and restarted the background daemon.", ver)
		}
	case pkgclient.DaemonUpdateScheduled:
		text = fmt.Sprintf("Installed %s. The background daemon will restart once active turns finish.", ver)
	}
	if m.sudoUpdateCard != nil {
		m.sudoUpdateCard.phase = toolSuccess
		m.sudoUpdateCard.body = text
		m.sudoUpdateCard = nil
	}
	m.activeCard = nil
	m.refreshIdleStatus()
	m.status = m.idleStatus
	m.addBlock(roleInfo, text)
	m.syncViewportContent()
	return m, m.flushQueue()
}
