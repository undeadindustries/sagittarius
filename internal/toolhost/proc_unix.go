//go:build !windows

package toolhost

import (
	"errors"
	"os/exec"
	"syscall"
)

func configureProcGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func signalProcess(pid, pgid, sig int, group bool) (alive bool, err error) {
	if sig == 0 {
		if pid <= 0 {
			return false, nil
		}
		err = syscall.Kill(pid, 0)
		if err == nil || errors.Is(err, syscall.EPERM) {
			return true, nil
		}
		return false, nil
	}
	s := syscall.Signal(sig)
	if s == 0 {
		s = syscall.SIGTERM
	}
	if group {
		target := pgid
		if target <= 0 {
			target = pid
		}
		if target > 0 {
			if kErr := syscall.Kill(-target, s); kErr == nil || errors.Is(kErr, syscall.ESRCH) {
				return false, nil
			}
		}
	}
	if pid > 0 {
		if kErr := syscall.Kill(pid, s); kErr != nil && !errors.Is(kErr, syscall.ESRCH) {
			return false, kErr
		}
	}
	return false, nil
}

func killProcessGroupHard(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
