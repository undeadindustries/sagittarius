package settingsdialog

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/ui/overlay"
	"github.com/undeadindustries/sagittarius/internal/ui/scopedialog"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

// Model is the /settings curated browser overlay.
type Model struct {
	deps Deps
	ctx  context.Context
	th   theme.Theme

	width  int
	height int

	entries  []SettingEntry
	cursor   int
	scopeSel scopedialog.ScopeSelector

	editing  bool
	editKey  string
	editKind SettingKind
	choices  []string
	input    textinput.Model

	// secretStatus holds SecretStatus results keyed by setting key. Secret rows
	// render from this rather than from Value, which stays empty for them.
	secretStatus map[string]string

	info   string
	errMsg string
	saving bool
	done   bool
	status string
}

// settingWriteMsg carries the result of an off-thread SetValue or ClearValue.
type settingWriteMsg struct {
	key    string
	value  string
	scope  config.SettingScope
	secret bool
	clear  bool
	err    error
}

// statusChecking is shown on a secret row until its probe returns.
const statusChecking = "checking…"

// secretStatusMsg carries the result of an off-thread SecretStatus sweep.
type secretStatusMsg struct {
	statuses map[string]string
	err      error
}

// filterEntriesForSurface returns entries visible on target and drops any
// KindHeader whose section ends up with no visible child rows. Leading
// non-header rows before the first header are preserved if visible.
func filterEntriesForSurface(entries []SettingEntry, target config.SettingSurface) []SettingEntry {
	out := make([]SettingEntry, 0, len(entries))
	var pendingHeader *SettingEntry
	for i := range entries {
		e := entries[i]
		if e.IsHeader() {
			hdr := e
			pendingHeader = &hdr
			continue
		}
		if !e.Surface.VisibleOn(target) {
			continue
		}
		if pendingHeader != nil {
			out = append(out, *pendingHeader)
			pendingHeader = nil
		}
		out = append(out, e)
	}
	return out
}

// New constructs the settings browser with an initial scope. The returned
// command probes secret rows off the Update goroutine; it is nil when the
// curated list has none.
func New(ctx context.Context, deps Deps) (Model, tea.Cmd) {
	m := Model{
		deps:     deps,
		ctx:      ctx,
		th:       theme.Default(),
		scopeSel: scopedialog.NewScopeSelectorFor(config.ScopeGlobal, deps.ProjectAvailable()),
	}
	m.entries = filterEntriesForSurface(deps.ListSettings(m.scopeSel.EffectiveScope()), config.SurfaceTUI)
	m.clampCursor()
	return m, m.loadSecretStatuses()
}

// loadSecretStatuses probes every secret row in the background. Reading the OS
// keychain can block for seconds on a locked or absent keyring, so this must
// never run inline in Update.
func (m Model) loadSecretStatuses() tea.Cmd {
	var keys []string
	for _, e := range m.entries {
		if e.Kind == KindSecret {
			keys = append(keys, e.Key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	ctx, deps := m.ctx, m.deps
	return func() tea.Msg {
		out := make(map[string]string, len(keys))
		var firstErr error
		for _, key := range keys {
			status, err := deps.SecretStatus(ctx, key)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			out[key] = status
		}
		return secretStatusMsg{statuses: out, err: firstErr}
	}
}

// applySecretStatuses copies probe results onto the matching rows.
func (m *Model) applySecretStatuses(msg secretStatusMsg) {
	m.secretStatus = msg.statuses
	if msg.err != nil {
		m.errMsg = msg.err.Error()
	}
	for i := range m.entries {
		if m.entries[i].Kind == KindSecret {
			m.entries[i].StatusText = msg.statuses[m.entries[i].Key]
		}
	}
}

// restoreSecretStatuses reapplies the last probe results after ListSettings
// rebuilds the rows, so a save elsewhere does not blank a secret row.
func (m *Model) restoreSecretStatuses() {
	for i := range m.entries {
		if m.entries[i].Kind == KindSecret {
			m.entries[i].StatusText = m.secretStatus[m.entries[i].Key]
		}
	}
}

// Done reports whether the overlay should be removed.
func (m Model) Done() bool { return m.done }

// Status returns a one-line message to surface after close.
func (m Model) Status() string { return m.status }

// SetSize informs the dialog of the terminal dimensions.
func (m Model) SetSize(w, h int) Model { m.width = w; m.height = h; return m }

// SetTheme applies the resolved color theme.
func (m Model) SetTheme(th theme.Theme) Model {
	m.th = th
	overlay.StyleTextInput(&m.input, th)
	return m
}

// Update advances the dialog for one message.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	if status, ok := msg.(secretStatusMsg); ok {
		m.applySecretStatuses(status)
		return m, nil
	}
	if w, ok := msg.(settingWriteMsg); ok {
		m.saving = false
		if w.err != nil {
			m.errMsg = w.err.Error()
			m.info = ""
			return m, nil
		}
		if w.clear {
			if w.secret {
				m.info = fmt.Sprintf("Removed %s from secure storage.", w.key)
			} else {
				m.info = fmt.Sprintf("Cleared %s from %s settings.", w.key, w.scope)
			}
		} else {
			if w.secret {
				// Never render the secret, and never claim a scope: credentials live in
				// one store shared by both scopes.
				m.info = fmt.Sprintf("Saved %s to secure storage.", w.key)
			} else {
				m.info = fmt.Sprintf("Saved %s = %s (%s).", w.key, w.value, w.scope)
			}
		}
		m.errMsg = ""
		m.entries = filterEntriesForSurface(m.deps.ListSettings(m.scopeSel.EffectiveScope()), config.SurfaceTUI)
		m.clampCursor()
		m.restoreSecretStatuses()
		return m, m.reprobeIfSecret(w.secret)
	}
	if _, ok := msg.(scopedialog.ScopeChangedMsg); ok {
		m.entries = filterEntriesForSurface(m.deps.ListSettings(m.scopeSel.EffectiveScope()), config.SurfaceTUI)
		m.clampCursor()
		m.restoreSecretStatuses()
		return m, nil
	}
	if m.editing {
		return m.updateEdit(msg)
	}
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	if sel, cmd, taken := m.scopeSel.HandleKey(key); taken {
		m.scopeSel = sel
		m.info = ""
		return m, cmd
	}
	switch key.String() {
	case "esc", "q":
		m.done = true
		return m, nil
	case "up", "k":
		m.moveCursor(-1)
		return m, nil
	case "down", "j":
		m.moveCursor(1)
		return m, nil
	case "enter", " ":
		return m.activateCurrent(key.String())
	case "ctrl+l":
		return m.clearCurrent()
	}
	return m, nil
}

func (m *Model) clampCursor() {
	if len(m.entries) == 0 {
		m.cursor = 0
		return
	}
	if m.cursor < 0 {
		m.cursor = 0
	} else if m.cursor >= len(m.entries) {
		m.cursor = len(m.entries) - 1
	}
	if m.entries[m.cursor].IsHeader() {
		m.moveCursor(1)
	}
}

func (m *Model) moveCursor(delta int) {
	n := len(m.entries)
	if n == 0 {
		return
	}
	for range n {
		m.cursor = (m.cursor + delta + n) % n
		if !m.entries[m.cursor].IsHeader() {
			break
		}
	}
}

func (e SettingEntry) IsHeader() bool { return e.Kind == KindHeader }

func (m Model) currentEntry() (SettingEntry, bool) {
	if m.cursor < 0 || m.cursor >= len(m.entries) {
		return SettingEntry{}, false
	}
	e := m.entries[m.cursor]
	if e.IsHeader() || e.ReadOnly {
		return SettingEntry{}, false
	}
	return e, true
}

func (m Model) activateCurrent(keyStr string) (Model, tea.Cmd) {
	e, ok := m.currentEntry()
	if !ok {
		return m, nil
	}
	switch e.Kind {
	case KindBool:
		newVal := "true"
		if e.EffectiveValue() == "true" {
			newVal = "false"
		}
		return m.saveValue(e.Key, newVal)
	case KindEnum:
		if keyStr == "enter" {
			next := nextChoice(e.EffectiveValue(), e.Choices)
			return m.saveValue(e.Key, next)
		}
	case KindInt, KindString, KindSecret:
		if keyStr == "enter" {
			return m.startEdit(e)
		}
	}
	return m, nil
}

func nextChoice(current string, choices []string) string {
	for i, c := range choices {
		if c == current {
			return choices[(i+1)%len(choices)]
		}
	}
	if len(choices) > 0 {
		return choices[0]
	}
	return current
}

func (m Model) startEdit(e SettingEntry) (Model, tea.Cmd) {
	ti := textinput.New()
	overlay.StyleTextInput(&ti, m.th)
	// A secret is write-only: Value is empty for it anyway, and masking keeps
	// the key off screen and out of any terminal scrollback capture.
	if e.Kind == KindSecret {
		ti.EchoMode = textinput.EchoPassword
	} else {
		ti.SetValue(e.Value)
	}
	ti.Focus()
	m.editing = true
	m.editKey = e.Key
	m.editKind = e.Kind
	m.choices = e.Choices
	m.input = ti
	m.errMsg = ""
	return m, textinput.Blink
}

func (m Model) updateEdit(msg tea.Msg) (Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if ok {
		switch key.String() {
		case "esc":
			m.editing = false
			return m, nil
		case "enter":
			return m.commitEdit()
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m Model) commitEdit() (Model, tea.Cmd) {
	v := strings.TrimSpace(m.input.Value())
	if m.editKind == KindInt {
		if _, err := strconv.Atoi(v); err != nil {
			m.errMsg = fmt.Sprintf("must be an integer, got %q", v)
			return m, nil
		}
	}
	// An empty secret is a removal, and a removal has its own key: saving ""
	// here would otherwise read as "I cleared it" while leaving the key stored.
	if m.editKind == KindSecret && v == "" {
		m.errMsg = "value is empty — press Ctrl+L to remove the stored key"
		return m, nil
	}
	m.editing = false
	return m.saveValue(m.editKey, v)
}

func (m Model) saveValue(key, value string) (Model, tea.Cmd) {
	if m.saving {
		return m, nil
	}
	scope := m.scopeSel.EffectiveScope()
	secret := m.kindOf(key) == KindSecret
	m.saving = true
	m.info = "Saving…"
	m.errMsg = ""
	ctx, deps := m.ctx, m.deps
	return m, func() tea.Msg {
		err := deps.SetValue(ctx, scope, key, value)
		return settingWriteMsg{key: key, value: value, scope: scope, secret: secret, err: err}
	}
}

func (m Model) clearCurrent() (Model, tea.Cmd) {
	if m.saving {
		return m, nil
	}
	e, ok := m.currentEntry()
	if !ok {
		return m, nil
	}
	scope := m.scopeSel.EffectiveScope()
	secret := e.Kind == KindSecret
	m.saving = true
	m.info = "Clearing…"
	m.errMsg = ""
	ctx, deps, key := m.ctx, m.deps, e.Key
	return m, func() tea.Msg {
		err := deps.ClearValue(ctx, scope, key)
		return settingWriteMsg{key: key, scope: scope, secret: secret, clear: true, err: err}
	}
}

// reprobeIfSecret re-reads secret rows after a write so the row stops showing
// the pre-write state. The stale text stays visible until the probe returns.
func (m Model) reprobeIfSecret(secret bool) tea.Cmd {
	if !secret {
		return nil
	}
	return m.loadSecretStatuses()
}

func (m Model) kindOf(key string) SettingKind {
	for _, e := range m.entries {
		if e.Key == key {
			return e.Kind
		}
	}
	return KindHeader
}
