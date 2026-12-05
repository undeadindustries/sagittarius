//go:build windows

package e2e

import (
	"errors"
	"syscall"
)

// killPID is unsupported on Windows. The live SSH E2E callers target POSIX
// remotes; the stub only keeps `GOOS=windows go vet` compiling the package.
func killPID(int, syscall.Signal) error {
	return errors.ErrUnsupported
}
