package tools

import (
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestPTYFail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX PTY test")
	}
	cmd := exec.Command("bash", "-c", "echo oops >&2; exit 7")
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	// copy
	go func() {
		b, _ := io.ReadAll(f)
		fmt.Printf("Read %d bytes: %q\n", len(b), string(b))
	}()

	_ = cmd.Wait()
	time.Sleep(10 * time.Millisecond) // Give Read a chance
	_ = f.Close()
	time.Sleep(10 * time.Millisecond)
}
