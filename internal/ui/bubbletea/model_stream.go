package bubbletea

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/ui"
)

type streamEventMsg struct {
	gen   uint64
	event ui.StreamEvent
}

// turnDrainDoneMsg signals that a force-abandoned stream channel has drained so
// a new turn may start on the shared Runner. stalled reports that the drain gave
// up rather than seeing the channel close, so the producer is still running.
type turnDrainDoneMsg struct{ stalled bool }

// abandonDrainTimeout bounds how long a force-abandoned stream is drained before
// the composer is released regardless. A turn goroutine wedged in a tool call
// never closes its channel, which used to hold turnInFlight forever and leave a
// session that looks idle but rejects every message with no way out. Releasing
// early is safe because Runner.RunTurn's turnActive compare-and-swap is the
// authoritative overlap guard: a real overlap returns a recoverable error
// instead of corrupting history.
const abandonDrainTimeout = 3 * time.Second

// cancelTurn aborts the in-flight turn (the stream will close with an error /
// done event) and notes it in the scrollback. The spinner keeps running with
// a "Canceling…" label until StreamDone drains or the user force-abandons.
func (m *model) cancelTurn() {
	if m.sidebarCancel != nil {
		m.sidebarCancel()
		m.sidebarCancel = nil
	}
	if m.turnCancel == nil {
		return
	}
	m.turnCancel()
	m.turnCancel = nil
	m.turnCanceled = true
	m.setWorkingLabel("Canceling…")
	m.addBlock(roleInfo, "Turn canceled.")
}

// forceAbandonTurn immediately restores the idle UI state when the user presses
// Esc a second time while waiting for a canceled turn to drain. The stream
// channel is detached and drained asynchronously so its writer goroutine can
// unblock without leaking; turnInFlight stays true until that drain completes.
func (m *model) forceAbandonTurn() tea.Cmd {
	if m.sidebarCancel != nil {
		m.sidebarCancel()
		m.sidebarCancel = nil
	}
	if fc, ok := m.app.(ui.ForceCanceler); ok {
		fc.ForceCancel()
	}
	m.busy = false
	m.runningTool = ""
	m.turnCanceled = false
	m.turnStart = time.Time{}
	m.syncViewportContent()
	m.status = m.idleStatus
	// Invalidate any streamEventMsg already queued in the Bubble Tea loop.
	m.activeStreamGen.Add(1)
	if len(m.queue) > 0 {
		m.queue = nil
		m.addBlock(roleInfo, "Queued messages discarded after force stop.")
	}
	m.addBlock(roleInfo, "Stopped waiting for the turn.")
	ch := m.stream
	m.stream = nil
	if ch == nil {
		m.turnInFlight = false
		return nil
	}
	return drainStreamCmd(ch)
}

// finishTurnDrain releases the composer once a force-abandoned stream has
// drained. A stalled drain says so plainly: the previous turn is still holding
// the Runner, so the next message may bounce until its tool call unwinds. The
// flag is cleared either way — an honest, self-clearing error beats a session
// that silently refuses every message.
func (m *model) finishTurnDrain(msg turnDrainDoneMsg) (tea.Model, tea.Cmd) {
	m.turnInFlight = false
	if msg.stalled {
		m.addBlock(roleInfo, "The stopped turn is still finishing a tool call. Your next message may report \"a turn is already in progress\" until it unwinds.")
	}
	return m, nil
}

// clearTurn releases the per-turn cancel function and resets the elapsed clock
// without emitting a cancellation notice (used on normal turn completion).
func (m *model) clearTurn() {
	if m.turnCancel != nil {
		m.turnCancel()
		m.turnCancel = nil
	}
	m.turnCanceled = false
	m.turnStart = time.Time{}
}

// workingDisplayLabel augments the working/thinking label with an elapsed timer
// and a contextual hint: "esc to cancel" while running, "esc to force stop"
// while waiting for the canceled turn's goroutine to drain.
func (m *model) workingDisplayLabel() string {
	label := m.workingLabel
	if reconn := m.remoteReconnectingLabel(); reconn != "" {
		label = reconn
	}
	if m.turnStart.IsZero() {
		return label
	}
	secs := int(time.Since(m.turnStart).Seconds())
	hint := "esc to cancel"
	if m.turnCanceled {
		hint = "esc to force stop"
	}
	return fmt.Sprintf("%s (%ds · %s)", label, secs, hint)
}

func (m *model) handleSubmit(msg submitMsg) (tea.Model, tea.Cmd) {
	if msg.line == "" {
		return m, nil
	}
	if m.turnInFlight {
		m.addBlock(roleInfo, "Wait for the previous turn to finish before submitting.")
		return m, nil
	}

	m.history.record(msg.line)
	m.followBottom = true
	m.addBlock(roleUser, msg.display)
	m.busy = true
	m.turnInFlight = true
	m.streamGen++
	m.activeStreamGen.Store(m.streamGen)
	m.setWorkingLabel(m.busyLabel())

	base := m.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	m.turnCancel = cancel
	m.turnStart = time.Now()

	events, err := m.app.HandleInput(ctx, msg.line)
	if err != nil {
		m.clearTurn()
		m.busy = false
		m.turnInFlight = false
		m.syncViewportContent()
		m.status = m.idleStatus
		m.showErrorBlock(err)
		return m, nil
	}
	m.stream = events
	gen := m.activeStreamGen.Load()
	return m, tea.Batch(waitStream(events, gen), m.spin.Tick)
}

// handleStream applies ev to the current turn. Tests call this directly; live
// events arrive via handleStreamGen with an explicit generation tag.
func (m *model) handleStream(ev ui.StreamEvent) (tea.Model, tea.Cmd) {
	return m.handleStreamGen(m.activeStreamGen.Load(), ev)
}

func (m *model) handleStreamGen(gen uint64, ev ui.StreamEvent) (tea.Model, tea.Cmd) {
	if gen != m.activeStreamGen.Load() {
		return m, nil
	}
	var clearCmd tea.Cmd
	switch ev.Type {
	case ui.StreamTextDelta:
		// Response text streams in the scrollback; keep the working indicator
		// visible whenever busy so gaps before tool calls still show activity.
		m.addResponseDelta(ev.Text)
	case ui.StreamReasoningDelta:
		// Reasoning ("thinking") streams into the dedicated box, never the
		// scrollback. Accumulate even when hidden so toggling on mid-turn shows
		// the thoughts so far. The buffer is cleared when the model stops
		// reasoning for a step — at the first tool start or answer-text delta
		// (see startToolCard/addResponseDelta) — and again at StreamDone.
		wasVisible := m.thinkingBoxVisible()
		m.thinking += ev.Text
		nextLabel := m.busyLabel()
		if nextLabel != m.workingLabel || m.thinkingBoxVisible() != wasVisible {
			m.setWorkingLabel(nextLabel)
		}
	case ui.StreamInfo:
		m.addBlock(roleInfo, ev.Text)
	case ui.StreamThinkingBudget:
		// The reasoning this interrupted is still buffered, and the buffer is
		// what makes busyLabel() say "Thinking…" and keeps the thinking box on
		// screen. Retire it, or the display contradicts the notice we are about
		// to print.
		m.thinking = ""
		m.addBlock(roleInfo, ev.Text)
		m.setWorkingLabel(m.busyLabel())
	case ui.StreamClearScrollback:
		m.clearScrollbackBlocks()
	case ui.StreamScrollback:
		if ev.Plan != nil && ev.ScrollbackRole != ui.ScrollbackUser {
			m.addPlanCardBlock(ev.Plan)
		} else {
			m.addBlock(scrollbackRoleToRole(ev.ScrollbackRole), ev.Text)
		}
	case ui.StreamCopyToClipboard:
		cmd := m.copyToClipboard(ev.Text)
		if m.stream != nil {
			return m, tea.Batch(cmd, waitStream(m.stream, gen))
		}
		return m, cmd
	case ui.StreamSetTheme:
		m.setTheme(ev.Text)
	case ui.StreamSetMouse:
		cmd := m.applyMouseMode(ev.Text)
		if m.stream != nil {
			return m, tea.Batch(cmd, waitStream(m.stream, gen))
		}
		return m, cmd
	case ui.StreamSetScreen:
		cmd := m.applyScreenMode(ev.Text)
		if m.stream != nil {
			return m, tea.Batch(cmd, waitStream(m.stream, gen))
		}
		return m, cmd
	case ui.StreamQuit:
		m.busy = false
		m.syncViewportContent()
		return m, m.beginQuit()
	case ui.StreamOpenDialog:
		if cmd := m.openDialog(ev.Dialog); cmd != nil {
			if m.stream != nil {
				return m, tea.Batch(cmd, waitStream(m.stream, gen))
			}
			return m, cmd
		}
	case ui.StreamToolStart:
		m.startToolCard(ev)
		m.runningTool = ev.ToolName
		m.setWorkingLabel(m.busyLabel())
	case ui.StreamToolOutput:
		if c := m.toolCardFor(ev); c != nil {
			c.body = ev.Text
			m.syncViewportContent()
		}
	case ui.StreamToolConfirm:
		if m.confirmReply != nil {
			m.pendingConfirms = append(m.pendingConfirms, ev)
			break
		}
		m.activateConfirm(ev)
	case ui.StreamAskUser:
		if c := m.toolCardFor(ev); c != nil {
			c.phase = toolAsking
			c.askQuestion = ev.AskQuestion
			c.askOptions = ev.AskOptions
			c.askRecommended = ev.AskRecommended
		}
		m.askReply = ev.AskReply
		m.askInteractionID = ev.InteractionID
		m.askChoice = ev.AskRecommended
		m.askOtherMode = false
		m.syncViewportContent()
		m.status.Left = "answer question"
		m.followBottom = true
		m.syncViewportContent()
	case ui.StreamPromptResolved:
		m.dismissResolvedPrompt(ev)
	case ui.StreamPlanReady:
		if ev.Plan != nil {
			cardCopy := *ev.Plan
			c := m.toolCardFor(ev)
			if c == nil {
				m.startToolCard(ev)
				c = m.toolCardFor(ev)
			}
			if c != nil {
				c.planCard = &cardCopy
				c.displayName = "Plan"
				c.summary = cardCopy.Path
				c.phase = toolSuccess
			}
			m.syncViewportContent()
		}
	case ui.StreamToolResult:
		if c := m.toolCardFor(ev); c != nil {
			if c.planCard == nil || ev.IsError {
				if ev.IsError {
					c.body = appendSudoPermissionTip(ev.Text, m.status.RunAsUser, m.isRemoteWorkspace())
				} else {
					c.body = ev.Text
				}
			}
			c.exitCode = ev.ExitCode
			if len(ev.Images) > 0 {
				c.images = append([]ui.ToolImage(nil), ev.Images...)
			}
			if ev.IsError {
				c.phase = toolError
			} else {
				c.phase = toolSuccess
			}
		}
		m.activeCard = nil
		m.runningTool = ""
		if ev.ToolCallID == m.ptyToolCallID || isBangCallID(ev.ToolCallID) {
			clearCmd = m.clearPtyFocus()
		}
		m.syncViewportContent()
		// Tool finished; the model will be queried again next.
		m.setWorkingLabel(m.busyLabel())
	case ui.StreamError:
		var errText string
		if ev.Err != nil {
			errText = ev.Err.Error()
		} else {
			errText = ev.Text
		}
		if errText != "" {
			m.addBlock(roleError, appendSudoPermissionTip(errText, m.status.RunAsUser, m.isRemoteWorkspace()))
		}
		m.activeCard = nil
		m.runningTool = ""
		m.clearAskState()
		clearCmd = m.clearPtyFocus()
		m.syncViewportContent()
	case ui.StreamExecSudoUpdate:
		m.confirmReply = nil
		m.confirmChoice = 0
		m.confirmOneShot = false
		m.status.Left = ""
		m.sudoUpdateInFlight = true
		m.busy = true
		if c := m.toolCardFor(ev); c != nil {
			c.phase = toolRunning
			c.body = "Running sudo update in terminal…"
			m.sudoUpdateCard = c
		} else {
			m.sudoUpdateCard = m.activeCard
		}
		m.syncViewportContent()
		execCmd := m.execSudoUpdate(ev.Text, ev.UpdateVersion)
		if m.stream != nil {
			return m, tea.Batch(execCmd, waitStream(m.stream, gen))
		}
		return m, execCmd
	case ui.StreamDone:
		m.turnInFlight = false
		m.runningTool = ""
		m.thinking = ""
		m.clearAskState()
		clearCmd = m.clearPtyFocus()
		m.clearTurn()
		m.closeResponse()
		m.copyHint = lastResponseCopyHint(m.blocks)
		m.refreshIdleStatus()
		m.stream = nil
		if m.sudoUpdateInFlight {
			m.syncViewportContent()
			return m, clearCmd
		}
		m.busy = false
		m.activeCard = nil
		m.syncViewportContent()
		m.status = m.idleStatus
		// When a Team Lead turn parked via Pause, return any queued prompts
		// back to the input box instead of immediately restarting a turn.
		wasPaused := ev.Paused
		if !wasPaused {
			if cs, ok := m.composerStatus(); ok && strings.Contains(cs.TeamStatusText, "Paused") {
				wasPaused = true
			}
		}
		if wasPaused {
			m.restoreQueuedIntoInput()
			return m, clearCmd
		}
		// Submit any messages the user queued while this turn was running.
		if cmd := m.flushQueue(); cmd != nil {
			if clearCmd != nil {
				return m, tea.Batch(clearCmd, cmd)
			}
			return m, cmd
		}
		return m, clearCmd
	}
	if m.stream != nil {
		if clearCmd != nil {
			return m, tea.Batch(clearCmd, waitStream(m.stream, gen))
		}
		return m, waitStream(m.stream, gen)
	}
	return m, clearCmd
}

// refreshIdleStatus pulls the latest status bar from the app when it exposes
// one, so the footer reflects mid-session changes (e.g. interaction mode and
// model after /mode or Ctrl+Shift+M) instead of the value captured at startup.
// Apps that do not expose Status keep the original idle status.
func (m *model) refreshIdleStatus() {
	provider, ok := m.app.(interface{ Status() ui.StatusBar })
	if !ok {
		return
	}
	s := provider.Status()
	if s.Left == "" && s.Right == "" && s.RunAsUser == "" {
		return
	}
	if s.Right == "" {
		s.Right = m.idleStatus.Right
	}
	m.idleStatus = s
	m.syncInputPrompt(s.Mode)
}

// streamContext returns the live turn context, falling back to a background
// context when the model has not captured one yet.
func (m *model) streamContext() context.Context {
	if m.ctx != nil {
		return m.ctx
	}
	return context.Background()
}

// startAppStream wires an app capability that returns a stream of events
// (mode/model switches) into the busy state with the given status label. An
// error is shown as an error block without entering the busy state.
func (m *model) startAppStream(events <-chan ui.StreamEvent, err error, statusLeft string) (tea.Model, tea.Cmd) {
	if err != nil {
		m.showErrorBlock(err)
		return m, nil
	}
	if events == nil {
		return m, nil
	}
	m.busy = true
	m.status.Left = statusLeft
	m.stream = events
	m.streamGen++
	m.activeStreamGen.Store(m.streamGen)
	return m, waitStream(events, m.activeStreamGen.Load())
}

func waitStream(events <-chan ui.StreamEvent, gen uint64) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-events
		if !ok {
			return streamEventMsg{gen: gen, event: ui.StreamEvent{Type: ui.StreamDone}}
		}
		return streamEventMsg{gen: gen, event: ev}
	}
}

type concurrentStreamEventMsg struct {
	gen   uint64
	event ui.StreamEvent
	ch    <-chan ui.StreamEvent
}

type sidebarStreamEventMsg struct {
	event ui.StreamEvent
	ch    <-chan ui.StreamEvent
	done  bool
}

func waitSidebarStream(events <-chan ui.StreamEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-events
		if !ok {
			return sidebarStreamEventMsg{done: true}
		}
		if ev.Type == ui.StreamDone {
			return sidebarStreamEventMsg{event: ev, done: true}
		}
		return sidebarStreamEventMsg{event: ev, ch: events}
	}
}

func waitConcurrentStream(events <-chan ui.StreamEvent, gen uint64) tea.Cmd {
	return func() tea.Msg {
		for ev := range events {
			if ev.Type == ui.StreamDone {
				continue
			}
			return concurrentStreamEventMsg{gen: gen, event: ev, ch: events}
		}
		return nil
	}
}

func drainStreamCmd(ch <-chan ui.StreamEvent) tea.Cmd {
	return drainStreamCmdFor(ch, abandonDrainTimeout)
}

// drainStreamCmdFor is drainStreamCmd with an injectable deadline so tests need
// not sleep for the production timeout.
func drainStreamCmdFor(ch <-chan ui.StreamEvent, timeout time.Duration) tea.Cmd {
	return func() tea.Msg {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					return turnDrainDoneMsg{}
				}
			case <-timer.C:
				// Keep consuming in the background so the wedged producer can
				// still make progress if its tool call ever unwinds; the
				// goroutine ends when the channel closes.
				go func() {
					for range ch {
					}
				}()
				return turnDrainDoneMsg{stalled: true}
			}
		}
	}
}

type taskGroupBlock struct {
	tasks       []*toolCard
	selectedIdx int
}

func (m *model) lastTaskGroup() *taskGroupBlock {
	if len(m.blocks) == 0 {
		return nil
	}
	last := m.blocks[len(m.blocks)-1]
	if last.role == roleTaskGroup {
		return last.taskGroup
	}
	return nil
}

func (m *model) handleTaskGroupKey(msg string) bool {
	tg := m.lastTaskGroup()
	if tg == nil || len(tg.tasks) == 0 {
		return false
	}

	switch msg {
	case "up":
		if tg.selectedIdx <= 0 {
			tg.selectedIdx = len(tg.tasks) - 1
		} else {
			tg.selectedIdx--
		}
		m.syncViewportContent()
		return true
	case "down":
		if tg.selectedIdx < 0 || tg.selectedIdx >= len(tg.tasks)-1 {
			tg.selectedIdx = 0
		} else {
			tg.selectedIdx++
		}
		m.syncViewportContent()
		return true
	case "enter":
		tg.selectedIdx = -1
		m.syncViewportContent()
		return true
	case "ctrl+x":
		// Per-child cancel (AD-154): only with an explicit selection, so an
		// accidental keypress cannot kill a child. The card body acknowledges
		// immediately; the result event settles the card when the child stops.
		if tg.selectedIdx < 0 || tg.selectedIdx >= len(tg.tasks) {
			return true
		}
		card := tg.tasks[tg.selectedIdx]
		if card.phase != toolRunning {
			return true
		}
		if sc, ok := m.app.(ui.SubagentCanceller); ok && sc.CancelSubagent(card.callID) {
			card.body = "Canceling…"
			m.syncViewportContent()
		}
		return true
	}
	return false
}
