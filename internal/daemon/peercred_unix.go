//go:build linux || darwin

package daemon

import (
	"fmt"
	"net"
)

// verifyPeer compares the kernel-reported peer UID with expectedUID.
func verifyPeer(conn net.Conn, expectedUID int) error {
	uid, err := peerUID(conn)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPeerUIDMismatch, err)
	}
	if uid != expectedUID {
		return fmt.Errorf("%w: peer uid %d != daemon uid %d", ErrPeerUIDMismatch, uid, expectedUID)
	}
	return nil
}
