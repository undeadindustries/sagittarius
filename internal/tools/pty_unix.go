//go:build !windows

package tools

import (
	"context"
	"os"
	"os/exec"
	"slices"

	"github.com/creack/pty"
)

// StartPTY starts a subprocess attached to a new pseudo-terminal. Process
// lifetime is not tied to ctx so explicitly backgrounded processes can outlive
// the turn; callers cancel via KillGroup.
func (h LocalHost) StartPTY(ctx context.Context, spec ProcessSpec) (PTYProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = slices.Clone(spec.Env)
	} else if h.BaseEnv != nil {
		cmd.Env = slices.Clone(h.BaseEnv)
	}
	rows := spec.Rows
	if rows == 0 {
		rows = defaultPTYRows
	}
	cols := spec.Cols
	if cols == 0 {
		cols = defaultPTYCols
	}
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		return nil, err
	}
	return &localPTYProcess{cmd: cmd, pty: f}, nil
}

type localPTYProcess struct {
	cmd      *exec.Cmd
	pty      *os.File
	exitCode int
}

func (p *localPTYProcess) Read(b []byte) (int, error)  { return p.pty.Read(b) }
func (p *localPTYProcess) Write(b []byte) (int, error) { return p.pty.Write(b) }
func (p *localPTYProcess) Close() error                { return p.pty.Close() }

func (p *localPTYProcess) PID() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *localPTYProcess) Wait() error {
	err := p.cmd.Wait()
	if code, ok := ExitStatus(err); ok {
		p.exitCode = code
	} else {
		p.exitCode = -1
	}
	return err
}

func (p *localPTYProcess) ExitCode() int { return p.exitCode }

func (p *localPTYProcess) KillGroup() error {
	pid := p.PID()
	if pid <= 0 {
		return nil
	}
	return killProcessGroup(pid)
}

func (p *localPTYProcess) Resize(rows, cols uint16) error {
	if p == nil || p.pty == nil {
		return os.ErrClosed
	}
	return pty.Setsize(p.pty, &pty.Winsize{Rows: rows, Cols: cols})
}
