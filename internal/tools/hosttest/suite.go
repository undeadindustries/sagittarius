// Package hosttest provides a reusable conformance test suite that every
// tools.Host implementation (LocalHost and RemoteHost) must pass.
package hosttest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
)

// Factory constructs a fresh workspace directory and a tools.Host bound to it.
type Factory func(t *testing.T) (root string, host tools.Host)

// RunSuite executes the shared tools.Host conformance suite against factory.
func RunSuite(t *testing.T, factory Factory) {
	t.Helper()

	t.Run("info_and_env", func(t *testing.T) {
		_, host := factory(t)
		ctx := context.Background()
		info, err := host.Info(ctx)
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.OS == "" || info.Arch == "" {
			t.Fatalf("Info missing OS/Arch: %+v", info)
		}
		env, err := host.Env(ctx)
		if err != nil {
			t.Fatalf("Env: %v", err)
		}
		if len(env) == 0 {
			t.Fatal("Env returned empty slice")
		}
		shPath, err := host.LookPath(env, "sh")
		if runtime.GOOS != "windows" && (err != nil || shPath == "") {
			t.Fatalf("LookPath(sh) = %q, %v", shPath, err)
		}
		if _, err := host.LookPath(env, "definitely-missing-sagittarius-bin-xyz"); !errors.Is(err, fs.ErrNotExist) && err == nil {
			t.Fatal("LookPath on missing binary succeeded")
		}
	})

	t.Run("filesystem_crud_and_symlinks", func(t *testing.T) {
		root, host := factory(t)

		subDir := filepath.Join(root, "a", "b")
		if err := host.MkdirAll(subDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		fileA := filepath.Join(subDir, "hello.txt")
		payload := []byte("hello remote world\nline two\n")
		if err := host.WriteFile(fileA, payload, 0o640); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		got, err := host.ReadFile(fileA)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("ReadFile = %q, want %q", got, payload)
		}

		if rr, ok := host.(tools.RangeReader); ok {
			slice, rErr := rr.ReadFileRange(fileA, 6, 6)
			if rErr != nil {
				t.Fatalf("ReadFileRange: %v", rErr)
			}
			if string(slice) != "remote" {
				t.Fatalf("ReadFileRange = %q, want \"remote\"", slice)
			}
		}

		fi, err := host.Stat(fileA)
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		if fi.IsDir() || fi.Size() != int64(len(payload)) {
			t.Fatalf("Stat mismatch: dir=%v size=%d", fi.IsDir(), fi.Size())
		}

		entries, err := host.ReadDir(subDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "hello.txt" {
			t.Fatalf("ReadDir = %v, want [hello.txt]", entries)
		}

		if runtime.GOOS != "windows" {
			linkPath := filepath.Join(subDir, "hello.link")
			if err := os.Symlink("hello.txt", linkPath); err != nil {
				t.Fatalf("os.Symlink: %v", err)
			}
			lfi, err := host.Lstat(linkPath)
			if err != nil {
				t.Fatalf("Lstat: %v", err)
			}
			if lfi.Mode()&fs.ModeSymlink == 0 {
				t.Fatalf("Lstat mode %v missing ModeSymlink", lfi.Mode())
			}
			resolved, err := host.EvalSymlinks(linkPath)
			if err != nil {
				t.Fatalf("EvalSymlinks: %v", err)
			}
			realFileA, _ := filepath.EvalSymlinks(fileA)
			if resolved != realFileA {
				t.Fatalf("EvalSymlinks = %q, want %q", resolved, realFileA)
			}
		}

		renamed := filepath.Join(subDir, "moved.txt")
		if err := host.Rename(fileA, renamed); err != nil {
			t.Fatalf("Rename: %v", err)
		}
		if _, err := host.Stat(fileA); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Stat old path after Rename = %v, want ErrNotExist", err)
		}
		if err := host.Remove(renamed); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		if _, err := host.ReadFile(renamed); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadFile after Remove = %v, want ErrNotExist", err)
		}
	})

	t.Run("large_chunked_file_round_trip", func(t *testing.T) {
		root, host := factory(t)
		// 2.3 MiB exercises multi-chunk reads and writes (> 2 * 1 MiB).
		big := make([]byte, 2*1024*1024+300*1024)
		for i := range big {
			big[i] = byte('a' + (i % 26))
		}
		target := filepath.Join(root, "large.bin")
		if err := host.WriteFile(target, big, 0o600); err != nil {
			t.Fatalf("WriteFile large: %v", err)
		}
		got, err := host.ReadFile(target)
		if err != nil {
			t.Fatalf("ReadFile large: %v", err)
		}
		if !bytes.Equal(got, big) {
			t.Fatalf("ReadFile large mismatch: got %d bytes, want %d", len(got), len(big))
		}
	})

	t.Run("walker_and_symbols", func(t *testing.T) {
		root, host := factory(t)
		_ = host.MkdirAll(filepath.Join(root, "pkg"), 0o755)
		_ = host.MkdirAll(filepath.Join(root, "node_modules", "ignored"), 0o755)
		goSrc := []byte("package pkg\n\nfunc ExportedAlpha() int { return 42 }\n")
		_ = host.WriteFile(filepath.Join(root, "pkg", "alpha.go"), goSrc, 0o644)
		_ = host.WriteFile(filepath.Join(root, "node_modules", "ignored", "skip.js"), []byte("x"), 0o644)

		if w, ok := host.(tools.Walker); ok {
			files, err := w.WalkFiles(context.Background(), root, map[string]bool{"node_modules": true}, 100)
			if err != nil {
				t.Fatalf("WalkFiles: %v", err)
			}
			if len(files) != 1 || files[0] != "pkg/alpha.go" {
				t.Fatalf("WalkFiles = %v, want [pkg/alpha.go]", files)
			}
		}

		ctx := context.Background()
		info, _ := host.Info(ctx)
		if info.HasRg {
			ws, err := tools.NewWorkspace(root, host)
			if err != nil {
				t.Fatalf("NewWorkspace: %v", err)
			}
			_, tags, _, err := tools.FindSymbolsLocal(ctx, ws, root, "ExportedAlpha", "definition", 20)
			if err != nil {
				t.Fatalf("FindSymbolsLocal: %v", err)
			}
			if len(tags) == 0 || tags[0].Name != "ExportedAlpha" {
				t.Fatalf("FindSymbolsLocal tags = %+v, want ExportedAlpha", tags)
			}
			if sf, ok := host.(tools.SymbolFinder); ok {
				_, rtags, _, sErr := sf.FindSymbols(ctx, root, "ExportedAlpha", "definition", 20)
				if sErr != nil {
					t.Fatalf("SymbolFinder.FindSymbols: %v", sErr)
				}
				if len(rtags) == 0 || rtags[0].Name != "ExportedAlpha" {
					t.Fatalf("SymbolFinder tags = %+v, want ExportedAlpha", rtags)
				}
			}
		}
	})

	if runtime.GOOS == "windows" {
		return
	}

	t.Run("command_stdin_stdout_stderr_and_exit_code", func(t *testing.T) {
		root, host := factory(t)
		var stdout, stderr bytes.Buffer
		proc, err := host.Command(context.Background(), tools.ProcessSpec{
			Path:   "sh",
			Args:   []string{"-c", `cat; echo "errline" >&2; exit 7`},
			Dir:    root,
			Stdin:  strings.NewReader("piped-input\n"),
			Stdout: &stdout,
			Stderr: &stderr,
		})
		if err != nil {
			t.Fatalf("Command start: %v", err)
		}
		waitErr := proc.Wait()
		code, ok := tools.ExitStatus(waitErr)
		if !ok || code != 7 || proc.ExitCode() != 7 {
			t.Fatalf("ExitStatus = (%d, %v), ExitCode=%d, err=%v; want 7", code, ok, proc.ExitCode(), waitErr)
		}
		if strings.TrimSpace(stdout.String()) != "piped-input" {
			t.Fatalf("stdout = %q, want \"piped-input\"", stdout.String())
		}
		if strings.TrimSpace(stderr.String()) != "errline" {
			t.Fatalf("stderr = %q, want \"errline\"", stderr.String())
		}
	})

	t.Run("pty_interactive_input_resize_and_kill", func(t *testing.T) {
		root, host := factory(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		ptyProc, err := host.StartPTY(ctx, tools.ProcessSpec{
			Path: "sh",
			Args: []string{"-c", `read line; echo "GOT:$line"; sleep 30`},
			Dir:  root,
			Rows: 24,
			Cols: 80,
		})
		if err != nil {
			t.Fatalf("StartPTY: %v", err)
		}
		defer func() { _ = ptyProc.Close() }()

		if resizer, ok := ptyProc.(tools.PTYResizer); ok {
			if rErr := resizer.Resize(40, 120); rErr != nil {
				t.Fatalf("Resize: %v", rErr)
			}
		}

		if _, err := ptyProc.Write([]byte("hello-pty\n")); err != nil {
			t.Fatalf("PTY Write: %v", err)
		}

		found := make(chan struct{})
		go func() {
			var acc strings.Builder
			buf := make([]byte, 1024)
			for {
				n, rErr := ptyProc.Read(buf)
				if n > 0 {
					acc.Write(buf[:n])
					if strings.Contains(acc.String(), "GOT:hello-pty") {
						close(found)
						return
					}
				}
				if rErr != nil {
					return
				}
			}
		}()

		select {
		case <-found:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for GOT:hello-pty from PTY")
		}

		if err := ptyProc.KillGroup(); err != nil {
			t.Fatalf("KillGroup: %v", err)
		}
		waitDone := make(chan struct{})
		go func() {
			_ = ptyProc.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for killed PTY process to exit")
		}
		// drain remaining output until EOF
		_, _ = io.Copy(io.Discard, ptyProc)
	})
}
