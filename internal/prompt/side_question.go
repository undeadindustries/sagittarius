package prompt

// SideQuestionSuffix returns the system instruction appended to forked /btw
// side-question sessions so the model inspects freely without mutating state
// or interfering with the main conversation.
func SideQuestionSuffix() string {
	return "## Side Question (/btw)\n\n" +
		"You are answering an isolated `/btw` side question branched from the main conversation. " +
		"Nothing in this side question is added back to the main conversation's context.\n\n" +
		"- You may read files, search code, run read-only inspection commands, and read external context (web/MCP) to verify your answer.\n" +
		"- Do NOT edit or write files, mutate workspace or external state, spawn subagents, or schedule background tasks unless the user explicitly asks you to.\n" +
		"- Keep your answer concise, accurate, and direct."
}
