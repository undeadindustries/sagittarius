// Package planflow owns the plan-review wire text and validation limits.
//
// Plan approval ("proceed") and revision requests ("feedback") are submitted as
// real user messages so session history, --resume, and headless runs stay
// honest. Keeping rendering and parsing in this stdlib-only leaf package lets
// the daemon snapshot builder, the TUI, and the desktop frontend recognise plan
// responses deterministically without fuzzy-matching model-facing prose.
package planflow

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Plan review actions accepted by plan/respond and encoded in user prompts.
const (
	ActionProceed  = "proceed"
	ActionFeedback = "feedback"
)

// Size and count caps enforced on both client and daemon boundaries so a
// malformed request cannot bloat events, snapshots, or prompt history.
const (
	// MaxTitleRunes caps plan titles so card headers stay single-line.
	MaxTitleRunes = 120
	// MaxSummaryRunes bounds plan card summaries on the wire and in snapshots.
	MaxSummaryRunes = 1200
	// MaxComments caps inline review comments attached to a single response.
	MaxComments = 50
	// MaxCommentRunes caps an individual comment body.
	MaxCommentRunes = 4000
	// MaxQuoteRunes caps the excerpt anchored to a comment.
	MaxQuoteRunes = 300
	// MaxHeadingTrailRunes caps the section breadcrumb label for a comment.
	MaxHeadingTrailRunes = 240
	// MaxPromptBytes caps the rendered proceed/feedback user prompt size.
	MaxPromptBytes = 64 << 10
	// MaxPlanViewBytes caps plan/get reads so a huge file cannot stall the UI.
	MaxPlanViewBytes = 512 << 10
)

const (
	proceedHeaderPrefix  = "Proceed with plan: "
	feedbackHeaderPrefix = "Feedback on plan: "
	planFilePrefix       = "Plan file: "
	commentsPrefix       = "Comments: "

	proceedPreambleBase         = "I approve this plan. Read the plan file and implement it now, step by step, and run the verification it lists."
	proceedTeamLeadPreambleBase = "I approve this plan. Read the plan file and coordinate your Team Members to execute and verify it step by step (do not edit source files or run shell commands directly yourself)."
	proceedBindingNote          = " The comments below are binding: where a comment conflicts with the plan, follow the comment."
	feedbackPreamble            = "Revise the plan file to address every comment below. Do not implement anything. When the plan is updated, call present_plan again."
)

// Card is the presentation metadata for a plan the model has finished writing.
type Card struct {
	Path    string // canonical repo-relative path under docs/plans/
	Title   string
	Summary string
}

// Comment is one inline review note anchored to a section of a plan document.
type Comment struct {
	HeadingTrail string
	Quote        string
	Body         string
	Outdated     bool
}

// Normalize validates and normalizes a plan Card for wire emission and storage.
// Newlines in Title are collapsed to single spaces so the header marker remains
// single-line and unambiguous to ParseResponse.
func Normalize(c Card) (Card, error) {
	p := strings.TrimSpace(c.Path)
	if p == "" {
		return Card{}, fmt.Errorf("plan path is required")
	}
	if strings.ContainsAny(p, "\n\r\x00") {
		return Card{}, fmt.Errorf("plan path contains invalid control characters")
	}
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")

	title := collapseSingleLine(c.Title)
	if title == "" {
		return Card{}, fmt.Errorf("plan title is required")
	}
	title = truncateRunes(title, MaxTitleRunes)

	summary := normalizeNewlines(strings.TrimSpace(c.Summary))
	summary = truncateRunes(summary, MaxSummaryRunes)

	return Card{
		Path:    p,
		Title:   title,
		Summary: summary,
	}, nil
}

// ValidateComments enforces count and per-comment length caps, returning a
// cleaned copy safe to embed in a rendered prompt.
func ValidateComments(cs []Comment) ([]Comment, error) {
	if len(cs) > MaxComments {
		return nil, fmt.Errorf("too many plan comments (%d; maximum is %d)", len(cs), MaxComments)
	}
	out := make([]Comment, 0, len(cs))
	for i, c := range cs {
		body := normalizeNewlines(strings.TrimSpace(c.Body))
		if body == "" {
			return nil, fmt.Errorf("plan comment %d has an empty body", i+1)
		}
		if utf8.RuneCountInString(body) > MaxCommentRunes {
			return nil, fmt.Errorf("plan comment %d exceeds %d characters", i+1, MaxCommentRunes)
		}
		out = append(out, Comment{
			HeadingTrail: truncateRunes(collapseSingleLine(c.HeadingTrail), MaxHeadingTrailRunes),
			Quote:        truncateRunes(normalizeNewlines(strings.TrimSpace(c.Quote)), MaxQuoteRunes),
			Body:         body,
			Outdated:     c.Outdated,
		})
	}
	return out, nil
}

// ProceedPrompt renders the user prompt that approves a plan and starts
// implementation. Attached comments become binding implementation notes.
func ProceedPrompt(c Card, cs []Comment) (string, error) {
	return renderProceedPrompt(c, cs, proceedPreambleBase)
}

// ProceedTeamLeadPrompt renders the user prompt that approves a plan presented
// in Team Lead mode, instructing the Team Lead to coordinate its Team Members
// without editing source files or running shell commands directly.
func ProceedTeamLeadPrompt(c Card, cs []Comment) (string, error) {
	return renderProceedPrompt(c, cs, proceedTeamLeadPreambleBase)
}

func renderProceedPrompt(c Card, cs []Comment, basePreamble string) (string, error) {
	card, err := Normalize(c)
	if err != nil {
		return "", err
	}
	comments, err := ValidateComments(cs)
	if err != nil {
		return "", err
	}
	preamble := basePreamble
	if len(comments) > 0 {
		preamble += proceedBindingNote
	}
	return renderPrompt(proceedHeaderPrefix, card, preamble, comments)
}

// FeedbackPrompt renders the user prompt that asks the model to revise the plan
// in place without implementing code. At least one comment is required.
func FeedbackPrompt(c Card, cs []Comment) (string, error) {
	card, err := Normalize(c)
	if err != nil {
		return "", err
	}
	comments, err := ValidateComments(cs)
	if err != nil {
		return "", err
	}
	if len(comments) == 0 {
		return "", fmt.Errorf("plan feedback requires at least one comment")
	}
	return renderPrompt(feedbackHeaderPrefix, card, feedbackPreamble, comments)
}

func renderPrompt(headerPrefix string, card Card, preamble string, comments []Comment) (string, error) {
	var b strings.Builder
	b.WriteString(headerPrefix)
	b.WriteString(card.Title)
	b.WriteByte('\n')
	b.WriteString(planFilePrefix)
	b.WriteString(card.Path)
	b.WriteByte('\n')
	b.WriteString(commentsPrefix)
	b.WriteString(strconv.Itoa(len(comments)))
	b.WriteString("\n\n")
	b.WriteString(preamble)

	if len(comments) > 0 {
		b.WriteString("\n\n")
		for i, c := range comments {
			if i > 0 {
				b.WriteByte('\n')
			}
			section := c.HeadingTrail
			if section == "" {
				section = "(top of document)"
			}
			fmt.Fprintf(&b, "%d. Section: %s", i+1, section)
			if c.Outdated {
				b.WriteString(" [section changed since comment]")
			}
			b.WriteByte('\n')
			if c.Quote != "" {
				for line := range strings.SplitSeq(c.Quote, "\n") {
					b.WriteString("   > ")
					b.WriteString(line)
					b.WriteByte('\n')
				}
			}
			for line := range strings.SplitSeq(c.Body, "\n") {
				b.WriteString("   ")
				b.WriteString(line)
				b.WriteByte('\n')
			}
		}
	}

	out := strings.TrimRight(b.String(), "\n")
	if len(out) > MaxPromptBytes {
		return "", fmt.Errorf("plan response prompt exceeds %d bytes (%d bytes)", MaxPromptBytes, len(out))
	}
	return out, nil
}

// ParseResponse recognises a user prompt produced by ProceedPrompt or
// FeedbackPrompt. It returns the action kind ("proceed" or "feedback"), the
// extracted plan Card (Path + Title), the declared comment count, and ok=true
// only when the exact fixed header block and preamble match from byte 0.
func ParseResponse(text string) (kind string, card Card, commentCount int, ok bool) {
	norm := normalizeNewlines(text)
	lines := strings.SplitN(norm, "\n", 5)
	if len(lines) < 5 {
		return "", Card{}, 0, false
	}

	var title string
	switch {
	case strings.HasPrefix(lines[0], proceedHeaderPrefix):
		kind = ActionProceed
		title = strings.TrimSpace(strings.TrimPrefix(lines[0], proceedHeaderPrefix))
	case strings.HasPrefix(lines[0], feedbackHeaderPrefix):
		kind = ActionFeedback
		title = strings.TrimSpace(strings.TrimPrefix(lines[0], feedbackHeaderPrefix))
	default:
		return "", Card{}, 0, false
	}
	if title == "" {
		return "", Card{}, 0, false
	}

	if !strings.HasPrefix(lines[1], planFilePrefix) {
		return "", Card{}, 0, false
	}
	planPath := strings.TrimSpace(strings.TrimPrefix(lines[1], planFilePrefix))
	if planPath == "" {
		return "", Card{}, 0, false
	}

	if !strings.HasPrefix(lines[2], commentsPrefix) {
		return "", Card{}, 0, false
	}
	rawCount := strings.TrimSpace(strings.TrimPrefix(lines[2], commentsPrefix))
	n, err := strconv.Atoi(rawCount)
	if err != nil || n < 0 || n > MaxComments {
		return "", Card{}, 0, false
	}
	if kind == ActionFeedback && n == 0 {
		return "", Card{}, 0, false
	}

	if lines[3] != "" {
		return "", Card{}, 0, false
	}

	body := lines[4]
	switch kind {
	case ActionProceed:
		if !strings.HasPrefix(body, proceedPreambleBase) && !strings.HasPrefix(body, proceedTeamLeadPreambleBase) {
			return "", Card{}, 0, false
		}
	case ActionFeedback:
		if !strings.HasPrefix(body, feedbackPreamble) {
			return "", Card{}, 0, false
		}
	}

	return kind, Card{Path: planPath, Title: title}, n, true
}

// ExtractTitleFromMarkdown returns the first H1 heading outside a fenced code
// block in content, falling back to a cleaned basename of fallbackPath.
func ExtractTitleFromMarkdown(content, fallbackPath string) string {
	norm := normalizeNewlines(content)
	inFence := false
	for raw := range strings.SplitSeq(norm, "\n") {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			title := collapseSingleLine(strings.TrimPrefix(trimmed, "# "))
			if title != "" {
				return truncateRunes(title, MaxTitleRunes)
			}
		}
	}
	cleanPath := strings.ReplaceAll(strings.TrimSpace(fallbackPath), "\\", "/")
	base := path.Base(cleanPath)
	if base == "" || base == "." || base == "/" {
		return "Plan"
	}
	base = strings.TrimSuffix(base, path.Ext(base))
	base = strings.ReplaceAll(base, "-", " ")
	base = strings.ReplaceAll(base, "_", " ")
	title := collapseSingleLine(base)
	if title == "" {
		return "Plan"
	}
	return truncateRunes(title, MaxTitleRunes)
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func collapseSingleLine(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimRight(s[:i], " ")
		}
		count++
	}
	return s
}
