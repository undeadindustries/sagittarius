//go:build windows

package launcher

import (
	"os/exec"
	"syscall"
)

// detachDesktopProcess puts the GUI in its own process group so closing or
// interrupting the terminal that ran `sagittarius --gui` does not take the
// desktop window down with it. The desktop binary is built with
// -H=windowsgui, so it never allocates a console of its own.
func detachDesktopProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
}
