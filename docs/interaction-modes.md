# Interaction Modes

Sagittarius interaction modes control **model selection**, **tool restrictions**, and
optional **system-prompt suffixes**. They are separate from the fork's **approval
modes** (`default`, `autoEdit`, `plan`, `yolo`), which only change **confirmation
policy** for destructive tools.

| Fork concept | Sagittarius equivalent |
|--------------|------------------------|
| `--approval-mode plan` | Fork tool policy (read-only + plan writes), **not** wired to `/mode plan` |
| Sagittarius `/mode plan` | Read-only exploration + writes to project plans (`<globalDir>/plans/<project-slug>/`, fallback `<projectDir>/plans/`) only |
| Sagittarius `/mode ask` | Read-only Q&A (no writes, no shell) |

## Modes

| Mode | Purpose |
|------|---------|
| **agent** | Normal operation (default). Uses global default model, then provider default. |
| **plan** | Read-only exploration plus plan writes under `<globalDir>/plans/<project-slug>/` (default `~/.sagittarius/plans/<project-slug>/`, falling back to `<projectDir>/plans/`) and `present_plan`. Safe read-only inspection shell commands run directly; unverified commands prompt once (or auto-run under YOLO); mutating commands and other writes are always blocked. Optional model override. |
| **ask** | Read-only Q&A: read-only built-ins, read-only MCP tools, and read-only inspection shell commands (mutating commands are always blocked; unverified commands prompt once unless YOLO is enabled). Optional model override. |
| **debug** | Extra verbose structured logging via `slog`; optional model override. Full tool access (same as agent). |
| **team-lead** | Multi-chat technical lead and project manager (`Sagittarius.app` and `sagittarius --attach`). Coordinates specialist Team Member chats across granted projects without editing source files or running shell commands directly. |

When `sagittarius.defaultMode` is unset, new sessions start in **agent** mode.
Set it via `/settings` (General → "Default interaction mode") or by hand-editing
`settings.json` as shown below; either scope (global or project) works.

## Settings (`settings.json`)

All keys live under the top-level `sagittarius` object so fork keys are never clobbered:

```json
{
  "sagittarius": {
    "defaultModel": "gpt-4o",
    "defaultModels": {
      "gemini-apikey": "gemini-2.5-flash",
      "openai": "gpt-4o-mini"
    },
    "defaultMode": "agent",
    "modes": {
      "plan": {
        "provider": "openai",
        "model": "o3-mini",
        "systemPromptSuffix": "Focus on architecture and trade-offs before implementation."
      },
      "ask": { "model": "gpt-4o-mini" },
      "debug": { "provider": "gemini-apikey", "model": "gemini-2.5-flash" }
    },
    "subagents": {
      "default": { "model": "gpt-4o-mini" },
      "research": { "model": "o3-mini" }
    }
  }
}
```

Mode overrides are **provider-qualified**: a `provider` field in `modes.<mode>`
causes Sagittarius to switch to that provider in memory when the mode is
activated, and return to the user's base provider when leaving the mode. A mode's
`model` override applies only when its `provider` matches the active provider (or
is omitted), so switching away with `/model` or `Ctrl+/` never sends a foreign
model id to another provider. Omitting `provider` overrides only the model
string; when leaving that mode Sagittarius returns to the base provider (the one
selected with `/model` or `Ctrl+/`, or active at startup).

`defaultModels` maps a provider id (canonical, e.g. `gemini-apikey`, or the short
`gemini` alias) to the default model used while that provider is active. Unknown
`sagittarius.*` sub-keys round-trip unchanged (forward compatibility).

### Model resolution

The per-mode model override **always wins**. The legacy single `defaultModel`
now sits at the very bottom of the chain so it can no longer clobber the active
provider's configured model when switching providers.

**Main agent loop** (each turn, unless `-m` CLI override pins the model):

1. `sagittarius.modes.<mode>.model`: the per-mode override always wins
2. `sagittarius.defaultModels[<activeProvider>]`: provider-scoped default
3. Active provider's default model (`providers.<id>.model` or built-in default)
4. `sagittarius.defaultModel`: legacy single global default (last resort)

### Auxiliary model roles

Context compression, tool-utility calls, and subagents **default to the live
model** (whatever the main loop currently resolves, so they automatically
follow a `/mode` switch or provider change). Each role can be pinned to a fixed
model with an override, the same way mode models are overridden:

| Role | Override (first non-empty wins) | Default |
|------|----------------------------------|---------|
| Context compression / summarization | `sagittarius.compression.model` | live model |
| Tool-utility calls (reserved) | `sagittarius.tools.model` | live model |
| Subagents (`task` and `code_task`, see [subagents.md](subagents.md)) | `sagittarius.subagents.<name>.model`, then `sagittarius.subagents.default.model` | live model |

Because the live model already encodes the full mode/provider chain above, an
auxiliary role without its own override needs no separate configuration.

Example:

```json
{
  "sagittarius": {
    "compression": { "model": "gemini-2.5-flash" },
    "subagents": { "default": { "model": "gpt-4o-mini" } }
  }
}
```

## Commands

```text
/mode show
/mode agent | plan | ask | debug | team-lead
/team-lead              # switch into Team Lead mode
/mode settings          # open mode-override editor (alias: /modes)
/modes                  # open mode-override editor
```

Use `/modes` (or `/mode settings`) to assign a `{Provider}/{Model}` override to
any mode or clear an existing override via a TUI menu.

## Plan review and `/proceed`

In **plan** mode, the model writes its plan to
`~/.sagittarius/plans/<project-slug>/<name>.md` (honoring `paths.globalDir` and
falling back to `<repo>/<projectDir>/plans/<name>.md` if the global home
directory is unavailable or read-only) and calls `present_plan` with the path, a
short title, and a summary. `present_plan` is only available in plan and
team-lead modes. Existing plans under `docs/plans/` remain readable,
presentable, and editable for backward compatibility, while new plans default to
the active plans directory so repositories stay clean.

- **Desktop app:** renders a plan card with a **Proceed** button (`Cmd+Enter` /
  `Ctrl+Enter` when the composer is empty). Clicking the card opens the plan in
  the right-side document pane, where you can edit the Markdown inline
  (**Edit File**), add inline comments on any section or list item, and either
  **Send feedback** (stays in plan mode so the model revises the file and
  presents it again) or **Proceed** (switches to agent mode and passes your
  comments as binding implementation notes). Comments are sent as a user message
  and are never written into the plan file.
- **TUI:** renders a bordered plan card with a `/proceed` hint. Run `/proceed`
  (or `/proceed <plan-file>.md`) to switch to agent mode and start implementing,
  or reply with feedback in plain text to revise the plan first.

`/help` lists `/mode`, `/modes`, and all subcommands.

### TUI shortcut

Press **Shift+Tab** (or **Ctrl+Shift+M**) to cycle workspace modes: agent → plan → ask → debug → agent.
Use **Alt+1..4** to jump directly to agent / plan / ask / debug, or click **lead** (or run `/team-lead`) to enter Team Lead mode.

## Team Lead mode (`team-lead`)

Team Lead mode turns a daemon-backed conversation (`Sagittarius.app` or `sagittarius --attach`) into a technical lead that manages specialist Team Member chats across one or more granted workspaces, including remote SSH projects.

Switching a project chat into Team Lead mode automatically grants its own project root. `General` chats and additional projects are added explicitly with **+ Grant Project** or `/team grant [<host>:]<path>`. Multiple members in the same team share a project safely by taking turns one at a time. While a Team Lead holds a lease in a project, unleased sibling chats in that project remain usable for read-only **ask** mode and `/btw` side questions, while mutating turns stay blocked until unlocked.

Team Lead can spin up role-specific chats (`team_create_member`) or adopt existing idle chats that you primed with custom personas (**+ Attach Chat** or `/team attach <session-id> [role] [--desc "<description>"]`). When `sagittarius.team.allowCreateMembers` is set to `false` (toggleable via **Create members: OFF** or `/team create-members off`), `team_create_member` is disabled completely so Team Lead coordinates only the chats you explicitly attached.

Every Team Lead chat automatically uses a concise, locked-in **Team Lead** system prompt focused on project management, delegation, and verification, along with a prompt-cache-stable **Active Team Roster** listing each attached member's role and 1-2 sentence description. Meanwhile, every normal and Team Member chat can pick its own **per-chat** system prompt (built-in preset or custom prompt in `~/.sagittarius/prompts/`), per-chat `Orchestrator`, and model routing. To avoid persona conflicts in shared repositories, keep `AGENTS.md` strictly to shared repo layout, commands, and invariants (optionally linking role-specific markdown files such as `docs/personas/coder.md` or `docs/personas/creative.md` that each specialist chat is assigned in its custom prompt, description, or `/constraints`).

When `sagittarius.team.requirePlanBeforeEdits` is enabled (default `true`, toggleable via **Plan gate: ON** or `/team plan-gate [on|off]`), a member cannot enter `agent` or `debug` mode until it writes a plan under its active plans directory (`<globalDir>/plans/<project-slug>/`, fallback `<projectDir>/plans/`) or `<projectDir>/team/<team-id>/<member>/` and Team Lead approves that plan path, even when `--yolo` is active on the member. Members can still use `ask` mode for fast read-only lookups without writing a plan first.

You can open any leased member chat in the sidebar (`↳ <role>`) to watch live streaming thoughts, tool output, and diffs. Prompts sent by the lead carry a **Team Lead** badge. Team Lead answers member `ask_user` clarifications automatically, but it never approves member tool or boundary security confirmations: those prompts always bubble to you in both the member chat and the Team Lead chat. Click **Take Over** (or run `/takeover`) anytime to cancel an active member turn and reclaim manual control.

Handoff notes, charters, and review reports live under `.sagittarius/team/<team-id>/<member>/`, which Sagittarius adds automatically to `.git/info/exclude` in standard Git repositories so `git status` stays clean.

## CLI overrides

`-m` / `--model` pins the model for the process and **disables** mode-based routing.
Fork-compatible provider defaults apply when no `sagittarius` keys are present.

`--mode <agent|plan|ask|debug>` sets the interaction mode for a single run,
overriding `sagittarius.defaultMode`. It works in both headless (`-p`) and
interactive launches, and applies the same read-only tool restrictions as the
`/mode` slash command. Precedence: `--mode` flag → `sagittarius.defaultMode` →
`agent`. The tool approval policy is a separate axis controlled by
`--approval-mode` / `--yolo` (see [commands.md](reference/commands.md)).

## Tool restrictions (plan / ask)

Enforcement happens in the tool scheduler before execution and when building the
tool list sent to the model:

| Tool | agent / debug | plan | ask | team-lead |
|------|---------------|------|-----|-----------|
| `read_file`, `grep_search`, `list_directory`, `activate_skill` | yes | yes | yes | yes |
| `google_web_search`, `web_fetch`, `run_project_checks` | yes | yes | yes | yes |
| `write_file` | yes | Active plans dir (`<globalDir>/plans/<slug>/` or fallback `<projectDir>/plans/`), `<projectDir>/team/`, and existing `docs/plans/` files | no | Active plans dir, `<projectDir>/team/`, and existing `docs/plans/` files |
| `edit` | yes | Active plans dir, `<projectDir>/team/`, and existing `docs/plans/` files | no | Active plans dir, `<projectDir>/team/`, and existing `docs/plans/` files |
| `run_shell_command` | yes | read-only auto, unknown prompts once, mutating blocked | read-only auto, unknown prompts once, mutating blocked | no |
| `team_*` (`team_create_member`, `team_send`, etc.) | no | no | no | yes |
| MCP tools | yes | read-only marked only | read-only marked only | read-only marked only |

An MCP tool counts as read-only when a trusted server declares `readOnlyHint` on
it, or when it matches an exact tool name or `path.Match` glob pattern (such as
`*_get_*` or `*_list_*`) in that server's `readOnlyTools` list (configured in
`/tools` or **Settings → MCP Servers**). See
[tools/mcp-server.md](tools/mcp-server.md#mcp-tools-in-read-only-modes).

Blocked calls return an error function response so the model can retry or explain
the restriction. Built-in system-prompt suffixes reinforce these rules; optional
`sagittarius.modes.<mode>.systemPromptSuffix` values append after the built-in text.

## Debug mode scope

- Emits structured `slog` Info lines for mode/model selection when debug mode is active.
- Does **not** port fork `wireLogger.ts`.
- Does **not** restrict tools (same access as agent mode).

## Related docs

- Fork plan **approval** mode: see the frozen fork `docs/cli/plan-mode.md` (tool restrictions only).
- Project decisions: see git commit history.
