//go:build unix

package remote

import (
	"os/exec"
	"testing"
)

func TestConfigureExecSSHProc_BatchModeGating(t *testing.T) {
	t.Parallel()

	t.Run("interactive keeps foreground process group for /dev/tty prompts", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("ssh")
		configureExecSSHProc(cmd, false)
		if cmd.SysProcAttr != nil && cmd.SysProcAttr.Setpgid {
			t.Fatal("Setpgid = true for BatchMode=false; interactive ssh would receive SIGTTOU/SIGTTIN on /dev/tty")
		}
		if cmd.Cancel != nil {
			t.Fatal("Cancel should remain nil for BatchMode=false")
		}
		if cmd.WaitDelay != execSSHWaitDelay {
			t.Fatalf("WaitDelay = %v, want %v", cmd.WaitDelay, execSSHWaitDelay)
		}
	})

	t.Run("batch mode isolates process group and kills tree on cancel", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("ssh")
		configureExecSSHProc(cmd, true)
		if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
			t.Fatal("Setpgid = false for BatchMode=true, want true")
		}
		if cmd.Cancel == nil {
			t.Fatal("Cancel = nil for BatchMode=true, want process-group kill func")
		}
		if cmd.WaitDelay != execSSHWaitDelay {
			t.Fatalf("WaitDelay = %v, want %v", cmd.WaitDelay, execSSHWaitDelay)
		}
	})
}
