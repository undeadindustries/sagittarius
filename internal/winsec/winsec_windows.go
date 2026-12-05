//go:build windows

package winsec

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// ownerOnlySDDLFormat grants full control to SYSTEM, the built-in
// Administrators group, and one user SID, with inheritance to children
// (OICI) and the P flag so ACEs inherited from the parent (for example
// Users:RX on a shared temp directory) are removed. SYSTEM and Administrators
// are kept because they can take ownership anyway, and backup and AV tools run
// as SYSTEM.
const ownerOnlySDDLFormat = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;%s)"

// ErrForeignOwner reports a filesystem object owned by someone other than the
// current user (or, for elevated tokens, the Administrators group).
var ErrForeignOwner = errors.New("winsec: object is owned by another account")

// CurrentUserSID returns the user SID of this process's token.
func CurrentUserSID() (*windows.SID, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("winsec: current token user: %w", err)
	}
	// Copy so the SID outlives the token-information buffer.
	sid, err := tu.User.Sid.Copy()
	if err != nil {
		return nil, fmt.Errorf("winsec: copy current sid: %w", err)
	}
	return sid, nil
}

// ProcessUserSID returns the token user SID of process pid. It needs only
// PROCESS_QUERY_LIMITED_INFORMATION, which a same-user caller always has and
// which also works for elevated peers.
func ProcessUserSID(pid uint32) (*windows.SID, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil, fmt.Errorf("winsec: open process %d: %w", pid, err)
	}
	defer func() {
		// Closing a valid handle only fails on handle-table corruption; the
		// SID lookup result is what matters to the caller.
		_ = windows.CloseHandle(h)
	}()
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return nil, fmt.Errorf("winsec: open token of %d: %w", pid, err)
	}
	defer func() {
		_ = tok.Close() // same reasoning as the process handle above
	}()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("winsec: token user of %d: %w", pid, err)
	}
	sid, err := tu.User.Sid.Copy()
	if err != nil {
		return nil, fmt.Errorf("winsec: copy sid of %d: %w", pid, err)
	}
	return sid, nil
}

// RestrictToOwner replaces the DACL on path with a protected owner-only DACL
// for the current user. It is the NTFS equivalent of chmod 0700/0600.
func RestrictToOwner(path string) error {
	sid, err := CurrentUserSID()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf(ownerOnlySDDLFormat, sid.String()))
	if err != nil {
		return fmt.Errorf("winsec: build descriptor: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("winsec: descriptor dacl: %w", err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("winsec: set dacl on %q: %w", path, err)
	}
	return nil
}

// VerifyOwner fails with ErrForeignOwner unless path is owned by the current
// user. Elevated tokens create objects owned by BUILTIN\Administrators by
// default, so that owner is also accepted when this process is elevated.
func VerifyOwner(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("winsec: read owner of %q: %w", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("winsec: owner of %q: %w", path, err)
	}
	me, err := CurrentUserSID()
	if err != nil {
		return err
	}
	if owner.Equals(me) {
		return nil
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		admins, aErr := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
		if aErr == nil && owner.Equals(admins) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q owned by %s", ErrForeignOwner, path, owner.String())
}
