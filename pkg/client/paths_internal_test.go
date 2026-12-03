//go:build !windows

package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// writeExec writes an executable shell script at path, creating parents.
func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// onlyUnder returns a probe that accepts candidates inside root and rejects
// everything else, isolating tests from CLIs installed on the host.
func onlyUnder(root string) CLIProbe {
	return func(_ context.Context, path string) error {
		if strings.HasPrefix(path, root+string(filepath.Separator)) {
			return nil
		}
		return errors.New("outside test root")
	}
}

// TestResolveCLIBinaryNeverReturnsGUIExecutable is the regression test for
// the Sagittarius.app spawn storm: on case-insensitive APFS,
// Contents/MacOS/sagittarius aliases the GUI binary Contents/MacOS/Sagittarius,
// and re-executing it with `daemon` started another GUI. The hard-link case
// reproduces the same aliasing on case-sensitive filesystems.
func TestResolveCLIBinaryNeverReturnsGUIExecutable(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	root := t.TempDir()
	gui := filepath.Join(root, "Sagittarius.app", "Contents", "MacOS", "Sagittarius")
	writeExec(t, gui, "exit 0\n")
	alias := filepath.Join(filepath.Dir(gui), "sagittarius")
	if err := os.Link(gui, alias); err != nil && !errors.Is(err, os.ErrExist) {
		t.Fatalf("link alias: %v", err)
	}

	got, err := resolveCLIBinary(context.Background(), gui, "", onlyUnder(root))
	if err == nil {
		t.Fatalf("resolveCLIBinary returned %q; want ErrNoDaemonCLI (only candidate aliases the GUI)", got)
	}
	if !errors.Is(err, ErrNoDaemonCLI) {
		t.Fatalf("err = %v; want ErrNoDaemonCLI", err)
	}
	if !strings.Contains(err.Error(), errCandidateIsSelf.Error()) {
		t.Fatalf("err = %v; want self-alias rejection reason", err)
	}
}

func TestResolveCLIBinaryPrefersBundledHelper(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	root := t.TempDir()
	contents := filepath.Join(root, "Sagittarius.app", "Contents")
	gui := filepath.Join(contents, "MacOS", "Sagittarius")
	helper := filepath.Join(contents, macOSHelpersDirName, "sagittarius")
	writeExec(t, gui, "exit 0\n")
	writeExec(t, helper, "exit 0\n")

	got, err := resolveCLIBinary(context.Background(), gui, "", onlyUnder(root))
	if err != nil {
		t.Fatalf("resolveCLIBinary: %v", err)
	}
	if got != helper {
		t.Fatalf("resolveCLIBinary = %q, want %q", got, helper)
	}
}

func TestResolveCLIBinaryOverrideIsVettedWithoutFallback(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	root := t.TempDir()
	contents := filepath.Join(root, "Sagittarius.app", "Contents")
	gui := filepath.Join(contents, "MacOS", "Sagittarius")
	helper := filepath.Join(contents, macOSHelpersDirName, "sagittarius")
	writeExec(t, gui, "exit 0\n")
	writeExec(t, helper, "exit 0\n")

	tests := []struct {
		name     string
		override string
	}{
		{name: "override is the GUI itself", override: gui},
		{name: "override is missing", override: filepath.Join(root, "missing")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveCLIBinary(context.Background(), gui, tt.override, onlyUnder(root))
			if !errors.Is(err, ErrNoDaemonCLI) {
				t.Fatalf("resolveCLIBinary = %q, %v; want ErrNoDaemonCLI with no fallback to the helper", got, err)
			}
		})
	}
}

func TestResolveCLIBinaryRunningCLIServesItself(t *testing.T) {
	root := t.TempDir()
	cli := filepath.Join(root, "bin", "sagittarius")
	writeExec(t, cli, "exit 0\n")
	probeCalled := false
	probe := func(context.Context, string) error {
		probeCalled = true
		return nil
	}

	t.Run("no override", func(t *testing.T) {
		got, err := resolveCLIBinary(context.Background(), cli, "", probe)
		if err != nil || got != cli {
			t.Fatalf("resolveCLIBinary = %q, %v; want %q", got, err, cli)
		}
		if probeCalled {
			t.Fatal("probe ran for the running CLI itself")
		}
	})
	t.Run("override equals running CLI", func(t *testing.T) {
		got, err := resolveCLIBinary(context.Background(), cli, cli, probe)
		if err != nil || got != cli {
			t.Fatalf("resolveCLIBinary = %q, %v; want %q", got, err, cli)
		}
	})
}

func TestProbeDaemonCLI(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name: "current CLI",
			body: fmt.Sprintf("[ \"$1\" = %q ] && echo %d && exit 0\nexit 2\n", DaemonProtocolFlag, protocol.ProtocolVersion),
		},
		{name: "legacy CLI rejects flag", body: "exit 2\n", wantErr: "predates the daemon"},
		{name: "protocol mismatch", body: "echo 1\n", wantErr: "serves protocol 1"},
		{name: "garbage output", body: "echo hello\n", wantErr: "unexpected output"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(root, fmt.Sprintf("cli-%d", i))
			writeExec(t, path, tt.body)
			err := ProbeDaemonCLI(context.Background(), path)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ProbeDaemonCLI: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ProbeDaemonCLI err = %v; want containing %q", err, tt.wantErr)
			}
		})
	}
}
