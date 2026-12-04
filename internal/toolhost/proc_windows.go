//go:build windows

package toolhost

import (
	"os"
	"os/exec"
)

func configureProcGroup(_ *exec.Cmd) {}

func signalProcess(pid, _, sig int, _ bool) (alive bool, err error) {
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
	if kErr := p.Kill(); kErr != nil {
		return false, kErr
	}
	return false, nil
}

func killProcessGroupHard(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
