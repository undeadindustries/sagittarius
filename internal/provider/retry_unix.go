//go:build !windows

package provider

import (
	"errors"
	"syscall"
)

func isTransientSyscallError(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func isConnRefusedError(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
