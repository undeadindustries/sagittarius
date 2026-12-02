//go:build windows

package launcher

import "os/exec"

func detachDesktopProcess(_ *exec.Cmd) {}
