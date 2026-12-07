//go:build windows

package fsservice

import (
	"context"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	foDelete          = 0x0003
	fofSilent         = 0x0004
	fofNoConfirmation = 0x0010
	fofAllowUndo      = 0x0040
	fofNoErrorUI      = 0x0400
)

type shFileOpStructW struct {
	hwnd                  uintptr
	wFunc                 uint32
	pFrom                 *uint16
	pTo                   *uint16
	fFlags                uint16
	fAnyOperationsAborted int32
	hNameMappings         uintptr
	lpszProgressTitle     *uint16
}

var (
	shell32DLL          = windows.NewLazySystemDLL("shell32.dll")
	procSHFileOperation = shell32DLL.NewProc("SHFileOperationW")
)

func moveLocalPathToOSTrash(_ context.Context, absPath string) error {
	// SHFileOperationW requires a double-NUL-terminated UTF-16 path list.
	utf16Path, err := syscall.UTF16FromString(absPath)
	if err != nil {
		return os.RemoveAll(absPath)
	}
	doubleNull := append(utf16Path, 0)
	op := shFileOpStructW{
		wFunc:  foDelete,
		pFrom:  &doubleNull[0],
		fFlags: fofAllowUndo | fofNoConfirmation | fofNoErrorUI | fofSilent,
	}
	ret, _, _ := procSHFileOperation.Call(uintptr(unsafe.Pointer(&op)))
	if ret != 0 || op.fAnyOperationsAborted != 0 {
		return os.RemoveAll(absPath)
	}
	return nil
}
