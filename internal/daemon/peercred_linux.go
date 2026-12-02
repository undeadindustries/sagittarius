//go:build linux

package daemon

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
)

// peerCredSupported reports that SO_PEERCRED is available for VerifyPeerUID.
const peerCredSupported = true

func peerUID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return -1, fmt.Errorf("expected *net.UnixConn, got %T", conn)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *syscall.Ucred
	var sockErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		cred, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); ctrlErr != nil {
		return -1, ctrlErr
	}
	if sockErr != nil {
		return -1, sockErr
	}
	if cred == nil {
		return -1, fmt.Errorf("nil ucred")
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
