# Agent-driven testing

Sagittarius can be exercised end-to-end without a terminal, so a Cursor agent
(or CI) can create apps, route models per mode, and verify tool execution and
local snapshots directly from the command line. This guide covers the headless
flags, the `stream-json` contract, the paired interactive workflow, and the
end-to-end harness.

## Headless agent recipes

Run a single non-interactive turn with `-p`. By default destructive tools are
denied headlessly; pass `--yolo` to let the model write files and run shell
commands.

```bash
# Create a small app (writes allowed).
sagittarius --yolo -p "Create a Go hello-world program in main.go and a go.mod."

# Read-only inspection in ask mode (writes and shell are blocked).
sagittarius --mode ask -p "Summarize what main.go does."

# Compare per-mode model routing by repeating with different modes.
sagittarius --mode plan -p "Outline a refactor of the config loader."
sagittarius --mode agent -p "Implement the first step of that refactor."
```

Approval policy and interaction mode are independent axes:

| Axis | Flag | Values |
|------|------|--------|
| Tool approval | `--approval-mode`, `--yolo`/`-y` | `default`, `autoEdit`, `yolo` |
| Interaction mode | `--mode` | `agent`, `plan`, `ask`, `debug` |

`ask` and `plan` enforce read-only tool policy in the scheduler regardless of the
approval policy, so `--mode ask --yolo` still blocks writes (see
[interaction-modes.md](interaction-modes.md)).

## Slash commands without a TTY

`--slash` runs one slash command headlessly and exits. This is how an agent
inspects snapshots and modes after a headless write:

```bash
sagittarius --slash "/mode show"
sagittarius --slash "/diff"
sagittarius --slash "/undo"
sagittarius --slash "/help"
```

Commands that open an interactive dialog (bare `/providers`, `/models`) print a
message and exit 2 rather than crashing.

Because each invocation is a separate process, pin a shared session id so a write
and a later `/diff` or `/undo` see the same snapshot history:

```bash
export SAGITTARIUS_SESSION_ID="agent-run-1"
cd /tmp/sag-test
sagittarius --yolo --output-format stream-json -p "create hello.txt with content hi"
sagittarius --slash "/diff"   # shows the diff for hello.txt
sagittarius --slash "/undo"   # removes hello.txt
```

## Observability: `--output-format stream-json`

`stream-json` emits one JSON object per line, so an agent can verify tool
execution from stdout:

| Type | Shape |
|------|-------|
| `text` | `{"type":"text","text":"<delta>"}` |
| `tool_start` | `{"type":"tool_start","tool":"<name>"}` |
| `tool_result` | `{"type":"tool_result","tool":"<name>","text":"<summary>"}` |
| `info` | `{"type":"info","text":"<message>"}` |
| `error` | `{"type":"error","error":"<message>"}` |

```bash
sagittarius --yolo --output-format stream-json -p "write notes.md with a TODO list"
# {"type":"tool_start","tool":"write_file"}
# {"type":"tool_result","tool":"write_file","text":"wrote notes.md"}
# {"type":"text","text":"Done."}
```

When `sagittarius.verify.suggestAfterWrite` is enabled, a turn that writes files
emits one extra `info` line reminding the model to verify before finishing:

```bash
# {"type":"tool_result","tool":"write_file","text":"wrote notes.md"}
# {"type":"info","text":"Files were written. Verify the changes ..."}
```

The reminder fires at most once per turn and never runs checks automatically.

## Verifying prompt-cache stability (`assertPromptCache`)

Set `sagittarius.debug.assertPromptCache` to `true` in `settings.json` (this
developer-only flag is edited directly in `settings.json`, not in `/settings`)
to assert that Sagittarius never mutates the sent prompt prefix unexpectedly
between rounds:

- Before every model request, Sagittarius hashes the system prompt, the tool
  schema list, and each message in history.
- On rounds after the first, if the system prompt hash, tool list hash, or any
  prior message hash changes without an expected lifecycle cause (`compression`,
  `truncation`, `reasoning-prune`, `user-command`, `mode-switch`, `model-switch`,
  `mcp-reload`, `session-switch`, or `budget-cut-retry`), the turn fails fast
  with an error naming the round and reason (for example,
  `prompt cache assertion failed on round 3: unexpected prefix break (history-mutated@msg[1])`).
- Inspect the prefix stability summary at any time with `--slash "/stats cache"`.

## Paired interactive workflow

For the full TUI (themes, dialogs, confirm prompts) the agent does not automate
Bubble Tea. Instead, run a paired workflow:

1. You run interactive `sagittarius` in a Cursor terminal.
2. The agent supplies prompts for you to paste.
3. The agent verifies the result out of band: workspace files, the snapshot
   index under `~/.sagittarius/tmp/<slug>/snapshots/<sessionId>.jsonl`, and any
   `settings.json` changes.

No code automation is required: the headless flags above cover everything an
agent needs to drive and verify on its own.

## In-process session testing (`internal/engine`)

Every CLI entry point (`-p`, `--slash`, interactive TUI, and Google Chat) constructs
its session through `engine.OpenSession(ctx, engine.Options)`. No package below
`cmd/sagittarius` calls `os.Getwd`: callers pass an explicit, absolute `Root`
directory, a `SessionID` (generated with `engine.NewSessionID()` in multi-session
hosts), and an optional `tools.Host` (defaulting to `tools.LocalHost`).

Go tests can open two or more independent repository sessions inside a single
process without changing the process working directory:

```go
sess, err := engine.OpenSession(ctx, engine.Options{
    Root:         repoDir,
    SessionID:    engine.NewSessionID(),
    ApprovalMode: agent.ApprovalYolo,
})
if err != nil {
    t.Fatal(err)
}
defer sess.Close()
```

See `internal/engine/isolation_test.go` for a reference test that drives
concurrent sessions under `-race` and checks checkpoints, debug dumps,
`MEMORY.md`, spill files, snapshots, session JSONLs, and LSP working directories
for isolation.

## Daemon and Protocol v2 testing (`internal/daemon`, `pkg/client`, `internal/client`)

To exercise the per-user daemon and Protocol v2 over a local Unix socket, see
[`protocol/v2.md`](protocol/v2.md) and the conformance suite in
`internal/daemon/conformance_test.go`:

```bash
SAGITTARIUS_DAEMON_SOCKET=/tmp/sag-test.sock sagittarius daemon status
SAGITTARIUS_DAEMON_SOCKET=/tmp/sag-test.sock sagittarius --attach
SAGITTARIUS_DAEMON_SOCKET=/tmp/sag-test.sock sagittarius daemon stop
```

## Running the E2E harness

The end-to-end suite lives in [`tests/e2e/`](../tests/e2e) and drives the
compiled binary as a subprocess.

```bash
# Live mode (default): real providers, cheap models. Needs at least one key.
make e2e

# Key-free, deterministic mock mode.
make e2e-mock

# macOS only: build Sagittarius.app and run the desktop tests. A missing
# bundle fails here instead of skipping (SAGITTARIUS_E2E_REQUIRE_DESKTOP=1).
make e2e-desktop

# Or via the script (adds an up-front key check in live mode).
scripts/smoke-e2e.sh         # live
scripts/smoke-e2e.sh --mock  # mock
```

Live mode discovers configured providers (Gemini, OpenAI, OpenAI Responses) via
the same credential resolution the binary uses, and **skips** providers without
a usable key: it fails only when the script finds zero keys. Control cost by
overriding the per-provider model:

```bash
SAGITTARIUS_E2E_MODEL_GEMINI=gemini-2.0-flash \
SAGITTARIUS_E2E_MODEL_OPENAI=gpt-4o-mini \
make e2e
```

A plain `go test ./...` neither runs live scenarios (they require
`SAGITTARIUS_E2E_LIVE=1`, set by `make e2e`) nor the mock scenarios (they require
`SAGITTARIUS_E2E_MOCK=1`), so the default test run never makes network calls.

## Tests and your own Sagittarius setup

Tests are safe to run on a machine where you also use Sagittarius. They never
read or write your real `~/.sagittarius` or your OS keychain:

- Inside a `go test` binary, credentials always use the encrypted file store,
  never the OS keychain. The macOS login keychain ignores `HOME`, so this is the
  only reliable way to keep tests away from your stored keys. The file store
  refuses to run in a test unless `SAGITTARIUS_HOME` points somewhere else.
- Tests set `SAGITTARIUS_HOME` to a temp directory. New tests that touch
  settings, sessions, or credentials must do the same.
- Live E2E runs give each subprocess a temp `SAGITTARIUS_HOME` that holds copies
  of your `settings.json` and credentials file. Your real `projects.json` never
  picks up temp work directories.
- `make e2e` sets `SAGITTARIUS_TEST_REAL_CREDENTIALS=1` so the test binary can
  find the keys you have stored. Set it yourself when you run a live test by
  hand, for example
  `SAGITTARIUS_E2E_GEMINI=1 SAGITTARIUS_TEST_REAL_CREDENTIALS=1 go test ./internal/provider -run TestGeminiThoughtSignatureLive -v`.

Project roots are resolved through symlinks (`storage.CanonicalRoot`). On macOS,
`t.TempDir()` sits under `/var`, which links to `/private/var`, so compare paths
against the resolved form (`filepath.EvalSymlinks`) in tests.
