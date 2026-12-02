//go:build !linux && !darwin

package daemon

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"runtime"
)

func peerUID(_ net.Conn) (int, error) {
	if runtime.GOOS == "windows" {
		return os.Geteuid(), nil
	}
	return -1, fmt.Errorf("peer credentials unsupported on %s", runtime.GOOS)
}

func verifyDirOwner(_ string, _ fs.FileInfo) error {
	return nil
}
