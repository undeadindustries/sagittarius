package slash

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/goal"
)

func goalCommand() Command {
	return Command{
		Name:        "goal",
		Description: "Autonomous run-until-done mode",
		Args:        "[--interview] [<objective>|status|pause|resume|complete|block|clear]",
		Handler:     handleGoal,
		SubCommands: []Command{
			{Name: "start", Description: "Start a new goal", Args: "[--interview] <objective>", Handler: handleGoalStart},
			{Name: "set", Description: "Alias for start", Args: "[--interview] <objective>", Handler: handleGoalStart},
			{Name: "create", Description: "Alias for start", Args: "[--interview] <objective>", Handler: handleGoalStart},
			{Name: "status", Description: "Show the current goal", MidTurn: true, Handler: handleGoalStatus},
			{Name: "pause", Description: "Pause the active goal", Args: "[<note>]", MidTurn: true, Handler: handleGoalPause},
			{Name: "resume", Description: "Resume a paused or blocked goal", Args: "[<note>]", Handler: handleGoalResume},
			{Name: "complete", Description: "Mark the goal achieved", Args: "[<note>]", Handler: handleGoalComplete},
			{Name: "done", Description: "Alias for complete", Args: "[<note>]", Handler: handleGoalComplete},
			{Name: "block", Description: "Mark the goal blocked", Args: "[<note>]", Handler: handleGoalBlock},
			{Name: "blocked", Description: "Alias for block", Args: "[<note>]", Handler: handleGoalBlock},
			{Name: "clear", Description: "Remove the goal", Handler: handleGoalClear},
			{Name: "cancel", Description: "Alias for clear", Handler: handleGoalClear},
			{Name: "stop", Description: "Alias for clear", Handler: handleGoalClear},
		},
	}
}

func handleGoal(ctx *Context) Result {
	if ctx.Args == "" {
		return handleGoalStatus(ctx)
	}
	return handleGoalStart(ctx)
}

func parseGoalStartArgs(raw string) (objective string, interview bool) {
	rest := strings.TrimSpace(raw)
	var skills []string
	for rest != "" {
		if skillTok, tail, ok := scanLeadingSkillToken(rest); ok {
			skills = append(skills, skillTok)
			rest = tail
			continue
		}
		tok := rest
		tail := ""
		if idx := strings.IndexFunc(rest, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '\n' || r == '\r'
		}); idx >= 0 {
			tok = rest[:idx]
			tail = strings.TrimSpace(rest[idx:])
		}
		switch tok {
		case "--interview", "--clarify", "-i":
			interview = true
			rest = tail
		default:
			if len(skills) > 0 {
				return strings.Join(skills, " ") + " " + rest, interview
			}
			return rest, interview
		}
	}
	return "", interview
}

func handleGoalStart(ctx *Context) Result {
	if leased, title := isLeasedSession(ctx); leased {
		return ErrorResult(fmt.Errorf("goal error: session is controlled by Team Lead %q; /goal is disabled on leased Team Members (run /takeover to resume manual control)", title))
	}
	if ctx.Deps.Hooks.ReadOnlyActive() {
		return ErrorResult(fmt.Errorf("goal error: read-only mode (/readonly on) is active; run /readonly off before starting a goal"))
	}

	mode, _ := ctx.Deps.Hooks.InteractionMode()
	if mode.String() == "plan" || mode.String() == "ask" {
		return ErrorResult(fmt.Errorf("goal error: agent mode is required for goals (current mode is %s)", mode.String()))
	}

	objective, interview := parseGoalStartArgs(ctx.Args)
	if objective == "" {
		return ErrorResult(fmt.Errorf("usage: /goal [--interview] <objective>"))
	}

	var msgs []string
	if prev := ctx.Deps.Hooks.GoalStatus(); prev != nil && prev.Status != goal.StatusComplete {
		msgs = append(msgs, fmt.Sprintf("Replaced previous %s goal (%q).", prev.Status, prev.Objective))
	}

	if interview {
		if err := ctx.Deps.Hooks.StartGoalInterview(objective, nil); err != nil {
			return ErrorResult(err)
		}
		msgs = append(msgs, "Goal discovery interview started. Clarifying requirements before autonomous execution...")
		if label := ctx.Deps.Hooks.GoalEvaluatorLabel(); label != "" {
			msgs = append(msgs, "Evaluator: "+label)
		}
		return Result{
			Handled:      true,
			Messages:     msgs,
			SubmitPrompt: fmt.Sprintf("Begin the discovery interview for the autonomous goal: %s", objective),
		}
	}

	if err := ctx.Deps.Hooks.SetGoal(objective, nil); err != nil {
		return ErrorResult(err)
	}

	msgs = append(msgs, "Goal created. Starting autonomous loop...")
	if label := ctx.Deps.Hooks.GoalEvaluatorLabel(); label != "" {
		msgs = append(msgs, "Evaluator: "+label)
	}

	return Result{
		Handled:      true,
		Messages:     msgs,
		SubmitPrompt: objective,
	}
}

func handleGoalStatus(ctx *Context) Result {
	g := ctx.Deps.Hooks.GoalStatus()
	if g == nil {
		return InfoResult("No active goal.")
	}

	statusStr := string(g.Status)
	msg := fmt.Sprintf("Goal\nStatus: %s\nObjective: %s\nTurns: %d/%d\n", statusStr, g.Objective, g.TurnCount, g.MaxTurns)
	if g.Status == goal.StatusInterviewing {
		msg += fmt.Sprintf("Interview questions answered: %d\n", g.QuestionCount)
	}
	if g.SpecPath != "" {
		msg += fmt.Sprintf("Spec: %s\n", g.SpecPath)
	}
	if passed, total := g.CriteriaProgress(); total > 0 {
		msg += fmt.Sprintf("Criteria: %d/%d passed\n", passed, total)
	}
	if label := ctx.Deps.Hooks.GoalEvaluatorLabel(); label != "" {
		msg += fmt.Sprintf("Evaluator: %s\n", label)
	}
	if g.LastReason != "" {
		msg += fmt.Sprintf("Last evaluator reason: %s\n", g.LastReason)
	}
	if g.Note != "" {
		msg += fmt.Sprintf("Note: %s\n", g.Note)
	}

	return InfoResult(msg)
}

func handleGoalPause(ctx *Context) Result {
	if err := ctx.Deps.Hooks.PauseGoal(ctx.Args); err != nil {
		return ErrorResult(err)
	}
	return InfoResult("Goal paused.")
}

func handleGoalResume(ctx *Context) Result {
	prompt, err := ctx.Deps.Hooks.ResumeGoal(ctx.Args)
	if err != nil {
		return ErrorResult(err)
	}
	msgs := []string{"Goal resumed. Continuing from where it left off..."}
	if label := ctx.Deps.Hooks.GoalEvaluatorLabel(); label != "" {
		msgs = append(msgs, "Evaluator: "+label)
	}
	return Result{
		Handled:      true,
		Messages:     msgs,
		SubmitPrompt: prompt,
	}
}

func handleGoalComplete(ctx *Context) Result {
	if err := ctx.Deps.Hooks.CompleteGoal(ctx.Args); err != nil {
		return ErrorResult(err)
	}
	return InfoResult("Goal marked complete.")
}

func handleGoalBlock(ctx *Context) Result {
	if err := ctx.Deps.Hooks.BlockGoal(ctx.Args); err != nil {
		return ErrorResult(err)
	}
	return InfoResult("Goal marked blocked.")
}

func handleGoalClear(ctx *Context) Result {
	if err := ctx.Deps.Hooks.ClearGoal(ctx.Args); err != nil {
		return ErrorResult(err)
	}
	return InfoResult("Goal cleared.")
}
