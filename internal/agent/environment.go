package agent

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/prompt"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

const (
	// envGitTimeout bounds every git call made for the environment snapshot.
	// It runs on the prompt-build path at session start, so a slow or wedged
	// repository must cost at most this much startup latency.
	envGitTimeout = 2 * time.Second
	// envStatusMaxBytes caps the git status carried in the system prompt. A
	// large dirty tree would otherwise put thousands of tokens into every
	// request of the session.
	envStatusMaxBytes = 500
	// envRecentCommits is how many one-line commit subjects the snapshot keeps.
	envRecentCommits   = 5
	envStatusTruncated = "... (truncated; run `git status` for the full list)"
	envDateLayout      = "2006-01-02"
)

// captureEnvironment snapshots what the model would otherwise rediscover with
// its first tool calls: date, working directory, shell, and git state. It is
// called once per session and the result is reused verbatim, because the
// system prompt is the provider's cache prefix. Git failures leave the git
// fields empty; the snapshot never fails.
func captureEnvironment(ctx context.Context, workDir string) prompt.Environment {
	return captureEnvironmentWithHost(ctx, workDir, tools.LocalHost{})
}

func captureEnvironmentWithHost(ctx context.Context, workDir string, host tools.Host) prompt.Environment {
	if host == nil {
		host = tools.LocalHost{}
	}
	env := prompt.Environment{
		Date:    time.Now().Format(envDateLayout),
		WorkDir: workDir,
	}
	baseEnv, _ := host.Env(ctx)
	if shell, ok := lookupEnvSlice(baseEnv, "SHELL"); ok && strings.TrimSpace(shell) != "" {
		env.Shell = filepath.Base(strings.TrimSpace(shell))
	}
	if !isDefaultLocalHost(host) {
		if info, err := host.Info(ctx); err == nil {
			if env.Shell == "" && strings.TrimSpace(info.Shell) != "" {
				env.Shell = filepath.Base(strings.TrimSpace(info.Shell))
			}
			if info.IsRemote {
				label := strings.TrimSpace(info.HostID)
				if label == "" {
					label = strings.TrimSpace(info.Hostname)
				}
				if label == "" {
					label = "remote"
				}
				if info.OS != "" && info.Arch != "" {
					env.Host = fmt.Sprintf("%s (%s/%s)", label, info.OS, info.Arch)
				} else {
					env.Host = label
				}
			}
		}
	}
	if workDir == "" || !isGitRepoWithHost(workDir, host) {
		return env
	}

	ctx, cancel := context.WithTimeout(ctx, envGitTimeout)
	defer cancel()

	status, err := runEnvGit(ctx, host, baseEnv, workDir, "status", "--short", "--branch")
	if err != nil {
		slog.Debug("environment snapshot: git status failed", "dir", workDir, "err", err)
		return env
	}
	env.Branch, env.Status = splitBranchStatus(status)

	commits, err := runEnvGit(ctx, host, baseEnv, workDir, "log", "--oneline", fmt.Sprintf("-%d", envRecentCommits))
	if err != nil {
		// A repository with no commits yet fails here; branch and status still help.
		slog.Debug("environment snapshot: git log failed", "dir", workDir, "err", err)
		return env
	}
	env.RecentCommits = strings.TrimRight(commits, "\n")
	return env
}

// runEnvGit runs one read-only git command in dir via host and returns stdout.
func runEnvGit(ctx context.Context, host tools.Host, baseEnv []string, dir string, args ...string) (string, error) {
	gitPath, err := host.LookPath(baseEnv, "git")
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	full := append([]string{"-C", dir, "--no-optional-locks"}, args...)
	env := append(slices.Clone(baseEnv), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	proc, err := host.Command(ctx, tools.ProcessSpec{
		Path:   gitPath,
		Args:   full,
		Dir:    dir,
		Env:    env,
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err == nil {
		err = proc.Wait()
	}
	if err != nil {
		if stderr.Len() > 0 {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.String(), nil
}

func lookupEnvSlice(env []string, key string) (string, bool) {
	prefix := key + "="
	found := false
	val := ""
	for _, entry := range env {
		if after, ok := strings.CutPrefix(entry, prefix); ok {
			val = after
			found = true
		}
	}
	return val, found
}

// splitBranchStatus parses `git status --short --branch`: the "## " header
// line names the branch (tracking info after "..." is dropped) and the rest is
// the short status, capped at envStatusMaxBytes.
func splitBranchStatus(out string) (branch, status string) {
	out = strings.TrimRight(out, "\n")
	header, rest, _ := strings.Cut(out, "\n")
	if name, ok := strings.CutPrefix(header, "## "); ok {
		name, _, _ = strings.Cut(name, "...")
		name = strings.TrimPrefix(name, "No commits yet on ")
		branch = strings.TrimSpace(name)
	} else {
		rest = out
	}
	return branch, capStatus(rest)
}

// capStatus truncates status at the last whole line within envStatusMaxBytes.
func capStatus(status string) string {
	if len(status) <= envStatusMaxBytes {
		return status
	}
	cut := status[:envStatusMaxBytes]
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	}
	return cut + "\n" + envStatusTruncated
}
