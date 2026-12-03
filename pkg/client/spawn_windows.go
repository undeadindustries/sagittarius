//go:build windows

package client

import "os/exec"

func detachDaemonProcess(_ *exec.Cmd) {}
