package bubbletea

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/lipgloss"

	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

// thinkingBoxInnerRows is the fixed number of reasoning lines shown in the box.
// The newest lines stay visible while older ones scroll out of view, keeping the
// box a small, stable height so it does not dominate the terminal.
const thinkingBoxInnerRows = 5

// thinkingBoxVisible reports whether the reasoning box should render: the user
// (or the resolved per-model/global setting) enabled it AND the model has
// actually streamed reasoning text. The box only appears once real "thinking"
// tokens arrive, so a turn that is merely waiting on context prep / the network
// / a provider that sends no reasoning shows the "Working…" line instead, never
// a "Thinking" box. Suppressed during tool confirmation so the confirm band
// stands alone.
func (m *model) thinkingBoxVisible() bool {
	if m.confirmReply != nil || !m.effectiveShowThinking() {
		return false
	}
	return strings.TrimSpace(m.thinking) != ""
}

// thinkingBoxRows is the rendered height of the reasoning box (the inner rows
// plus the top and bottom border) so the scrollback viewport shrinks to make
// room; 0 when hidden.
func (m *model) thinkingBoxRows() int {
	if !m.thinkingBoxVisible() {
		return 0
	}
	return thinkingBoxInnerRows + 2
}

// renderThinkingBox draws the reasoning box, or "" when hidden. The box is only
// visible once reasoning text has streamed (see thinkingBoxVisible), so it always
// has real content to show.
func (m *model) renderThinkingBox() string {
	if !m.thinkingBoxVisible() {
		return ""
	}
	return renderThinkingBox(m.spin, m.thinking, m.th, m.wrapWidth())
}

// renderThinkingBox draws a rounded box whose top edge carries the working
// spinner and a "Thinking" label, wrapping the last few lines of the streamed
// reasoning. The spinner in the border doubles as the activity indicator, so the
// separate working line is suppressed while the box is shown.
// maxThinkingTailBytes bounds how much of a long reasoning trace is sanitized
// and wrapped for the 5-row thinking box on every spinner tick.
const maxThinkingTailBytes = 4096

// tailThinkingWindow returns the tail of s capped to maxThinkingTailBytes on a
// UTF-8 rune (and preferably newline) boundary.
func tailThinkingWindow(s string) string {
	if len(s) <= maxThinkingTailBytes {
		return s
	}
	cut := len(s) - maxThinkingTailBytes
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	if nl := strings.IndexByte(s[cut:], '\n'); nl >= 0 && nl < 256 {
		cut += nl + 1
	}
	return s[cut:]
}

func renderThinkingBox(s spinner.Model, thinking string, th theme.Theme, width int) string {
	if width < 8 {
		width = 8
	}
	thinking = sanitizeDisplayText(tailThinkingWindow(thinking))

	inner := width - 4 // "│ " + content + " │"
	if inner < 1 {
		inner = 1
	}

	border := lipgloss.NewStyle().Foreground(th.BorderColor)
	lines := tailLines(wrapText(strings.TrimRight(thinking, "\n"), inner), thinkingBoxInnerRows)
	for len(lines) < thinkingBoxInnerRows {
		lines = append(lines, "")
	}

	var b strings.Builder
	b.WriteString(thinkingBoxTop(s, th, border, width))
	b.WriteString("\n")
	for _, line := range lines {
		content := padOrTruncate(th.Secondary.Render(line), inner)
		b.WriteString(border.Render("│") + " " + content + " " + border.Render("│"))
		b.WriteString("\n")
	}
	b.WriteString(border.Render("╰" + strings.Repeat("─", width-2) + "╯"))
	return b.String()
}

// thinkingBoxTop builds the top border row with the spinner and label embedded:
// "╭─ ⠋ Thinking ─────╮", padded with dashes to width.
func thinkingBoxTop(s spinner.Model, th theme.Theme, border lipgloss.Style, width int) string {
	label := s.View() + " " + th.Dim.Render("Thinking")
	// Visible columns consumed: "╭─ " (3) + label + " " (1) + "╮" (1).
	fill := width - 5 - lipgloss.Width(label)
	if fill < 0 {
		fill = 0
	}
	return border.Render("╭─") + " " + label + " " + border.Render(strings.Repeat("─", fill)+"╮")
}

// tailLines returns the last n lines of text (split on "\n"), preserving order.
func tailLines(text string, n int) []string {
	lines := strings.Split(text, "\n")
	if len(lines) <= n {
		return lines
	}
	return lines[len(lines)-n:]
}
