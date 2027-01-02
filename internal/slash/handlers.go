package slash

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agents"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/version"
)

func helpCommand() Command {
	return Command{
		Name:        "help",
		Description: "List slash commands and subcommands",
		Handler: func(ctx *Context) Result {
			reg := NewRegistry()
			return InfoResult(reg.RenderHelp())
		},
	}
}

func settingsCommand() Command {
	return Command{
		Name:        "settings",
		Description: "Browse and edit global and project settings",
		Interactive: true,
		Handler:     func(_ *Context) Result { return DialogResult(DialogSettings) },
	}
}

func aboutCommand() Command {
	return Command{
		Name:        "about",
		Description: "Show version info. Share this information when filing issues.",
		Handler:     handleAbout,
	}
}

// handleAbout renders the CLI version, Go toolchain, and platform so users can
// paste it into bug reports.
func handleAbout(_ *Context) Result {
	var sb strings.Builder
	sb.WriteString("Sagittarius CLI\n")
	sb.WriteString("Version: " + version.String() + "\n")
	sb.WriteString("Go: " + runtime.Version() + "\n")
	sb.WriteString("OS/Arch: " + runtime.GOOS + "/" + runtime.GOARCH)
	return InfoResult(sb.String())
}

func compressCommand() Command {
	return Command{
		Name:        "compress",
		Description: "Replace the chat context with a summary to save tokens",
		Handler:     handleCompress,
	}
}

// handleCompress manually compresses the conversation context into a summary.
func handleCompress(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Compression unavailable.")
	}
	msg, err := ctx.Deps.Hooks.ForceCompressHistory(ctx.Ctx)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(msg)
}

func quitCommand() Command {
	return Command{
		Name:        "quit",
		Description: "Exit the interactive session",
		Handler: func(_ *Context) Result {
			return Result{Handled: true, Quit: true}
		},
	}
}

func providerCommand() Command {
	return Command{
		Name:        "providers",
		Description: "Manage providers — edit connections, API keys, and activate models per provider",
		Interactive: true,
		Handler:     handleProviders,
	}
}

// handleProviders opens the interactive providers wizard (menu-first, no
// subcommands). The TUI consumes the dialog result and drives every provider
// operation; headless mode never processes slash commands.
func handleProviders(_ *Context) Result {
	return DialogResult(DialogProviders)
}

func modelCommand() Command {
	return Command{
		Name:        "model",
		Description: "Pick the current {Provider}/{Model} — opens a picker, or takes {provider}/{model} (add --project to save it for this project only)",
		Args:        "[--project] [<provider>/<model>]",
		Interactive: true,
		Handler:     handleModelPick,
		ArgComplete: func(deps Deps, argPrefix string) []string {
			flag := ""
			if rest, ok := strings.CutPrefix(argPrefix, modelProjectFlag+" "); ok {
				flag, argPrefix = modelProjectFlag+" ", rest
			}
			pairs := deps.Hooks.AllActiveModels()
			var out []string
			for _, p := range pairs {
				label := p.DisplayID + "/" + p.Model
				if strings.HasPrefix(label, argPrefix) {
					out = append(out, flag+label)
				}
			}
			return out
		},
	}
}

// modelProjectFlag saves a direct /model pick to the project settings file
// instead of the global one.
const (
	modelProjectFlag = "--project"
	modelChatFlag    = "--chat"
)

// parseModelArgs splits /model's arguments into the {provider}/{model} pick
// and the save scope. The flag may come before or after the pick.
func parseModelArgs(args string) (pick string, scope config.SettingScope, err error) {
	scope = config.ScopeGlobal
	var rest []string
	for field := range strings.FieldsSeq(args) {
		switch strings.ToLower(field) {
		case modelProjectFlag, "-p":
			scope = config.ScopeProject
			continue
		case modelChatFlag, "-c":
			scope = config.ScopeChat
			continue
		case "--global", "-g":
			scope = config.ScopeGlobal
			continue
		}
		rest = append(rest, field)
	}
	if len(rest) > 1 {
		return "", scope, fmt.Errorf("/model: expected one {provider}/{model}, got %q", strings.Join(rest, " "))
	}
	if len(rest) == 1 {
		pick = rest[0]
	}
	return pick, scope, nil
}

// handleModelPick selects a model directly when an argument is provided, or
// opens the picker dialog for interactive selection. A bare --project opens
// the picker too; the picker has its own scope switch.
func handleModelPick(ctx *Context) Result {
	arg, scope, err := parseModelArgs(ctx.Args)
	if err != nil {
		return ErrorResult(err)
	}
	if arg == "" {
		return DialogResult(DialogModelPick)
	}
	// Parse "{DisplayID}/{model}" or "{canonicalID}/{model}".
	parts := strings.SplitN(arg, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ErrorResult(fmt.Errorf("/model: expected {provider}/{model}, got %q", arg))
	}
	displayOrID := parts[0]
	model := parts[1]
	// Resolve display id to canonical id by scanning the active-model list.
	pairs := ctx.Deps.Hooks.AllActiveModels()
	providerID := ""
	for _, p := range pairs {
		if (p.DisplayID == displayOrID || p.ProviderID == displayOrID) && p.Model == model {
			providerID = p.ProviderID
			break
		}
	}
	if providerID == "" {
		return ErrorResult(fmt.Errorf("/model: %q is not in the active model list; run /model to see available models", arg))
	}
	resolved, err := ctx.Deps.Hooks.SelectCurrentModel(ctx.Ctx, providerID, model, scope)
	if errors.Is(err, config.ErrNoProjectScope) {
		return ErrorResult(fmt.Errorf("/model %s: this session has no project settings file; start Sagittarius inside a project folder: %w", modelProjectFlag, err))
	}
	if err != nil {
		return ErrorResult(err)
	}
	msg := fmt.Sprintf("Model → %s/%s", displayOrID, model)
	switch scope {
	case config.ScopeChat:
		msg += " (saved for this chat)"
	case config.ScopeProject:
		msg += " (saved for this project)"
	}
	if resolved != "" && resolved != model {
		msg += fmt.Sprintf(" (mode override active: using %s)", resolved)
	}
	if notice := ctx.Deps.Hooks.ContextFitNotice(); notice != "" {
		msg += "\n" + notice
	}
	return InfoResult(msg)
}

func modelsCommand() Command {
	return Command{
		Name:        "models",
		Description: "Edit per-model settings (temperature, context limit, reasoning effort) — opens an interactive menu",
		Interactive: true,
		Handler:     handleModels,
	}
}

func systemPromptCommand() Command {
	return Command{
		Name:        "system-prompt",
		Description: "Set or clear the system prompt (chat, project, or global). Opens a picker, or accepts a preset id, custom prompt name, or 'clear' with optional --chat/--project/--global",
		Args:        "[<preset|custom|clear>] [--chat|--project|--global]",
		Interactive: true,
		Handler:     handleSystemPrompt,
		ArgComplete: systemPromptArgComplete,
	}
}

// systemPromptArgComplete lists built-in preset ids, "clear", then saved custom
// prompt names. Custom names are read when completion runs, like checkpoint
// tags, so a prompt saved in another session shows up without a restart.
func systemPromptArgComplete(deps Deps, argPrefix string) []string {
	var out []string
	for _, p := range config.SortedSystemPromptPresets() {
		if strings.HasPrefix(p.ID, argPrefix) {
			out = append(out, p.ID)
		}
	}
	if strings.HasPrefix("clear", argPrefix) {
		out = append(out, "clear")
	}
	if deps.Hooks == nil {
		return out
	}
	names, err := deps.Hooks.ListCustomPrompts()
	if err != nil {
		return out
	}
	return append(out, filterByPrefix(names, argPrefix)...)
}

// parseSystemPromptArgs parses `/system-prompt [<name>|clear] [--global|--project|global|project]`.
// Default scope is Project (falling back to Global in home directory when
// scopeSet is false).
func parseSystemPromptArgs(raw string) (presetID string, clearSelection bool, scope config.SettingScope, scopeSet bool, err error) {
	scope = config.ScopeProject
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return "", false, scope, false, nil
	}
	var positional []string
	for _, tok := range fields {
		switch strings.ToLower(tok) {
		case "--chat", "-c":
			scope = config.ScopeChat
			scopeSet = true
		case "--global", "-g":
			scope = config.ScopeGlobal
			scopeSet = true
		case "--project", "-p":
			scope = config.ScopeProject
			scopeSet = true
		default:
			positional = append(positional, tok)
		}
	}
	if len(positional) == 2 && !scopeSet {
		if strings.EqualFold(positional[1], "chat") {
			scope = config.ScopeChat
			scopeSet = true
			positional = positional[:1]
		} else {
			parsed, sErr := parseScope(positional[1])
			if sErr != nil {
				return "", false, scope, false, sErr
			}
			scope = parsed
			scopeSet = true
			positional = positional[:1]
		}
	} else if len(positional) > 1 {
		return "", false, scope, scopeSet, fmt.Errorf("/system-prompt: unexpected arguments %q (usage: /system-prompt [<preset|custom|clear>] [--chat|--project|--global])", strings.Join(positional, " "))
	}
	if len(positional) == 0 {
		return "", false, scope, scopeSet, nil
	}
	if strings.EqualFold(positional[0], "clear") || strings.EqualFold(positional[0], "reset") {
		return "", true, scope, scopeSet, nil
	}
	return positional[0], false, scope, scopeSet, nil
}

// handleSystemPrompt opens the picker when no selection argument is given, or
// applies/clears a preset id or custom prompt name directly for headless use.
func handleSystemPrompt(ctx *Context) Result {
	presetID, clearSel, scope, scopeSet, err := parseSystemPromptArgs(ctx.Args)
	if err != nil {
		return ErrorResult(err)
	}
	if presetID == "" && !clearSel {
		return DialogResult(DialogSystemPrompt)
	}
	if scopeSet && scope == config.ScopeProject && ctx.Deps.Documents != nil && !ctx.Deps.Documents.ProjectAvailable() {
		return ErrorResult(fmt.Errorf("/system-prompt --project: this session has no project settings file; start Sagittarius inside a project folder: %w", config.ErrNoProjectScope))
	}
	msg, err := ctx.Deps.Hooks.ApplySystemPromptPreset(ctx.Ctx, presetID, scope)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(msg)
}

// handleModels opens the per-model settings editor dialog.
func handleModels(_ *Context) Result {
	return DialogResult(DialogModels)
}

func modesCommand() Command {
	return Command{
		Name:        "modes",
		Description: "Edit mode overrides (assign a {Provider}/{Model} to a mode or clear to default) — opens an interactive menu",
		Interactive: true,
		SubCommands: []Command{
			{
				Name:        "override",
				Hidden:      true, // headless/scripting; bare /modes opens the interactive editor
				Description: "Set a mode routing override headlessly (scope: chat|project|global; default project)",
				Args:        "<agent|plan|ask|debug|team-lead> <Provider/Model> [chat|project|global]",
				Interactive: true,
				Handler:     handleModesOverride,
			},
			{
				Name:        "clear",
				Hidden:      true,
				Description: "Clear a mode routing override headlessly",
				Args:        "<agent|plan|ask|debug|team-lead> [chat|project|global]",
				Interactive: true,
				Handler:     handleModesClear,
			},
		},
		Handler: handleModes,
	}
}

// handleModes opens the mode-override editor dialog.
func handleModes(_ *Context) Result {
	return DialogResult(DialogModes)
}

// handleModesOverride sets a mode override headlessly:
//
//	/modes override <agent|plan|ask|debug> <Provider/Model> [global|project]
func handleModesOverride(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Mode override unavailable.")
	}
	parts := strings.Fields(strings.TrimSpace(ctx.Args))
	if len(parts) < 2 {
		// Incomplete headless invocation (e.g. autocomplete picked "override");
		// open the interactive editor instead of printing usage.
		return DialogResult(DialogModes)
	}
	modeName := strings.ToLower(parts[0])
	pair := parts[1]
	scope, err := trailingScope(parts[2:], ctx.Deps.Documents)
	if err != nil {
		return InfoResult(err.Error())
	}
	slash := strings.SplitN(pair, "/", 2)
	if len(slash) != 2 || slash[0] == "" || slash[1] == "" {
		return InfoResult("Model must be in Provider/Model format, e.g. openrouter/qwen/qwen3-235b-a22b")
	}
	if err := ctx.Deps.Hooks.SetModeOverride(ctx.Ctx, modeName, slash[0], slash[1], scope); err != nil {
		return ErrorResult(err)
	}
	return InfoResult(fmt.Sprintf("Mode %s override → %s (saved to %s settings)", modeName, pair, scope))
}

// handleModesClear clears a mode override headlessly:
//
//	/modes clear <agent|plan|ask|debug> [global|project]
func handleModesClear(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Mode override unavailable.")
	}
	parts := strings.Fields(strings.TrimSpace(ctx.Args))
	if len(parts) < 1 {
		return DialogResult(DialogModes)
	}
	modeName := strings.ToLower(parts[0])
	scope, err := trailingScope(parts[1:], ctx.Deps.Documents)
	if err != nil {
		return InfoResult(err.Error())
	}
	if err := ctx.Deps.Hooks.SetModeOverride(ctx.Ctx, modeName, "", "", scope); err != nil {
		return ErrorResult(err)
	}
	return InfoResult(fmt.Sprintf("Mode %s override cleared from %s settings", modeName, scope))
}

func parseScope(s string) (config.SettingScope, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "chat", "--chat", "-c":
		return config.ScopeChat, nil
	case "global", "user", "--global", "-g":
		return config.ScopeGlobal, nil
	case "project", "workspace", "--project", "-p":
		return config.ScopeProject, nil
	default:
		return config.ScopeProject, fmt.Errorf("unknown scope %q (expected chat, project, or global)", s)
	}
}

// defaultProjectScope returns ScopeProject when the session has (or may have)
// a distinct project settings tier, and falls back to ScopeGlobal when
// Documents reports no project tier (such as the home directory).
func defaultProjectScope(docs *config.Documents) config.SettingScope {
	if docs != nil && !docs.ProjectAvailable() {
		return config.ScopeGlobal
	}
	return config.ScopeProject
}

// trailingScope parses an optional trailing scope argument, defaulting to
// project scope when available and global scope otherwise. It rejects more than
// one trailing token so a typo cannot silently pass.
func trailingScope(parts []string, docs *config.Documents) (config.SettingScope, error) {
	if len(parts) == 0 {
		return defaultProjectScope(docs), nil
	}
	if len(parts) > 1 {
		return config.ScopeProject, fmt.Errorf("unexpected arguments %q (expected [chat|project|global])", strings.Join(parts, " "))
	}
	return parseScope(parts[0])
}

// MemoryEntry mirrors agent.MemoryEntry without importing internal/agent
// (which imports internal/slash to implement Hooks), keeping the two
// packages decoupled.
type MemoryEntry struct {
	Scope config.SettingScope
	Path  string
	Text  string
	Date  time.Time
}

// MemoryUsage is the rune usage of one MEMORY.md file.
type MemoryUsage struct {
	Scope    config.SettingScope
	Path     string
	Runes    int
	MaxRunes int
}

func memoryCommand() Command {
	return Command{
		Name:        "memory",
		Description: "Manage the facts Sagittarius remembers in MEMORY.md",
		SubCommands: []Command{
			{
				Name:        "add",
				Description: "Add a memory entry: /memory add [--project] <text> (default global MEMORY.md)",
				Args:        "[--project] <text>",
				Handler:     handleMemoryAdd,
			},
			{
				Name:        "list",
				Description: "List added memory entries, numbered for /memory remove",
				Handler:     handleMemoryList,
			},
			{
				Name:        "remove",
				Description: "Remove a memory entry: /memory remove <number> (see /memory list)",
				Args:        "<number>",
				Handler:     handleMemoryRemove,
			},
			{
				Name:        "compact",
				Description: "Preview a model-driven merge of MEMORY.md: /memory compact [--project]|apply|abort",
				Args:        "[--project|apply|abort]",
				Handler:     handleMemoryCompact,
			},
			{
				Name:        "reload",
				Description: "Reload memory files and the selected custom prompt into the system prompt",
				Handler:     handleMemoryReload,
			},
		},
	}
}

// handleMemoryAdd adds text as a new memory entry. Global scope is the
// default; "--project" as the first token switches to the project's MEMORY.md.
func handleMemoryAdd(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Memory unavailable.")
	}
	scope := config.ScopeGlobal
	text := strings.TrimSpace(ctx.Args)
	if rest, cut := cutLeadingFlag(text, "--project"); cut {
		scope = config.ScopeProject
		text = rest
	}
	if text == "" {
		return InfoResult("Usage: /memory add [--project] <text>")
	}
	path, err := ctx.Deps.Hooks.AddMemory(ctx.Ctx, text, scope)
	if err != nil {
		return ErrorResult(fmt.Errorf("add memory: %w", err))
	}
	return InfoResult(fmt.Sprintf("Added to %s", path))
}

// cutLeadingFlag removes flag from the start of args (as its own token) and
// reports whether it was present.
func cutLeadingFlag(args, flag string) (rest string, ok bool) {
	if args == flag {
		return "", true
	}
	if rest, found := strings.CutPrefix(args, flag+" "); found {
		return strings.TrimSpace(rest), true
	}
	return args, false
}

func handleMemoryList(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Memory unavailable.")
	}
	entries, usage, err := ctx.Deps.Hooks.ListMemories()
	if err != nil {
		return ErrorResult(fmt.Errorf("list memory: %w", err))
	}
	if len(entries) == 0 {
		return InfoResult("No memory entries. Add one with /memory add <text>.")
	}
	lines := make([]string, 0, len(entries)+len(usage)+1)
	for i, e := range entries {
		scope := e.Scope.String()
		if e.Date.IsZero() {
			lines = append(lines, fmt.Sprintf("%d. [%s] %s", i+1, scope, e.Text))
			continue
		}
		lines = append(lines, fmt.Sprintf("%d. [%s] (%s) %s", i+1, scope, e.Date.Format("2006-01-02"), e.Text))
	}
	if len(usage) > 0 {
		lines = append(lines, "")
		for _, u := range usage {
			lines = append(lines, formatMemoryUsage(u))
		}
	}
	return InfoResult(strings.Join(lines, "\n"))
}

func formatMemoryUsage(u MemoryUsage) string {
	label := u.Scope.String()
	if u.MaxRunes == 0 {
		return fmt.Sprintf("%s: %s runes (unlimited)", label, formatInt(u.Runes))
	}
	pct := 0
	if u.MaxRunes > 0 {
		pct = u.Runes * 100 / u.MaxRunes
	}
	return fmt.Sprintf("%s: %s / %s runes (%d%%)", label, formatInt(u.Runes), formatInt(u.MaxRunes), pct)
}

func formatInt(n int) string {
	s := strconv.Itoa(n)
	if n < 1000 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre == 0 {
		pre = 3
	}
	b.WriteString(s[:pre])
	for i := pre; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func handleMemoryRemove(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Memory unavailable.")
	}
	arg := strings.TrimSpace(ctx.Args)
	index, err := strconv.Atoi(arg)
	if err != nil {
		return InfoResult("Usage: /memory remove <number> (see /memory list)")
	}
	removed, err := ctx.Deps.Hooks.RemoveMemory(ctx.Ctx, index)
	if err != nil {
		return ErrorResult(fmt.Errorf("remove memory: %w", err))
	}
	return InfoResult(fmt.Sprintf("Removed: %s", removed))
}

// handleMemoryCompact previews, applies, or discards a model-driven merge of
// MEMORY.md. A bare call (optionally "--project") only previews: compaction
// deletes entries, and deletion stays a deliberate user action.
func handleMemoryCompact(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Memory unavailable.")
	}
	args := strings.TrimSpace(ctx.Args)

	switch args {
	case "apply":
		path, err := ctx.Deps.Hooks.ApplyMemoryCompact(ctx.Ctx)
		if err != nil {
			return ErrorResult(fmt.Errorf("apply compaction: %w", err))
		}
		return InfoResult(fmt.Sprintf("Compacted %s", path))
	case "abort":
		if err := ctx.Deps.Hooks.AbortMemoryCompact(); err != nil {
			return ErrorResult(fmt.Errorf("abort compaction: %w", err))
		}
		return InfoResult("Compaction discarded. Nothing was written.")
	}

	scope := config.ScopeGlobal
	if rest, cut := cutLeadingFlag(args, "--project"); cut {
		scope = config.ScopeProject
		args = rest
	}
	if args != "" {
		return InfoResult("Usage: /memory compact [--project] | /memory compact apply | /memory compact abort")
	}
	preview, err := ctx.Deps.Hooks.PreviewMemoryCompact(ctx.Ctx, scope)
	if err != nil {
		return ErrorResult(fmt.Errorf("compact memory: %w", err))
	}
	return InfoResult(preview)
}

func skillsCommand() Command {
	return Command{
		Name:        "skills",
		Description: "Manage agent skills (list, reload)",
		SubCommands: []Command{
			{
				Name:        "list",
				Description: "List discovered skills",
				Handler:     handleSkillsList,
			},
			{
				Name:        "reload",
				Description: "Reload discovered skills from disk and extensions",
				Handler:     handleSkillsReload,
			},
		},
		Handler: handleSkillsList,
	}
}

func mcpCommand() Command {
	return Command{
		Name:        "mcp",
		Description: "Manage MCP servers (add, edit, remove, reload) — opens an interactive wizard",
		Interactive: true,
		SubCommands: []Command{
			{
				Name:        "list",
				Description: "List configured MCP servers and status",
				Handler:     handleMCPList,
			},
			{
				Name:        "reload",
				Description: "Reload MCP servers and rediscover tools",
				Handler:     handleMCPReload,
			},
			{
				Name:        "auth",
				Description: "Sign in or manage OAuth for an MCP server — opens the MCP manager",
				Args:        "[server]",
				Interactive: true,
				Handler:     handleMCP,
			},
			{
				// Registered so the wizard appears in the subcommand
				// completion dropdown and /help; bare /mcp already opens it,
				// but an unregistered entry point is undiscoverable there.
				Name:        "settings",
				Description: "Open the interactive MCP server manager (same as bare /mcp)",
				Interactive: true,
				Handler:     handleMCP,
			},
		},
		Handler: handleMCP,
	}
}

// handleMCP opens the MCP server wizard, or lists servers as text in headless mode.
func handleMCP(_ *Context) Result {
	return DialogResult(DialogMCP)
}

func toolsCommand() Command {
	return Command{
		Name:        "tools",
		Description: "Browse the effective tool inventory (built-ins + MCP) — opens an interactive view",
		Interactive: true,
		SubCommands: []Command{
			{
				Name:        "list",
				Description: "List built-in and MCP tools as text",
				Handler:     handleToolsList,
			},
			{
				Name:        "desc",
				Description: "List tools with descriptions",
				Handler:     handleToolsDesc,
			},
		},
		Handler: handleTools,
	}
}

// handleTools opens the tool inventory overlay.
func handleTools(_ *Context) Result {
	return DialogResult(DialogTools)
}

func handleToolsList(ctx *Context) Result {
	return toolsTextResult(ctx, false)
}

func handleToolsDesc(ctx *Context) Result {
	return toolsTextResult(ctx, true)
}

func toolsTextResult(ctx *Context, withDesc bool) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Tools unavailable.")
	}
	lines := []string{"Built-in tools (not editable):"}
	for _, tool := range ctx.Deps.Hooks.BuiltinTools() {
		lines = append(lines, "  "+formatToolLine(tool.Name, tool.Description, withDesc))
	}

	inventory := ctx.Deps.Hooks.MCPToolInventory(ctx.Ctx)
	if len(inventory) == 0 {
		lines = append(lines, "", "No MCP servers configured.")
		return InfoResult(strings.Join(lines, "\n"))
	}
	for _, group := range inventory {
		header := fmt.Sprintf("%s (%s)", group.Server, group.Status)
		lines = append(lines, "", header+":")
		if group.Err != "" {
			lines = append(lines, "  error: "+group.Err)
			continue
		}
		if len(group.Tools) == 0 {
			lines = append(lines, "  (no tools)")
			continue
		}
		for _, tool := range group.Tools {
			state := "on"
			if !tool.Enabled {
				state = "off"
			}
			label := fmt.Sprintf("%s [%s]", tool.Name, state)
			lines = append(lines, "  "+formatToolLine(label, tool.Description, withDesc))
		}
	}
	return InfoResult(strings.Join(lines, "\n"))
}

func formatToolLine(name, description string, withDesc bool) string {
	if withDesc && strings.TrimSpace(description) != "" {
		return fmt.Sprintf("%s — %s", name, description)
	}
	return name
}

func agentsCommand() Command {
	return Command{
		Name:        "agents",
		Description: "Manage local agents (list, reload)",
		SubCommands: []Command{
			{
				Name:        "list",
				Description: "List discovered agent definitions",
				Handler:     handleAgentsList,
			},
			{
				Name:        "reload",
				Description: "Reload agent definitions from disk and extensions",
				Handler:     handleAgentsReload,
			},
		},
		Handler: handleAgentsList,
	}
}

func resumeCommand() Command {
	return Command{
		Name:        "resume",
		Description: "List sessions or show info about resuming (use --resume flag to resume on startup)",
		SubCommands: []Command{
			{
				Name:        "list",
				Description: "List available sessions for the current project",
				Handler:     handleResumeList,
			},
		},
		Handler: handleResumeList,
	}
}

func clearCommand() Command {
	return Command{
		Name:        "clear",
		Description: "Clear the current conversation history (start a fresh turn)",
		Handler:     handleClear,
	}
}

func handleResumeList(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Session commands unavailable.")
	}
	infos, err := ctx.Deps.Hooks.ListSessions()
	if err != nil {
		return ErrorResult(fmt.Errorf("list sessions: %w", err))
	}
	return InfoResult(session.FormatSessionList(infos))
}

func handleClear(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Clear unavailable.")
	}
	if err := ctx.Deps.Hooks.ClearHistory(); err != nil {
		return ErrorResult(fmt.Errorf("clear history: %w", err))
	}
	// ClearScrollback makes every surface drop the old transcript: the TUI
	// clears its blocks and the daemon emits scrollback_reset to GUI clients.
	res := InfoResult("Conversation history cleared. Starting fresh.")
	res.ClearScrollback = true
	return res
}

func handleMemoryReload(ctx *Context) Result {
	if err := ctx.Deps.Hooks.ReloadSystemInstruction(ctx.Ctx); err != nil {
		return ErrorResult(fmt.Errorf("reload memory: %w", err))
	}
	return InfoResult("Memory reloaded from AGENTS.md.")
}

// reloadHandler builds a slash handler that runs a reload hook and renders its
// result uniformly: `unavailable` shows when no hooks are wired, `label` tags any
// error, and `reload` performs the reload and returns the success message. It
// deduplicates the otherwise-identical /skills, /mcp, and /agents reload paths.
func reloadHandler(unavailable, label string, reload func(*Context) (string, error)) func(*Context) Result {
	return func(ctx *Context) Result {
		if ctx.Deps.Hooks == nil {
			return InfoResult(unavailable)
		}
		msg, err := reload(ctx)
		if err != nil {
			return ErrorResult(fmt.Errorf("%s: %w", label, err))
		}
		return InfoResult(msg)
	}
}

const skillsDisabledMessage = "Skills are turned off. Set sagittarius.skillsEnabled to true in /settings to use them."

func handleSkillsReload(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Skills reload unavailable.")
	}
	if !ctx.Deps.Hooks.SkillsEnabled() {
		return InfoResult(skillsDisabledMessage)
	}
	summary, err := ctx.Deps.Hooks.ReloadSkills(ctx.Ctx)
	if err != nil {
		return ErrorResult(fmt.Errorf("reload skills: %w", err))
	}
	return InfoResult(summary)
}

func handleSkillsList(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Skills unavailable.")
	}
	if !ctx.Deps.Hooks.SkillsEnabled() {
		return InfoResult(skillsDisabledMessage)
	}
	skillsList := ctx.Deps.Hooks.SkillList()
	if len(skillsList) == 0 {
		return InfoResult("No skills discovered.")
	}
	lines := []string{"Discovered skills:"}
	for _, skill := range skillsList {
		line := fmt.Sprintf("  %s — %s", skill.Name, skill.Description)
		if len(skill.OverriddenLocations) > 0 {
			line += fmt.Sprintf(" (overrides: %s)", strings.Join(skill.OverriddenLocations, ", "))
		}
		lines = append(lines, line)
	}
	return InfoResult(strings.Join(lines, "\n"))
}

var handleMCPReload = reloadHandler("MCP reload unavailable.", "reload mcp",
	func(ctx *Context) (string, error) { return ctx.Deps.Hooks.ReloadMCP(ctx.Ctx) })

func handleMCPList(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("MCP unavailable.")
	}
	states := ctx.Deps.Hooks.MCPStates()
	if len(states) == 0 {
		return InfoResult("No MCP servers configured.")
	}
	lines := []string{"MCP servers:"}
	for _, st := range states {
		statusLabel := string(st.Status)
		if st.Status == mcp.ServerAuthRequired {
			statusLabel = "sign-in required"
		}
		line := fmt.Sprintf("  %s: %s (%d tools)", st.Name, statusLabel, st.ToolCount)
		if st.LastError != "" && st.Status != mcp.ServerAuthRequired {
			line += " — " + st.LastError
		}
		lines = append(lines, line)
	}
	return InfoResult(strings.Join(lines, "\n"))
}

var handleAgentsReload = reloadHandler("Agents reload unavailable.", "reload agents",
	func(ctx *Context) (string, error) {
		summary, err := ctx.Deps.Hooks.ReloadAgents(ctx.Ctx)
		if err != nil {
			return "", err
		}
		return agents.FormatSummary(summary), nil
	})

func handleAgentsList(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Agents unavailable.")
	}
	defs := ctx.Deps.Hooks.AgentList()
	if len(defs) == 0 {
		return InfoResult("No agents discovered.")
	}
	lines := []string{"Discovered agents:"}
	for _, def := range defs {
		lines = append(lines, fmt.Sprintf("  %s — %s (%s)", def.Name, def.Description, def.Kind))
	}
	return InfoResult(strings.Join(lines, "\n"))
}

func hooksCommand() Command {
	return Command{
		Name:        "hooks",
		Description: "Manage lifecycle hooks (list, enable, disable, enable-all, disable-all, reload, test, trust, trust-all)",
		SubCommands: []Command{
			{
				Name:        "list",
				Description: "List configured lifecycle hooks and status",
				Handler:     handleHooksList,
			},
			{
				Name:        "enable",
				Description: "Enable a specific hook by name or key",
				Args:        "<name>",
				Handler:     handleHooksEnable,
			},
			{
				Name:        "disable",
				Description: "Disable a specific hook by name or key",
				Args:        "<name>",
				Handler:     handleHooksDisable,
			},
			{
				Name:        "enable-all",
				Description: "Globally enable all lifecycle hooks",
				Handler:     handleHooksEnableAll,
			},
			{
				Name:        "disable-all",
				Description: "Globally disable all lifecycle hooks",
				Handler:     handleHooksDisableAll,
			},
			{
				Name:        "reload",
				Description: "Reload lifecycle hooks from settings files",
				Handler:     handleHooksReload,
			},
			{
				Name:        "test",
				Description: "Test-run a hook by name or key",
				Args:        "<name>",
				Handler:     handleHooksTest,
			},
			{
				Name:        "trust",
				Description: "Trust a project hook by name or key",
				Args:        "<name>",
				Handler:     handleHooksTrust,
			},
			{
				Name:        "trust-all",
				Description: "Trust every loaded project hook",
				Handler:     handleHooksTrustAll,
			},
		},
		Handler: handleHooksList,
	}
}

var handleHooksReload = reloadHandler("Hooks reload unavailable.", "reload hooks",
	func(ctx *Context) (string, error) {
		return ctx.Deps.Hooks.ReloadHooks(ctx.Ctx)
	})

func handleHooksList(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	list := ctx.Deps.Hooks.HooksList()
	if len(list) == 0 {
		return InfoResult("No lifecycle hooks configured.")
	}
	lines := []string{"Configured lifecycle hooks:"}
	for _, h := range list {
		status := "enabled"
		if !h.Enabled {
			status = "disabled"
		}
		trust := "trusted"
		if !h.Trusted {
			trust = "untrusted"
		}
		name := h.Name
		if name == "" {
			name = h.Command
		}
		lines = append(lines, fmt.Sprintf("  [%s, %s] %s (%s) — %s (%s)", status, trust, h.Event, h.Matcher, name, h.Source))
	}
	return InfoResult(strings.Join(lines, "\n"))
}

func handleHooksEnable(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	name := strings.TrimSpace(ctx.Args)
	if name == "" {
		return ErrorResult(errors.New("usage: /hooks enable <name>"))
	}
	ctx.Deps.Hooks.SetHookEnabled(name, true)
	return InfoResult(fmt.Sprintf("Enabled hook %q.", name))
}

func handleHooksDisable(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	name := strings.TrimSpace(ctx.Args)
	if name == "" {
		return ErrorResult(errors.New("usage: /hooks disable <name>"))
	}
	ctx.Deps.Hooks.SetHookEnabled(name, false)
	return InfoResult(fmt.Sprintf("Disabled hook %q.", name))
}

func handleHooksEnableAll(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	ctx.Deps.Hooks.SetHooksGlobalEnabled(true)
	return InfoResult("Globally enabled all hooks.")
}

func handleHooksDisableAll(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	ctx.Deps.Hooks.SetHooksGlobalEnabled(false)
	return InfoResult("Globally disabled all hooks.")
}

func handleHooksTest(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	name := strings.TrimSpace(ctx.Args)
	if name == "" {
		return ErrorResult(errors.New("usage: /hooks test <name>"))
	}
	res, err := ctx.Deps.Hooks.TestHook(ctx.Ctx, name)
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(res)
}

func handleHooksTrust(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	name := strings.TrimSpace(ctx.Args)
	if name == "" {
		return ErrorResult(errors.New("usage: /hooks trust <name>"))
	}
	if err := ctx.Deps.Hooks.TrustHook(name); err != nil {
		return ErrorResult(err)
	}
	return InfoResult(fmt.Sprintf("Trusted hook %q.", name))
}

func handleHooksTrustAll(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Hooks unavailable.")
	}
	if err := ctx.Deps.Hooks.TrustAllHooks(); err != nil {
		return ErrorResult(err)
	}
	return InfoResult("Trusted all project hooks.")
}
