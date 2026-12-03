package client_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/client"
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
}

func TestResolveCLIBinaryHonorsEnvOverride(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sagittarius-custom")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAGITTARIUS_BIN", bin)
	if got := client.ResolveCLIBinary(); got != bin {
		t.Fatalf("ResolveCLIBinary = %q, want %q", got, bin)
	}
}
