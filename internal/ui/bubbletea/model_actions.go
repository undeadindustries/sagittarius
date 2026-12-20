package bubbletea

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/clipboard"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// clipboardResultMsg carries the outcome of an async clipboard copy started by
// copyToClipboard, so the blocking copy runs off the UI goroutine. err is the
// local clipboard result; osc52 reports that an OSC 52 sequence was written to
// the terminal (remote session or local failure), with oscErr its write error.
// silent copies (mouse selection) report in the status row, not scrollback.
type clipboardResultMsg struct {
	text   string
	err    error
	osc52  bool
	oscErr error
	silent bool
}

// copyToClipboard returns a command that copies text to the local clipboard off
// the UI goroutine. internal/clipboard shells out to xclip/wl-copy/pbcopy/clip, which can block,
// so the copy runs inside the command and reports back via clipboardResultMsg
// rather than blocking Update.
func (m *model) copyToClipboard(text string) tea.Cmd {
	return m.copyToClipboardMode(text, false)
}

// copyToClipboardMode is copyToClipboard with a silent flag for copies the user
// did not type a command for (mouse selection), which report in the status row.
func (m *model) copyToClipboardMode(text string, silent bool) tea.Cmd {
	sink := copySink{local: m.localCopy, out: m.osc52Out, getenv: m.getenv}
	return func() tea.Msg {
		return sink.copy(text, silent)
	}
}

// copySink holds the clipboard destinations, captured on the UI goroutine so
// the copy command reads no model state.
type copySink struct {
	local  func(string) error
	out    io.Writer
	getenv func(string) string
}

// copy writes text to the local clipboard and, when the session is
// remote or the local copy failed, to the terminal via OSC 52. Over SSH a local
// xclip/wl-copy either fails or fills the server's clipboard, so OSC 52 is the
// path to the user's machine. The sequence is written straight to the terminal:
// tea.Printf is dropped while the alternate screen is active. A single write
// call keeps the sequence from interleaving with a renderer frame.
func (s copySink) copy(text string, silent bool) clipboardResultMsg {
	res := clipboardResultMsg{text: text, silent: silent, err: s.local(text)}
	if clipboard.IsRemoteSession(s.getenv) || res.err != nil {
		res.osc52 = true
		res.oscErr = clipboard.WriteOSC52(s.out, text, s.getenv)
	}
	return res
}

// handleClipboardResult reports the outcome of an async clipboard copy.
func (m *model) handleClipboardResult(msg clipboardResultMsg) tea.Cmd {
	var role scrollRole
	var text string
	remote := clipboard.IsRemoteSession(m.getenv)
	if msg.osc52 && msg.oscErr == nil && remote {
		m.noteSSHCopyTip(msg)
	}
	switch {
	case msg.osc52 && msg.oscErr == nil && remote:
		role, text = roleInfo, m.osc52CopyText()
	case msg.osc52 && msg.oscErr == nil:
		// The terminal gives no acknowledgement, so this cannot claim success.
		role, text = roleInfo, "Sent to the terminal clipboard (OSC 52). If nothing was copied, enable clipboard access (OSC 52) in your terminal."
	case msg.err == nil:
		role, text = roleInfo, "Copied to the clipboard."
	case msg.oscErr != nil:
		role, text = roleError, "Clipboard copy failed: "+errors.Join(msg.err, msg.oscErr).Error()
	default:
		role, text = roleError, "Clipboard copy failed: "+msg.err.Error()
	}
	if msg.silent {
		if role == roleError {
			m.copyHint = text
		} else {
			n := utf8.RuneCountInString(msg.text)
			m.copyHint = fmt.Sprintf("Copied selection (%d chars)", n)
			if msg.osc52 && remote {
				m.copyHint = m.osc52SilentHint(n)
			}
		}
		return nil
	}
	m.addBlock(role, text)
	return nil
}

// effectiveShowThinking reports whether the thinking box should be visible: the
// live session toggle once the user has pressed Ctrl+T, otherwise the resolved
// per-provider/model/global setting from the composer status.
func (m *model) effectiveShowThinking() bool {
	if m.thinkingToggled {
		return m.showThinking
	}
	if cs, ok := m.composerStatus(); ok {
		return cs.ShowThinking
	}
	return m.showThinking
}

// thinkingSavedMsg reports the result of persisting the thinking-box toggle off
// the Update goroutine (fire-and-forget; only errors are surfaced).
type thinkingSavedMsg struct{ err error }

// requestDebugKey is the mid-turn (and idle) shortcut that writes the last
// provider request to a JSON file. Distinct from ctrl+d (PTY EOF).
const requestDebugKey = "ctrl+shift+d"

// requestDebugExportedMsg carries the path (or error) from an async
// RequestDebugExporter call so the disk write never blocks Update.
type requestDebugExportedMsg struct {
	path string
	err  error
}

// themeCycledMsg carries the new theme name (and any save error) back from the
// async ThemeController call so it is applied on the Update goroutine.
type themeCycledMsg struct {
	name string
	err  error
}

// toggleThinking flips the thinking-box visibility instantly (in-memory) and
// persists the global setting off the Update goroutine via a tea.Cmd so the disk
// write never blocks input. The visual change is applied here; only the save is
// async.
func (m *model) toggleThinking() (tea.Model, tea.Cmd) {
	newVal := !m.effectiveShowThinking()
	m.showThinking = newVal
	m.thinkingToggled = true
	state := "hidden"
	if newVal {
		state = "shown"
	}
	m.addBlock(roleInfo, "Thinking box "+state+" (Ctrl+T).")
	m.syncViewportContent()
	tc, ok := m.app.(ui.ThinkingController)
	if !ok {
		return m, nil
	}
	return m, func() tea.Msg { return thinkingSavedMsg{err: tc.SetShowThinking(newVal)} }
}

// exportRequestDebug writes the last provider request off the Update goroutine
// via a tea.Cmd (same artifact as /chat debug). Never cancels the in-flight turn.
func (m *model) exportRequestDebug() (tea.Model, tea.Cmd) {
	ex, ok := m.app.(ui.RequestDebugExporter)
	if !ok {
		m.addBlock(roleInfo, "Request debug export is unavailable in this session.")
		return m, nil
	}
	return m, func() tea.Msg {
		path, err := ex.ExportRequestDebug()
		return requestDebugExportedMsg{path: path, err: err}
	}
}

func (m *model) tryModelCycle(step int) (tea.Model, tea.Cmd) {
	if warner, ok := m.app.(interface{ ModelSwitchWarning() string }); ok {
		if warn := warner.ModelSwitchWarning(); warn != "" {
			m.pendingModelCycle = step
			m.addBlock(roleInfo, warn+" Press Enter/y (or repeat shortcut) to switch, Esc/n to cancel.")
			return m, nil
		}
	}
	return m.executeModelCycle(step)
}

func (m *model) executeModelCycle(step int) (tea.Model, tea.Cmd) {
	if step < 0 {
		if cycler, ok := m.app.(interface {
			CycleModelReverse(context.Context) (<-chan ui.StreamEvent, error)
		}); ok {
			events, err := cycler.CycleModelReverse(m.streamContext())
			return m.startAppStream(events, err, "model")
		}
		return m, nil
	}
	if cycler, ok := m.app.(interface {
		CycleModel(context.Context) (<-chan ui.StreamEvent, error)
	}); ok {
		events, err := cycler.CycleModel(m.streamContext())
		return m.startAppStream(events, err, "model")
	}
	return m, nil
}

// startModeSwitch switches directly to the named interaction mode via the app's
// SetModeByName capability (backs Alt+1..4), mirroring the Ctrl+Shift+M cycle.
func (m *model) startModeSwitch(name string) (tea.Model, tea.Cmd) {
	setter, ok := m.app.(interface {
		SetModeByName(context.Context, string) (<-chan ui.StreamEvent, error)
	})
	if !ok {
		return m, nil
	}
	events, err := setter.SetModeByName(m.streamContext(), name)
	return m.startAppStream(events, err, "mode")
}

// cycleTheme toggles the color theme via the app's ThemeController capability
// (Alt+T). The compute+persist call runs off the Update goroutine in a tea.Cmd
// (it touches disk); the new theme is applied live when the themeCycledMsg lands.
// It is a no-op when the app does not implement the capability (e.g. in tests).
func (m *model) cycleTheme() (tea.Model, tea.Cmd) {
	tc, ok := m.app.(ui.ThemeController)
	if !ok {
		return m, nil
	}
	return m, func() tea.Msg {
		name, err := tc.CycleTheme()
		return themeCycledMsg{name: name, err: err}
	}
}

// Session-only shortcut keys. Bubble Tea v1 cannot tell Ctrl+Shift+letter
// from Ctrl+letter, so Alt is the real binding and ctrl+shift+t is only an
// alias for a future key decoder; the Mac forms are what Option+letter types
// when Option is not set to Meta.
const (
	reasoningKeyAlt       = "alt+r"
	reasoningKeyMac       = "®"
	reasoningKeyCtrlShift = "ctrl+shift+t"
	yoloKeyAlt            = "alt+y"
	yoloKeyMac            = "¥"
)

// reasoningCycledMsg carries the transcript line for one Alt+R press back
// from the async ReasoningController call.
type reasoningCycledMsg struct {
	desc string
	err  error
}

// yoloToggledMsg carries the new approval mode back from the async
// ApprovalController call (it rebuilds the tool scheduler).
type yoloToggledMsg struct {
	mode string
	yolo bool
	err  error
}

// cycleReasoningEffort steps the session reasoning effort (Alt+R). The call
// runs in a tea.Cmd so resolving model capabilities never stalls input. It is
// a no-op when the app does not implement the capability.
func (m *model) cycleReasoningEffort() (tea.Model, tea.Cmd) {
	rc, ok := m.app.(ui.ReasoningController)
	if !ok {
		return m, nil
	}
	return m, func() tea.Msg {
		_, desc, err := rc.CycleReasoningEffort()
		return reasoningCycledMsg{desc: desc, err: err}
	}
}

// toggleYolo flips session yolo approval (Alt+Y) in a tea.Cmd because the app
// rebuilds the tool scheduler under its registry lock. No-op without the
// capability.
func (m *model) toggleYolo() (tea.Model, tea.Cmd) {
	ac, ok := m.app.(ui.ApprovalController)
	if !ok {
		return m, nil
	}
	return m, func() tea.Msg {
		mode, yolo, err := ac.ToggleYolo()
		return yoloToggledMsg{mode: mode, yolo: yolo, err: err}
	}
}

// yoloToggleText is the transcript line after Alt+Y. Turning yolo on says
// plainly that tool calls now run without asking.
func yoloToggleText(mode string, yolo bool) string {
	if yolo {
		return "Yolo on for this session (Alt+Y): tool calls run without asking."
	}
	return "Yolo off (Alt+Y): tool approval back to " + mode + "."
}

// setMouse turns mouse-wheel reporting on or off at runtime and returns the tea
// command that applies it. When on, the wheel scrolls the conversation and a
// left-drag selects and copies in-app; when off, the terminal's native
// selection works and scrollback uses the keyboard (PgUp/PgDn/Shift+arrows).
func (m *model) setMouse(on bool) tea.Cmd {
	if m.inline {
		m.addBlock(roleInfo, inlineMouseHint)
		return nil
	}
	m.mouseEnabled = on
	m.mouseWanted = on
	m.clearSelection()
	if on {
		m.addBlock(roleInfo, "Mouse on (Alt+M): wheel scrolls, drag selects and copies.")
		m.syncViewportContent()
		return tea.EnableMouseCellMotion
	}
	m.addBlock(roleInfo, "Mouse off (Alt+M): terminal text selection, keyboard scrolling.")
	m.syncViewportContent()
	return tea.DisableMouse
}

// applyMouseMode resolves a /mouse argument ("on"|"off"|"toggle") to the matching
// setMouse command. An empty or unknown value toggles.
func (m *model) applyMouseMode(mode string) tea.Cmd {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "on":
		return m.setMouse(true)
	case "off":
		return m.setMouse(false)
	default:
		return m.setMouse(!m.mouseEnabled)
	}
}
