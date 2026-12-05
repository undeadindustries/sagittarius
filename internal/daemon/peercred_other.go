//go:build !linux && !darwin && !windows

package daemon

import (
	"fmt"
	"io/fs"
	"net"
	"runtime"
)

// peerCredSupported is false here: without a kernel peer-identity check the
// socket would accept any local user, so Listen refuses to start.
const peerCredSupported = false

func verifyPeer(_ net.Conn, _ int) error {
	return fmt.Errorf("%w: peer credentials unsupported on %s", ErrPeerUIDMismatch, runtime.GOOS)
}

func verifyDirOwner(_ string, _ fs.FileInfo) error {
	return nil
}
