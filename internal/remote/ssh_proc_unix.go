//go:build unix

package remote

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const execSSHWaitDelay = 500 * time.Millisecond

// configureExecSSHProc configures process cancellation for one-shot ExecSSH
// invocations. When batchMode is true (non-interactive), the ssh child is
// placed in its own process group so cancelling ctx terminates the entire tree
// (including ProxyCommand and subshell grandchildren). When batchMode is false
// (interactive TTY), ssh remains in the foreground process group so OpenSSH can
// prompt on /dev/tty without triggering SIGTTOU/SIGTTIN, while WaitDelay still
// bounds pipe teardown after cancel.
func configureExecSSHProc(cmd *exec.Cmd, batchMode bool) {
	cmd.WaitDelay = execSSHWaitDelay
	if !batchMode {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
}
