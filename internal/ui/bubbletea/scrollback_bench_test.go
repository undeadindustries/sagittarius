package bubbletea

import (
	"fmt"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

func TestRenderScrollbackLinesCacheInvalidation(t *testing.T) {
	t.Parallel()
	m := newModel(ui.Options{ThemeName: "default"}, quitApp{}, NewTerminal(ui.Options{}))
	m.addBlock(roleUser, "hello")
	m.addBlock(roleResponse, "world **bold**")

	first := m.renderScrollbackLines(80)
	if len(first) == 0 || m.blocks[1].cachedWidth != 80 || m.blocks[1].cachedLines == nil {
		t.Fatalf("expected cachedLines to populate at width 80")
	}

	// Same width/theme/text hits cache.
	second := m.renderScrollbackLines(80)
	if len(second) != len(first) {
		t.Fatalf("cached len = %d, want %d", len(second), len(first))
	}

	// Width change invalidates and re-renders.
	_ = m.renderScrollbackLines(40)
	if m.blocks[1].cachedWidth != 40 {
		t.Fatalf("cachedWidth = %d after resize, want 40", m.blocks[1].cachedWidth)
	}

	// Theme change invalidates and re-renders.
	m.th = theme.Greyscale()
	afterTheme := m.renderScrollbackLines(40)
	if m.blocks[1].cachedTheme != m.th.Name {
		t.Fatalf("cachedTheme = %q after theme switch, want %q", m.blocks[1].cachedTheme, m.th.Name)
	}
	if len(afterTheme) == 0 {
		t.Fatal("expected non-empty rendered lines after theme switch")
	}

	// Text mutation invalidates and produces updated rendered lines.
	m.blocks[1].text = "updated content\nsecond line"
	afterText := m.renderScrollbackLines(40)
	joined := make([]string, len(afterText))
	for i, l := range afterText {
		joined[i] = stripANSI(l.text)
	}
	if !strings.Contains(strings.Join(joined, "\n"), "second line") {
		t.Fatalf("rendered lines did not reflect text mutation: %q", strings.Join(joined, "\n"))
	}
}

func BenchmarkRenderScrollbackLinesStreaming(b *testing.B) {
	m := newModel(ui.Options{ThemeName: "greyscale"}, quitApp{}, NewTerminal(ui.Options{}))
	for i := range 30 {
		m.addBlock(roleUser, fmt.Sprintf("Turn %d prompt with some context", i))
		m.addBlock(roleResponse, fmt.Sprintf("Turn %d answer:\n\n```go\nfunc f%d() int { return %d }\n```\n\nDone.", i, i, i))
	}
	m.addBlock(roleResponse, "Streaming tail: ")
	// Warm prefix cache once.
	_ = m.renderScrollbackLines(100)

	tailIdx := len(m.blocks) - 1
	b.ResetTimer()
	for b.Loop() {
		m.blocks[tailIdx].text = "Streaming tail: " + strings.Repeat("tok ", 20)
		_ = m.renderScrollbackLines(100)
		m.blocks[tailIdx].text = "Streaming tail: " + strings.Repeat("tok ", 21)
	}
}
