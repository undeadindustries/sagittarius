package bubbletea

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/overlay"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

func (m *model) View() string {
	if m.quitting {
		return ""
	}
	if view, ok := m.overlayView(); ok {
		return overlay.FitHeight(m.th, view, m.height)
	}
	if m.inline {
		return m.inlineView()
	}
	m.syncInputLayout()
	m.syncInputPlaceholder()

	header := renderHeader(m.opts, m.th, m.width)
	footer := renderFooter(m.statusWithMetrics(), m.th, m.width)
	inputLine := m.renderInput()
	suggestions := m.renderSuggestions()

	bodyHeight := m.bodyHeight()
	m.viewport.Height = bodyHeight
	m.viewport.Width = max(m.width-2, 1)

	sections := []string{header, m.viewport.View()}
	sections = m.appendActivityAndHints(sections)
	sections = append(sections, m.renderInputSeparator())
	sections = append(sections, inputLine)
	if suggestions != "" {
		sections = append(sections, suggestions)
	}
	sections = append(sections, footer)
	return clampWidth(lipgloss.JoinVertical(lipgloss.Left, sections...), m.width)
}

// appendActivityAndHints adds the activity slot (thinking box or working line)
// and then the key-hint status row. The frame is bottom-anchored, so the slot
// that comes and goes during a turn sits above the hints: the hint row next to
// the input never moves when "Working" appears or the thinking box opens. The
// thinking box carries its own spinner in the border, so when it is visible it
// replaces the standalone working line.
func (m *model) appendActivityAndHints(sections []string) []string {
	if box := m.renderThinkingBox(); box != "" {
		sections = append(sections, box)
	} else if m.showWorkingIndicator() {
		sections = append(sections, renderWorkingLine(m.spin, m.workingDisplayLabel(), m.th, m.width))
	}
	if card := m.renderBtwCard(); card != "" {
		sections = append(sections, card)
	}
	if row := m.renderStatusRow(); row != "" {
		sections = append(sections, row)
	}
	return sections
}

// clampWidth truncates every line of the rendered frame to width cells. The
// composer layout is built so each section fits on a single (or fixed number of)
// row(s) at exactly width; any line that nonetheless exceeds the terminal width
// would soft-wrap and desynchronize Bubble Tea's frame diff, leaving ghost rows
// (duplicated status row / footer). This is a cheap, ANSI-aware safety net.
func clampWidth(frame string, width int) string {
	if width < 1 {
		return frame
	}
	lines := strings.Split(frame, "\n")
	for i, line := range lines {
		if lipgloss.Width(line) > width {
			lines[i] = ansi.Truncate(line, width, "")
		}
	}
	return strings.Join(lines, "\n")
}

// addBlock appends a discrete (non-streaming) scrollback block and closes any
// open assistant response so the next text delta starts a fresh block.
// scrollbackRoleToRole maps a ui-level restored-block role onto the internal
// scrollRole used by the renderer.
func scrollbackRoleToRole(r ui.ScrollbackRole) scrollRole {
	switch r {
	case ui.ScrollbackUser:
		return roleUser
	case ui.ScrollbackTeamLead:
		return roleTeamLead
	case ui.ScrollbackAssistant:
		return roleResponse
	default:
		return roleInfo
	}
}

func (m *model) addBlock(role scrollRole, text string) {
	m.blocks = append(m.blocks, scrollBlock{role: role, text: strings.TrimRight(text, "\n")})
	m.openResponseIdx = -1
	m.syncViewportContent()
}

// showErrorBlock renders err the way a StreamError event would, directly on
// the model. Code running inside Update must use this rather than
// Terminal.ShowError: that goes through Program.Send, whose channel is
// unbuffered and drained only by the loop that is running Update, so it
// deadlocks the TUI. A nil err is a no-op.
func (m *model) showErrorBlock(err error) {
	if err == nil {
		return
	}
	m.addBlock(roleError, err.Error())
}

// startToolCard appends a new running tool card for a StreamToolStart event,
// indexing it by call id and marking it active so subsequent output/confirm/
// result events update it in place.
func (m *model) startToolCard(ev ui.StreamEvent) {
	m.thinking = ""
	card := newToolCard(ev)

	if isSubagentTool(card.toolName) {
		if len(m.blocks) > 0 && m.blocks[len(m.blocks)-1].role == roleTaskGroup {
			// append to existing task group
			tg := m.blocks[len(m.blocks)-1].taskGroup
			tg.tasks = append(tg.tasks, card)
		} else {
			// new task group
			tg := &taskGroupBlock{tasks: []*toolCard{card}, selectedIdx: -1}
			m.blocks = append(m.blocks, scrollBlock{role: roleTaskGroup, taskGroup: tg})
		}
	} else {
		m.blocks = append(m.blocks, scrollBlock{role: roleToolCard, card: card})
		m.activeCard = card
	}
	m.openResponseIdx = -1
	if card.callID != "" {
		if m.cardByID == nil {
			m.cardByID = make(map[string]*toolCard)
		}
		m.cardByID[card.callID] = card
		if isBangCallID(card.callID) || card.toolName == "run_shell_command" {
			if m.app == nil {
				m.ptyToolCallID = card.callID
			} else if _, ok := m.app.(ui.ShellInputWriter); ok {
				m.ptyToolCallID = card.callID
			}
		}
	}
	m.syncViewportContent()
}

// toolCardFor resolves the card a follow-up tool event applies to: by call id
// when present, falling back to the active card (tool events arrive serially).
func (m *model) toolCardFor(ev ui.StreamEvent) *toolCard {
	if ev.ToolCallID != "" {
		if c, ok := m.cardByID[ev.ToolCallID]; ok {
			return c
		}
	}
	return m.activeCard
}

// clearScrollbackBlocks drops every scrollback block and closes any open
// assistant response so a restored conversation (/chat resume) replaces the
// visible history instead of being appended beneath it. The static welcome
// banner is preserved. The copy hint dies with the reply it pointed at.
func (m *model) clearScrollbackBlocks() {
	m.resetBtwSession()
	m.blocks = nil
	m.openResponseIdx = -1
	m.copyHint = ""
	m.committed = 0
	m.printInFlight = false
	m.welcomePending = false
	m.printGeneration++
	m.syncViewportContent()
}

// addResponseDelta accumulates streamed assistant text into the current
// response block, starting one if none is open.
func (m *model) addResponseDelta(text string) {
	m.lastTextDeltaAt = time.Now()
	if m.openResponseIdx < 0 {
		// Answer text is starting: reasoning for this step is over, so hide the
		// Thinking box. Cleared only when the block opens (not on every delta) so
		// any reasoning that interleaves with the answer can still surface.
		m.thinking = ""
		m.workingLabel = m.busyLabel()
		m.blocks = append(m.blocks, scrollBlock{role: roleResponse})
		m.openResponseIdx = len(m.blocks) - 1
	}
	m.blocks[m.openResponseIdx].text += text
	m.syncViewportContent()
}

// closeResponse ends the current assistant response block (end of turn).
func (m *model) closeResponse() {
	m.openResponseIdx = -1
}

// remoteReconnectingLabel returns "Reconnecting to <host>…" when the session's
// remote SSH host is actively connecting or reconnecting.
func (m *model) remoteReconnectingLabel() string {
	cs, ok := m.composerStatus()
	if !ok {
		return ""
	}
	hostID := strings.TrimSpace(cs.RemoteHostID)
	if hostID == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(cs.RemoteHostState)) {
	case "reconnecting", "connecting":
		return fmt.Sprintf("Reconnecting to %s…", hostID)
	default:
		return ""
	}
}

// busyLabel returns the activity label for the working indicator. When the
// remote SSH host is reconnecting, it surfaces that directly; otherwise when a
// tool is executing it returns "Running <display name>", while reasoning it
// returns "Thinking…", and otherwise "Pursuing goal…" or "Working…".
func (m *model) busyLabel() string {
	if reconn := m.remoteReconnectingLabel(); reconn != "" {
		return reconn
	}
	if m.runningTool != "" {
		return "Running " + toolDisplayName(m.runningTool)
	}
	if strings.TrimSpace(m.thinking) != "" {
		return "Thinking…"
	}
	cs, ok := m.composerStatus()
	if ok && cs.GoalActive {
		return "Pursuing goal…"
	}
	return "Working…"
}

// setWorkingLabel updates the activity shown on the working indicator and
// re-syncs the viewport so it stays scrolled to the bottom as the reserved row
// appears or disappears. An empty label leaves the current one in place.
func (m *model) setWorkingLabel(label string) {
	if label != "" {
		m.workingLabel = label
	}
	m.syncViewportContent()
}

// showWorkingIndicator reports whether the standalone "Working…" spinner row
// should render. The turn is busy from submit until StreamDone; the line shows
// only during genuine wait gaps (context prep, network, provider queueing,
// between tool rounds) and is suppressed whenever another element already owns
// the activity cue or visible progress makes it redundant:
//   - tool confirmation (the confirming card carries its own '?' menu),
//   - a running tool card (its header embeds the spinner),
//   - a visible thinking box (its border embeds the spinner),
//   - assistant text actively streaming into the scrollback (the words are the
//     feedback; a spinner would be noise) — but only while deltas are still
//     arriving. Once they pause (streamingSpinnerGrace) the spinner returns so
//     the silent wait for the model's next action still shows activity.
func (m *model) showWorkingIndicator() bool {
	if !m.busy {
		return false
	}
	if m.confirmReply != nil || m.askReply != nil {
		return false
	}
	if m.remoteReconnectingLabel() != "" {
		return true
	}
	if m.activeCard != nil && m.activeCard.phase == toolRunning {
		return false
	}
	if m.thinkingBoxVisible() {
		return false
	}
	if m.openResponseIdx >= 0 && time.Since(m.lastTextDeltaAt) < streamingSpinnerGrace {
		return false
	}
	return true
}

// streamingSpinnerGrace is how long after the last assistant text delta the
// working spinner stays hidden. While deltas keep arriving the words are the
// feedback; once they stop for this long the turn is waiting on the model (or a
// tool round) so the spinner reappears even with the response block still open.
const streamingSpinnerGrace = 400 * time.Millisecond

func (m *model) wrapWidth() int {
	w := m.viewport.Width
	if w <= 0 {
		w = max(m.width-2, 1)
	}
	return w
}

func (m *model) syncViewportContent() {
	if m.inline {
		return
	}
	m.viewport.Height = m.bodyHeight()
	m.scrollLines = m.renderScrollbackLines(m.wrapWidth())
	m.viewport.SetContent(m.selectionContent())
	if m.followBottom {
		m.viewport.GotoBottom()
	}
}

// handleScrollKey scrolls the conversation viewport for the dedicated scroll
// keys (PgUp/PgDn for half pages, Shift+Up/Down for single lines). It reports
// true when key was a scroll command so handleKey can return early. Scrolling
// up unpins followBottom; reaching the bottom re-pins it.
func (m *model) handleScrollKey(key string) bool {
	if m.inline {
		switch key {
		case "pgup", "pgdown", "shift+up", "shift+down":
			return true
		default:
			return false
		}
	}
	switch key {
	case "pgup":
		m.viewport.HalfPageUp()
	case "pgdown":
		m.viewport.HalfPageDown()
	case "shift+up":
		m.viewport.ScrollUp(1)
	case "shift+down":
		m.viewport.ScrollDown(1)
	default:
		return false
	}
	m.followBottom = m.viewport.AtBottom()
	return true
}

// renderScrollback paints the welcome banner plus every block with its role's
// prefix and color, wrapped to width. Wrapping runs on the plain text before
// styling so embedded ANSI codes never throw off the wrap math.
func (m *model) renderScrollback(width int) string {
	return joinScrollLines(m.renderScrollbackLines(width))
}

// renderScrollbackLines is renderScrollback with per-row copy metadata, used by
// the mouse selection to map screen cells back to source text.
func (m *model) renderScrollbackLines(width int) []scrollLine {
	lines := make([]scrollLine, 0, len(m.blocks)+4)
	if m.welcome != "" {
		for l := range strings.SplitSeq(strings.TrimRight(m.welcome, "\n"), "\n") {
			lines = append(lines, scrollLine{text: l})
		}
	}
	for i := range m.blocks {
		blk := &m.blocks[i]
		// Separate turns visually: a blank line before each user prompt except
		// the first block, giving the conversation a readable rhythm.
		if (blk.role == roleUser || blk.role == roleTeamLead) && i > 0 {
			lines = append(lines, scrollLine{})
		}
		if isCacheableTextRole(blk.role) {
			if blk.cachedLines != nil &&
				blk.cachedWidth == width &&
				blk.cachedTheme == m.th.Name &&
				blk.cachedText == blk.text {
				lines = append(lines, blk.cachedLines...)
				continue
			}
			rendered := m.renderBlockLines(*blk, width)
			blk.cachedWidth = width
			blk.cachedTheme = m.th.Name
			blk.cachedText = blk.text
			blk.cachedLines = rendered
			lines = append(lines, rendered...)
			continue
		}
		lines = append(lines, m.renderBlockLines(*blk, width)...)
	}
	return lines
}

func isCacheableTextRole(role scrollRole) bool {
	return role == roleUser || role == roleTeamLead || role == roleResponse || role == roleInfo || role == roleError
}

// roleStyle returns the prefix glyph plus the prefix and body styles for a role.
func (m *model) roleStyle(role scrollRole) (glyph string, prefix, body lipgloss.Style) {
	switch role {
	case roleUser:
		return "You › ", m.th.Accent, m.th.UserBody
	case roleTeamLead:
		return "Team Lead › ", m.th.Accent, m.th.UserBody
	case roleResponse:
		return "✦ ", m.th.Accent, m.th.Response
	case roleInfo:
		return "ℹ ", m.th.Secondary, m.th.Secondary
	case roleError:
		return "✕ ", m.th.Error, m.th.Error
	default:
		return "  ", m.th.Primary, m.th.Primary
	}
}

// renderBlock wraps a block's text and prefixes the first visual line with the
// role glyph; continuation lines are indented to align under it. Assistant
// responses are run through the lightweight markdown renderer; all other roles
// render as plain styled text.
func (m *model) renderBlock(blk scrollBlock, width int) []string {
	lines := m.renderBlockLines(blk, width)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	return out
}

// renderBlockLines is renderBlock with per-row copy metadata. The role glyph
// and the continuation indent under it are marked as synthetic columns so a
// mouse selection copies the message text, not the chrome.
func (m *model) renderBlockLines(blk scrollBlock, width int) []scrollLine {
	if blk.role == roleToolCard && blk.card != nil {
		return framedScrollLines(m.renderToolCard(blk.card, width))
	}
	if blk.role == roleTaskGroup && blk.taskGroup != nil {
		return framedScrollLines(m.renderTaskGroup(blk.taskGroup, width))
	}
	if blk.role == roleUser {
		if chip, isProceed, ok := formatPlanResponseChip(blk.text); ok {
			return m.renderPlanChipLines(chip, isProceed, width)
		}
	}

	glyph, prefix, body := m.roleStyle(blk.role)
	gw := lipgloss.Width(glyph)
	indent := strings.Repeat(" ", gw)

	out := make([]scrollLine, 0)
	switch blk.role {
	case roleResponse:
		lines := renderMarkdownLines(blk.text, max(width-gw, 1), m.th)
		for i, line := range lines {
			row := scrollLine{cont: line.cont, join: line.join, indent: line.indent, verbatim: line.verbatim}
			switch {
			case i == 0:
				row.text = prefix.Render(glyph) + line.text
				row.indent += gw
			case line.verbatim:
				// Drop the 2-space continuation indent for verbatim code lines.
				// This ensures mouse drag-selection copies code cleanly without prepended
				// spaces on wrapped continuation lines.
				row.text = line.text
			default:
				row.text = indent + line.text
				row.indent += gw
			}
			out = append(out, row)
		}
	default:
		for src := range strings.SplitSeq(blk.text, "\n") {
			wrapped := strings.Split(wrapText(src, max(width-gw, 1)), "\n")
			joins := wrapJoins(src, wrapped)
			for j, w := range wrapped {
				lead := indent
				if len(out) == 0 {
					lead = prefix.Render(glyph)
				}
				out = append(out, scrollLine{text: lead + body.Render(w), cont: j > 0, join: joins[j], indent: gw})
			}
		}
	}
	return out
}

// renderDiffLines colorizes unified-diff text: additions green, deletions red,
// hunk/file markers dim, context faint. width bounds wrapping; maxLines caps
// the output with a "… N more" footer (0 = no cap). Marker prefixes (@@/---/+++)
// are checked before the single +/- so they are not miscolored.
func (m *model) renderDiffLines(text string, width, maxLines int) []string {
	raw := strings.Split(strings.TrimRight(text, "\n"), "\n")
	out := make([]string, 0, len(raw))
	truncated := 0
	for i, ln := range raw {
		if maxLines > 0 && len(out) >= maxLines {
			truncated = len(raw) - i
			break
		}
		var style lipgloss.Style
		switch {
		case strings.HasPrefix(ln, "@@"), strings.HasPrefix(ln, "+++"), strings.HasPrefix(ln, "---"):
			style = m.th.DiffMeta
		case strings.HasPrefix(ln, "+"):
			style = m.th.DiffAdd
		case strings.HasPrefix(ln, "-"):
			style = m.th.DiffDel
		default:
			style = m.th.Dim
		}
		for _, wl := range wrapVerbatim(ln, width) {
			out = append(out, style.Render(wl))
		}
	}
	if truncated > 0 {
		out = append(out, m.th.Dim.Render(fmt.Sprintf("… %d more diff lines", truncated)))
	}
	return out
}

// maxInputRows caps the visible height of the input box; longer content scrolls
// inside it. Matches gemini-cli's 10-line input viewport.
const maxInputRows = 10

// wordWrapLineCount computes the number of soft-wrapped lines that a single line of
// text would occupy when word-wrapped to width.
func wordWrapLineCount(text string, width int) int {
	if width <= 0 {
		return 1
	}
	// Split into words, but keep whitespace/spaces
	var parts []string
	var current strings.Builder
	for _, r := range text {
		if r == ' ' {
			if current.Len() > 0 {
				parts = append(parts, current.String())
				current.Reset()
			}
			parts = append(parts, " ")
		} else {
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		parts = append(parts, current.String())
	}

	lines := 1
	currentLen := 0
	for _, part := range parts {
		partLen := runewidth.StringWidth(part)
		if part == " " {
			if currentLen+1 <= width {
				currentLen++
			} else {
				lines++
				currentLen = 0
			}
		} else {
			if currentLen == 0 {
				if partLen > width {
					lines += (partLen - 1) / width
					currentLen = partLen % width
				} else {
					currentLen = partLen
				}
			} else if currentLen+partLen <= width {
				currentLen += partLen
			} else {
				lines++
				if partLen > width {
					lines += (partLen - 1) / width
					currentLen = partLen % width
				} else {
					currentLen = partLen
				}
			}
		}
	}
	return lines
}

// inputHeight is the number of terminal rows the input band occupies in the
// outer layout (1–maxInputRows).
func (m *model) inputHeight() int {
	return inputBoxHeight(inputContentLines(m.input))
}

func (m *model) bodyHeight() int {
	// Baseline 6 covers header, a single input row, and the two-line footer.
	// Inline mode has no header row, so the live tail gets that row back.
	headerRows := 1
	if m.inline {
		headerRows = 0
	}
	chrome := 5 + headerRows + m.suggestionRows() + m.statusRowRows() + m.activityRows() + m.btwCardRows() + separatorRows + (m.inputHeight() - 1)
	h := m.height - chrome
	if h < 3 {
		return 3
	}
	return h
}

// activityRows is the height of the composer activity area between the status
// row and the input: the thinking box when visible (it owns the spinner),
// otherwise the standalone working line. They are mutually exclusive in View.
func (m *model) activityRows() int {
	if rows := m.thinkingBoxRows(); rows > 0 {
		return rows
	}
	return m.workingRows()
}

// separatorRows is the fixed height of the dim rule drawn between the agent area
// and the input box (always one row), accounted for in bodyHeight.
const separatorRows = 1

// renderInputSeparator draws a dim horizontal rule visually separating the agent
// area above from the input box below.
func (m *model) renderInputSeparator() string {
	width := max(m.width, 1)
	return m.th.Dim.Render(strings.Repeat("─", width))
}

// workingRows is the height of the working/thinking indicator line (1 while the
// agent is working, else 0) so the viewport shrinks to make room for it.
func (m *model) workingRows() int {
	if m.showWorkingIndicator() {
		return 1
	}
	return 0
}

// suggestionRows is the number of terminal lines the suggestion block occupies,
// including the optional "↑/↓ N more" lines, so the viewport can shrink to fit.
func (m *model) suggestionRows() int {
	_, count, showTop, showBottom := m.suggestionWindow()
	rows := count
	if showTop {
		rows++
	}
	if showBottom {
		rows++
	}
	return rows
}

func renderHeader(opts ui.Options, th theme.Theme, width int) string {
	title := opts.BannerTitle
	if title == "" {
		title = "Sagittarius"
	}
	line := title
	if opts.Version != "" {
		line += " " + opts.Version
	}
	return th.Title.Width(max(width, 1)).Render(line)
}

// statusWithMetrics augments the footer with live token usage and optional cost.
//
// Footer line 1 (Right): last-turn "↑{in} ↓{out}" + optional " ${cost}" when
// OpenRouter cost is known, + optional "  {n} tok/s" (wide terminals, active
// turn only) + optional "  {pct}% ctx" when a limit exists.
// Footer line 2 (Detail): current settings (screen, thinking, mouse) + the
// system-prompt preset label + "  Σ {in}/{out}"
// session total + optional " ${cost}" when the active provider has reported
// cost this session (ShowSessionCostInFooter). The detail line is always shown
// even when no context limit is available (e.g. Gemini).
//
// On narrow terminals (< 80 cols) the session-total, cost, and tok/s parts are
// dropped to keep the footer readable.
func (m *model) statusWithMetrics() ui.StatusBar {
	status := m.status
	mp, ok := m.app.(ui.MetricsProvider)
	if !ok {
		status.Detail = footerDetailWithSettings(status.Detail, m.footerSettings())
		return status
	}
	stats := mp.SessionMetrics()
	wide := m.width >= 80

	// ── Line 1: per-turn usage + optional context% ────────────────────────────
	var right string
	if stats.LastInputTokens > 0 || stats.LastOutputTokens > 0 {
		inStr := ui.CompactCount(stats.LastInputTokens)
		if wide {
			if cachePct := stats.LastCacheHitPercent(); cachePct >= 0 {
				inStr = fmt.Sprintf("%s (%d%% cached)", inStr, cachePct)
			}
		}
		right = fmt.Sprintf("↑%s ↓%s",
			inStr,
			ui.CompactCount(stats.LastOutputTokens))
		if wide && stats.LastCostKnown {
			right += "  " + ui.FormatCostUSD(stats.LastCostUSD)
		}
	}
	if wide {
		if speed := ui.FormatTokensPerSec(stats.TokensPerSec); speed != "" {
			if right != "" {
				right = right + "  ·  " + speed
			} else {
				right = speed
			}
		}
	}
	if pct := stats.ContextPercent(); pct >= 0 {
		ctxStr := fmt.Sprintf("%d%% ctx", pct)
		if right != "" {
			right = right + "  ·  " + ctxStr
		} else {
			right = ctxStr
		}
	}
	if status.Right != "" && right != "" {
		status.Right = status.Right + "  ·  " + right
	} else if right != "" {
		status.Right = right
	}

	// ── Line 2: system-prompt label + session totals ──────────────────────────
	if wide && (stats.InputTokens > 0 || stats.OutputTokens > 0) {
		sessionStr := fmt.Sprintf("Σ %s/%s",
			ui.CompactCount(stats.InputTokens),
			ui.CompactCount(stats.OutputTokens))
		if stats.ShowSessionCostInFooter() {
			sessionStr += "  " + ui.FormatCostUSD(stats.SessionCostUSD)
		}
		if status.Detail != "" {
			status.Detail = status.Detail + "  ·  " + sessionStr
		} else {
			status.Detail = sessionStr
		}
	}

	status.Detail = footerDetailWithSettings(status.Detail, m.footerSettings())
	return status
}

// footerDetailWithSettings prepends the current settings (layout, thinking,
// mouse) to the footer detail line. The key hints live in the status row above
// the composer, so the footer answers "what is set" and the row above answers
// "what do I press".
func footerDetailWithSettings(detail, settings string) string {
	if strings.TrimSpace(detail) == "" {
		return settings
	}
	return settings + "  ·  " + detail
}

const sudoPermissionTip = "Tip: run /sudo <user> to execute workspace tools as another user."

// isPermissionDeniedText reports whether errText indicates a POSIX permission
// failure (permission denied or EACCES) that per-workspace sudo elevation may fix.
func isPermissionDeniedText(errText string) bool {
	lower := strings.ToLower(errText)
	return strings.Contains(lower, "permission denied") || strings.Contains(lower, "eacces")
}

// isRemoteWorkspace reports whether the active TUI session targets a remote
// host rather than the local machine.
func (m *model) isRemoteWorkspace() bool {
	if strings.TrimSpace(m.opts.HostID) != "" {
		return true
	}
	if cs, ok := m.composerStatus(); ok && strings.TrimSpace(cs.RemoteHostID) != "" {
		return true
	}
	return false
}

// appendSudoPermissionTip appends a one-line /sudo recovery hint to errText
// when a permission failure occurs while workspace sudo elevation is inactive.
// Local Windows sessions do not support `sudo -u`, so the tip is suppressed
// unless the session targets a remote host.
func appendSudoPermissionTip(errText, runAsUser string, isRemote bool) string {
	return appendSudoPermissionTipForOS(runtime.GOOS, errText, runAsUser, isRemote)
}

func appendSudoPermissionTipForOS(goos, errText, runAsUser string, isRemote bool) string {
	if goos == "windows" && !isRemote {
		return errText
	}
	if strings.TrimSpace(runAsUser) != "" {
		return errText
	}
	if !isPermissionDeniedText(errText) || strings.Contains(errText, "/sudo ") {
		return errText
	}
	trimmed := strings.TrimRight(errText, "\n")
	if trimmed == "" {
		return errText
	}
	return trimmed + "\n" + sudoPermissionTip
}

func renderFooter(status ui.StatusBar, th theme.Theme, width int) string {
	// Fit the parts to the terminal width before styling. An over-wide footer
	// line soft-wraps and corrupts Bubble Tea's frame accounting, leaving ghost
	// footer/status rows; keep the right-aligned model+usage segment intact.
	badge := ""
	if runAs := strings.TrimSpace(status.RunAsUser); runAs != "" {
		badge = "sudo:" + runAs
	}
	rawLeft := status.Left
	if badge != "" {
		if rawLeft != "" {
			rawLeft = badge + " · " + rawLeft
		} else {
			rawLeft = badge
		}
	}

	left, right := fitLeftRight(rawLeft, status.Right, width)

	// Measure raw string widths before injecting ANSI so the gap is accurate.
	// fitLeftRight leaves a gap whenever a left side remains; with it dropped
	// the right side may fill the row, so the gap can be 0.
	gap := max(width-lipgloss.Width(left)-lipgloss.Width(right), 0)

	var leftRendered string
	switch {
	case badge != "" && left != "" && strings.HasPrefix(left, badge):
		leftRendered = th.Warning.Render(badge) + th.Secondary.Render(left[len(badge):])
	case badge != "" && left != "":
		leftRendered = th.Warning.Render(left)
	default:
		leftRendered = th.Secondary.Render(left)
	}
	var rightRendered string
	if len(th.TitleGradient) > 0 && right != "" {
		rightRendered = th.GradientText(right, th.Secondary, th.TitleGradient)
	} else {
		rightRendered = th.Secondary.Render(right)
	}

	line := leftRendered + strings.Repeat(" ", gap) + rightRendered

	if status.Detail == "" {
		return line
	}

	detailText := truncateAtSeparator(status.Detail, width)
	var detail string
	if len(th.TitleGradient) > 0 {
		detail = th.GradientText(detailText, th.Secondary, th.TitleGradient)
	} else {
		detail = th.Secondary.Render(detailText)
	}
	return line + "\n" + detail
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
