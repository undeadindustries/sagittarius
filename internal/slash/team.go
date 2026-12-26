package slash

import (
	"context"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/modes"
)

// TeamHooks is an optional consumer-side interface implemented by daemon-backed
// session hooks to inspect and manage Team Lead grants, member attachments, and
// manual takeover without adding daemon-only methods to standalone test mocks.
type TeamHooks interface {
	HasTeamController() bool
	IsLeasedMember() bool
	LeasedByTitle() string
	TeamStatusText(ctx context.Context) (string, error)
	TeamGrantProject(ctx context.Context, hostID, root string) (string, error)
	TeamRevokeProject(ctx context.Context, hostID, root string) (string, error)
	TeamAttachSession(ctx context.Context, sessionID, roleName string) (string, error)
	TeamReleaseMember(ctx context.Context, ref string) (string, error)
	TeamSetPlanGate(ctx context.Context, require bool) (string, error)
	TeamTakeOver(ctx context.Context) (string, error)
}

func teamHooksOf(ctx *Context) (TeamHooks, bool) {
	if ctx == nil || ctx.Deps.Hooks == nil {
		return nil, false
	}
	th, ok := ctx.Deps.Hooks.(TeamHooks)
	if !ok || !th.HasTeamController() {
		return nil, false
	}
	return th, true
}

func isLeasedSession(ctx *Context) (bool, string) {
	th, ok := teamHooksOf(ctx)
	if !ok || !th.IsLeasedMember() {
		return false, ""
	}
	title := strings.TrimSpace(th.LeasedByTitle())
	if title == "" {
		title = "Team Lead"
	}
	return true, title
}

func teamLeadCommand() Command {
	return Command{
		Name:        "team-lead",
		Description: "Switch to Team Lead mode to coordinate specialist chats across granted projects",
		Handler:     noArgsModeHandler("team-lead", handleModeSetTeamLead),
	}
}

func handleModeSetTeamLead(ctx *Context) Result {
	return setInteractionMode(ctx, modes.ModeTeamLead)
}

func takeOverCommand() Command {
	return Command{
		Name:        "takeover",
		Description: "Revoke Team Lead control of this chat and resume manual input",
		MidTurn:     true,
		Handler: func(ctx *Context) Result {
			th, ok := teamHooksOf(ctx)
			if !ok {
				return InfoResult("Team takeover requires a daemon-managed session ('sagittarius' or 'sagittarius --attach').")
			}
			msg, err := th.TeamTakeOver(ctx.Ctx)
			if err != nil {
				return ErrorResult(err)
			}
			return InfoResult(msg)
		},
	}
}

func teamCommand() Command {
	return Command{
		Name:        "team",
		Description: "Manage Team Lead project grants, attached chats, and plan-approval guardrails",
		SubCommands: []Command{
			{
				Name:        "status",
				Description: "Show granted projects, Team Members, and plan-gate status",
				MidTurn:     true,
				Handler:     handleTeamStatus,
			},
			{
				Name:        "grant",
				Description: "Grant Team Lead access to a local or remote ([host:]path) project directory",
				Args:        "[host:]<project-path>",
				MidTurn:     true,
				Handler:     handleTeamGrant,
			},
			{
				Name:        "revoke",
				Description: "Revoke Team Lead access to a project directory",
				Args:        "[host:]<project-path>",
				MidTurn:     true,
				Handler:     handleTeamRevoke,
			},
			{
				Name:        "attach",
				Description: "Attach an existing idle chat session in a granted project as a Team Member",
				Args:        "<session-id> [role-name]",
				MidTurn:     true,
				Handler:     handleTeamAttach,
			},
			{
				Name:        "release",
				Description: "Release a leased Team Member (or 'all') back to manual control",
				Args:        "<member-id-or-name|all>",
				MidTurn:     true,
				Handler:     handleTeamRelease,
			},
			{
				Name:        "plan-gate",
				Description: "Require plan review before member edits (on|off)",
				Args:        "<on|off>",
				MidTurn:     true,
				Handler:     handleTeamPlanGate,
			},
		},
		Args:    "[status|grant <path>|revoke <path>|attach <id> [role]|release <ref>|plan-gate <on|off>]",
		MidTurn: true,
		Handler: handleTeamRoot,
	}
}

func handleTeamRoot(ctx *Context) Result {
	args := strings.TrimSpace(ctx.Args)
	if args == "" || strings.EqualFold(args, "status") {
		return handleTeamStatus(ctx)
	}
	parts := strings.Fields(args)
	head := strings.ToLower(parts[0])
	rest := strings.TrimSpace(strings.TrimPrefix(args, parts[0]))
	subCtx := *ctx
	subCtx.Args = rest
	switch head {
	case "grant":
		return handleTeamGrant(&subCtx)
	case "revoke":
		return handleTeamRevoke(&subCtx)
	case "attach":
		return handleTeamAttach(&subCtx)
	case "release":
		return handleTeamRelease(&subCtx)
	case "plan-gate":
		return handleTeamPlanGate(&subCtx)
	default:
		return InfoResult("Usage: /team [status | grant <path> | revoke <path> | attach <session-id> [role] | release <member|all> | plan-gate <on|off>]")
	}
}

func handleTeamStatus(ctx *Context) Result {
	th, ok := teamHooksOf(ctx)
	if !ok {
		return InfoResult("Team commands require the multi-session daemon ('sagittarius' or 'sagittarius --attach').")
	}
	txt, err := th.TeamStatusText(ctx.Ctx)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(txt)
}

func requireTeamLeadMode(ctx *Context) (Result, bool) {
	if ctx == nil || ctx.Deps.Hooks == nil {
		return InfoResult("Team commands require Team Lead mode. Switch with /team-lead first."), false
	}
	if mode, _ := ctx.Deps.Hooks.InteractionMode(); mode != modes.ModeTeamLead {
		return InfoResult("This command requires Team Lead mode. Switch with /team-lead first."), false
	}
	return Result{}, true
}

// parseTeamGrantTarget parses "[host:]<path>", preserving Windows drive
// prefixes (for example "C:\repo") as local paths and stripping matching
// surrounding single or double quotes.
func parseTeamGrantTarget(raw string) (hostID, root string) {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		return "", ""
	}
	if len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' {
		return "", s
	}
	if idx := strings.IndexByte(s, ':'); idx > 0 && !strings.ContainsAny(s[:idx], `/\`) {
		host := strings.TrimSpace(s[:idx])
		path := strings.TrimSpace(s[idx+1:])
		if len(path) >= 2 && ((path[0] == '"' && path[len(path)-1] == '"') || (path[0] == '\'' && path[len(path)-1] == '\'')) {
			path = strings.TrimSpace(path[1 : len(path)-1])
		}
		if host != "" && path != "" {
			return host, path
		}
	}
	return "", s
}

func handleTeamGrant(ctx *Context) Result {
	th, ok := teamHooksOf(ctx)
	if !ok {
		return InfoResult("Team commands require the multi-session daemon.")
	}
	if res, allowed := requireTeamLeadMode(ctx); !allowed {
		return res
	}
	hostID, root := parseTeamGrantTarget(ctx.Args)
	if root == "" {
		return InfoResult("Usage: /team grant [host:]<project-path>")
	}
	msg, err := th.TeamGrantProject(ctx.Ctx, hostID, root)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(msg)
}

func handleTeamRevoke(ctx *Context) Result {
	th, ok := teamHooksOf(ctx)
	if !ok {
		return InfoResult("Team commands require the multi-session daemon.")
	}
	if res, allowed := requireTeamLeadMode(ctx); !allowed {
		return res
	}
	hostID, root := parseTeamGrantTarget(ctx.Args)
	if root == "" {
		return InfoResult("Usage: /team revoke [host:]<project-path>")
	}
	msg, err := th.TeamRevokeProject(ctx.Ctx, hostID, root)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(msg)
}

func handleTeamAttach(ctx *Context) Result {
	th, ok := teamHooksOf(ctx)
	if !ok {
		return InfoResult("Team commands require the multi-session daemon.")
	}
	if res, allowed := requireTeamLeadMode(ctx); !allowed {
		return res
	}
	fields := strings.Fields(ctx.Args)
	if len(fields) == 0 {
		return InfoResult("Usage: /team attach <session-id> [role-name]")
	}
	role := ""
	if len(fields) > 1 {
		role = strings.Join(fields[1:], "-")
	}
	msg, err := th.TeamAttachSession(ctx.Ctx, fields[0], role)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(msg)
}

func handleTeamRelease(ctx *Context) Result {
	th, ok := teamHooksOf(ctx)
	if !ok {
		return InfoResult("Team commands require the multi-session daemon.")
	}
	if res, allowed := requireTeamLeadMode(ctx); !allowed {
		return res
	}
	ref := strings.TrimSpace(ctx.Args)
	if ref == "" {
		return InfoResult("Usage: /team release <member-id-or-name|all>")
	}
	msg, err := th.TeamReleaseMember(ctx.Ctx, ref)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(msg)
}

func handleTeamPlanGate(ctx *Context) Result {
	th, ok := teamHooksOf(ctx)
	if !ok {
		return InfoResult("Team commands require the multi-session daemon.")
	}
	if res, allowed := requireTeamLeadMode(ctx); !allowed {
		return res
	}
	arg := strings.ToLower(strings.TrimSpace(ctx.Args))
	if arg == "" {
		return handleTeamStatus(ctx)
	}
	switch arg {
	case "on", "true", "1":
		msg, err := th.TeamSetPlanGate(ctx.Ctx, true)
		if err != nil {
			return ErrorResult(err)
		}
		return InfoResult(msg)
	case "off", "false", "0":
		msg, err := th.TeamSetPlanGate(ctx.Ctx, false)
		if err != nil {
			return ErrorResult(err)
		}
		return InfoResult(msg)
	default:
		return InfoResult("Usage: /team plan-gate <on|off>")
	}
}
