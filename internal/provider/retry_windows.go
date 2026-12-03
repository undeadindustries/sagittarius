//go:build windows

package provider

import (
	"errors"
	"syscall"
)

const (
	wsaeconnreset   syscall.Errno = 10054
	wsaeconnrefused syscall.Errno = 10061
)

func isTransientSyscallError(err error) bool {
	return errors.Is(err, wsaeconnreset) || errors.Is(err, syscall.ERROR_BROKEN_PIPE)
}

func isConnRefusedError(err error) bool {
	return errors.Is(err, wsaeconnrefused)
}
