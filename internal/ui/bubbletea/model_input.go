package bubbletea

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// maxVisibleSuggestions caps the inline suggestion list height.
const maxVisibleSuggestions = 8

// suggestionWindow calculates the visible slice of suggestions, keeping the
// highlighted item in view. It returns the start index, number of items to show,
// and whether there are hidden items above or below the window.
func (m *model) suggestionWindow() (start, count int, showTop, showBottom bool) {
	n := len(m.suggestions)
	if n == 0 {
		return 0, 0, false, false
	}
	count = n
	if count > maxVisibleSuggestions {
		count = maxVisibleSuggestions
	}
	start = 0
	if m.suggestionIdx >= 0 {
		start = m.suggestionIdx - count + 1
		if start < 0 {
			start = 0
		}
	}
	showTop = start > 0
	showBottom = start+count < n
	return start, count, showTop, showBottom
}

// renderSuggestions draws the inline completion list, highlighting the selected
// row. It returns "" when there is nothing to show.
func (m *model) renderSuggestions() string {
	start, count, showTop, showBottom := m.suggestionWindow()
	if count == 0 {
		return ""
	}

	var b strings.Builder
	if showTop {
		b.WriteString(m.th.Dim.Render(fmt.Sprintf("  ↑ %d more", start)))
		b.WriteString("\n")
	}
	for i := start; i < start+count; i++ {
		s := m.suggestions[i]
		if i == m.suggestionIdx {
			row := "› " + s.Label
			if s.Description != "" {
				row += "  " + s.Description
			}
			b.WriteString(m.th.Selected.Render(row))
		} else {
			b.WriteString("  " + s.Label)
			if s.Description != "" {
				b.WriteString("  " + m.th.Secondary.Render(s.Description))
			}
		}
		b.WriteString("\n")
	}
	if showBottom {
		b.WriteString(m.th.Dim.Render(fmt.Sprintf("  ↓ %d more", len(m.suggestions)-(start+count))))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Expanded /btw card scrolling takes precedence over main viewport scrolling
	// when the card is visible, expanded, scrollable, and the input is empty.
	if m.handleBtwScrollKey(msg.String()) {
		return m, nil
	}

	// Conversation scrolling works in every state (idle, busy, confirming) and
	// uses dedicated keys that do not collide with the input cursor or history.
	if m.handleScrollKey(msg.String()) {
		return m, nil
	}

	// Ctrl+T toggles the thinking box live in any state and persists the choice.
	if msg.String() == "ctrl+t" {
		return m.toggleThinking()
	}

	// Ctrl+Shift+D exports the last provider request (same as /chat debug) in
	// any state, including mid-turn. Bare ctrl+d stays PTY EOF.
	if msg.String() == requestDebugKey {
		return m.exportRequestDebug()
	}

	// Alt+M toggles mouse reporting in any state. It is on by default (wheel
	// scroll + in-app drag selection); off hands selection back to the
	// terminal. 'µ' is Mac Option+M.
	if msg.String() == "alt+m" || msg.String() == "µ" {
		if m.inline {
			return m, m.setMouse(false)
		}
		return m, m.setMouse(!m.mouseEnabled)
	}

	// Alt+T cycles the color theme live in any state and persists the choice.
	// '†' is Mac Option+T.
	if msg.String() == "alt+t" || msg.String() == "†" {
		return m.cycleTheme()
	}

	if m.ptyFocus && m.ptyToolCallID != "" {
		return m.handlePtyKey(msg)
	}

	if m.askReply != nil {
		return m.handleAskKey(msg)
	}

	if m.busy && m.handleTaskGroupKey(msg.String()) {
		return m, nil
	}

	if m.confirmReply != nil {
		n := len(m.activeConfirmChoices())
		switch msg.String() {
		case "up":
			m.confirmChoice = (m.confirmChoice + n - 1) % n
			m.syncViewportContent()
			return m, nil
		case "down":
			m.confirmChoice = (m.confirmChoice + 1) % n
			m.syncViewportContent()
			return m, nil
		case "enter":
			m.sendConfirm(confirmDecisionForChoice(m.confirmChoice, m.confirmOneShot))
			return m, nil
		case "1", "y", "Y":
			m.sendConfirm(ui.ConfirmOnce)
			return m, nil
		case "2":
			if m.confirmOneShot {
				m.sendConfirm(ui.ConfirmDeny)
			} else {
				m.sendConfirm(ui.ConfirmSession)
			}
			return m, nil
		case "3", "n", "N", "esc":
			m.sendConfirm(ui.ConfirmDeny)
			return m, nil
		case "ctrl+c":
			return m, m.beginQuit()
		}
		return m, nil
	}

	if m.busy {
		switch msg.String() {
		case "esc":
			if m.btwCancel != nil {
				m.cancelBtw(true)
				return m, nil
			}
			if m.btwVisible {
				m.btwVisible = false
				m.syncViewportContent()
				return m, nil
			}
			if m.sidebarCancel != nil {
				m.cancelSidebar()
				return m, nil
			}
			if m.turnCancel != nil {
				m.cancelTurn()
			} else if m.turnCanceled {
				// Second Esc: context already canceled; force-abandon so the
				// user is not stuck waiting for slow-to-drain tools.
				return m, m.forceAbandonTurn()
			}
			return m, nil
		case "ctrl+c":
			// While a cancelable turn runs, Ctrl+C cancels it rather than
			// quitting outright, so a reflexive Ctrl+C does not end the session;
			// a second Ctrl+C (now idle) quits.
			if m.turnCancel != nil {
				m.cancelTurn()
				return m, nil
			}
			return m, m.beginQuit()
		case "enter":
			// Enter while a turn is running queues the message for submission
			// once the turn completes (gemini-cli parity), rather than blocking.
			return m.handleBusyEnter()
		case "tab":
			if len(m.suggestions) > 0 {
				idx := m.suggestionIdx
				if idx < 0 {
					idx = 0
				}
				m.acceptSuggestion(idx)
				return m, nil
			}
			if m.inputIsSlashLine() {
				m.refreshSuggestions()
				return m, nil
			}
			if m.handleBtwTab() {
				return m, nil
			}
			if m.ptyToolCallID != "" {
				return m, m.enterPtyFocus()
			}
			return m.handleBusyTab()
		case "left", "right":
			if m.handleBtwHistoryKey(msg.String()) {
				return m, nil
			}
		case "ctrl+shift+m", "shift+tab", "ctrl+/",
			reasoningKeyAlt, reasoningKeyMac, reasoningKeyCtrlShift,
			yoloKeyAlt, yoloKeyMac:
			// Mode/model/effort/approval switching is not allowed mid-turn;
			// ignore so the keys do not change policy under in-flight tool calls.
			return m, nil
		case "ctrl+b":
			return m, m.openDialog(ui.DialogBackground)
		case "up":
			if len(m.suggestions) > 0 {
				m.moveSuggestion(-1)
				return m, nil
			}
			return m.handleHistoryUp()
		case "down":
			if len(m.suggestions) > 0 {
				m.moveSuggestion(1)
				return m, nil
			}
			return m.handleHistoryDown()
		}
		// Otherwise keep the input editable while the turn runs so the user can
		// compose the next message; the cursor and typing stay responsive.
		cmd := m.applyInputKey(msg)
		return m, cmd
	}

	// Ctrl+E opens the session rename editor while a title announcement is
	// pending (prompt-mode auto-title). Passive otherwise.
	if msg.String() == "ctrl+e" && m.titleAnnouncement != "" && !m.titleDismissed {
		m.applyHistoryEntry("/chat rename ", cursorEnd)
		m.titleDismissed = true
		return m, nil
	}

	// Confirm or cancel a pending large-context Ctrl+/ / Ctrl+Shift+P switch.
	if m.pendingModelCycle != 0 {
		switch msg.String() {
		case "y", "Y", "enter":
			step := m.pendingModelCycle
			m.pendingModelCycle = 0
			return m.executeModelCycle(step)
		case "ctrl+/":
			if m.pendingModelCycle > 0 {
				m.pendingModelCycle = 0
				return m.executeModelCycle(1)
			}
		case "ctrl+shift+p":
			if m.pendingModelCycle < 0 {
				m.pendingModelCycle = 0
				return m.executeModelCycle(-1)
			}
		case "esc", "n", "N":
			m.pendingModelCycle = 0
			m.addBlock(roleInfo, "Model switch cancelled.")
			return m, nil
		default:
			m.pendingModelCycle = 0
		}
	}

	switch msg.String() {
	case "ctrl+c":
		return m, m.beginQuit()
	case "ctrl+shift+m", "shift+tab":
		if cycler, ok := m.app.(interface {
			CycleInteractionMode(context.Context) (<-chan ui.StreamEvent, error)
		}); ok {
			events, err := cycler.CycleInteractionMode(m.streamContext())
			return m.startAppStream(events, err, "mode")
		}
		return m, nil
	case "alt+1", "¡":
		return m.startModeSwitch("agent")
	case "alt+2", "™":
		return m.startModeSwitch("plan")
	case "alt+3", "£":
		return m.startModeSwitch("ask")
	case "alt+4", "¢":
		return m.startModeSwitch("debug")
	case "ctrl+/":
		return m.tryModelCycle(1)
	case "ctrl+shift+p":
		return m.tryModelCycle(-1)
	case reasoningKeyAlt, reasoningKeyMac, reasoningKeyCtrlShift:
		return m.cycleReasoningEffort()
	case yoloKeyAlt, yoloKeyMac:
		return m.toggleYolo()
	case "ctrl+b":
		return m, m.openDialog(ui.DialogBackground)
	case "up":
		if len(m.suggestions) > 0 {
			m.moveSuggestion(-1)
			return m, nil
		}
		return m.handleHistoryUp()
	case "down":
		if len(m.suggestions) > 0 {
			m.moveSuggestion(1)
			return m, nil
		}
		return m.handleHistoryDown()
	case "ctrl+p":
		if len(m.suggestions) > 0 {
			m.moveSuggestion(-1)
			return m, nil
		}
		if text, ok := m.history.up(m.input.Value()); ok {
			m.applyHistoryEntry(text, cursorStart)
		}
		return m, nil
	case "ctrl+n":
		if len(m.suggestions) > 0 {
			m.moveSuggestion(1)
			return m, nil
		}
		if text, ok := m.history.down(m.input.Value()); ok {
			m.applyHistoryEntry(text, cursorEnd)
		}
		return m, nil
	case "tab":
		if len(m.suggestions) > 0 {
			idx := m.suggestionIdx
			if idx < 0 {
				idx = 0
			}
			m.acceptSuggestion(idx)
			return m, nil
		}
		// A slash line with no menu is typically one recalled from history,
		// which deliberately leaves the menu closed; Tab opens it.
		if m.inputIsSlashLine() {
			m.refreshSuggestions()
			return m, nil
		}
		if m.handleBtwTab() {
			return m, nil
		}
	case "left", "right":
		if m.handleBtwHistoryKey(msg.String()) {
			return m, nil
		}
	case "esc":
		if m.btwCancel != nil {
			m.cancelBtw(true)
			return m, nil
		}
		if len(m.suggestions) > 0 {
			m.clearSuggestions()
			return m, nil
		}
		if m.btwVisible {
			m.btwVisible = false
			m.syncViewportContent()
			return m, nil
		}
	case "enter":
		// Enter on an empty input dismisses a pending title announcement; it is
		// consumed here so it never submits an empty message.
		if m.titleAnnouncement != "" && !m.titleDismissed && strings.TrimSpace(m.input.Value()) == "" {
			m.titleDismissed = true
			return m, nil
		}
		if m.handleBtwEmptyEnter() {
			return m, nil
		}
		return m.handleEnter()
	}

	cmd := m.applyInputKey(msg)
	return m, cmd
}

// handleEnter accepts a highlighted suggestion (completing it, and submitting
// when it is a terminal command) or submits the typed line when nothing is
// highlighted.
func (m *model) setTextAndCursor(text string, byteOffset int) {
	m.input.SetValue(text)
	suffixRunes := len([]rune(text[byteOffset:]))
	for i := 0; i < suffixRunes; i++ {
		m.input, _ = m.input.Update(tea.KeyMsg{Type: tea.KeyLeft})
	}
}

// applyInputKey intercepts keystrokes bound for the composer textarea to handle
// paste collapse/expand and atomic deletion of placeholders. It replaces
// m.input.Update(msg).
func (m *model) applyInputKey(msg tea.KeyMsg) tea.Cmd {
	if msg.Paste {
		text := string(msg.Runes)
		if cs, ok := m.composerStatus(); ok && cs.EscapeAtOnPaste {
			text = escapeAtSymbols(text)
		}
		placeholder := m.pastes.capture(text)
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(placeholder)})
		m.syncInputLayout()
		m.refreshSuggestions()
		return cmd
	}

	val := m.input.Value()
	cur := m.inputByteCursor()

	if msg.Type == tea.KeyBackspace && cur > 0 {
		if _, start, end, ok := placeholderAt(val, cur-1); ok && cur > start && cur <= end {
			newVal := val[:start] + val[end:]
			m.setTextAndCursor(newVal, start)
			m.pastes.prune(newVal)
			m.syncInputLayout()
			m.refreshSuggestions()
			return nil
		}
	} else if msg.Type == tea.KeyDelete && cur < len(val) {
		if _, start, end, ok := placeholderAt(val, cur); ok && cur >= start && cur < end {
			newVal := val[:start] + val[end:]
			m.setTextAndCursor(newVal, start)
			m.pastes.prune(newVal)
			m.syncInputLayout()
			m.refreshSuggestions()
			return nil
		}
	}

	if msg.Type == tea.KeyCtrlO {
		if m.pastes.expanded != nil {
			id := m.pastes.expanded.id
			content := m.pastes.content[id]
			if start := strings.Index(val, content); start >= 0 {
				end := start + len(content)
				m.pastes.expanded = nil
				m.setTextAndCursor(val[:start]+id+val[end:], start+len(id))
				m.syncInputLayout()
				m.refreshSuggestions()
				return nil
			}
		}

		id, start, end, ok := placeholderAt(val, cur)
		if !ok {
			// If cursor is not on a placeholder, find the first placeholder in the input.
			if loc := pastePlaceholderRe.FindStringIndex(val); loc != nil {
				id = val[loc[0]:loc[1]]
				start, end = loc[0], loc[1]
				ok = true
			}
		}
		if ok {
			if content, ok := m.pastes.content[id]; ok {
				m.pastes.expanded = &expandedPaste{id: id}
				m.setTextAndCursor(val[:start]+content+val[end:], start+len(content))
				m.syncInputLayout()
				m.refreshSuggestions()
				return nil
			}
		}
		return nil
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.pastes.prune(m.input.Value())
	m.syncInputLayout()
	m.refreshSuggestions()
	return cmd
}

func (m *model) handleEnter() (tea.Model, tea.Cmd) {
	if m.suggestionIdx >= 0 && m.suggestionIdx < len(m.suggestions) {
		s := m.suggestions[m.suggestionIdx]
		m.acceptSuggestion(m.suggestionIdx)
		if s.AppendSpace {
			// Command expects a subcommand or argument: stay on the line so the
			// user can continue (suggestions were refreshed by acceptSuggestion).
			return m, nil
		}
	}
	display := strings.TrimSpace(m.input.Value())
	line := m.pastes.expand(display)
	if question, ok := parseBtwCommand(line); ok {
		m.history.record(line)
		m.input.SetValue("")
		m.pastes = newPasteStore()
		m.clearSuggestions()
		m.syncInputLayout()
		return m.dispatchBtw(question)
	}
	if isCopyBtwCommand(line) {
		if ans := m.btwAnswerForCopy(); ans != "" {
			m.history.record(line)
			m.input.SetValue("")
			m.pastes = newPasteStore()
			m.clearSuggestions()
			m.syncInputLayout()
			return m, m.copyToClipboard(ans)
		}
	}
	if display != "" {
		// The user moved on to the next message; the title announcement has
		// served its purpose and must not linger as a stale status line.
		m.titleDismissed = true
		// The copy hint pointed at the reply the user is now answering.
		m.copyHint = ""
		m.draftNotice = ""
	}
	m.input.SetValue("")
	m.pastes = newPasteStore() // reset paste store on submit
	m.clearSuggestions()
	return m, func() tea.Msg { return submitMsg{line: line, display: display} }
}

// handleBusyEnter queues the current input for submission after the in-flight
// turn finishes. Most slash commands cannot be queued (they may depend on live
// session state), so they are rejected with a brief notice. However, specific
// safe slash commands (like /goal pause) can be executed concurrently.
func (m *model) handleBusyEnter() (tea.Model, tea.Cmd) {
	if m.suggestionIdx >= 0 && m.suggestionIdx < len(m.suggestions) {
		s := m.suggestions[m.suggestionIdx]
		m.acceptSuggestion(m.suggestionIdx)
		if s.AppendSpace {
			return m, nil
		}
	}
	display := strings.TrimSpace(m.input.Value())
	line := m.pastes.expand(display)
	if display == "" {
		m.handleBtwEmptyEnter()
		return m, nil
	}
	if question, ok := parseBtwCommand(line); ok {
		m.history.record(line)
		m.input.SetValue("")
		m.pastes = newPasteStore()
		m.clearSuggestions()
		m.syncInputLayout()
		return m.dispatchBtw(question)
	}
	if isCopyBtwCommand(line) {
		if ans := m.btwAnswerForCopy(); ans != "" {
			m.history.record(line)
			m.input.SetValue("")
			m.pastes = newPasteStore()
			m.clearSuggestions()
			m.syncInputLayout()
			return m, m.copyToClipboard(ans)
		}
	}
	if strings.HasPrefix(display, "/") {
		// Allow safe read-only or goal-pausing commands to run concurrently.
		if isConcurrentSafeSlash(display) {
			m.input.SetValue("")
			m.pastes = newPasteStore()
			m.clearSuggestions()
			m.syncInputLayout()
			return m, m.runConcurrentSlash(line)
		}
		if slash.IsBangInput(display) {
			m.enqueueMessage(display)
			m.input.SetValue("")
			m.clearSuggestions()
			m.syncInputLayout()
			return m, nil
		}
		m.addBlock(roleInfo, "Slash commands cannot be queued; wait for the current turn to finish.")
		return m, nil
	}
	if m.hasRunningWait() {
		if _, ok := m.app.(ui.SidebarAsker); ok {
			return m.startSidebarAsk(display, line)
		}
	}
	m.enqueueMessage(display)
	m.input.SetValue("")
	m.clearSuggestions()
	m.syncInputLayout()
	return m, nil
}

func isConcurrentSafeSlash(line string) bool {
	l := strings.ToLower(line)
	return l == "/goal pause" || strings.HasPrefix(l, "/goal pause ") || l == "/goal status" || l == "/stats" ||
		l == "/grill pause" || l == "/grill status" ||
		l == "/constraints list" ||
		// Reading the scratchpad mid-turn is the point: it shows what the model
		// is currently holding on to. Clearing it mid-turn is not, so only the
		// read is admitted.
		l == "/scratchpad" || l == "/scratchpad show" ||
		l == "/chat debug" ||
		l == "/copy btw" ||
		l == "/takeover" ||
		l == "/team" || strings.HasPrefix(l, "/team ") ||
		strings.HasPrefix(l, "/stats ")
}

func (m *model) runConcurrentSlash(line string) tea.Cmd {
	gen := m.activeStreamGen.Load()
	return func() tea.Msg {
		// Run in background context so it doesn't get canceled if the turn cancels.
		events, err := m.app.HandleInput(context.Background(), line)
		if err != nil {
			return streamEventMsg{gen: gen, event: ui.StreamEvent{Type: ui.StreamError, Err: err}}
		}
		// Return the first event, ignoring StreamDone to avoid ending the busy turn.
		for ev := range events {
			if ev.Type == ui.StreamDone {
				continue
			}
			return concurrentStreamEventMsg{gen: gen, event: ev, ch: events}
		}
		return nil
	}
}

// handleBusyTab queues the current (non-slash) input while a turn runs, matching
// gemini-cli's explicit Tab-to-queue. With no buffered text it is a no-op.
func (m *model) handleBusyTab() (tea.Model, tea.Cmd) {
	display := strings.TrimSpace(m.input.Value())
	if display == "" || strings.HasPrefix(display, "/") {
		return m, nil
	}
	m.enqueueMessage(display)
	m.input.SetValue("")
	// We don't reset m.pastes here because the queued message is just staged;
	// it will be flushed or popped later.
	m.clearSuggestions()
	m.syncInputLayout()
	return m, nil
}

// enqueueMessage appends a message to the pending queue and records it in the
// prompt history so Up recalls it like a submitted prompt.
func (m *model) hasRunningWait() bool {
	if m.activeCard != nil && m.activeCard.toolName == wireWaitUntil && m.activeCard.phase == toolRunning {
		return true
	}
	for _, c := range m.cardByID {
		if c != nil && c.toolName == wireWaitUntil && c.phase == toolRunning {
			return true
		}
	}
	return false
}

func (m *model) startSidebarAsk(display, line string) (tea.Model, tea.Cmd) {
	if m.sidebarCancel != nil {
		m.addBlock(roleInfo, "A question is already being answered.")
		return m, nil
	}
	asker, ok := m.app.(ui.SidebarAsker)
	if !ok {
		m.enqueueMessage(display)
		m.input.SetValue("")
		m.clearSuggestions()
		m.syncInputLayout()
		return m, nil
	}
	m.history.record(line)
	m.input.SetValue("")
	m.pastes = newPasteStore()
	m.clearSuggestions()
	m.syncInputLayout()
	m.addBlock(roleUser, display)

	ctx, cancel := context.WithCancel(context.Background())
	m.sidebarCancel = cancel
	return m, func() tea.Msg {
		events, err := asker.AskSidebar(ctx, line)
		if err != nil {
			return sidebarStreamEventMsg{event: ui.StreamEvent{Type: ui.StreamError, Err: err}, done: true}
		}
		ev, ok := <-events
		if !ok {
			return sidebarStreamEventMsg{done: true}
		}
		return sidebarStreamEventMsg{event: ev, ch: events}
	}
}

func (m *model) handleSidebarStream(msg sidebarStreamEventMsg) (tea.Model, tea.Cmd) {
	if msg.done {
		m.finishSidebar()
		if msg.event.Type == ui.StreamError {
			if msg.event.Err != nil {
				m.addBlock(roleError, msg.event.Err.Error())
			} else if msg.event.Text != "" {
				m.addBlock(roleError, msg.event.Text)
			}
		}
		return m, nil
	}
	switch msg.event.Type {
	case ui.StreamTextDelta:
		m.addResponseDelta(msg.event.Text)
	case ui.StreamError:
		if msg.event.Err != nil {
			m.addBlock(roleError, msg.event.Err.Error())
		} else if msg.event.Text != "" {
			m.addBlock(roleError, msg.event.Text)
		}
	case ui.StreamDone:
		m.finishSidebar()
		return m, nil
	case ui.StreamInfo:
		m.addBlock(roleInfo, msg.event.Text)
	}
	if msg.ch == nil {
		m.finishSidebar()
		return m, nil
	}
	return m, waitSidebarStream(msg.ch)
}

func (m *model) cancelSidebar() {
	if m.sidebarCancel == nil {
		return
	}
	m.sidebarCancel()
	m.sidebarCancel = nil
	m.closeResponse()
	m.addBlock(roleInfo, "Question canceled.")
}

func (m *model) finishSidebar() {
	m.sidebarCancel = nil
	m.closeResponse()
}

func (m *model) enqueueMessage(display string) {
	m.queue = append(m.queue, display)
	m.history.record(m.pastes.expand(display))
	m.addBlock(roleInfo, fmt.Sprintf("Queued message (%d pending).", len(m.queue)))
}

// popQueuedIntoInput loads the entire pending queue into the input box when the
// input is empty (gemini-cli's "Up on empty input pops queued messages"). It
// returns true when it consumed the queue.
func (m *model) popQueuedIntoInput() bool {
	if len(m.queue) == 0 || strings.TrimSpace(m.input.Value()) != "" {
		return false
	}
	combined := strings.Join(m.queue, "\n\n")
	m.queue = nil
	m.input.SetValue(combined)
	m.syncInputLayout()
	m.refreshSuggestions()
	return true
}

// restoreQueuedIntoInput merges all pending queued messages into the input box
// (preserving any draft text the user was typing) when a turn parks via Pause.
func (m *model) restoreQueuedIntoInput() {
	if len(m.queue) == 0 {
		return
	}
	queued := strings.Join(m.queue, "\n\n")
	m.queue = nil
	existing := strings.TrimSpace(m.input.Value())
	if existing != "" {
		m.input.SetValue(queued + "\n\n" + existing)
	} else {
		m.input.SetValue(queued)
	}
	m.syncInputLayout()
	m.refreshSuggestions()
}

// flushQueue submits any messages queued during the just-finished turn, joined
// with blank lines, as a single new turn. Returns the command that starts the
// stream, or nil when the queue is empty.
func (m *model) flushQueue() tea.Cmd {
	if len(m.queue) == 0 {
		return nil
	}
	combined := strings.Join(m.queue, "\n\n")
	line := m.pastes.expand(combined)
	m.queue = nil
	m.pastes = newPasteStore() // reset paste store on submit
	return func() tea.Msg { return submitMsg{line: line, display: combined} }
}

// cursorPos selects where the cursor lands after a history entry is loaded.
type cursorPos int

const (
	cursorStart cursorPos = iota
	cursorEnd
)

// inputSingleVisualLine reports whether the input occupies a single visual
// (wrapped) row, so Up/Down should fall through to history navigation.
func (m *model) inputSingleVisualLine() bool {
	return m.input.LineCount() == 1 && m.input.LineInfo().Height == 1
}

// inputAtFirstVisualRow reports whether the cursor is on the first visual row of
// the whole input (logical line 0, first wrapped row).
func (m *model) inputAtFirstVisualRow() bool {
	return m.input.Line() == 0 && m.input.LineInfo().RowOffset == 0
}

// inputAtLastVisualRow reports whether the cursor is on the last visual row of
// the whole input (last logical line, last wrapped row).
func (m *model) inputAtLastVisualRow() bool {
	li := m.input.LineInfo()
	return m.input.Line() == m.input.LineCount()-1 && li.RowOffset == li.Height-1
}

// handleHistoryUp implements gemini-cli's Up behavior: move the cursor up a
// visual line within multi-line text; at the first row move to line start; when
// already at the start, pop any queued messages or step back through history.
func (m *model) handleHistoryUp() (tea.Model, tea.Cmd) {
	if !m.inputSingleVisualLine() && !m.inputAtFirstVisualRow() {
		m.input.CursorUp()
		m.syncInputLayout()
		return m, nil
	}
	if m.input.LineInfo().ColumnOffset > 0 {
		m.input.CursorStart()
		m.syncInputLayout()
		return m, nil
	}
	if m.popQueuedIntoInput() {
		return m, nil
	}
	if text, ok := m.history.up(m.input.Value()); ok {
		m.applyHistoryEntry(text, cursorStart)
	}
	return m, nil
}

// handleHistoryDown implements gemini-cli's Down behavior: move the cursor down
// a visual line within multi-line text; at the last row move to line end; when
// already at the end, step forward through history (and finally the draft).
func (m *model) handleHistoryDown() (tea.Model, tea.Cmd) {
	if !m.inputSingleVisualLine() && !m.inputAtLastVisualRow() {
		m.input.CursorDown()
		m.syncInputLayout()
		return m, nil
	}
	// Move to the end of the line first; if that changes the cursor we were not
	// at the end yet, so stop here. (LineInfo.Width can include a trailing
	// soft-wrap space, so compare the cursor column before/after instead.)
	before := m.input.LineInfo().ColumnOffset
	m.input.CursorEnd()
	if m.input.LineInfo().ColumnOffset != before {
		m.syncInputLayout()
		return m, nil
	}
	if text, ok := m.history.down(m.input.Value()); ok {
		m.applyHistoryEntry(text, cursorEnd)
	}
	return m, nil
}

// applyHistoryEntry replaces the input with a history entry and positions the
// cursor at the start (Up) or end (Down), matching gemini-cli's default cursor
// placement when browsing history.
//
// The completion menu is closed rather than refreshed: opening it for a
// recalled slash command would hand the arrow keys to the menu, so the next Up
// could never reach the entry behind it. Completions are driven by keystrokes
// (applyInputKey refreshes after every edit) and by Tab, never by a
// programmatic load.
func (m *model) applyHistoryEntry(text string, pos cursorPos) {
	m.input.SetValue(text)
	if pos == cursorStart {
		m.inputCursorToBegin()
	}
	m.syncInputLayout()
	m.clearSuggestions()
}

// inputCursorToBegin moves the textarea cursor to the very beginning (row 0,
// col 0) using only the widget's public API. SetValue leaves the cursor at the
// end, so we walk up visual rows until reaching the top.
func (m *model) inputCursorToBegin() {
	for n := 0; n < 2000; n++ {
		li := m.input.LineInfo()
		if m.input.Line() == 0 && li.RowOffset == 0 {
			break
		}
		m.input.CursorUp()
	}
	m.input.CursorStart()
}

// inputIsSlashLine reports whether the composer holds a slash command, i.e.
// whether refreshSuggestions would consult the slash completer.
func (m *model) inputIsSlashLine() bool {
	return strings.HasPrefix(m.input.Value(), "/")
}

// refreshSuggestions recomputes the completion list from the current input.
// Slash commands (line starts with "/") use the slash Completer; otherwise an
// active "@path" mention at the end of the input uses the MentionCompleter. It
// is a no-op when neither applies. Selection resets to "typing" (no highlight)
// on every change.
func (m *model) refreshSuggestions() {
	m.clearSuggestions()
	val := m.input.Value()
	if strings.HasPrefix(val, "/") {
		completer, ok := m.app.(ui.Completer)
		if !ok {
			return
		}
		res := completer.Complete(val)
		m.suggestions = res.Items
		m.completionFrom = res.ReplaceFrom
		return
	}
	if mc, ok := m.app.(ui.MentionCompleter); ok {
		res := mc.CompleteMention(val, m.inputByteCursor())
		m.suggestions = res.Items
		m.completionFrom = res.ReplaceFrom
	}
}

// inputByteCursor returns the byte offset of the textarea cursor within
// m.input.Value(), so @-mention completion targets the token the cursor is in
// rather than always the end of the input. The textarea exposes no flat offset,
// so the column is reconstructed from LineInfo (StartColumn+ColumnOffset is the
// cursor's rune column within the current logical line) and added to the byte
// length of the preceding lines.
func (m *model) inputByteCursor() int {
	val := m.input.Value()
	lines := strings.Split(val, "\n")
	row := m.input.Line()
	if row < 0 || row >= len(lines) {
		return len(val)
	}
	li := m.input.LineInfo()
	col := li.StartColumn + li.ColumnOffset
	off := 0
	for i := 0; i < row; i++ {
		off += len(lines[i]) + 1 // +1 for the '\n' separator
	}
	runes := []rune(lines[row])
	if col < 0 {
		col = 0
	}
	if col > len(runes) {
		col = len(runes)
	}
	return off + len(string(runes[:col]))
}

func (m *model) clearSuggestions() {
	m.suggestions = nil
	m.suggestionIdx = -1
}

// moveSuggestion advances the highlight by delta with wrap-around.
func (m *model) moveSuggestion(delta int) {
	n := len(m.suggestions)
	if n == 0 {
		return
	}
	if m.suggestionIdx < 0 {
		if delta > 0 {
			m.suggestionIdx = 0
		} else {
			m.suggestionIdx = n - 1
		}
		return
	}
	m.suggestionIdx = (m.suggestionIdx + delta%n + n) % n
}

// acceptSuggestion replaces the active token with the chosen suggestion and
// refreshes the list (so a completed parent reveals its subcommands/args).
func (m *model) acceptSuggestion(i int) {
	if i < 0 || i >= len(m.suggestions) {
		return
	}
	s := m.suggestions[i]
	val := m.input.Value()
	from := m.completionFrom
	if from < 0 || from > len(val) {
		from = len(val)
	}
	// Preserve any text after the cursor so completing a token mid-line does not
	// truncate the rest of the input. For the common end-of-input case cur ==
	// len(val) and this collapses to the previous behaviour.
	cur := m.inputByteCursor()
	if cur < from || cur > len(val) {
		cur = len(val)
	}
	insert := s.Insert
	if s.AppendSpace {
		insert += " "
	}
	m.input.SetValue(val[:from] + insert + val[cur:])
	m.input.CursorEnd()
	m.refreshSuggestions()
}

// syncInputPrompt sets the input prefix to "<Mode> " (e.g. "Plan> "). It uses a
// per-line prompt function so only the first visual row carries the mode prefix;
// wrapped continuation rows (and the textarea's end-of-buffer padding rows) are
// blank, aligned under the text. This mirrors gemini-cli's single-prompt input
// and prevents a duplicate "Agent> " row from appearing below the cursor.
// Input placeholder strings. While a turn is in flight, anything submitted is
// queued for after the turn (handleBusyEnter), so the busy hint says "Queue"
// to signal the composer is not idle — the only other "still working" cue is
// the Working… spinner row.
const (
	inputPlaceholderIdle   = "Type a message"
	inputPlaceholderBusy   = "Queue a message"
	inputPlaceholderWait   = "Ask a question while waiting"
	inputPlaceholderLeased = "Controlled by Team Lead (/takeover or /btw)"
)

// syncInputPlaceholder keeps the composer placeholder in step with the turn
// state so an editable input during a running turn does not look idle.
func (m *model) syncInputPlaceholder() {
	if cs, ok := m.composerStatus(); ok && cs.LeasedStatusText != "" && strings.HasPrefix(cs.LeasedStatusText, "Leased") {
		m.input.Placeholder = inputPlaceholderLeased
		return
	}
	if m.busy && m.hasRunningWait() {
		m.input.Placeholder = inputPlaceholderWait
		return
	}
	if m.busy {
		m.input.Placeholder = inputPlaceholderBusy
		return
	}
	m.input.Placeholder = inputPlaceholderIdle
}

func (m *model) syncInputPrompt(mode string) {
	prompt := inputPromptForMode(mode)
	if m.ptyFocus {
		prompt = shellPrompt
	}
	width := runewidth.StringWidth(prompt)
	m.input.SetPromptFunc(width, func(line int) string {
		if line == 0 {
			return prompt
		}
		return ""
	})
	// Mode change alters the prompt width, so we must recompute textarea width.
	if m.width > 0 {
		m.syncInputLayout()
	}
}

func inputPromptForMode(mode string) string {
	mode = strings.TrimSpace(strings.ToLower(mode))
	switch mode {
	case "", "agent":
		return "Agent> "
	case "team-lead", "teamlead", "lead":
		return "Lead> "
	default:
		return strings.ToUpper(mode[:1]) + mode[1:] + "> "
	}
}
