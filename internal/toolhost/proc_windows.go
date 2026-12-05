//go:build windows

package toolhost

import (
	"os"
	"os/exec"
	"strconv"
)

// configureProcGroup is a no-op: Windows has no POSIX process groups. PTY
// children run in a kill-on-close Job Object (internal/winpty); pipe children
// are tree-killed by PID via taskkill /T.
func configureProcGroup(_ *exec.Cmd) {}

// signalProcess maps the POSIX signal RPC onto Windows. Signal 0 is a liveness
// probe; any other signal terminates the process (Windows has no catchable
// SIGTERM for console-less children), and group=true includes descendants.
func signalProcess(pid, _, sig int, group bool) (alive bool, err error) {
	if pid <= 0 {
		return false, nil
	}
	p, fErr := os.FindProcess(pid)
	if fErr != nil {
		return false, nil
	}
	if sig == 0 {
		return true, nil
	}
	if group && killTree(pid) == nil {
		return false, nil
	}
	if kErr := p.Kill(); kErr != nil {
		return false, kErr
	}
	return false, nil
}

// killProcessGroupHard force-kills pid and its descendants on shutdown.
func killProcessGroupHard(pid int) {
	if pid <= 0 {
		return
	}
	if killTree(pid) == nil {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill() // shutdown path: nothing left to report the error to
	}
}

// killTree runs taskkill /T /F, which walks the parent-PID tree.
func killTree(pid int) error {
	return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
}
