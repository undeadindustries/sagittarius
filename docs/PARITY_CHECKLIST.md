# Sagittarius Parity Checklist

**Baseline fork:** `gemini-custom-cli` at commit `59b2dea0e` (frozen, see AD-001)  
**Fork running version:** `0.45.2` (`npm start -- --version`)  
**Status:** Updated for Sagittarius 2.0 (see [reference/commands.md](reference/commands.md) for the complete command and flag reference).

---

## Automated parity test results

| Test | Status | Notes |
|------|--------|-------|
| `TestParityHelpOutput` | **PASS** | All in-scope commands present in registry |
| `TestParityHeadlessMock` | **PASS** | Sagittarius returns mock response; fork noise-only (see below) |
| `TestParityProviderList` | **PASS** | Built-in providers verified in registry |
| `TestParityColdStartPerf` | **PASS** | See performance numbers below |

### How to run

```bash
# Default (no fork required, mock servers only):
go test ./tests/parity/

# With live-fork comparison (requires Node and fork checkout, e.g. ../gemini-cli):
SAGITTARIUS_PARITY_FORK=1 SAGITTARIUS_FORK_DIR=../gemini-cli go test -v ./tests/parity/
```

---

## Performance smoke test

| Metric | Value |
|--------|-------|
| Sagittarius cold-start (`sagittarius -v`) | **7 ms** |
| Fork cold-start (`npm start -- --version`) | **~3.6 s** (includes npm/tsx startup overhead) |
| Speedup | **~484x** |

**Caveat:** The fork's cold-start time includes Node.js process launch, npm script dispatch, and tsx transpilation of TypeScript source files. The fork's pre-built bundle (`bundle/gemini.js`) crashes on startup (`HybridTokenStorage is not a constructor`), so source-run startup reflects what developers experience when running the frozen fork.

---

## Feature parity: slash commands

### Implemented

| Command | Status | Notes |
|---------|--------|-------|
| `/help` | Implemented | Lists slash commands, subcommands, `@` mentions, and keyboard shortcuts |
| `/about` | Implemented | Prints CLI version, Go toolchain, and `GOOS/GOARCH` for bug reports |
| `/btw` | Implemented | Read-only side question on a forked history snapshot (works mid-turn) |
| `/quit` | Implemented | Exits the interactive session |
| `/resume` / `/resume list` | Implemented | Lists saved sessions for the current project; use `--resume` on startup or `/chat resume` to switch interactively |
| `/chat` | Implemented | `list`, `save`, `resume` (`load`), `delete`, `rename`, `archive`, `unarchive`, `temp`, `keep`, `fork`, `share`, and `debug` |
| `/clear` | Implemented | Clears conversation history and scrollback |
| `/compress` | Implemented | Summarizes conversation history (`sagittarius.compression.model` or active model) |
| `/copy` | Implemented | `/copy`, `/copy code [N\|all]`, and `/copy btw` |
| `/diff` / `/undo` | Implemented | Session file snapshots and unified diffs for `write_file` and `edit` |
| `/export` | Implemented | `/export atif [path]` writes Harbor ATIF v1.7 trajectories (`<workDir>/trajectory-<session-id>.json` by default) |
| `/goal` / `/grill` | Implemented | Autonomous run-until-done loop and Socratic spec interrogation |
| `/init` | Implemented | Explores workspace and generates `AGENTS.md` when absent |
| `/providers` | Implemented | Menu-first wizard for built-ins (`gemini-apikey`, `gemini-vertex`, `gemini-enterprise`), vendor presets, and custom endpoints (replaces fork `/provider` subcommands and `/auth`) |
| `/model` | Implemented | Cross-provider `{Provider}/{Model}` picker and direct argument selector (`--project` saves to project scope) |
| `/models` | Implemented | Per-model settings editor (temperature, context limit, reasoning effort, reasoning history, thinking visibility, and thinking budget) |
| `/system-prompt` | Implemented | Built-in presets (`programmer`, `sysadmin`, `personal-assistant`, `creative-assistant` in `full`/`lite`) and custom prompts |
| `/mode` / `/modes` | Implemented | Interaction modes (`agent`, `plan`, `ask`, `debug`), top-level shortcuts (`/agent`, `/plan`, `/ask`, `/debug`), `/proceed` plan approval, and per-mode `{Provider}/{Model}` routing |
| `/subagents` | Implemented | Per-slot `{Provider}/{Model}` routing (`default`, `research`, `coding`, `reviewer`, `utility`) for `task` and `code_task` |
| `/settings` | Implemented | Dual-scope global and project settings browser and secret editor |
| `/stats` | Implemented | `session`, `model`, `tools`, and `cache` token and latency breakdowns |
| `/theme` / `/mouse` / `/screen` | Implemented | Persisted `default`/`greyscale` theme switcher (`Alt+T`), mouse capture toggle (`Alt+M`), and `fullscreen`/`inline` layout switch |
| `/memory` / `/constraints` / `/scratchpad` / `/readonly` | Implemented | `MEMORY.md` management (`add`, `list`, `remove`, `compact`, `reload`), standing constraints, model scratchpad, and durable read-only posture |
| `/skills` | Implemented | `list` and `reload`, plus inline `@skill:<name>` mentions |
| `/mcp` | Implemented | Interactive server manager (`settings` / `auth` / bare `/mcp`, including OAuth 2.1 + PKCE sign-in/out) plus `list` and `reload` |
| `/tools` | Implemented | Interactive built-in and MCP tool toggle / read-only allowlist view, plus `list` and `desc` |
| `/agents` | Implemented | `list` and `reload` local agent definition discovery |
| `/hooks` | Implemented | `list`, `enable`, `disable`, `enable-all`, `disable-all`, `reload`, `test`, `trust`, and `trust-all` |
| `/reasoning` | Implemented | Capability-aware reasoning effort (`show`, `clear`, `save`, `<level>`, and `Alt+R`) |
| `/toolkit` / `/update` | Implemented | Host CLI tool checklist and self-update checker/installer |

### Not implemented (intentional deferrals)

| Command | Reason |
|---------|--------|
| `/bug`, `/commands`, `/directory`, `/extensions` | Deferred post-parity |
| `/mcp enable`/`disable` (typed CLI subcommands) | Interactive `/mcp` wizard handles add/edit/enable/disable/remove and OAuth 2.1 sign-in/out |
| `/skills enable`/`disable`/`link` | Global `sagittarius.skillsEnabled` toggle implemented; per-skill CLI subcommands deferred |
| `/agents enable`/`disable`/`config` | Built-in `task` and `code_task` subagents implemented (`/subagents`); custom agent runner deferred |
| `/auth signin`/`signout` (consumer OAuth) | Consumer Gemini OAuth / Code Assist not supported (use `gemini-apikey`, `gemini-vertex`, or `gemini-enterprise`) |
| `/restore` (shadow-git checkpointing) | Replaced by session file snapshots (`/diff`, `/undo`) and `/chat save` conversation checkpoints |

Other fork-only novelty or IDE-coupled commands not in scope:
`/bugMemory`, `/corgi`, `/docs`, `/editor`, `/exportSession` (covered by `/chat share` and `/export atif`), `/gemmaStatus`, `/ide`, `/permissions`, `/policies`, `/privacy`, `/profile`, `/setupGithub`, `/shortcuts`, `/tasks`, `/terminalSetup`, `/vim`, `/voice`.

---

## Provider parity

| Provider | Status | Notes |
|----------|--------|-------|
| `gemini-apikey` | Implemented | Gemini API key via `google.golang.org/genai` |
| `gemini-vertex` | Implemented | Google Cloud Vertex AI (`aiplatform.googleapis.com`, pay-as-you-go via service-account key, key file, or ADC; see [vertex-ai.md](vertex-ai.md)) |
| `gemini-enterprise` | Implemented | Google Gemini Enterprise (`discoveryengine.googleapis.com` `:streamAssist`, per-seat Standard/Plus license via human OAuth or Workforce Identity ADC; see [gemini-enterprise.md](gemini-enterprise.md)) |
| `openai-chat` | Implemented | OpenAI Chat Completions (OpenAI, OpenRouter, DeepSeek, xAI, Groq, Mistral, local vLLM, llama-server, and custom endpoints) |
| `openai-responses` | Implemented | OpenAI Responses API (SSE, reasoning effort, optional response chaining) |
| `anthropic` | Implemented | Native Anthropic Messages API (SSE, tool use, adaptive/extended thinking, prompt caching, optional workspace ID) |
| `aws-bedrock` | Deferred | Not implemented |
| Consumer Gemini OAuth / Code Assist | Deferred | Not supported (AD-002) |

---

## Streaming parity

| Scenario | Status | Notes |
|----------|--------|-------|
| OpenAI-chat SSE headless | Verified | `TestParityHeadlessMock`: mock server, exit 0, non-empty text |
| Gemini streaming | Implemented | Provider-level streaming and `IncludeThoughts` tests (`gemini-apikey`, `gemini-vertex`, and `gemini-enterprise`) |
| OpenAI Responses SSE | Implemented | Provider-level streaming and reasoning effort tests |
| Anthropic Messages SSE | Verified | `TestE2E_MockAnthropicToolCall`: mock `/v1/messages` server, thinking and tool use |

---

## TUI presentation parity

Functional and presentation parity with and beyond the fork's Ink UI (see [tui-themes.md](tui-themes.md) and [terminal-and-keyboard.md](terminal-and-keyboard.md)):

| Surface | Status | Notes |
|---------|--------|-------|
| Semantic theme system | Implemented | `internal/ui/theme`: purple-accent `Default` and monochrome `Greyscale` |
| `/theme` command and `Alt+T` | Implemented | `/theme default`, `/theme greyscale`, and live `Alt+T` cycling |
| `NO_COLOR` / `ui.theme: greyscale` | Implemented | Forces monochrome attributes |
| Structured message roles | Implemented | User, assistant, info, error, tool, and confirmation cards |
| Rich tool confirmations | Implemented | Allow once / Allow session / Deny band with colorized unified diff preview for file edits |
| Launch banner and tips | Implemented | Sagittarius ASCII logo, version, and tips (`ui.hideBanner` / `ui.hideTips`) |
| Footer context and cache usage | Implemented | Context percentage, token count, mode, reasoning effort, and approval posture |
| Exit goodbye screen | Implemented | Token/cost breakdown and `sagittarius --resume <id>` hint after alt-screen teardown |
| Markdown and code rendering | Implemented | Headings, lists, tables, fenced code blocks, inline formatting, and soft-wrap copy rejoining |
| Full footer column config | Deferred | Fork `ui.footer.items` registry not ported |
| Extended screen-reader prefixes | Deferred | `--screen-reader` disables alternate screen and mouse capture |

---

## CLI flag parity

| Flag | Status | Notes |
|------|--------|-------|
| `-p` / `--prompt` | Implemented | Single headless turn |
| `-m` / `--model` | Implemented | Model override for this run |
| `-d` / `--debug` | Implemented | Debug `slog` logging |
| `-v` / `--version` | Implemented | Also `sagittarius version [--json]` |
| `--self-update` | Implemented | In-place release binary update |
| `--screen-reader` | Implemented | Plain terminal mode |
| `--resume` / `-r` | Implemented | ID, index, or `latest` (bare `--resume` defaults to `latest`) |
| `--temp` | Implemented | Ephemeral chat deleted on close |
| `--list-sessions` / `--archived` | Implemented | Active or archived session listing |
| `--delete-session` | Implemented | Delete by ID or index |
| `--output-format` | Implemented | `text`, `json`, or `stream-json` |
| `--tui` / `--gui` / `--new-window` | Implemented | Terminal UI or cross-platform Desktop GUI (macOS, Linux, Windows) |
| `--ssh` | Implemented | OpenSSH and Google Cloud IAP (`iap://...`) remote workspaces |
| `--attach` / `--tls` | Implemented | Per-user Protocol v2 daemon attach (local socket or TCP+mTLS) |
| `--worktree` / `-w` | Stub | AD-020: flag and experimental gate validated, worktree creation not executed |

---

## Known gaps and intentional differences

### AD-017: OS kernel sandbox not ported

The fork's Seatbelt (macOS) and Landlock (Linux) wrappers are not ported. Workspace confinement uses path validation and `os.Root` (`internal/fsservice` and `sagittarius proxy`).

### AD-018: Shadow-git `/restore` replaced by file snapshots

Shadow git repository creation and `/restore` are not implemented. Sagittarius snapshots `write_file` and `edit` targets directly for `/diff` and `/undo`, and supports `$rewindTo` records when loading fork JSONL transcripts.

### AD-019: `/resume` lists sessions; `/chat resume` opens the interactive picker

`/resume` prints the text list of saved sessions in-chat. Interactive session and checkpoint switching lives under `/chat resume` (and `--resume` on CLI startup).

### AD-020: `--worktree` stub

The flag is accepted and the experimental gate is checked, with instructions printed for manual git worktree setup.
