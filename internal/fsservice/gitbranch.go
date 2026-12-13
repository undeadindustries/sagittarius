package fsservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	gitBranchesTimeout       = 10 * time.Second
	gitCheckoutProbeTimeout  = 10 * time.Second
	gitCheckoutWriteTimeout  = 2 * time.Minute
	gitGracefulCancelWait    = 3 * time.Second
	maxGitBranchNameLen      = 255
	maxGitCheckoutStderrSize = 64 * 1024
	maxGitCommitSubjectRunes = 140
)

// gitForEachRefFormat uses ASCII unit separator (0x1f) between fields and
// record separator (0x1e) between refs so commit subjects cannot break parsing.
const gitForEachRefFormat = "%(refname)%x1f%(HEAD)%x1f%(upstream:short)%x1f%(upstream:track,nobracket)%x1f%(objectname:short)%x1f%(committerdate:unix)%x1f%(contents:subject)%x1e"

// gitInProgressMarker pairs a .git state sentinel with its user-facing op name.
type gitInProgressMarker struct {
	file string
	op   string
}

var gitInProgressMarkers = []gitInProgressMarker{
	{file: "MERGE_HEAD", op: "merge"},
	{file: "REBASE_HEAD", op: "rebase"},
	{file: "rebase-merge", op: "rebase"},
	{file: "rebase-apply", op: "rebase"},
	{file: "CHERRY_PICK_HEAD", op: "cherry-pick"},
	{file: "REVERT_HEAD", op: "revert"},
	{file: "BISECT_LOG", op: "bisect"},
}

// gitOpRunner runs one git command and captures bounded stdout and stderr.
type gitOpRunner func(ctx context.Context, limit int, args ...string) (stdout, stderr []byte, truncated bool, exitCode int, err error)

// pathExistsFunc reports whether an absolute host path exists.
type pathExistsFunc func(absPath string) (exists bool, allowed bool)

// ValidateGitBranchName enforces strict git check-ref-format --branch rules and
// rejects leading dashes so branch names can never inject flags into git switch.
func ValidateGitBranchName(name string) error {
	if name == "" {
		return fmt.Errorf("branch name is required")
	}
	if len(name) > maxGitBranchNameLen {
		return fmt.Errorf("branch name exceeds %d bytes", maxGitBranchNameLen)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("branch name cannot start with '-'")
	}
	if name == "@" || name == "HEAD" {
		return fmt.Errorf("branch name %q is reserved", name)
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return fmt.Errorf("branch name cannot start or end with '/' or contain '//'")
	}
	if strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return fmt.Errorf("branch name contains forbidden sequence")
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		if b <= 0x20 || b == 0x7f {
			return fmt.Errorf("branch name cannot contain whitespace or control characters")
		}
		switch b {
		case '~', '^', ':', '?', '*', '[', '\\':
			return fmt.Errorf("branch name contains forbidden character %q", b)
		}
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, ".lock") {
			return fmt.Errorf("branch name contains invalid path component %q", seg)
		}
	}
	return nil
}

// ValidateGitRemoteRef validates a remote-tracking ref such as "origin/main" or
// "origin/feat/work".
func ValidateGitRemoteRef(ref string) error {
	if err := ValidateGitBranchName(ref); err != nil {
		return fmt.Errorf("invalid remote branch %q: %w", ref, err)
	}
	remote, branch, ok := strings.Cut(ref, "/")
	if !ok || remote == "" || branch == "" || branch == "HEAD" {
		return fmt.Errorf("remote branch %q must have the form <remote>/<branch>", ref)
	}
	return nil
}

// ParseAheadBehind extracts ahead/behind commit counts from git's
// %(upstream:track,nobracket) output (for example "ahead 2, behind 1").
func ParseAheadBehind(track string) (ahead, behind int) {
	trimmed := strings.TrimSpace(track)
	if trimmed == "" {
		return 0, 0
	}
	for _, part := range strings.Split(trimmed, ",") {
		fields := strings.Fields(strings.TrimSpace(part))
		if len(fields) != 2 {
			continue
		}
		n, err := strconv.Atoi(fields[1])
		if err != nil || n < 0 {
			continue
		}
		switch fields[0] {
		case "ahead":
			ahead = n
		case "behind":
			behind = n
		}
	}
	return ahead, behind
}

// ParseGitForEachRefOutput parses output produced with gitForEachRefFormat into
// sorted local and remote-tracking branches (current first, then local newest
// first, then remote newest first).
func ParseGitForEachRefOutput(raw []byte) []protocol.FSGitBranch {
	records := bytes.Split(raw, []byte{0x1e})
	branches := make([]protocol.FSGitBranch, 0, len(records))
	for _, rec := range records {
		rec = bytes.TrimLeft(rec, "\r\n")
		if len(rec) == 0 {
			continue
		}
		fields := bytes.Split(rec, []byte{0x1f})
		if len(fields) < 7 {
			continue
		}
		refName := string(fields[0])
		headMark := strings.TrimSpace(string(fields[1]))
		upstream := strings.TrimSpace(string(fields[2]))
		track := strings.TrimSpace(string(fields[3]))
		commitSHA := strings.TrimSpace(string(fields[4]))
		commitUnix, _ := strconv.ParseInt(strings.TrimSpace(string(fields[5])), 10, 64)
		subject := truncateRunes(strings.TrimSpace(string(fields[6])), maxGitCommitSubjectRunes)

		var name, remote string
		switch {
		case strings.HasPrefix(refName, "refs/heads/"):
			name = strings.TrimPrefix(refName, "refs/heads/")
		case strings.HasPrefix(refName, "refs/remotes/"):
			rest := strings.TrimPrefix(refName, "refs/remotes/")
			rem, shortName, ok := strings.Cut(rest, "/")
			if !ok || rem == "" || shortName == "" || shortName == "HEAD" {
				continue
			}
			name = rest
			remote = rem
		default:
			continue
		}
		if name == "" {
			continue
		}
		ahead, behind := ParseAheadBehind(track)
		branches = append(branches, protocol.FSGitBranch{
			Name:           name,
			Remote:         remote,
			Current:        remote == "" && headMark == "*",
			Upstream:       upstream,
			Ahead:          ahead,
			Behind:         behind,
			CommitSHA:      commitSHA,
			CommitSubject:  subject,
			LastCommitUnix: commitUnix,
		})
	}
	sortGitBranches(branches)
	return branches
}

func sortGitBranches(branches []protocol.FSGitBranch) {
	sort.SliceStable(branches, func(i, j int) bool {
		a, b := branches[i], branches[j]
		if a.Current != b.Current {
			return a.Current
		}
		aRemote := a.Remote != ""
		bRemote := b.Remote != ""
		if aRemote != bRemote {
			return !aRemote
		}
		if a.LastCommitUnix != b.LastCommitUnix {
			return a.LastCommitUnix > b.LastCommitUnix
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}

// withGitNonInteractive strips GIT_OPTIONAL_LOCKS so mutating git operations
// acquire normal repository locks while disabling interactive credential or
// terminal prompts.
func withGitNonInteractive(base []string) []string {
	env := base
	if len(env) == 0 {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_OPTIONAL_LOCKS=") || strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GIT_TERMINAL_PROMPT=0")
}

func joinLocalPath(dir, base string) string {
	return filepath.Join(dir, base)
}

// GitBranches lists the workspace repository's current checkout state and local
// and remote-tracking branches on the local filesystem.
func (b *LocalBackend) GitBranches(ctx context.Context) (*protocol.FSGitBranchesResult, error) {
	run := b.newLocalGitRunner(b.gitEnv)
	exists := func(absPath string) (bool, bool) {
		_, err := os.Stat(absPath)
		return err == nil, true
	}
	return runGitBranches(ctx, run, exists, joinLocalPath)
}

// GitCheckout switches or creates a Git branch on the local workspace without
// using --force.
func (b *LocalBackend) GitCheckout(ctx context.Context, in protocol.FSGitCheckoutParams) (*protocol.FSGitCheckoutResult, error) {
	readRun := b.newLocalGitRunner(b.gitEnv)
	writeRun := b.newLocalGitRunner(withGitNonInteractive(b.gitEnv))
	exists := func(absPath string) (bool, bool) {
		_, err := os.Stat(absPath)
		return err == nil, true
	}
	return runGitCheckout(ctx, readRun, writeRun, exists, joinLocalPath, in)
}

// GitBranches lists the workspace repository's current checkout state and local
// and remote-tracking branches over tools.Host.
func (b *HostBackend) GitBranches(ctx context.Context) (*protocol.FSGitBranchesResult, error) {
	if err := b.acquireOp(); err != nil {
		return nil, err
	}
	defer b.releaseOp()

	hostEnv, _ := b.host.Env(ctx)
	run := b.newHostGitRunner(withGitNoLocks(hostEnv))
	join := func(dir, base string) string { return joinHostPath(b.windows, dir, base) }
	return runGitBranches(ctx, run, b.hostPathExists, join)
}

// GitCheckout switches or creates a Git branch on the remote workspace over
// tools.Host without using --force.
func (b *HostBackend) GitCheckout(ctx context.Context, in protocol.FSGitCheckoutParams) (*protocol.FSGitCheckoutResult, error) {
	if err := b.acquireOp(); err != nil {
		return nil, err
	}
	defer b.releaseOp()

	hostEnv, _ := b.host.Env(ctx)
	readRun := b.newHostGitRunner(withGitNoLocks(hostEnv))
	writeRun := b.newHostGitRunner(withGitNonInteractive(hostEnv))
	join := func(dir, base string) string { return joinHostPath(b.windows, dir, base) }
	return runGitCheckout(ctx, readRun, writeRun, b.hostPathExists, join, in)
}

func (b *LocalBackend) newLocalGitRunner(env []string) gitOpRunner {
	return func(cmdCtx context.Context, limit int, args ...string) ([]byte, []byte, bool, int, error) {
		out := &cappedBuffer{limit: limit}
		errBuf := &cappedBuffer{limit: maxGitCheckoutStderrSize}
		cmd := exec.CommandContext(cmdCtx, "git", args...)
		cmd.Dir = b.absRoot
		cmd.Env = env
		cmd.Stdout = out
		cmd.Stderr = errBuf
		// Send SIGINT first so mutating git operations (e.g. git switch) can
		// remove .git/index.lock before falling back to SIGKILL after WaitDelay.
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				return cmd.Process.Kill()
			}
			return nil
		}
		cmd.WaitDelay = gitGracefulCancelWait
		err := cmd.Run()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return out.buf.Bytes(), errBuf.buf.Bytes(), out.truncated, exitErr.ExitCode(), nil
			}
			return out.buf.Bytes(), errBuf.buf.Bytes(), out.truncated, -1, err
		}
		return out.buf.Bytes(), errBuf.buf.Bytes(), out.truncated, 0, nil
	}
}

func (b *HostBackend) newHostGitRunner(env []string) gitOpRunner {
	return func(cmdCtx context.Context, limit int, args ...string) ([]byte, []byte, bool, int, error) {
		out := &cappedBuffer{limit: limit}
		errBuf := &cappedBuffer{limit: maxGitCheckoutStderrSize}
		proc, err := b.host.Command(cmdCtx, tools.ProcessSpec{
			Path:   "git",
			Args:   args,
			Dir:    b.ws.Root(),
			Env:    env,
			Stdout: out,
			Stderr: errBuf,
		})
		if err != nil {
			return nil, nil, false, -1, err
		}
		wErr := proc.Wait()
		if wErr != nil && proc.ExitCode() == 0 {
			return out.buf.Bytes(), errBuf.buf.Bytes(), out.truncated, -1, wErr
		}
		return out.buf.Bytes(), errBuf.buf.Bytes(), out.truncated, proc.ExitCode(), nil
	}
}

func (b *HostBackend) hostPathExists(absPath string) (exists bool, allowed bool) {
	if _, err := b.toHostRel(absPath); err != nil {
		return false, false
	}
	_, err := b.host.Stat(absPath)
	if err == nil {
		return true, true
	}
	return false, true
}

func probeGitWorktree(ctx context.Context, run gitOpRunner) (isRepo bool, gitDir string, err error) {
	out, _, _, code, runErr := run(ctx, 4096, "-c", "core.fsmonitor=false", "rev-parse", "--is-inside-work-tree", "--absolute-git-dir")
	if ctx.Err() != nil {
		return false, "", ctx.Err()
	}
	if runErr != nil || code != 0 {
		return false, "", nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "true" {
		return false, "", nil
	}
	return true, strings.TrimSpace(lines[1]), nil
}

func detectInProgressGitOp(ctx context.Context, gitDir string, run gitOpRunner, exists pathExistsFunc, join func(string, string) string) string {
	if gitDir != "" && exists != nil {
		if join == nil {
			join = joinLocalPath
		}
		checkedAny := false
		for _, m := range gitInProgressMarkers {
			ok, allowed := exists(join(gitDir, m.file))
			if allowed {
				checkedAny = true
				if ok {
					return m.op
				}
			}
		}
		if checkedAny {
			return ""
		}
	}
	// Fallback when .git sits outside the confined workspace root (for example
	// a monorepo subdirectory or external worktree on a remote ToolHost).
	for _, ref := range []gitInProgressMarker{
		{file: "MERGE_HEAD", op: "merge"},
		{file: "REBASE_HEAD", op: "rebase"},
		{file: "CHERRY_PICK_HEAD", op: "cherry-pick"},
		{file: "REVERT_HEAD", op: "revert"},
	} {
		_, _, _, code, err := run(ctx, 128, "-c", "core.fsmonitor=false", "rev-parse", "--verify", "--quiet", ref.file)
		if err == nil && code == 0 {
			return ref.op
		}
	}
	return ""
}

func queryGitHead(ctx context.Context, run gitOpRunner) (branch string, headSHA string, detached bool) {
	symOut, _, _, symCode, symErr := run(ctx, 512, "-c", "core.fsmonitor=false", "symbolic-ref", "--quiet", "--short", "HEAD")
	if symErr == nil && symCode == 0 {
		branch = strings.TrimSpace(string(symOut))
	}
	shaOut, _, _, shaCode, shaErr := run(ctx, 128, "-c", "core.fsmonitor=false", "rev-parse", "--short", "--verify", "--quiet", "HEAD")
	if shaErr == nil && shaCode == 0 {
		headSHA = strings.TrimSpace(string(shaOut))
	}
	detached = branch == "" && headSHA != ""
	return branch, headSHA, detached
}

func runGitBranches(ctx context.Context, run gitOpRunner, exists pathExistsFunc, join func(string, string) string) (*protocol.FSGitBranchesResult, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, gitBranchesTimeout)
	defer cancel()

	isRepo, gitDir, err := probeGitWorktree(cmdCtx, run)
	if err != nil {
		return nil, mapFSError("gitBranches", "", err)
	}
	if !isRepo {
		return &protocol.FSGitBranchesResult{IsRepo: false}, nil
	}

	current, headSHA, detached := queryGitHead(cmdCtx, run)
	inProgressOp := detectInProgressGitOp(cmdCtx, gitDir, run, exists, join)

	// Fetch branch refs before scanning working-tree status so a slow status
	// check cannot starve ref enumeration.
	refOut, _, _, refCode, refErr := run(
		cmdCtx,
		protocol.MaxFSGitBranchesBytes,
		"-c", "core.fsmonitor=false",
		"for-each-ref",
		"--sort=-committerdate",
		"--format="+gitForEachRefFormat,
		"refs/heads",
		"refs/remotes",
	)
	if cmdCtx.Err() != nil {
		return nil, mapGitTimeoutError("gitBranches", ctx, cmdCtx)
	}
	if refErr != nil {
		return nil, rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("list git branches failed: %v", refErr))
	}
	if refCode != 0 {
		return nil, rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("list git branches exited with status %d", refCode))
	}
	branches := ParseGitForEachRefOutput(refOut)

	// Use -uno to check tracked/staged modifications without scanning huge
	// untracked directory trees that can exhaust the branch-list budget.
	statusOut, _, _, statusCode, statusErr := run(cmdCtx, 64*1024, "-c", "core.fsmonitor=false", "status", "--porcelain=v1", "-uno")
	if cmdCtx.Err() != nil {
		return nil, mapGitTimeoutError("gitBranches", ctx, cmdCtx)
	}
	dirty := statusErr == nil && statusCode == 0 && len(bytes.TrimSpace(statusOut)) > 0
	// On an unborn repository (git init with zero commits), symbolic-ref reports
	// the initial branch name while for-each-ref returns empty. Surface it so
	// callers see the active branch consistently.
	if current != "" {
		found := false
		for i := range branches {
			if branches[i].Remote == "" && branches[i].Name == current {
				branches[i].Current = true
				found = true
				break
			}
		}
		if !found {
			branches = append([]protocol.FSGitBranch{{Name: current, Current: true}}, branches...)
		}
	}

	return &protocol.FSGitBranchesResult{
		IsRepo:       true,
		Current:      current,
		Detached:     detached,
		HeadSHA:      headSHA,
		Dirty:        dirty,
		InProgressOp: inProgressOp,
		Branches:     branches,
	}, nil
}

func buildGitCheckoutArgs(in protocol.FSGitCheckoutParams) ([]string, error) {
	trackRemote := strings.TrimSpace(in.TrackRemote)
	branch := strings.TrimSpace(in.Branch)

	switch {
	case trackRemote != "":
		if in.Create {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, "cannot combine create and trackRemote")
		}
		if err := ValidateGitRemoteRef(trackRemote); err != nil {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, err.Error())
		}
		if branch != "" {
			if err := ValidateGitBranchName(branch); err != nil {
				return nil, rpcErr(jsonrpc.ErrInvalidParams, err.Error())
			}
			return []string{"-c", "core.fsmonitor=false", "switch", "-c", branch, "--track", "--", trackRemote}, nil
		}
		return []string{"-c", "core.fsmonitor=false", "switch", "--track", "--", trackRemote}, nil

	case in.Create:
		if err := ValidateGitBranchName(branch); err != nil {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, err.Error())
		}
		return []string{"-c", "core.fsmonitor=false", "switch", "-c", branch}, nil

	default:
		if err := ValidateGitBranchName(branch); err != nil {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, err.Error())
		}
		return []string{"-c", "core.fsmonitor=false", "switch", "--no-guess", "--", branch}, nil
	}
}

func runGitCheckout(
	ctx context.Context,
	readRun gitOpRunner,
	writeRun gitOpRunner,
	exists pathExistsFunc,
	join func(string, string) string,
	in protocol.FSGitCheckoutParams,
) (*protocol.FSGitCheckoutResult, error) {
	args, err := buildGitCheckoutArgs(in)
	if err != nil {
		return nil, err
	}

	probeCtx, probeCancel := context.WithTimeout(ctx, gitCheckoutProbeTimeout)
	defer probeCancel()

	isRepo, gitDir, err := probeGitWorktree(probeCtx, readRun)
	if err != nil {
		return nil, mapGitTimeoutError("gitCheckout", ctx, probeCtx)
	}
	if !isRepo {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "workspace is not a git repository")
	}

	if op := detectInProgressGitOp(probeCtx, gitDir, readRun, exists, join); op != "" {
		return nil, rpcErrWithKind(
			protocol.ErrCodeFSConflict,
			"git_in_progress",
			fmt.Sprintf("cannot switch branches while a git %s is in progress", op),
		)
	}

	prevBranch, _, _ := queryGitHead(probeCtx, readRun)
	if probeCtx.Err() != nil {
		return nil, mapGitTimeoutError("gitCheckout", ctx, probeCtx)
	}

	// Give the mutating git switch a generous budget so large checkouts, LFS
	// smudges, or post-checkout hooks are not SIGKILLed mid-flight.
	writeCtx, writeCancel := context.WithTimeout(ctx, gitCheckoutWriteTimeout)
	defer writeCancel()

	_, stderrBytes, _, code, runErr := writeRun(writeCtx, maxGitCheckoutStderrSize, args...)
	if writeCtx.Err() != nil {
		return nil, mapGitTimeoutError("gitCheckout", ctx, writeCtx)
	}
	if runErr != nil {
		return nil, rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("git switch failed: %v", runErr))
	}
	if code != 0 {
		return nil, classifyGitSwitchError(string(stderrBytes))
	}

	postCtx, postCancel := context.WithTimeout(ctx, gitCheckoutProbeTimeout)
	defer postCancel()
	newBranch, headSHA, detached := queryGitHead(postCtx, readRun)
	return &protocol.FSGitCheckoutResult{
		Branch:         newBranch,
		PreviousBranch: prevBranch,
		HeadSHA:        headSHA,
		Detached:       detached,
	}, nil
}

// mapGitTimeoutError converts a parent cancellation or internal command deadline
// into an actionable JSON-RPC error instead of a silent empty result or generic
// exit-code failure.
func mapGitTimeoutError(op string, parentCtx, cmdCtx context.Context) error {
	if parentCtx.Err() != nil {
		return mapFSError(op, "", parentCtx.Err())
	}
	if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
		return rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("%s timed out", op))
	}
	return mapFSError(op, "", cmdCtx.Err())
}

func classifyGitSwitchError(stderr string) error {
	msg := cleanGitStderr(stderr)
	if msg == "" {
		msg = "git switch failed"
	}
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "would be overwritten"),
		strings.Contains(lower, "local changes"),
		strings.Contains(lower, "untracked working tree files"),
		strings.Contains(lower, "already exists"),
		strings.Contains(lower, "index.lock"),
		strings.Contains(lower, "cannot lock ref"),
		strings.Contains(lower, "already checked out at"),
		strings.Contains(lower, "used by worktree"):
		return rpcErrWithKind(protocol.ErrCodeFSConflict, "git_checkout_conflict", msg)
	case strings.Contains(lower, "invalid reference"),
		strings.Contains(lower, "not a commit"),
		strings.Contains(lower, "unknown revision"),
		strings.Contains(lower, "not a valid branch name"):
		return rpcErr(jsonrpc.ErrInvalidParams, msg)
	default:
		return rpcErr(jsonrpc.ErrInternal, msg)
	}
}

// cleanGitStderr trims verbose git hint/advice lines while preserving the
// actionable error lines and affected file list (capped to keep UI banners crisp).
func cleanGitStderr(raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "hint:") {
			continue
		}
		trimmed = strings.TrimPrefix(trimmed, "fatal: ")
		trimmed = strings.TrimPrefix(trimmed, "error: ")
		kept = append(kept, trimmed)
		if len(kept) >= 6 {
			break
		}
	}
	return strings.Join(kept, "\n")
}
