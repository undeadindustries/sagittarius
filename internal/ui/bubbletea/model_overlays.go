package bubbletea

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/clipboard"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/bgprocdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modelpickdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modelsdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modesdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/onboardingdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/providersdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/sessionpickdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/systempromptdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/toolsdialog"
)

// providerDialogHost is implemented by an App that can supply the providers
// wizard dependencies (the agent App). The TUI never imports the agent package;
// it discovers the capability via this interface.
type providerDialogHost interface {
	ProviderDialogDeps() providersdialog.Deps
}

// modelsDialogHost is implemented by an App that can supply the per-model settings
// editor dependencies.
type modelsDialogHost interface {
	ModelsDialogDeps() modelsdialog.Deps
}

// modelPickDialogHost is implemented by an App that can supply the global model
// picker dependencies.
type modelPickDialogHost interface {
	ModelPickDialogDeps() modelpickdialog.Deps
}

// modesDialogHost is implemented by an App that can supply the modes-override
// editor dependencies.
type modesDialogHost interface {
	ModesDialogDeps() modesdialog.Deps
}

// subagentsDialogHost is implemented by an App that can supply the subagent
// routing editor dependencies.
type subagentsDialogHost interface {
	SubagentsDialogDeps() modesdialog.Deps
}

// systemPromptDialogHost is implemented by an App that can supply the project
// system-prompt picker dependencies.
type systemPromptDialogHost interface {
	SystemPromptDialogDeps() systempromptdialog.Deps
}

// mcpDialogHost is implemented by an App that can supply the MCP server wizard
// dependencies.
type mcpDialogHost interface {
	MCPDialogDeps() mcpdialog.Deps
}

// toolsDialogHost is implemented by an App that can supply the tool inventory
// dependencies.
type toolsDialogHost interface {
	ToolsDialogDeps() toolsdialog.Deps
}

// settingsDialogHost is implemented by an App that can supply the curated
// settings browser dependencies.
type settingsDialogHost interface {
	SettingsDialogDeps() settingsdialog.Deps
}

// sessionPickDialogHost is implemented by an App that can supply the
// /chat resume switcher's session and checkpoint catalog.
type sessionPickDialogHost interface {
	SessionPickDialogDeps() sessionpickdialog.Deps
}

// onboardingHost is implemented by an App that can supply first-run setup deps.
type onboardingHost interface {
	OnboardingDialogDeps() onboardingdialog.Deps
}

// hasOverlay reports whether any modal dialog is currently active.
func (m *model) hasOverlay() bool {
	return m.onboardingOverlay != nil || m.overlay != nil ||
		m.modelsOverlay != nil || m.modelPickOverlay != nil || m.modesOverlay != nil ||
		m.subagentsOverlay != nil ||
		m.systemPromptOverlay != nil || m.mcpOverlay != nil || m.toolsOverlay != nil ||
		m.bgProcOverlay != nil || m.settingsOverlay != nil || m.sessionPickOverlay != nil ||
		m.screenOverlay != nil
}

// updateOverlay forwards messages to the active dialog overlay. Stream events
// (e.g. the StreamDone that ends the slash turn) and window resizes are still
// handled by the host so the underlying session state stays consistent.
func (m *model) updateOverlay(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.onboardingOverlay != nil {
			o := m.onboardingOverlay.SetSize(msg.Width, msg.Height)
			m.onboardingOverlay = &o
		}
		if m.overlay != nil {
			o := m.overlay.SetSize(msg.Width, msg.Height)
			m.overlay = &o
		}
		if m.modelsOverlay != nil {
			o := m.modelsOverlay.SetSize(msg.Width, msg.Height)
			m.modelsOverlay = &o
		}
		if m.modelPickOverlay != nil {
			o := m.modelPickOverlay.SetSize(msg.Width, msg.Height)
			m.modelPickOverlay = &o
		}
		if m.modesOverlay != nil {
			o := m.modesOverlay.SetSize(msg.Width, msg.Height)
			m.modesOverlay = &o
		}
		if m.subagentsOverlay != nil {
			o := m.subagentsOverlay.SetSize(msg.Width, msg.Height)
			m.subagentsOverlay = &o
		}
		if m.systemPromptOverlay != nil {
			o := m.systemPromptOverlay.SetSize(msg.Width, msg.Height)
			m.systemPromptOverlay = &o
		}
		if m.mcpOverlay != nil {
			o := m.mcpOverlay.SetSize(msg.Width, msg.Height)
			m.mcpOverlay = &o
		}
		if m.toolsOverlay != nil {
			o := m.toolsOverlay.SetSize(msg.Width, msg.Height)
			m.toolsOverlay = &o
		}
		if m.bgProcOverlay != nil {
			next, _ := m.bgProcOverlay.Update(msg)
			m.bgProcOverlay = next
		}
		if m.settingsOverlay != nil {
			o := m.settingsOverlay.SetSize(msg.Width, msg.Height)
			m.settingsOverlay = &o
		}
		if m.sessionPickOverlay != nil {
			o := m.sessionPickOverlay.SetSize(msg.Width, msg.Height)
			m.sessionPickOverlay = &o
		}
		if m.screenOverlay != nil {
			o := m.screenOverlay.SetSize(msg.Width, msg.Height)
			o = o.SetTheme(m.th)
			m.screenOverlay = &o
		}
		return m, nil
	case streamEventMsg:
		return m.handleStreamGen(msg.gen, msg.event)
	case sudoUpdateDoneMsg:
		return m.handleSudoUpdateDone(msg)
	case sudoDaemonNotifiedMsg:
		return m.handleSudoDaemonNotified(msg)
	case btwStreamEventMsg:
		return m.handleBtwStreamEvent(msg)
	case btwStreamDoneMsg:
		return m.handleBtwStreamDone(msg)
	case turnDrainDoneMsg:
		return m.finishTurnDrain(msg)
	case tea.QuitMsg:
		return m, m.beginQuit()
	}

	if m.onboardingOverlay != nil {
		next, cmd := m.onboardingOverlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			if !m.opts.ToolkitChecklistDismissed {
				return m, tea.Batch(cmd, runToolkitScanCmd(m.app))
			}
			return m, cmd
		}
		m.onboardingOverlay = &next
		return m, cmd
	}

	if m.overlay != nil {
		next, cmd := m.overlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			return m, cmd
		}
		m.overlay = &next
		return m, cmd
	}

	if m.modelsOverlay != nil {
		next, cmd := m.modelsOverlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			return m, cmd
		}
		m.modelsOverlay = &next
		return m, cmd
	}

	if m.modelPickOverlay != nil {
		next, cmd := m.modelPickOverlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			return m, cmd
		}
		m.modelPickOverlay = &next
		return m, cmd
	}

	if m.modesOverlay != nil {
		next, cmd := m.modesOverlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			return m, cmd
		}
		m.modesOverlay = &next
		return m, cmd
	}

	if m.subagentsOverlay != nil {
		next, cmd := m.subagentsOverlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			return m, cmd
		}
		m.subagentsOverlay = &next
		return m, cmd
	}

	if m.systemPromptOverlay != nil {
		next, cmd := m.systemPromptOverlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			return m, cmd
		}
		m.systemPromptOverlay = &next
		return m, cmd
	}

	if m.mcpOverlay != nil {
		next, cmd := m.mcpOverlay.Update(msg)
		if next.Done() {
			openTools := next.OpenTools()
			m.closeOverlay(next.Status())
			if openTools {
				cmd = tea.Batch(cmd, m.openDialog(ui.DialogTools))
			}
			return m, cmd
		}
		m.mcpOverlay = &next
		return m, cmd
	}

	if m.toolsOverlay != nil {
		next, cmd := m.toolsOverlay.Update(msg)
		if next.Done() {
			openServers := next.OpenServers()
			m.closeOverlay(next.Status())
			if openServers {
				cmd = tea.Batch(cmd, m.openDialog(ui.DialogMCP))
			}
			return m, cmd
		}
		m.toolsOverlay = &next
		return m, cmd
	}

	if m.bgProcOverlay != nil {
		next, cmd := m.bgProcOverlay.Update(msg)
		if _, ok := msg.(bgprocdialog.MsgDone); ok {
			m.closeOverlay("")
			return m, cmd
		}
		m.bgProcOverlay = next
		return m, cmd
	}

	if m.settingsOverlay != nil {
		next, cmd := m.settingsOverlay.Update(msg)
		if next.Done() {
			m.closeOverlay(next.Status())
			return m, cmd
		}
		m.settingsOverlay = &next
		return m, cmd
	}

	if m.sessionPickOverlay != nil {
		return m.updateSessionPick(msg)
	}

	if m.screenOverlay != nil {
		return m.updateScreenOverlay(msg)
	}

	return m, nil
}

// updateSessionPick routes a message to the session switcher. A pick is
// submitted as the ordinary "/chat resume <ref>" line, so the switch takes the
// same path as typing it: the processor, the turn guard, and the refusals all
// apply unchanged. Esc (or a refused pick) closes without submitting.
func (m *model) updateSessionPick(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.sessionPickOverlay.Update(msg)
	if !next.Done() {
		m.sessionPickOverlay = &next
		return m, cmd
	}
	m.closeOverlay("")
	line := next.SubmitLine()
	if line == "" {
		return m, cmd
	}
	submit := func() tea.Msg { return submitMsg{line: line, display: line} }
	return m, tea.Batch(cmd, submit)
}

// closeOverlay removes any active dialog, surfaces its closing status, and
// resets the footer to the (possibly refreshed) idle status.
func (m *model) closeOverlay(status string) {
	m.onboardingOverlay = nil
	m.overlay = nil
	m.modelsOverlay = nil
	m.modelPickOverlay = nil
	m.modesOverlay = nil
	m.subagentsOverlay = nil
	m.systemPromptOverlay = nil
	m.mcpOverlay = nil
	m.toolsOverlay = nil
	m.bgProcOverlay = nil
	m.settingsOverlay = nil
	m.sessionPickOverlay = nil
	m.screenOverlay = nil
	if status != "" {
		m.addBlock(roleInfo, status)
	}
	m.refreshIdleStatus()
	m.status = m.idleStatus
}

func (m *model) openOnboarding() {
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	host, ok := m.app.(onboardingHost)
	if !ok {
		m.addBlock(roleInfo, "First-run setup is unavailable in this session.")
		return
	}
	o := onboardingdialog.New(ctx, host.OnboardingDialogDeps())
	o = o.SetTheme(m.th)
	if m.width > 0 && m.height > 0 {
		o = o.SetSize(m.width, m.height)
	}
	m.onboardingOverlay = &o
}

// openDialog installs the overlay for kind. The returned command is non-nil
// only for dialogs that need background work at open (the settings browser
// probes secret rows off the Update goroutine); callers must run it.
func (m *model) openDialog(kind ui.DialogKind) tea.Cmd {
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	switch kind {
	case ui.DialogProviders:
		host, ok := m.app.(providerDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Providers dialog is unavailable in this session.")
			return nil
		}
		o := providersdialog.New(ctx, host.ProviderDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.overlay = &o
	case ui.DialogModels:
		host, ok := m.app.(modelsDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Models settings dialog is unavailable in this session.")
			return nil
		}
		o := modelsdialog.New(ctx, host.ModelsDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.modelsOverlay = &o
	case ui.DialogModelPick:
		host, ok := m.app.(modelPickDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Model picker is unavailable in this session.")
			return nil
		}
		o := modelpickdialog.New(ctx, host.ModelPickDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.modelPickOverlay = &o
	case ui.DialogModes:
		host, ok := m.app.(modesDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Modes dialog is unavailable in this session.")
			return nil
		}
		o := modesdialog.New(ctx, host.ModesDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.modesOverlay = &o
	case ui.DialogSubagents:
		host, ok := m.app.(subagentsDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Subagents dialog is unavailable in this session.")
			return nil
		}
		so := modesdialog.NewWithOptions(ctx, host.SubagentsDialogDeps(), modesdialog.SubagentsOptions())
		so = so.SetTheme(m.th)
		so = so.SetSize(m.width, m.height)
		m.subagentsOverlay = &so
	case ui.DialogSystemPrompt:
		host, ok := m.app.(systemPromptDialogHost)
		if !ok {
			m.addBlock(roleInfo, "System prompt picker is unavailable in this session.")
			return nil
		}
		o, cmd := systempromptdialog.New(ctx, host.SystemPromptDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.systemPromptOverlay = &o
		return cmd
	case ui.DialogMCP:
		host, ok := m.app.(mcpDialogHost)
		if !ok {
			m.addBlock(roleInfo, "MCP server wizard is unavailable in this session.")
			return nil
		}
		sink := copySink{local: m.localCopy, out: m.osc52Out, getenv: m.getenv}
		getenv := m.getenv
		// New loads the keychain-backed server list in the returned command;
		// it must run or the list never shows OAuth/secret state.
		o, initCmd := mcpdialog.New(ctx, host.MCPDialogDeps())
		o = o.WithCopyFn(func(text string) (string, error) {
			res := sink.copy(text, false)
			switch {
			case res.osc52 && res.oscErr == nil && clipboard.IsRemoteSession(getenv):
				return "Copied authorization URL to terminal clipboard (OSC 52).", nil
			case res.osc52 && res.oscErr == nil:
				return "Sent authorization URL to terminal clipboard (OSC 52).", nil
			case res.err == nil:
				return "Copied authorization URL to clipboard.", nil
			case res.oscErr != nil:
				return "", errors.Join(res.err, res.oscErr)
			default:
				return "", res.err
			}
		})
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.mcpOverlay = &o
		return initCmd
	case ui.DialogTools:
		host, ok := m.app.(toolsDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Tool inventory is unavailable in this session.")
			return nil
		}
		o := toolsdialog.New(ctx, host.ToolsDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.toolsOverlay = &o
	case ui.DialogSettings:
		host, ok := m.app.(settingsDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Settings browser is unavailable in this session.")
			return nil
		}
		o, cmd := settingsdialog.New(ctx, host.SettingsDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.settingsOverlay = &o
		return cmd
	case ui.DialogSessionPick:
		host, ok := m.app.(sessionPickDialogHost)
		if !ok {
			m.addBlock(roleInfo, "Session switcher is unavailable in this session.")
			return nil
		}
		o, cmd := sessionpickdialog.New(ctx, host.SessionPickDialogDeps())
		o = o.SetTheme(m.th)
		o = o.SetSize(m.width, m.height)
		m.sessionPickOverlay = &o
		return cmd
	case ui.DialogBackground:
		host, ok := m.app.(interface {
			ListBackgroundProcesses() []bgproc.Process
			KillBackgroundProcess(pid int) error
			BackgroundProcessOutput(pid int) string
		})
		if !ok {
			m.addBlock(roleInfo, "Background processes are unavailable in this session.")
			return nil
		}
		procs := host.ListBackgroundProcesses()
		o := bgprocdialog.New(m.width, m.height, m.th, procs, host.BackgroundProcessOutput, host.KillBackgroundProcess)
		m.bgProcOverlay = o
	case ui.DialogBtw:
		_, cmd := m.dispatchBtw("")
		return cmd
	}
	return nil
}

// overlayView renders the open modal dialog, if any. View clips it to the
// terminal height: Bubble Tea keeps the bottom of a frame taller than the
// screen, which would hide a dialog's title, so any dialog content that
// overlay.FitList does not window (long text, edit screens) is cut from the
// bottom instead, with a notice.
func (m *model) overlayView() (string, bool) {
	if m.onboardingOverlay != nil {
		return m.onboardingOverlay.View(), true
	}
	if m.overlay != nil {
		return m.overlay.View(), true
	}
	if m.modelsOverlay != nil {
		return m.modelsOverlay.View(), true
	}
	if m.modelPickOverlay != nil {
		return m.modelPickOverlay.View(), true
	}
	if m.modesOverlay != nil {
		return m.modesOverlay.View(), true
	}
	if m.subagentsOverlay != nil {
		return m.subagentsOverlay.View(), true
	}
	if m.systemPromptOverlay != nil {
		return m.systemPromptOverlay.View(), true
	}
	if m.mcpOverlay != nil {
		return m.mcpOverlay.View(), true
	}
	if m.toolsOverlay != nil {
		return m.toolsOverlay.View(), true
	}
	if m.bgProcOverlay != nil {
		return m.bgProcOverlay.View(), true
	}
	if m.settingsOverlay != nil {
		return m.settingsOverlay.View(), true
	}
	if m.sessionPickOverlay != nil {
		return m.sessionPickOverlay.View(), true
	}
	if m.screenOverlay != nil {
		return m.screenOverlay.View(), true
	}
	return "", false
}

// confirmChoices are the selectable answers in a confirming tool card, ordered
// to match confirmChoice (0=once, 1=session, 2=no).
var confirmChoices = []string{"Allow once", "Allow for this session", "No"}

// confirmOneShotChoices omit "Allow for this session" on escalated unverified
// shell commands in read-only modes.
var confirmOneShotChoices = []string{"Allow once", "No"}

// confirmDiffMaxLines caps the diff preview height in a confirming card so a
// large write does not push the input off-screen.
const confirmDiffMaxLines = 20

func (m *model) activeConfirmChoices() []string {
	if m.confirmOneShot {
		return confirmOneShotChoices
	}
	return confirmChoices
}

// confirmDecisionForChoice maps a highlighted menu row to its decision.
func confirmDecisionForChoice(choice int, oneShot bool) ui.ConfirmDecision {
	if oneShot {
		if choice == 1 {
			return ui.ConfirmDeny
		}
		return ui.ConfirmOnce
	}
	switch choice {
	case 1:
		return ui.ConfirmSession
	case 2:
		return ui.ConfirmDeny
	default:
		return ui.ConfirmOnce
	}
}

// activateConfirm binds a StreamToolConfirm event to its tool card (allocating
// a dedicated card for mirrored Team Member confirmations so we never hijack
// the Lead's own active tool card) and enters confirmation mode.
func (m *model) activateConfirm(ev ui.StreamEvent) {
	var c *toolCard
	if ev.MirroredConfirm {
		m.startToolCard(ev)
		c = m.activeCard
	} else if ev.ToolCallID != "" {
		if existing, ok := m.cardByID[ev.ToolCallID]; ok {
			c = existing
		} else {
			m.startToolCard(ev)
			c = m.cardByID[ev.ToolCallID]
		}
	} else {
		c = m.toolCardFor(ev)
		if c == nil {
			m.startToolCard(ev)
			c = m.toolCardFor(ev)
		}
	}
	if c != nil {
		c.phase = toolConfirming
		c.diff = ev.Diff
		c.body = ev.Text
		c.memberName = ev.MemberName
		c.mirroredConfirm = ev.MirroredConfirm
	}
	m.confirmCard = c
	m.confirmReply = ev.ConfirmReply
	m.confirmInteractionID = ev.InteractionID
	m.confirmChoice = 0
	m.confirmOneShot = ev.OneShotOnly
	m.syncViewportContent()
	m.status.Left = "confirm tool"
	m.followBottom = true
	m.syncViewportContent()
}

func (m *model) settleMirroredConfirmCard(c *toolCard, d ui.ConfirmDecision) {
	c.diff = ""
	if d == ui.ConfirmDeny {
		c.phase = toolError
		c.body = "Denied."
		return
	}
	c.phase = toolSuccess
	if d == ui.ConfirmSession {
		c.body = "Approved for session."
	} else {
		c.body = "Approved."
	}
}

func (m *model) popNextConfirm() {
	if len(m.pendingConfirms) == 0 {
		return
	}
	next := m.pendingConfirms[0]
	m.pendingConfirms = m.pendingConfirms[1:]
	m.activateConfirm(next)
}

// sendConfirm delivers the user's decision to the waiting scheduler, returns the
// confirming card to its running phase, and resumes the working indicator.
func (m *model) sendConfirm(d ui.ConfirmDecision) {
	if m.confirmReply == nil {
		return
	}
	if m.confirmOneShot && d == ui.ConfirmSession {
		d = ui.ConfirmOnce
	}
	m.confirmReply <- d
	m.confirmReply = nil
	m.confirmInteractionID = ""
	m.confirmChoice = 0
	m.confirmOneShot = false
	m.status.Left = ""
	c := m.confirmCard
	if c == nil {
		c = m.activeCard
	}
	m.confirmCard = nil
	if c != nil && c.phase == toolConfirming {
		if c.toolName == wireContinueAgent {
			// continue_agent is a runner prompt, not a tool: no Start/Result
			// follows, so settle now or the card sticks on "Running…".
			m.settleContinueCard(d)
		} else if c.mirroredConfirm {
			// Mirrored Team Member confirmations never receive a StreamToolResult
			// on the Team Lead's stream, so settle the card immediately.
			m.settleMirroredConfirmCard(c, d)
		} else {
			// Denials surface as an error result from the scheduler; for an
			// approval the card resumes running until output/result arrive.
			c.phase = toolRunning
			c.body = ""
			c.diff = ""
		}
	}
	if len(m.pendingConfirms) > 0 {
		m.popNextConfirm()
		return
	}
	m.setWorkingLabel(m.busyLabel())
	m.syncViewportContent()
}

// settleContinueCard records the Continue prompt's outcome on the card. Allow
// once / session become success; deny becomes an error. The body names what
// happens next so the scrollback does not look like a hung tool.
func (m *model) settleContinueCard(d ui.ConfirmDecision) {
	c := m.activeCard
	c.diff = ""
	switch d {
	case ui.ConfirmDeny:
		c.phase = toolError
		c.body = continueStoppedBody
	case ui.ConfirmSession:
		c.phase = toolSuccess
		c.body = continueSessionBody
	default:
		c.phase = toolSuccess
		if n := continueRoundsFromText(c.summary); n > 0 {
			c.body = fmt.Sprintf(continueOnceBodyFmt, n)
		} else {
			c.body = continueOnceBodyFallback
		}
	}
}

// continueRoundsFromText pulls N from "Continue for another N rounds?".
func continueRoundsFromText(s string) int {
	const marker = "another "
	i := strings.LastIndex(s, marker)
	if i < 0 {
		return 0
	}
	rest := s[i+len(marker):]
	n := 0
	for _, r := range rest {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// handleAskKey routes key input while a grill-mode ask_user question is
// pending: menu navigation (up/down/digits/enter) over the picker, or free-text
// editing once "Other" has been selected.
func (m *model) handleAskKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.askOtherMode {
		switch msg.String() {
		case "enter":
			display := strings.TrimSpace(m.input.Value())
			text := m.pastes.expand(display)
			if display == "" {
				return m, nil
			}
			m.input.SetValue("")
			m.pastes = newPasteStore()
			m.syncInputLayout()
			m.sendAskAnswer(ui.AskAnswer{Index: -1, Text: text})
			return m, nil
		case "esc":
			m.askOtherMode = false
			m.input.SetValue("")
			m.syncInputLayout()
			m.syncViewportContent()
			return m, nil
		case "ctrl+c":
			return m, m.beginQuit()
		}
		cmd := m.applyInputKey(msg)
		return m, cmd
	}

	total := 1 // the automatic "Other" entry
	if m.activeCard != nil {
		total += len(m.activeCard.askOptions)
	}
	switch msg.String() {
	case "up":
		m.askChoice = (m.askChoice - 1 + total) % total
		m.syncViewportContent()
		return m, nil
	case "down":
		m.askChoice = (m.askChoice + 1) % total
		m.syncViewportContent()
		return m, nil
	case "enter":
		m.selectAskChoice(m.askChoice)
		return m, nil
	case "ctrl+c":
		return m, m.beginQuit()
	default:
		if n, ok := digitChoice(msg.String()); ok && n >= 1 && n <= total {
			m.selectAskChoice(n - 1)
		}
	}
	return m, nil
}

// digitChoice parses a single-digit key ("1".."9") into a 1-based menu index.
func digitChoice(s string) (int, bool) {
	if len(s) == 1 && s[0] >= '1' && s[0] <= '9' {
		return int(s[0] - '0'), true
	}
	return 0, false
}

// selectAskChoice resolves a highlighted picker row: a real option answers
// immediately, while the trailing "Other" row switches to free-text capture in
// the main input box instead.
func (m *model) selectAskChoice(idx int) {
	c := m.activeCard
	if c == nil {
		return
	}
	if idx < 0 || idx > len(c.askOptions) {
		return
	}
	if idx == len(c.askOptions) {
		m.askOtherMode = true
		m.askChoice = idx
		m.input.Focus()
		m.syncViewportContent()
		return
	}
	opt := c.askOptions[idx]
	m.sendAskAnswer(ui.AskAnswer{Index: idx, Text: opt.Label})
}

// sendAskAnswer delivers the user's answer to the waiting ask_user tool,
// returns the asking card to its running phase, and resumes the working
// indicator.
func (m *model) sendAskAnswer(a ui.AskAnswer) {
	if m.askReply == nil {
		return
	}
	m.askReply <- a
	m.askReply = nil
	m.askInteractionID = ""
	m.askChoice = 0
	m.askOtherMode = false
	m.status.Left = ""
	if m.activeCard != nil && m.activeCard.phase == toolAsking {
		m.activeCard.phase = toolRunning
		m.activeCard.body = ""
	}
	m.setWorkingLabel(m.busyLabel())
	m.syncViewportContent()
}

// dismissResolvedPrompt drops a pending confirmation or question that was
// answered outside this TUI (another client on the same daemon session, or a
// timeout). Without it the composer keeps intercepting keys for a prompt whose
// answer would be rejected, and the card stays stuck on its inline menu.
func (m *model) dismissResolvedPrompt(ev ui.StreamEvent) {
	if ev.InteractionID != "" {
		// 1. Check queued pending confirmations first so an out-of-order
		// resolution (e.g. Member B resolved in Desktop while Member A is on
		// screen) removes Member B from the queue without disturbing Member A.
		for i, q := range m.pendingConfirms {
			if q.InteractionID == ev.InteractionID {
				m.pendingConfirms = append(m.pendingConfirms[:i], m.pendingConfirms[i+1:]...)
				if !q.MirroredConfirm && q.ToolCallID != "" {
					if qc := m.cardByID[q.ToolCallID]; qc != nil && qc.phase == toolConfirming {
						qc.phase = toolRunning
						qc.body = ""
						qc.diff = ""
					}
				}
				if ev.Text != "" {
					m.addBlock(roleInfo, ev.Text)
				}
				m.syncViewportContent()
				return
			}
		}
		// 2. Check active ask_user prompt.
		if m.askReply != nil && m.askInteractionID == ev.InteractionID {
			m.askReply = nil
			m.askInteractionID = ""
			m.askChoice = 0
			m.askOtherMode = false
			if m.activeCard != nil && m.activeCard.phase == toolAsking {
				m.activeCard.phase = toolRunning
				m.activeCard.body = ""
			}
			if ev.Text != "" {
				m.addBlock(roleInfo, ev.Text)
			}
			if m.confirmReply != nil {
				m.status.Left = "confirm tool"
			} else {
				m.status.Left = ""
				m.setWorkingLabel(m.busyLabel())
			}
			m.syncViewportContent()
			return
		}
		// 3. If it does not match the active confirmation (when ID-tagged),
		// record the informational note without clobbering unrelated live prompts.
		if m.confirmReply == nil || (m.confirmInteractionID != "" && m.confirmInteractionID != ev.InteractionID) {
			if ev.Text != "" {
				m.addBlock(roleInfo, ev.Text)
				m.syncViewportContent()
			}
			return
		}
	}

	if m.confirmReply == nil && m.askReply == nil {
		return
	}
	if m.confirmReply != nil {
		m.confirmReply = nil
		m.confirmInteractionID = ""
		m.confirmChoice = 0
		m.confirmOneShot = false
		c := m.confirmCard
		if c == nil {
			c = m.activeCard
		}
		m.confirmCard = nil
		if c != nil {
			switch {
			case c.phase == toolConfirming && c.toolName == wireContinueAgent:
				m.settleContinueCard(ev.ResolvedDecision)
			case c.phase == toolConfirming && c.mirroredConfirm:
				m.settleMirroredConfirmCard(c, ev.ResolvedDecision)
			case c.phase == toolConfirming:
				c.phase = toolRunning
				c.body = ""
				c.diff = ""
			}
		}
	} else {
		m.askReply = nil
		m.askInteractionID = ""
		m.askChoice = 0
		m.askOtherMode = false
		if m.activeCard != nil && m.activeCard.phase == toolAsking {
			m.activeCard.phase = toolRunning
			m.activeCard.body = ""
		}
	}
	if ev.Text != "" {
		m.addBlock(roleInfo, ev.Text)
	}
	if len(m.pendingConfirms) > 0 {
		m.popNextConfirm()
		return
	}
	if m.askReply != nil {
		m.status.Left = "answer question"
	} else {
		m.status.Left = ""
		m.setWorkingLabel(m.busyLabel())
	}
	m.syncViewportContent()
}

// clearAskState drops any pending grill-mode ask_user question without sending a
// reply. Called when a turn ends (StreamDone/StreamError) so a cancelled or
// failed ask_user does not leave the composer stuck intercepting keystrokes for
// a question that will never be answered. The tool goroutine has already
// returned (its select unblocks on ctx.Done()), so no send is needed.
func (m *model) clearAskState() {
	if m.askReply == nil {
		return
	}
	m.askReply = nil
	m.askInteractionID = ""
	m.askChoice = 0
	m.askOtherMode = false
	if m.status.Left == "answer question" {
		m.status.Left = ""
	}
}
