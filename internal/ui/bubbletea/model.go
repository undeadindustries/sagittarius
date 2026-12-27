package bubbletea

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/undeadindustries/sagittarius/internal/clipboard"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/bgprocdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modelpickdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modelsdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modesdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/onboardingdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/providersdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/screendialog"
	"github.com/undeadindustries/sagittarius/internal/ui/sessionpickdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/systempromptdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
	"github.com/undeadindustries/sagittarius/internal/ui/toolsdialog"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
)

type statusMsg struct {
	status ui.StatusBar
}

type submitMsg struct {
	line    string // The fully expanded string sent to the model and JSONL
	display string // The string with placeholders displayed in the scrollback
}

type toolkitScanMsg struct {
	report string
}

func runToolkitScanCmd(app ui.App) tea.Cmd {
	return func() tea.Msg {
		// App implements slash.Hooks via appHooks (internal/agent/app_hooks.go).
		// We'll extract it using a defined interface.
		type toolkitScanner interface {
			ToolkitReport() string
		}
		if s, ok := app.(toolkitScanner); ok {
			return toolkitScanMsg{report: s.ToolkitReport()}
		}
		return nil
	}
}

type updateCheckMsg struct {
	banner string
}

type sudoUpdateDoneMsg struct {
	version    string
	targetPath string
	err        error
}

type sudoDaemonNotifiedMsg struct {
	version      string
	daemonStatus pkgclient.DaemonUpdateStatus
	reconnectErr error
}

func runUpdateCheckCmd(app ui.App) tea.Cmd {
	return func() tea.Msg {
		type updateChecker interface {
			CheckForUpdate() string
		}
		if s, ok := app.(updateChecker); ok {
			return updateCheckMsg{banner: s.CheckForUpdate()}
		}
		return nil
	}
}

// scrollRole classifies a scrollback block so the renderer can apply a
// consistent prefix glyph and color per message kind.
type scrollRole int

const (
	roleUser scrollRole = iota
	roleTeamLead
	roleResponse
	roleInfo
	roleError
	// roleToolCard is a grouped tool invocation rendered as a bordered card.
	// The block carries a *toolCard whose phase/body update in place across the
	// invocation's lifecycle.
	roleToolCard
	roleTaskGroup
)

// scrollBlock is one logical message in the scrollback. text may contain
// embedded newlines; the renderer wraps and prefixes it at paint time. For
// roleToolCard blocks the content lives on card instead of text.
type scrollBlock struct {
	role      scrollRole
	text      string
	card      *toolCard
	taskGroup *taskGroupBlock

	// Per-block rendered line cache for text blocks (roleUser, roleResponse,
	// roleInfo, roleError), keyed by (cachedWidth, cachedTheme, cachedText).
	cachedWidth int
	cachedTheme string
	cachedText  string
	cachedLines []scrollLine
}

type model struct {
	opts ui.Options
	app  ui.App
	term *Terminal
	ctx  context.Context
	th   theme.Theme

	width  int
	height int

	viewport   viewport.Model
	input      textarea.Model
	pastes     pasteStore
	status     ui.StatusBar
	idleStatus ui.StatusBar

	// welcome is the static banner/tips seeded above the scrollback.
	welcome string
	// blocks is the structured scrollback: each block carries a role so the
	// renderer can prefix and color it consistently (user, assistant, info,
	// error, tool lifecycle). Streamed assistant text accumulates into the
	// block at openResponseIdx until the turn ends.
	blocks          []scrollBlock
	openResponseIdx int
	// lastTextDeltaAt is when the most recent assistant text delta arrived. The
	// working spinner is suppressed only briefly after it (streamingSpinnerGrace)
	// so the spinner reappears during the silent wait for the model's next action
	// even though the response block stays open.
	lastTextDeltaAt time.Time

	// Tool cards: activeCard is the invocation currently executing or awaiting
	// confirmation (tool events arrive serially from the scheduler); cardByID
	// indexes every card by its call id so out-of-order or interleaved events
	// still update the right card.
	activeCard *toolCard
	cardByID   map[string]*toolCard
	// ptyFocus routes composer keys into the live user `!` PTY. ptyToolCallID
	// is the bang card's id while that command is running.
	ptyFocus      bool
	ptyToolCallID string

	// followBottom pins the scrollback viewport to the newest content. It is
	// true until the user scrolls up (PgUp/wheel/Shift+Up) and is restored when
	// they scroll back to the bottom or submit a new turn, so incoming output
	// does not yank the view away while the user is reading history.
	followBottom bool

	// mouseEnabled tracks whether mouse reporting is currently active. It is ON
	// at launch: the wheel scrolls the conversation and a left-drag selects text
	// in-app (selection.go), which, unlike the terminal's native selection, can
	// span more than one screen. Alt+M (or /mouse) turns it off to hand
	// selection back to the terminal.
	mouseEnabled bool
	// mouseWanted is the full-screen mouse preference. Inline mode leaves the
	// terminal's mouse alone; switching back to full screen restores this.
	mouseWanted bool

	// inline prints finished blocks into the terminal's native scrollback and
	// redraws only the uncommitted tail. committed is the prefix already
	// printed. printInFlight keeps prints in order. printGeneration invalidates
	// a print that was in flight across /clear.
	inline          bool
	committed       int
	printInFlight   bool
	printGeneration uint64
	welcomePending  bool
	inlineQuit      bool
	inlineAlt       bool
	deferAltScreen  bool
	// inlineBootPending prints the welcome on the first sized frame when the
	// session started inline. Nothing prints at width 0.
	inlineBootPending bool
	// pendingFullscreen waits for an in-flight print or an open dialog before
	// entering the alternate screen.
	pendingFullscreen bool
	// usedInline is set once this session has printed into the native
	// scrollback, so quitting from full screen afterwards flushes the tail.
	usedInline bool
	// copyTipPending opens the SSH copy dialog once the UI is idle.
	// copyTipOpened keeps it to once per session.
	copyTipPending bool
	copyTipOpened  bool
	screenOverlay  *screendialog.Model
	// sel is the in-app mouse selection state (see selection.go); scrollLines
	// is the last rendered scrollback with its per-row copy metadata.
	sel         selectionState
	scrollLines []scrollLine

	// osc52Out receives OSC 52 clipboard sequences: the terminal in an
	// interactive run, io.Discard otherwise so tests never emit escapes.
	// getenv reads the environment for SSH / multiplexer detection.
	// localCopy is the system clipboard write (clipboard.Copy).
	osc52Out  io.Writer
	getenv    func(string) string
	localCopy func(string) error

	busy     bool
	quitting bool
	// turnCancel cancels the in-flight HandleInput turn; nil when no cancelable
	// turn is running. turnStart marks when the turn began, for the elapsed
	// timer in the working line. turnCanceled is true from the first Esc press
	// until StreamDone arrives or the stream is force-abandoned.
	// turnInFlight stays true from a successful submit until StreamDone or the
	// abandoned stream channel drains, so HandleInput cannot overlap on Runner.
	// streamGen/activeStreamGen tag streamEventMsg values so stale events queued
	// before force-abandon cannot apply to a later turn.
	turnCancel      context.CancelFunc
	turnStart       time.Time
	turnCanceled    bool
	turnInFlight    bool
	streamGen       uint64
	activeStreamGen atomic.Uint64
	// spin drives the animated working/thinking indicator shown above the input
	// while a turn is in flight. It only ticks while busy.
	spin spinner.Model
	// workingLabel is the current activity shown on the working indicator line
	// (e.g. "Working…", "Thinking…", "Running Shell"). Visibility is decided by
	// showWorkingIndicator, not by this field.
	workingLabel string
	runningTool  string

	// Interactive sudo self-update state (Bubble Tea tea.ExecProcess handoff).
	sudoUpdateInFlight    bool
	sudoUpdateCard        *toolCard
	execSudoUpdateFn      func(targetPath, version string) tea.Cmd
	notifyDaemonUpdatedFn func(ctx context.Context, targetPath string) pkgclient.DaemonUpdateStatus

	// Thinking ("reasoning") box state. thinking accumulates the reasoning text
	// streamed for the current turn (cleared on StreamDone). showThinking is the
	// live session visibility; thinkingToggled records whether the user has
	// overridden the resolved per-model/global setting via Ctrl+T.
	thinking        string
	showThinking    bool
	thinkingToggled bool
	// exitSummary is captured when quitting begins so the Terminal can print the
	// goodbye screen after the alt-screen program tears down.
	exitSummary string
	stream      <-chan ui.StreamEvent
	// confirmReply is set while a tool confirmation is pending; the active tool
	// card renders the numbered menu in scrollback until the user picks a
	// choice. The decision is once / session / deny.
	confirmReply chan ui.ConfirmDecision
	// confirmInteractionID identifies the active confirmation prompt on screen.
	confirmInteractionID string
	// confirmCard is the specific tool card currently awaiting confirmation
	// (distinct from activeCard when a mirrored Team Member confirm arrives).
	confirmCard *toolCard
	// pendingConfirms queues additional StreamToolConfirm events that arrive
	// while another confirmation prompt is already on screen.
	pendingConfirms []ui.StreamEvent
	// confirmChoice is the highlighted option in the confirming card's menu
	// (0=once, 1=session, 2=no; or 0=once, 1=no when confirmOneShot is true).
	confirmChoice int
	// confirmOneShot hides "Allow for this session" for escalated unverified
	// commands in read-only modes.
	confirmOneShot bool

	// askReply is set while a grill-mode ask_user question is pending; the
	// active tool card renders the structured picker (options + an automatic
	// "Other" entry) until the user answers.
	askReply chan ui.AskAnswer
	// askInteractionID identifies the active ask_user prompt on screen.
	askInteractionID string
	// askChoice is the highlighted row in the asking card's menu (0-based;
	// len(options) is the automatic "Other" entry).
	askChoice int
	// askOtherMode is true once the user has selected "Other": the main input
	// box captures a free-text answer instead of the numbered menu handling
	// up/down/enter.
	askOtherMode bool

	// Slash-command autocompletion state.
	suggestions    []ui.Suggestion
	suggestionIdx  int // -1 means nothing highlighted (user is still typing)
	completionFrom int // byte offset in the input where the active token starts

	// titleAnnouncement is the prompt-mode auto-title shown on the status row
	// (e.g. `Named "Fix LSP pool race" — Ctrl+E rename`). It is latched from the
	// app the first time it appears and rendered until titleDismissed, so the
	// line survives across frames without the provider consuming it. It stays
	// passive: only Ctrl+E (rename) and Enter-on-empty-input (dismiss) act on it.
	titleAnnouncement string
	// titleDismissed is set once the user acknowledges the announcement (dismiss
	// or rename) so it is not shown again this session.
	titleDismissed bool

	// copyHint is the status-row pointer to /copy for the most recent reply
	// ("/copy reply · /copy code 1-N"). It is set once on StreamDone — never
	// per frame — and cleared on submit and when the scrollback is replaced.
	// The status row is outside the viewport, so a mouse selection of the
	// reply can never pick it up (AD-163).
	copyHint string

	// history is the prompt-history navigator (Up/Down/Ctrl+P/Ctrl+N at the
	// input boundaries). queue holds messages typed while a turn is in flight;
	// they are submitted in order once the turn completes.
	history *inputHistory
	queue   []string

	// Hot-exit prompt composer draft persistence (F2.3).
	hotExitEnabled    bool
	draftDir          string
	draftGen          uint64
	draftIO           *tuiDraftIO
	draftDirty        bool
	draftFirstDirtyAt time.Time
	draftLastText     string
	draftLastQueue    []string
	draftLastPastes   map[string]string
	draftNotice       string
	draftNow          func() time.Time

	// sidebarCancel cancels an in-flight mid-wait question. Esc while this is
	// set cancels only the question, not the wait.
	sidebarCancel context.CancelFunc
	// Session-scoped /btw side-question card state. Streams run independently
	// of the main turn and never write to m.blocks.
	btwEntries []btwEntry
	btwVisible bool
	btwIdx     int
	btwCancel  context.CancelFunc
	btwStream  <-chan ui.StreamEvent
	btwGen     uint64
	// pendingModelCycle holds +1 or -1 when a large-context Ctrl+/ or
	// Ctrl+Shift+P model switch is awaiting user confirmation.
	pendingModelCycle int

	// overlay holds the active providers wizard. When non-nil it takes over
	// input and rendering until it reports Done.
	overlay *providersdialog.Model
	// modelsOverlay holds the per-model settings editor (mutually exclusive
	// with other overlays).
	modelsOverlay *modelsdialog.Model
	// modelPickOverlay holds the global {Provider}/{Model} current-model picker.
	modelPickOverlay *modelpickdialog.Model
	// modesOverlay holds the mode-override editor.
	modesOverlay *modesdialog.Model
	// subagentsOverlay holds the subagent routing editor (same dialog type,
	// different deps and options).
	subagentsOverlay *modesdialog.Model
	// systemPromptOverlay holds the project system-prompt preset picker.
	systemPromptOverlay *systempromptdialog.Model
	// mcpOverlay holds the MCP server management wizard.
	mcpOverlay *mcpdialog.Model
	// toolsOverlay holds the tool inventory.
	toolsOverlay *toolsdialog.Model
	// bgProcOverlay holds the background process viewer.
	bgProcOverlay *bgprocdialog.Model
	// settingsOverlay holds the curated settings browser.
	settingsOverlay *settingsdialog.Model
	// sessionPickOverlay holds the /chat resume session and checkpoint switcher.
	sessionPickOverlay *sessionpickdialog.Model
	// onboardingOverlay holds the first-run provider setup wizard.
	onboardingOverlay *onboardingdialog.Model
}

func newModel(opts ui.Options, app ui.App, term *Terminal) *model {
	ti := textarea.New()
	ti.Placeholder = inputPlaceholderIdle
	ti.CharLimit = 8192
	ti.ShowLineNumbers = false
	ti.MaxHeight = maxInputRows
	// Enter submits the line; newlines are inserted with Alt/Shift+Enter (or
	// Ctrl+J) so multi-line prompts are still possible without losing the
	// single-key submit affordance.
	ti.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "shift+enter", "ctrl+j"))

	th := theme.Resolve(opts.ThemeName, opts.NoColor)
	applyInputTheme(&ti, th)

	welcome := welcomeText(opts, th)
	vp := viewport.New(80, 20)
	vp.SetContent(welcome)

	idleStatus := opts.InitialStatus
	if idleStatus.Left == "" && idleStatus.Right == "" {
		idleStatus = ui.StatusBar{
			Left:      "ready",
			Right:     "Ctrl+C or /quit to exit",
			RunAsUser: idleStatus.RunAsUser,
		}
	}
	if idleStatus.Right == "" {
		idleStatus.Right = "Ctrl+C or /quit to exit"
	}

	hotExitEnabled := opts.HotExitEnabled && !opts.Headless && opts.WorkDir != ""
	var draftDir string
	if hotExitEnabled {
		if dir, err := resolveTUIDraftDir(); err == nil {
			draftDir = dir
		}
	}

	m := &model{
		opts:                  opts,
		app:                   app,
		term:                  term,
		th:                    th,
		welcome:               welcome,
		openResponseIdx:       -1,
		cardByID:              make(map[string]*toolCard),
		input:                 ti,
		viewport:              vp,
		spin:                  newWorkingSpinner(th),
		status:                idleStatus,
		idleStatus:            idleStatus,
		suggestionIdx:         -1,
		history:               newInputHistory(),
		followBottom:          true,
		showThinking:          opts.ShowThinking,
		pastes:                newPasteStore(),
		mouseEnabled:          mouseDefaultOn(opts),
		mouseWanted:           fullscreenMouseWanted(opts),
		inline:                opts.Inline,
		inlineBootPending:     opts.Inline,
		osc52Out:              io.Discard,
		getenv:                os.Getenv,
		localCopy:             clipboard.Copy,
		execSudoUpdateFn:      defaultExecSudoUpdateCmd,
		notifyDaemonUpdatedFn: defaultNotifyDaemonUpdated,
		hotExitEnabled:        hotExitEnabled,
		draftDir:              draftDir,
		draftIO:               &tuiDraftIO{},
	}
	// Focus after the textarea is stored on the model. Focus records a pointer
	// to FocusedStyle; focusing the local copy would leave rendering reading
	// styles that setTheme never updates, so a live theme switch would keep
	// the old prompt color.
	m.input.Focus()
	m.syncInputPrompt(idleStatus.Mode)

	// Seed initial scrollback (e.g. from --resume) so the user can see the
	// prior conversation immediately, not just have it silently in context.
	for _, entry := range opts.InitialScrollback {
		if entry.Plan != nil && entry.Role != ui.ScrollbackUser {
			m.addPlanCardBlock(entry.Plan)
			continue
		}
		m.addBlock(scrollbackRoleToRole(entry.Role), entry.Text)
	}
	if len(opts.InitialScrollback) > 0 {
		m.viewport.SetContent(m.renderScrollback(m.wrapWidth()))
		m.viewport.GotoBottom()
	}

	return m
}

// applyInputTheme restyles the chat input box for th: a colored background on
// color themes, or reverse-video on greyscale (no color codes). It gives the
// typing zone a visible affordance, like Gemini CLI's grey input area.
func applyInputTheme(ti *textarea.Model, th theme.Theme) {
	if th.Colored {
		inputBg := lipgloss.NewStyle().Background(th.InputBg)
		ti.FocusedStyle.Base = inputBg
		ti.FocusedStyle.Text = inputBg
		ti.FocusedStyle.CursorLine = inputBg
		ti.FocusedStyle.Prompt = inputBg.Foreground(th.Accent.GetForeground())
		ti.FocusedStyle.Placeholder = inputBg.Faint(true)
		ti.Cursor.Style = lipgloss.NewStyle()
		return
	}
	rev := lipgloss.NewStyle().Reverse(true)
	ti.FocusedStyle.Base = rev
	ti.FocusedStyle.Text = rev
	ti.FocusedStyle.CursorLine = rev
	ti.FocusedStyle.Prompt = rev
	ti.FocusedStyle.Placeholder = rev.Faint(true)
	// The cursor block is drawn in reverse video, which is a no-op on a bar
	// that is already reversed; an underline keeps it visible.
	ti.Cursor.Style = lipgloss.NewStyle().Underline(true)
}

// setTheme switches the live UI theme by name ("default"|"greyscale") and
// re-derives the cached input/spinner/welcome styling, then repaints. The name
// is an explicit in-session choice, so NO_COLOR (a startup-only signal) is not
// re-applied here.
func (m *model) setTheme(name string) {
	m.th = theme.Resolve(name, false)
	applyInputTheme(&m.input, m.th)
	// Restyle the live spinner. Replacing it assigns a new ID, and the
	// in-flight TickMsg is dropped, so the working indicator freezes until
	// the next turn.
	m.spin.Style = m.th.Accent
	m.welcome = welcomeText(m.opts, m.th)
	m.syncViewportContent()
}

func (m *model) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink}
	if m.opts.NeedsOnboarding {
		m.openOnboarding()
		if m.inline {
			m.inlineAlt = true
			cmds = append(cmds, tea.EnterAltScreen)
		}
		return tea.Batch(cmds...)
	}
	if !m.opts.ToolkitChecklistDismissed {
		cmds = append(cmds, runToolkitScanCmd(m.app))
	}
	cmds = append(cmds, runUpdateCheckCmd(m.app))
	return tea.Batch(cmds...)
}

// beginQuit marks the session as quitting, captures the goodbye summary (so the
// Terminal can print it after teardown), and returns the quit command. Calling
// it more than once keeps the first captured summary.
func (m *model) beginQuit() tea.Cmd {
	m.cancelBtw(false)
	if !m.quitting {
		m.quitting = true
		m.exitSummary = m.renderExitSummary()
	}
	if m.inline {
		m.inlineQuit = true
		if m.printInFlight {
			return nil
		}
		return m.flushInlineAndQuit()
	}
	if m.usedInline {
		return m.flushScrollbackAndQuit()
	}
	return tea.Quit
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if printed, ok := msg.(inlinePrintedMsg); ok {
		next, cmd := m.handleInlinePrinted(printed)
		updated, ok := next.(*model)
		if !ok {
			return next, cmd
		}
		return updated, tea.Batch(cmd, updated.maybeOpenCopyTip())
	}
	wasOverlay := m.hasOverlay()
	wasInline := m.inline
	next, cmd := m.update(msg)
	updated, ok := next.(*model)
	if !ok {
		return next, cmd
	}
	extra := updated.screenFollowUp(wasInline, wasOverlay)
	draftCmd := updated.trackDraftChange()
	return updated, tea.Batch(cmd, extra, updated.maybeOpenCopyTip(), draftCmd)
}

func (m *model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case sshCopyTipSavedMsg:
		return m, nil
	case screenLayoutSavedMsg:
		return m, m.handleScreenLayoutSaved(msg)
	case draftTickMsg:
		return m, m.handleDraftTick(msg)
	case draftSavedMsg:
		return m, nil
	}
	if m.hasOverlay() {
		if m.sel.dragging {
			// The overlay swallows the release, so the drag could never end.
			m.clearSelection()
			m.refreshSelection()
			m.followBottom = m.viewport.AtBottom()
		}
		return m.updateOverlay(msg)
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		return m.handleWindowSize(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case selectionScrollTickMsg:
		return m, m.handleSelectionScrollTick(msg)
	case tea.KeyMsg:
		return m.handleKey(msg)
	case toolkitScanMsg:
		if msg.report != "" {
			m.addBlock(roleInfo, msg.report+"\n\n/toolkit to re-run")
			m.syncViewportContent()
			// The checklist is first-run-only: record that it has been shown so
			// later launches skip it. Best-effort — a settings write failure is
			// not worth interrupting startup over.
			if marker, ok := m.app.(ui.ToolkitChecklistMarker); ok {
				_ = marker.MarkToolkitChecklistShown()
			}
		}
		return m, nil
	case updateCheckMsg:
		if msg.banner != "" {
			m.addBlock(roleInfo, msg.banner)
			m.syncViewportContent()
		}
		return m, nil
	case submitMsg:
		return m.handleSubmit(msg)
	case concurrentStreamEventMsg:
		if msg.gen != m.activeStreamGen.Load() {
			return m, nil
		}
		m, cmd := m.handleStream(msg.event)
		return m, tea.Batch(cmd, waitConcurrentStream(msg.ch, msg.gen))
	case sidebarStreamEventMsg:
		return m.handleSidebarStream(msg)
	case btwStreamEventMsg:
		return m.handleBtwStreamEvent(msg)
	case btwStreamDoneMsg:
		return m.handleBtwStreamDone(msg)
	case streamEventMsg:
		return m.handleStreamGen(msg.gen, msg.event)
	case sudoUpdateDoneMsg:
		return m.handleSudoUpdateDone(msg)
	case sudoDaemonNotifiedMsg:
		return m.handleSudoDaemonNotified(msg)
	case turnDrainDoneMsg:
		return m.finishTurnDrain(msg)
	case clipboardResultMsg:
		return m, m.handleClipboardResult(msg)
	case thinkingSavedMsg:
		m.showErrorBlock(msg.err)
		return m, nil
	case requestDebugExportedMsg:
		if msg.err != nil {
			m.showErrorBlock(msg.err)
			return m, nil
		}
		m.addBlock(roleInfo, "Wrote last request to "+msg.path)
		return m, nil
	case themeCycledMsg:
		if msg.err != nil {
			m.showErrorBlock(msg.err)
			return m, nil
		}
		m.addBlock(roleInfo, "Theme → "+msg.name+" (Alt+T).")
		m.setTheme(msg.name)
		return m, nil
	case reasoningCycledMsg:
		if msg.err != nil {
			m.showErrorBlock(msg.err)
			return m, nil
		}
		m.addBlock(roleInfo, msg.desc)
		return m, nil
	case yoloToggledMsg:
		if msg.err != nil {
			m.showErrorBlock(msg.err)
			return m, nil
		}
		m.addBlock(roleInfo, yoloToggleText(msg.mode, msg.yolo))
		return m, nil
	case statusMsg:
		m.status = msg.status
		m.idleStatus = msg.status
		if msg.status.Mode != "" {
			m.syncInputPrompt(msg.status.Mode)
		}
		return m, nil
	case spinner.TickMsg:
		// Keep the working indicator animating for the whole busy period; the
		// chain self-perpetuates via spinner.Update and dies once idle. Each tick
		// also advances the spinner's gradient color (no-op on greyscale).
		if !m.busy && !m.btwRunning() {
			return m, nil
		}
		applySpinnerColor(&m.spin, m.th)
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		// A running tool card embeds the spinner in its header (inside the
		// viewport), so re-render the scrollback each tick to animate it.
		hasRunning := false
		if m.activeCard != nil && m.activeCard.phase == toolRunning {
			hasRunning = true
		} else {
			for _, c := range m.cardByID {
				if c.phase == toolRunning {
					hasRunning = true
					break
				}
			}
		}
		if hasRunning {
			m.syncViewportContent()
		}
		return m, cmd
	case tea.QuitMsg:
		return m, m.beginQuit()
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.syncInputLayout()
	return m, cmd
}

func (m *model) handleWindowSize(msg tea.WindowSizeMsg) (tea.Model, tea.Cmd) {
	m.width = msg.Width
	m.height = msg.Height
	m.viewport.Width = max(msg.Width-2, 1)
	m.viewport.Height = m.bodyHeight()
	m.syncInputLayout()
	// A width change rewraps every row, so selection coordinates are stale.
	m.clearSelection()
	m.syncViewportContent()
	if m.inlineBootPending && !m.hasOverlay() {
		return m, m.beginInlineSession()
	}
	return m, nil
}
