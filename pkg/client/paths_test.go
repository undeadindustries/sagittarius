package client_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestDefaultSocketPathHonorsOverrideAndLengthCap(t *testing.T) {
	t.Run("explicit override wins", func(t *testing.T) {
		want := filepath.Join(t.TempDir(), "custom.sock")
		t.Setenv("SAGITTARIUS_DAEMON_SOCKET", want)
		got, err := client.DefaultSocketPath()
		if err != nil {
			t.Fatalf("DefaultSocketPath: %v", err)
		}
		if got != want {
			t.Fatalf("DefaultSocketPath = %q, want %q", got, want)
		}
	})

	t.Run("long SAGITTARIUS_HOME falls back under sun_path limit", func(t *testing.T) {
		t.Setenv("SAGITTARIUS_DAEMON_SOCKET", "")
		t.Setenv("XDG_RUNTIME_DIR", "")
		t.Setenv(client.GlobalDirEnvOverride, "")
		longHome := filepath.Join(t.TempDir(), strings.Repeat("deep-", 25))
		t.Setenv("SAGITTARIUS_HOME", longHome)

		got, err := client.DefaultSocketPath()
		if err != nil {
			t.Fatalf("DefaultSocketPath: %v", err)
		}
		if len(got) >= client.UnixSocketPathLimit {
			t.Fatalf("DefaultSocketPath %q (%d bytes) >= limit %d", got, len(got), client.UnixSocketPathLimit)
		}
	})

	t.Run("exported home pointer API resolves redirected dir", func(t *testing.T) {
		home := t.TempDir()
		target := filepath.Join(t.TempDir(), "alt-global")
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(client.GlobalDirEnvOverride, "")

		ptrPath, err := client.HomePointerPath()
		if err != nil {
			t.Fatalf("HomePointerPath: %v", err)
		}
		canonical, err := client.CanonicalGlobalHomeDir()
		if err != nil {
			t.Fatalf("CanonicalGlobalHomeDir: %v", err)
		}
		if ptrPath != filepath.Join(canonical, client.HomePointerFileName) {
			t.Fatalf("HomePointerPath = %q, want under %q", ptrPath, canonical)
		}
		if err := os.MkdirAll(canonical, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ptrPath, []byte(fmt.Sprintf(`{"version":1,"globalDir":%q}`, target)), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := client.ResolveGlobalHomeDir()
		if err != nil {
			t.Fatalf("ResolveGlobalHomeDir: %v", err)
		}
		if got != target {
			t.Fatalf("ResolveGlobalHomeDir = %q, want %q", got, target)
		}
	})
}

func TestResolveCLIBinaryHonorsEnvOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script CLI stub requires a POSIX shell")
	}
	bin := filepath.Join(t.TempDir(), "sagittarius-custom")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = %q ]; then echo %d; exit 0; fi\nexit 2\n",
		client.DaemonProtocolFlag, protocol.ProtocolVersion)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAGITTARIUS_BIN", bin)
	got, err := client.ResolveCLIBinary(context.Background())
	if err != nil {
		t.Fatalf("ResolveCLIBinary: %v", err)
	}
	if got != bin {
		t.Fatalf("ResolveCLIBinary = %q, want %q", got, bin)
	}
}

func TestResolveCLIBinaryRejectsLegacyOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script CLI stub requires a POSIX shell")
	}
	bin := filepath.Join(t.TempDir(), "sagittarius-legacy")
	// A pre-daemon CLI: unknown flags exit 2 without doing anything.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAGITTARIUS_BIN", bin)
	if got, err := client.ResolveCLIBinary(context.Background()); !errors.Is(err, client.ErrNoDaemonCLI) {
		t.Fatalf("ResolveCLIBinary = %q, %v; want ErrNoDaemonCLI", got, err)
	}
}
