//go:build !windows

package config

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMigrateGlobalDir_EXDEVSkipsSocketsAndFIFOs(t *testing.T) {
	shortBase, err := os.MkdirTemp("", "sagmig-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortBase) })

	home := filepath.Join(shortBase, "h")
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	canonical := filepath.Join(home, SagittariusDir)
	mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{"ok":true}`)
	mustWriteTestFile(t, filepath.Join(canonical, "tmp", "nested", "note.txt"), "payload")

	// Create both a nested FIFO and a top-level FIFO, plus a nested Unix socket.
	nestedFIFO := filepath.Join(canonical, "tmp", "nested", "pipe.fifo")
	topFIFO := filepath.Join(canonical, "top.fifo")
	if err := syscall.Mkfifo(nestedFIFO, 0o600); err != nil {
		t.Fatalf("Mkfifo nested: %v", err)
	}
	if err := syscall.Mkfifo(topFIFO, 0o600); err != nil {
		t.Fatalf("Mkfifo top: %v", err)
	}

	sockPath := filepath.Join(canonical, "tmp", "s.sock")
	if len(sockPath) < 100 {
		ln, lErr := net.Listen("unix", sockPath)
		if lErr != nil {
			t.Fatalf("listen unix socket: %v", lErr)
		}
		t.Cleanup(func() { _ = ln.Close() })
	}

	mover := osMover{
		renameFn: func(oldPath, newPath string) error {
			return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: syscall.EXDEV}
		},
	}

	res, err := migrateGlobalDirWithMover("~/.agent", mover)
	if err != nil {
		t.Fatalf("EXDEV migration with FIFO/socket failed: %v", err)
	}
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}

	agentDir := filepath.Join(home, ".agent")
	if got := mustReadTestFile(t, filepath.Join(agentDir, "settings.json")); got != `{"ok":true}` {
		t.Fatalf("copied settings.json = %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(agentDir, "tmp", "nested", "note.txt")); got != "payload" {
		t.Fatalf("copied note.txt = %q", got)
	}
	assertNotExist(t, filepath.Join(agentDir, "tmp", "nested", "pipe.fifo"))
	assertNotExist(t, filepath.Join(agentDir, "top.fifo"))
	assertNotExist(t, filepath.Join(agentDir, "tmp", "s.sock"))
}
