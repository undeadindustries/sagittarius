package bubbletea

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/undeadindustries/sagittarius/internal/ui"
)

type btwRecordingApp struct {
	recordingApp
	mu        sync.Mutex
	questions []string
	ctxs      []context.Context
	askFn     func(ctx context.Context, question string) (<-chan ui.StreamEvent, error)
}

func (a *btwRecordingApp) AskBtw(ctx context.Context, question string) (<-chan ui.StreamEvent, error) {
	a.mu.Lock()
	a.questions = append(a.questions, question)
	a.ctxs = append(a.ctxs, ctx)
	fn := a.askFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, question)
	}
	ch := make(chan ui.StreamEvent, 2)
	ch <- ui.StreamEvent{Type: ui.StreamTextDelta, Text: "Answer to " + question}
	ch <- ui.StreamEvent{Type: ui.StreamDone}
	close(ch)
	return ch, nil
}

func newBtwTestModel(app ui.App, w, h int) *model {
	m := newModel(ui.Options{NoColor: true}, app, nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func driveBtwCmd(m *model, cmd tea.Cmd) {
	for cmd != nil {
		msg := cmd()
		if msg == nil {
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			var next tea.Cmd
			for _, sub := range batch {
				if sub == nil {
					continue
				}
				subMsg := sub()
				switch typed := subMsg.(type) {
				case btwStreamEventMsg:
					_, next = m.handleBtwStreamEvent(typed)
				case btwStreamDoneMsg:
					_, next = m.handleBtwStreamDone(typed)
				}
			}
			cmd = next
			continue
		}
		switch typed := msg.(type) {
		case btwStreamEventMsg:
			_, cmd = m.handleBtwStreamEvent(typed)
		case btwStreamDoneMsg:
			_, cmd = m.handleBtwStreamDone(typed)
		default:
			return
		}
	}
}

func TestBtwCardBodyHeightAndViewFits(t *testing.T) {
	t.Parallel()

	var lines []string
	for i := 1; i <= 25; i++ {
		lines = append(lines, fmt.Sprintf("Answer line %02d with some explanatory prose", i))
	}
	longAnswer := strings.Join(lines, "\n")

	for _, tc := range []struct {
		name      string
		width     int
		height    int
		collapsed bool
	}{
		{name: "standard collapsed", width: 80, height: 24, collapsed: true},
		{name: "standard expanded", width: 80, height: 24, collapsed: false},
		{name: "compact expanded", width: 60, height: 18, collapsed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newBtwTestModel(&btwRecordingApp{}, tc.width, tc.height)
			baseBody := m.bodyHeight()

			m.btwEntries = []btwEntry{{
				question:  "How does the scheduler order gates and hooks?",
				answer:    longAnswer,
				collapsed: tc.collapsed,
			}}
			m.btwVisible = true
			m.btwIdx = 0
			m.syncViewportContent()

			cardRows := m.btwCardRows()
			if cardRows <= 0 {
				t.Fatalf("btwCardRows() = %d, want > 0", cardRows)
			}
			renderedCard := m.renderBtwCard()
			actualCardRows := strings.Count(renderedCard, "\n") + 1
			if actualCardRows != cardRows {
				t.Fatalf("rendered card rows = %d, btwCardRows() = %d", actualCardRows, cardRows)
			}
			if gotBody := m.bodyHeight(); gotBody >= baseBody {
				t.Fatalf("bodyHeight() = %d did not shrink below baseline %d", gotBody, baseBody)
			}

			for i, row := range strings.Split(renderedCard, "\n") {
				if w := lipgloss.Width(row); w > m.wrapWidth() {
					t.Fatalf("card line %d width = %d exceeds wrapWidth %d: %q", i, w, m.wrapWidth(), row)
				}
			}

			view := m.View()
			viewLines := strings.Count(view, "\n") + 1
			if viewLines > tc.height {
				t.Fatalf("View() has %d lines, exceeds terminal height %d", viewLines, tc.height)
			}
		})
	}
}

func TestBtwLiveToolsCollapseToSummaryOnDone(t *testing.T) {
	t.Parallel()

	ch := make(chan ui.StreamEvent, 8)
	app := &btwRecordingApp{
		askFn: func(_ context.Context, _ string) (<-chan ui.StreamEvent, error) {
			return ch, nil
		},
	}
	m := newBtwTestModel(app, 80, 30)
	initialBlocks := len(m.blocks)

	m.input.SetValue("/btw where is Scheduler defined?")
	_, cmd := m.handleEnter()
	if cmd == nil {
		t.Fatal("expected startBtwCmd")
	}

	// Send tool starts and results while running.
	ch <- ui.StreamEvent{Type: ui.StreamToolStart, ToolCallID: "c1", ToolName: "read_file", Text: "internal/tools/scheduler.go"}
	ch <- ui.StreamEvent{Type: ui.StreamToolResult, ToolCallID: "c1", ToolName: "read_file"}
	ch <- ui.StreamEvent{Type: ui.StreamToolStart, ToolCallID: "c2", ToolName: "run_shell_command", Text: "git status"}
	ch <- ui.StreamEvent{Type: ui.StreamToolResult, ToolCallID: "c2", ToolName: "run_shell_command", IsError: true}
	ch <- ui.StreamEvent{Type: ui.StreamToolStart, ToolCallID: "c3", ToolName: "read_file", Text: "internal/agent/btw.go"}

	// Step through the 5 queued events without closing ch yet.
	for i := 0; i < 5; i++ {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub == nil {
					continue
				}
				if ev, ok := sub().(btwStreamEventMsg); ok {
					_, cmd = m.handleBtwStreamEvent(ev)
				}
			}
		} else if ev, ok := msg.(btwStreamEventMsg); ok {
			_, cmd = m.handleBtwStreamEvent(ev)
		} else {
			t.Fatalf("step %d: unexpected msg %T", i, msg)
		}
	}

	runningCard := ansi.Strip(m.renderBtwCard())
	for _, want := range []string{"✓ read_file", "✗ run_shell_command", "⋯ read_file"} {
		if !strings.Contains(runningCard, want) {
			t.Fatalf("running card missing %q:\n%s", want, runningCard)
		}
	}

	// Complete the third tool, stream an answer, and finish.
	ch <- ui.StreamEvent{Type: ui.StreamToolResult, ToolCallID: "c3", ToolName: "read_file"}
	ch <- ui.StreamEvent{Type: ui.StreamTextDelta, Text: "**Scheduler** is in `internal/tools/scheduler.go`."}
	ch <- ui.StreamEvent{Type: ui.StreamDone}
	close(ch)
	driveBtwCmd(m, cmd)

	doneCard := ansi.Strip(m.renderBtwCard())
	wantSummary := "Called 3 tools (2 read_file, 1 run_shell_command)"
	if !strings.Contains(doneCard, wantSummary) {
		t.Fatalf("finished card missing %q:\n%s", wantSummary, doneCard)
	}
	if !strings.Contains(doneCard, "Scheduler") {
		t.Fatalf("finished card missing answer text:\n%s", doneCard)
	}
	if len(m.blocks) != initialBlocks {
		t.Fatalf("m.blocks grew from %d to %d; /btw must never write to m.blocks", initialBlocks, len(m.blocks))
	}
}

func TestBtwTabExpandCollapseAndScrolling(t *testing.T) {
	t.Parallel()

	var lines []string
	for i := 1; i <= 24; i++ {
		lines = append(lines, fmt.Sprintf("Line %02d of detailed answer", i))
	}
	m := newBtwTestModel(&btwRecordingApp{}, 80, 36)
	m.btwEntries = []btwEntry{{
		question:  "Explain everything",
		answer:    strings.Join(lines, "\n"),
		collapsed: true,
	}}
	m.btwVisible = true
	m.btwIdx = 0
	m.syncViewportContent()

	collapsedCard := ansi.Strip(m.renderBtwCard())
	if !strings.Contains(collapsedCard, "Tab: expand") {
		t.Fatalf("expected Tab: expand hint in collapsed card:\n%s", collapsedCard)
	}

	// Tab expands the card.
	m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.btwEntries[0].collapsed {
		t.Fatal("expected Tab to expand /btw card")
	}

	// Down and PgDn scroll the card without hijacking the main viewport.
	vpBefore := m.viewport.YOffset
	m.handleKey(tea.KeyMsg{Type: tea.KeyDown})
	if m.btwEntries[0].scrollOffset != 1 {
		t.Fatalf("scrollOffset after Down = %d, want 1", m.btwEntries[0].scrollOffset)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyPgDown})
	if m.btwEntries[0].scrollOffset <= 1 {
		t.Fatalf("scrollOffset after PgDn = %d, want > 1", m.btwEntries[0].scrollOffset)
	}
	if m.viewport.YOffset != vpBefore {
		t.Fatalf("main viewport YOffset changed from %d to %d during card scroll", vpBefore, m.viewport.YOffset)
	}

	// PgUp scrolls back to top.
	m.handleKey(tea.KeyMsg{Type: tea.KeyPgUp})
	if m.btwEntries[0].scrollOffset != 0 {
		t.Fatalf("scrollOffset after PgUp = %d, want 0", m.btwEntries[0].scrollOffset)
	}

	// Tab collapses again and resets scrollOffset.
	m.btwEntries[0].scrollOffset = 3
	m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	if !m.btwEntries[0].collapsed || m.btwEntries[0].scrollOffset != 0 {
		t.Fatalf("after second Tab: collapsed=%v scrollOffset=%d, want true/0", m.btwEntries[0].collapsed, m.btwEntries[0].scrollOffset)
	}
}

func TestBtwHistoryCyclingAndBareReopen(t *testing.T) {
	t.Parallel()

	app := &btwRecordingApp{}
	m := newBtwTestModel(app, 80, 30)

	// Bare /btw with no history prints usage.
	m.input.SetValue("/btw")
	m.handleEnter()
	if m.btwVisible {
		t.Fatal("bare /btw with empty history should not show card")
	}
	if len(m.blocks) == 0 || !strings.Contains(m.blocks[len(m.blocks)-1].text, btwUsageMsg) {
		t.Fatalf("expected usage message in blocks, got %+v", m.blocks)
	}

	// Ask two side questions.
	m.input.SetValue("/btw first question")
	_, cmd := m.handleEnter()
	driveBtwCmd(m, cmd)

	m.input.SetValue("/btw second question")
	_, cmd = m.handleEnter()
	driveBtwCmd(m, cmd)

	if len(m.btwEntries) != 2 || m.btwIdx != 1 {
		t.Fatalf("entries=%d idx=%d, want 2/1", len(m.btwEntries), m.btwIdx)
	}
	if card := ansi.Strip(m.renderBtwCard()); !strings.Contains(card, "2/2") {
		t.Fatalf("expected 2/2 history counter:\n%s", card)
	}

	// Left cycles to 1/2, Right returns to 2/2.
	m.handleKey(tea.KeyMsg{Type: tea.KeyLeft})
	if m.btwIdx != 0 {
		t.Fatalf("btwIdx after Left = %d, want 0", m.btwIdx)
	}
	if card := ansi.Strip(m.renderBtwCard()); !strings.Contains(card, "1/2") || !strings.Contains(card, "first question") {
		t.Fatalf("expected first question at 1/2:\n%s", card)
	}

	m.handleKey(tea.KeyMsg{Type: tea.KeyRight})
	if m.btwIdx != 1 {
		t.Fatalf("btwIdx after Right = %d, want 1", m.btwIdx)
	}

	// Esc dismisses finished card when idle.
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.btwVisible {
		t.Fatal("expected Esc to dismiss finished /btw card when idle")
	}

	// Bare /btw reopens the latest entry.
	m.input.SetValue("/btw")
	m.handleEnter()
	if !m.btwVisible || m.btwIdx != 1 {
		t.Fatalf("bare /btw reopen: visible=%v idx=%d, want true/1", m.btwVisible, m.btwIdx)
	}
}

func TestBtwCopyCommand(t *testing.T) {
	t.Parallel()

	var copied string
	m := newBtwTestModel(&btwRecordingApp{}, 80, 30)
	m.localCopy = func(text string) error {
		copied = text
		return nil
	}
	m.btwEntries = []btwEntry{
		{question: "q1", answer: "first answer"},
		{question: "q2", answer: "second answer"},
	}
	m.btwVisible = true
	m.btwIdx = 0

	// Idle /copy btw copies the currently viewed entry (index 0).
	m.input.SetValue("/copy btw")
	_, cmd := m.handleEnter()
	if cmd == nil {
		t.Fatal("expected clipboard copy cmd")
	}
	cmd()
	if copied != "first answer" {
		t.Fatalf("copied = %q, want %q", copied, "first answer")
	}

	// When dismissed and busy, /copy btw copies the most recent non-empty answer.
	m.btwVisible = false
	m.busy = true
	copied = ""
	m.input.SetValue("/copy btw")
	_, cmd = m.handleBusyEnter()
	if cmd == nil {
		t.Fatal("expected clipboard copy cmd while busy")
	}
	cmd()
	if copied != "second answer" {
		t.Fatalf("copied while busy = %q, want %q", copied, "second answer")
	}

	if !isConcurrentSafeSlash("/copy btw") {
		t.Fatal("isConcurrentSafeSlash(/copy btw) = false, want true")
	}
}

func TestBtwEscCancelsOnlyBtwNotMainTurn(t *testing.T) {
	t.Parallel()

	turnCanceled := false
	btwCanceled := false

	m := newBtwTestModel(&btwRecordingApp{}, 80, 30)
	m.busy = true
	m.turnCancel = func() { turnCanceled = true }
	m.btwCancel = func() { btwCanceled = true }
	m.btwEntries = []btwEntry{{question: "quick check", running: true}}
	m.btwVisible = true
	m.btwIdx = 0

	// First Esc cancels ONLY /btw (card remains visible showing "Canceled.").
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if !btwCanceled {
		t.Fatal("expected first Esc to cancel running /btw")
	}
	if turnCanceled {
		t.Fatal("first Esc must NOT cancel the active main turn")
	}
	if m.btwEntries[0].running {
		t.Fatal("expected /btw entry to be marked not running after cancel")
	}
	if !m.btwVisible {
		t.Fatal("expected /btw card to stay visible after canceling running /btw")
	}

	// Second Esc dismisses the now-finished /btw card without canceling main turn.
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.btwVisible {
		t.Fatal("expected second Esc to dismiss finished /btw card while busy")
	}
	if turnCanceled {
		t.Fatal("second Esc dismissing /btw card must NOT cancel the active main turn")
	}

	// Third Esc (now /btw is dismissed, main turn still busy) cancels main turn.
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if !turnCanceled {
		t.Fatal("expected third Esc to cancel active main turn once /btw is dismissed")
	}
}

func TestBtwEscDismissesFinishedCardWhileBusyWithoutCancelingMainTurn(t *testing.T) {
	t.Parallel()

	turnCanceled := false
	sidebarCanceled := false

	m := newBtwTestModel(&btwRecordingApp{}, 80, 30)
	m.busy = true
	m.turnCancel = func() { turnCanceled = true }
	m.sidebarCancel = func() { sidebarCanceled = true }
	m.btwCancel = nil
	m.btwEntries = []btwEntry{{question: "finished check", answer: "all good", running: false}}
	m.btwVisible = true
	m.btwIdx = 0

	// First Esc dismisses the finished /btw card without canceling main turn or sidebar.
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.btwVisible {
		t.Fatal("expected first Esc to dismiss finished /btw card while busy")
	}
	if sidebarCanceled {
		t.Fatal("first Esc dismissing /btw card must NOT cancel sidebar")
	}
	if turnCanceled {
		t.Fatal("first Esc dismissing /btw card must NOT cancel active main turn")
	}

	// Clear sidebar cancel and confirm the next Esc cancels the main turn.
	m.sidebarCancel = nil
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if !turnCanceled {
		t.Fatal("expected second Esc to cancel active main turn after /btw card is dismissed")
	}
}

func TestBtwSurvivesMainTurnCompletion(t *testing.T) {
	t.Parallel()

	ch := make(chan ui.StreamEvent, 4)
	app := &btwRecordingApp{
		askFn: func(_ context.Context, _ string) (<-chan ui.StreamEvent, error) {
			return ch, nil
		},
	}
	m := newBtwTestModel(app, 80, 30)
	m.busy = true
	m.turnInFlight = true
	m.turnCancel = func() {}

	// Launch /btw while main turn is running.
	m.input.SetValue("/btw does this survive?")
	_, cmd := m.handleBusyEnter()
	if cmd == nil {
		t.Fatal("expected startBtwCmd while busy")
	}

	// Main turn finishes with StreamDone while /btw is still running.
	m.handleStream(ui.StreamEvent{Type: ui.StreamDone})
	if m.busy {
		t.Fatal("expected main turn to be idle after StreamDone")
	}
	if m.btwCancel == nil || !m.btwEntries[0].running {
		t.Fatal("main turn StreamDone must NOT cancel or finish running /btw")
	}

	// Now /btw delivers its answer and finishes.
	ch <- ui.StreamEvent{Type: ui.StreamTextDelta, Text: "Yes, it survives!"}
	ch <- ui.StreamEvent{Type: ui.StreamDone}
	close(ch)
	driveBtwCmd(m, cmd)

	if m.btwEntries[0].running {
		t.Fatal("expected /btw entry to be finished")
	}
	if m.btwEntries[0].answer != "Yes, it survives!" {
		t.Fatalf("answer = %q, want %q", m.btwEntries[0].answer, "Yes, it survives!")
	}
}

func TestBtwBusyEnterAcceptsSuggestionAndGuardsOverlap(t *testing.T) {
	t.Parallel()

	ch := make(chan ui.StreamEvent)
	app := &btwRecordingApp{
		askFn: func(_ context.Context, _ string) (<-chan ui.StreamEvent, error) {
			return ch, nil
		},
	}
	m := newBtwTestModel(app, 80, 30)
	m.busy = true

	// Highlighted /btw suggestion is accepted on Enter while busy.
	m.input.SetValue("/bt")
	m.suggestions = []ui.Suggestion{{Label: "/btw", Insert: "/btw", AppendSpace: true}}
	m.suggestionIdx = 0
	m.completionFrom = 0
	_, cmd := m.handleBusyEnter()
	if cmd != nil {
		t.Fatalf("accepting AppendSpace suggestion should not submit yet")
	}
	if got := m.input.Value(); got != "/btw " {
		t.Fatalf("input after accepting suggestion = %q, want %q", got, "/btw ")
	}

	// Start first /btw.
	m.input.SetValue("/btw first")
	m.clearSuggestions()
	_, cmd = m.handleBusyEnter()
	if cmd == nil || m.btwCancel == nil {
		t.Fatal("expected first /btw to start")
	}

	// Second /btw while first is running shows notice.
	m.input.SetValue("/btw second")
	_, cmd2 := m.handleBusyEnter()
	if cmd2 != nil {
		t.Fatal("overlapping /btw should not start a second stream")
	}
	if len(m.blocks) == 0 || !strings.Contains(m.blocks[len(m.blocks)-1].text, btwAlreadyRunningMsg) {
		t.Fatalf("expected overlap notice, got blocks=%+v", m.blocks)
	}

	// Empty Enter while /btw is running cancels it.
	m.input.SetValue("")
	m.handleBusyEnter()
	if m.btwCancel != nil || m.btwEntries[0].running {
		t.Fatal("expected empty Enter to cancel running /btw")
	}
	// Empty Enter while /btw is finished dismisses it.
	m.handleBusyEnter()
	if m.btwVisible {
		t.Fatal("expected empty Enter to dismiss finished /btw card")
	}
	close(ch)
}

func TestBtwResetOnClearAndQuit(t *testing.T) {
	t.Parallel()

	canceled := false
	m := newBtwTestModel(&btwRecordingApp{}, 80, 30)
	m.btwCancel = func() { canceled = true }
	m.btwEntries = []btwEntry{{question: "q", running: true}}
	m.btwVisible = true

	m.handleStream(ui.StreamEvent{Type: ui.StreamClearScrollback})
	if !canceled {
		t.Fatal("expected StreamClearScrollback to cancel running /btw")
	}
	if len(m.btwEntries) != 0 || m.btwVisible {
		t.Fatalf("expected /btw session reset on clear, got entries=%d visible=%v", len(m.btwEntries), m.btwVisible)
	}

	quitCanceled := false
	m.btwCancel = func() { quitCanceled = true }
	m.beginQuit()
	if !quitCanceled {
		t.Fatal("expected beginQuit to cancel running /btw")
	}
}
