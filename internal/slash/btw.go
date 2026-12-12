package slash

func btwCommand() Command {
	return Command{
		Name:        "btw",
		Args:        "[<question>]",
		Description: "Ask a read-only side question without interrupting the conversation",
		Interactive: true,
		MidTurn:     true,
		Handler:     handleBtw,
	}
}

// handleBtw is the fallback handler when /btw is not intercepted by an
// interactive TUI or Desktop surface (e.g. --slash). Returning DialogBtw
// signals that /btw requires an interactive UI.
func handleBtw(_ *Context) Result {
	return DialogResult(DialogBtw)
}
