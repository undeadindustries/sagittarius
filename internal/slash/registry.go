package slash

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Operation is a flattened, UI-independent descriptor for one slash command or
// subcommand in a Registry.
type Operation struct {
	Path        []string
	Description string
	Args        string
	Interactive bool
	MidTurn     bool
	Hidden      bool
}

// Registry holds the built-in slash command tree.
type Registry struct {
	commands []Command
}

// NewRegistry returns a registry with all built-in slash commands registered.
func NewRegistry() *Registry {
	r := &Registry{}
	r.registerBuiltins()
	return r
}

// List returns top-level commands (non-hidden only).
func (r *Registry) List() []Command {
	out := make([]Command, 0, len(r.commands))
	for _, cmd := range r.commands {
		if cmd.Hidden {
			continue
		}
		out = append(out, cmd)
	}
	return out
}

// Lookup resolves a slash path like ["provider", "list"] to a command.
func (r *Registry) Lookup(path []string) *Command {
	if len(path) == 0 {
		return nil
	}
	current := r.List()
	var matched *Command
	for _, part := range path {
		found := lookupCommand(current, part)
		if found == nil {
			return matched
		}
		matched = found
		if len(found.SubCommands) == 0 {
			return matched
		}
		current = found.SubCommands
	}
	return matched
}

// LookupExact resolves path to the exact command node matching every segment
// (including hidden scripting subcommands), returning nil if any segment does
// not match. canonicalPath returns each matched command's canonical Name.
func (r *Registry) LookupExact(path []string) (*Command, []string) {
	if r == nil || len(path) == 0 {
		return nil, nil
	}
	current := r.commands
	canonical := make([]string, 0, len(path))
	var matched *Command
	for i, part := range path {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, nil
		}
		found := lookupCommand(current, part)
		if found == nil {
			return nil, nil
		}
		matched = found
		canonical = append(canonical, found.Name)
		if i < len(path)-1 {
			current = found.SubCommands
		}
	}
	return matched, canonical
}

// Operations returns a flattened, deterministically sorted slice containing
// every command and subcommand registered in r.
func (r *Registry) Operations() []Operation {
	if r == nil {
		return nil
	}
	var out []Operation
	var walk func(prefix []string, cmds []Command)
	walk = func(prefix []string, cmds []Command) {
		for _, cmd := range cmds {
			p := append(slices.Clone(prefix), cmd.Name)
			out = append(out, Operation{
				Path:        p,
				Description: cmd.Description,
				Args:        cmd.Args,
				Interactive: cmd.Interactive,
				MidTurn:     cmd.MidTurn,
				Hidden:      cmd.Hidden,
			})
			if len(cmd.SubCommands) > 0 {
				walk(p, cmd.SubCommands)
			}
		}
	}
	walk(nil, r.commands)
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(strings.Join(out[i].Path, " ")) < strings.ToLower(strings.Join(out[j].Path, " "))
	})
	return out
}

// RenderHelp returns a text table of commands and subcommands for /help.
func (r *Registry) RenderHelp() string {
	var b strings.Builder
	b.WriteString("Slash commands:\n\n")
	for _, cmd := range r.List() {
		writeCommandHelp(&b, cmd, "")
	}
	b.WriteString("\nInput / Tools:\n\n")
	fmt.Fprintf(&b, "  %-28s %s\n", "!<command>",
		"run a shell command here; output is not sent to the model. Tab types into it")
	fmt.Fprintf(&b, "  %-28s %s\n", "@path/to/file",
		"reference a file; its contents are sent to the model (tab to autocomplete)")
	fmt.Fprintf(&b, "  %-28s %s\n", "@skill:<name>",
		"load a skill's instructions for this message (tab to autocomplete)")
	fmt.Fprintf(&b, "  %-28s %s\n", "Web Tools",
		"google_web_search and web_fetch are available for any model (Gemini, Vertex AI, Gemini Enterprise, Brave, or DuckDuckGo)")

	b.WriteString("\nKeyboard shortcuts:\n\n")
	fmt.Fprintf(&b, "  %-28s %s\n", "Alt+1..4 (or ⌥+1..4)", "Switch mode (agent/plan/ask/debug)")
	fmt.Fprintf(&b, "  %-28s %s\n", "Shift+Tab", "Cycle mode (agent → plan → ask → debug)")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+Shift+M", "Cycle mode (alias of Shift+Tab)")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+/", "Cycle active models forward")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+Shift+P", "Cycle active models backward")
	fmt.Fprintf(&b, "  %-28s %s\n", "Alt+R (or ⌥+R)", "Cycle and save reasoning effort for active model")
	fmt.Fprintf(&b, "  %-28s %s\n", "Alt+Y (or ⌥+Y)", "Toggle yolo tool approval for this session")
	fmt.Fprintf(&b, "  %-28s %s\n", "Alt+T (or ⌥+T)", "Cycle color theme (default ↔ greyscale)")
	fmt.Fprintf(&b, "  %-28s %s\n", "Alt+M (or ⌥+M)", "Toggle mouse mode (wheel scroll, drag-to-copy)")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+T", "Toggle thinking box")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+Shift+D", "Export last provider request (/chat debug)")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+O", "Expand/collapse pasted text in place")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+X", "Cancel selected subagent in a task group")
	fmt.Fprintf(&b, "  %-28s %s\n", "Ctrl+B", "Open background process viewer")
	fmt.Fprintf(&b, "  %-28s %s\n", "PgUp/PgDn, Shift+Up/Down", "Scroll conversation")
	fmt.Fprintf(&b, "  %-28s %s\n", "Esc / Ctrl+C", "Cancel turn / Quit")

	return strings.TrimRight(b.String(), "\n")
}

func writeCommandHelp(b *strings.Builder, cmd Command, prefix string) {
	var name string
	if prefix == "" {
		name = "/" + cmd.Name
	} else {
		name = prefix + " " + cmd.Name
	}
	fmt.Fprintf(b, "  %-28s %s\n", name, cmd.Description)
	for _, sub := range visibleSubcommands(cmd) {
		writeCommandHelp(b, sub, name)
	}
}

func visibleSubcommands(cmd Command) []Command {
	out := make([]Command, 0, len(cmd.SubCommands))
	for _, sub := range cmd.SubCommands {
		if sub.Hidden {
			continue
		}
		out = append(out, sub)
	}
	return out
}

func (r *Registry) registerBuiltins() {
	r.commands = []Command{
		helpCommand(),
		aboutCommand(),
		btwCommand(),
		quitCommand(),
		resumeCommand(),
		chatCommand(),
		compressCommand(),
		copyCommand(),
		statsCommand(),
		initCommand(),
		clearCommand(),
		diffCommand(),
		undoCommand(),
		providerCommand(),
		modelCommand(),
		modelsCommand(),
		systemPromptCommand(),
		modesCommand(),
		orchestratorCommand(),
		subagentsCommand(),
		agentCommand(),
		planCommand(),
		proceedCommand(),
		askCommand(),
		debugCommand(),
		teamLeadCommand(),
		teamCommand(),
		takeOverCommand(),
		googleChatCommand(),
		memoryCommand(),
		constraintsCommand(),
		scratchpadCommand(),
		readOnlyCommand(),
		skillsCommand(),
		mcpCommand(),
		toolsCommand(),
		agentsCommand(),
		reasoningCommand(),
		modeCommand(),
		themeCommand(),
		mouseCommand(),
		screenCommand(),
		settingsCommand(),
		sudoCommand(),
		goalCommand(),
		grillCommand(),
		toolkitCommand(),
		updateCommand(),
		hooksCommand(),
		exportCommand(),
	}
	r.sortCommandTree(r.commands)
}

func (r *Registry) sortCommandTree(cmds []Command) {
	sort.Slice(cmds, func(i, j int) bool {
		return strings.ToLower(cmds[i].Name) < strings.ToLower(cmds[j].Name)
	})
	for i := range cmds {
		// Do not sort the reasoning levels (minimal -> high).
		if cmds[i].Name == "reasoning" {
			continue
		}
		if len(cmds[i].SubCommands) > 0 {
			r.sortCommandTree(cmds[i].SubCommands)
		}
	}
}
