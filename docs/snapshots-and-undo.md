# Local snapshots, `/diff`, and `/undo`

Sagittarius records the file changes it makes during a session so you can review
them before moving on and revert them if they are wrong. This is a lightweight,
local-only feature: it does not require git and never talks to a remote.

## How it works

Every time the agent runs the `write_file` tool, Sagittarius captures the file's
content immediately before and after the write. From that it can show you a
unified diff (`/diff`) and restore the previous bytes (`/undo`). Only changes
Sagittarius itself makes are tracked — unrelated edits you or other processes
make to the working tree are not.

Snapshots are stored outside your project, under
`~/.sagittarius/tmp/<slug>/snapshots/<sessionId>.jsonl`, so the agent's own file
tools (which are confined to the project root) can never reach or corrupt them.

> Design note: rather than a shadow git repository (the approach used by some
> other tools, which has had data-loss bugs around silent `git add` failures and
> multi-gigabyte diffs), Sagittarius stores before/after content directly and
> computes diffs in process. This is simpler, works in non-git projects, and is
> session-scoped by construction.

## Commands

| Command | Behavior |
|---------|----------|
| `/diff` | Show the net unified diff of every file changed this session. |
| `/diff <path>` | Only show files whose path contains `<path>`. |
| `/undo` | Revert the most recent file change. |
| `/undo <n>` | Revert the last `n` changes (most recent first). |
| `/undo --force [<n>]` | Revert even if a file was edited or deleted outside the agent since the write. |

`/undo` restores the previous content of a file, or removes a file that did not
exist before the change. If a file was modified or deleted after Sagittarius
wrote it, `/undo` refuses to overwrite your edits unless `--force` (`-f`) is
passed. If a change cannot be reverted (see limitations) the command reports it
and still reverts earlier non-conflicting entries only after the conflict is
resolved.

## Configuration

Snapshots are on by default. Configure them in `settings.json`, either globally
(`~/.sagittarius/settings.json`) or per project
(`<repo>/.sagittarius/settings.json`, which wins for that project):

```json
{
  "sagittarius": {
    "snapshots": {
      "enabled": true,
      "maxFileBytes": 2097152
    }
  }
}
```

- `enabled` — turn snapshotting on or off. Default `true`.
- `maxFileBytes` — files larger than this (default 2 MiB) are recorded as
  metadata only. Their diff is shown as "too large" and they cannot be reverted,
  which keeps a single huge generated file from blowing up memory or the index.

## Limitations

- Snapshotting covers file-mutating tools (`write_file`, `edit`). Files changed
  by `run_shell_command` are not snapshotted — use the desktop **Changes ->
  Worktree** tab (`git diff HEAD`) or your own git history for those.
- `/diff` and `/undo` also run headlessly via `sagittarius --slash "/diff"` /
  `--slash "/undo"` (see [agent-testing.md](agent-testing.md)). Set
  `SAGITTARIUS_SESSION_ID` to share one snapshot history across the write and the
  `--slash` invocations; otherwise each process uses its own per-pid session.
- The snapshot JSONL index stores turn metadata (`kind: "turn"`), review
  accept baselines (`kind: "accept"`), and undoable rejections
  (`kind: "reject"`) alongside tool writes. Legacy v1 indexes without `kind`
  replay cleanly; an older binary reading a v2 index treats `reject` entries as
  ordinary writes. If `/undo` pops a write covered by an `accept`, that file's
  accept baseline is cleared so the reverted change becomes pending again.

## Project boundary enforcement

A related, independent feature blocks file mutations outside the project root.
See [SECURITY.md](../SECURITY.md#project-boundary-enforcement) for the boundary
flag and the shell heuristic.
