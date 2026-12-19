//go:build unix

package remote

import (
	"io/fs"
	"os"
	"syscall"
	"testing"
	"time"
)

type fakeStatFileInfo struct {
	sys any
}

func (f fakeStatFileInfo) Name() string       { return "sag-ssh" }
func (f fakeStatFileInfo) Size() int64        { return 0 }
func (f fakeStatFileInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o700 }
func (f fakeStatFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeStatFileInfo) IsDir() bool        { return true }
func (f fakeStatFileInfo) Sys() any           { return f.sys }

func TestIsOwnedByCurrentUser(t *testing.T) {
	t.Parallel()

	info, err := os.Lstat(t.TempDir())
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if !isOwnedByCurrentUser(info) {
		t.Fatal("expected current-user TempDir to be owned by current user")
	}
	if isOwnedByCurrentUser(nil) {
		t.Fatal("expected nil FileInfo to return false")
	}
	if isOwnedByCurrentUser(fakeStatFileInfo{sys: nil}) {
		t.Fatal("expected FileInfo without Stat_t to return false")
	}
	otherUID := uint32(os.Geteuid()) + 1
	if isOwnedByCurrentUser(fakeStatFileInfo{sys: &syscall.Stat_t{Uid: otherUID}}) {
		t.Fatalf("expected Stat_t with Uid=%d to be rejected", otherUID)
	}
}
