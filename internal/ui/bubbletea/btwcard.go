package bubbletea

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

const (
	// btwCollapsedBodyLines caps the visible body rows when a /btw card is
	// collapsed so long answers do not crowd the main conversation viewport.
	btwCollapsedBodyLines = 6
	// btwExpandedBodyLines caps the visible body rows when a /btw card is
	// expanded; taller answers scroll inside the card with Up/Down/PgUp/PgDn.
	btwExpandedBodyLines = 14
	// btwMinCardWidth prevents degenerate borders on very narrow terminals.
	btwMinCardWidth = 12
	// btwAlreadyRunningMsg matches the Antigravity CLI notice when a second
	// /btw is submitted while one is still streaming.
	btwAlreadyRunningMsg = "A /btw side question is already running. Wait for it to finish or press Esc to cancel it."
	// btwUsageMsg is shown for bare /btw before any side question has been asked.
	btwUsageMsg = "Usage: /btw <question>"
)

// btwToolState tracks the lifecycle of one tool call inside a /btw card.
type btwToolState int

const (
	btwToolRunning btwToolState = iota
	btwToolDone
	btwToolFailed
)

// btwToolStatus records one tool invocation executed during a /btw turn.
type btwToolStatus struct {
	callID  string
	name    string
	summary string
	state   btwToolState
}

// btwEntry holds one session-scoped /btw side question and its UI state.
type btwEntry struct {
	question     string
	answer       string
	errMsg       string
	tools        []btwToolStatus
	running      bool
	collapsed    bool
	scrollOffset int
}

// btwStreamEventMsg delivers one StreamEvent from an active AskBtw stream.
type btwStreamEventMsg struct {
	gen   uint64
	event ui.StreamEvent
	ch    <-chan ui.StreamEvent
}

// btwStreamDoneMsg signals that the active AskBtw stream ended or failed to start.
type btwStreamDoneMsg struct {
	gen uint64
	err error
}

// waitBtwStream reads the next event from an AskBtw channel off the UI loop.
func waitBtwStream(ch <-chan ui.StreamEvent, gen uint64) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok || ev.Type == ui.StreamDone {
			return btwStreamDoneMsg{gen: gen}
		}
		return btwStreamEventMsg{gen: gen, event: ev, ch: ch}
	}
}

// startBtwCmd invokes AskBtw off the Update goroutine and delivers its first event.
func startBtwCmd(asker ui.BtwAsker, ctx context.Context, question string, gen uint64) tea.Cmd {
	return func() tea.Msg {
		ch, err := asker.AskBtw(ctx, question)
		if err != nil {
			return btwStreamDoneMsg{gen: gen, err: err}
		}
		ev, ok := <-ch
		if !ok || ev.Type == ui.StreamDone {
			return btwStreamDoneMsg{gen: gen}
		}
		return btwStreamEventMsg{gen: gen, event: ev, ch: ch}
	}
}

// parseBtwCommand reports whether line is a /btw command and returns its
// trimmed question argument (empty for bare /btw).
func parseBtwCommand(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 4 || !strings.EqualFold(trimmed[:4], "/btw") {
		return "", false
	}
	if len(trimmed) == 4 {
		return "", true
	}
	if trimmed[4] != ' ' && trimmed[4] != '\t' && trimmed[4] != '\n' {
		return "", false
	}
	return strings.TrimSpace(trimmed[4:]), true
}

// isCopyBtwCommand reports whether line is `/copy btw` (case-insensitive).
func isCopyBtwCommand(line string) bool {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(line)))
	return len(fields) == 2 && fields[0] == "/copy" && fields[1] == "btw"
}

// btwRunning reports whether a /btw side question is currently executing.
func (m *model) btwRunning() bool {
	return m.btwCancel != nil
}

// btwCardActive reports whether the /btw card is visible and eligible for
// keyboard navigation (no modal overlay, PTY focus, or inline prompt active).
func (m *model) btwCardActive() bool {
	return m.btwVisible && len(m.btwEntries) > 0 &&
		!m.hasOverlay() && !m.ptyFocus && m.askReply == nil && m.confirmReply == nil
}

// dispatchBtw handles `/btw` (reopen latest card or show usage) and
// `/btw <question>` (start a new side question).
func (m *model) dispatchBtw(question string) (tea.Model, tea.Cmd) {
	question = strings.TrimSpace(question)
	if question == "" {
		if len(m.btwEntries) > 0 {
			m.btwVisible = true
			m.btwIdx = len(m.btwEntries) - 1
			m.syncViewportContent()
			return m, nil
		}
		m.addBlock(roleInfo, btwUsageMsg)
		m.syncViewportContent()
		return m, nil
	}
	if m.btwCancel != nil {
		m.addBlock(roleInfo, btwAlreadyRunningMsg)
		m.syncViewportContent()
		return m, nil
	}
	asker, ok := m.app.(ui.BtwAsker)
	if !ok {
		m.addBlock(roleError, "/btw side questions are unavailable in this session.")
		m.syncViewportContent()
		return m, nil
	}

	base := m.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	m.btwGen++
	gen := m.btwGen
	m.btwCancel = cancel
	m.btwStream = nil
	m.btwEntries = append(m.btwEntries, btwEntry{
		question:  question,
		running:   true,
		collapsed: true,
	})
	m.btwVisible = true
	m.btwIdx = len(m.btwEntries) - 1
	m.syncViewportContent()

	cmd := startBtwCmd(asker, ctx, question, gen)
	if !m.busy {
		return m, tea.Batch(cmd, m.spin.Tick)
	}
	return m, cmd
}

// handleBtwStreamEvent applies a streaming event exclusively to the active
// /btw entry without touching m.blocks or main turn state.
func (m *model) handleBtwStreamEvent(msg btwStreamEventMsg) (tea.Model, tea.Cmd) {
	if msg.gen != m.btwGen || len(m.btwEntries) == 0 {
		return m, nil
	}
	m.btwStream = msg.ch
	entry := &m.btwEntries[len(m.btwEntries)-1]

	switch msg.event.Type {
	case ui.StreamTextDelta:
		entry.answer += msg.event.Text
	case ui.StreamToolStart:
		entry.tools = append(entry.tools, btwToolStatus{
			callID:  msg.event.ToolCallID,
			name:    msg.event.ToolName,
			summary: btwFirstLine(msg.event.Text),
			state:   btwToolRunning,
		})
	case ui.StreamToolResult:
		settleBtwTool(entry.tools, msg.event)
	case ui.StreamError:
		if msg.event.Err != nil {
			entry.errMsg = msg.event.Err.Error()
		} else if msg.event.Text != "" {
			entry.errMsg = msg.event.Text
		}
	case ui.StreamInfo:
		if text := strings.TrimSpace(msg.event.Text); text != "" {
			if entry.answer != "" {
				entry.answer += "\n" + text
			} else {
				entry.answer = text
			}
		}
	case ui.StreamDone:
		m.finishBtw(nil)
		return m, nil
	}

	if m.btwVisible {
		m.syncViewportContent()
	}
	if msg.ch == nil {
		m.finishBtw(nil)
		return m, nil
	}
	return m, waitBtwStream(msg.ch, msg.gen)
}

// handleBtwStreamDone finalizes the active /btw entry when its stream closes.
func (m *model) handleBtwStreamDone(msg btwStreamDoneMsg) (tea.Model, tea.Cmd) {
	if msg.gen != m.btwGen {
		return m, nil
	}
	m.finishBtw(msg.err)
	return m, nil
}

// finishBtw marks the active /btw entry complete and releases its cancel handle.
func (m *model) finishBtw(err error) {
	m.btwCancel = nil
	m.btwStream = nil
	if len(m.btwEntries) > 0 {
		entry := &m.btwEntries[len(m.btwEntries)-1]
		entry.running = false
		for i := range entry.tools {
			if entry.tools[i].state == btwToolRunning {
				if err != nil {
					entry.tools[i].state = btwToolFailed
				} else {
					entry.tools[i].state = btwToolDone
				}
			}
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			entry.errMsg = err.Error()
		}
	}
	if m.btwVisible {
		m.syncViewportContent()
	}
}

// cancelBtw cancels only the running /btw side question (never m.turnCancel).
// When markEntry is true, the active entry records that it was canceled.
func (m *model) cancelBtw(markEntry bool) {
	if m.btwCancel == nil {
		return
	}
	cancel := m.btwCancel
	m.btwCancel = nil
	m.btwStream = nil
	m.btwGen++
	cancel()
	if markEntry && len(m.btwEntries) > 0 {
		entry := &m.btwEntries[len(m.btwEntries)-1]
		entry.running = false
		for i := range entry.tools {
			if entry.tools[i].state == btwToolRunning {
				entry.tools[i].state = btwToolFailed
			}
		}
		if entry.errMsg == "" {
			entry.errMsg = "Canceled."
		}
		if m.btwVisible {
			m.syncViewportContent()
		}
	}
}

// resetBtwSession cancels any running /btw and clears session /btw history
// (called on /clear and /chat resume session switches).
func (m *model) resetBtwSession() {
	m.cancelBtw(false)
	m.btwEntries = nil
	m.btwVisible = false
	m.btwIdx = 0
}

// btwAnswerForCopy returns the currently viewed /btw answer (when visible and
// non-empty) or the most recent non-empty /btw answer in session history.
func (m *model) btwAnswerForCopy() string {
	if m.btwVisible && m.btwIdx >= 0 && m.btwIdx < len(m.btwEntries) {
		if ans := strings.TrimSpace(m.btwEntries[m.btwIdx].answer); ans != "" {
			return ans
		}
	}
	for i := len(m.btwEntries) - 1; i >= 0; i-- {
		if ans := strings.TrimSpace(m.btwEntries[i].answer); ans != "" {
			return ans
		}
	}
	return ""
}

// handleBtwScrollKey intercepts Up/Down/PgUp/PgDn before the main viewport
// scroll handler when an expanded /btw card has scrollable overflow and the
// composer input is empty with no open suggestions.
func (m *model) handleBtwScrollKey(key string) bool {
	if !m.btwCardActive() || len(m.suggestions) > 0 || strings.TrimSpace(m.input.Value()) != "" {
		return false
	}
	entry := &m.btwEntries[m.btwIdx]
	if entry.collapsed {
		return false
	}
	layout := m.computeBtwCardLayout(entry)
	if layout.totalLines <= layout.visibleLines {
		return false
	}
	maxOffset := layout.totalLines - layout.visibleLines
	switch key {
	case "up":
		if entry.scrollOffset > 0 {
			entry.scrollOffset--
		}
		return true
	case "down":
		if entry.scrollOffset < maxOffset {
			entry.scrollOffset++
		}
		return true
	case "pgup":
		entry.scrollOffset -= layout.visibleLines
		if entry.scrollOffset < 0 {
			entry.scrollOffset = 0
		}
		return true
	case "pgdown":
		entry.scrollOffset += layout.visibleLines
		if entry.scrollOffset > maxOffset {
			entry.scrollOffset = maxOffset
		}
		return true
	default:
		return false
	}
}

// handleBtwHistoryKey cycles session /btw history on Left/Right when the card
// is visible, input is empty, suggestions are closed, and >1 entry exists.
func (m *model) handleBtwHistoryKey(key string) bool {
	if !m.btwCardActive() || len(m.suggestions) > 0 || strings.TrimSpace(m.input.Value()) != "" || len(m.btwEntries) <= 1 {
		return false
	}
	switch key {
	case "left":
		if m.btwIdx > 0 {
			m.btwIdx--
			m.syncViewportContent()
		}
		return true
	case "right":
		if m.btwIdx < len(m.btwEntries)-1 {
			m.btwIdx++
			m.syncViewportContent()
		}
		return true
	default:
		return false
	}
}

// handleBtwTab toggles collapsed/expanded on the active /btw entry when the
// card is visible, suggestions are closed, and input is empty.
func (m *model) handleBtwTab() bool {
	if !m.btwCardActive() || len(m.suggestions) > 0 || strings.TrimSpace(m.input.Value()) != "" {
		return false
	}
	entry := &m.btwEntries[m.btwIdx]
	entry.collapsed = !entry.collapsed
	entry.scrollOffset = 0
	m.syncViewportContent()
	return true
}

// handleBtwEmptyEnter cancels a running /btw or dismisses a finished /btw card
// when Enter is pressed on empty input with no open suggestions.
func (m *model) handleBtwEmptyEnter() bool {
	if !m.btwCardActive() || len(m.suggestions) > 0 || strings.TrimSpace(m.input.Value()) != "" {
		return false
	}
	if m.btwCancel != nil {
		m.cancelBtw(true)
		return true
	}
	m.btwVisible = false
	m.syncViewportContent()
	return true
}

type btwCardLayout struct {
	width        int
	inner        int
	bodyLines    []string
	visibleSlice []string
	totalLines   int
	visibleLines int
	offset       int
	hint         string
	totalRows    int
}

// btwCardMaxRows returns the maximum total rows the /btw card may occupy
// without pushing bodyHeight below its minimum of 3 rows. Zero means unbounded
// (before the first WindowSizeMsg).
func (m *model) btwCardMaxRows() int {
	if m.height <= 0 {
		return 0
	}
	headerRows := 1
	if m.inline {
		headerRows = 0
	}
	baseChrome := 5 + headerRows + m.suggestionRows() + m.statusRowRows() + m.activityRows() + separatorRows + (m.inputHeight() - 1)
	avail := m.height - baseChrome - 3
	if avail < 4 {
		return 4
	}
	return avail
}

// btwCardRows returns the exact number of terminal rows rendered by
// renderBtwCard, or 0 when the card is hidden.
func (m *model) btwCardRows() int {
	if !m.btwVisible || len(m.btwEntries) == 0 {
		return 0
	}
	idx := clampBtwIdx(m.btwIdx, len(m.btwEntries))
	return m.computeBtwCardLayout(&m.btwEntries[idx]).totalRows
}

// renderBtwCard draws the bordered /btw card above the composer, or "" when hidden.
func (m *model) renderBtwCard() string {
	if !m.btwVisible || len(m.btwEntries) == 0 {
		return ""
	}
	idx := clampBtwIdx(m.btwIdx, len(m.btwEntries))
	entry := &m.btwEntries[idx]
	layout := m.computeBtwCardLayout(entry)

	borderColor := m.th.BorderColor
	if entry.running {
		borderColor = m.th.RunningBorderColor
	} else if entry.errMsg != "" && strings.TrimSpace(entry.answer) == "" {
		borderColor = m.th.ErrorBorderColor
	}
	border := lipgloss.NewStyle().Foreground(borderColor)

	var b strings.Builder
	b.WriteString(btwCardTop(entry, m.spin, m.th, border, layout.width, idx, len(m.btwEntries)))
	b.WriteString("\n")
	for _, line := range layout.visibleSlice {
		content := padOrTruncate(line, layout.inner)
		b.WriteString(border.Render("│") + " " + content + " " + border.Render("│"))
		b.WriteString("\n")
	}
	if layout.hint != "" {
		content := padOrTruncate(m.th.Dim.Render(layout.hint), layout.inner)
		b.WriteString(border.Render("│") + " " + content + " " + border.Render("│"))
		b.WriteString("\n")
	}
	bottom := border.Render("╰" + strings.Repeat("─", layout.width-2) + "╯")
	b.WriteString(ansi.Truncate(bottom, layout.width, ""))
	return b.String()
}

func (m *model) computeBtwCardLayout(entry *btwEntry) btwCardLayout {
	width := m.wrapWidth()
	if width < btwMinCardWidth {
		width = btwMinCardWidth
	}
	inner := width - 4 // "│ " + content + " │"
	if inner < 1 {
		inner = 1
	}

	bodyLines := buildBtwBodyLines(entry, inner, m.th)
	if len(bodyLines) == 0 {
		bodyLines = []string{m.th.Dim.Render("(no response)")}
	}
	totalLines := len(bodyLines)

	maxVisible := btwCollapsedBodyLines
	if !entry.collapsed {
		maxVisible = btwExpandedBodyLines
	}
	if maxRows := m.btwCardMaxRows(); maxRows > 0 {
		// Reserve 2 rows for borders + 1 row for the hint footer.
		budget := maxRows - 3
		if budget < 1 {
			budget = 1
		}
		if maxVisible > budget {
			maxVisible = budget
		}
	}

	visibleLines := totalLines
	if visibleLines > maxVisible {
		visibleLines = maxVisible
	}

	offset := 0
	if totalLines > visibleLines {
		if entry.collapsed {
			if entry.running {
				// Follow newest streaming lines while running.
				offset = totalLines - visibleLines
			} else {
				offset = 0
			}
		} else {
			offset = entry.scrollOffset
			maxOffset := totalLines - visibleLines
			if offset < 0 {
				offset = 0
			}
			if offset > maxOffset {
				offset = maxOffset
			}
		}
	}

	visibleSlice := bodyLines[offset : offset+visibleLines]
	hint := buildBtwHint(entry, totalLines, visibleLines, offset, len(m.btwEntries))
	totalRows := 2 + len(visibleSlice)
	if hint != "" {
		totalRows++
	}

	return btwCardLayout{
		width:        width,
		inner:        inner,
		bodyLines:    bodyLines,
		visibleSlice: visibleSlice,
		totalLines:   totalLines,
		visibleLines: visibleLines,
		offset:       offset,
		hint:         hint,
		totalRows:    totalRows,
	}
}

func btwCardTop(entry *btwEntry, s spinner.Model, th theme.Theme, border lipgloss.Style, width, idx, total int) string {
	var leftParts []string
	if entry.running {
		leftParts = append(leftParts, s.View())
	}
	leftParts = append(leftParts, th.Accent.Render("/btw:"))
	prefix := strings.Join(leftParts, " ")

	counter := ""
	if total > 1 {
		counter = " " + th.Dim.Render(fmt.Sprintf("%d/%d", idx+1, total))
	}

	// Columns consumed by chrome: "╭─ " (3) + prefix + " " (1) + counter + " ─╮" (3)
	qBudget := width - 7 - lipgloss.Width(prefix) - lipgloss.Width(counter)
	qText := ""
	if qBudget > 1 {
		qText = truncateSingleLine(sanitizeDisplayText(entry.question), qBudget)
	}
	label := prefix
	if qText != "" {
		label += " " + th.Primary.Render(qText)
	}
	label += counter

	// Columns consumed: "╭─ " (3) + label + " " (1) + "╮" (1)
	fill := width - 5 - lipgloss.Width(label)
	if fill < 0 {
		fill = 0
	}
	top := border.Render("╭─") + " " + label + " " + border.Render(strings.Repeat("─", fill)+"╮")
	return ansi.Truncate(top, width, "")
}

func buildBtwBodyLines(entry *btwEntry, inner int, th theme.Theme) []string {
	var lines []string
	if entry.running {
		for _, t := range entry.tools {
			lines = append(lines, renderBtwToolLine(t, inner, th))
		}
		if strings.TrimSpace(entry.answer) != "" {
			lines = append(lines, renderMarkdown(strings.TrimRight(entry.answer, "\n"), inner, th)...)
		} else if len(entry.tools) == 0 {
			lines = append(lines, th.Dim.Render("Thinking…"))
		}
		return lines
	}

	if len(entry.tools) > 0 {
		summary := formatBtwToolSummary(entry.tools)
		lines = append(lines, th.Dim.Render(truncateSingleLine(summary, inner)))
	}
	if strings.TrimSpace(entry.answer) != "" {
		lines = append(lines, renderMarkdown(strings.TrimRight(entry.answer, "\n"), inner, th)...)
	}
	if entry.errMsg != "" {
		style := th.Error
		if entry.errMsg == "Canceled." {
			style = th.Dim
		}
		lines = append(lines, wrapVerbatimStyled(entry.errMsg, inner, style)...)
	}
	return lines
}

func renderBtwToolLine(t btwToolStatus, inner int, th theme.Theme) string {
	var icon string
	switch t.state {
	case btwToolDone:
		icon = th.Success.Render("✓")
	case btwToolFailed:
		icon = th.Error.Render("✗")
	default:
		icon = th.Accent.Render("⋯")
	}
	label := icon + " " + th.Secondary.Render(t.name)
	if t.summary != "" {
		label += " " + th.Dim.Render(t.summary)
	}
	return ansi.Truncate(label, inner, "…")
}

// formatBtwToolSummary formats completed /btw tool calls as a single collapsed
// line, e.g. "Called 4 tools (3 read_file, 1 run_shell_command)".
func formatBtwToolSummary(tools []btwToolStatus) string {
	if len(tools) == 0 {
		return ""
	}
	counts := make(map[string]int, len(tools))
	order := make([]string, 0, len(tools))
	for _, t := range tools {
		name := t.name
		if name == "" {
			name = "tool"
		}
		if counts[name] == 0 {
			order = append(order, name)
		}
		counts[name]++
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, fmt.Sprintf("%d %s", counts[name], name))
	}
	noun := "tools"
	if len(tools) == 1 {
		noun = "tool"
	}
	return fmt.Sprintf("Called %d %s (%s)", len(tools), noun, strings.Join(parts, ", "))
}

func buildBtwHint(entry *btwEntry, totalLines, visibleLines, offset, totalEntries int) string {
	var parts []string
	if entry.collapsed && totalLines > visibleLines {
		parts = append(parts, fmt.Sprintf("Tab: expand (+%d)", totalLines-visibleLines))
	} else if !entry.collapsed && totalLines > btwCollapsedBodyLines {
		if totalLines > visibleLines {
			end := offset + visibleLines
			if end > totalLines {
				end = totalLines
			}
			parts = append(parts, fmt.Sprintf("%d-%d/%d · ↑/↓: scroll", offset+1, end, totalLines))
		}
		parts = append(parts, "Tab: collapse")
	}
	if totalEntries > 1 {
		parts = append(parts, "←/→: history")
	}
	if entry.running {
		parts = append(parts, "Esc: cancel")
	} else {
		parts = append(parts, "Esc: dismiss")
	}
	return strings.Join(parts, " · ")
}

func settleBtwTool(tools []btwToolStatus, ev ui.StreamEvent) {
	state := btwToolDone
	if ev.IsError {
		state = btwToolFailed
	}
	if ev.ToolCallID != "" {
		for i := len(tools) - 1; i >= 0; i-- {
			if tools[i].callID == ev.ToolCallID {
				tools[i].state = state
				return
			}
		}
	}
	for i := len(tools) - 1; i >= 0; i-- {
		if tools[i].state == btwToolRunning && (ev.ToolName == "" || tools[i].name == ev.ToolName) {
			tools[i].state = state
			return
		}
	}
}

func btwFirstLine(s string) string {
	s = sanitizeDisplayText(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func truncateSingleLine(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	if lipgloss.Width(s) <= maxWidth {
		return s
	}
	if maxWidth == 1 {
		return "…"
	}
	return ansi.Truncate(s, maxWidth-1, "") + "…"
}

func clampBtwIdx(idx, n int) int {
	if n <= 0 {
		return 0
	}
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}
