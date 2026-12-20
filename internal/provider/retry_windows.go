//go:build windows

package provider

import (
	"errors"
	"syscall"
)

const (
	wsaeconnreset   syscall.Errno = 10054
	wsaeconnrefused syscall.Errno = 10061
	wsaenetunreach  syscall.Errno = 10051
	wsaehostunreach syscall.Errno = 10065
	wsaetimedout    syscall.Errno = 10060
)

func isTransientSyscallError(err error) bool {
	return errors.Is(err, wsaeconnreset) ||
		errors.Is(err, wsaenetunreach) ||
		errors.Is(err, wsaehostunreach) ||
		errors.Is(err, wsaetimedout) ||
		errors.Is(err, syscall.ERROR_BROKEN_PIPE)
}

func isUnreachableNetworkError(err error) bool {
	return errors.Is(err, wsaenetunreach) ||
		errors.Is(err, wsaehostunreach)
}

func isConnRefusedError(err error) bool {
	return errors.Is(err, wsaeconnrefused)
}
