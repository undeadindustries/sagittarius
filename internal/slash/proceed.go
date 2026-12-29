package slash

import (
	"fmt"
	"strings"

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

	rawArg := strings.TrimSpace(ctx.Args)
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
			return ErrorResult(fmt.Errorf("no presented plan found; pass a path under docs/plans/ (usage: /proceed [docs/plans/<file>.md])"))
		}
	}

	prompt, err := planflow.ProceedPrompt(card, nil)
	if err != nil {
		return ErrorResult(err)
	}

	mode, _ := ctx.Deps.Hooks.InteractionMode()
	if busy, title := isLeadBusyOnSession(ctx); busy {
		return ErrorResult(fmt.Errorf("team lead %q is actively working — wait for it to pause or finish, or click Detach from Team first", title))
	}
	if mode == modes.ModeTeamLead {
		return ErrorResult(fmt.Errorf("/proceed is for workspace execution chats; in Team Lead mode, approve member plans via team_configure_member"))
	}
	if mode != modes.ModeAgent {
		if _, err := ctx.Deps.Hooks.SetInteractionMode(ctx.Ctx, modes.ModeAgent); err != nil {
			return ErrorResult(fmt.Errorf("switch to agent mode: %w", err))
		}
	}

	return Result{
		Handled:      true,
		SubmitPrompt: prompt,
	}
}
