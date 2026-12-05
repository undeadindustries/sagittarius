//go:build windows

package tools

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
)

// killProcessGroup terminates pid and its descendants. Windows has no POSIX
// process groups; taskkill /T walks the parent-PID tree instead. If taskkill
// is unavailable or fails, the root process is still terminated directly.
func killProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	treeErr := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
	if treeErr == nil {
		return nil
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("taskkill %d: %v; find process: %w", pid, treeErr, err)
	}
	if err := p.Kill(); err != nil {
		return fmt.Errorf("taskkill %d: %v; kill process: %w", pid, treeErr, err)
	}
	return nil
}
