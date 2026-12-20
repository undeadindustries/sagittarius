package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"

	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

// backgroundStartGrace is how long an explicit background command is observed
// after Start before the tool returns. Long enough to surface immediate
// failures (e.g. "address already in use", syntax errors) and capture a startup
// banner, short enough that the agent turn is not blocked.
const backgroundStartGrace = 750 * time.Millisecond

// defaultAutoBackgroundAfter is how long a FOREGROUND command may run before it
// is automatically moved to the background. This is the safety net that
// guarantees the agent turn always receives a result: a server invoked without
// is_background (e.g. `python3 -m http.server`) would otherwise block forever in
// cmd.Wait(). Commands that finish under this threshold return their full output
// synchronously as before; only genuinely long-lived processes are backgrounded.
const defaultAutoBackgroundAfter = 30 * time.Second

// maxShellTimeoutSeconds bounds explicit per-call foreground timeouts passed
// via timeout_seconds.
const maxShellTimeoutSeconds = 600

// NestedAgentEnvVar marks a process started by the shell tool so a nested
// sagittarius can tell it is running inside a tool call. Commands run in a PTY,
// which makes stdin and stdout TTYs unconditionally, so the usual terminal
// detection would happily start a second interactive TUI painting over its
// parent's alt-screen and never exiting. The entry point in cmd/sagittarius
// refuses the interactive path when this is set.
const NestedAgentEnvVar = "SAGITTARIUS_TOOL_CHILD"

type shellTool struct {
	ws *Workspace
	// autoBackgroundAfter is the foreground auto-background threshold. A field
	// (not a const) so tests can shorten it; production uses the default.
	autoBackgroundAfter time.Duration
	bgMgr               *bgproc.Manager
	spillDir            string
	// maxLogBytes caps the per-command log file. Zero means maxShellLogBytes.
	// Tests set a smaller value to assert rotation without writing megabytes.
	maxLogBytes int64
	// wrapLog, if set, wraps the PTY log writer. Tests inject a failing
	// writer; production leaves it nil.
	wrapLog func(io.Writer) io.Writer
}

func newShellTool(ws *Workspace, bgMgr *bgproc.Manager, spillDir string) Tool {
	return &shellTool{ws: ws, autoBackgroundAfter: defaultAutoBackgroundAfter, bgMgr: bgMgr, spillDir: spillDir}
}

func (t *shellTool) Name() string { return ShellToolName }

func (t *shellTool) RequiresConfirmation() bool { return true }

// Shell tool declaration text. The POSIX strings are the long-standing wire
// contract and must stay byte-identical; the Windows strings describe the
// PowerShell invocation built by windowsShellInvocation.
const (
	shellDescPOSIX = "Executes a given shell command as `bash -c <command>`. " +
		"Command is executed as a subprocess that leads its own process group. " +
		"For long-running processes that do not exit on their own (e.g. dev " +
		"servers like `python3 -m http.server`, `npm run dev`, `node server.js`), " +
		"set is_background=true: the command is started, observed briefly to catch " +
		"immediate failures, then left running while the tool returns its PID and a " +
		"log-file path. Do NOT append `&` yourself — use is_background instead. A " +
		"foreground command that runs too long is automatically moved to the " +
		"background so the turn is never blocked indefinitely."
	shellCommandDescPOSIX = "Exact bash command to execute as `bash -c <command>`"

	shellDescWindows = "Executes a given PowerShell command on Windows (`pwsh -NoProfile " +
		"-NonInteractive`, or Windows PowerShell 5.1 when pwsh is not installed). " +
		"Write PowerShell, not bash: use `;` or newlines between statements, " +
		"`$env:NAME` for environment variables, and cmdlets such as Get-ChildItem, " +
		"Get-Content, and Select-String. Native programs (git, go, npm) work as usual. " +
		"Command is executed in its own job object, so the whole process tree is " +
		"stopped on cancel. For long-running processes that do not exit on their own " +
		"(e.g. dev servers like `npm run dev`, `node server.js`), set " +
		"is_background=true: the command is started, observed briefly to catch " +
		"immediate failures, then left running while the tool returns its PID and a " +
		"log-file path. Do NOT use Start-Job, Start-Process, or `&` to background " +
		"work yourself — use is_background instead. A foreground command that runs " +
		"too long is automatically moved to the background so the turn is never " +
		"blocked indefinitely."
	shellCommandDescWindows = "Exact PowerShell command to execute"
)

func (t *shellTool) targetOS() string {
	if t.ws == nil {
		return runtime.GOOS
	}
	return hostTargetOS(t.ws.Host())
}

func (t *shellTool) Declaration() provider.ToolDeclaration {
	desc, cmdDesc := shellDescPOSIX, shellCommandDescPOSIX
	if t.targetOS() == targetOSWindows {
		desc, cmdDesc = shellDescWindows, shellCommandDescWindows
	}
	return provider.ToolDeclaration{
		Name:        ShellToolName,
		Description: desc,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				ShellParamCommand: map[string]any{
					"type":        "string",
					"description": cmdDesc,
				},
				ShellParamIsBackground: map[string]any{
					"type": "boolean",
					"description": "Run the command in the background and return immediately. " +
						"Use for servers and other processes that never exit on their own. " +
						"Output is streamed to a log file whose path is returned.",
				},
				ShellParamTimeoutSeconds: map[string]any{
					"type":    "integer",
					"minimum": 1,
					"maximum": maxShellTimeoutSeconds,
					"description": "Optional explicit timeout in seconds for a foreground command (1–600). " +
						"When set, overrides the default 30s auto-background threshold and kills the command if it exceeds this duration.",
				},
			},
			"required": []string{ShellParamCommand},
		},
	}
}

func (t *shellTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	return t.ExecuteStream(ctx, args, nil)
}

func (t *shellTool) ExecuteStream(ctx context.Context, args map[string]any, sink ToolOutputSink) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	command, err := stringArg(args, ShellParamCommand)
	if err != nil {
		return nil, err
	}
	if IsDangerousCommand(command) {
		return nil, &ToolError{
			Code:    ErrCodeSandboxDenial,
			Message: fmt.Sprintf("command blocked by safety policy: %s", command),
		}
	}

	background, _, err := boolArg(args, ShellParamIsBackground)
	if err != nil {
		return nil, err
	}
	timeoutSecs, hasTimeout, err := intArg(args, ShellParamTimeoutSeconds)
	if err != nil {
		return nil, err
	}
	if hasTimeout && (timeoutSecs < 1 || timeoutSecs > maxShellTimeoutSeconds) {
		return nil, fmt.Errorf("%s must be between 1 and %d", ShellParamTimeoutSeconds, maxShellTimeoutSeconds)
	}

	grace := t.autoBackgroundAfter
	var hardTimeout time.Duration
	if background {
		grace = backgroundStartGrace
	} else if hasTimeout {
		grace = 0
		hardTimeout = time.Duration(timeoutSecs) * time.Second
	}
	stdin := ptyStdinFrom(ctx)
	result, err := t.run(ctx, command, background, grace, hardTimeout, sink, stdin)
	if err != nil && errors.Is(err, context.DeadlineExceeded) {
		if _, isToolErr := errors.AsType[*ToolError](err); isToolErr {
			return nil, err
		}
		return nil, &ToolError{Code: ErrCodeExecutionTimeout, Message: "command timed out"}
	}
	return result, err
}

// userShellWaitForever disables auto-background so a user `!` command
// stays in the foreground until it exits or the context is canceled.
const userShellWaitForever time.Duration = 0

// ExecuteUser runs command in the PTY without auto-background, optionally
// accepting keystrokes on stdin. It is the user-`!` path, not a model tool call.
func (t *shellTool) ExecuteUser(ctx context.Context, command string, sink ToolOutputSink, stdin *PTYStdin) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if IsDangerousCommand(command) {
		return nil, &ToolError{
			Code:    ErrCodeSandboxDenial,
			Message: fmt.Sprintf("command blocked by safety policy: %s", command),
		}
	}
	return t.run(ctx, command, false, userShellWaitForever, 0, sink, stdin)
}

// run starts command with stdout+stderr redirected to a temp log file, then
// waits for one of three outcomes:
//
//   - the process exits within grace -> return its output + exit code (the
//     normal synchronous case; the log file is removed);
//   - ctx is canceled -> kill the process group and return ctx.Err();
//   - grace elapses while the process is still running -> leave it running and
//     return its PID, log-file path, and any startup output captured so far.
//
// A log file (not a pipe) is used so the child can keep writing after the tool
// returns without risking SIGPIPE on the writer or leaking a copy goroutine.
// The process is started under context.Background, not ctx, so a backgrounded
// process outlives the agent turn; cancellation is handled explicitly below.
func (t *shellTool) run(ctx context.Context, command string, explicitBackground bool, grace, hardTimeout time.Duration, sink ToolOutputSink, stdin *PTYStdin) (map[string]any, error) {
	host := t.ws.Host()
	baseEnv, err := host.Env(ctx)
	if err != nil {
		return nil, fmt.Errorf("shell: resolve host env: %w", err)
	}
	env := append(slices.Clone(baseEnv), NestedAgentEnvVar+"=1")

	logFile, err := os.CreateTemp("", shellLogPattern)
	if err != nil {
		return nil, fmt.Errorf("shell: create log file: %w", err)
	}
	logPath := logFile.Name()

	jobsDir := t.spillDir
	if jobsDir == "" {
		if info, infoErr := host.Info(ctx); infoErr == nil && info.TempDir != "" {
			jobsDir = info.TempDir
		} else {
			jobsDir = os.TempDir()
		}
	}
	_ = host.MkdirAll(jobsDir, 0o700)
	jobsPath := filepath.Join(jobsDir, newJobsFileName())
	if err := host.WriteFile(jobsPath, nil, 0o600); err != nil {
		_ = logFile.Close()
		_ = os.Remove(logPath)
		return nil, fmt.Errorf("shell: create jobs file: %w", err)
	}
	var backgrounded atomic.Bool
	defer func() {
		if !backgrounded.Load() {
			_ = host.Remove(jobsPath)
		}
	}()

	var inv shellInvocation
	if hostTargetOS(host) == targetOSWindows {
		if inv, err = windowsShellInvocation(resolvePowerShell(host, env), command); err != nil {
			_ = logFile.Close()
			_ = os.Remove(logPath)
			return nil, err
		}
	} else {
		inv = posixShellInvocation(command, jobsPath)
	}

	ptyProc, err := host.StartPTY(ctx, ProcessSpec{
		Path: inv.Path,
		Args: inv.Args,
		Dir:  t.ws.Root(),
		Env:  env,
		Rows: defaultPTYRows,
		Cols: defaultPTYCols,
	})
	if err != nil {
		_ = logFile.Close()
		_ = os.Remove(logPath)
		return nil, fmt.Errorf("shell pty failed: %w", err)
	}

	stdin.attachWriter(ptyProc)
	defer stdin.detach()

	pid := ptyProc.PID()
	term := vt.NewEmulator(80, 24)
	term.SetScrollbackSize(100)
	var termMu sync.Mutex
	renderTerm := func() string {
		termMu.Lock()
		defer termMu.Unlock()
		return renderEmulator(term)
	}
	var isDone atomic.Bool

	ioDone := make(chan struct{})
	var logWriteErr atomic.Value
	// Copy output from PTY to the capped log and emulator. The loop keeps
	// draining after a write error so a full PTY buffer cannot freeze the
	// child; it stops on a spinning zero-byte read, on Read error (including
	// the master being closed after Wait), or after maxZeroReads.
	go func() {
		defer close(ioDone)
		defer func() { _ = logFile.Close() }()
		buf := make([]byte, ptyReadBufSize)
		writer := t.newLogWriter(logFile)
		var zeroReads int
		var writeFailed bool
		for {
			n, err := ptyProc.Read(buf)
			if n == 0 && err == nil {
				zeroReads++
				if zeroReads >= maxZeroReads {
					slog.Warn("shell: PTY read spun on zero-byte reads; stopping drain", "path", logPath)
					break
				}
				continue
			}
			zeroReads = 0
			if n > 0 {
				if !writeFailed {
					if _, werr := writer.Write(buf[:n]); werr != nil {
						slog.Warn("shell: log write failed; discarding further output", "path", logPath, "err", werr)
						writeFailed = true
						logWriteErr.Store(werr)
					}
				}
				if !isDone.Load() {
					termMu.Lock()
					_, _ = term.Write(buf[:n])
					termMu.Unlock()
				}
			}
			if err != nil {
				break
			}
		}
	}()

	var shellExited atomic.Bool
	waitErr := make(chan error, 1)
	go func() {
		err := ptyProc.Wait()
		shellExited.Store(true)
		// Give the PTY read loop a brief moment to flush OS buffers before
		// we close the master and potentially drop unread data. When no orphan
		// process holds the slave FD open, the read loop reaches EOF and closes
		// ioDone immediately, avoiding a fixed 50ms sleep per command.
		drainTimer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ioDone:
			drainTimer.Stop()
		case <-drainTimer.C:
		}
		_ = ptyProc.Close() // Close PTY after wait to unblock Read
		waitErr <- err
		if backgrounded.Load() {
			t.captureJobs(jobsPath, command, logPath)
			_ = host.Remove(jobsPath)
		}
	}()

	var tailCancel context.CancelFunc
	if sink != nil {
		var tailCtx context.Context
		tailCtx, tailCancel = context.WithCancel(ctx)
		go func() {
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-tailCtx.Done():
					return
				case <-ticker.C:
					sink(renderTerm())
				}
			}
		}()
	}

	onComplete := func(exitErr error) (map[string]any, error) {
		waitDrain(ioDone, logPath)
		isDone.Store(true)
		if tailCancel != nil {
			tailCancel()
		}
		if sink != nil {
			sink(renderTerm())
		}
		t.captureJobs(jobsPath, command, logPath)
		return t.completedResult(logPath, exitErr, storedErr(&logWriteErr))
	}

	onCancel := func() (map[string]any, error) {
		isDone.Store(true)
		if tailCancel != nil {
			tailCancel()
		}
		_ = ptyProc.KillGroup()
		_ = ptyProc.Close()
		waitDrain(ioDone, logPath)
		_ = os.Remove(logPath)
		return nil, ctx.Err()
	}

	if grace <= 0 {
		if hardTimeout <= 0 {
			select {
			case err = <-waitErr:
				return onComplete(err)
			case <-ctx.Done():
				return onCancel()
			}
		}
		timer := time.NewTimer(hardTimeout)
		defer timer.Stop()
		select {
		case err = <-waitErr:
			return onComplete(err)
		case <-ctx.Done():
			return onCancel()
		case <-timer.C:
			select {
			case err = <-waitErr:
				return onComplete(err)
			default:
			}
			// Snapshot shellExited BEFORE killing the process group; KillGroup
			// forces ptyProc.Wait() to return and would otherwise always flip
			// shellExited to true.
			exitedBeforeKill := shellExited.Load()
			if exitedBeforeKill {
				graceWait := time.NewTimer(100 * time.Millisecond)
				select {
				case err = <-waitErr:
					graceWait.Stop()
					return onComplete(err)
				case <-graceWait.C:
				}
			}
			isDone.Store(true)
			if tailCancel != nil {
				tailCancel()
			}
			_ = ptyProc.KillGroup()
			_ = ptyProc.Close()
			waitDrain(ioDone, logPath)
			snapshot := readLogSnapshot(logPath)
			_ = os.Remove(logPath)
			secs := max(int(hardTimeout/time.Second), 1)
			msg := fmt.Sprintf("command timed out after %ds", secs)
			if exitedBeforeKill {
				msg = fmt.Sprintf("command timed out after %ds (shell exited, but a background child process kept stdout/stderr open)", secs)
			}
			output, _ := applyLogWriteStatus(snapshot, storedErr(&logWriteErr))
			spill := maybeSpillOutputWithHost(t.ws.Host(), output, t.spillDir)
			if strings.TrimSpace(spill.output) != "" {
				msg += "\nPartial output before timeout:\n" + spill.output
			}
			return nil, &ToolError{Code: ErrCodeExecutionTimeout, Message: msg}
		}
	}

	timer := time.NewTimer(grace)
	defer timer.Stop()

	for {
		select {
		case err = <-waitErr:
			return onComplete(err)
		case <-ctx.Done():
			return onCancel()
		case <-timer.C:
			// Prefer a concurrent exit over backgrounding when both are ready.
			select {
			case err = <-waitErr:
				return onComplete(err)
			default:
				if stdin != nil && stdin.Focused() {
					timer.Reset(grace)
					continue
				}
				backgrounded.Store(true)
				isDone.Store(true)
				if tailCancel != nil {
					tailCancel()
				}
				if t.bgMgr != nil {
					t.bgMgr.Register(pid, pid, command, logPath)
				}
				return backgroundedResult(pid, logPath, explicitBackground, grace, storedErr(&logWriteErr)), nil
			}
		}
	}
}

// waitDrain waits for the PTY drain goroutine to publish its remaining output,
// giving up after drainStopTimeout. The drain normally ends the moment the PTY
// master is closed, but a read already blocked on a master that the runtime
// poller never registered does not return on Close; waiting for it without a
// deadline strands the agent turn, which cannot be recovered from the UI. The
// abandoned goroutine ends on its own whenever that read finally returns.
func waitDrain(ioDone <-chan struct{}, logPath string) {
	waitDrainFor(ioDone, logPath, drainStopTimeout)
}

// waitDrainFor is waitDrain with an injectable deadline so tests need not sleep
// for the production timeout.
func waitDrainFor(ioDone <-chan struct{}, logPath string, timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ioDone:
	case <-timer.C:
		slog.Warn("shell: PTY drain did not finish; abandoning it", "path", logPath)
	}
}

func (t *shellTool) captureJobs(jobsPath, command, logPath string) {
	if t.bgMgr == nil {
		return
	}
	data, err := t.ws.Host().ReadFile(jobsPath)
	if err != nil {
		return
	}
	seen := make(map[int]struct{})
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var pid int
		if _, err := fmt.Sscanf(line, "%d", &pid); err == nil && pid > 0 {
			if _, dup := seen[pid]; dup {
				continue
			}
			seen[pid] = struct{}{}
			t.bgMgr.Register(pid, 0, command+" (& child)", logPath)
		}
	}
}

// completedResult builds the tool result for a command that ran to completion,
// reading its captured output from the log file and mapping any non-zero exit.
// writeErr is the first PTY-log Write failure (nil if the drain wrote cleanly).
func (t *shellTool) completedResult(logPath string, waitErr, writeErr error) (map[string]any, error) {
	snapshot := readLogSnapshot(logPath)
	_ = os.Remove(logPath)
	output, errKey := applyLogWriteStatus(snapshot, writeErr)
	spill := maybeSpillOutputWithHost(t.ws.Host(), output, t.spillDir)
	result := map[string]any{
		"output":     spill.output,
		"background": false,
	}
	applySpillMeta(result, spill)
	if errKey != "" {
		result["error"] = errKey
	}
	if waitErr != nil {
		if code, ok := ExitStatus(waitErr); ok {
			result["exit_code"] = code
		} else {
			return nil, fmt.Errorf("shell execution failed: %w", waitErr)
		}
	}
	return result, nil
}

// backgroundedResult builds the tool result for a still-running process,
// distinguishing an explicitly-requested background start from a foreground
// command that was auto-backgrounded because it exceeded the threshold.
func backgroundedResult(pid int, logPath string, explicit bool, after time.Duration, writeErr error) map[string]any {
	var msg string
	if explicit {
		msg = fmt.Sprintf("Started in background (pid %d). Output is being written to %s.", pid, logPath)
	} else {
		msg = fmt.Sprintf(
			"Command still running after %s and was moved to the background (pid %d) so the turn is not blocked. "+
				"It is still running; read %s to check its output or progress.",
			after, pid, logPath,
		)
	}
	startup := readLogSnapshot(logPath)
	if startup != "" {
		// The live log_file already holds the full stream; cap only what we
		// echo back so a huge startup banner does not bloat the next turn.
		head, tail, omitted := splitHeadTail(startup, maxModelOutputBytes)
		if omitted == 0 {
			msg += "\nOutput so far:\n" + startup
		} else {
			marker := backgroundOmittedMarker(omitted, countOutputLines(startup), logPath)
			msg += "\nOutput so far:\n" + assemble(head, tail, marker)
		}
	}
	if writeErr != nil {
		msg += "\n" + logWriteErrorMessage(writeErr)
	}
	result := map[string]any{
		"output":     msg,
		"background": true,
		"pid":        pid,
		"log_file":   logPath,
	}
	if writeErr != nil && startup == "" {
		result["error"] = logWriteErrorMessage(writeErr)
	}
	return result
}

// readLogSnapshot reads the current contents of a command's log file, returning
// trimmed text. Errors yield an empty string (best-effort snapshot).
func readLogSnapshot(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(ansi.Strip(string(data)))
}

func storedErr(v *atomic.Value) error {
	if v == nil {
		return nil
	}
	e, _ := v.Load().(error)
	return e
}
