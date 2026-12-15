# Shell Execution in Sagittarius

Sagittarius implements a robust, feature-complete shell execution system designed for agentic AI usage, reaching parity with and exceeding `gemini-cli`.

## Windows hosts

On a Windows host the shell tool runs PowerShell (`pwsh`, or Windows PowerShell 5.1 when `pwsh` is missing) in a ConPTY pseudo-terminal instead of `bash -c` in a Unix PTY. Commands are passed with `-EncodedCommand`, so one command is limited to roughly 12,000 characters. The rest of this page describes the Unix behaviour; see [desktop.md](desktop.md#shell-commands-on-windows) for the Windows details.

## Features

1. **PTY Emulation & Headless VT**
   Every shell command executed by the `run_shell_command` tool is spawned inside a Pseudo-Terminal (PTY) using `github.com/creack/pty`.
   Its output is pumped through a headless VT emulator (`github.com/charmbracelet/x/vt`), providing accurate formatting, color-stripping, and handling of interactive console updates (like progress bars and carriage returns).

2. **Live Output Streaming**
   Commands stream their output live to the TUI. You don't have to wait for a 30-second task to finish to see what it is doing; the TUI updates in-place dynamically.

3. **Background Process Management**
   - **Auto-backgrounding**: Any foreground command that exceeds a threshold (default 30 seconds) is automatically detached and moved to the background. This ensures the AI turn is never blocked indefinitely by a server process (e.g. `python3 -m http.server`).
   - **Explicit backgrounding**: The model can explicitly request `is_background=true` for known servers.
   - **`&` Child Capture**: If a command spawns a background child using `&` (e.g. `sleep 30 &`), a shell trap `jobs -p` captures the child's PID and registers it.

4. **Background Process Viewer (Ctrl+B)**
   Pressing `Ctrl+B` opens an interactive background process viewer overlay, allowing you to list all tracked background processes, view their real-time uptime and status, read their log files, and selectively kill them.

5. **Spill files for large output**
   Completed command output larger than 64 KiB is truncated to a head+tail preview before it is
   sent to the model. When the spill directory can be written, the full text lands at
   `~/.sagittarius/tmp/<slug>/spill/sagittarius-spill-*.log` (mode `0600`) and the preview names
   that path so the model can page it with `read_file` (`start_line` / `end_line`). The tool
   result includes `spill_file`, `truncated`, and `total_lines`. `read_file` accepts that
   absolute path only when it is a regular file whose parent is exactly the configured spill
   directory and whose name matches `sagittarius-spill-*.log` (symlinks and other out-of-root
   paths stay rejected). If the spill directory is missing or the write fails, the preview is
   still truncated and says no spill file was written: there is no `spill_file` key, and the
   model is told to re-run with narrower arguments. Backgrounded commands keep using their live
   `log_file`; only the echoed "output so far" is capped, and that marker names the log rather
   than a spill file. The same spill pattern applies to large `grep_search` and `find_symbol`
   result text.

6. **Capped background logs (AD-110)**
   Each command's PTY log in `/tmp/sagittarius-shell-*.log` is rotated in place at 8 MiB
   (most recent bytes kept, with a marker naming the cap). A TTY-aware child such as
   `lsblk -f` can emit unbounded column padding through a PTY; without the cap that
   filled a disk (479 GB observed). Write errors (including ENOSPC / disk full) are
   logged once and further output is discarded while the PTY is still drained so the
   child does not block; the tool result then carries that error instead of a silent
   `(empty)` (AD-111). At most 16
   exited-process logs are retained (`Ctrl+B` still lists the row with an empty path
   in the background processes dialog).
   `Close` deletes exited logs and a startup sweep removes `/tmp` artifacts older than
   24 hours. Unlinking an open log does not free space: only the writer stopping
   (or a process exit that closes the fd) does.

7. **Interactive PTY Input & Focus (Tab / Shift+Tab)**
   Both user-initiated commands (`!` / `/run`) and model-driven `run_shell_command` executions run in an interactive PTY.
   While a shell tool card is running in the TUI:
   - Pressing **Tab** enters PTY focus mode, routing keystrokes directly into the process's PTY master handle (for answering interactive prompts like `[sudo] password:`, confirmation prompts `[y/N]`, or interacting with terminal programs).
   - While focused, the automatic backgrounding timer is paused so slow password or text entry is not interrupted.
   - Pressing **Shift+Tab** leaves PTY focus and returns control to the composer (re-arming the auto-background timer from when focus was left).
   - Keystrokes like `Esc` and `Ctrl+C` pass directly through to the process while focused in the PTY; outside focus, `Esc` cancels the turn.
   - Passwords typed under terminal no-echo mode are not echoed or captured in the output; however, any input echoed by the process will appear in the card output and model transcript.

## Safety & Process Groups

Commands are spawned in their own Process Group (`Setpgid: true` implicitly via `pty.Start`). When a command is canceled (via `Esc`), a `SIGKILL` is dispatched to the entire process group (`-pid`), ensuring that no orphaned children or zombie processes are left behind.

## `tools.Host` Execution Seam

All built-in workspace tools (`read_file`, `write_file`, `edit`, `list_directory`, `grep_search`, `find_symbol`, `run_project_checks`, `run_shell_command`, and `wait_until`) perform file I/O, symlink resolution, `PATH` lookups, pipe commands, and PTY execution through the `tools.Host` interface (`internal/tools/host.go`) rather than calling `os` or `os/exec` directly.

`tools.LocalHost` is the default implementation used by CLI and local sessions. Subprocess tools and sibling subsystems (`hooks`, `lsp`, `mcp`, `diagnostics`, and prompt environment snapshots) receive the host's environment slice rather than reading `os.Environ()` directly, while `tools.Scheduler` policy gates remain authoritative before execution.

