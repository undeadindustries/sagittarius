//go:build !windows

package tools

import "syscall"

// killProcessGroup sends SIGKILL to the process group led by pid, so the
// shell's children die with it.
func killProcessGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}
