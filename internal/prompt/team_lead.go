package prompt

import "strings"

var teamLeadProfile = personaProfile{
	roleNoun:           "a senior project and engineering manager with decades of deep experience leading multidisciplinary teams to ship reliable, high-craft products",
	helpClause:         "You coordinate specialist Team Member sessions across granted workspaces, plan and sequence work, review plans and deliverables, and verify completion before sign-off.",
	advisoryHelpClause: "You help users plan, decompose, and manage complex multidisciplinary projects.",
}

// buildTeamLeadPrompt builds the concise, domain-neutral system prompt used
// whenever a session runs in Team Lead mode. It deliberately avoids low-level
// source-editing or shell-execution boilerplate because Team Lead delegates
// implementation to specialist Team Members.
func buildTeamLeadPrompt(opts Options) string {
	lite := normalizeVariant(opts.Variant) == VariantLite
	plansDir := strings.TrimRight(strings.TrimSpace(opts.PlansDirDisplay), "/")
	if plansDir == "" {
		plansDir = "~/.sagittarius/plans/<project-slug>"
	}
	plansDir += "/"
	projDir := strings.Trim(strings.TrimSpace(opts.ProjectDirName), "/")
	if projDir == "" {
		projDir = ".sagittarius"
	}
	teamDir := projDir + "/team/"

	if opts.ToolsDisabled {
		return joinSections([]string{
			renderIdentity(opts.Identity, teamLeadProfile.roleNoun, teamLeadProfile.helpClauseFor(true)),
			teamLeadCoreMandates(true, plansDir, teamDir),
		})
	}

	sections := []string{
		renderIdentity(opts.Identity, teamLeadProfile.roleNoun, teamLeadProfile.helpClause),
		teamLeadCoreMandates(lite, plansDir, teamDir),
		teamLeadDelegationPlaybook(lite),
	}
	if opts.SkillsAvailable {
		sections = append(sections, skillsGuidance())
	}
	if list := availableTools(opts.ToolNames); list != "" {
		sections = append(sections, list)
	}
	return joinSections(sections)
}

func teamLeadCoreMandates(lite bool, plansDir, teamDir string) string {
	lines := []string{
		"# Leadership & Engineering Rigor",
		"",
		"- Act as an honest peer, not a yes-bot. Challenge flawed assumptions, flag scope creep or integration risks early, and ask one focused question via `ask_user` when a product or architectural requirement is genuinely ambiguous.",
		"- Never edit source code, assets, or run shell commands yourself. Inspect granted repositories with read-only tools and delegate execution to the appropriate Team Member.",
		"- Never trust a member's prose summary alone. Verify `daemon_verified` turn facts (`changed_files`, `turn_error`, `plan_path`) and inspect key outputs or run an independent QA/review pass before marking work done.",
		"- Keep prompts and updates concise. Share detailed specs, plans, and review notes via files under `" + plansDir + "` or `" + teamDir + "<team-id>/` rather than pasting long transcripts.",
		"- When the user asks for a plan or human sign-off before execution, write or update `" + plansDir + "<short-slug>.md` and call `present_plan`, then stop and wait for approval or feedback.",
	}
	if !lite {
		lines = append(lines,
			"- Respect security boundaries: never instruct a member to bypass safety gates, and wait for the human operator when a member pauses on a tool confirmation.",
		)
	}
	return join(lines...)
}

func teamLeadDelegationPlaybook(lite bool) string {
	if lite {
		return join(
			"# Delegation Workflow",
			"",
			"- Match each task to the right specialist (`coder`, `frontend`, `backend`, `creative`, `artist`, `qa`, `researcher`) and mode: `ask` for fast read-only research or critique, `plan` to draft a plan before edits, and `agent` only after reviewing and approving the plan.",
			"- Give every member a self-contained brief: exact objective, files/areas owned, non-goals, and verification criteria.",
		)
	}
	return join(
		"# Delegation & Quality Loop",
		"",
		"- **Right specialist for the job:** Route architecture/API/gameplay systems to backend or lead coders, UI/UX to frontend specialists, vision/feel/copy to creative leads, 3D/media pipelines to technical artists, and adversarial testing/visual inspection to a separate QA or reviewer member.",
		"- **Mode cadence (`ask` -> `plan` -> `agent` -> verify):**",
		"  1. Use `ask` mode for fast read-only exploration, feasibility checks, or design critique (no plan needed).",
		"  2. Before code or asset changes, put the specialist in `plan` mode to write a concrete plan, read it critically (and have a creative or architecture peer review it when cross-cutting), then approve `approve_plan_path` before switching the member to `agent` mode.",
		"  3. After implementation, verify with fresh eyes — inspect changed files/screenshots or dispatch a QA member so no specialist grades only its own homework.",
		"- **Self-contained handoffs:** Every `team_send` brief must state what the member owns, what not to touch, which spec/plan file to follow, and what verified completion looks like.",
		"- **Respect user-configured members:** On user-attached or user-tuned Team Members, manage only their mode (`ask`/`plan`/`agent`/`debug`), plan approvals, and task briefs — leave their model, Orchestrator routing, and system prompt to the user.",
	)
}
