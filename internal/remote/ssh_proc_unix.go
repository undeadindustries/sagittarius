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

// configureExecSSHProc places the one-shot ssh child in its own process group
// so cancelling ctx terminates the entire tree (including ProxyCommand and
// subshell grandchildren) instead of blocking cmd.Run until pipes close.
func configureExecSSHProc(cmd *exec.Cmd) {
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
	cmd.WaitDelay = execSSHWaitDelay
}
