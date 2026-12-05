//go:build windows

package remote_test

import (
	"errors"
	"syscall"
)

// killPID is unsupported on Windows. The callers are POSIX fake-ssh tests
// that skip before reaching it; the stub only keeps `GOOS=windows go vet`
// compiling the package.
func killPID(int, syscall.Signal) error {
	return errors.ErrUnsupported
}
