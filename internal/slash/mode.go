package slash

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/modes"
)

func modeCommand() Command {
	return Command{
		Name:        "mode",
		Description: "Show or switch Sagittarius interaction mode (model routing)",
		SubCommands: []Command{
			{
				Name:        "show",
				Description: "Show the active interaction mode and resolved model",
				Handler:     handleModeShow,
			},
			{
				Name:        "agent",
				Description: "Switch to normal agent mode (default model routing)",
				Handler:     handleModeSetAgent,
			},
			{
				Name:        "plan",
				Description: "Switch to plan mode (uses modes.plan.model when configured)",
				Handler:     handleModeSetPlan,
			},
			{
				Name:        "ask",
				Description: "Switch to ask mode (uses modes.ask.model when configured)",
				Handler:     handleModeSetAsk,
			},
			{
				Name:        "debug",
				Description: "Switch to debug mode (verbose logging; optional model override)",
				Handler:     handleModeSetDebug,
			},
			{
				Name:        "team-lead",
				Description: "Switch to Team Lead mode (coordinate specialist chats across granted projects)",
				Handler:     handleModeSetTeamLead,
			},
			{
				Name:        "settings",
				Description: "Edit mode overrides (alias for /modes)",
				Interactive: true,
				Handler:     func(_ *Context) Result { return DialogResult(DialogModes) },
			},
		},
		Args:    "[show|set <mode>|agent|plan|ask|debug|team-lead]",
		Handler: handleModeRoot,
	}
}

// agentCommand, planCommand, askCommand, and debugCommand are top-level
// shortcuts for "/mode <name>" — the primary, high-frequency action (switch
// now) gets a one-word command; "/mode" remains for discovery/compat and
// "/modes" remains the per-mode override editor. They take no arguments and
// no subcommands: the mode name is the entire command.
func agentCommand() Command {
	return Command{
		Name:        "agent",
		Description: "Switch to agent mode (shortcut for /mode agent)",
		Handler:     noArgsModeHandler("agent", handleModeSetAgent),
	}
}

func planCommand() Command {
	return Command{
		Name:        "plan",
		Description: "Switch to plan mode (shortcut for /mode plan)",
		Handler:     noArgsModeHandler("plan", handleModeSetPlan),
	}
}

func askCommand() Command {
	return Command{
		Name:        "ask",
		Description: "Switch to ask mode (shortcut for /mode ask)",
		Handler:     noArgsModeHandler("ask", handleModeSetAsk),
	}
}

func debugCommand() Command {
	return Command{
		Name:        "debug",
		Description: "Switch to debug mode (shortcut for /mode debug)",
		Handler:     noArgsModeHandler("debug", handleModeSetDebug),
	}
}

// noArgsModeHandler wraps a mode-switch handler so the top-level shortcuts
// reject trailing arguments instead of silently ignoring them (e.g.
// "/agent reload" must not switch mode and drop "reload").
func noArgsModeHandler(name string, h func(*Context) Result) func(*Context) Result {
	return func(ctx *Context) Result {
		if strings.TrimSpace(ctx.Args) != "" {
			return InfoResult("Usage: /" + name)
		}
		return h(ctx)
	}
}

func handleModeShow(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Mode commands unavailable.")
	}
	mode, model := ctx.Deps.Hooks.InteractionMode()
	return InfoResult(modes.DescribeMode(mode, model))
}

func handleModeSetAgent(ctx *Context) Result {
	return setInteractionMode(ctx, modes.ModeAgent)
}

func handleModeSetPlan(ctx *Context) Result {
	return setInteractionMode(ctx, modes.ModePlan)
}

func handleModeSetAsk(ctx *Context) Result {
	return setInteractionMode(ctx, modes.ModeAsk)
}

func handleModeSetDebug(ctx *Context) Result {
	return setInteractionMode(ctx, modes.ModeDebug)
}

func handleModeRoot(ctx *Context) Result {
	args := strings.TrimSpace(ctx.Args)
	if args == "" || strings.EqualFold(args, "show") {
		return handleModeShow(ctx)
	}
	parts := strings.Fields(args)
	head := strings.ToLower(parts[0])
	switch head {
	case "set":
		if len(parts) < 2 {
			return InfoResult("Usage: /mode set <agent|plan|ask|debug|team-lead>")
		}
		mode, err := modes.ParseMode(parts[1])
		if err != nil {
			return InfoResult(err.Error())
		}
		return setInteractionMode(ctx, mode)
	case "agent", "plan", "ask", "debug", "team-lead", "lead":
		mode, err := modes.ParseMode(head)
		if err != nil {
			return InfoResult(err.Error())
		}
		return setInteractionMode(ctx, mode)
	default:
		mode, err := modes.ParseMode(head)
		if err != nil {
			return InfoResult("Unknown sub-command '" + head + "'. Expected: show, set <mode>, or agent | plan | ask | debug | team-lead.")
		}
		return setInteractionMode(ctx, mode)
	}
}

func setInteractionMode(ctx *Context, mode modes.Mode) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Mode commands unavailable.")
	}
	model, err := ctx.Deps.Hooks.SetInteractionMode(ctx.Ctx, mode)
	if err != nil {
		return ErrorResult(err)
	}
	msg := fmt.Sprintf("Switched to %s. %s", mode.String(), modes.DescribeMode(mode, model))
	lifted, err := liftReadOnlyForMode(ctx, mode)
	if err != nil {
		return ErrorResult(err)
	}
	if lifted {
		msg += " Read-only posture lifted."
	}
	if notice := ctx.Deps.Hooks.ContextFitNotice(); notice != "" {
		msg += "\n" + notice
	}
	return InfoResult(msg)
}

// liftReadOnlyForMode clears the durable read-only posture when the user
// explicitly switches into a mutating mode. Asking for agent or debug is a
// request to make changes, and leaving the posture set would deny every write
// with no hint that a second, separate gate is responsible. Plan and ask are
// read-only regardless, so the posture is left untouched there and survives a
// round trip through them. This lives on the slash path deliberately: the
// provider dialog re-applies the current mode through Hooks.SetInteractionMode
// after a rebuild, and that is not a user asking for anything.
func liftReadOnlyForMode(ctx *Context, mode modes.Mode) (bool, error) {
	if mode != modes.ModeAgent && mode != modes.ModeDebug {
		return false, nil
	}
	if !ctx.Deps.Hooks.ReadOnlyActive() {
		return false, nil
	}
	if err := ctx.Deps.Hooks.SetReadOnly(false); err != nil {
		return false, fmt.Errorf("lift read-only posture: %w", err)
	}
	return true, nil
}
