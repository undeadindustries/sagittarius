# Settings reference

Sagittarius reads `~/.sagittarius/settings.json` globally and
`<repo>/.sagittarius/settings.json` per project (configurable via
`paths.globalDir` and `paths.projectDir`, see
[home-directory.md](../home-directory.md)). Sagittarius never reads
`~/.gemini/settings.json`. Provider-scoped options live under `providers.<id>.*`,
where `<id>` is a built-in provider (`gemini-apikey`, `gemini-vertex`, or
`gemini-enterprise`) or a key under `providers.custom.<id>` (created from
presets for OpenRouter, Anthropic, OpenAI, OpenAI Responses, DeepSeek, xAI,
Groq, Mistral, or local servers).

## Context-management settings

These tune the client-side context defenses. They take effect on stateless wire
formats (`openai-chat`, `gemini`, and `anthropic`). `openai-responses` ignores
them because it chains turns server-side and cannot rewrite history safely on
the client. Adaptive threshold tightening applies only on `openai-chat`. Leaf
names match the fork for `settings.json` compatibility; omitting a key uses the
built-in default.

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `contextLimit` | int (tokens) | `32768` | Assumed model context window. Scales the masking thresholds and drives pre-turn budget math. Custom providers may instead set `defaultContextLimit`. |
| `compressionThreshold` | float (0 to 1) | `0.4` | Fraction of `contextLimit` at which chat history is summarized. Setting it explicitly **pins** the value and disables adaptive tightening. |
| `preserveFraction` | float (0 to 1) | `0.2` | Fraction of the most recent history kept verbatim after a compression. |
| `toolOutputMaskingEnabled` | bool | `true` | Offload bulky tool outputs to disk and replace them with a compact marker. |
| `toolOutputMaskingProtectionFraction` | float (0.05 to 0.5) | `0.15` | Fraction of `contextLimit` of newest tool output kept unmasked (floored at 2000 tokens). |
| `toolOutputMaskingPrunableFraction` | float (0.05 to 0.5) | `0.10` | Prunable buffer that must accumulate before masking fires (floored at 1000 tokens). |
| `toolOutputMaskingProtectLatestTurn` | bool | `true` | Never mask tool outputs in the most recent turn. |

Write-file ejection, the pre-turn token budget, and adaptive-threshold
tightening also run in `openai-chat` mode but currently use built-in defaults
and are not yet user-configurable.

### Example

```json
{
  "providers": {
    "active": "local-vllm",
    "custom": {
      "local-vllm": {
        "displayName": "Local vLLM",
        "baseUrl": "http://localhost:8000/v1",
        "wireFormat": "openai-chat",
        "defaultContextLimit": 32768
      }
    },
    "local-vllm": {
      "compressionThreshold": 0.5,
      "preserveFraction": 0.25,
      "toolOutputMaskingProtectionFraction": 0.2
    }
  }
}
```

Compression and summarization default to the **active provider model**. Set
`sagittarius.compression.model` (in `settings.json` or `/settings`) to override
the summarizer model when compatible with the active provider. When empty or
incompatible with the active provider, compression falls back to the active
model.

### Switching models mid-conversation

Every one of these knobs is resolved against the model that is active right
now, including `contextLimit`. Switching model (`/model`, `Ctrl+/`) or entering
a mode whose override names a different model re-resolves the window
immediately, whether or not the provider changed.

The conversation is fitted lazily: nothing is compressed at the moment you
switch. The next turn applies the usual defenses (masking, compression, then
truncation) against the new window. When the history is already larger than
the destination model's usable window, the switch prints one line saying so, so
a long conversation moving to a smaller model is not a surprise on the next
prompt.

Compression that fails is also reported in the conversation rather than only in
`~/.sagittarius/logs/sagittarius.log`. After a failure the session falls back to
truncation for the rest of its life; the failure is stated once.

## Stall timeouts (`providers.<id>.*`)

A request can hang in two places that the overall `timeout` doesn't catch
quickly: waiting for the server to answer at all, and waiting for the model's
first output after it does. Both have their own budget, in seconds. Once the
model starts producing output, neither applies, so a long answer is never cut
off.

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `connectTimeout` | int (seconds) | `30` | How long to wait for response headers. Covers an unreachable or overloaded server. Not used by Gemini-native providers, because the SDK doesn't report when headers arrive. |
| `firstTokenTimeout` | int (seconds) | `300` | How long to wait for the first output after headers arrive: text, reasoning, a tool call, or the finish. Keep-alive comments and role-only chunks don't count. |

Set either to `0` to turn that check off. Leave it unset to use the default.
The first-token default is high on purpose: a local server prefilling a very
long prompt, or a model reasoning silently for a while, can take minutes before
anything streams back. If you hit the limit on a slow local box, raise
`firstTokenTimeout` rather than disabling it, so a wedged server still fails
instead of hanging the turn.

When a budget runs out, the turn stops with an error that says which wait
timed out and which setting to change, for example:

```text
Timed out: local-vllm accepted the request but sent no output within 5m0s. The server may be stuck, or it may still be processing a very long prompt. If it's just slow, raise the limit: open /providers, pick local-vllm, and set firstTokenTimeout (seconds), or set providers.local-vllm.firstTokenTimeout in ~/.sagittarius/settings.json. 0 means no timeout.
```

Both keys are on the provider's edit sheet in `/providers`. Gemini-native
providers show only `firstTokenTimeout`, since they don't use `connectTimeout`.
You can also set either key in `settings.json`:

```json
{
  "providers": {
    "local-vllm": {
      "firstTokenTimeout": 900
    }
  }
}
```

## Thinking budget (`providers.<id>.models.<model>.*`)

Caps how long a model may reason before it has to act. Both keys are per-model
only; there is no provider-wide fallback, because a budget that suits a local
reasoning model is wrong for every other model behind the same endpoint. Edit
them in `/models`.

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `thinkingBudgetTokens` | int (tokens) | unset | Reasoning tokens allowed per round. When set, it is advertised on every request as `reasoning_budget_tokens` (llama-server, with a wrap-up message) and as `ThinkingConfig.ThinkingBudget` (Gemini 2.5). `0` or absent means no budget. Gemini 3+ takes a level, not a number; use `/reasoning` there. |
| `hardThinkingBudget` | bool | `false` | Enforce the budget client-side for servers that ignore the advertised one (vLLM, SGLang). The over-budget round is abandoned and re-issued with the model's partial reasoning quoted back and thinking switched off. Costs one extra round per cut, so leave it off unless a model actually loops. |

A cut only happens while the model is still purely thinking; once answer text or
a tool call has arrived the round runs to completion. The retry round runs with
the budget disabled, so two cuts can never happen back to back.

### Example

```json
{
  "providers": {
    "local-vllm": {
      "models": {
        "qwen3-30b": {
          "thinkingBudgetTokens": 4096,
          "hardThinkingBudget": true
        }
      }
    }
  }
}
```

## Sagittarius settings (`sagittarius.*`)

These live under the top-level `sagittarius` key. Leaf names are typed and
validated; unknown keys pass through untouched.

### Script collapsing (`sagittarius.scriptToolEnabled`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `scriptToolEnabled` | bool | `false` | Register the `run_script` tool so the model can batch read-only operations (grep, read, list, find_symbol) in one turn instead of one LLM hop per tool. Mutating tools, shell, nested `run_script`, and confirmation-gated tools are rejected. Live-toggled from `/settings`. |

### Working memory (`sagittarius.scratchpadEnabled`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `scratchpadEnabled` | bool | `true` | Register the `update_scratchpad` tool, letting the model keep a short note in the system prompt where context compression cannot reach it. Capped at 4,096 characters, which costs about 1,000 tokens on every request once populated. That cost is the only reason this toggle exists. Live-toggled from `/settings`. |

The companion `search_session` tool, which scans this session's transcript for an
exact detail compression has summarized away, has no setting: it is always
registered because it costs one tool declaration and reads a file the session is
already writing. See `docs/working-memory.md`.

### Skills (`sagittarius.skillsEnabled`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `skillsEnabled` | bool | `true` | Advertise discovered skills to the model. When `false`, the `activate_skill` tool is not registered (for the main agent or subagents), the `## Skills` system-prompt section is omitted, `@skill:` mentions are refused, and `/skills` reports that skills are turned off. Live-toggled from `/settings`. |

### Subagents (`sagittarius.subagents.*`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `research.enabled` | bool | `false` | Register the `task` tool: read-only children that explore and summarize, isolating a large search from your context window. |
| `coding.enabled` | bool | `false` | Register the `code_task` tool: write-capable children that each declare the paths they may modify. Siblings run in parallel and overlapping leases are rejected before any child starts. |
| `research.model` / `coding.model` | string | empty | Model for that class. Empty falls back to `default.model`, then the live model. |
| `research.reasoningEffort` / `coding.reasoningEffort` / `reviewer.reasoningEffort` | string | unset (`default`) | Optional reasoning effort override for that subagent class (`none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`). Unset falls back to `default.reasoningEffort`, then the child's resolved model setting. |
| `default.model` | string | empty | Model for any subagent class without its own pin. |
| `default.reasoningEffort` | string | unset | Fallback reasoning effort override for subagent classes without their own `reasoningEffort`. |
| `maxToolRounds` | int | unset (`30` / `45` / `20`) | Override max tool rounds for all subagents (`0` = unlimited; unset uses per-class defaults: `research` 30, `coding` 45, `reviewer` 20). Per-class `<class>.maxToolRounds` overrides this when set. |
| `enabled` | bool | `false` | Deprecated. Stands in for `research.enabled` when that key is unset; never enables coding subagents. |

Both switches are live-toggled from `/settings`. See [subagents.md](../subagents.md)
for the lease format, what a coding subagent cannot do, and why approval is a
single up-front prompt.

### Web tools (`sagittarius.web.*`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `searchEnabled` | bool | `true` | Enable the built-in `google_web_search` tool. |
| `searchBackend` | string | `auto` | Backend for `google_web_search`: `auto` (cascades `Gemini -> Brave -> DuckDuckGo`, falling through on runtime errors), `gemini`, `brave`, or `duckduckgo`. |
| `fetchEnabled` | bool | `true` | Enable the built-in `web_fetch` tool. |
| `directWebFetch` | bool | `false` | Return raw converted page text from `web_fetch` without LLM summarization. |
| `utilityModel` | string | empty | Optional Gemini model override for web utility calls. When empty, Sagittarius automatically discovers and selects the cheapest grounding-capable Gemini model (`flash-lite` -> `flash`/`helium` -> `hydrogen` -> `neon`/`pro` -> `carbon`/`argon`) with automatic failover on 404 or unsupported-tool errors. |
| `maxFetchBytes` | int | `256000` | Per-request download cap in bytes for Go HTTP `web_fetch`. |

### Goal evaluator (`sagittarius.goal.*`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `maxTurns` | int | `25` | Cap on autonomous `/goal` loop iterations. |
| `evaluatorProvider` | string | empty | Provider used by the `/goal` judge. Prefer a different family from the worker because same-family models share self-approval. Empty uses the worker's provider. |
| `evaluatorModel` | string | empty | Model that judges goal completion. Prefer a different family from the worker. Stronger helps; empty means the worker grades its own work. |
| `evaluatorTimeout` | int (seconds) | `600` | Cap on the judge's read-only tool loop (separate from deterministic check commands). |
| `evaluatorMaxToolRounds` | int | `12` | Cap on read-only tool rounds per evaluator turn (`1–30`). |
| `defaultBudget` | int | unset | Token budget applied when `/goal start` does not specify one. |

The judge is a read-only sub-runner (`ask` mode: `read_file` including `.png`/`.jpeg`/`.webp`/`.gif` screenshots, `grep_search`, `find_symbol`, `run_project_checks`, and read-only MCP tools, plus up to 4 in-memory screenshots captured by the worker during the turn) with its own system prompt. When a goal starts with `/goal --interview`, the judge verifies every locked acceptance criterion in the generated `<slug>-goal.md` spec (under `<globalDir>/plans/<project-slug>/`, or fallback `<projectDir>/plans/`) and requires evidence before marking completion. Live-toggled from `/settings` (Goal section).

### Sessions (`sagittarius.sessions.*`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `autoTitle` | string | `prompt` | Automatic session titling after your first full exchange. `prompt` applies the proposed title and shows a one-time `Named "..." - Ctrl+E rename` hint on the status row (Ctrl+E opens a rename editor, Enter on an empty input dismisses, everything else stays passive). `auto` applies the title silently. `off` disables titling entirely and leaves the first-message fallback. `/chat rename` always overrides manually. |

### Model Switching (`sagittarius.modelSwitchConfirm*`)

| Key | Type | Default | Purpose |
|-----|------|---------|---------|
| `modelSwitchConfirm` | bool | `true` | Toggle the prompt-cache reset warning when switching models interactively (`Ctrl+/`, `/model` picker, Desktop model picker) above the token threshold. |
| `modelSwitchConfirmTokens` | int (tokens) | `100000` | Live-context threshold above which interactive model switches warn about resetting the prompt cache. `0` also disables the prompt. |

### Google Chat Bridge (`sagittarius.chat.googleChat.*`)

| Key | Type | Default | Scope | Purpose |
|-----|------|---------|-------|---------|
| `enabled` | bool | `false` | Global only | Auto-enable the Google Chat bridge in standalone runs (`~/.sagittarius/settings.json`; project overrides are ignored). |
| `spaceId` | string | empty | Global only | Target 1:1 DM space resource name (e.g. `spaces/AAAA...`). |
| `authorizedUsers` | string[] | `[]` | Global only | List of authorized user resource names (`users/<id>`) and/or emails. Messages and button clicks from unlisted users are dropped silently. |
| `projectId` | string | empty | Global only | GCP project ID hosting the Cloud Pub/Sub topic and subscription. |
| `subscriptionId` | string | empty | Global only | Pub/Sub pull subscription ID. |
| `credentialsFile` | string | empty | Global only | Path to GCP service account JSON key file (accepts `~` paths; falls back to ADC if empty). |
| `maxResultRunes` | int | `2000` | Global or project | Character limit for tool execution output posted in standalone Google Chat mode. |
| `confirmTimeout` | int (seconds) | `300` | Global or project | Timeout before a standalone `--google-chat` approval card fails closed and sends a deny (daemon-bridged sessions wait until answered or canceled, matching the Desktop app). |

See [google-chat.md](../google-chat.md) for Google Cloud Console setup and architecture details.

### Example

```json
{
  "sagittarius": {
    "sessions": {
      "autoTitle": "auto"
    },
    "chat": {
      "googleChat": {
        "enabled": false,
        "spaceId": "spaces/DM_SPACE_ID",
        "authorizedUsers": ["users/123456789", "rob@example.com"],
        "projectId": "my-gcp-project",
        "subscriptionId": "sagittarius-sub",
        "credentialsFile": "~/.sagittarius/google-chat-key.json",
        "maxResultRunes": 2000,
        "confirmTimeout": 300
      }
    }
  }
}
```

## Desktop files and editor (`files.*`, `editor.*`)

These are top-level keys in `settings.json` controlling the desktop app's Files explorer, hot exit, autosave, and code editor (see [desktop.md](../desktop.md)).

### Files explorer, hot exit, and autosave (`files.*`)

| Key | Type | Default | Scope | Purpose |
|-----|------|---------|-------|---------|
| `exclude` | string[] | `[".git", ".DS_Store", "Thumbs.db"]` | Global or project | Glob patterns hidden from the file tree and Quick Open (`name`, `*.ext`, or `dir/**`). `.sagittarius/trash` and `.sagittarius/snapshots` are always hidden. |
| `undoSteps` | int | `50` | Global or project | Maximum workspace file-operation undo steps kept in memory per workspace (`1` to `500`). |
| `trashRetentionDays` | int (days) | `7` | Global or project | Days deleted items remain in `<workspace>/.sagittarius/trash` before background sweeps hand local items to the OS trash or purge remote items (`1` to `90`). |
| `trashMaxMB` | int (MiB) | `2048` | Global or project | Per-workspace project trash size cap in MiB (`64` to `65536`); oldest entries sweep first when exceeded. |
| `hotExit` | string | `onExit` | Global only | Controls whether unsaved buffers are backed up on exit and restored on startup (`onExit` or `off`). Covers both Desktop unsaved editor buffers (including untitled buffers under `~/.sagittarius/desktop-backups/`) and TUI unsent prompt composer drafts and paste buffers (`~/.sagittarius/tui-drafts/`). Project overrides are ignored. |
| `autoSave` | string | `off` | Global or project | Automatic editor save policy: `off`, `afterDelay`, `onFocusChange`, or `onWindowChange`. Defers writes while an agent turn is running. |
| `autoSaveDelay` | int (ms) | `1000` | Global or project | Quiet period in milliseconds before `files.autoSave: "afterDelay"` saves a dirty buffer (`1000` to `60000`). |

### Editor (`editor.*`)

| Key | Type | Default | Scope | Purpose |
|-----|------|---------|-------|---------|
| `minimap` | string | `auto` | Global only | Controls the desktop editor's canvas minimap: `never`, `auto` (shown when the editor is wide enough), or `always`. Project overrides are ignored. |
