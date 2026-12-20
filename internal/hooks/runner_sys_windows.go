//go:build windows

package hooks

import (
	"os/exec"
	"syscall"
)

func hookShellCommand(cmdStr string) (string, []string) {
	// Prefer a POSIX sh (e.g. Git Bash) when present on PATH so POSIX hook
	// commands work identically across OSes; fall back to cmd.exe on native
	// Windows hosts without sh.
	if shPath, err := exec.LookPath("sh"); err == nil {
		return shPath, []string{"-c", cmdStr}
	}
	return "cmd.exe", []string{"/C", cmdStr}
}

func setSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
