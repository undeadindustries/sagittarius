//go:build !windows

package bgproc

import "syscall"

// processAlive reports whether pid still exists. Signal 0 performs the
// permission and existence check without delivering a signal.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// killProcess sends SIGKILL to the process group when pgid is known, so
// children the process spawned die with it, and falls back to pid alone when
// the process group is gone or not a group leader. Already-exited processes
// (ESRCH) are treated as killed.
func killProcess(pid, pgid int) error {
	if pgid > 0 {
		err := syscall.Kill(-pgid, syscall.SIGKILL)
		if err == nil {
			return nil
		}
		if err != syscall.ESRCH {
			return err
		}
	}
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}
