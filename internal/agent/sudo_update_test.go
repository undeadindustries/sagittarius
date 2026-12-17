package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func createTestSagittariusBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sagittarius")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestEmitSlashResultInteractiveSudoUpdateApproveAndDeny(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sudo elevation is Unix-only")
	}
	bin := createTestSagittariusBin(t)

	for _, tc := range []struct {
		name     string
		decision ui.ConfirmDecision
		wantExec bool
	}{
		{name: "approve once emits StreamExecSudoUpdate", decision: ui.ConfirmOnce, wantExec: true},
		{name: "deny emits cancel result and info", decision: ui.ConfirmDeny, wantExec: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &App{runner: &Runner{interactive: true}}
			res := slash.Result{
				Handled: true,
				SudoUpdate: &slash.SudoUpdateRequest{
					Dir:        filepath.Dir(bin),
					TargetPath: bin,
					Version:    "v0.30.2",
				},
				Err: &selfupdate.PermissionError{Path: filepath.Dir(bin), TargetPath: bin, Version: "v0.30.2"},
			}
			out := make(chan ui.StreamEvent, 8)
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer close(out)
				app.emitSlashResult(context.Background(), res, out)
			}()

			var (
				sawConfirm bool
				sawExec    bool
				sawInfo    string
				sawErr     bool
			)
			for ev := range out {
				switch ev.Type {
				case ui.StreamToolConfirm:
					sawConfirm = true
					if !ev.OneShotOnly {
						t.Errorf("expected OneShotOnly=true on sudo update confirm")
					}
					if ev.ToolName != "self_update" {
						t.Errorf("ToolName = %q, want self_update", ev.ToolName)
					}
					ev.ConfirmReply <- tc.decision
				case ui.StreamExecSudoUpdate:
					sawExec = true
					if ev.Text != bin {
						t.Errorf("StreamExecSudoUpdate.Text = %q, want %q", ev.Text, bin)
					}
					if ev.UpdateVersion != "v0.30.2" {
						t.Errorf("UpdateVersion = %q, want v0.30.2", ev.UpdateVersion)
					}
				case ui.StreamInfo:
					sawInfo += ev.Text
				case ui.StreamError:
					sawErr = true
				}
			}
			<-done

			if !sawConfirm {
				t.Fatal("expected StreamToolConfirm")
			}
			if sawExec != tc.wantExec {
				t.Fatalf("sawExec = %v, want %v", sawExec, tc.wantExec)
			}
			if sawErr {
				t.Fatal("did not expect StreamError when sudo confirmation was handled interactively")
			}
			if !tc.wantExec && !strings.Contains(sawInfo, "Update canceled") {
				t.Fatalf("expected cancel info message, got %q", sawInfo)
			}
		})
	}
}

func TestEmitSlashResultSudoUpdateFallsBackWhenNonInteractiveOrInvalidTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sudo elevation is Unix-only")
	}
	bin := createTestSagittariusBin(t)
	badBin := filepath.Join(t.TempDir(), "not-sagittarius")
	if err := os.WriteFile(badBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		app  *App
		path string
	}{
		{name: "headless non-interactive runner", app: &App{runner: &Runner{interactive: false}}, path: bin},
		{name: "DisableInteractiveSudo set", app: &App{runner: &Runner{interactive: true}, disableInteractiveSudo: true}, path: bin},
		{name: "invalid binary basename", app: &App{runner: &Runner{interactive: true}}, path: badBin},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := make(chan ui.StreamEvent, 8)
			res := slash.Result{
				Handled: true,
				SudoUpdate: &slash.SudoUpdateRequest{
					Dir:        filepath.Dir(tc.path),
					TargetPath: tc.path,
					Version:    "v0.30.2",
				},
				Err: errors.New("no write permission"),
			}
			go func() {
				defer close(out)
				tc.app.emitSlashResult(context.Background(), res, out)
			}()

			var sawErr, sawConfirm, sawExec bool
			for ev := range out {
				switch ev.Type {
				case ui.StreamError:
					sawErr = true
				case ui.StreamToolConfirm:
					sawConfirm = true
				case ui.StreamExecSudoUpdate:
					sawExec = true
				}
			}
			if sawConfirm || sawExec {
				t.Fatalf("expected fallback without prompt/exec; sawConfirm=%v sawExec=%v", sawConfirm, sawExec)
			}
			if !sawErr {
				t.Fatal("expected StreamError fallback")
			}
		})
	}
}
