//go:build !windows

package hooks

import (
	"os/exec"
	"syscall"
)

func hookShellCommand(cmdStr string) (string, []string) {
	return "sh", []string{"-c", cmdStr}
}

func setSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
}
