package bridge_test

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestServiceCloseClosesTrackedTemporarySessions(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()

		c1, c2 := net.Pipe()
		serverConn := jsonrpc.New(c1)

		var (
			mu       sync.Mutex
			nextSeq  int
			closedID []string
		)
		serverConn.Handle(protocol.MethodSessionNew, func(_ context.Context, raw json.RawMessage) (any, error) {
			var in protocol.SessionNewParams
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, err
			}
			mu.Lock()
			nextSeq++
			id := ""
			switch nextSeq {
			case 1:
				id = "temp-1"
			case 2:
				id = "temp-kept"
			default:
				id = "perm-1"
			}
			mu.Unlock()
			return protocol.SessionHandle{
				SessionID: id,
				Root:      in.Root,
				Mode:      "agent",
				Status:    protocol.StatusSnapshot{Mode: "agent", Temporary: in.Temporary},
			}, nil
		})
		serverConn.Handle(protocol.MethodSessionClose, func(_ context.Context, raw json.RawMessage) (any, error) {
			var in protocol.SessionIDParams
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, err
			}
			mu.Lock()
			closedID = append(closedID, in.SessionID)
			mu.Unlock()
			return map[string]bool{"ok": true}, nil
		})
		go func() { _ = serverConn.Serve(ctx) }()
		t.Cleanup(func() { _ = serverConn.Close() })

		cli := client.New(c2)
		go func() { _ = cli.Serve(ctx) }()
		t.Cleanup(func() { _ = cli.Close() })

		svc := bridge.New(bridge.LaunchFlags{}, "test")
		shell := bridge.BindShell(svc)
		shell.AttachHost(&mockHost{})
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		if _, err := svc.SessionNew(ctx, protocol.SessionNewParams{Root: "/repo", Temporary: true}); err != nil {
			t.Fatalf("SessionNew temp-1: %v", err)
		}
		if _, err := svc.SessionNew(ctx, protocol.SessionNewParams{Root: "/repo", Temporary: true}); err != nil {
			t.Fatalf("SessionNew temp-kept: %v", err)
		}
		if _, err := svc.SessionNew(ctx, protocol.SessionNewParams{Root: "/repo", Temporary: false}); err != nil {
			t.Fatalf("SessionNew perm-1: %v", err)
		}

		// Simulate /chat keep status event promoting temp-kept -> permanent.
		if err := serverConn.Notify(ctx, protocol.NotifyEvent, protocol.Event{
			SessionID: "temp-kept",
			Type:      protocol.EventStatus,
			Status:    &protocol.StatusSnapshot{Mode: "agent", Temporary: false},
		}); err != nil {
			t.Fatalf("Notify keep: %v", err)
		}
		synctest.Wait()

		if err := shell.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		mu.Lock()
		got := append([]string(nil), closedID...)
		mu.Unlock()
		if !slices.Equal(got, []string{"temp-1"}) {
			t.Fatalf("closed sessions on exit = %v, want [temp-1]", got)
		}
	})
}
