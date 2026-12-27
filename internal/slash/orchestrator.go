package slash

import (
	"fmt"
	"strings"
)

func orchestratorCommand() Command {
	return Command{
		Name:        "orchestrator",
		Description: "Toggle multi-model auto-routing across modes and subagents (on|off|status)",
		Args:        "[on|off|status] [chat|project|global]",
		SubCommands: []Command{
			{
				Name:        "status",
				Description: "Show Orchestrator routing status and configured role overrides",
				Handler:     handleOrchestratorStatus,
			},
			{
				Name:        "on",
				Description: "Enable Orchestrator auto-routing using saved mode and subagent overrides",
				Args:        "[chat|project|global]",
				Handler:     handleOrchestratorOn,
			},
			{
				Name:        "off",
				Description: "Pause Orchestrator auto-routing (single-model mode; preserves saved overrides)",
				Args:        "[chat|project|global]",
				Handler:     handleOrchestratorOff,
			},
		},
		Handler: handleOrchestrator,
	}
}

func handleOrchestrator(ctx *Context) Result {
	args := strings.Fields(strings.TrimSpace(ctx.Args))
	if len(args) == 0 {
		return handleOrchestratorStatus(ctx)
	}
	switch strings.ToLower(args[0]) {
	case "status", "show":
		return handleOrchestratorStatus(ctx)
	case "on", "enable", "true":
		sub := *ctx
		sub.Args = strings.Join(args[1:], " ")
		return handleOrchestratorOn(&sub)
	case "off", "disable", "pause", "false":
		sub := *ctx
		sub.Args = strings.Join(args[1:], " ")
		return handleOrchestratorOff(&sub)
	default:
		return InfoResult("Usage: /orchestrator [on|off|status] [global|project]")
	}
}

func handleOrchestratorStatus(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Orchestrator status unavailable.")
	}
	active, configured, _, fullSummary := ctx.Deps.Hooks.OrchestratorStatus()
	switch {
	case active:
		return InfoResult(fmt.Sprintf("Orchestrator: active (%s)\nRun /orchestrator off to pause, or /modes and /subagents to edit routes.", fullSummary))
	case configured:
		return InfoResult(fmt.Sprintf("Orchestrator: paused (single-model mode; saved routes: %s)\nRun /orchestrator on to resume.", fullSummary))
	default:
		return InfoResult("Orchestrator: no routing overrides configured yet.\nAssign per-mode or subagent models in /modes or /subagents to activate Orchestrator auto-routing.")
	}
}

func handleOrchestratorOn(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Orchestrator control unavailable.")
	}
	parts := strings.Fields(strings.TrimSpace(ctx.Args))
	scope, err := trailingScope(parts, ctx.Deps.Documents)
	if err != nil {
		return InfoResult(err.Error())
	}
	resolved, err := ctx.Deps.Hooks.SetOrchestratorEnabled(ctx.Ctx, true, scope)
	if err != nil {
		return ErrorResult(err)
	}
	_, configured, compact, _ := ctx.Deps.Hooks.OrchestratorStatus()
	if !configured {
		return InfoResult(fmt.Sprintf("Orchestrator enabled (%s settings), but no overrides are configured yet. Use /modes or /subagents to assign models.", scope))
	}
	msg := fmt.Sprintf("Orchestrator active → %s (%s; %s)", resolved, compact, scope)
	if notice := ctx.Deps.Hooks.ContextFitNotice(); notice != "" {
		msg += "\n" + notice
	}
	return InfoResult(msg)
}

func handleOrchestratorOff(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Orchestrator control unavailable.")
	}
	parts := strings.Fields(strings.TrimSpace(ctx.Args))
	scope, err := trailingScope(parts, ctx.Deps.Documents)
	if err != nil {
		return InfoResult(err.Error())
	}
	resolved, err := ctx.Deps.Hooks.SetOrchestratorEnabled(ctx.Ctx, false, scope)
	if err != nil {
		return ErrorResult(err)
	}
	msg := fmt.Sprintf("Orchestrator paused → single-model mode (%s; saved overrides preserved in %s settings)", resolved, scope)
	if notice := ctx.Deps.Hooks.ContextFitNotice(); notice != "" {
		msg += "\n" + notice
	}
	return InfoResult(msg)
}
