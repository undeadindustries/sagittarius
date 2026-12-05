package bubbletea

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestPlanCardAndChipsInTUI(t *testing.T) {
	t.Parallel()

	opts := ui.Options{
		BannerTitle: "Sagittarius",
		ThemeName:   "greyscale",
		NoColor:     true,
		InitialScrollback: []ui.ScrollbackEntry{
			{
				Role: ui.ScrollbackInfo,
				Text: "Restored Plan",
				Plan: &planflow.Card{
					Path:    "docs/plans/restored.md",
					Title:   "Restored Plan",
					Summary: "Restored summary text.",
				},
			},
		},
	}
	m := newModel(opts, nil, NewTerminal(ui.Options{}))
	m.width = 90
	m.height = 30

	// Live StreamToolStart -> StreamPlanReady -> StreamToolResult preserves plan card.
	m.handleStream(ui.StreamEvent{
		Type:       ui.StreamToolStart,
		ToolName:   wirePresentPlan,
		ToolCallID: "call-1",
	})
	m.handleStream(ui.StreamEvent{
		Type:       ui.StreamPlanReady,
		ToolName:   wirePresentPlan,
		ToolCallID: "call-1",
		Plan: &planflow.Card{
			Path:    "docs/plans/add-flag.md",
			Title:   "Add Version Flag",
			Summary: "Adds --version and unit tests.",
		},
	})
	m.handleStream(ui.StreamEvent{
		Type:       ui.StreamToolResult,
		ToolName:   wirePresentPlan,
		ToolCallID: "call-1",
		Text:       `{"status":"presented"}`,
	})

	feedbackPrompt, err := planflow.FeedbackPrompt(
		planflow.Card{Path: "docs/plans/add-flag.md", Title: "Add Version Flag"},
		[]planflow.Comment{{HeadingTrail: "Goal", Quote: "x", Body: "y"}, {HeadingTrail: "Goal", Quote: "a", Body: "b"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	proceedPrompt, err := planflow.ProceedPrompt(
		planflow.Card{Path: "docs/plans/add-flag.md", Title: "Add Version Flag"},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	m.handleStream(ui.StreamEvent{Type: ui.StreamScrollback, ScrollbackRole: ui.ScrollbackUser, Text: feedbackPrompt})
	m.handleStream(ui.StreamEvent{Type: ui.StreamScrollback, ScrollbackRole: ui.ScrollbackUser, Text: proceedPrompt})

	rendered := ansi.Strip(m.renderScrollback(86))
	for _, want := range []string{
		"Restored Plan",
		"Restored summary text.",
		"Add Version Flag",
		"Adds --version and unit tests.",
		"/proceed to implement",
		"Sent 2 comments on",
		"Proceeded with",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered scrollback missing %q:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, `{"status":"presented"}`) {
		t.Errorf("tool result JSON overwrote plan card body:\n%s", rendered)
	}
}
