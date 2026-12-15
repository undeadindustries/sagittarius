//go:build windows

package tools

import "os/exec"

func configureLoginEnvCmd(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return killLoginEnvProcessGroup(cmd.Process.Pid)
	}
}

func killLoginEnvProcessGroup(pid int) error {
	return killProcessGroup(pid)
}

func loginEnvProcessAlive(_ int) bool {
	return false
}
