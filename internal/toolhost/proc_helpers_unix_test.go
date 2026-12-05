//go:build !windows

package toolhost_test

import (
	"errors"
	"syscall"
)

// processGone reports whether pid no longer exists. Signal 0 probes existence
// without delivering anything; ESRCH is the only answer that proves absence.
func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// forceKill is best-effort cleanup after a failed orphan assertion so a
// leaked child does not outlive the test binary.
func forceKill(pid int) {
	_ = syscall.Kill(pid, syscall.SIGKILL) // best effort: the test is already failing
}
