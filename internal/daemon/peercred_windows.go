//go:build windows

package daemon

import (
	"fmt"
	"io/fs"
	"math"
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
// Windows builds/drivers vary: afunix.sys can leave bytesReturned == 0 even
// when it wrote the PID, and some 64-bit builds expect an 8-byte ULONG_PTR
// buffer instead of a 4-byte ULONG. Try 4 bytes first, then fall back to 8.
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
		var pid32 uint32
		var br32 uint32
		err32 := windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid32)), uint32(unsafe.Sizeof(pid32)), &br32, nil, 0)
		if err32 == nil && pid32 != 0 && (br32 == 0 || br32 == uint32(unsafe.Sizeof(pid32))) {
			pid = pid32
			return
		}

		var pid64 uint64
		var br64 uint32
		err64 := windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid64)), uint32(unsafe.Sizeof(pid64)), &br64, nil, 0)
		if err64 == nil && pid64 != 0 && pid64 <= math.MaxUint32 && (br64 == 0 || br64 == 4 || br64 == 8) {
			pid = uint32(pid64)
			return
		}

		ioctlErr = fmt.Errorf("4B: pid=%d br=%d err=%v; 8B: pid=%d br=%d err=%v",
			pid32, br32, err32, pid64, br64, err64)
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
