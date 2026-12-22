package bubbletea

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestRenderToolCardDisplaysImageMetadataSummary(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	card := &toolCard{
		callID:      "call_1",
		toolName:    wireReadFile,
		displayName: "Read file",
		summary:     "screenshots/playtest.png",
		body:        "ok",
		phase:       toolSuccess,
		images: []ui.ToolImage{{
			MIMEType: "image/png",
			Width:    1280,
			Height:   720,
			Bytes:    145408,
			Path:     "screenshots/playtest.png",
		}},
	}
	rendered := stripANSI(strings.Join(m.renderToolCard(card, 90), "\n"))
	if !strings.Contains(rendered, "Image -> context: image/png") || !strings.Contains(rendered, "1280x720") {
		t.Fatalf("expected image metadata summary in tool card, got:\n%s", rendered)
	}
	if !strings.Contains(rendered, "screenshots/playtest.png") {
		t.Fatalf("expected workspace path in tool card, got:\n%s", rendered)
	}
}
