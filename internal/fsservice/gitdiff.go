package fsservice

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/diff"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	gitDiffTimeout     = 15 * time.Second
	maxGitUntrackedNum = 500
)

type gitRunner func(ctx context.Context, limit int, args ...string) (data []byte, truncated bool, exitCode int, err error)

// GitDiff runs a hardened read-only git diff (plus untracked files when
// !staged) on the local workspace root.
func (b *LocalBackend) GitDiff(ctx context.Context, relPath string, staged bool) (*protocol.FSGitDiffResult, error) {
	run := func(cmdCtx context.Context, limit int, args ...string) ([]byte, bool, int, error) {
		out := &cappedBuffer{limit: limit}
		cmd := exec.CommandContext(cmdCtx, "git", args...)
		cmd.Dir = b.absRoot
		cmd.Env = append(append([]string(nil), b.gitEnv...),
			"GIT_EXTERNAL_DIFF=",
			"GIT_LITERAL_PATHSPECS=1",
		)
		cmd.Stdout = out
		cmd.Stderr = io.Discard
		err := cmd.Run()
		if err != nil {
			if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
				return out.buf.Bytes(), out.truncated, exitErr.ExitCode(), nil
			}
			return out.buf.Bytes(), out.truncated, -1, err
		}
		return out.buf.Bytes(), out.truncated, 0, nil
	}
	return runGitDiff(ctx, b, run, relPath, staged, runtime.GOOS == "windows")
}

// GitDiff runs a hardened read-only git diff (plus untracked files when
// !staged) on the remote workspace via tools.Host.
func (b *HostBackend) GitDiff(ctx context.Context, relPath string, staged bool) (*protocol.FSGitDiffResult, error) {
	if err := b.acquireOp(); err != nil {
		return nil, err
	}
	defer b.releaseOp()

	hostEnv, _ := b.host.Env(ctx)
	env := append(withGitNoLocks(hostEnv),
		"GIT_EXTERNAL_DIFF=",
		"GIT_LITERAL_PATHSPECS=1",
	)
	run := func(cmdCtx context.Context, limit int, args ...string) ([]byte, bool, int, error) {
		out := &cappedBuffer{limit: limit}
		proc, err := b.host.Command(cmdCtx, tools.ProcessSpec{
			Path:   "git",
			Args:   args,
			Dir:    b.ws.Root(),
			Env:    env,
			Stdout: out,
			Stderr: io.Discard,
		})
		if err != nil {
			return nil, false, -1, err
		}
		wErr := proc.Wait()
		if wErr != nil && proc.ExitCode() == 0 {
			return out.buf.Bytes(), out.truncated, -1, wErr
		}
		return out.buf.Bytes(), out.truncated, proc.ExitCode(), nil
	}
	return runGitDiff(ctx, b, run, relPath, staged, b.windows)
}

func runGitDiff(ctx context.Context, reader Backend, run gitRunner, relPath string, staged, windowsHost bool) (*protocol.FSGitDiffResult, error) {
	cleanPath := ""
	if strings.TrimSpace(relPath) != "" {
		p, err := CleanRelPath(relPath, false, windowsHost)
		if err != nil {
			return nil, mapFSError("gitDiff", relPath, err)
		}
		if IsProtectedInternalRel(p) {
			return nil, rpcErr(protocol.ErrCodeFSProtected, "access to internal Sagittarius metadata is not allowed")
		}
		cleanPath = p
	}

	cmdCtx, cancel := context.WithTimeout(ctx, gitDiffTimeout)
	defer cancel()

	// Verify we are inside a git worktree and whether HEAD exists (unborn repo check).
	wtOut, _, wtCode, wtErr := run(cmdCtx, 64, "-c", "core.fsmonitor=false", "rev-parse", "--is-inside-work-tree")
	if ctx.Err() != nil {
		return nil, mapFSError("gitDiff", cleanPath, ctx.Err())
	}
	if wtErr != nil || wtCode != 0 || strings.TrimSpace(string(wtOut)) != "true" {
		return &protocol.FSGitDiffResult{IsRepo: false}, nil
	}

	_, _, headCode, _ := run(cmdCtx, 128, "-c", "core.fsmonitor=false", "rev-parse", "--verify", "--quiet", "HEAD")
	hasHead := headCode == 0

	// Hardened git diff flags: confine output to the workspace subtree
	// (--relative + `-- .`), pin a/ and b/ prefixes regardless of user
	// diff.mnemonicPrefix/diff.noprefix, and disable external diff drivers,
	// textconv filters, fsmonitor daemons, and octal path quoting.
	diffArgs := []string{
		"-c", "core.quotepath=off",
		"-c", "diff.external=",
		"-c", "diff.mnemonicPrefix=false",
		"-c", "diff.noprefix=false",
		"-c", "core.fsmonitor=false",
		"diff",
		"--relative",
		"--src-prefix=a/",
		"--dst-prefix=b/",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"-U3",
	}
	if staged {
		diffArgs = append(diffArgs, "--cached")
	} else if hasHead {
		diffArgs = append(diffArgs, "HEAD")
	}
	if cleanPath != "" {
		diffArgs = append(diffArgs, "--", cleanPath)
	} else {
		diffArgs = append(diffArgs, "--", ".")
	}

	var (
		rawDiff   []byte
		diffTrunc bool
		diffCode  int
		diffErr   error

		rawUntracked []byte
		lsTrunc      bool
		lsCode       int
		lsErr        error
	)

	var wg sync.WaitGroup
	wg.Go(func() {
		rawDiff, diffTrunc, diffCode, diffErr = run(cmdCtx, protocol.MaxFSGitDiffBytes, diffArgs...)
	})
	if !staged {
		lsArgs := []string{
			"-c", "core.quotepath=off",
			"-c", "core.fsmonitor=false",
			"ls-files", "--others", "--exclude-standard", "-z",
		}
		if cleanPath != "" {
			lsArgs = append(lsArgs, "--", cleanPath)
		} else {
			lsArgs = append(lsArgs, "--", ".")
		}
		wg.Go(func() {
			rawUntracked, lsTrunc, lsCode, lsErr = run(cmdCtx, maxGitIndexBytes, lsArgs...)
		})
	}
	wg.Wait()

	if ctx.Err() != nil {
		return nil, mapFSError("gitDiff", cleanPath, ctx.Err())
	}
	if diffErr != nil || diffCode != 0 {
		return &protocol.FSGitDiffResult{IsRepo: true}, nil
	}

	parsed := diff.ParseUnified(string(rawDiff))
	files := make([]protocol.FSGitDiffFile, 0, len(parsed))
	seen := make(map[string]struct{}, len(parsed))
	usedBytes := len(rawDiff)
	truncated := diffTrunc

	for _, pf := range parsed {
		p := cleanGitRel(pf.Path)
		if p == "" || IsProtectedInternalRel(p) {
			continue
		}
		seen[p] = struct{}{}
		hunks, adds, dels := toProtocolHunks(p, pf.Hunks)
		files = append(files, protocol.FSGitDiffFile{
			Path:      p,
			OldPath:   cleanGitRel(pf.OldPath),
			Status:    pf.Status,
			Additions: adds,
			Deletions: dels,
			Binary:    pf.Binary,
			TooLarge:  pf.TooLarge,
			Hunks:     hunks,
		})
	}

	// Include untracked files in unstaged worktree view so newly created files
	// show up alongside tracked diffs.
	if !staged && !truncated {
		if lsTrunc {
			truncated = true
		}
		if lsErr == nil && lsCode == 0 && len(rawUntracked) > 0 {
			untracked := make([]string, 0)
			for tok := range bytes.SplitSeq(rawUntracked, []byte{0}) {
				if len(tok) == 0 {
					continue
				}
				p := cleanGitRel(string(tok))
				if p == "" || IsProtectedInternalRel(p) {
					continue
				}
				if _, exists := seen[p]; exists {
					continue
				}
				untracked = append(untracked, p)
				if len(untracked) >= maxGitUntrackedNum {
					truncated = true
					break
				}
			}
			sort.Strings(untracked)
			for _, p := range untracked {
				if usedBytes >= protocol.MaxFSGitDiffBytes {
					truncated = true
					break
				}
				uf, addedBytes, ok := readUntrackedDiffFile(cmdCtx, reader, p)
				if !ok {
					continue
				}
				usedBytes += addedBytes
				files = append(files, uf)
			}
		}
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].Path < files[j].Path
	})
	return &protocol.FSGitDiffResult{
		IsRepo:    true,
		Files:     files,
		Truncated: truncated,
	}, nil
}

func readUntrackedDiffFile(ctx context.Context, reader Backend, rel string) (protocol.FSGitDiffFile, int, bool) {
	st, err := reader.Stat(ctx, protocol.FSStatParams{Path: rel})
	if err != nil || st.Entry.Kind != "file" || st.Entry.Target == "outside" {
		return protocol.FSGitDiffFile{}, 0, false
	}
	if st.Entry.Size > protocol.MaxFSGitDiffUntrackedBytes {
		return protocol.FSGitDiffFile{
			Path:     rel,
			Status:   "added",
			TooLarge: true,
		}, 0, true
	}
	rd, err := reader.Read(ctx, protocol.FSReadParams{Path: rel, Offset: 0, Length: protocol.MaxFSGitDiffUntrackedBytes})
	if err != nil {
		return protocol.FSGitDiffFile{}, 0, false
	}
	if rd.Binary || rd.Encoding != "utf-8" {
		return protocol.FSGitDiffFile{
			Path:   rel,
			Status: "added",
			Binary: true,
		}, 0, true
	}
	content := rd.Text
	hunks, err := diff.Hunks("", content, 0)
	if errors.Is(err, diff.ErrTooLarge) {
		return protocol.FSGitDiffFile{
			Path:     rel,
			Status:   "added",
			TooLarge: true,
		}, 0, true
	}
	if err != nil {
		return protocol.FSGitDiffFile{}, 0, false
	}
	protoHunks, adds, dels := toProtocolHunks(rel, hunks)
	return protocol.FSGitDiffFile{
		Path:      rel,
		Status:    "added",
		Additions: adds,
		Deletions: dels,
		Hunks:     protoHunks,
	}, len(content), true
}

func toProtocolHunks(rel string, in []diff.Hunk) (out []protocol.DiffHunk, adds, dels int) {
	if len(in) == 0 {
		return nil, 0, 0
	}
	out = make([]protocol.DiffHunk, 0, len(in))
	for _, h := range in {
		id := h.ID
		if id == "" {
			id = diff.ComputeHunkID(rel, h)
		}
		lines := make([]protocol.DiffLine, 0, len(h.Lines))
		for _, l := range h.Lines {
			switch l.Op {
			case '+':
				adds++
			case '-':
				dels++
			}
			lines = append(lines, protocol.DiffLine{
				Op:        string(l.Op),
				Text:      l.Text,
				NoNewline: l.NoNewline,
			})
		}
		out = append(out, protocol.DiffHunk{
			ID:       id,
			OldStart: h.OldStart,
			OldLines: h.OldLines,
			NewStart: h.NewStart,
			NewLines: h.NewLines,
			Lines:    lines,
		})
	}
	return out, adds, dels
}
