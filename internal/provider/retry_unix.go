//go:build !windows

package provider

import (
	"errors"
	"syscall"
)

func isTransientSyscallError(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.ETIMEDOUT)
}

func isUnreachableNetworkError(err error) bool {
	return errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH)
}

func isConnRefusedError(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
