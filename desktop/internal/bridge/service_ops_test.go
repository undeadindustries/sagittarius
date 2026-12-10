package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	opsTestTimeout   = 5 * time.Second
	opsTestSessionID = "s-ops"
	opsTestInterID   = "int-ops"
)

// newOpsFixture wires a Service to an in-memory daemon that answers method
// with handler, and seeds one pending approval via an interaction_request
// event so tests can observe whether an RPC outcome clears it.
func newOpsFixture(t *testing.T, method string, handler jsonrpc.Handler) (context.Context, *bridge.Service) {
	t.Helper()
	ctx, svc, _, _ := newOpsFixtureWithHost(t, method, handler)
	return ctx, svc
}

// newOpsFixtureWithHost is newOpsFixture that also returns the mock host and
// the daemon-side connection, for tests that inspect tray/notification calls
// or kill the daemon.
func newOpsFixtureWithHost(t *testing.T, method string, handler jsonrpc.Handler) (context.Context, *bridge.Service, *mockHost, *jsonrpc.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), opsTestTimeout)
	t.Cleanup(cancel)

	srvSide, cliSide := net.Pipe()
	serverConn := jsonrpc.New(srvSide)
	serverConn.Handle(method, handler)
	go func() { _ = serverConn.Serve(ctx) }()
	t.Cleanup(func() { _ = serverConn.Close() })

	cli := client.New(cliSide)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	host := &mockHost{focused: true}
	svc := bridge.New(bridge.LaunchFlags{SessionID: opsTestSessionID}, "test")
	bridge.BindShell(svc).AttachHost(host)
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion})

	if err := serverConn.Notify(ctx, protocol.NotifyEvent, protocol.Event{
		SessionID: opsTestSessionID,
		Seq:       1,
		Type:      protocol.EventInteractionRequest,
		Interaction: &protocol.InteractionPayload{
			InteractionID: opsTestInterID,
			Kind:          protocol.InteractionConfirm,
			ToolName:      "write_file",
		},
	}); err != nil {
		t.Fatalf("Notify(interaction_request): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for svc.PendingApprovalCount() != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := svc.PendingApprovalCount(); got != 1 {
		t.Fatalf("seeded PendingApprovalCount = %d, want 1", got)
	}
	return ctx, svc, host, serverConn
}

// replyWith returns a handler that answers with result, or with an RPC error
// carrying code when code is non-zero.
func replyWith(result any, code int) jsonrpc.Handler {
	return func(context.Context, json.RawMessage) (any, error) {
		if code != 0 {
			return nil, &jsonrpc.RPCError{Code: code, Message: "test failure"}
		}
		return result, nil
	}
}

func TestRespondInteractionClearsPendingOnlyWhenSettled(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		code        int
		wantErr     bool
		wantPending int
	}{
		{name: "accepted", code: 0, wantPending: 0},
		{name: "already resolved elsewhere", code: protocol.ErrCodeAlreadyResolved, wantErr: true, wantPending: 0},
		{name: "session gone", code: protocol.ErrCodeUnknownSession, wantErr: true, wantPending: 0},
		{name: "daemon failure keeps prompt retryable", code: jsonrpc.ErrInternal, wantErr: true, wantPending: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc := newOpsFixture(t, protocol.MethodInteractionRespond,
				replyWith(protocol.InteractionRespondResult{OK: true}, tc.code))
			err := svc.RespondInteraction(ctx, protocol.InteractionRespondParams{
				SessionID:     opsTestSessionID,
				InteractionID: opsTestInterID,
				Decision:      protocol.DecisionOnce,
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("RespondInteraction err = %v, wantErr %v", err, tc.wantErr)
			}
			if got := svc.PendingApprovalCount(); got != tc.wantPending {
				t.Fatalf("PendingApprovalCount = %d, want %d", got, tc.wantPending)
			}
		})
	}
}

func TestSessionCloseClearsApprovalsOnlyAfterClose(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		code        int
		wantErr     bool
		wantPending int
	}{
		{name: "closed", code: 0, wantPending: 0},
		{name: "already unknown", code: protocol.ErrCodeUnknownSession, wantErr: true, wantPending: 0},
		{name: "daemon failure keeps approvals", code: jsonrpc.ErrInternal, wantErr: true, wantPending: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc := newOpsFixture(t, protocol.MethodSessionClose,
				replyWith(protocol.OKResult{OK: true}, tc.code))
			err := svc.SessionClose(ctx, opsTestSessionID)
			if (err != nil) != tc.wantErr {
				t.Fatalf("SessionClose err = %v, wantErr %v", err, tc.wantErr)
			}
			if got := svc.PendingApprovalCount(); got != tc.wantPending {
				t.Fatalf("PendingApprovalCount = %d, want %d", got, tc.wantPending)
			}
		})
	}
}

func TestSessionDetachClearsApprovalsOnlyAfterDetach(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		code        int
		wantErr     bool
		wantPending int
	}{
		{name: "detached", code: 0, wantPending: 0},
		{name: "already unknown", code: protocol.ErrCodeUnknownSession, wantErr: true, wantPending: 0},
		{name: "daemon failure keeps approvals", code: jsonrpc.ErrInternal, wantErr: true, wantPending: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc := newOpsFixture(t, protocol.MethodSessionDetach,
				replyWith(protocol.OKResult{OK: true}, tc.code))
			err := svc.SessionDetach(ctx, opsTestSessionID)
			if (err != nil) != tc.wantErr {
				t.Fatalf("SessionDetach err = %v, wantErr %v", err, tc.wantErr)
			}
			if got := svc.PendingApprovalCount(); got != tc.wantPending {
				t.Fatalf("PendingApprovalCount = %d, want %d", got, tc.wantPending)
			}
		})
	}
}

func TestAttachAndSnapshotForgetUnknownSessionApprovals(t *testing.T) {
	t.Parallel()
	calls := []struct {
		name   string
		method string
		call   func(context.Context, *bridge.Service) error
	}{
		{
			name:   "attach",
			method: protocol.MethodSessionAttach,
			call: func(ctx context.Context, svc *bridge.Service) error {
				_, err := svc.SessionAttach(ctx, opsTestSessionID, 0)
				return err
			},
		},
		{
			name:   "snapshot",
			method: protocol.MethodSessionSnapshot,
			call: func(ctx context.Context, svc *bridge.Service) error {
				_, err := svc.SessionSnapshotOpts(ctx, opsTestSessionID, 0, true)
				return err
			},
		},
	}
	outcomes := []struct {
		name        string
		code        int
		wantPending int
	}{
		{name: "unknown session clears", code: protocol.ErrCodeUnknownSession, wantPending: 0},
		{name: "other failure keeps", code: jsonrpc.ErrInternal, wantPending: 1},
	}
	for _, c := range calls {
		for _, o := range outcomes {
			t.Run(c.name+"/"+o.name, func(t *testing.T) {
				t.Parallel()
				ctx, svc := newOpsFixture(t, c.method, replyWith(nil, o.code))
				if err := c.call(ctx, svc); err == nil {
					t.Fatalf("%s: want error for code %d", c.name, o.code)
				}
				if got := svc.PendingApprovalCount(); got != o.wantPending {
					t.Fatalf("PendingApprovalCount = %d, want %d", got, o.wantPending)
				}
			})
		}
	}
}

func TestClientDetachClearsApprovalsAndBadge(t *testing.T) {
	t.Parallel()

	assertCleared := func(t *testing.T, svc *bridge.Service, host *mockHost) {
		t.Helper()
		if got := svc.PendingApprovalCount(); got != 0 {
			t.Fatalf("PendingApprovalCount = %d, want 0 after connection loss", got)
		}
		host.mu.Lock()
		defer host.mu.Unlock()
		if !slices.Contains(host.removedNotifs, opsTestInterID) {
			t.Fatalf("removedNotifs = %v, want %q", host.removedNotifs, opsTestInterID)
		}
		if n := len(host.trayCounts); n == 0 || host.trayCounts[n-1] != 0 {
			t.Fatalf("trayCounts = %v, want final badge 0", host.trayCounts)
		}
	}

	t.Run("connection switch", func(t *testing.T) {
		t.Parallel()
		_, svc, host, _ := newOpsFixtureWithHost(t, protocol.MethodDaemonInfo,
			replyWith(protocol.DaemonDescriptor{Version: "test"}, 0))
		replacement, peer := net.Pipe()
		t.Cleanup(func() {
			_ = replacement.Close() // test teardown; close errors are irrelevant
			_ = peer.Close()
		})
		svc.AttachClientForTest(client.New(replacement), protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion})
		assertCleared(t, svc, host)
	})

	t.Run("daemon death", func(t *testing.T) {
		t.Parallel()
		ctx, svc, host, serverConn := newOpsFixtureWithHost(t, protocol.MethodDaemonInfo,
			replyWith(protocol.DaemonDescriptor{Version: "test"}, 0))
		errNoDaemon := errors.New("daemon down")
		svc.SetDialForTest(func(context.Context, client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
			return nil, nil, errNoDaemon
		}, nil)
		_ = serverConn.Close() // simulate the daemon dying; the close error is irrelevant here
		deadline := time.Now().Add(2 * time.Second)
		for {
			_, err := svc.EnsureClientForTest(ctx)
			if errors.Is(err, errNoDaemon) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("EnsureClientForTest err = %v, want redial failure after daemon death", err)
			}
			time.Sleep(5 * time.Millisecond)
		}
		assertCleared(t, svc, host)
	})
}

// pickerHost is a mockHost whose image chooser returns fixed results.
type pickerHost struct {
	mockHost
	paths []string
	err   error
}

func (p *pickerHost) PickImageFiles() ([]string, error) { return p.paths, p.err }

func TestPickPromptImagesSurfacesChooserErrors(t *testing.T) {
	t.Parallel()
	errChooser := errors.New("chooser unavailable")
	tests := []struct {
		name      string
		host      *pickerHost
		wantErrIs error
		wantNil   bool
	}{
		{name: "cancelled", host: &pickerHost{}, wantNil: true},
		{name: "chooser failure", host: &pickerHost{err: errChooser}, wantErrIs: errChooser, wantNil: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := bridge.New(bridge.LaunchFlags{}, "test")
			bridge.BindShell(svc).AttachHost(tc.host)
			blocks, err := svc.PickPromptImages()
			if tc.wantErrIs == nil && err != nil {
				t.Fatalf("PickPromptImages err = %v, want nil", err)
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("PickPromptImages err = %v, want wrapping %v", err, tc.wantErrIs)
			}
			if tc.wantNil && blocks != nil {
				t.Fatalf("PickPromptImages blocks = %v, want nil", blocks)
			}
		})
	}
}

func TestRemoteBridgePassthroughs(t *testing.T) {
	t.Parallel()
	ctx, svc := newOpsFixture(t, protocol.MethodRemoteList,
		replyWith(protocol.RemoteListResult{
			Hosts: []protocol.RemoteHostItem{{ID: "devbox", SSH: "dev@devbox", State: "ready"}},
		}, 0))
	res, err := svc.RemoteList(ctx)
	if err != nil {
		t.Fatalf("RemoteList: %v", err)
	}
	if len(res.Hosts) != 1 || res.Hosts[0].ID != "devbox" {
		t.Fatalf("RemoteList = %+v", res)
	}

	ctx2, svc2 := newOpsFixture(t, protocol.MethodProjectOpen,
		replyWith(protocol.ProjectRef{Root: "/home/dev/app", HostID: "devbox", Slug: "devbox-app"}, 0))
	proj, err := svc2.ProjectOpenWithHost(ctx2, "devbox", "/home/dev/app")
	if err != nil || proj.HostID != "devbox" {
		t.Fatalf("ProjectOpenWithHost = %+v, err=%v", proj, err)
	}
}

func TestSessionDeleteAndProjectForgetForwardParams(t *testing.T) {
	t.Parallel()
	gotDelete := make(chan protocol.SessionDeleteParams, 1)
	ctx, svc := newOpsFixture(t, protocol.MethodSessionDelete,
		func(_ context.Context, raw json.RawMessage) (any, error) {
			var p protocol.SessionDeleteParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			gotDelete <- p
			return protocol.OKResult{OK: true, Info: "deleted"}, nil
		})
	res, err := svc.SessionDelete(ctx, "devbox", "/home/dev/app", "abc-123")
	if err != nil || !res.OK {
		t.Fatalf("SessionDelete = %+v, err=%v", res, err)
	}
	want := protocol.SessionDeleteParams{Root: "/home/dev/app", HostID: "devbox", SessionID: "abc-123"}
	if got := <-gotDelete; got != want {
		t.Fatalf("SessionDelete params = %+v, want %+v", got, want)
	}

	ctx2, svc2 := newOpsFixture(t, protocol.MethodProjectForget,
		replyWith(protocol.OKResult{OK: true}, 0))
	res2, err := svc2.ProjectForget(ctx2, "", "/work/app")
	if err != nil || !res2.OK {
		t.Fatalf("ProjectForget = %+v, err=%v", res2, err)
	}

	ctx3, svc3 := newOpsFixture(t, protocol.MethodSessionDelete,
		replyWith(nil, protocol.ErrCodeSessionLive))
	_, err = svc3.SessionDelete(ctx3, "", "/work/app", "live-1")
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeSessionLive {
		t.Fatalf("SessionDelete live err = %v, want session_live", err)
	}
}

func TestAppCheckUpdateAndProvidersCuratePassthrough(t *testing.T) {
	t.Parallel()

	wantUpd := protocol.AppCheckUpdateResult{
		CurrentVersion:  "v0.29.7",
		LatestVersion:   "v0.30.0",
		UpdateAvailable: true,
		ReleaseURL:      "https://github.com/undeadindustries/sagittarius/releases/tag/v0.30.0",
	}
	ctx, svc := newOpsFixture(t, protocol.MethodAppCheckUpdate, replyWith(wantUpd, 0))
	gotUpd, err := svc.AppCheckUpdate(ctx)
	if err != nil {
		t.Fatalf("AppCheckUpdate: %v", err)
	}
	if *gotUpd != wantUpd {
		t.Fatalf("AppCheckUpdate = %+v, want %+v", *gotUpd, wantUpd)
	}

	wantCurate := protocol.ProvidersCurateResult{
		OK:           true,
		CoercedModel: "gpt-4o",
	}
	ctx2, svc2 := newOpsFixture(t, protocol.MethodProvidersCurate, replyWith(wantCurate, 0))
	gotCurate, err := svc2.ProvidersCurate(ctx2, protocol.ProvidersCurateParams{
		SessionID:  opsTestSessionID,
		ProviderID: "openrouter",
		Models:     []string{"gpt-4o"},
	})
	if err != nil {
		t.Fatalf("ProvidersCurate: %v", err)
	}
	if gotCurate.CoercedModel != "gpt-4o" || !gotCurate.OK {
		t.Fatalf("ProvidersCurate = %+v, want %+v", *gotCurate, wantCurate)
	}
}
