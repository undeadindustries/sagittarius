package tools

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAtomicWriteFile(t *testing.T) {
	t.Parallel()

	t.Run("creates new file and leaves no temp artifacts", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		dst := filepath.Join(dir, "hello.txt")
		want := []byte("hello world\r\nline 2")

		if err := AtomicWriteFile(dst, want, 0o644); err != nil {
			t.Fatalf("AtomicWriteFile: %v", err)
		}
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), atomicTempPrefix) {
				t.Fatalf("leftover temp file %q", e.Name())
			}
		}
	})

	t.Run("preserves executable mode on overwrite", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX permission bits do not apply on Windows")
		}
		t.Parallel()
		dir := t.TempDir()
		dst := filepath.Join(dir, "run.sh")
		if err := os.WriteFile(dst, []byte("#!/bin/sh\necho 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dst, 0o755); err != nil {
			t.Fatal(err)
		}

		if err := AtomicWriteFile(dst, []byte("#!/bin/sh\necho 2\n"), 0o600); err != nil {
			t.Fatalf("AtomicWriteFile: %v", err)
		}
		fi, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o755 {
			t.Fatalf("perm = %o, want 0755", fi.Mode().Perm())
		}
	})

	t.Run("writes through symlink without replacing link", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires elevated privileges on Windows")
		}
		t.Parallel()
		dir := t.TempDir()
		realDir := filepath.Join(dir, "sub")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realFile := filepath.Join(realDir, "target.txt")
		if err := os.WriteFile(realFile, []byte("before"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkFile := filepath.Join(dir, "alias.txt")
		if err := os.Symlink(filepath.Join("sub", "target.txt"), linkFile); err != nil {
			t.Fatal(err)
		}

		if err := AtomicWriteFile(linkFile, []byte("after"), 0o644); err != nil {
			t.Fatalf("AtomicWriteFile: %v", err)
		}
		lfi, err := os.Lstat(linkFile)
		if err != nil {
			t.Fatal(err)
		}
		if lfi.Mode()&fs.ModeSymlink == 0 {
			t.Fatal("expected alias.txt to remain a symlink")
		}
		got, err := os.ReadFile(realFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "after" {
			t.Fatalf("target content = %q, want %q", got, "after")
		}
	})

	t.Run("rejects directory target and symlink cycle", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := AtomicWriteFile(dir, []byte("nope"), 0o644); err == nil {
			t.Fatal("expected error writing to a directory")
		}
		if runtime.GOOS != "windows" {
			a := filepath.Join(dir, "a")
			b := filepath.Join(dir, "b")
			if err := os.Symlink("b", a); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("a", b); err != nil {
				t.Fatal(err)
			}
			err := AtomicWriteFile(a, []byte("cycle"), 0o644)
			if !errors.Is(err, ErrTooManySymlinks) {
				t.Fatalf("cycle err = %v, want ErrTooManySymlinks", err)
			}
		}
	})
}
