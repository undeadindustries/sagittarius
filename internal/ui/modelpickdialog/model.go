package modelpickdialog

import (
	"context"
	"fmt"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/ui/scopedialog"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

// Model is the global model picker overlay driven by the parent Bubble Tea model.
// It lists all activated (Provider/Model) pairs and selects the current one;
// when Done reports true the parent removes the overlay.
type Model struct {
	deps Deps
	ctx  context.Context
	th   theme.Theme

	width  int
	height int

	entries        []ModelEntry
	curProvider    string
	curModel       string
	orchConfigured bool
	orchActive     bool
	orchSummary    string

	cursor   int
	scopeSel scopedialog.ScopeSelector
	done     bool
	status   string

	spin             spinner.Model
	applying         bool
	confirmingSwitch bool

	errMsg string
	info   string
}

// applyResultMsg carries the outcome of an off-Update SelectCurrentModel call so
// a cold provider switch (DNS/TLS/genai client build) never blocks the UI loop.
type applyResultMsg struct {
	orchestrator bool
	providerID   string
	displayID    string
	model        string
	scope        config.SettingScope
	err          error
}

// New constructs the global model picker.
func New(ctx context.Context, deps Deps) Model {
	m := Model{
		deps:     deps,
		ctx:      ctx,
		th:       theme.Default(),
		scopeSel: scopedialog.NewScopeSelectorFor(config.ScopeProject, deps.ProjectAvailable()),
		spin:     newDialogSpinner(),
	}
	m.entries = deps.AllActiveModels()
	m.curProvider = deps.CurrentProviderID()
	m.curModel = deps.CurrentModel()
	if od, ok := deps.(OrchestratorDeps); ok {
		m.orchConfigured = od.OrchestratorConfigured()
		m.orchActive = od.OrchestratorActive()
		m.orchSummary = od.OrchestratorSummary()
	}
	if m.orchConfigured && m.orchActive {
		m.cursor = 0
	} else {
		m.cursor = m.entryOffset() + currentIndex(m.entries, m.curProvider, m.curModel)
	}
	if len(m.entries) == 0 && !m.orchConfigured {
		m.errMsg = "No active models. Open /providers, select a provider, then activate models."
	}
	return m
}

func (m Model) entryOffset() int {
	if m.orchConfigured {
		return 1
	}
	return 0
}

func (m Model) rowCount() int {
	return len(m.entries) + m.entryOffset()
}

// Done reports whether the dialog has finished and should be removed.
func (m Model) Done() bool { return m.done }

// Status returns a one-line message to surface after the dialog closes.
func (m Model) Status() string { return m.status }

// SetSize informs the dialog of the terminal dimensions.
func (m Model) SetSize(w, h int) Model {
	m.width = w
	m.height = h
	return m
}

// SetTheme applies the resolved color theme to the overlay.
func (m Model) SetTheme(th theme.Theme) Model {
	m.th = th
	return m
}

// Update advances the picker for one message.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !m.applying {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case applyResultMsg:
		return m.handleApplyResult(msg)
	}
	// While an apply is in flight, swallow input so the selection can't change
	// mid-rebuild (spinner keeps animating via the TickMsg case above).
	if m.applying {
		return m, nil
	}
	if _, ok := msg.(scopedialog.ScopeChangedMsg); ok {
		return m, nil
	}
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	if sel, cmd, taken := m.scopeSel.HandleKey(key); taken {
		m.scopeSel = sel
		return m, cmd
	}
	switch key.String() {
	case "esc", "q":
		if m.confirmingSwitch {
			m.confirmingSwitch = false
			m.info = ""
			return m, nil
		}
		m.done = true
		return m, nil
	case "n", "N":
		if m.confirmingSwitch {
			m.confirmingSwitch = false
			m.info = ""
			return m, nil
		}
	case "y", "Y":
		if m.confirmingSwitch {
			m.confirmingSwitch = false
			return m.selectCurrent()
		}
	case "up", "k":
		m.confirmingSwitch = false
		m.cursor = wrapDec(m.cursor, m.rowCount())
		return m, nil
	case "down", "j":
		m.confirmingSwitch = false
		m.cursor = wrapInc(m.cursor, m.rowCount())
		return m, nil
	case "enter":
		if m.confirmingSwitch {
			m.confirmingSwitch = false
			return m.selectCurrent()
		}
		if idx := m.cursor - m.entryOffset(); idx >= 0 && idx < len(m.entries) {
			e := m.entries[idx]
			if warn := m.deps.ModelSwitchWarning(e.ProviderID, e.Model); warn != "" {
				m.confirmingSwitch = true
				m.info = warn + " Enter/y to switch, Esc/n to cancel."
				m.errMsg = ""
				return m, nil
			}
		}
		return m.selectCurrent()
	}
	return m, nil
}

func (m Model) selectCurrent() (Model, tea.Cmd) {
	if m.orchConfigured && m.cursor == 0 {
		od, ok := m.deps.(OrchestratorDeps)
		if !ok {
			return m, nil
		}
		scope := m.scopeSel.EffectiveScope()
		ctx := m.ctx
		m.applying = true
		m.errMsg = ""
		m.info = "Enabling Orchestrator auto-routing…"
		return m, tea.Batch(
			m.spin.Tick,
			func() tea.Msg {
				err := od.SelectOrchestrator(ctx, scope)
				return applyResultMsg{
					orchestrator: true,
					scope:        scope,
					err:          err,
				}
			},
		)
	}
	idx := m.cursor - m.entryOffset()
	if idx < 0 || idx >= len(m.entries) {
		return m, nil
	}
	e := m.entries[idx]
	scope := m.scopeSel.EffectiveScope()
	ctx := m.ctx
	deps := m.deps
	m.applying = true
	m.errMsg = ""
	m.info = fmt.Sprintf("Switching to %s/%s…", e.DisplayID, e.Model)
	return m, tea.Batch(
		m.spin.Tick,
		func() tea.Msg {
			err := deps.SelectCurrentModel(ctx, e.ProviderID, e.Model, scope)
			return applyResultMsg{
				providerID: e.ProviderID,
				displayID:  e.DisplayID,
				model:      e.Model,
				scope:      scope,
				err:        err,
			}
		},
	)
}

func (m Model) handleApplyResult(msg applyResultMsg) (Model, tea.Cmd) {
	m.applying = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		m.info = ""
		return m, nil
	}
	if msg.orchestrator {
		m.orchActive = true
		m.curProvider = m.deps.CurrentProviderID()
		m.curModel = m.deps.CurrentModel()
		m.status = fmt.Sprintf("Orchestrator → active (%s).", msg.scope)
	} else {
		m.orchActive = false
		m.curProvider = msg.providerID
		m.curModel = msg.model
		m.status = fmt.Sprintf("Model → %s/%s. (%s)", msg.displayID, msg.model, msg.scope)
	}
	if notice := m.deps.ContextFitNotice(); notice != "" {
		m.status += "\n" + notice
	}
	m.info = m.status
	m.errMsg = ""
	return m, nil
}

// newDialogSpinner returns the small braille-dot spinner used while an apply runs.
func newDialogSpinner() spinner.Model {
	return spinner.New(spinner.WithSpinner(spinner.MiniDot))
}

func currentIndex(entries []ModelEntry, providerID, model string) int {
	for i, e := range entries {
		if e.ProviderID == providerID && e.Model == model {
			return i
		}
	}
	return 0
}

func wrapInc(i, n int) int {
	if n <= 0 {
		return 0
	}
	return (i + 1) % n
}

func wrapDec(i, n int) int {
	if n <= 0 {
		return 0
	}
	return (i - 1 + n) % n
}
