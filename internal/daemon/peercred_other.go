//go:build !linux && !darwin

package daemon

import (
	"fmt"
	"io/fs"
	"net"
	"runtime"
)

// peerCredSupported is false here: without a kernel peer-UID check the socket
// would accept any local user, so Listen refuses to start.
const peerCredSupported = false

func peerUID(_ net.Conn) (int, error) {
	return -1, fmt.Errorf("peer credentials unsupported on %s", runtime.GOOS)
}

func verifyDirOwner(_ string, _ fs.FileInfo) error {
	return nil
}
