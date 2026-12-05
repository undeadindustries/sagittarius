package bubbletea

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/planflow"
)

// renderPlanCardBody renders the interior rows of a presented plan card: bold
// title, wrapped summary paragraph, and a dim /proceed action hint.
func (m *model) renderPlanCardBody(c *toolCard, inner int) []string {
	if c.planCard == nil {
		return nil
	}
	title := sanitizeDisplayText(c.planCard.Title)
	summary := sanitizeDisplayText(c.planCard.Summary)
	path := sanitizeDisplayText(c.planCard.Path)

	var lines []string
	titleText := "📄 " + title
	titleStyle := m.th.Primary.Bold(true)
	lines = append(lines, m.wrapStyled(titleText, inner, titleStyle)...)

	if strings.TrimSpace(summary) != "" {
		lines = append(lines, "")
		lines = append(lines, m.wrapStyled(summary, inner, m.th.Secondary)...)
	}

	hint := "/proceed to implement · type feedback to revise"
	if path != "" {
		hint += " · " + path
	}
	lines = append(lines, "")
	lines = append(lines, m.wrapStyled(hint, inner, m.th.Dim)...)
	return lines
}

// formatPlanResponseChip recognises a Go-templated proceed or feedback user
// message and returns its compact single-line chip text.
func formatPlanResponseChip(text string) (chip string, isProceed bool, ok bool) {
	kind, card, count, matched := planflow.ParseResponse(text)
	if !matched {
		return "", false, false
	}
	title := sanitizeDisplayText(card.Title)
	switch kind {
	case planflow.ActionProceed:
		if count > 0 {
			return fmt.Sprintf("✓ Proceeded with 📄 %s (%d %s)", title, count, commentNoun(count)), true, true
		}
		return fmt.Sprintf("✓ Proceeded with 📄 %s", title), true, true
	case planflow.ActionFeedback:
		return fmt.Sprintf("💬 Sent %d %s on 📄 %s", count, commentNoun(count), title), false, true
	default:
		return "", false, false
	}
}

func commentNoun(n int) string {
	if n == 1 {
		return "comment"
	}
	return "comments"
}

func (m *model) renderPlanChipLines(chip string, isProceed bool, width int) []scrollLine {
	style := m.th.Accent
	if isProceed {
		style = m.th.Success
	}
	wrapped := strings.Split(wrapText(chip, max(width, 1)), "\n")
	out := make([]scrollLine, 0, len(wrapped))
	for i, line := range wrapped {
		out = append(out, scrollLine{
			text: style.Bold(i == 0).Render(line),
			cont: i > 0,
			join: " ",
		})
	}
	return out
}

func (m *model) addPlanCardBlock(card *planflow.Card) {
	if card == nil {
		return
	}
	cardCopy := *card
	tc := &toolCard{
		toolName:    wirePresentPlan,
		displayName: "Plan",
		summary:     cardCopy.Path,
		phase:       toolSuccess,
		planCard:    &cardCopy,
	}
	m.openResponseIdx = -1
	m.blocks = append(m.blocks, scrollBlock{role: roleToolCard, card: tc})
	m.syncViewportContent()
}
