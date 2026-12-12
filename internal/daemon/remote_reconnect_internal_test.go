package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type stubRemoteConnector struct {
	fn func(ctx context.Context) error
}

func (s stubRemoteConnector) EnsureConnected(ctx context.Context) error {
	return s.fn(ctx)
}

func TestManagedSessionEnsureRemoteConnectedBeforeTurn(t *testing.T) {
	t.Parallel()

	ws, err := storage.NewRemoteWorkspace("gpu-box", "/srv/project")
	if err != nil {
		t.Fatalf("NewRemoteWorkspace: %v", err)
	}

	t.Run("unreachable_emits_cannot_reach_and_skips_model", func(t *testing.T) {
		t.Parallel()
		ms := newManagedSession(sessionParams{
			handleID:        "sess-remote-down",
			eng:             &engine.Session{SessionID: "sess-remote-down", Root: ws.Root, Workspace: ws},
			app:             agent.NewApp(agent.AppConfig{}),
			hostState:       "down",
			remoteHostLabel: "GPU Server",
			remoteConn: stubRemoteConnector{fn: func(context.Context) error {
				return errors.New("connection refused")
			}},
			parentCtx:     context.Background(),
			ringMaxEvents: 32,
			ringMaxBytes:  64 * 1024,
			subQueueCap:   16,
		})
		t.Cleanup(func() { _ = ms.Close("test") })

		var startCalled atomic.Bool
		turnDone := make(chan struct{})
		ms.onTurnEnd = func() { close(turnDone) }

		ms.opMu.Lock()
		_, err := ms.startTurnOpLocked(func(context.Context) (<-chan ui.StreamEvent, error) {
			startCalled.Store(true)
			ch := make(chan ui.StreamEvent)
			close(ch)
			return ch, nil
		})
		ms.opMu.Unlock()
		if err != nil {
			t.Fatalf("startTurnOpLocked: %v", err)
		}

		select {
		case <-turnDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for turn to finish")
		}

		if startCalled.Load() {
			t.Fatal("turn start callback must not run when SSH host is unreachable")
		}
		events, _, _ := ms.ring.ReplayAfter(0)
		var errText string
		var sawDone bool
		for _, ev := range events {
			if ev.Type == protocol.EventError {
				errText = ev.Text
			}
			if ev.Type == protocol.EventTurnDone {
				sawDone = true
			}
		}
		if !sawDone {
			t.Fatal("expected EventTurnDone after failed reconnect")
		}
		if !strings.Contains(errText, "Cannot reach GPU Server") || !strings.Contains(errText, "connection refused") {
			t.Fatalf("error event text = %q, want Cannot reach GPU Server with cause", errText)
		}
	})

	t.Run("reconnect_success_runs_turn", func(t *testing.T) {
		t.Parallel()
		var connCalls atomic.Int32
		ms := newManagedSession(sessionParams{
			handleID:        "sess-remote-ok",
			eng:             &engine.Session{SessionID: "sess-remote-ok", Root: ws.Root, Workspace: ws},
			app:             agent.NewApp(agent.AppConfig{}),
			hostState:       "reconnecting",
			remoteHostLabel: "GPU Server",
			remoteConn: stubRemoteConnector{fn: func(context.Context) error {
				connCalls.Add(1)
				return nil
			}},
			parentCtx:     context.Background(),
			ringMaxEvents: 32,
			ringMaxBytes:  64 * 1024,
			subQueueCap:   16,
		})
		t.Cleanup(func() { _ = ms.Close("test") })

		var startCalled atomic.Bool
		turnDone := make(chan struct{})
		ms.onTurnEnd = func() { close(turnDone) }

		ms.opMu.Lock()
		_, err := ms.startTurnOpLocked(func(context.Context) (<-chan ui.StreamEvent, error) {
			startCalled.Store(true)
			ch := make(chan ui.StreamEvent, 1)
			ch <- ui.StreamEvent{Type: ui.StreamTextDelta, Text: "reconnected ok"}
			close(ch)
			return ch, nil
		})
		ms.opMu.Unlock()
		if err != nil {
			t.Fatalf("startTurnOpLocked: %v", err)
		}

		select {
		case <-turnDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for turn to finish")
		}

		if connCalls.Load() != 1 || !startCalled.Load() {
			t.Fatalf("connCalls=%d startCalled=%v, want 1 and true", connCalls.Load(), startCalled.Load())
		}
		events, _, _ := ms.ring.ReplayAfter(0)
		var gotText string
		for _, ev := range events {
			if ev.Type == protocol.EventText {
				gotText += ev.Text
			}
			if ev.Type == protocol.EventError {
				t.Fatalf("unexpected error event: %q", ev.Text)
			}
		}
		if gotText != "reconnected ok" {
			t.Fatalf("streamed text = %q, want %q", gotText, "reconnected ok")
		}
	})

	t.Run("user_cancel_during_reconnect_emits_no_error", func(t *testing.T) {
		t.Parallel()
		entered := make(chan struct{})
		ms := newManagedSession(sessionParams{
			handleID:        "sess-remote-cancel",
			eng:             &engine.Session{SessionID: "sess-remote-cancel", Root: ws.Root, Workspace: ws},
			app:             agent.NewApp(agent.AppConfig{}),
			hostState:       "reconnecting",
			remoteHostLabel: "GPU Server",
			remoteConn: stubRemoteConnector{fn: func(ctx context.Context) error {
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			}},
			parentCtx:     context.Background(),
			ringMaxEvents: 32,
			ringMaxBytes:  64 * 1024,
			subQueueCap:   16,
		})
		t.Cleanup(func() { _ = ms.Close("test") })

		turnDone := make(chan struct{})
		ms.onTurnEnd = func() { close(turnDone) }

		ms.opMu.Lock()
		turnID, err := ms.startTurnOpLocked(func(context.Context) (<-chan ui.StreamEvent, error) {
			t.Error("start callback should not run after cancel")
			ch := make(chan ui.StreamEvent)
			close(ch)
			return ch, nil
		})
		ms.opMu.Unlock()
		if err != nil {
			t.Fatalf("startTurnOpLocked: %v", err)
		}

		<-entered
		ms.CancelTurn(turnID)

		select {
		case <-turnDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for canceled reconnect turn")
		}

		events, _, _ := ms.ring.ReplayAfter(0)
		for _, ev := range events {
			if ev.Type == protocol.EventError {
				t.Fatalf("user cancel during reconnect emitted unexpected error: %q", ev.Text)
			}
		}
	})
}

func TestProxiedRemoteSessionRebindPeerResetsSeqAfterRemoteRestart(t *testing.T) {
	t.Parallel()

	ws, err := storage.NewRemoteWorkspace("devbox", "/srv/project")
	if err != nil {
		t.Fatalf("NewRemoteWorkspace: %v", err)
	}

	makeAttachPeer := func(t *testing.T, onAttach func(afterSeq uint64)) *brainRemotePeer {
		t.Helper()
		serverConn, clientConn := net.Pipe()
		srv := jsonrpc.New(serverConn)
		srv.Handle(protocol.MethodSessionAttach, func(_ context.Context, raw json.RawMessage) (any, error) {
			var p protocol.SessionAttachParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if onAttach != nil {
				onAttach(p.AfterSeq)
			}
			return protocol.SessionAttachResult{
				Session: protocol.SessionHandle{SessionID: p.SessionID, Root: ws.Root},
			}, nil
		})
		go func() { _ = srv.Serve(context.Background()) }()

		cli := client.New(clientConn)
		go func() { _ = cli.Serve(context.Background()) }()
		ready := make(chan struct{})
		close(ready)
		t.Cleanup(func() {
			_ = cli.Close()
			_ = srv.Close()
		})
		return &brainRemotePeer{hostID: "devbox", ready: ready, cli: cli}
	}

	peer1 := makeAttachPeer(t, nil)
	ps := newProxiedRemoteSession(
		peer1,
		protocol.SessionHandle{SessionID: "br-rebind-1", Root: ws.Root},
		ws, 64, 64*1024, 16, 0, time.Minute, nil,
	)
	t.Cleanup(func() { _ = ps.closeLocal() })

	// Simulate receiving event seq 12 before disconnect.
	ps.onRemoteEvent(protocol.Event{Seq: 12, Type: protocol.EventText, Text: "before"})

	// 1. Same remote daemon still alive (LatestSeq=15 >= 12): re-attach replays from seq 12.
	var gotAfterSame uint64
	peer2 := makeAttachPeer(t, func(afterSeq uint64) { gotAfterSame = afterSeq })
	if err := ps.rebindPeer(context.Background(), peer2, &protocol.SessionHandle{
		SessionID: "br-rebind-1",
		LatestSeq: 15,
	}); err != nil {
		t.Fatalf("rebindPeer(same daemon): %v", err)
	}
	if gotAfterSame != 12 {
		t.Fatalf("afterSeq on same-daemon reconnect = %d, want 12", gotAfterSame)
	}
	if ps.currentPeer() != peer2 {
		t.Fatal("rebindPeer did not switch to peer2")
	}

	// 2. Remote server rebooted (fresh daemon LatestSeq=0 < 12): re-attach resets cursor to 0.
	var gotAfterReboot uint64 = 999
	peer3 := makeAttachPeer(t, func(afterSeq uint64) { gotAfterReboot = afterSeq })
	if err := ps.rebindPeer(context.Background(), peer3, &protocol.SessionHandle{
		SessionID: "br-rebind-1",
		LatestSeq: 0,
	}); err != nil {
		t.Fatalf("rebindPeer(rebooted daemon): %v", err)
	}
	if gotAfterReboot != 0 {
		t.Fatalf("afterSeq after remote reboot = %d, want 0", gotAfterReboot)
	}
	if ps.currentPeer() != peer3 {
		t.Fatal("rebindPeer did not switch to peer3")
	}
}
