package slash

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const sudoUsage = "Usage: /sudo <user> | off | status"

func sudoCommand() Command {
	return Command{
		Name:        "sudo",
		Description: "Run workspace tools as another user via sudo -u (<user> | off | status)",
		Args:        "<user>|off|status",
		SubCommands: []Command{
			{
				Name:        "off",
				Description: "Disable sudo -u elevation for this workspace",
				Handler:     handleSudoOff,
			},
			{
				Name:        "status",
				Description: "Show the active sudo -u user for this workspace",
				Handler:     handleSudoStatus,
			},
		},
		Handler: handleSudoRoot,
	}
}

func handleSudoRoot(ctx *Context) Result {
	args := strings.TrimSpace(ctx.Args)
	if args == "" {
		return handleSudoStatus(ctx)
	}
	fields := strings.Fields(args)
	if len(fields) != 1 {
		return InfoResult(sudoUsage)
	}
	arg := fields[0]
	switch strings.ToLower(arg) {
	case "status":
		return handleSudoStatus(ctx)
	case "off", "clear":
		return applyRunAsUser(ctx, "")
	}
	clean, err := config.ValidateRunAsUser(arg)
	if err != nil {
		return ErrorResult(err)
	}
	return applyRunAsUser(ctx, clean)
}

func handleSudoOff(ctx *Context) Result {
	if strings.TrimSpace(ctx.Args) != "" {
		return InfoResult(sudoUsage)
	}
	return applyRunAsUser(ctx, "")
}

func handleSudoStatus(ctx *Context) Result {
	if strings.TrimSpace(ctx.Args) != "" {
		return InfoResult(sudoUsage)
	}
	user := currentRunAsUser(ctx)
	if user == "" {
		return InfoResult("Workspace sudo elevation is off.\n" + sudoUsage)
	}
	return InfoResult(fmt.Sprintf("Workspace sudo elevation is active: sudo -u %s\n%s", user, sudoUsage))
}

func currentRunAsUser(ctx *Context) string {
	if ctx == nil {
		return ""
	}
	if ctx.Deps.GetRunAsUser != nil {
		return strings.TrimSpace(ctx.Deps.GetRunAsUser())
	}
	if ctx.Deps.Documents != nil {
		return config.ResolveRunAsUser(ctx.Deps.Documents.GlobalSnapshot(), ctx.Deps.Documents.WorkspaceKey())
	}
	return ""
}

func applyRunAsUser(ctx *Context, user string) Result {
	if ctx == nil || ctx.Deps.SetRunAsUser == nil {
		return ErrorResult(fmt.Errorf("sudo elevation is unavailable in this session"))
	}
	msg, err := ctx.Deps.SetRunAsUser(ctx.Ctx, user)
	if err != nil {
		return ErrorResult(err)
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		if user == "" {
			msg = "Workspace sudo elevation disabled."
		} else {
			msg = fmt.Sprintf("Workspace sudo elevation set to %s.", user)
		}
	}
	return InfoResult(msg)
}
