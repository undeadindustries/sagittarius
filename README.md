```
     · ✦ ·
  »»»»»»———➤
  S A G I T T A R I U S
```

# Sagittarius

Sagittarius is a terminal AI agent for software engineering, system administration, and IT operations. It is one native Go binary. It treats your repositories and servers as live production systems, where uptime, safety, and predictable behavior matter more than speed.

Sagittarius started as a 1:1 Go port of `gemini-cli`. Upstream development on `gemini-cli` ended, and the alternative forks were brittle. Sagittarius grew into an independent agent harness for large software projects, server administration, and workflow automation.

We test Sagittarius against OpenCode, Hermes, and DeepSeek. The goal of these comparisons is safer, more production-ready code, tighter scope, and predictable tool use during server maintenance.

## Why Sagittarius

**It does not let a repository take over the agent.** Settings resolve in three tiers: per-chat overrides (saved in the session JSONL for models, Orchestrator routing, subagents, and system prompts), project (`<repo>/.sagittarius/settings.json`), and global (`~/.sagittarius/settings.json`). API keys, provider URLs, wire formats, and provider definitions come only from the global file. A cloned repository cannot send your requests to a different endpoint. Keys live in environment variables, the OS keychain, or an encrypted file, never in settings.

**It can undo what it wrote.** Sagittarius snapshots each file before the agent changes it. `/diff` shows what changed in the session, and `/undo` reverts it. In the Desktop app, the **Changes** panel lets you review diffs by file or by turn and accept or reject individual hunks.

**It has personas for code, servers, and specialist chats.** Built-in personas (`programmer`, `sysadmin`, `personal-assistant`, and `creative-assistant`, each with full and lite variants) plus custom Markdown prompts in `~/.sagittarius/prompts/` can be set per chat, per project, or globally. Two chats in the same repository can use completely different personas without colliding. The sysadmin prompt detects the OS, release, init system, and package manager before it acts, and detects them again on the target host over SSH or inside a container.

**It stays in scope.** The system prompts tell the model to change only what the request needs. They also tell it to prefer the standard library, then dependencies the project already uses. After each write, Sagittarius runs the project's own checks. Linter warnings on lines the session did not change go to you, not to the model, so a one-line fix does not turn into a refactor.

**It has a real shell.** The shell tool runs in a PTY. Press `Tab` on a running command to type into it, for example a `sudo` password or an interactive prompt. Long-running processes can move to the background, and `Ctrl+B` lists them.

**It talks to the providers you already use.** Sagittarius includes three built-in Google providers: Gemini API key (`gemini-apikey`), Vertex AI (`gemini-vertex`), and Gemini Enterprise (`gemini-enterprise`). Vertex AI bills pay-as-you-go on `aiplatform.googleapis.com` ([docs/vertex-ai.md](docs/vertex-ai.md)), whereas per-seat Gemini Enterprise licenses use Discovery Engine `:streamAssist` with human OAuth or ADC ([docs/gemini-enterprise.md](docs/gemini-enterprise.md)). Do not use raw Vertex AI for a per-seat Gemini Enterprise license. Sagittarius also has native adapters for Anthropic Messages (Claude with prompt caching, tool use, and adaptive or extended thinking), OpenAI Chat Completions (OpenRouter, DeepSeek, local vLLM, llama-server, and compatible endpoints), and the OpenAI Responses API. Separate connect and first-token timeouts catch a server that accepts a request and stops responding. No Node.js or Python runtime is necessary.

**Orchestrator routes each role to the right model.** Assign different providers and models to `agent`, `plan` (read-only except `docs/plans/`), `ask` (read-only), `debug`, `team-lead`, subagent classes (`research`, `coding`, `reviewer`), and the `/goal` evaluator. Toggle **Orchestrator** on or off per chat, per project, or globally (`/orchestrator on|off`, `/model`, or the Desktop model picker) to pause into single-model mode without losing saved routes. Switch workspace modes with `Shift+Tab` or `Alt+1`..`Alt+4` (see [docs/interaction-modes.md](docs/interaction-modes.md)).

**Team Lead mode coordinates specialist chats across projects.** In the Desktop app and `sagittarius --attach`, switch a chat to `team-lead` (`/team-lead`) to manage specialist Team Member chats. Team Lead can create new members or coordinate chats you already primed (`+ Attach Chat` or `/team attach`). It runs on a locked manager persona with a prompt-cache-safe Active Team Roster, and it never edits source code or runs shell commands directly. A per-project turn mutex serializes writers while leaving read-only `ask` chats and `/btw` side questions open. The **Plan gate** requires members to write and get approval on a plan before editing, even under yolo. Turn **Create members: OFF** (`/team create-members off`) to restrict Team Lead to chats you attach, review member tool confirmations that bubble up to you, or click **Take Over** (`/takeover`) to reclaim any chat immediately (see [docs/interaction-modes.md](docs/interaction-modes.md#team-lead-mode)).

**Autonomous `/goal` runs build, test, and visual-check loops.** Run `/goal <objective>` (or `/goal --interview <objective>` to answer clarifying questions first and lock a spec in `docs/plans/<slug>-goal.md`) to work iteratively until an independent read-only Evaluator verifies every acceptance criterion and check command. Both workers and the Evaluator can inspect workspace images via `read_file` and screenshots returned by MCP tools, with automatic turn-age image eviction so long visual loops do not exhaust context.

**It works in the terminal, over SSH, as a desktop app, and in Google Chat.** The Bubble Tea TUI has in-app drag selection, rejoins wrapped lines when you copy, and copies to your local clipboard over SSH and tmux with OSC 52. The Desktop app adds a collapsible right panel with a virtualized file explorer, CodeMirror 6 editor with LSP navigation and rename, interactive **Changes** diff review, inline **Plan** comments, integrated **Terminal**, `/btw` side questions, and a turn-navigation rail with fork and rewind. You can link any live Desktop, Team Lead, or `--attach` chat to a 1:1 Google Chat DM (`/google-chat on` or the **Google Chat** header button) to monitor `/goal` runs, answer questions or tool approvals, and send prompts from your phone ([docs/google-chat.md](docs/google-chat.md)). Headless mode (`-p`, `--slash`, `--output-format stream-json`, `--google-chat-only`) runs in scripts and CI and exports Harbor ATIF v1.7 trajectories.

## Installation

### Homebrew (macOS and Linux)

```bash
brew trust undeadindustries/tap
brew install undeadindustries/tap/sagittarius
```

### GitHub Releases

[GitHub Releases](https://github.com/undeadindustries/sagittarius/releases) has binaries for Linux, macOS, and Windows (amd64 and arm64). Windows builds come as `.zip` files. On Linux or macOS, this script finds your platform and the latest release, then installs into `/usr/local/bin`:

```bash
VERSION=$(curl -sS https://api.github.com/repos/undeadindustries/sagittarius/releases/latest \
  | grep -o '"tag_name": *"[^"]*"' | cut -d'"' -f4)
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m); case "$ARCH" in x86_64) ARCH=amd64 ;; aarch64|arm64) ARCH=arm64 ;; esac
ASSET="sagittarius_${VERSION#v}_${OS}_${ARCH}.tar.gz"

curl -sSLO "https://github.com/undeadindustries/sagittarius/releases/download/${VERSION}/${ASSET}"
curl -sSLO "https://github.com/undeadindustries/sagittarius/releases/download/${VERSION}/checksums.txt"
sha256sum -c checksums.txt --ignore-missing
tar -xzf "$ASSET"
sudo mv sagittarius /usr/local/bin/
sagittarius --version
```

To pin a version, set `VERSION` by hand (for example `VERSION=v0.30.1`) and skip the first command. If you only plan to connect to a Linux or macOS server over SSH from your laptop, you do not need to install Sagittarius on the server manually: SSH sessions install and update a helper binary in `~/.sagittarius/bin/sagittarius` automatically (see [docs/remote.md](docs/remote.md)).

The macOS CLI and desktop app are not signed with an Apple Developer account, so Gatekeeper blocks the first run. Remove the quarantine flag after you install:

```bash
sudo xattr -d com.apple.quarantine /usr/local/bin/sagittarius
# For the desktop app:
xattr -dr com.apple.quarantine /Applications/Sagittarius.app
```

### Desktop app

There is also a desktop app for macOS, Linux (`.deb` and `.tar.gz`), and Windows (`.zip`). It runs your sessions in the same background daemon the TUI can attach to. See [docs/desktop.md](docs/desktop.md) for install steps, the Linux GPU switch, and how the shell works on Windows (PowerShell instead of bash).

### From source

Building from source needs Go 1.27.5 or later ([go.dev/dl](https://go.dev/dl/)).

```bash
make build
./bin/sagittarius --version
```

### Updates

Run `/update` to check for a new version, and `/update install` to replace the binary. If the binary sits in a root-owned directory such as `/usr/local/bin`, Sagittarius asks to retry with `sudo` interactively (handing the terminal directly to `sudo` in the TUI, or offering **Run in Terminal (`sudo`)…** in the Desktop app); you can also run `sudo sagittarius --self-update` directly from a shell.

## Quick start

Run `sagittarius` in a project directory. On the first launch, a setup screen asks for a provider (Gemini, Vertex AI, Gemini Enterprise, Anthropic, OpenRouter, another vendor preset, or a custom OpenAI-compatible endpoint), its credentials, and a starting model. Later, use `/providers` and `/models` to change them.

Write your standards in `AGENTS.md`. Sagittarius reads `~/.sagittarius/AGENTS.md` for all projects and `AGENTS.md` in the project root for that project. The agent never edits these files through its memory tools. Facts it learns go to a separate `MEMORY.md`, which you manage with `/memory`.

The most common controls:

| Action | Linux / Windows | macOS |
|--------|-----------------|-------|
| Switch mode (agent, plan, ask, debug) | `Shift+Tab`, or `Alt+1` ... `Alt+4` | `Shift+Tab`, or `Option+1` ... `Option+4` |
| Cycle models | `Ctrl+/` and `Ctrl+Shift+P` | `Ctrl+/` and `Ctrl+Shift+P` |
| Run tools without asking for this session | `Alt+Y` (yolo on or off) | `Option+Y` (yolo on or off) |
| Step the reasoning effort | `Alt+R` | `Option+R` |
| Show or hide the thinking box | `Ctrl+T` | `Ctrl+T` |
| Scroll conversation | `PgUp` / `PgDn` | `Fn+Up` / `Fn+Down` |
| Copy the last reply, or only its code | `/copy`, `/copy code` | `/copy`, `/copy code` |
| Run one prompt without the TUI | `sagittarius -p "your prompt"` | `sagittarius -p "your prompt"` |
| Resume a session | `sagittarius --resume latest` on startup, or `/chat resume` in-app (`/resume` lists saved sessions) | `sagittarius --resume latest` on startup, or `/chat resume` in-app (`/resume` lists saved sessions) |
| Start a temporary chat (deleted on close) | `sagittarius --temp` | `sagittarius --temp` |

On macOS, Option chords work even when the terminal sends special characters (`®`, `¥`, etc.). The complete keyboard reference, scrolling, and copy over SSH are in [docs/terminal-and-keyboard.md](docs/terminal-and-keyboard.md). All slash commands and flags are in [docs/reference/commands.md](docs/reference/commands.md).

## Documentation

**Usage and reference**

- [Terminal, keyboard, and mouse](docs/terminal-and-keyboard.md): shortcuts, screen layout, scrolling, copy and paste, FAQ
- [Commands and flags](docs/reference/commands.md): every slash command and headless flag
- [Settings](docs/reference/settings.md): every `settings.json` key
- [Home directory](docs/home-directory.md): `~/.sagittarius` layout and the global and project merge rules
- [Themes](docs/tui-themes.md)

**Agent behavior and tools**

- [Interaction modes](docs/interaction-modes.md): agent, plan, ask, debug, Team Lead coordination, and Orchestrator model routing
- [System prompts](docs/system-prompts.md): personas, custom prompts, variants, and per-chat, project, and global scope rules
- [Shell execution](docs/shell-execution.md): the PTY shell and background processes
- [Snapshots and undo](docs/snapshots-and-undo.md): `/diff` and `/undo`
- [Code quality](docs/code-quality.md): project checks and LSP diagnostics
- [Subagents](docs/subagents.md): research and coding children
- [Working memory](docs/working-memory.md): the scratchpad and session search
- [Web tools](docs/web-tools.md): search and fetch
- [MCP servers](docs/tools/mcp-server.md)
- [Hooks](docs/hooks.md)
- [Google Chat bridge](docs/google-chat.md)
- [Remote workspaces over SSH](docs/remote.md) and the opt-in [TCP + mTLS daemon listener](docs/tcp-listener.md)
- [Example skill: verify-after-edit](docs/skills/verify-after-edit/SKILL.md)

**Testing and benchmarks**

- [Agent testing](docs/agent-testing.md): headless end-to-end recipes
- [Benchmarks](docs/benchmarks.md): Harbor trials
- [Trajectory analysis](docs/trajectory-analysis.md): ATIF export and diagnostics

## Development

```bash
make test    # unit tests
make vet     # go vet
make lint    # golangci-lint
make race    # race detector
```

## License

Apache License 2.0. See [LICENSE](LICENSE).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). By participating, you agree to the [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities as described in [SECURITY.md](SECURITY.md).
