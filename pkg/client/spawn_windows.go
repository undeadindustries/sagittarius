//go:build windows

package client

import (
	"os/exec"
	"syscall"
)

// createNoWindow is CREATE_NO_WINDOW from winbase.h; stdlib syscall does not
// export it and pkg/client must stay stdlib-only.
const createNoWindow = 0x08000000

// detachDaemonProcess starts the daemon in its own process group (so a
// Ctrl+C in the launching console does not reach it) with a hidden console.
// CREATE_NO_WINDOW is used instead of DETACHED_PROCESS on purpose: a process
// with no console at all makes every console child it runs (git, rg, the
// shell tool) pop up a new visible console window, while a hidden console is
// inherited silently.
func detachDaemonProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNoWindow,
		HideWindow:    true,
	}
}
