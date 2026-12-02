package slash

// Command describes one slash command or subcommand entry in the registry.
type Command struct {
	Name        string
	Description string
	// Args is an optional short usage hint for arguments accepted after the
	// command path (e.g. "<tag> [force]").
	Args string
	// Interactive marks commands whose bare invocation (no arguments) opens an
	// interactive UI dialog overlay rather than completing synchronously.
	Interactive bool
	// MidTurn marks read-only or control commands safe to execute while a model
	// turn is in flight.
	MidTurn     bool
	Hidden      bool
	SubCommands []Command
	// Handler executes the command when no deeper subcommand matches.
	// Leaf commands and parent commands with takesArgs semantics use this.
	Handler func(ctx *Context) Result
	// ArgComplete returns argument-value candidates for this command's first
	// argument (e.g. provider ids for `/provider use`). It is used by the TUI
	// completer only and must be fast and read-only. argPrefix is the partial
	// token already typed (empty after a trailing space). A nil ArgComplete
	// means the command takes no completable arguments.
	ArgComplete func(deps Deps, argPrefix string) []string
	// OptionalArg marks a command whose ArgComplete candidates are suggestions
	// rather than a required argument. Accepting such a command from the
	// dropdown submits it as-is instead of waiting for a space: /chat resume
	// with no argument opens the session menu, so Enter must run it directly.
	OptionalArg bool
}

// MaxDescriptionLen is the fork limit for user-visible command descriptions.
const MaxDescriptionLen = 100
