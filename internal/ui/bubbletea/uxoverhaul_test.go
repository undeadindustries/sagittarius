package bubbletea

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

const sampleDiff = "--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n-old\n+new\n ctx\n"

func newTestModel() *model {
	m := newModel(ui.Options{ThemeName: "greyscale"}, quitApp{}, NewTerminal(ui.Options{}))
	m.width = 80
	m.height = 24
	return m
}

func TestRenderDiffLinesPreservesMarkers(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	out := stripANSI(strings.Join(m.renderDiffLines(sampleDiff, 80, 0), "\n"))
	for _, want := range []string{"@@ -1,2 +1,2 @@", "-old", "+new", " ctx"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff render missing %q\n%s", want, out)
		}
	}
}

func TestRenderDiffLinesWrapsPreservingIndent(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	const width = 40
	long := "+    " + strings.Repeat("body_token ", 20)
	lines := m.renderDiffLines(long, width, 0)
	if len(lines) < 2 {
		t.Fatalf("expected wrapped diff, got %d lines: %q", len(lines), lines)
	}
	if got := stripANSI(lines[0]); !strings.HasPrefix(got, "+    ") {
		t.Errorf("first wrapped row lost indent: %q", got)
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > width {
			t.Errorf("line %d width %d exceeds %d: %q", i, w, width, stripANSI(line))
		}
	}
}

func TestRenderDiffLinesCaps(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	lines := m.renderDiffLines(sampleDiff, 80, 3)
	if len(lines) != 4 {
		t.Fatalf("capped diff = %d lines, want 4 (3 + footer)", len(lines))
	}
	if !strings.Contains(stripANSI(lines[3]), "more diff lines") {
		t.Fatalf("missing truncation footer: %q", stripANSI(lines[3]))
	}
}

func TestToolStartSummaryRendered(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolStart, ToolName: "write_file", Text: "hello.txt", ToolCallID: "c1"})
	out := stripANSI(m.renderScrollback(80))
	if !strings.Contains(out, "Write file") || !strings.Contains(out, "hello.txt") {
		t.Fatalf("tool-start card missing display name/summary: %s", out)
	}
}

func TestResultDiffColorizedInScrollback(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolStart, ToolName: "write_file", Text: "hello.txt", ToolCallID: "c1"})
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolResult, ToolName: "write_file", Text: sampleDiff, ToolCallID: "c1"})
	out := stripANSI(m.renderScrollback(80))
	if !strings.Contains(out, "+new") || !strings.Contains(out, "-old") {
		t.Fatalf("result diff not rendered: %s", out)
	}
}

func TestTurnSpacingBetweenTurns(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	m.addBlock(roleUser, "first")
	m.addResponseDelta("reply")
	m.closeResponse()
	m.addBlock(roleUser, "second")
	out := stripANSI(m.renderScrollback(80))
	if !strings.Contains(out, "\n\nYou › second") {
		t.Fatalf("expected a blank line before the second turn:\n%s", out)
	}
}

func TestLoadedMemoryWelcomeLine(t *testing.T) {
	t.Parallel()
	th := theme.Greyscale()
	opts := ui.Options{LoadedMemoryFiles: []string{"/opt/global/AGENTS.md", "/srv/proj/AGENTS.md"}}
	line := stripANSI(renderLoadedMemory(opts, th))
	if !strings.Contains(line, "Loaded 2 AGENTS.md files:") {
		t.Fatalf("loaded-memory line wrong: %q", line)
	}
	if renderLoadedMemory(ui.Options{}, th) != "" {
		t.Fatal("no files should render no line")
	}
}

func TestConfirmSessionKeySendsDecision(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	reply := make(chan ui.ConfirmDecision, 1)
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolStart, ToolName: "write_file", Text: "x", ToolCallID: "c1"})
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolConfirm, ToolName: "write_file", Text: "x", ToolCallID: "c1", ConfirmReply: reply})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if got := <-reply; got != ui.ConfirmSession {
		t.Fatalf("key 2 sent %v, want ConfirmSession", got)
	}
	if m.confirmReply != nil {
		t.Fatal("confirm should clear after a decision")
	}
}

func TestConfirmOneShotHidesSessionChoiceAndMapsKey2ToDeny(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	reply := make(chan ui.ConfirmDecision, 1)
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolStart, ToolName: "run_shell_command", Text: "python3 inspect.py", ToolCallID: "c1"})
	m.handleStream(ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     "run_shell_command",
		Text:         "python3 inspect.py",
		ToolCallID:   "c1",
		ConfirmReply: reply,
		OneShotOnly:  true,
	})

	rendered := stripANSI(strings.Join(m.renderToolCard(m.activeCard, 80), "\n"))
	if strings.Contains(rendered, "Allow for this session") {
		t.Fatalf("one-shot confirm rendered session option: %q", rendered)
	}
	if !strings.Contains(rendered, "1 Allow once") || !strings.Contains(rendered, "2 No") {
		t.Fatalf("one-shot confirm missing expected choices: %q", rendered)
	}

	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if got := <-reply; got != ui.ConfirmDeny {
		t.Fatalf("key 2 in oneShotOnly sent %v, want ConfirmDeny", got)
	}
	if m.confirmOneShot {
		t.Fatal("confirmOneShot should reset after confirm clears")
	}
}

func TestEscCancelsTurn(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	canceled := false
	m.busy = true
	m.turnCancel = func() { canceled = true }
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if !canceled {
		t.Fatal("esc should cancel the in-flight turn")
	}
	if m.turnCancel != nil {
		t.Fatal("turnCancel should be cleared after cancel")
	}
}

func TestRenderBlockVerbatimCodeRowsDropContinuationIndent(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	// Create an assistant response block with a fenced code block that wraps across lines
	longLine := "for d in 6240802f9a00cee78381f2c33032eb6c f4659b44f675e4dca3b0024654ab9a39 756053aa26ed009a1690f575f016ade7; do rm -rf; done"
	md := "Here is the command:\n```bash\n" + longLine + "\n```\nDone."
	lines := m.renderBlock(scrollBlock{role: roleResponse, text: md}, 60)

	// In the output, the first line should carry the "✦ " glyph
	if !strings.HasPrefix(stripANSI(lines[0]), "✦ Here is the command:") {
		t.Fatalf("first line missing glyph: %q", lines[0])
	}

	// Any wrapped code lines must NOT have the 2-space indent ("  ") prepended
	foundCode := false
	for _, l := range lines {
		plain := stripANSI(l)
		if strings.Contains(plain, "6240802f9a00cee78381f2c33032eb6c") {
			foundCode = true
			if strings.HasPrefix(plain, "  ") {
				t.Errorf("code line unexpectedly has continuation indent: %q", plain)
			}
		}
		if strings.Contains(plain, "do rm -rf; done") {
			if strings.HasPrefix(plain, "  ") {
				t.Errorf("continuation wrapped code line unexpectedly has continuation indent: %q", plain)
			}
		}
	}
	if !foundCode {
		t.Fatalf("code block not found in rendered lines:\n%s", strings.Join(lines, "\n"))
	}
}
