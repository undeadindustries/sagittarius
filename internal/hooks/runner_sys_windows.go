//go:build windows

package hooks

import (
	"context"
	"os/exec"
	"syscall"
)

func newHookCommand(ctx context.Context, cmdStr string) *exec.Cmd {
	// Prefer a POSIX sh (e.g. Git Bash) when present on PATH so POSIX hook
	// commands work identically across OSes; fall back to cmd.exe on native
	// Windows hosts without sh.
	if shPath, err := exec.LookPath("sh"); err == nil {
		return exec.CommandContext(ctx, shPath, "-c", cmdStr)
	}
	return exec.CommandContext(ctx, "cmd.exe", "/C", cmdStr)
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
