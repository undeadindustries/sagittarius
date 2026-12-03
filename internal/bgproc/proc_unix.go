//go:build !windows

package bgproc

import "syscall"

// processAlive reports whether pid still exists. Signal 0 performs the
// permission and existence check without delivering a signal.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// killProcess sends SIGKILL to the process group when pgid is known, so
// children the process spawned die with it, and to pid alone otherwise.
func killProcess(pid, pgid int) error {
	if pgid > 0 {
		return syscall.Kill(-pgid, syscall.SIGKILL)
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}
