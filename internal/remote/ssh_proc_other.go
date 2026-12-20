//go:build !unix

package remote

import (
	"os/exec"
	"time"
)

const execSSHWaitDelay = 500 * time.Millisecond

// configureExecSSHProc bounds how long cmd.Run waits for inherited stdout/stderr
// pipes to close after the ssh process exits or is cancelled on non-Unix hosts.
func configureExecSSHProc(cmd *exec.Cmd, _ bool) {
	cmd.WaitDelay = execSSHWaitDelay
}
