//go:build darwin

package daemon

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
	"unsafe"
)

// peerCredSupported reports that LOCAL_PEERCRED is available for
// VerifyPeerUID.
const peerCredSupported = true

const (
	darwinSOLLocal      = 0
	darwinLocalPeerCred = 0x001
	darwinXucredVersion = 0
)

type darwinXucred struct {
	Version uint32
	Uid     uint32
	Ngroups int16
	Groups  [16]uint32
}

func peerUID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return -1, fmt.Errorf("expected *net.UnixConn, got %T", conn)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred darwinXucred
	credLen := uint32(unsafe.Sizeof(cred))
	var errno syscall.Errno
	if ctrlErr := raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall6(
			syscall.SYS_GETSOCKOPT,
			fd,
			darwinSOLLocal,
			darwinLocalPeerCred,
			uintptr(unsafe.Pointer(&cred)),
			uintptr(unsafe.Pointer(&credLen)),
			0,
		)
	}); ctrlErr != nil {
		return -1, ctrlErr
	}
	if errno != 0 {
		return -1, errno
	}
	if cred.Version != darwinXucredVersion {
		return -1, fmt.Errorf("unexpected xucred version %d", cred.Version)
	}
	return int(cred.Uid), nil
}

func verifyDirOwner(dir string, info fs.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return nil
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("daemon: socket directory %q is owned by uid %d, want %d", dir, st.Uid, os.Geteuid())
	}
	return nil
}
