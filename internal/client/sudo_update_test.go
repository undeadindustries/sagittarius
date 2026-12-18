package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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

func TestAttachedAppReconnectAfterDaemonRestart(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		resumeErr  error
		wantSessID string
		wantNew    bool
	}{
		{
			name:       "resumes persisted session on replacement daemon",
			wantSessID: "sess-reconnected-1",
		},
		{
			name:       "falls back to session/new when resume fails",
			resumeErr:  errors.New("session not found"),
			wantSessID: "sess-fresh-2",
			wantNew:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			const (
				root   = "/tmp/proj-reconnect"
				hostID = "box-1"
			)

			// Initial daemon connection.
			oldC1, oldC2 := net.Pipe()
			oldSrv := jsonrpc.New(oldC1)
			oldCli := pkgclient.New(oldC2)
			oldCli.SetLocalUnix(true)

			oldSrv.Handle(protocol.MethodSessionSnapshot, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.SessionSnapshotResult{
					Session: protocol.SessionHandle{
						SessionID: "sess-old-1",
						Root:      root,
						HostID:    hostID,
						Mode:      "agent",
						Status:    protocol.StatusSnapshot{Mode: "agent", Left: root, Right: "old-daemon"},
					},
					LatestSeq: 3,
				}, nil
			})
			oldSrv.Handle(protocol.MethodOpsList, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.OpsListResult{
					Operations: []protocol.OperationDescriptor{{Op: "help", Path: []string{"help"}}},
				}, nil
			})
			oldSrv.Handle(protocol.MethodSessionAttach, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.SessionAttachResult{}, nil
			})
			oldSrv.Handle(protocol.MethodOpsInvoke, func(_ context.Context, _ json.RawMessage) (any, error) {
				return nil, errors.New("old daemon should not receive requests after reconnect")
			})

			oldServeDone := make(chan struct{})
			go func() {
				defer close(oldServeDone)
				_ = oldSrv.Serve(ctx)
			}()
			go func() { _ = oldCli.Serve(ctx) }()
			defer func() {
				_ = oldCli.Close()
				_ = oldSrv.Close()
			}()

			statusUI := newRecordingStatusUI()
			app, _, err := client.AttachSession(ctx, oldCli, "sess-old-1", "test-tui", statusUI)
			if err != nil {
				t.Fatalf("AttachSession: %v", err)
			}
			defer app.Close()

			// Replacement daemon connection.
			newC1, newC2 := net.Pipe()
			newSrv := jsonrpc.New(newC1)
			newCli := pkgclient.New(newC2)
			newCli.SetLocalUnix(true)

			var (
				mu          sync.Mutex
				gotDialOpts pkgclient.DialOptions
				gotResume   protocol.SessionResumeParams
				gotNew      protocol.SessionNewParams
				gotAttach   protocol.SessionAttachParams
				gotInvoke   protocol.OpsInvokeParams
				sawNewCall  bool
			)

			newSrv.Handle(protocol.MethodSessionResume, func(_ context.Context, raw json.RawMessage) (any, error) {
				var p protocol.SessionResumeParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				mu.Lock()
				gotResume = p
				mu.Unlock()
				if tc.resumeErr != nil {
					return nil, tc.resumeErr
				}
				return protocol.SessionHandle{
					SessionID: tc.wantSessID,
					Root:      root,
					HostID:    hostID,
					Mode:      "agent",
					LatestSeq: 10,
					Status:    protocol.StatusSnapshot{Mode: "agent", Left: root, Right: "new-daemon"},
				}, nil
			})
			newSrv.Handle(protocol.MethodSessionNew, func(_ context.Context, raw json.RawMessage) (any, error) {
				var p protocol.SessionNewParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				mu.Lock()
				sawNewCall = true
				gotNew = p
				mu.Unlock()
				return protocol.SessionHandle{
					SessionID: tc.wantSessID,
					Root:      root,
					HostID:    hostID,
					Mode:      "agent",
					LatestSeq: 1,
					Status:    protocol.StatusSnapshot{Mode: "agent", Left: root, Right: "new-daemon"},
				}, nil
			})
			newSrv.Handle(protocol.MethodSessionSnapshot, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.SessionSnapshotResult{
					Session: protocol.SessionHandle{
						SessionID: tc.wantSessID,
						Root:      root,
						HostID:    hostID,
						Mode:      "agent",
						Status:    protocol.StatusSnapshot{Mode: "agent", Left: root, Right: "new-daemon"},
					},
					LatestSeq: 10,
				}, nil
			})
			newSrv.Handle(protocol.MethodOpsList, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.OpsListResult{
					Operations: []protocol.OperationDescriptor{
						{Op: "status", Path: []string{"status"}, Description: "show status"},
					},
				}, nil
			})
			newSrv.Handle(protocol.MethodSessionAttach, func(_ context.Context, raw json.RawMessage) (any, error) {
				var p protocol.SessionAttachParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				mu.Lock()
				gotAttach = p
				mu.Unlock()
				return protocol.SessionAttachResult{}, nil
			})
			newSrv.Handle(protocol.MethodOpsInvoke, func(_ context.Context, raw json.RawMessage) (any, error) {
				var p protocol.OpsInvokeParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				mu.Lock()
				gotInvoke = p
				mu.Unlock()
				return protocol.OpsInvokeResult{
					Handled:  true,
					Messages: "ok from replacement daemon",
				}, nil
			})

			go func() { _ = newSrv.Serve(ctx) }()
			go func() { _ = newCli.Serve(ctx) }()
			defer func() {
				_ = newCli.Close()
				_ = newSrv.Close()
			}()

			app.SetDaemonDialer(func(_ context.Context, opts pkgclient.DialOptions) (*pkgclient.Client, *protocol.InitializeResult, error) {
				mu.Lock()
				gotDialOpts = opts
				mu.Unlock()
				return newCli, &protocol.InitializeResult{}, nil
			})

			if err := app.ReconnectAfterDaemonRestart(ctx); err != nil {
				t.Fatalf("ReconnectAfterDaemonRestart: %v", err)
			}

			// Old daemon connection must be closed after swap.
			select {
			case <-oldServeDone:
			case <-time.After(2 * time.Second):
				t.Fatal("expected old daemon connection to be closed after reconnect")
			}

			mu.Lock()
			dialOpts := gotDialOpts
			resumeP := gotResume
			newP := gotNew
			attachP := gotAttach
			usedNew := sawNewCall
			mu.Unlock()

			if !dialOpts.AutoSpawn || dialOpts.ClientName != "sagittarius-tui-attach" {
				t.Fatalf("unexpected dial options: %+v", dialOpts)
			}
			if resumeP.Root != root || resumeP.HostID != hostID || resumeP.Ref != "sess-old-1" {
				t.Fatalf("unexpected SessionResumeParams: %+v", resumeP)
			}
			if usedNew != tc.wantNew {
				t.Fatalf("used SessionNew = %v, want %v", usedNew, tc.wantNew)
			}
			if tc.wantNew && (newP.Root != root || newP.HostID != hostID) {
				t.Fatalf("unexpected SessionNewParams: %+v", newP)
			}
			if attachP.SessionID != tc.wantSessID || attachP.AfterSeq != 10 {
				t.Fatalf("unexpected SessionAttachParams: %+v", attachP)
			}
			if app.SessionID() != tc.wantSessID {
				t.Fatalf("SessionID = %q, want %q", app.SessionID(), tc.wantSessID)
			}
			if st := app.Status(); st.Right != "new-daemon" {
				t.Fatalf("Status().Right = %q, want %q", st.Right, "new-daemon")
			}

			// Subsequent HandleInput -> OpsInvoke must route to the replacement daemon.
			stream, err := app.HandleInput(ctx, "/status")
			if err != nil {
				t.Fatalf("HandleInput after reconnect: %v", err)
			}
			var sawInfo bool
			for ev := range stream {
				if ev.Type == ui.StreamError {
					t.Fatalf("unexpected StreamError after reconnect: %v %q", ev.Err, ev.Text)
				}
				if ev.Type == ui.StreamInfo && strings.Contains(ev.Text, "ok from replacement daemon") {
					sawInfo = true
				}
			}
			if !sawInfo {
				t.Fatal("expected StreamInfo from replacement daemon")
			}

			mu.Lock()
			inv := gotInvoke
			mu.Unlock()
			if inv.SessionID != tc.wantSessID || len(inv.Path) != 1 || inv.Path[0] != "status" {
				t.Fatalf("unexpected OpsInvokeParams after reconnect: %+v", inv)
			}
		})
	}
}
