```
     · ✦ ·
  »»»»»»———➤
  S A G I T T A R I U S
```

# Sagittarius

[![Release](https://img.shields.io/github/v/release/undeadindustries/sagittarius)](https://github.com/undeadindustries/sagittarius/releases/latest)
[![CI](https://github.com/undeadindustries/sagittarius/actions/workflows/ci.yml/badge.svg)](https://github.com/undeadindustries/sagittarius/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white)](https://go.dev/dl/)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Wiki](https://img.shields.io/badge/Docs-GitHub_Wiki-brightgreen)](https://github.com/undeadindustries/sagittarius/wiki)

Sagittarius is a native Go AI agent for software engineering, systems administration, and IT operations. It ships as a single CLI/TUI binary and a native Desktop app, with no Node.js or Python runtime required.

## Highlights

- **Repository-safe configuration:** Settings resolve as `Chat > Project > Global`. API keys, provider URLs, wire formats, and elevation rules come only from global config, so a cloned repository cannot redirect requests. Secrets stay in environment variables, the OS keychain, or an encrypted file.
- **Multi-provider and Model Garden:** Built-in support for Google AI Studio (`gemini-apikey`), Google Cloud Vertex AI & serverless Model Garden (`gemini-vertex` for Gemini, Claude, DeepSeek, Llama, Mistral, Grok, and Qwen), per-seat Gemini Enterprise (`:streamAssist`), native Anthropic Messages, OpenAI Chat Completions, OpenAI Responses, OpenRouter, and local vLLM or `llama-server`.
- **Orchestrator, Team Lead, and `/goal`:** Route `agent`, `plan`, `ask`, `debug`, `team-lead`, subagent classes (`research`, `coding`, `reviewer`), and the `/goal` evaluator to different providers and models. Switch into `team-lead` mode to coordinate specialist chats across multiple projects with plan gates, per-project write locks, and reboot-safe pause/resume, or run `/goal --interview` for autonomous build-and-verify loops with visual screenshot checks.
- **Real PTY shell and undoable edits:** Commands run in a real PTY (`Tab` forwards interactive stdin, `Ctrl+B` manages background jobs). Every file edit is snapshotted for `/diff`, `/undo`, and per-hunk review in the Desktop **Changes** panel. Post-write linters and LSP diagnostics scope warnings to lines changed in the session.
- **Terminal, Desktop, SSH, and Google Chat:** Use the Bubble Tea TUI (with mouse selection and OSC 52 clipboard over SSH), the native Wails v3 Desktop app (file explorer, CodeMirror 6 + LSP, integrated terminal, inline plan comments, turn rewind), remote workspaces over OpenSSH or Google Cloud IAP, headless CI runs (`-p`, `stream-json`, Harbor ATIF v1.7 export), or a 1:1 Google Chat DM bridge.

## Installation

### Homebrew (macOS and Linux)

```bash
# CLI / TUI (macOS and Linux)
brew install undeadindustries/tap/sagittarius

# Desktop App (macOS arm64, Developer ID signed and Apple notarized)
brew install --cask undeadindustries/tap/sagittarius
```

### Desktop App Downloads

Download installers from [GitHub Releases](https://github.com/undeadindustries/sagittarius/releases/latest):

- **macOS (`arm64`):** `sagittarius-desktop_<version>_darwin_arm64.dmg` (Developer ID signed and Apple notarized)
- **Linux (`amd64`/`arm64`):** `.deb` package or `.tar.gz` archive
- **Windows (`amd64`/`arm64`):** `.zip` archive (uses ConPTY + PowerShell)

### CLI Binary (Linux / macOS)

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

### From Source

Requires Go 1.27.5 or later ([go.dev/dl](https://go.dev/dl/)):

```bash
make build
./bin/sagittarius --version
```

Update an installed binary anytime with `/update install` or `sagittarius --self-update`.

## Quick Start

Run `sagittarius` in any project directory. First launch opens provider onboarding; change providers or per-model settings later with `/providers`, `/model`, and `/models`.

Put project rules in `AGENTS.md` (read-only to the agent). Runtime memories live separately in `MEMORY.md` (`/memory`).

| Action | Linux / Windows | macOS |
| --- | --- | --- |
| Switch mode (`agent`, `plan`, `ask`, `debug`) | `Shift+Tab` or `Alt+1`..`Alt+4` | `Shift+Tab` or `Option+1`..`Option+4` |
| Cycle models | `Ctrl+/` and `Ctrl+Shift+/` | `Ctrl+/` and `Ctrl+Shift+P` |
| Toggle YOLO (skip tool prompts) | `Alt+Y` | `Option+Y` |
| Step reasoning effort | `Alt+R` | `Option+R` |
| Toggle thinking box | `Ctrl+T` | `Ctrl+T` |
| Copy last reply or code blocks | `/copy`, `/copy code` | `/copy`, `/copy code` |
| Headless single prompt | `sagittarius -p "your prompt"` | `sagittarius -p "your prompt"` |
| Resume a saved session | `sagittarius --resume latest` | `sagittarius --resume latest` |

## Documentation

Full guides live on the **[Sagittarius Wiki](https://github.com/undeadindustries/sagittarius/wiki)** (generated automatically from [`docs/`](docs/)):

| Area | Key Guides |
| --- | --- |
| **Getting Started** | [Desktop App](https://github.com/undeadindustries/sagittarius/wiki/Desktop-App), [Terminal & Keyboard](https://github.com/undeadindustries/sagittarius/wiki/Terminal-and-Keyboard), [Home Directory & Config](https://github.com/undeadindustries/sagittarius/wiki/Home-Directory), [TUI Themes](https://github.com/undeadindustries/sagittarius/wiki/TUI-Themes) |
| **Providers & Auth** | [Vertex AI & Model Garden](https://github.com/undeadindustries/sagittarius/wiki/Vertex-AI), [Gemini Enterprise](https://github.com/undeadindustries/sagittarius/wiki/Gemini-Enterprise) |
| **Modes & Workflows** | [Interaction Modes & Team Lead](https://github.com/undeadindustries/sagittarius/wiki/Interaction-Modes), [System Prompts](https://github.com/undeadindustries/sagittarius/wiki/System-Prompts), [Subagents](https://github.com/undeadindustries/sagittarius/wiki/Subagents), [Snapshots, Diff & Undo](https://github.com/undeadindustries/sagittarius/wiki/Snapshots-and-Undo), [Code Quality](https://github.com/undeadindustries/sagittarius/wiki/Code-Quality) |
| **Tools & Remote** | [Shell Execution](https://github.com/undeadindustries/sagittarius/wiki/Shell-Execution), [MCP Servers & OAuth](https://github.com/undeadindustries/sagittarius/wiki/MCP-Servers), [Remote Workspaces (SSH & IAP)](https://github.com/undeadindustries/sagittarius/wiki/Remote-Workspaces), [TCP + mTLS Listener](https://github.com/undeadindustries/sagittarius/wiki/TCP-mTLS-Listener), [Google Chat Bridge](https://github.com/undeadindustries/sagittarius/wiki/Google-Chat-Bridge) |
| **Reference** | [Commands & Flags](https://github.com/undeadindustries/sagittarius/wiki/Commands-and-Flags), [Settings Reference](https://github.com/undeadindustries/sagittarius/wiki/Settings-Reference), [Headless Testing](https://github.com/undeadindustries/sagittarius/wiki/Agent-Testing), [Protocol v2](https://github.com/undeadindustries/sagittarius/wiki/Protocol-v2) |

## Development

```bash
make test        # unit tests (includes docs/ manifest & link checks)
make vet         # go vet
make lint        # golangci-lint
make race        # race detector
make wiki-build  # render Wiki locally into bin/wiki
```

See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md). Licensed under the [Apache License 2.0](LICENSE).
