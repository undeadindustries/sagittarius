package slash

import "strings"

func googleChatCommand() Command {
	return Command{
		Name:        "google-chat",
		Description: "Connect or disconnect this chat with your Google Chat 1:1 DM bridge",
		Args:        "[on|off|status|list]",
		MidTurn:     true,
		Handler: func(ctx *Context) Result {
			sub := strings.ToLower(strings.TrimSpace(ctx.Args))
			switch sub {
			case "", "status", "on", "off", "list":
				return InfoResult("Google Chat session bridging requires the multi-session daemon (Desktop app or 'sagittarius --attach'). For standalone CLI, run 'sagittarius --google-chat'.")
			default:
				return InfoResult("Usage: /google-chat [on|off|status|list]")
			}
		},
	}
}
