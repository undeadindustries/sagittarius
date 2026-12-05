//go:build windows

package tools

import (
	"context"
	"errors"
	"os"

	"github.com/undeadindustries/sagittarius/internal/winpty"
)

// StartPTY starts a subprocess attached to a new ConPTY pseudoconsole.
// Process lifetime is not tied to ctx so explicitly backgrounded processes
// can outlive the turn; callers cancel via KillGroup.
func (h LocalHost) StartPTY(ctx context.Context, spec ProcessSpec) (PTYProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	env := spec.Env
	if env == nil {
		env = h.BaseEnv // nil still means "inherit", matching exec.Cmd
	}
	rows, cols := spec.Rows, spec.Cols
	if rows == 0 {
		rows = defaultPTYRows
	}
	if cols == 0 {
		cols = defaultPTYCols
	}
	p, err := winpty.Start(winpty.Spec{
		Path: spec.Path,
		Args: spec.Args,
		Dir:  spec.Dir,
		Env:  env,
		Rows: rows,
		Cols: cols,
	})
	if err != nil {
		return nil, err
	}
	return &localPTYProcess{p: p}, nil
}

// localPTYProcess adapts winpty.Process to PTYProcess and PTYResizer.
type localPTYProcess struct {
	p        *winpty.Process
	exitCode int
}

func (l *localPTYProcess) Read(b []byte) (int, error)  { return l.p.Read(b) }
func (l *localPTYProcess) Write(b []byte) (int, error) { return l.p.Write(b) }
func (l *localPTYProcess) Close() error                { return l.p.Close() }
func (l *localPTYProcess) PID() int                    { return l.p.PID() }
func (l *localPTYProcess) ExitCode() int               { return l.exitCode }

// Wait reports a non-zero exit as *ExitStatusError so ExitStatus and the
// shell tool treat it exactly like an *exec.ExitError on Unix.
func (l *localPTYProcess) Wait() error {
	code, err := l.p.Wait()
	l.exitCode = code
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitStatusError{Code: code}
	}
	return nil
}

// KillGroup terminates the whole job, the Windows analogue of killing the
// POSIX process group. If the job cannot be terminated, the tree is killed by
// PID instead so a cancelled command never keeps running.
func (l *localPTYProcess) KillGroup() error {
	jobErr := l.p.KillTree()
	if jobErr == nil {
		return nil
	}
	if err := killProcessGroup(l.p.PID()); err != nil {
		return errors.Join(jobErr, err)
	}
	return nil
}

func (l *localPTYProcess) Resize(rows, cols uint16) error {
	if l == nil || l.p == nil {
		return os.ErrClosed
	}
	return l.p.Resize(rows, cols)
}
