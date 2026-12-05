//go:build windows

package daemon

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/undeadindustries/sagittarius/internal/winsec"
)

// peerCredSupported is true: AF_UNIX on Windows 10 1803+ reports the peer
// process ID via SIO_AF_UNIX_GETPEERPID, and the process token yields a SID.
const peerCredSupported = true

// sioAFUnixGetPeerPID is _WSAIOR(IOC_VENDOR, 256) from afunix.h. x/sys does
// not export it.
const sioAFUnixGetPeerPID = 0x58000100

// verifyPeer resolves the connecting process's token user SID and requires it
// to equal this process's SID. Any failure is a mismatch (fail closed).
//
// The SID check is the second layer: the owner-only DACL applied by
// verifyDirOwner already stops other accounts from opening the socket path.
// The PID is captured by the kernel at connect time; a peer that exits before
// the lookup closes its end, so a recycled PID can at worst be checked for a
// connection that is already dead (a handle duplicated into another process
// first would need that process to already pass the DACL).
func verifyPeer(conn net.Conn, expectedUID int) error {
	// UIDs do not exist on Windows; os.Geteuid() is -1. A test override to any
	// other value models "a different user" and must never match.
	if expectedUID != os.Geteuid() {
		return fmt.Errorf("%w: expected identity %d is not the current user", ErrPeerUIDMismatch, expectedUID)
	}
	pid, err := peerPID(conn)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPeerUIDMismatch, err)
	}
	peer, err := winsec.ProcessUserSID(pid)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPeerUIDMismatch, err)
	}
	me, err := winsec.CurrentUserSID()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPeerUIDMismatch, err)
	}
	if !peer.Equals(me) {
		return fmt.Errorf("%w: peer sid %s != daemon sid %s", ErrPeerUIDMismatch, peer, me)
	}
	return nil
}

// peerPID asks the AF_UNIX provider for the peer's process ID.
func peerPID(conn net.Conn) (uint32, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("expected *net.UnixConn, got %T", conn)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("syscall conn: %w", err)
	}
	var pid uint32
	var ioctlErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		var returned uint32
		ioctlErr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &returned, nil, 0)
		if ioctlErr == nil && returned != uint32(unsafe.Sizeof(pid)) {
			ioctlErr = fmt.Errorf("SIO_AF_UNIX_GETPEERPID returned %d bytes", returned)
		}
	}); ctrlErr != nil {
		return 0, fmt.Errorf("socket control: %w", ctrlErr)
	}
	if ioctlErr != nil {
		return 0, fmt.Errorf("SIO_AF_UNIX_GETPEERPID: %w", ioctlErr)
	}
	if pid == 0 {
		return 0, fmt.Errorf("SIO_AF_UNIX_GETPEERPID returned pid 0")
	}
	return pid, nil
}

// verifyDirOwner rejects a socket directory owned by another account, then
// replaces its DACL with a protected owner-only one. NTFS ignores the 0700
// mode ensureSecureSocketDir also sets, so the ACL is what keeps other local
// users from connecting (the socket file inherits it).
func verifyDirOwner(dir string, _ fs.FileInfo) error {
	if err := winsec.VerifyOwner(dir); err != nil {
		return fmt.Errorf("daemon: socket directory %q: %w", dir, err)
	}
	if err := winsec.RestrictToOwner(dir); err != nil {
		return fmt.Errorf("daemon: restrict socket directory %q: %w", dir, err)
	}
	return nil
}
