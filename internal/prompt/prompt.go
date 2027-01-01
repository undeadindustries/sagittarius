// Package prompt builds Sagittarius system prompts. It ports the gemini-cli
// programmer prompt (full + lite variants) adapted to Sagittarius's real tool
// set, behind a personality abstraction so additional personalities
// (sysadmin, assistant, ...) can be added later. The package is a leaf used only
// for prompt *construction*: it imports internal/config (personality constants +
// canonicalization) and internal/tools (wire-name constants), and nothing imports
// it back. Personality/variant *resolution* lives in internal/config
// (config.ResolvePersonality / config.ResolveVariant) so internal/provider and the
// runner can share it without importing prompt; callers convert the resolved
// config strings into prompt.Personality/prompt.Variant when building Options.
//
// Layout: prompt.go (types + shared core sections), personas.go (registry +
// stub assembly), programmer.go (programmer full/lite bodies).
package prompt

import (
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// Personality is what the agent is specialized for.
type Personality string

const (
	PersonalityProgrammer        Personality = config.PersonalityProgrammer
	PersonalitySysadmin          Personality = config.PersonalitySysadmin
	PersonalityPersonalAssistant Personality = config.PersonalityPersonalAssistant
	PersonalityCreativeAssistant Personality = config.PersonalityCreativeAssistant
	PersonalityTeamLead          Personality = config.PersonalityTeamLead
	// PersonalityAssistant is the legacy generic id, canonicalized to
	// personal-assistant during resolution.
	PersonalityAssistant Personality = config.PersonalityAssistant
)

// Variant selects prompt size. Full is the default rich prompt; Lite is the
// low-context port of the fork's local prompt for small-context models.
type Variant string

const (
	VariantFull Variant = "full"
	VariantLite Variant = "lite"
)

// DefaultPersonality and DefaultVariant are the built-in fallbacks at the
// bottom of the resolution chain.
const (
	DefaultPersonality = PersonalityProgrammer
	DefaultVariant     = VariantFull
)

// KnownPersonality reports whether p is a recognized personality id.
func KnownPersonality(p Personality) bool {
	return config.KnownPersonality(string(p))
}

// KnownVariant reports whether v is a recognized variant id (full or lite,
// case- and space-insensitive).
func KnownVariant(v Variant) bool {
	switch Variant(strings.ToLower(strings.TrimSpace(string(v)))) {
	case VariantFull, VariantLite:
		return true
	default:
		return false
	}
}

func normalizePersonality(p Personality) Personality {
	canon, _ := config.CanonicalPersonality(string(p))
	return Personality(canon)
}

func normalizeVariant(v Variant) Variant {
	if Variant(strings.ToLower(strings.TrimSpace(string(v)))) == VariantLite {
		return VariantLite
	}
	return VariantFull
}

// Identity describes the active model and provider so the prompt can give an
// honest self-identification line (ported from the fork's renderIdentity).
type Identity struct {
	// Model is the resolved model id (e.g. "gpt-4o", "qwen3"). The
	// "local-model" placeholder means "the server picks" and is treated as
	// unknown.
	Model string
	// ProviderName is the human-readable provider label (e.g. "OpenRouter").
	ProviderName string
}

// Options drives Build.
type Options struct {
	Personality Personality
	Variant     Variant
	Identity    Identity
	ToolNames   []string
	Interactive bool
	IsGitRepo   bool
	// OS is the host GOOS; empty means unknown, which suppresses the platform sentence.
	OS string
	// SymbolsEnabled reports whether the find_symbol tool is registered, so the
	// prompt can steer the model toward it for symbol lookups.
	// EditEnabled reports whether the edit tool is registered.
	EditEnabled    bool
	SymbolsEnabled bool
	MemoryEnabled  bool
	// ScratchpadEnabled reports whether update_scratchpad is registered, so the
	// prompt only teaches a tool the model can actually call.
	ScratchpadEnabled bool
	// WaitUntilEnabled reports whether wait_until is registered, so the prompt
	// pairs is_background with a condition wait instead of teaching sleep.
	WaitUntilEnabled bool
	// SkillsAvailable reports whether activate_skill is registered and at least
	// one skill is discovered, so the prompt only asks the model to check skills
	// when there are skills to check.
	SkillsAvailable bool
	// TaskEnabled reports whether the read-only research subagent tool (task)
	// is registered in the active mode.
	TaskEnabled bool
	// PlansDirDisplay is the active plans directory display prefix (for example
	// "~/.sagittarius/plans/<slug>" or ".sagittarius/plans"). Empty uses the
	// default "~/.sagittarius/plans/<project-slug>".
	PlansDirDisplay string
	// ProjectDirName is the active per-project metadata directory name (for
	// example ".sagittarius" or ".agents"). Empty defaults to ".sagittarius".
	ProjectDirName string
	// CodeTaskEnabled reports whether the write-capable coding subagent tool
	// (code_task) is registered in the active mode.
	CodeTaskEnabled bool
	// Environment is the session-start snapshot rendered as ## Environment;
	// nil omits the section. It must stay byte-stable for the whole session:
	// the system prompt is the cache prefix, so any change re-bills it.
	Environment *Environment
	// CustomBody is the text of a user-authored prompt from
	// ~/.sagittarius/prompts/. When non-empty it replaces the personality
	// prompt and Personality and Variant are ignored. The runner loads the
	// file; this package never touches the filesystem.
	CustomBody string
	// ToolsDisabled omits client-side workspace tool instructions, available-tool
	// listings, and tool-invocation mandates when the active provider disables tools.
	ToolsDisabled bool
}

// Environment is what the model would otherwise spend its first tool calls
// rediscovering. Fields are captured once per session; empty fields are
// omitted. Branch is non-empty only inside a git repository.
type Environment struct {
	// Date is the local calendar date (YYYY-MM-DD). Time of day is never
	// included because it would change the prompt on every rebuild.
	Date          string
	WorkDir       string
	Host          string
	Shell         string
	Branch        string
	Status        string
	RecentCommits string
}

// renderEnvironment formats opts.Environment, or returns "" when it is nil.
func renderEnvironment(opts Options) string {
	env := opts.Environment
	if env == nil {
		return ""
	}
	inRepo := env.Branch != ""
	header := "Snapshot taken at session start"
	if env.Date != "" {
		header += " (date: " + env.Date + ")"
	}
	header += "."
	if inRepo {
		if opts.ToolsDisabled || normalizePersonality(opts.Personality) == PersonalityTeamLead {
			header += " Git status may be out of date."
		} else {
			header += " Git status may be out of date; run `git status` for the current state."
		}
	}
	lines := []string{"## Environment", header}
	addField := func(label, value string) {
		if value = strings.TrimSpace(value); value != "" {
			lines = append(lines, "- "+label+": "+value)
		}
	}
	addField("Working directory", env.WorkDir)
	addField("Host", env.Host)
	addField("OS", osLabel(opts.OS))
	addField("Shell", env.Shell)
	if inRepo {
		addField("Git branch", env.Branch)
		if status := strings.TrimRight(env.Status, "\n"); status != "" {
			lines = append(lines, "- Git status:", "```", status, "```")
		} else {
			lines = append(lines, "- Git status: clean")
		}
		if commits := strings.TrimRight(env.RecentCommits, "\n"); commits != "" {
			lines = append(lines, "- Recent commits:", "```", commits, "```")
		}
	}
	return join(lines...)
}

const commandPresentationRulesBase = "## Presenting Commands to the User\n" +
	"- When giving commands for the user to run manually, ALWAYS put them inside markdown fenced code blocks (```bash ... ```). Keep lines under ~80 columns when practical.\n" +
	"- For commands that exceed ~80 columns, break them across lines at token boundaries using trailing backslash (`\\`) continuations or write a short multi-line script. NEVER assume or tell the user their terminal will soft-wrap long lines cleanly — Sagittarius hard-wraps terminal output to terminal width, which copies with literal newlines and breaks pasted commands."

const commandPresentationRules = commandPresentationRulesBase + "\n" +
	"- Prefer executing commands directly via `" + tools.ShellToolName + "` over asking the user to copy and paste them."

func renderCommandPresentationRules(toolsDisabled bool) string {
	if toolsDisabled {
		return commandPresentationRulesBase
	}
	return commandPresentationRules
}

const toolsDisabledDirective = "Client-side workspace tools are disabled for this provider. " +
	"Work from the conversation and any `@file` or `@skill:` context attached by the user, " +
	"and provide complete code blocks, diffs, or shell commands directly in your reply. " +
	"Never fabricate tool calls or claim to have edited files or executed commands."

func toolsDisabledSection(heading string) string {
	return join(
		heading,
		"",
		toolsDisabledDirective,
		"",
		"- Base every answer on the supplied context; if required files, outputs, or versions are missing, state what is needed or ask one clarifying question rather than guessing.",
		"- Provide complete, self-contained code or patches without elision placeholders (`// ... existing code ...`), and include exact verification commands for the user to run.",
	)
}

// Build returns the system prompt base (without user memory or mode suffix,
// which the runner appends). A non-empty CustomBody replaces the personality
// prompt; unknown personalities fall back to programmer.
func Build(opts Options) string {
	var base string
	if strings.TrimSpace(opts.CustomBody) != "" {
		base = customPrompt(opts)
	} else {
		base = buildForPersonality(opts)
	}
	omitShellPreference := opts.ToolsDisabled || normalizePersonality(opts.Personality) == PersonalityTeamLead
	return joinSections([]string{base, renderEnvironment(opts), renderCommandPresentationRules(omitShellPreference)})
}

// renderIdentity builds the self-identification block. roleNoun completes the
// "You are Sagittarius, <roleNoun>." sentence and helpClause is the role summary
// that follows; the model-honesty sentence is identical across personalities.
func renderIdentity(id Identity, roleNoun, helpClause string) string {
	who := "You are Sagittarius, " + roleNoun + "."
	return who + " " + helpClause + "\n\n" + modelHonesty(id)
}

// modelHonesty is the self-identification sentence. It is separate from the
// "You are Sagittarius" line so a custom prompt, which owns its own identity,
// still keeps the model from claiming to be a different model.
func modelHonesty(id Identity) string {
	model := strings.TrimSpace(id.Model)
	known := model != "" && model != "local-model"
	providerName := strings.TrimSpace(id.ProviderName)
	if !known {
		return "If asked which AI model or LLM you are, answer honestly based on your own knowledge. Do not claim to be Google Gemini or any specific model unless you genuinely are that model."
	}
	via := ""
	if providerName != "" {
		via = " (via " + providerName + ")"
	}
	return "If asked which AI model or LLM you are, identify yourself accurately as " + model + via + ". Do not claim to be a different model."
}

// customPrompt assembles a user-authored prompt. The user's text comes first
// and owns the identity; the shared tool core follows so a pasted prompt does
// not lose tool-use rules, shell safety, or the answer-first rule for
// questions, which stays last (highest recency) as in every built-in prompt.
func customPrompt(opts Options) string {
	sections := []string{opts.CustomBody, modelHonesty(opts.Identity)}
	if opts.ToolsDisabled {
		sections = append(sections, toolsDisabledSection("## Workflow"))
		return joinSections(sections)
	}
	if opts.SkillsAvailable {
		sections = append(sections, skillsGuidance())
	}
	sections = append(sections,
		liteShellSafety(opts.Interactive, opts.WaitUntilEnabled),
		liteToolUsage(opts.SymbolsEnabled, opts.EditEnabled, opts.ScratchpadEnabled),
	)
	return joinSections(sections)
}

// The two working-memory rules, worded once and rendered in each persona's own
// list style below. Both counter the same failure: compression rewrites history
// to prose, so an exact path or decision from 200 turns ago is simply gone, and
// a model that does not know that will guess or ask the user to repeat itself.
var (
	scratchpadRule = "`" + tools.UpdateScratchpadToolName + "` keeps a short note outside the " +
		"conversation, so it survives context compression when ordinary messages do not. On a long " +
		"task, record the plan, the step you are on, and exact paths, ids, and decisions there. It " +
		"replaces the whole note, and you always see the current one in this prompt."
	sessionSearchRule = "If an exact earlier detail is no longer in context, call `" +
		tools.SearchSessionToolName + "` to find it in the transcript rather than guessing or " +
		"asking the user to repeat themselves. If the detail is already visible in this " +
		"conversation, answer from it directly — never search for what you can already see."
)

// workingMemoryGuidance renders the rules as bold-lead paragraphs, the lite
// prompts' style. The scratchpad half is gated on registration; search_session
// is unconditional because it is registered unconditionally.
func workingMemoryGuidance(scratchpadEnabled bool) string {
	paragraphs := []string{"**Recover, don't guess.** " + sessionSearchRule}
	if scratchpadEnabled {
		paragraphs = append([]string{"**Working memory.** " + scratchpadRule}, paragraphs...)
	}
	return strings.Join(paragraphs, "\n\n")
}

// workingMemoryBullets renders the same rules as list items, the full prompts'
// style. No trailing newline, so it composes with join like every other line.
func workingMemoryBullets(scratchpadEnabled bool) string {
	bullets := []string{"- **Recover, Don't Guess:** " + sessionSearchRule}
	if scratchpadEnabled {
		bullets = append([]string{"- **Working Memory:** " + scratchpadRule}, bullets...)
	}
	return strings.Join(bullets, "\n")
}

// skillsGuidance tells the model to check the activate_skill catalog as its
// first step. It is persona-neutral because any persona can need any skill (a
// sysadmin writing Python, an assistant answering a health question), and it
// sits before each persona's workflow because a model that has already read
// the files at high temperature usually goes straight to editing. Callers gate
// it on SkillsAvailable so users with no skills never see skill instructions.
func skillsGuidance() string {
	return join(
		"## Skills",
		"",
		"Before your first tool call on a new task, check the skills listed in `"+tools.ActivateSkillToolName+"`. If one clearly matches the task's language, framework, tools, or subject, call `"+tools.ActivateSkillToolName+"` for it in that first step, alongside any other calls, and follow its instructions. A skill already loaded in this conversation does not need activating again. If none match, continue without mentioning skills.",
	)
}

// Shared condensed sections used by programmer lite and stub personalities.

func liteToolUsage(symbolsEnabled, editEnabled, scratchpadEnabled bool) string {
	search := "**Search before reading.** Use `" + tools.GrepToolName + "` to find specific strings or patterns and `" + tools.ListDirectoryToolName + "` to explore directories. Do not read entire files unless necessary — target specific line ranges with `" + tools.ReadFileToolName + "`."
	if symbolsEnabled {
		search += " When you know a symbol name (function, type, class) and want its definition or call sites, prefer `" + tools.FindSymbolToolName + "` over `" + tools.GrepToolName + "`."
	}
	search += " Prefer `" + tools.ReadFileToolName + "` (200–400 line `start_line`/`end_line` windows), `" + tools.GrepToolName + "`, and `" + tools.ListDirectoryToolName + "` over `" + tools.ShellToolName + "` (`sed`, `awk`, `cat`, `head`, `tail`, `grep`), do not re-read files you just wrote unless checking an error, and never inspect `.sagittarius/` or internal temp directories."
	var write string
	if editEnabled {
		write = "**Always read before modifying.** If you are changing an existing file, prefer `edit` over `write_file` because it is faster and safer against truncation. Use `write_file` only to create new files or when intentionally rewriting the whole file. Read first to get the exact string."
	} else {
		write = "**Always read before modifying.** You cannot use patch/diff operations. Use `write_file` with the ENTIRE file contents."
	}

	return join(
		"## Tool Usage",
		"",
		search,
		"",
		write,
		"",
		"**No Placeholders:** NEVER use placeholders or elision (like `// ... existing code ...`) in file writes. Tools overwrite files entirely, so you must always provide the COMPLETE file content.",
		"",
		"**No Diff Format:** NEVER send unified-diff lines (`+` / `-` prefixes) or UI diff previews to `write_file`. It is not a patch tool — send the entire file body.",
		"",
		"**Prefer editing over creating.** Prefer updating existing source files over creating new ones. Creating test files is expected. Do not create documentation files unless explicitly asked.",
		"",
		workingMemoryGuidance(scratchpadEnabled),
		"",
		toolInvocationMandate(editEnabled),
	)
}

func liteWorkflow() string {
	return join(
		"## Workflow",
		"",
		"For each request:",
		"1. **Understand**: Clarify ambiguous requirements before acting. Ask the user if unsure.",
		"2. **Research**: Search and read relevant code to understand context before making changes.",
		"3. **Implement**: Make targeted changes. Prefer small, incremental edits over large rewrites.",
		"4. "+liteVerifyStep,
	)
}

// liteVerifyStep is shared by every lite workflow so the milestone and
// final-edit verification rule stays worded identically wherever it appears.
const liteVerifyStep = "**Verify**: after completing a cohesive set of changes — and always after your final edit before finishing — run the project's checks (lint, format, typecheck, build, tests) on the final version of each changed file — `" + tools.ProjectChecksToolName + "`, or the project's own scripts (`make lint`, `npm test`). Discover the checker from the project's config before falling back to language defaults; if it is not installed, say so once with the install command rather than skipping. An earlier passing check does not cover later edits."

func liteShellSafety(interactive bool, waitUntilEnabled bool) string {
	lines := []string{
		"## Shell Commands",
		"",
		"- Use `" + tools.ShellToolName + "` to run terminal commands.",
		"- Never run destructive or irreversible commands (rm -rf, DROP TABLE, force push) without explicit user confirmation.",
		"- Quote file paths that contain spaces.",
		"- Avoid interactive commands (e.g. `git rebase -i`); use non-interactive flags when available (`npm init -y`).",
		"- For a process that must outlive the turn — dev server, watcher, tail — use `run_shell_command`'s `is_background` parameter rather than detaching; Sagittarius tracks and can kill those.",
	}
	if waitUntilEnabled {
		lines = append(lines, waitUntilLiteBullet)
	}
	if interactive {
		lines = append(lines, "- Ask the user before running commands with significant side effects.")
	}
	return join(lines...)
}

const waitUntilLiteBullet = "- To wait for a condition (file exists, service active, HTTP 200), call `" + tools.WaitUntilToolName + "` with a read-only check. Do not sleep. Start long work with `is_background: true`, then `" + tools.WaitUntilToolName + "`."

const waitUntilFullBullet = "- **Wait for a condition:** After starting long-running work with `is_background`, call `" + tools.WaitUntilToolName + "` with a read-only check (`test -f`, `systemctl is-active`, `curl -sf`). Do not `sleep` and do not poll with `" + tools.ShellToolName + "` — a foreground sleep is auto-backgrounded at 30s and never wakes the turn."

func backgroundProcessesBullet(waitUntilEnabled bool) string {
	line := "- **Background Processes:** For a process that only needs to outlive the current turn — a dev server, a watcher, a tail — use `run_shell_command`'s `is_background` parameter instead of detaching. Sagittarius tracks those, captures their output, and can kill them by process group."
	if !waitUntilEnabled {
		return line
	}
	return line + "\n" + waitUntilFullBullet
}

func sysadminBackgroundBullet(waitUntilEnabled bool) string {
	line := "- For a process that only needs to outlive the current turn — a dev server, a watcher, a tail — use `run_shell_command`'s `is_background` parameter instead of detaching. Sagittarius tracks those, captures their output, and can kill them by process group; a `screen`, `tmux`, or `systemd-run` job escapes that tracking, so reserve it for work that must survive this session."
	if !waitUntilEnabled {
		return line
	}
	return line + "\n" + waitUntilFullBullet
}

func sysadminLiteBackgroundBullet(waitUntilEnabled bool) string {
	line := "- For turn-survival work (dev server), use `run_shell_command`'s `is_background` instead of detaching."
	if !waitUntilEnabled {
		return line
	}
	return line + "\n" + waitUntilLiteBullet
}

func liteGit() string {
	return join(
		"## Git",
		"",
		"- Never push to a remote repository unless the user explicitly asks.",
		"- Never force push to main/master.",
		"- Before committing, review changes with `git status` and `git diff HEAD`.",
		`- Write clear, concise commit messages focused on "why" not "what".`,
		"- After committing, confirm success with `git status`.",
	)
}

// toolInvocationMandate discourages premature stops where the model narrates an
// intended tool call but ends the turn without invoking it. The final two
// bullets are deliberately last (highest recency) because they are precedence
// rules over the action-pushing bullets above them: explicit scope restrictions
// first, and the answer-first rule for questions at the very end.
func toolInvocationMandate(editEnabled bool) string {
	mutatingTools := "`" + tools.WriteFileToolName + "`"
	if editEnabled {
		mutatingTools += ", `" + tools.EditToolName + "`,"
	}
	mutatingTools += " and mutating `" + tools.ShellToolName + "`"
	return join(
		"**Execute, don't narrate.** When a task requires tools, invoke them in the same response. Never end a turn with only text that promises a future action (e.g. \"Let me write...\", \"I will fix...\", \"I'll update that file\") without actually calling the tool.",
		"",
		"**Incomplete turns.** When the user has asked for a change and you know what to change but emit no tool calls, the turn failed: invoke the needed tools now, or ask one specific blocking question. Do not yield while actionable work remains undone.",
		"",
		"**Directives require tools.** For fix/implement/update/create requests, research with tools when needed, then mutate with `"+tools.WriteFileToolName+"` or `"+tools.ShellToolName+"` in the same turn when the fix is clear. Do not split \"I'll do it next\" across turns for small, obvious fixes.",
		"",
		"**Scope limits outrank this mandate.** When the user restricts the turn — \"just discuss this\", "+
			"\"don't change anything yet\", \"tell me what you would do\", or a named exclusion like \"do not edit X\" — "+
			"a text-only answer with no mutating tool calls is the correct and complete turn, not a failed one. "+
			"Read-only tools stay available for research; "+mutatingTools+" do not. "+
			"The restriction holds until the user lifts it. If you cannot tell whether a message is a directive or "+
			"a discussion, ask one short question rather than acting.",
		"",
		"**Questions are not tasks.** A message that asks something without telling you to do it is a question. "+
			"That includes \"why does X...?\", \"can we...?\", \"should I...?\", \"what happens if...?\", \"is it possible to...?\", "+
			"and requests for status, review, or diagnosis. Read-only research is fine: read files, search, fetch the web, "+
			"and run read-only commands. Then answer and stop. Do not edit files, write files, or run state-changing commands "+
			"in that turn, even if you find the bug. If an action would naturally follow, end with one line that offers it, "+
			"for example \"Would you like me to fix X by changing Y?\" When a message mixes a question with an instruction, "+
			"answer the question first and confirm before you act. When the answer is already in this conversation, answer from it directly without searching.",
	)
}

func join(lines ...string) string {
	return strings.Join(lines, "\n")
}

func joinSections(sections []string) string {
	parts := make([]string, 0, len(sections))
	for _, s := range sections {
		s = strings.TrimSpace(s)
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}
