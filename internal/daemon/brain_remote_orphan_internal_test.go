package daemon

import (
	"context"
	"encoding/json"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func newFakeBrainPeer(t *testing.T, onClose func(sessionID string)) *brainRemotePeer {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	srv := jsonrpc.New(serverConn)
	srv.Handle(protocol.MethodSessionClose, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p protocol.SessionIDParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if onClose != nil {
			onClose(p.SessionID)
		}
		return protocol.OKResult{OK: true}, nil
	})
	go func() {
		_ = srv.Serve(context.Background())
	}()

	cli := client.New(clientConn)
	go func() {
		_ = cli.Serve(context.Background())
	}()
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
	})
	return &brainRemotePeer{
		hostID: "spark1",
		cli:    cli,
	}
}

func newDummySubConn(t *testing.T) *jsonrpc.Conn {
	t.Helper()
	a, b := net.Pipe()
	// Drain writes so subscriber pumps never block.
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := b.Read(buf); err != nil {
				return
			}
		}
	}()
	c := jsonrpc.New(a)
	t.Cleanup(func() {
		_ = c.Close()
		_ = b.Close()
	})
	return c
}

func TestProxiedRemoteSessionOrphanTimer(t *testing.T) {
	t.Parallel()

	ws, err := storage.NewRemoteWorkspace("spark1", "/home/rob/proj")
	if err != nil {
		t.Fatalf("NewRemoteWorkspace: %v", err)
	}

	t.Run("temporary_closes_remote_after_detach_grace", func(t *testing.T) {
		t.Parallel()
		closedRemote := make(chan string, 1)
		deadLocal := make(chan string, 1)
		peer := newFakeBrainPeer(t, func(sid string) { closedRemote <- sid })

		ps := newProxiedRemoteSession(
			peer,
			protocol.SessionHandle{
				SessionID: "br-temp-1",
				Root:      ws.Root,
				Status:    protocol.StatusSnapshot{Temporary: true},
			},
			ws, 64, 64*1024, 16, 0, 30*time.Millisecond,
			func(id string) { deadLocal <- id },
		)
		defer func() { _ = ps.closeLocal() }()

		subConn := newDummySubConn(t)
		ps.Attach(subConn, 0)
		ps.Detach(subConn)

		select {
		case got := <-closedRemote:
			if got != "br-temp-1" {
				t.Fatalf("remote closed %q, want br-temp-1", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for remote SessionClose on orphaned temp session")
		}
		select {
		case got := <-deadLocal:
			if got != "br-temp-1" {
				t.Fatalf("onSessionDead %q, want br-temp-1", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for onSessionDead")
		}
		if !ps.isClosed() {
			t.Fatal("expected proxiedRemoteSession to be closed locally")
		}
	})

	t.Run("reattach_within_grace_cancels_orphan_close", func(t *testing.T) {
		t.Parallel()
		var closes atomic.Int32
		peer := newFakeBrainPeer(t, func(string) { closes.Add(1) })

		ps := newProxiedRemoteSession(
			peer,
			protocol.SessionHandle{
				SessionID: "br-temp-reattach",
				Root:      ws.Root,
				Status:    protocol.StatusSnapshot{Temporary: true},
			},
			ws, 64, 64*1024, 16, 0, 80*time.Millisecond,
			nil,
		)
		defer func() { _ = ps.closeLocal() }()

		c1 := newDummySubConn(t)
		c2 := newDummySubConn(t)
		ps.Attach(c1, 0)
		ps.Detach(c1)
		time.Sleep(15 * time.Millisecond)
		ps.Attach(c2, 0)

		time.Sleep(150 * time.Millisecond)
		if n := closes.Load(); n != 0 {
			t.Fatalf("remote SessionClose called %d times after reattach, want 0", n)
		}
	})

	t.Run("non_temporary_never_arms_orphan_timer", func(t *testing.T) {
		t.Parallel()
		var closes atomic.Int32
		peer := newFakeBrainPeer(t, func(string) { closes.Add(1) })

		ps := newProxiedRemoteSession(
			peer,
			protocol.SessionHandle{
				SessionID: "br-perm-1",
				Root:      ws.Root,
				Status:    protocol.StatusSnapshot{Temporary: false},
			},
			ws, 64, 64*1024, 16, 0, 30*time.Millisecond,
			nil,
		)
		defer func() { _ = ps.closeLocal() }()

		c1 := newDummySubConn(t)
		ps.Attach(c1, 0)
		ps.Detach(c1)

		time.Sleep(100 * time.Millisecond)
		if n := closes.Load(); n != 0 {
			t.Fatalf("remote SessionClose called %d times for permanent session, want 0", n)
		}
	})

	t.Run("remote_chat_keep_cancels_orphan_close", func(t *testing.T) {
		t.Parallel()
		var closes atomic.Int32
		peer := newFakeBrainPeer(t, func(string) { closes.Add(1) })

		ps := newProxiedRemoteSession(
			peer,
			protocol.SessionHandle{
				SessionID: "br-temp-keep",
				Root:      ws.Root,
				Status:    protocol.StatusSnapshot{Temporary: true},
			},
			ws, 64, 64*1024, 16, 0, 80*time.Millisecond,
			nil,
		)
		defer func() { _ = ps.closeLocal() }()

		c1 := newDummySubConn(t)
		ps.Attach(c1, 0)
		ps.Detach(c1)

		// Simulate remote /chat keep emitting a status update with Temporary=false.
		ps.onRemoteEvent(protocol.Event{
			SessionID: "br-temp-keep",
			Type:      protocol.EventStatus,
			Status:    &protocol.StatusSnapshot{Temporary: false},
		})

		time.Sleep(150 * time.Millisecond)
		if n := closes.Load(); n != 0 {
			t.Fatalf("remote SessionClose called %d times after /chat keep, want 0", n)
		}
	})
}
