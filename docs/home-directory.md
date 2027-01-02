# Sagittarius home directory

Sagittarius keeps all of its global state under a dedicated home directory,
`~/.sagittarius` by default (configurable via `paths.globalDir` or
`SAGITTARIUS_DIR`). This is separate from the gemini-cli fork's `~/.gemini`:
Sagittarius never reads or writes `~/.gemini`.

## First run

On first launch Sagittarius creates `~/.sagittarius` (mode `0700`). When you
start a session in a project for the first time it also records the project in a
small registry. Everything else is created lazily, only when the corresponding
feature is used, matching the fork's behavior.

### Interactive first run (no provider configured)

If you launch the TUI with no active provider or no API key for the active
provider, Sagittarius opens a first-run setup overlay instead of exiting:

1. Choose **Gemini** (API key), **Google Cloud Vertex AI** (pay-as-you-go), **Google Gemini Enterprise** (per-seat Standard or Plus license), a **vendor preset** (OpenAI, OpenAI Responses, OpenRouter, Anthropic, DeepSeek, xAI, Groq, Mistral, and others), or a **custom OpenAI-compatible** endpoint.
2. Enter your credentials or project details (API key, service-account key or ADC project for Vertex AI, project/location/engine for Gemini Enterprise, or base URL for custom endpoints).
3. Pick a starting model from a live discovery list.

Completing the wizard writes `settings.json`, stores credentials, and switches
you into a normal chat session. Headless mode (`-p`) still requires a configured
provider up front.

### Created eagerly

| Path | Purpose |
|------|---------|
| `~/.sagittarius/` | Global home directory |
| `~/.sagittarius/projects.json` | Maps each absolute project path to a short slug |
| `~/.sagittarius/tmp/<slug>/.project_root` | Ownership marker (contains the project path) |
| `~/.sagittarius/history/<slug>/.project_root` | Ownership marker (reserved for checkpointing) |
| `~/.sagittarius/plans/<slug>/.project_root` | Ownership marker for per-project plans (mode `0700`) |

The slug is derived from the project's folder name (for example a project at
`/home/you/work/my-app` gets the slug `my-app`). If two different projects share
a folder name, the second one gets a numeric suffix (`my-app-1`).

### Created lazily (on first use)

| Path | Created when |
|------|--------------|
| `~/.sagittarius/settings.json` | You change a setting (first-run onboarding, providers wizard, `/mode`, etc.) |
| `~/.sagittarius/sagittarius-credentials.json` | You store an API key and no OS keychain is available |
| `~/.sagittarius/tmp/<slug>/chats/*.jsonl` | First conversation turn (session history) |
| `~/.sagittarius/tmp/<slug>/snapshots/<sessionId>.jsonl` | First snapshotted `write_file` (powers `/diff` and `/undo`) |
| `~/.sagittarius/tmp/<slug>/spill/sagittarius-spill-*.log` | First oversized shell/grep/find_symbol result (full output; the model sees a head+tail preview) |
| `~/.sagittarius/plans/<slug>/*.md` | Plan files written in `plan` mode, Team Lead mode, or `/goal --interview` (directory `0700`, files `0600`). Falls back to `<repo>/<projectDir>/plans/` if the global directory is unavailable or read-only |
| `~/.sagittarius/skills/` | You add a user skill |
| `~/.sagittarius/prompts/<name>.md` | You save a custom system prompt in `/system-prompt` (directory `0700`, files `0600`) |
| `~/.sagittarius/agents/` | You add a user agent definition |
| `~/.sagittarius/extensions/<name>/` | You install an extension |

## Project-level directory

Per-project configuration lives in `<repo>/.sagittarius/` by default
(configurable via `paths.projectDir`, globally or per project):

| Path | Purpose |
|------|---------|
| `<repo>/<projectDir>/settings.json` | Project settings (merged over global, trusted workspaces only) |
| `<repo>/<projectDir>/MEMORY.md` | Project-scoped memory entries |
| `<repo>/<projectDir>/skills/` | Project skills |
| `<repo>/<projectDir>/agents/` | Project agent definitions |
| `<repo>/<projectDir>/plans/` | Fallback plan files when `<globalDir>/plans/<slug>/` is unavailable or read-only |
| `<repo>/<projectDir>/team/` | Team Lead specs, charters, and handoff notes |
| `<repo>/<projectDir>/trash/` | Soft-deleted workspace files (hidden from explorer, search, and watchers) |
| `<repo>/<projectDir>/snapshots/` | File snapshots for `/diff` and `/undo` |

The sibling `<repo>/.agents/skills/` and `~/.agents/skills/` skill roots are
still read when present. Skill precedence (lowest to highest, case-insensitive
by name) is: extensions → `~/.agents/skills/` → `<globalDir>/skills/`
(`~/.sagittarius/skills/`) → `<repo>/.agents/skills/` → `<repo>/<projectDir>/skills/`.
If you set `paths.projectDir` to `.agents` (or `paths.globalDir` to `~/.agents`),
Sagittarius deduplicates the matching skill root automatically. Overridden skill
locations are shown in `/skills` and **Tools & Skills → Skills**, and skill
companion files (`references/`, `scripts/`, `assets/`) are readable via
`read_file`, `list_directory`, and `grep_search` (read-only; never writable) on
both local and remote SSH sessions.

On remote SSH ToolHost sessions, your local `~/.sagittarius/AGENTS.md`,
`~/.sagittarius/MEMORY.md`, and user-global skills remain your portable baseline,
while `<remoteGlobalDir>/AGENTS.md` (following remote `home.json`, skipped when
identical to local), remote ancestor/project `AGENTS.md`, remote project
`<repo>/<projectDir>/MEMORY.md`, and remote project skills layer on top. Use
Brain-Remote (`sagittarius daemon bridge`) when you want a session to use only
the remote server's global home.

## Custom directory overrides

You can move both the global directory (`~/.sagittarius`) and the per-project
directory (`.sagittarius`) from **Settings -> General -> Paths**, `/settings` in
the TUI, or `settings.json`. Both settings are blocked while any session has an
active turn so in-flight transcripts and snapshots cannot be torn.

### Global directory (`paths.globalDir`, Global only)

Set `paths.globalDir` to any absolute path or `~/subdir` path (for example
`~/.agent`). Paths cannot point to `/`, bare `~`, `$HOME` itself, or a directory
nested inside the current global folder.

When you save `paths.globalDir`:

1. Sagittarius runs a recursive pre-flight check before moving anything. If a
   target file already exists with different contents, the move stops with a
   conflict error naming the colliding paths and leaves every file where it is.
   Non-conflicting sibling files in a shared folder (such as `~/.agent/skills/`
   entries from another tool) merge cleanly file by file.
2. All global Sagittarius files (`settings.json`, `AGENTS.md`, `MEMORY.md`,
   `skills/`, `agents/`, `prompts/`, `extensions/`, `projects.json`, `tmp/`,
   `history/`, `logs/`, `ssh/`, `daemon/tls/`, `client-tls/`, `desktop-ui.json`,
   `desktop-backups/`, `composer-drafts/`, `tui-drafts/`,
   `sagittarius-credentials.json`, `trusted_hooks.json`, `bin/`, `cache/`) move
   to the new folder. Any mid-move failure rolls back every completed move.
3. Sagittarius writes a small bootstrap pointer at `~/.sagittarius/home.json`
   recording `globalDir` and the exact `managedEntries` it moved in. CLI runs,
   the daemon, and `Sagittarius.app` read `home.json` on startup to locate the
   active global directory before opening `settings.json`.
4. The live daemon re-points its settings store to `<newGlobalDir>/settings.json`
   right away so further edits stay in sync. Because a running daemon cannot
   re-bind its live Unix socket (`run/daemon.sock`) or open log file in place,
   restart Sagittarius and the daemon so `run/` and `logs/` switch over cleanly.
   On the next daemon start, any empty leftover `~/.sagittarius/run/` folder is
   removed automatically.

To move everything back, clear or reset `paths.globalDir` (or set it back to
`~/.sagittarius`). Sagittarius moves only its own managed entries back to
`~/.sagittarius/`, deletes `~/.sagittarius/home.json`, and leaves unrelated
files from other tools untouched in the shared directory.

### Project directory (`paths.projectDir`, Global or Project scope)

`paths.projectDir` accepts a single clean folder name (for example `.agent`).
Path separators (`/`, `\`), `:`, `.`, `..`, `.git`, trailing dots or spaces,
control characters, Windows reserved device names, and names over 64 bytes are
rejected. Project `settings.json` files cannot supply `paths.*`: the merge
ignores `paths` from project files so a cloned repository cannot redirect your
directories.

- **Project scope (single workspace)**: Overrides the folder name for that
  repository only. Sagittarius moves `<repo>/<oldDir>/` to `<repo>/<newDir>/`
  (works on both local and remote SSH workspaces), stores the mapping under
  `paths.projectDirOverrides` in global `settings.json`, and leaves no
  `.sagittarius/` folder behind in the repository. Clearing the override moves
  the folder back to the global default.
- **Global scope (all projects)**: Changes the default project directory name
  for every project without a per-project override. Sagittarius migrates the
  active workspace and every reachable local registered project in
  `projects.json` that has `<root>/<oldDir>` on disk. Registered projects with
  conflicts or missing permissions are skipped safely and counted in the
  returned status notice. Clearing the global setting restores `.sagittarius`
  and moves non-overridden projects back.

Protected-path guards, file explorer hiding, `@` mention completion, grep and
symbol exclusions, trash operations, and filesystem watchers (local and remote)
follow the active project directory name immediately while keeping
`.sagittarius/{trash,snapshots}` protected as well.

### Project settings merge (dual-scope model)

Sagittarius uses a dual-scope settings model: a **global** file at
`~/.sagittarius/settings.json` and an optional **project** file at
`<repo>/.sagittarius/settings.json`. At startup both files are loaded and merged
into a single effective `Merged` view. The merged document is never written back,
so the project file can never leak into the global one.

**Merge rules (project wins):**

| Path pattern | Strategy |
|---|---|
| Scalars (`ui.theme`, `providers.active`, mode routing strings) | Project value replaces global when set |
| `mcpServers` | Shallow merge by server name (project adds/overrides; global is the base) |
| `providers.<id>.models` | Merge by model id, then field by field (a project `temperature` keeps the global cached context limit and reasoning support) |
| `providers.<id>.activeModels` | Project replaces entirely when set |
| `sagittarius.modes.*` | Project value replaces global when set |
| `sagittarius.systemPrompt` | Project value replaces global when set |
| Provider `baseUrl` and `wireFormat`, custom provider definitions | Global only. A project file cannot change where requests go; the merge ignores these fields and logs a warning |
| Credentials / API keys | Never in either file |

**What you can store per scope:**

| Setting | Opens on | Notes |
|---|---|---|
| Current model (`/model` picker) | **Project** | `/model provider/model` saves globally; add `--project` to save for this repo only |
| Mode overrides (`/modes`) | **Project** | Per-repo agent/plan/ask/debug routing |
| Subagent routing (`/subagents`) | **Project** | |
| MCP server definitions (`/mcp`) | **Project** | Servers can be global or project; pick the scope in the form |
| MCP tool toggles (`/tools`) | Server's file | Saved in whichever file defines the server; project servers show `[project]` |
| System prompt preset (`/system-prompt`) | **Project** | Press Tab in the picker (or pass `--global`) to save globally; `r` or `/system-prompt clear` clears a scope |
| Provider preferences (`/providers`) | **Global** | Active models, default model, temperature, system prompt, and the other per-provider settings can be saved to either file |
| Per-model settings (`/models`) | **Global** | Either file |
| `/settings` rows | **Global** | Either file |
| API keys, provider URL and wire format, custom provider definitions | Global only | Marked `[global only]` in the project view of `/providers` |

**Saving to a scope:**
- Every dialog that saves settings shows a `Save to:` line under its title.
  Press Tab to switch between Global and Project; the change applies to the
  next save. Text fields keep Tab for themselves, so switch before you open one.
- In the project view, a value set in the project file shows as `= value` and
  a value inherited from the global file as `(global: value)`.
- When a session has no project folder (for example it starts in your home
  directory), the `Save to:` line is hidden and everything saves globally.
- Headlessly, use `/modes override` and `/modes clear` with an optional
  `global|project` trailing argument (default: project), or
  `/model --project provider/model`.
- The `/settings` browser lets you view any key in the selected scope file,
  toggle booleans, edit values, and `Ctrl+L` to clear a key from that scope only
  (falling back to the other scope or the built-in default).

For snapshots and undo specifically see [snapshots-and-undo.md](snapshots-and-undo.md).

## Standards files: AGENTS.md

Sagittarius reads `AGENTS.md` into the system prompt, never `GEMINI.md`.

- Global standards: `~/.sagittarius/AGENTS.md` (optional; read if present).
- Project standards: `AGENTS.md` files discovered by walking up from your working
  directory to the home boundary, inclusive of the home directory itself. Outer
  files come first, inner files last.

**These files are yours.** Write them by hand, or generate one with `/init`. The
memory subsystem does not touch them at all: `/memory` and the `save_memory` tool
never read, create, edit, or delete an `AGENTS.md` (see `MEMORY.md` below). Asking
Sagittarius to "put this rule in AGENTS.md" still works and goes through the
ordinary confirmation-gated file tools, which show you a diff.

`.agents/` is **skills only** (`~/.agents/skills/`, `<repo>/.agents/skills/`).
Putting an `AGENTS.md` at `~/.agents/AGENTS.md` has no effect; that path is not
read.

## Memory files: MEMORY.md

Facts recorded across sessions live in a separate, Sagittarius-owned file so a
machine-appended log never lands in your standards document.

- Global memory: `~/.sagittarius/MEMORY.md`
- Project memory: `<repo>/.sagittarius/MEMORY.md`

Format is a flat list of dated bullets, e.g. `- (2026-09-12) deploy target is
gs://foo-prod`. An undated bullet is still valid, so you can hand-edit freely.
Both files are injected after the `AGENTS.md` sections and carry a header marking
them as reference material, so a recorded fact never outranks an authored standard.

Because they are sent on **every request**, each file is capped by
`sagittarius.memory.maxRunes` (default 8192 runes, `0` = unlimited, set per scope
in `/settings` → Memory). Nothing is truncated or evicted automatically: an add at
the ceiling is refused and names `/memory list`, `/memory remove <n>`, and
`/memory compact` as the ways to free space. `/memory list` shows usage against
the cap.

### Cleaning up entries added before the split

Earlier versions appended memories under a `## Sagittarius Added Memories`
heading inside an `AGENTS.md`. Those entries are left exactly where they are.
There is no migration: moving your file content uninvited is the behavior this
separation exists to stop.

They are still part of your standards, since `AGENTS.md` is read on every
request either way, but `/memory` no longer sees them: they will not appear in
`/memory list` and `/memory remove` cannot reach them. Delete the heading and
its bullets by hand when you want them gone, or copy any you want to keep into
`MEMORY.md`. It is your file, so a text editor is the right tool.

## Environment variables

| Variable | Effect |
|----------|--------|
| `SAGITTARIUS_HOME` | Overrides the user home root. The canonical pointer lives at `$SAGITTARIUS_HOME/.sagittarius/home.json` and default paths become `$SAGITTARIUS_HOME/.sagittarius/…`. |
| `SAGITTARIUS_DIR` | Overrides the active global Sagittarius directory directly (absolute path or `~/subdir`), taking precedence over `~/.sagittarius/home.json` and the default `~/.sagittarius`. |
| `SAGITTARIUS_FORCE_FILE_STORAGE=true` | Store credentials in the encrypted file instead of the OS keychain. |
| `SAGITTARIUS_SYSTEM_SETTINGS_PATH` | Override the system settings path (`/etc/sagittarius/settings.json`). |
| `SAGITTARIUS_SYSTEM_DEFAULTS_PATH` | Override the system defaults path. |

## Migrating from gemini-cli

Sagittarius starts fresh. It does not import anything from `~/.gemini`. After
switching you will need to:

- Re-enter provider API keys (via first-run onboarding or the `/providers` wizard).
- Re-curate your providers and active models.

Session history recorded by gemini-cli under `~/.gemini/tmp/` will not appear in
`/resume`, because Sagittarius reads only `~/.sagittarius/tmp/`.
