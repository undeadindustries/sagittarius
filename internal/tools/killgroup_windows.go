//go:build windows

package tools

import (
	"fmt"
	"os"
)

// killProcessGroup terminates pid. Windows has no POSIX process groups, so
// children the process started are not killed with it.
func killProcessGroup(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find process %d: %w", pid, err)
	}
	if err := p.Kill(); err != nil {
		return fmt.Errorf("kill process %d: %w", pid, err)
	}
	return nil
}
