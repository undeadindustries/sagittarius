# System prompts

Sagittarius composes the model's system instruction from three parts, in order:

1. **Personality base prompt**: the agent's "brain" (ported and adapted from the
   gemini-cli programmer prompt).
2. **Project memory**: the contents of discovered `AGENTS.md` files.
3. **Mode suffix**: the optional `sagittarius.modes.<mode>.systemPromptSuffix`
   for the active interaction mode.

The personality base prompt is the part this document covers. Memory discovery
is described in [home-directory.md](home-directory.md); interaction modes in
[interaction-modes.md](interaction-modes.md).

## Personalities

A **personality** is what the agent is specialized for.

| Personality | Status | Notes |
|-------------|--------|-------|
| `programmer` | Implemented (default) | Software-engineering assistant. Full prompt adapts the fork programmer prompt; lite ports the fork local prompt. |
| `sysadmin`   | Implemented | Dedicated systems-administration prompt (`full` and `lite` variants): OS, release, init system, and package manager detection (re-detected over SSH and in containers), read-only triage before changes, and backup/rollback gates. |
| `personal-assistant` | Stub | Distinct short role preamble (productivity/organization focus) over the shared core. |
| `creative-assistant` | Stub | Distinct short role preamble (writing/ideation focus) over the shared core. |
| `assistant` | Legacy alias | Reads as `personal-assistant`. |

The stub personalities (`personal-assistant` and `creative-assistant`) each
produce a **distinct** prompt (a role-specific identity line plus role bullets
over the shared tool, workflow, and shell-safety core), so picking one is
meaningful today while their full dedicated content remains deferred. The legacy
`assistant` id is canonicalized to `personal-assistant` on read.

## System prompt presets

The providers wizard collapses **personality** and **variant** into a single
**System prompt** picker. Each preset writes both `personality` and `promptMode`:

| Preset id | Label | personality / variant |
|-----------|-------|------------------------|
| `programmer` | Programmer | programmer / full |
| `programmer-lite` | Programmer (low context) | programmer / lite |
| `sysadmin` | System administrator | sysadmin / full |
| `sysadmin-lite` | System administrator (low context) | sysadmin / lite |
| `personal-assistant` | Personal assistant | personal-assistant / full |
| `personal-assistant-lite` | Personal assistant (low context) | personal-assistant / lite |
| `creative-assistant` | Creative assistant | creative-assistant / full |
| `creative-assistant-lite` | Creative assistant (low context) | creative-assistant / lite |

### Preset-linked sampling defaults

Selecting a preset does **not** persist `temperature` or `compressionThreshold`.
Those resolve dynamically so model-family rules always win and an unset value is
distinguishable from a user-pinned one:

- **temperature**: user pin -> model-family rule -> personality default -> omit.
  Technical personalities (`programmer`, `sysadmin`, and `team-lead`) leave
  `temperature` unset so cloud APIs and local servers (`vLLM`, `llama-server`)
  apply each model's calibrated sampling default. `personal-assistant` uses
  `0.55` and `creative-assistant` uses `0.85` on generic non-reasoning models.
  Model-family rules omit `temperature` across `gemini-2.5*`/`gemini-3*`/`gemini-4*`,
  `gpt-5*`/`gpt-6*`/`o1*`/`o3*`/`o4*` (excluding non-reasoning `gpt-5-chat*`),
  Anthropic Claude 4.7+/5+ (and any Claude model on `openai-chat` when extended
  thinking is active), `deepseek-r1*`/`deepseek-reasoner`/`deepseek-v4*`/`deepseek-flash*`,
  `qwq*`/`qwen3-coder*`/`qwen3.8*`/`qwen4*`, `kimi-k2*`/`kimi-k3*`,
  `mistral-5*`/`devstral*`/`codestral*`/`magistral*`, `nemotron*`, `minicpm*`,
  `glm-4.5*` through `glm-5*`, `minimax-m2*`, `gemma-4*`, `llama-4*`, `gpt-oss*`,
  `grok-3*`/`grok-4*`, `phi-4-reasoning*`, `granite-4*`, `olmo-3*think*`, and
  `step-3*`/`step-5*`. On `openai-chat` and `openai-responses`, if an endpoint returns
  HTTP 400 or 422 rejecting `temperature`, Sagittarius retries once without
  `temperature` and remembers that endpoint and model for the session.
- **compressionThreshold**: user pin -> variant default (`full` 0.45, `lite`
  0.38).

When the user applies a preset the wizard shows an info line describing the
suggested temperature and compression threshold, noting which were kept because
the user had pinned them.

### Context limit auto-detection

On model activation and model switch, Sagittarius reads the model's context
window from the provider when available (`context_length` on OpenRouter,
`max_model_len` on vLLM/OpenAI-compatible endpoints, `inputTokenLimit` on Gemini)
and falls back to a static table for OpenAI-direct ids. The discovered limit is
written to `providers.<id>.contextLimit` **only when the user has not pinned it**
(tracked by `contextLimitUserSet`).

### Context compression and overflow recovery

When chat history plus the system prompt and tool schemas crosses the compression threshold, Sagittarius summarizes older turns. It keeps at most 30% of the budget window as raw recent turns. Each compaction appends a `$compact` checkpoint to the session file while keeping the full transcript on disk for UI history, search, and trajectory export. Resuming a session rebuilds the compacted history and restores the learned token-to-character ratio. If a provider rejects a request for exceeding its window, Sagittarius reads the reported token count, updates its estimator, trims older turns, and retries once.

## Variants

A **variant** controls prompt size.

| Variant | When to use |
|---------|-------------|
| `full` (default) | Standard models. Rich mandates, workflow, and operational guidelines. |
| `lite` | Low-context / small models. A condensed prompt (identity, tool usage, workflow, edit rules, shell safety, git, sandbox). |

`lite` reuses the existing per-provider `promptMode` setting (`lite`/`full`).

## Resolution order

Both personality and variant resolve by **first non-empty wins**:

1. **Provider override**: `providers.<id>.{personality,promptMode}`
2. **Project default**: `sagittarius.systemPrompt` in `<repo>/.sagittarius/settings.json`
   (set via `/system-prompt`; merged over the global `~/.sagittarius` default)
3. **Global default**: `sagittarius.systemPrompt` in `~/.sagittarius/settings.json`
4. **Built-in default**: `programmer` / `full`

`sagittarius.systemPrompt` holds one selection per file: either `custom` (a
[custom prompt](#custom-prompts) name) or `personality` and `variant`. If the
project file sets any of the three keys, its selection replaces the global one
as a whole. A model or provider `personality` override still wins over a custom
prompt.

The runner re-resolves on every model, provider, mode, settings, or memory
change, so switching providers or models updates the prompt (and identity) live.

## Custom prompts

You can write your own system prompts, name them, and pick them in
`/system-prompt` next to the built-in presets.

Open `/system-prompt` and choose **Custom prompts…** at the end of the list.
From there you can:

- **Create** a prompt (`n`): give it a name, then paste the text, or press Tab
  and enter the path of a file to import (`.md`, `.txt`, or any UTF-8 text).
  The text is copied in; the source file is not read again.
- **Edit** (Enter), **rename** (`r`), or **delete** (`d`, then `y`). Renaming
  or deleting a prompt that is selected updates or clears that selection in
  your settings files.

Saved prompts appear in the main list as `name (custom)`. Select one with Enter,
or headlessly with `--slash "/system-prompt <name>"`.

**Storage.** Each prompt is one file, `~/.sagittarius/prompts/<name>.md`. The
directory is created with mode `0700` and files with `0600`. Prompts are global
only: a cloned repository can select a prompt by name, but it cannot supply the
text. You can also edit the files directly; run `/memory reload` or reselect the
prompt to load the change.

**Rules.** Names use lowercase letters, digits, and hyphens (up to 48
characters; spaces become hyphens) and cannot match a built-in preset id. The
text must be valid UTF-8 without NUL bytes and at most 64 KiB, since the whole
prompt is sent with every request.

**What Sagittarius adds.** Your text replaces the personality prompt (including
the "You are Sagittarius" line). After it, Sagittarius adds:

1. the model-honesty sentence from [Identity](#identity);
2. the `## Skills` section, when skills are installed;
3. the shell safety rules and the shared `## Tool Usage` section, which ends
   with the [Questions and answer-first](#questions-and-answer-first) rule;
4. `## Environment` and the command presentation rules.

Memory (`AGENTS.md`, `MEMORY.md`), the mode suffix, the scratchpad, and session
constraints are appended as usual.

**Loading and failures.** The file is read when the selection changes or on a
reload, not on every request, so the provider's prompt cache stays valid. If the
file is missing or invalid, Sagittarius logs a warning, shows a one-line notice
at the start of the next turn, and uses the built-in prompt. The turn still runs.

**Sampling.** A custom prompt has no personality, so temperature and other
preset-linked defaults use the `programmer` / `full` values unless you set them
per provider or model.

## Identity

The prompt opens with an honest self-identification line derived from the active
model and provider:

- **Known model** (a real model id, not the `local-model` placeholder): the
  prompt names the model and provider and instructs the agent to identify itself
  accurately as that model.
- **Unknown model**: the prompt instructs the agent to answer honestly and
  **forbids** falsely claiming to be Google Gemini (or any specific model it is
  not). This prevents a non-Gemini model served through an OpenAI-compatible
  endpoint from claiming to be Gemini.

## Scope and dependencies

The programmer prompt has a `## Scope` section that keeps changes to what was
asked for. It names the usual ways models overreach: cleaning up code next to a
bug fix, adding options nobody asked for, writing one-off helpers, putting
docstrings on untouched code, adding error handling for states that can't
happen (input is still validated where it enters the system), and leaving
compatibility shims behind. Anything else worth fixing goes in the summary
instead of the diff. Lite gets a condensed version after its workflow.

Both programmer variants also prefer the standard library, then dependencies
the project already uses, and add a new third-party dependency only when
neither does the job. The sysadmin prompt has a shorter version of the scope
rule and applies the dependency rule to scripts: the standard library and
distro packages come before new `pip` or `npm` installs.

## Questions and answer-first

Every personality and variant shares a single **Questions are not tasks** rule at
the end of `toolInvocationMandate` (`internal/prompt/prompt.go`) so it carries the
highest recency weight. When a message asks a question ("why does X...?",
"can we...?", "should I...?", "what happens if...?", "is it possible to...?", or
a request for status, review, or diagnosis) without directing an action, the
model may use read-only tools (`read_file`, search, `web_fetch`, read-only
shell), then answers and stops without editing files or running state-changing
commands. When an action naturally follows, it ends with a one-line offer (for
example, "Would you like me to fix X by changing Y?"). Mixed messages answer the
question first and confirm before acting. Both `sysadmin` variants also state in
`## Change Safety` that a question about a host is not permission to change it.

## Environment

Every personality and variant ends with a short `## Environment` section so
the model doesn't spend its first tool calls working out where it is:

- today's date (no time of day);
- the working directory, OS, and shell;
- inside a git repository: the branch, `git status --short` (capped at 500
  bytes), and the last five commit subjects.

It is a snapshot taken once when the session starts and labelled as one. The
system prompt is the provider's cache prefix, so if the section changed after
every edit, each request would be billed and prefilled again from the start.
The prompt tells the model to run `git status` when it needs the current state.
Subagents reuse their parent's snapshot. Git user names and emails are never
included.

## Adapted, not copied

The full prompt is an **adaptation** of the fork's programmer prompt: it
references only Sagittarius's real tools (`read_file`, `write_file`,
`list_directory`, `run_shell_command`, `grep_search`) and drops sections for
features Sagittarius has not ported (todo/plan-mode tools, task tracker,
sub-agents, hierarchical memory directives).

## Skills guidance

When `activate_skill` is registered and at least one skill is discovered, every
personality (both `full` and `lite`) includes a short `## Skills` section ahead
of its workflow. It asks the model to check the `activate_skill` catalog before
its first tool call on a new task and load a matching skill in that first step.
The wording is the same for every personality, since any of them can need any
skill: a sysadmin writing a Python script, or a personal assistant answering a
question your own skill covers. When no skills are installed, or when
`sagittarius.skillsEnabled` is `false`, the section is omitted so the prompt
does not mention skills. `/skills reload` and toggling the setting in `/settings`
recompose the system prompt live.

## Example settings

```json
{
  "sagittarius": {
    "systemPrompt": { "personality": "programmer", "variant": "full" }
  },
  "providers": {
    "active": "openai",
    "openai": {
      "model": "gpt-4o",
      "promptMode": "full"
    }
  }
}
```

A custom prompt selection looks like this:

```json
{
  "sagittarius": {
    "systemPrompt": { "custom": "code-reviewer" }
  }
}
```

Set the project or global default interactively with `/system-prompt` (press
Tab in the picker to switch between Project `<repo>/.sagittarius/settings.json`
and Global `~/.sagittarius/settings.json`, or `r` to clear a scope's override;
headlessly use `--global` / `--project` or `/system-prompt clear`). If a
per-provider or per-model `personality` override takes precedence, Sagittarius
prints a note naming where to clear it. The provider's `personality` is also
editable from the providers wizard / via `provider.ApplyProviderSetting`
(openai-chat, openai-responses, and anthropic wire formats; gemini exposes only
`firstTokenTimeout`).

## Resetting overrides

The providers edit sheet shows each advanced row's **effective** value (the
resolved default in parentheses when unset, `= value` when overridden) and
supports two resets:

- **Per field**: press `r` on a highlighted row to clear that single override
  (`Deps.ClearSetting` → `provider.ClearProviderSetting`). On the System prompt
  row this clears both `personality` and `promptMode`.
- **Whole provider**: the "Reset all settings to defaults" row clears every
  behavioral override (`Deps.ResetSettings` →
  `provider.ResetProviderInstanceOverrides`) while preserving the model, base
  URL, wire format, API key, and curated `activeModels`.
