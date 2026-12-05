//go:build !windows

package remote_test

import "syscall"

// killPID signals a process by PID. It exists so the POSIX orphan-reaping
// tests compile on Windows, where syscall.Kill is undefined; those tests skip
// at runtime there.
func killPID(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}
