package bubbletea

import (
	"reflect"
	"strings"
	"unsafe"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// inputContentLines counts how many display rows the current input value occupies
// when soft-wrapped at the textarea's active text width.
func inputContentLines(input textarea.Model) int {
	// Bubbles textarea adds a trailing space to every line during its word-wrap
	// pass (to make cursor navigation consistent at line ends), so its effective
	// text width before wrapping is actually Width() - 1.
	w := input.Width() - 1
	if w <= 0 {
		return 1
	}
	lines := 0
	for hard := range strings.SplitSeq(input.Value(), "\n") {
		lines += wordWrapLineCount(hard, w)
	}
	if lines < 1 {
		return 1
	}
	return lines
}

// inputBoxHeight returns the textarea viewport height for the given number of
// wrapped content lines. The box grows one row per content line, clamped to
// maxInputRows; beyond the cap the textarea scrolls internally. A single,
// per-line prompt is rendered via SetPromptFunc (continuation rows are blank),
// so no extra "+1" buffer row is needed to avoid a duplicate prompt prefix.
func inputBoxHeight(contentLines int) int {
	if contentLines <= 1 {
		return 1
	}
	if contentLines > maxInputRows {
		return maxInputRows
	}
	return contentLines
}

// syncInputLayout sizes the textarea to the terminal width and the computed box
// height, then resets internal scroll when the full prompt fits without needing
// a clipped viewport. The width matches the separator and footer so the input
// background reaches both edges of the terminal.
func (m *model) syncInputLayout() {
	w := max(m.width, 1)
	m.input.SetWidth(w)

	contentLines := inputContentLines(m.input)
	h := inputBoxHeight(contentLines)
	m.input.SetHeight(h)

	// While the whole prompt fits in the box, keep the widget's internal
	// viewport pinned to the top so wrapped line 1 stays visible. Once the
	// content exceeds the cap we allow the widget's own scroll behaviour to
	// follow the cursor.
	if contentLines <= maxInputRows {
		inputScrollToTop(&m.input)
	}
}

// inputScrollToTop resets the textarea's internal viewport to the first row.
// The bubbles textarea does not expose its viewport; repositionView runs during
// Update with a stale height and can leave YOffset > 0, hiding earlier lines.
func inputScrollToTop(input *textarea.Model) {
	rv := reflect.ValueOf(input).Elem()
	field := rv.FieldByName("viewport")
	if !field.IsValid() || field.IsNil() {
		return
	}
	// viewport is an unexported field; NewAt is required to reach it.
	field = reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	vp, ok := reflect.TypeAssert[*viewport.Model](field)
	if !ok || vp == nil {
		return
	}
	vp.GotoTop()
}

// renderInput draws the composer at the full terminal width. A typed row is
// padded inside the input background. The empty placeholder row is not: the
// textarea viewport then fills the rest of the line with plain spaces, so the
// background stops at the placeholder until the first character. Those plain
// spaces are replaced here with the input background (a color on themed
// terminals, reverse video on greyscale).
func (m *model) renderInput() string {
	view := m.input.View()
	if view == "" {
		return view
	}
	target := max(m.width, 1)
	fill := m.input.FocusedStyle.Base
	// A trailing newline ends the widget; it is not an extra blank row.
	trailingNL := strings.HasSuffix(view, "\n")
	body := strings.TrimSuffix(view, "\n")
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		lines[i] = padInputLine(line, target, fill)
	}
	out := strings.Join(lines, "\n")
	if trailingNL {
		out += "\n"
	}
	return out
}

// padInputLine extends line to target cells with fill. The textarea viewport
// pads a short row to its width, and that pad may be plain spaces or spaces
// wrapped in an empty style, depending on the color profile. Either way the
// background stops at the last non-space cell, so the tail is rebuilt here.
// The cut point is visibleInputWidth rather than a plain trailing-space trim:
// at the end of the text the virtual cursor is a reverse-video space, and
// trimming it made the cursor vanish as soon as the user typed.
func padInputLine(line string, target int, fill lipgloss.Style) string {
	cut := ansi.Truncate(line, visibleInputWidth(line), "")
	pad := target - lipgloss.Width(cut)
	if pad <= 0 {
		return cut
	}
	return cut + fill.Render(strings.Repeat(" ", pad))
}

// SGR parameters that switch reverse video and introduce extended colors.
const (
	sgrReset        = 0
	sgrReverse      = 7
	sgrNoReverse    = 27
	sgrFgExtended   = 38
	sgrBgExtended   = 48
	sgrUlExtended   = 58
	sgrColorIndexed = 5
	sgrColorRGB     = 2
)

// visibleInputWidth returns the cell width of line up to and including its
// last visible cell: any non-space cell, or a space drawn in reverse video
// (the textarea's cursor block). Plain trailing spaces are not visible.
func visibleInputWidth(line string) int {
	p := ansi.NewParser()
	var state byte
	reverse := false
	col, keep := 0, 0
	for len(line) > 0 {
		seq, width, n, newState := ansi.DecodeSequence(line, state, p)
		state = newState
		switch {
		case width > 0:
			col += width
			if reverse || strings.TrimSpace(seq) != "" {
				keep = col
			}
		case ansi.HasCsiPrefix(seq) && ansi.Cmd(p.Command()).Final() == 'm':
			reverse = applySGRReverse(reverse, p.Params())
		}
		line = line[n:]
	}
	return keep
}

// applySGRReverse returns the reverse-video state after one SGR sequence.
// Extended color arguments are skipped so a palette index such as the 7 in
// 38;5;7 is not mistaken for the reverse attribute.
func applySGRReverse(reverse bool, params ansi.Params) bool {
	if len(params) == 0 {
		return false
	}
	for i := 0; i < len(params); i++ {
		switch v := params[i].Param(sgrReset); v {
		case sgrReset, sgrNoReverse:
			reverse = false
		case sgrReverse:
			reverse = true
		case sgrFgExtended, sgrBgExtended, sgrUlExtended:
			if params[i].HasMore() {
				for i+1 < len(params) && params[i].HasMore() {
					i++
				}
				continue
			}
			if i+1 >= len(params) {
				continue
			}
			switch params[i+1].Param(sgrReset) {
			case sgrColorIndexed:
				i += 2
			case sgrColorRGB:
				i += 4
			}
		}
	}
	return reverse
}

// visibleInputPrefix returns the first word of s, used by tests to assert the
// top of a wrapped prompt stayed on screen.
func visibleInputPrefix(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[:i]
	}
	return s
}
