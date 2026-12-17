package client_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestAttachedAppUpdateNeedsSudoLocalVsRemote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sudo elevation is Unix-only")
	}
	t.Parallel()

	bin := filepath.Join(t.TempDir(), "sagittarius")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name        string
		localUnix   bool
		remoteFlag  bool
		decision    ui.ConfirmDecision
		wantConfirm bool
		wantExec    bool
		wantErr     bool
	}{
		{
			name:        "local unix daemon approved",
			localUnix:   true,
			decision:    ui.ConfirmOnce,
			wantConfirm: true,
			wantExec:    true,
		},
		{
			name:        "local unix daemon denied",
			localUnix:   true,
			decision:    ui.ConfirmDeny,
			wantConfirm: true,
			wantExec:    false,
		},
		{
			name:      "remote TLS/stream daemon refuses local sudo",
			localUnix: false,
			wantErr:   true,
		},
		{
			name:       "brain-remote proxied session refuses local sudo",
			localUnix:  true,
			remoteFlag: true,
			wantErr:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			c1, c2 := net.Pipe()
			srv := jsonrpc.New(c1)
			cli := pkgclient.New(c2)
			cli.SetLocalUnix(tc.localUnix)

			srv.Handle(protocol.MethodSessionSnapshot, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.SessionSnapshotResult{
					Session: protocol.SessionHandle{
						SessionID: "sess-update-1",
						Root:      "/tmp/proj",
						Mode:      "agent",
						Status:    protocol.StatusSnapshot{Mode: "agent", Left: "/tmp/proj", Right: "mock"},
					},
					LatestSeq: 1,
				}, nil
			})
			srv.Handle(protocol.MethodOpsList, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.OpsListResult{
					Operations: []protocol.OperationDescriptor{
						{Path: []string{"update", "install"}},
					},
				}, nil
			})
			srv.Handle(protocol.MethodSessionAttach, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.SessionAttachResult{}, nil
			})
			srv.Handle(protocol.MethodOpsInvoke, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.OpsInvokeResult{
					Handled: true,
					UpdateNeedsSudo: &protocol.UpdateSudoInfo{
						Dir:        filepath.Dir(bin),
						TargetPath: bin,
						Version:    "v0.30.2",
						Remote:     tc.remoteFlag,
					},
				}, nil
			})

			go func() { _ = srv.Serve(ctx) }()
			go func() { _ = cli.Serve(ctx) }()
			defer func() {
				_ = cli.Close()
				_ = srv.Close()
			}()

			app, _, err := client.AttachSession(ctx, cli, "sess-update-1", "test-tui", newRecordingStatusUI())
			if err != nil {
				t.Fatalf("AttachSession: %v", err)
			}
			defer app.Close()

			stream, err := app.HandleInput(ctx, "/update install")
			if err != nil {
				t.Fatalf("HandleInput: %v", err)
			}

			var sawConfirm, sawExec, sawErr bool
			var errText string
			for ev := range stream {
				switch ev.Type {
				case ui.StreamToolConfirm:
					sawConfirm = true
					ev.ConfirmReply <- tc.decision
				case ui.StreamExecSudoUpdate:
					sawExec = true
					if ev.Text != bin || ev.UpdateVersion != "v0.30.2" {
						t.Errorf("unexpected StreamExecSudoUpdate: text=%q ver=%q", ev.Text, ev.UpdateVersion)
					}
				case ui.StreamError:
					sawErr = true
					if ev.Err != nil {
						errText = ev.Err.Error()
					}
				}
			}

			if sawConfirm != tc.wantConfirm {
				t.Fatalf("sawConfirm = %v, want %v", sawConfirm, tc.wantConfirm)
			}
			if sawExec != tc.wantExec {
				t.Fatalf("sawExec = %v, want %v", sawExec, tc.wantExec)
			}
			if sawErr != tc.wantErr {
				t.Fatalf("sawErr = %v, want %v (err=%q)", sawErr, tc.wantErr, errText)
			}
			if tc.wantErr && !strings.Contains(errText, "--self-update") {
				t.Fatalf("expected manual --self-update command in error, got %q", errText)
			}
		})
	}
}
