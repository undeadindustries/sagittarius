package bubbletea

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/clipboard"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/bgprocdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modelpickdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modelsdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modesdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/onboardingdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/overlay"
	"github.com/undeadindustries/sagittarius/internal/ui/providersdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/screendialog"
	"github.com/undeadindustries/sagittarius/internal/ui/sessionpickdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/systempromptdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
	"github.com/undeadindustries/sagittarius/internal/ui/toolsdialog"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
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

type streamEventMsg struct {
	gen   uint64
	event ui.StreamEvent
}

// turnDrainDoneMsg signals that a force-abandoned stream channel has drained so
// a new turn may start on the shared Runner. stalled reports that the drain gave
// up rather than seeing the channel close, so the producer is still running.
type turnDrainDoneMsg struct{ stalled bool }

// abandonDrainTimeout bounds how long a force-abandoned stream is drained before
// the composer is released regardless. A turn goroutine wedged in a tool call
// never closes its channel, which used to hold turnInFlight forever and leave a
// session that looks idle but rejects every message with no way out. Releasing
// early is safe because Runner.RunTurn's turnActive compare-and-swap is the
// authoritative overlap guard: a real overlap returns a recoverable error
// instead of corrupting history.
const abandonDrainTimeout = 3 * time.Second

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

// hasOverlay reports whether any modal dialog is currently active.
func (m *model) hasOverlay() bool {
	return m.onboardingOverlay != nil || m.overlay != nil ||
		m.modelsOverlay != nil || m.modelPickOverlay != nil || m.modesOverlay != nil ||
		m.subagentsOverlay != nil ||
		m.systemPromptOverlay != nil || m.mcpOverlay != nil || m.toolsOverlay != nil ||
		m.bgProcOverlay != nil || m.settingsOverlay != nil || m.sessionPickOverlay != nil ||
		m.screenOverlay != nil
}

// maxVisibleSuggestions caps the inline suggestion list height.
const maxVisibleSuggestions = 8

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
	m.confirmChoice = 0
	m.confirmOneShot = false
	m.status.Left = ""
	if m.activeCard != nil && m.activeCard.phase == toolConfirming {
		if m.activeCard.toolName == wireContinueAgent {
			// continue_agent is a runner prompt, not a tool: no Start/Result
			// follows, so settle now or the card sticks on "Running…".
			m.settleContinueCard(d)
		} else {
			// Denials surface as an error result from the scheduler; for an
			// approval the card resumes running until output/result arrive.
			m.activeCard.phase = toolRunning
			m.activeCard.body = ""
			m.activeCard.diff = ""
		}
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
	if m.confirmReply == nil && m.askReply == nil {
		return
	}
	m.confirmReply = nil
	m.confirmChoice = 0
	m.confirmOneShot = false
	m.askReply = nil
	m.askChoice = 0
	m.askOtherMode = false
	m.status.Left = ""
	if c := m.activeCard; c != nil {
		switch {
		case c.phase == toolConfirming && c.toolName == wireContinueAgent:
			m.settleContinueCard(ev.ResolvedDecision)
		case c.phase == toolConfirming || c.phase == toolAsking:
			c.phase = toolRunning
			c.body = ""
			c.diff = ""
		}
	}
	if ev.Text != "" {
		m.addBlock(roleInfo, ev.Text)
	}
	m.setWorkingLabel(m.busyLabel())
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
	m.askChoice = 0
	m.askOtherMode = false
	if m.status.Left == "answer question" {
		m.status.Left = ""
	}
}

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
	return l == "/goal pause" || l == "/goal status" || l == "/stats" ||
		l == "/grill pause" || l == "/grill status" ||
		l == "/constraints list" ||
		// Reading the scratchpad mid-turn is the point: it shows what the model
		// is currently holding on to. Clearing it mid-turn is not, so only the
		// read is admitted.
		l == "/scratchpad" || l == "/scratchpad show" ||
		l == "/chat debug" ||
		l == "/copy btw" ||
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

// cancelTurn aborts the in-flight turn (the stream will close with an error /
// done event) and notes it in the scrollback. The spinner keeps running with
// a "Canceling…" label until StreamDone drains or the user force-abandons.
func (m *model) cancelTurn() {
	if m.sidebarCancel != nil {
		m.sidebarCancel()
		m.sidebarCancel = nil
	}
	if m.turnCancel == nil {
		return
	}
	m.turnCancel()
	m.turnCancel = nil
	m.turnCanceled = true
	m.setWorkingLabel("Canceling…")
	m.addBlock(roleInfo, "Turn canceled.")
}

// forceAbandonTurn immediately restores the idle UI state when the user presses
// Esc a second time while waiting for a canceled turn to drain. The stream
// channel is detached and drained asynchronously so its writer goroutine can
// unblock without leaking; turnInFlight stays true until that drain completes.
func (m *model) forceAbandonTurn() tea.Cmd {
	if m.sidebarCancel != nil {
		m.sidebarCancel()
		m.sidebarCancel = nil
	}
	m.busy = false
	m.runningTool = ""
	m.turnCanceled = false
	m.turnStart = time.Time{}
	m.syncViewportContent()
	m.status = m.idleStatus
	// Invalidate any streamEventMsg already queued in the Bubble Tea loop.
	m.activeStreamGen.Add(1)
	if len(m.queue) > 0 {
		m.queue = nil
		m.addBlock(roleInfo, "Queued messages discarded after force stop.")
	}
	m.addBlock(roleInfo, "Stopped waiting for the turn.")
	ch := m.stream
	m.stream = nil
	if ch == nil {
		m.turnInFlight = false
		return nil
	}
	return drainStreamCmd(ch)
}

// finishTurnDrain releases the composer once a force-abandoned stream has
// drained. A stalled drain says so plainly: the previous turn is still holding
// the Runner, so the next message may bounce until its tool call unwinds. The
// flag is cleared either way — an honest, self-clearing error beats a session
// that silently refuses every message.
func (m *model) finishTurnDrain(msg turnDrainDoneMsg) (tea.Model, tea.Cmd) {
	m.turnInFlight = false
	if msg.stalled {
		m.addBlock(roleInfo, "The stopped turn is still finishing a tool call. Your next message may report \"a turn is already in progress\" until it unwinds.")
	}
	return m, nil
}

// clearTurn releases the per-turn cancel function and resets the elapsed clock
// without emitting a cancellation notice (used on normal turn completion).
func (m *model) clearTurn() {
	if m.turnCancel != nil {
		m.turnCancel()
		m.turnCancel = nil
	}
	m.turnCanceled = false
	m.turnStart = time.Time{}
}

// workingDisplayLabel augments the working/thinking label with an elapsed timer
// and a contextual hint: "esc to cancel" while running, "esc to force stop"
// while waiting for the canceled turn's goroutine to drain.
func (m *model) workingDisplayLabel() string {
	label := m.workingLabel
	if reconn := m.remoteReconnectingLabel(); reconn != "" {
		label = reconn
	}
	if m.turnStart.IsZero() {
		return label
	}
	secs := int(time.Since(m.turnStart).Seconds())
	hint := "esc to cancel"
	if m.turnCanceled {
		hint = "esc to force stop"
	}
	return fmt.Sprintf("%s (%ds · %s)", label, secs, hint)
}

func (m *model) handleSubmit(msg submitMsg) (tea.Model, tea.Cmd) {
	if msg.line == "" {
		return m, nil
	}
	if m.turnInFlight {
		m.addBlock(roleInfo, "Wait for the previous turn to finish before submitting.")
		return m, nil
	}

	m.history.record(msg.line)
	m.followBottom = true
	m.addBlock(roleUser, msg.display)
	m.busy = true
	m.turnInFlight = true
	m.streamGen++
	m.activeStreamGen.Store(m.streamGen)
	m.setWorkingLabel(m.busyLabel())

	base := m.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	m.turnCancel = cancel
	m.turnStart = time.Now()

	events, err := m.app.HandleInput(ctx, msg.line)
	if err != nil {
		m.clearTurn()
		m.busy = false
		m.turnInFlight = false
		m.syncViewportContent()
		m.status = m.idleStatus
		m.showErrorBlock(err)
		return m, nil
	}
	m.stream = events
	gen := m.activeStreamGen.Load()
	return m, tea.Batch(waitStream(events, gen), m.spin.Tick)
}

// handleStream applies ev to the current turn. Tests call this directly; live
// events arrive via handleStreamGen with an explicit generation tag.
func (m *model) handleStream(ev ui.StreamEvent) (tea.Model, tea.Cmd) {
	return m.handleStreamGen(m.activeStreamGen.Load(), ev)
}

func (m *model) handleStreamGen(gen uint64, ev ui.StreamEvent) (tea.Model, tea.Cmd) {
	if gen != m.activeStreamGen.Load() {
		return m, nil
	}
	var clearCmd tea.Cmd
	switch ev.Type {
	case ui.StreamTextDelta:
		// Response text streams in the scrollback; keep the working indicator
		// visible whenever busy so gaps before tool calls still show activity.
		m.addResponseDelta(ev.Text)
	case ui.StreamReasoningDelta:
		// Reasoning ("thinking") streams into the dedicated box, never the
		// scrollback. Accumulate even when hidden so toggling on mid-turn shows
		// the thoughts so far. The buffer is cleared when the model stops
		// reasoning for a step — at the first tool start or answer-text delta
		// (see startToolCard/addResponseDelta) — and again at StreamDone.
		wasVisible := m.thinkingBoxVisible()
		m.thinking += ev.Text
		nextLabel := m.busyLabel()
		if nextLabel != m.workingLabel || m.thinkingBoxVisible() != wasVisible {
			m.setWorkingLabel(nextLabel)
		}
	case ui.StreamInfo:
		m.addBlock(roleInfo, ev.Text)
	case ui.StreamThinkingBudget:
		// The reasoning this interrupted is still buffered, and the buffer is
		// what makes busyLabel() say "Thinking…" and keeps the thinking box on
		// screen. Retire it, or the display contradicts the notice we are about
		// to print.
		m.thinking = ""
		m.addBlock(roleInfo, ev.Text)
		m.setWorkingLabel(m.busyLabel())
	case ui.StreamClearScrollback:
		m.clearScrollbackBlocks()
	case ui.StreamScrollback:
		if ev.Plan != nil && ev.ScrollbackRole != ui.ScrollbackUser {
			m.addPlanCardBlock(ev.Plan)
		} else {
			m.addBlock(scrollbackRoleToRole(ev.ScrollbackRole), ev.Text)
		}
	case ui.StreamCopyToClipboard:
		cmd := m.copyToClipboard(ev.Text)
		if m.stream != nil {
			return m, tea.Batch(cmd, waitStream(m.stream, gen))
		}
		return m, cmd
	case ui.StreamSetTheme:
		m.setTheme(ev.Text)
	case ui.StreamSetMouse:
		cmd := m.applyMouseMode(ev.Text)
		if m.stream != nil {
			return m, tea.Batch(cmd, waitStream(m.stream, gen))
		}
		return m, cmd
	case ui.StreamSetScreen:
		cmd := m.applyScreenMode(ev.Text)
		if m.stream != nil {
			return m, tea.Batch(cmd, waitStream(m.stream, gen))
		}
		return m, cmd
	case ui.StreamQuit:
		m.busy = false
		m.syncViewportContent()
		return m, m.beginQuit()
	case ui.StreamOpenDialog:
		if cmd := m.openDialog(ev.Dialog); cmd != nil {
			if m.stream != nil {
				return m, tea.Batch(cmd, waitStream(m.stream, gen))
			}
			return m, cmd
		}
	case ui.StreamToolStart:
		m.startToolCard(ev)
		m.runningTool = ev.ToolName
		m.setWorkingLabel(m.busyLabel())
	case ui.StreamToolOutput:
		if c := m.toolCardFor(ev); c != nil {
			c.body = ev.Text
			m.syncViewportContent()
		}
	case ui.StreamToolConfirm:
		c := m.toolCardFor(ev)
		if c == nil {
			m.startToolCard(ev)
			c = m.toolCardFor(ev)
		}
		if c != nil {
			c.phase = toolConfirming
			c.diff = ev.Diff
			c.body = ev.Text
		}
		m.confirmReply = ev.ConfirmReply
		m.confirmChoice = 0
		m.confirmOneShot = ev.OneShotOnly
		// Keep the confirming card pinned in view; the spinner gives way to the
		// card's own '?' icon and inline menu.
		m.syncViewportContent()
		m.status.Left = "confirm tool"
		m.followBottom = true
		m.syncViewportContent()
	case ui.StreamAskUser:
		if c := m.toolCardFor(ev); c != nil {
			c.phase = toolAsking
			c.askQuestion = ev.AskQuestion
			c.askOptions = ev.AskOptions
			c.askRecommended = ev.AskRecommended
		}
		m.askReply = ev.AskReply
		m.askChoice = ev.AskRecommended
		m.askOtherMode = false
		m.syncViewportContent()
		m.status.Left = "answer question"
		m.followBottom = true
		m.syncViewportContent()
	case ui.StreamPromptResolved:
		m.dismissResolvedPrompt(ev)
	case ui.StreamPlanReady:
		if ev.Plan != nil {
			cardCopy := *ev.Plan
			c := m.toolCardFor(ev)
			if c == nil {
				m.startToolCard(ev)
				c = m.toolCardFor(ev)
			}
			if c != nil {
				c.planCard = &cardCopy
				c.displayName = "Plan"
				c.summary = cardCopy.Path
				c.phase = toolSuccess
			}
			m.syncViewportContent()
		}
	case ui.StreamToolResult:
		if c := m.toolCardFor(ev); c != nil {
			if c.planCard == nil || ev.IsError {
				if ev.IsError {
					c.body = appendSudoPermissionTip(ev.Text, m.status.RunAsUser, m.isRemoteWorkspace())
				} else {
					c.body = ev.Text
				}
			}
			c.exitCode = ev.ExitCode
			if ev.IsError {
				c.phase = toolError
			} else {
				c.phase = toolSuccess
			}
		}
		m.activeCard = nil
		m.runningTool = ""
		if ev.ToolCallID == m.ptyToolCallID || isBangCallID(ev.ToolCallID) {
			clearCmd = m.clearPtyFocus()
		}
		m.syncViewportContent()
		// Tool finished; the model will be queried again next.
		m.setWorkingLabel(m.busyLabel())
	case ui.StreamError:
		var errText string
		if ev.Err != nil {
			errText = ev.Err.Error()
		} else {
			errText = ev.Text
		}
		if errText != "" {
			m.addBlock(roleError, appendSudoPermissionTip(errText, m.status.RunAsUser, m.isRemoteWorkspace()))
		}
		m.activeCard = nil
		m.runningTool = ""
		m.clearAskState()
		clearCmd = m.clearPtyFocus()
		m.syncViewportContent()
	case ui.StreamExecSudoUpdate:
		m.confirmReply = nil
		m.confirmChoice = 0
		m.confirmOneShot = false
		m.status.Left = ""
		m.sudoUpdateInFlight = true
		m.busy = true
		if c := m.toolCardFor(ev); c != nil {
			c.phase = toolRunning
			c.body = "Running sudo update in terminal…"
			m.sudoUpdateCard = c
		} else {
			m.sudoUpdateCard = m.activeCard
		}
		m.syncViewportContent()
		execCmd := m.execSudoUpdate(ev.Text, ev.UpdateVersion)
		if m.stream != nil {
			return m, tea.Batch(execCmd, waitStream(m.stream, gen))
		}
		return m, execCmd
	case ui.StreamDone:
		m.turnInFlight = false
		m.runningTool = ""
		m.thinking = ""
		m.clearAskState()
		clearCmd = m.clearPtyFocus()
		m.clearTurn()
		m.closeResponse()
		m.copyHint = lastResponseCopyHint(m.blocks)
		m.refreshIdleStatus()
		m.stream = nil
		if m.sudoUpdateInFlight {
			m.syncViewportContent()
			return m, clearCmd
		}
		m.busy = false
		m.activeCard = nil
		m.syncViewportContent()
		m.status = m.idleStatus
		// Submit any messages the user queued while this turn was running.
		if cmd := m.flushQueue(); cmd != nil {
			if clearCmd != nil {
				return m, tea.Batch(clearCmd, cmd)
			}
			return m, cmd
		}
		return m, clearCmd
	}
	if m.stream != nil {
		if clearCmd != nil {
			return m, tea.Batch(clearCmd, waitStream(m.stream, gen))
		}
		return m, waitStream(m.stream, gen)
	}
	return m, clearCmd
}

// refreshIdleStatus pulls the latest status bar from the app when it exposes
// one, so the footer reflects mid-session changes (e.g. interaction mode and
// model after /mode or Ctrl+Shift+M) instead of the value captured at startup.
// Apps that do not expose Status keep the original idle status.
func (m *model) refreshIdleStatus() {
	provider, ok := m.app.(interface{ Status() ui.StatusBar })
	if !ok {
		return
	}
	s := provider.Status()
	if s.Left == "" && s.Right == "" && s.RunAsUser == "" {
		return
	}
	if s.Right == "" {
		s.Right = m.idleStatus.Right
	}
	m.idleStatus = s
	m.syncInputPrompt(s.Mode)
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
	inputPlaceholderIdle = "Type a message"
	inputPlaceholderBusy = "Queue a message"
	inputPlaceholderWait = "Ask a question while waiting"
)

// syncInputPlaceholder keeps the composer placeholder in step with the turn
// state so an editable input during a running turn does not look idle.
func (m *model) syncInputPlaceholder() {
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
	if mode == "" {
		mode = "agent"
	}
	return strings.ToUpper(mode[:1]) + mode[1:] + "> "
}

// addBlock appends a discrete (non-streaming) scrollback block and closes any
// open assistant response so the next text delta starts a fresh block.
// scrollbackRoleToRole maps a ui-level restored-block role onto the internal
// scrollRole used by the renderer.
func scrollbackRoleToRole(r ui.ScrollbackRole) scrollRole {
	switch r {
	case ui.ScrollbackUser:
		return roleUser
	case ui.ScrollbackAssistant:
		return roleResponse
	default:
		return roleInfo
	}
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

// streamContext returns the live turn context, falling back to a background
// context when the model has not captured one yet.
func (m *model) streamContext() context.Context {
	if m.ctx != nil {
		return m.ctx
	}
	return context.Background()
}

// startAppStream wires an app capability that returns a stream of events
// (mode/model switches) into the busy state with the given status label. An
// error is shown as an error block without entering the busy state.
func (m *model) startAppStream(events <-chan ui.StreamEvent, err error, statusLeft string) (tea.Model, tea.Cmd) {
	if err != nil {
		m.showErrorBlock(err)
		return m, nil
	}
	if events == nil {
		return m, nil
	}
	m.busy = true
	m.status.Left = statusLeft
	m.stream = events
	m.streamGen++
	m.activeStreamGen.Store(m.streamGen)
	return m, waitStream(events, m.activeStreamGen.Load())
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
		if blk.role == roleUser && i > 0 {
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
	return role == roleUser || role == roleResponse || role == roleInfo || role == roleError
}

// roleStyle returns the prefix glyph plus the prefix and body styles for a role.
func (m *model) roleStyle(role scrollRole) (glyph string, prefix, body lipgloss.Style) {
	switch role {
	case roleUser:
		return "You › ", m.th.Accent, m.th.UserBody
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

func waitStream(events <-chan ui.StreamEvent, gen uint64) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-events
		if !ok {
			return streamEventMsg{gen: gen, event: ui.StreamEvent{Type: ui.StreamDone}}
		}
		return streamEventMsg{gen: gen, event: ev}
	}
}

type concurrentStreamEventMsg struct {
	gen   uint64
	event ui.StreamEvent
	ch    <-chan ui.StreamEvent
}

type sidebarStreamEventMsg struct {
	event ui.StreamEvent
	ch    <-chan ui.StreamEvent
	done  bool
}

func waitSidebarStream(events <-chan ui.StreamEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-events
		if !ok {
			return sidebarStreamEventMsg{done: true}
		}
		if ev.Type == ui.StreamDone {
			return sidebarStreamEventMsg{event: ev, done: true}
		}
		return sidebarStreamEventMsg{event: ev, ch: events}
	}
}

func waitConcurrentStream(events <-chan ui.StreamEvent, gen uint64) tea.Cmd {
	return func() tea.Msg {
		for ev := range events {
			if ev.Type == ui.StreamDone {
				continue
			}
			return concurrentStreamEventMsg{gen: gen, event: ev, ch: events}
		}
		return nil
	}
}

func drainStreamCmd(ch <-chan ui.StreamEvent) tea.Cmd {
	return drainStreamCmdFor(ch, abandonDrainTimeout)
}

// drainStreamCmdFor is drainStreamCmd with an injectable deadline so tests need
// not sleep for the production timeout.
func drainStreamCmdFor(ch <-chan ui.StreamEvent, timeout time.Duration) tea.Cmd {
	return func() tea.Msg {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					return turnDrainDoneMsg{}
				}
			case <-timer.C:
				// Keep consuming in the background so the wedged producer can
				// still make progress if its tool call ever unwinds; the
				// goroutine ends when the channel closes.
				go func() {
					for range ch {
					}
				}()
				return turnDrainDoneMsg{stalled: true}
			}
		}
	}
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

type taskGroupBlock struct {
	tasks       []*toolCard
	selectedIdx int
}

func (m *model) lastTaskGroup() *taskGroupBlock {
	if len(m.blocks) == 0 {
		return nil
	}
	last := m.blocks[len(m.blocks)-1]
	if last.role == roleTaskGroup {
		return last.taskGroup
	}
	return nil
}

func (m *model) handleTaskGroupKey(msg string) bool {
	tg := m.lastTaskGroup()
	if tg == nil || len(tg.tasks) == 0 {
		return false
	}

	switch msg {
	case "up":
		if tg.selectedIdx <= 0 {
			tg.selectedIdx = len(tg.tasks) - 1
		} else {
			tg.selectedIdx--
		}
		m.syncViewportContent()
		return true
	case "down":
		if tg.selectedIdx < 0 || tg.selectedIdx >= len(tg.tasks)-1 {
			tg.selectedIdx = 0
		} else {
			tg.selectedIdx++
		}
		m.syncViewportContent()
		return true
	case "enter":
		tg.selectedIdx = -1
		m.syncViewportContent()
		return true
	case "ctrl+x":
		// Per-child cancel (AD-154): only with an explicit selection, so an
		// accidental keypress cannot kill a child. The card body acknowledges
		// immediately; the result event settles the card when the child stops.
		if tg.selectedIdx < 0 || tg.selectedIdx >= len(tg.tasks) {
			return true
		}
		card := tg.tasks[tg.selectedIdx]
		if card.phase != toolRunning {
			return true
		}
		if sc, ok := m.app.(ui.SubagentCanceller); ok && sc.CancelSubagent(card.callID) {
			card.body = "Canceling…"
			m.syncViewportContent()
		}
		return true
	}
	return false
}
