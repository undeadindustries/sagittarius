//go:build !windows

package launcher

import (
	"os/exec"
	"syscall"
)

func detachDesktopProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
