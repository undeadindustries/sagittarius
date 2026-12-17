package slash_test

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/slash"
)

type updateTestHooks struct {
	*mockHooks
	installErr error
}

func (h *updateTestHooks) InstallUpdate(context.Context) (*selfupdate.InstallResult, error) {
	if h.installErr != nil {
		return nil, h.installErr
	}
	return &selfupdate.InstallResult{Version: "v0.30.2"}, nil
}

func TestUpdateInstallReturnsSudoRequestOnPermissionError(t *testing.T) {
	p := slash.NewProcessor()
	h := &updateTestHooks{
		mockHooks: &mockHooks{},
		installErr: &selfupdate.PermissionError{
			Path:       "/usr/local/bin",
			TargetPath: "/usr/local/bin/sagittarius",
			Version:    "v0.30.2",
			Err:        errors.New("permission denied"),
		},
	}
	res := p.Process(context.Background(), "/update install", slash.Deps{Hooks: h})
	if !res.Handled {
		t.Fatal("expected Handled=true")
	}
	if res.Err == nil {
		t.Fatal("expected Err to remain set for non-interactive callers")
	}
	if runtime.GOOS == "windows" {
		if res.SudoUpdate != nil {
			t.Fatalf("expected nil SudoUpdate on Windows, got %+v", res.SudoUpdate)
		}
		return
	}
	if res.SudoUpdate == nil {
		t.Fatal("expected SudoUpdate to be populated on Unix PermissionError")
	}
	if res.SudoUpdate.Dir != "/usr/local/bin" || res.SudoUpdate.TargetPath != "/usr/local/bin/sagittarius" || res.SudoUpdate.Version != "v0.30.2" {
		t.Fatalf("unexpected SudoUpdate: %+v", res.SudoUpdate)
	}
}

func TestUpdateInstallDoesNotSetSudoRequestOnOtherErrors(t *testing.T) {
	p := slash.NewProcessor()
	h := &updateTestHooks{
		mockHooks:  &mockHooks{},
		installErr: errors.New("network timeout"),
	}
	res := p.Process(context.Background(), "/update install", slash.Deps{Hooks: h})
	if res.Err == nil {
		t.Fatal("expected Err != nil")
	}
	if res.SudoUpdate != nil {
		t.Fatalf("expected nil SudoUpdate for non-permission error, got %+v", res.SudoUpdate)
	}
}
