# Remote Workspaces Over SSH

Sagittarius can work on repositories hosted on remote Linux or macOS machines over standard OpenSSH. By default, the agent loop, provider credentials, session transcripts, and undo snapshots stay on your client machine while file, search, symbol, and PTY shell tools run on the remote host ("brain local, hands remote").

If you need to reach a daemon from a client without OpenSSH, see the opt-in [TCP + mTLS daemon listener](tcp-listener.md) (off by default).

## Architecture

### Default mode: Brain local, hands remote

When you open a remote workspace, Sagittarius spawns your system `ssh` client with a scrubbed environment and runs `sagittarius proxy --root <remote-path>` on the target host over stdio.

- **Credentials never cross the wire:** Provider API keys, Vertex service-account keys, and client environment secrets stay on your local machine. The `ssh` child process receives only a minimal OS, locale, and `SSH_AUTH_SOCK` allowlist.
- **Host-enforced confinement:** `sagittarius proxy` confines workspace file operations inside `os.Root` on the remote host. Path traversal (`..`), symlink escapes outside the workspace, and writes to protected repository metadata (`.git/hooks`, `.git/config`, `.sagittarius/settings.json`) are refused on the host with JSON-RPC error `-32009` (`permission_denied`).
- **Local session continuity:** Conversation JSONL logs and `/diff` + `/undo` file snapshots live under `~/.sagittarius/tmp/<slug>/` on your client keyed by `ssh://<host-id>/<abs-path>`, so you can inspect transcripts and revert remote edits even if the network drops.
- **Clean process teardown:** Remote commands run in dedicated process groups. If the SSH stream drops, `sagittarius proxy` terminates every child process group it started so build or test jobs do not linger as orphans.

### Opt-in mode: Brain remote (`sagittarius daemon bridge`)

If you prefer the remote machine to run the full agent loop (for example, to keep turns running while your laptop sleeps or to reach a local vLLM endpoint bound to `127.0.0.1` on a remote workstation), you can enable `brainRemote` on a host profile.

- **Security boundary:** Brain-remote mode attaches to `sagittarius daemon bridge` on the remote host and uses that host's own `~/.sagittarius/settings.json`, provider credentials, sessions, and hooks.
- **Explicit per-host consent:** Connecting to a brain-remote host requires recorded user consent (`consentVersion: 1`). Headless and daemon calls without recorded consent fail immediately with error `-32012` (`consent_required`) before spawning `ssh`.

## Quickstart

### 1. Save and test a remote host profile

```bash
sagittarius remote add buildbox alice@buildbox.example.com --default-root /srv/app
sagittarius remote test buildbox
```

`sagittarius remote list` displays configured profiles alongside host aliases discovered from `~/.ssh/config`.

### 2. Provision the remote `sagittarius` binary

If `sagittarius` is not yet installed on the remote host, install a SHA-256-verified release binary into `~/.sagittarius/bin/sagittarius`:

```bash
sagittarius remote provision buildbox
```

Development builds have no published release to download, so they upload a matching local build instead. `make remote-binaries` puts `linux-amd64` and `linux-arm64` companions in `bin/remote/` (override with `REMOTE_PLATFORMS`), and `make desktop-app` copies them into `Sagittarius.app/Contents/Resources/remote/`. Sagittarius looks for a companion in this order:

1. The running executable, when it already targets the remote OS and architecture.
2. `<exe dir>/remote/sagittarius-<os>-<arch>`.
3. `<exe dir>/../Resources/remote/sagittarius-<os>-<arch>` (inside the app bundle).

A companion is only used when its embedded build info matches the remote OS, architecture, and the client's version stamp. To upload a specific file instead:

```bash
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags grammar_set_core -o /tmp/sagittarius-linux ./cmd/sagittarius
sagittarius remote provision buildbox --yes --proxy-binary /tmp/sagittarius-linux
```

Every provisioning path verifies the SHA-256 digest on the remote host before atomically renaming the binary into place (`0700` directory, `0755` executable). Set `--provisioning never` on hosts managed exclusively by configuration management tools.

### Keeping the remote binary current

Before the first remote session on a host, Sagittarius checks the installed binary. It compares the version first, then the SHA-256 digest, so rebuilding the same version is still detected. The result is one of:

- `current`: connect normally.
- `outdated`: a different build is installed.
- `missing`: nothing is installed yet.

What happens next depends on the host's `provisioning` setting:

| Setting | Missing binary | Outdated binary |
| --- | --- | --- |
| `ask` (default) | Prompt to install | Prompt to update, or keep the installed version |
| `auto` | Install without asking | Update without asking |
| `never` | No check; the connection fails if nothing is installed | No check; connect with the installed version |

The daemon checks each host once per daemon lifetime. Choosing **Use installed version** also lasts until the daemon restarts. In the terminal, a non-interactive run never prompts. It prints the `sagittarius remote provision <id> --yes` command instead and fails only when the binary is missing.

`sagittarius remote test <id>` and the desktop **Test** button report the client version, the remote version, the binary status, and where an install would come from (release download or local build). When no install source exists, they explain how to make one.

### 3. Open a remote session

Interactive TUI:

```bash
sagittarius --ssh buildbox:/srv/app
# Or use the profile's defaultRoot:
sagittarius --ssh buildbox
```

Headless prompt, `/diff`, and `/undo`:

```bash
SAGITTARIUS_SESSION_ID=deploy-1 sagittarius --ssh buildbox:/srv/app --yolo -p "run the unit tests and fix any failing assertions"
SAGITTARIUS_SESSION_ID=deploy-1 sagittarius --ssh buildbox:/srv/app --slash "/diff"
SAGITTARIUS_SESSION_ID=deploy-1 sagittarius --ssh buildbox:/srv/app --slash "/undo"
```

macOS Desktop app (`Sagittarius.app`):

- Click the host selector in the top-left sidebar header (`Local` by default) to add, test, or provision an SSH host.
- Select the remote host, then click **Open Project** or **New...** to browse remote directories over SSH without blocking the UI.
- Or hand off directly from a terminal: `sagittarius --gui --ssh buildbox:/srv/app`.

## Settings Precedence and Placement Rules

In default brain-local mode, settings merge in this order:

1. Client global `~/.sagittarius/settings.json`
2. Client host profile (`remoteHosts.<id>` in client global `settings.json`)
3. Remote workspace `<remote-root>/.sagittarius/settings.json`

Remote `~/.sagittarius/settings.json` is never read in brain-local mode. Project-scoped `.sagittarius/settings.json` files remain subject to the untrusted-repo lockdown: they cannot define custom providers, override provider `baseUrl` or `wireFormat`, or define `remoteHosts` entries. Ignored fields emit an informational audit notice at session startup.

### Instructions, memory, hooks, MCP servers, and skills

| Feature | Default execution / source | Remote host behavior |
| --- | --- | --- |
| Global `AGENTS.md` | Client `~/.sagittarius/AGENTS.md` + remote `~/.sagittarius/AGENTS.md` | Both load into the system prompt (client first, then remote host rules, then workspace `AGENTS.md` walk) |
| `MEMORY.md` | Client `~/.sagittarius/MEMORY.md` + remote `<repo>/.sagittarius/MEMORY.md` | Global `/memory` stays on the client; project `/memory` reads and writes on the remote repo |
| Project hooks (`<repo>/.sagittarius/settings.json`) | Remote host (`ToolHost`) | Always runs on remote host |
| Global hooks (`~/.sagittarius/settings.json`) | Client machine | Set `"runsOn": "host"` on the hook entry |
| Stdio MCP servers | Client machine | Set `"runsOn": "host"` on the server entry |
| HTTP / SSE MCP servers | Client machine | Client-only in Phase 4 |
| Workspace skills (`<repo>/.agents/skills/`, `.sagittarius/skills/`) | Remote host | Discovered directly from remote repo |
| Global skills (`~/.sagittarius/skills/`, `~/.agents/skills/`) | Synced on `activate_skill` | Staged to remote `~/.sagittarius/cache/skills/<name>-<sha256>/` (16 MiB cap) |

## Configuration Reference (`remoteHosts`)

Host profiles live under top-level `remoteHosts` in your client global `~/.sagittarius/settings.json`:

```json
{
  "remoteHosts": {
    "buildbox": {
      "ssh": "alice@buildbox.example.com",
      "port": 22,
      "label": "Linux Build Server",
      "defaultRoot": "/srv/app",
      "proxyPath": "",
      "provisioning": "ask",
      "controlMaster": true,
      "brainRemote": {
        "enabled": false
      }
    }
  }
}
```

- `ssh`: OpenSSH destination (`user@host` or `~/.ssh/config` alias). Must not start with `-` or contain whitespace.
- `port`: Optional SSH port (`1` to `65535`).
- `defaultRoot`: Default absolute remote directory when `--ssh <id>` omits `:/abs/path`.
- `proxyPath`: Optional absolute path to `sagittarius` on the remote host, or `local:/abs/path` for local dev uploads.
- `provisioning`: `"ask"` (default), `"auto"`, or `"never"`. See [Keeping the remote binary current](#keeping-the-remote-binary-current).
- `controlMaster`: Reuses a managed OpenSSH multiplexing socket (`ControlMaster=auto`, `ControlPersist=10m`) under `~/.sagittarius/run/` (falling back to `/tmp/sag-ssh-<uid>/` when socket paths approach the 104-byte Unix domain socket limit).

## Troubleshooting

- **SSH asks for a passphrase or host key confirmation in headless mode:** Non-interactive runs (`-p`, `--slash`, and background daemon sessions) set `-o BatchMode=yes` so SSH fails fast instead of hanging on a hidden prompt. Load your key into `ssh-agent` (`ssh-add`) and verify host keys once with `sagittarius remote test <id>`.
- **Version mismatch on connect:** Accept the update prompt, or run `sagittarius remote provision <id>` to update `~/.sagittarius/bin/sagittarius` on the remote host to match your client build.
- **"dev build with no published release archive":** The client could not find a local companion build for the remote platform. Run `make remote-binaries` (or `make desktop-app` for the app bundle), or pass `--proxy-binary <path>`.
- **Socket path too long on macOS or NFS homes:** Sagittarius automatically falls back to `/tmp/sag-ssh-<uid>/cm-%C` (`0700`) whenever `~/.sagittarius/run/cm-%C` exceeds 92 bytes.
