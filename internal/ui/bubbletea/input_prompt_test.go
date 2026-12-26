package bubbletea

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestInputPromptForMode(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"agent":     "Agent> ",
		"plan":      "Plan> ",
		"ask":       "Ask> ",
		"debug":     "Debug> ",
		"team-lead": "Lead> ",
		"lead":      "Lead> ",
		"":          "Agent> ",
		" PLAN ":    "Plan> ",
	}
	for in, want := range cases {
		if got := inputPromptForMode(in); got != want {
			t.Errorf("inputPromptForMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrollbackTeamLeadRendersDistinctHeader(t *testing.T) {
	t.Parallel()
	m := newTestModel()
	m.width = 80
	m.height = 24
	_, _ = m.handleStream(ui.StreamEvent{
		Type:           ui.StreamScrollback,
		ScrollbackRole: ui.ScrollbackTeamLead,
		Text:           "Draft the architecture plan in docs/plans/core.md",
	})
	rendered := m.renderScrollback(80)
	if !strings.Contains(rendered, "Team Lead ›") {
		t.Fatalf("expected 'Team Lead ›' header in scrollback, got:\n%s", rendered)
	}
}
