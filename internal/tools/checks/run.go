package checks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const maxCheckOutputBytes = 6000

// CommandRunner executes a single check subprocess writing combined output to
// out and returning (exitCode, error). When nil in RunWith, the local os/exec
// runner is used.
type CommandRunner func(ctx context.Context, dir string, env []string, command string, argv []string, out io.Writer) (exitCode int, err error)

// Argv builds the final argument vector, narrowing file-scoped checks to
// the caller's paths by replacing the trailing default target.
func Argv(check Check, paths []string) []string {
	if !check.FileScoped || len(paths) == 0 || len(check.Args) == 0 {
		return check.Args
	}
	argv := make([]string, 0, len(check.Args)-1+len(paths))
	argv = append(argv, check.Args[:len(check.Args)-1]...)
	argv = append(argv, paths...)
	return argv
}

// ScopePaths narrows caller paths to those check can read, so a file-scoped
// tool never receives a file type it would misparse (mypy treats every
// argument as Python, so pyproject.toml becomes a syntax error). Directories
// always pass: the tool walks them with its own file discovery. isDir reports
// whether a path is a directory; it is injected so this stays free of I/O.
// Checks that are not file-scoped, or that accept every file, get paths back
// unchanged. An empty result means none of the paths apply to this check.
func ScopePaths(check Check, paths []string, isDir func(string) bool) []string {
	if !check.FileScoped || len(check.Extensions) == 0 {
		return paths
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		ext := strings.ToLower(filepath.Ext(p))
		if slices.Contains(check.Extensions, ext) || (isDir != nil && isDir(p)) {
			out = append(out, p)
		}
	}
	return out
}

// Run executes a check in the local environment and returns its success status,
// exit code, and truncated output.
func Run(ctx context.Context, dir string, check Check, argv []string) (ok bool, exitCode int, output string) {
	return RunWith(ctx, dir, nil, nil, check, argv)
}

// RunWithEnv executes a check using env (falling back to os.Environ() when nil).
func RunWithEnv(ctx context.Context, dir string, env []string, check Check, argv []string) (ok bool, exitCode int, output string) {
	return RunWith(ctx, dir, env, nil, check, argv)
}

// RunWith executes a check using the provided env and CommandRunner (or local
// os/exec when runner is nil).
func RunWith(ctx context.Context, dir string, env []string, runner CommandRunner, check Check, argv []string) (ok bool, exitCode int, output string) {
	if runner == nil {
		runner = defaultCommandRunner
	}
	var buf bytes.Buffer
	exitCode, runErr := runner(ctx, dir, env, check.Command, argv, &buf)
	out := strings.TrimSpace(buf.String())

	ok = true
	if runErr != nil {
		ok = false
		if exitCode == -1 {
			if out != "" {
				out += "\n"
			}
			out += runErr.Error()
		}
	}
	// Some checks (e.g. `gofmt -l`) exit 0 but list offending files; treat any
	// output as a failure for those.
	if ok && check.FailOnOutput && out != "" {
		ok = false
	}

	if out == "" {
		out = "(empty)"
	}
	return ok, exitCode, Truncate(out)
}

func defaultCommandRunner(ctx context.Context, dir string, env []string, command string, argv []string, out io.Writer) (int, error) {
	resolved := resolveCommandInEnv(command, env)
	cmd := exec.CommandContext(ctx, resolved, argv...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = slices.Clone(env)
	} else {
		cmd.Env = os.Environ()
	}
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	if coder, ok := errors.AsType[exitCoder](err); ok {
		return coder.ExitCode(), err
	}
	return -1, err
}

type exitCoder interface {
	error
	ExitCode() int
}

// resolveCommandInEnv resolves a bare command name against env's PATH before
// exec.CommandContext runs, because os/exec resolves bare names against
// os.Getenv("PATH") rather than cmd.Env.
func resolveCommandInEnv(command string, env []string) string {
	if env == nil || command == "" || strings.ContainsRune(command, filepath.Separator) {
		return command
	}
	var pathEnv string
	for _, entry := range env {
		if after, ok := strings.CutPrefix(entry, "PATH="); ok {
			pathEnv = after
		}
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, command)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return command
}

// Truncate caps the length of a check's output.
func Truncate(s string) string {
	if len(s) <= maxCheckOutputBytes {
		return s
	}
	return s[:maxCheckOutputBytes] + "\n... (output truncated)"
}
