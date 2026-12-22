package goal

import (
	"fmt"
	"strings"
)

// DefaultInterviewMaxQuestions is the soft question cap for `/goal --interview`.
const DefaultInterviewMaxQuestions = 5

const maxObjectiveSlugLen = 48

// SlugObjective converts a free-form goal objective into a short,
// filesystem-safe slug for `docs/plans/<slug>-goal.md`.
func SlugObjective(objective string) string {
	objective = strings.ToLower(strings.TrimSpace(objective))
	var b strings.Builder
	prevDash := false
	for _, r := range objective {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if b.Len() >= maxObjectiveSlugLen {
				break
			}
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 && b.Len() < maxObjectiveSlugLen {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "goal"
	}
	return slug
}

// SpecPathForObjective returns the workspace-relative plan path where
// `/goal --interview` writes its finalized specification and checklist.
func SpecPathForObjective(objective string) string {
	return "docs/plans/" + SlugObjective(objective) + "-goal.md"
}

// InterviewDirective returns the system-prompt suffix active while a goal is in
// StatusInterviewing. It steers the agent to inspect the workspace/MCPs, pose
// focused ask_user discovery questions, and transition directly into autonomous
// execution via update_goal(status="active", spec_markdown=..., criteria=...).
func InterviewDirective(objective string, maxQuestions int, recommend bool) string {
	if maxQuestions <= 0 {
		maxQuestions = DefaultInterviewMaxQuestions
	}
	recommendBullet := "- Put the strongest recommended default first in options (recommended_index: 0). Never hedge with \"it depends\"."
	if !recommend {
		recommendBullet = "- Present 2-4 concrete, neutral options without steering toward one."
	}
	specPath := SpecPathForObjective(objective)
	return fmt.Sprintf(`# Autonomous Goal Discovery Interview: %q

You are in the read-only discovery phase before autonomous execution begins.
Your job is to eliminate high-impact ambiguity so the autonomous worker and
independent evaluator have a concrete, verifiable specification.

- First inspect the workspace and available read-only tools/MCP servers
  (read_file, list_directory, grep_search, find_symbol, read-only MCPs) so you
  never ask about facts you can discover yourself.
- Ask ONE focused question at a time using the ask_user tool (never ask
  questions in plain prose). Aim to resolve all critical branches within at
  most %d questions:
  1. Scope boundaries and core mechanics / architecture.
  2. Visual style, UI/UX or 3D quality bar ("what great looks like").
  3. Available tools, MCP servers, runtime environment, and playtest/verification hooks.
%s
- Do NOT edit files or run mutating commands during discovery.
- As soon as all critical decisions are clear (even after 1-2 questions if the
  objective is already well-specified), call update_goal with:
  - status: "active"
  - note: short summary of resolved scope
  - spec_markdown: a clear specification + milestone plan (written automatically to %s)
  - criteria: an array of 3-12 atomic acceptance criteria, each with:
    {id, category ("functional"|"visual"|"check"), description, verification}
    Include explicit "visual" criteria with screenshot/playtest verification
    steps whenever the goal involves UI, 3D scenes, games, or visual output.
- Once update_goal returns that the goal is active, immediately begin executing
  milestone 1 without asking the user for further input.`, objective, maxQuestions, recommendBullet, specPath)
}
