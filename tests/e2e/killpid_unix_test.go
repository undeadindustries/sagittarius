//go:build !windows

package e2e

import "syscall"

// killPID signals a process by PID. It exists so the POSIX SSH orphan tests
// compile on Windows, where syscall.Kill is undefined.
func killPID(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}
