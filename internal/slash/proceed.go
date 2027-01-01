package slash

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
)

func proceedCommand() Command {
	return Command{
		Name:        "proceed",
		Description: "Approve a plan and start implementing it in agent mode",
		Args:        "[<path>]",
		Handler:     handleProceed,
	}
}

func handleProceed(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return ErrorResult(fmt.Errorf("proceed unavailable: session hooks are not configured"))
	}
	if ctx.Deps.Hooks.TurnActive() {
		return ErrorResult(fmt.Errorf("a turn is already in progress; wait for it to finish before proceeding"))
	}

	skills, remainingArgs := extractLeadingSkillMentions(ctx.Args)
	rawArg := strings.TrimSpace(remainingArgs)
	if len(rawArg) >= 2 && ((rawArg[0] == '"' && rawArg[len(rawArg)-1] == '"') ||
		(rawArg[0] == '\'' && rawArg[len(rawArg)-1] == '\'')) {
		rawArg = strings.TrimSpace(rawArg[1 : len(rawArg)-1])
	}

	var (
		card planflow.Card
		err  error
	)
	if rawArg != "" {
		card, err = ctx.Deps.Hooks.ResolvePlanCard(rawArg)
		if err != nil {
			return ErrorResult(err)
		}
	} else {
		var ok bool
		card, ok = ctx.Deps.Hooks.LatestPlan()
		if !ok {
			return ErrorResult(fmt.Errorf("no presented plan found; pass a plan file path (usage: /proceed [<plan-file>.md])"))
		}
	}

	mode, _ := ctx.Deps.Hooks.InteractionMode()
	if busy, title := isLeadBusyOnSession(ctx); busy {
		return ErrorResult(fmt.Errorf("team lead %q is actively working — wait for it to pause or finish, or click Detach from Team first", title))
	}

	var prompt string
	if mode == modes.ModeTeamLead {
		prompt, err = planflow.ProceedTeamLeadPrompt(card, nil)
	} else {
		prompt, err = planflow.ProceedPrompt(card, nil)
	}
	if err != nil {
		return ErrorResult(err)
	}
	if len(skills) > 0 {
		prompt = prompt + "\n\n" + strings.Join(skills, " ")
	}

	if mode != modes.ModeAgent && mode != modes.ModeTeamLead {
		if _, err := ctx.Deps.Hooks.SetInteractionMode(ctx.Ctx, modes.ModeAgent); err != nil {
			return ErrorResult(fmt.Errorf("switch to agent mode: %w", err))
		}
	}

	if g := ctx.Deps.Hooks.GoalStatus(); g != nil && g.Status == goal.StatusBlocked {
		_, _ = ctx.Deps.Hooks.ResumeGoal("plan approved by user")
	}

	return Result{
		Handled:      true,
		SubmitPrompt: prompt,
	}
}
