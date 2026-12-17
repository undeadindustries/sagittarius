package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/termservice"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type brainTermKey struct {
	hostID string
	termID string
}

type brainTermOwned struct {
	hostID string
	root   string
	termID string
}

// brainTermOrphan is one armed orphan-grace timer for a brain-remote terminal.
type brainTermOrphan struct {
	gen   uint64
	root  string
	timer *time.Timer
}

// brainTermOrphans tracks brain-remote terminals whose last local owner has
// disconnected. All fields are guarded by Server.mu. Each timer carries a
// generation so a timer that fires after being cancelled or re-armed is a
// no-op.
type brainTermOrphans struct {
	seq     uint64
	entries map[brainTermKey]brainTermOrphan
	// grace overrides brainTermOrphanGrace (tests only; zero = default).
	grace time.Duration
	// expire overrides the remote TerminalKill on expiry (tests only).
	expire func(brainTermOwned)
}

// Brain-remote terminal tuning.
const (
	brainTermSubQueueCap = 256
	// brainTermAckTimeout bounds each compensating TerminalAck RPC sent to the
	// remote daemon for output this brain dropped or never delivered.
	brainTermAckTimeout = 2 * time.Second
	// brainTermOrphanGrace mirrors termservice.DefaultOrphanGrace: a
	// brain-remote terminal whose last local owner disconnected is killed on
	// the remote after this grace unless a client re-attaches. The remote
	// daemon cannot reap it itself because the brain's peer connection (its
	// owner there) stays alive.
	brainTermOrphanGrace = 60 * time.Second
	// brainTermKillTimeout bounds the remote TerminalKill sent when a
	// brain-remote orphan timer expires.
	brainTermKillTimeout = 2 * time.Second
)

// brainTermAckFunc credits n bytes back to the remote daemon's flow-control
// window for one terminal. It is a field so tests can observe credit without a
// live peer.
type brainTermAckFunc func(ctx context.Context, n int)

// brainTermSub decouples peer.cli's single FIFO notification loop from slow or
// stalled local client connections via a bounded per-subscriber pump goroutine.
//
// Output chunks may be dropped when the queue is full, but every dropped or
// undelivered byte is acknowledged to the remote daemon so its credit window
// never leaks shut, and a terminal_exit event is never dropped.
type brainTermSub struct {
	conn   *jsonrpc.Conn
	peer   *brainRemotePeer
	root   string
	termID string
	ch     chan protocol.Event
	stopCh chan struct{}
	ack    brainTermAckFunc
	ctx    context.Context

	mu     sync.Mutex
	closed bool
	// pendingExit holds a terminal_exit event that arrived while the queue
	// was full; the pump emits it after draining the closed channel.
	pendingExit *protocol.Event
	// unackedBytes counts dropped/undelivered output awaiting a compensating
	// TerminalAck; ackInFlight ensures a single flusher goroutine.
	unackedBytes int
	ackInFlight  bool
}

func newBrainTermSub(ctx context.Context, conn *jsonrpc.Conn, peer *brainRemotePeer, root, termID string) *brainTermSub {
	sub := newBrainTermSubWithAck(ctx, conn, root, termID, peerTerminalAck(peer, root, termID))
	sub.peer = peer
	return sub
}

// newBrainTermSubWithAck builds a subscriber with an explicit ack function and
// starts its pump; newBrainTermSub wires the ack to the remote peer.
func newBrainTermSubWithAck(ctx context.Context, conn *jsonrpc.Conn, root, termID string, ack brainTermAckFunc) *brainTermSub {
	sub := &brainTermSub{
		conn:   conn,
		root:   root,
		termID: termID,
		ch:     make(chan protocol.Event, brainTermSubQueueCap),
		stopCh: make(chan struct{}),
		ack:    ack,
		ctx:    ctx,
	}
	go sub.pump(ctx)
	return sub
}

// peerTerminalAck returns an ack function that forwards credit to the remote
// daemon over peer.cli.
func peerTerminalAck(peer *brainRemotePeer, root, termID string) brainTermAckFunc {
	return func(ctx context.Context, n int) {
		if peer == nil || peer.cli == nil || n <= 0 {
			return
		}
		ackCtx, cancel := context.WithTimeout(ctx, brainTermAckTimeout)
		defer cancel()
		if _, err := peer.cli.TerminalAck(ackCtx, protocol.TerminalAckParams{
			Ref:    protocol.FSRef{Root: root},
			TermID: termID,
			Bytes:  n,
		}); err != nil {
			slog.Debug("daemon: brain terminal compensating ack failed", "termId", termID, "bytes", n, "error", err)
		}
	}
}

func (sub *brainTermSub) pump(ctx context.Context) {
	for {
		select {
		case <-sub.stopCh:
			sub.creditUndelivered()
			return
		case <-ctx.Done():
			return
		case ev, ok := <-sub.ch:
			if !ok {
				sub.mu.Lock()
				exit := sub.pendingExit
				sub.pendingExit = nil
				sub.mu.Unlock()
				if exit != nil {
					sub.notify(ctx, *exit)
				}
				return
			}
			// select picks randomly among ready cases, so re-check stop
			// before delivering: after closeImmediate nothing more may reach
			// the client, and this event's bytes must be credited instead.
			select {
			case <-sub.stopCh:
				sub.addUnacked(outputBytes(ev))
				sub.creditUndelivered()
				return
			default:
			}
			sub.notify(ctx, ev)
		}
	}
}

// outputBytes returns the flow-control byte count of ev (zero for non-output
// events).
func outputBytes(ev protocol.Event) int {
	if ev.Type != protocol.EventTerminalOutput {
		return 0
	}
	return len(ev.TermData)
}

// notify forwards one event to the local client. A failed send means the
// connection is closing; its teardown path detaches the subscriber.
func (sub *brainTermSub) notify(ctx context.Context, ev protocol.Event) {
	if err := sub.conn.Notify(ctx, protocol.NotifyEvent, ev); err != nil {
		slog.Debug("daemon: brain terminal notify failed", "termId", ev.TermID, "error", err)
	}
}

// creditUndelivered drains events still queued after closeImmediate and
// credits their output bytes back to the remote, since the local client will
// never see (and so never ack) them.
func (sub *brainTermSub) creditUndelivered() {
	n := 0
	for {
		select {
		case ev := <-sub.ch:
			n += outputBytes(ev)
		default:
			sub.addUnacked(n)
			return
		}
	}
}

// addUnacked records n bytes the local client will never ack and starts a
// single flusher goroutine, so the RPC never runs on peer.cli's notification
// loop or under sub.mu.
func (sub *brainTermSub) addUnacked(n int) {
	if n <= 0 || sub.ack == nil {
		return
	}
	sub.mu.Lock()
	sub.unackedBytes += n
	start := !sub.ackInFlight
	sub.ackInFlight = true
	sub.mu.Unlock()
	if start {
		go sub.flushUnacked()
	}
}

func (sub *brainTermSub) flushUnacked() {
	for {
		sub.mu.Lock()
		n := sub.unackedBytes
		sub.unackedBytes = 0
		if n == 0 || sub.ctx.Err() != nil {
			sub.ackInFlight = false
			sub.mu.Unlock()
			return
		}
		sub.mu.Unlock()
		sub.ack(sub.ctx, n)
	}
}

// enqueue hands ev to the pump without blocking peer.cli's notification loop.
// When the queue is full an output chunk is dropped (and its bytes credited
// back to the remote), while an exit event is parked in pendingExit.
func (sub *brainTermSub) enqueue(ev protocol.Event) {
	sub.mu.Lock()
	if sub.closed {
		sub.mu.Unlock()
		return
	}
	dropped := 0
	select {
	case sub.ch <- ev:
	default:
		if ev.Type == protocol.EventTerminalExit {
			exit := ev
			sub.pendingExit = &exit
		} else {
			dropped = outputBytes(ev)
		}
	}
	sub.mu.Unlock()
	sub.addUnacked(dropped)
}

// closeAfterDrain closes the event queue so queued chunks (including a final
// terminal_exit event) flush in FIFO order before the pump goroutine exits.
func (sub *brainTermSub) closeAfterDrain() {
	sub.mu.Lock()
	if !sub.closed {
		sub.closed = true
		close(sub.ch)
	}
	sub.mu.Unlock()
}

// closeImmediate stops the pump without waiting for queued events to flush.
func (sub *brainTermSub) closeImmediate() {
	sub.mu.Lock()
	if !sub.closed {
		sub.closed = true
		close(sub.stopCh)
	}
	sub.mu.Unlock()
}

func (s *Server) registerTerminalHandlers(conn *jsonrpc.Conn, connID string) {
	s.registerGuarded(conn, protocol.MethodTerminalCreate, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalCreate(ctx, connID, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalList, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalList(ctx, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalAttach, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalAttach(ctx, conn, connID, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalDetach, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalDetach(ctx, conn, connID, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalWrite, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalWrite(ctx, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalResize, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalResize(ctx, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalRename, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalRename(ctx, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalAck, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalAck(ctx, connID, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalKill, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleTerminalKill(ctx, conn, connID, raw)
	})
	s.registerGuarded(conn, protocol.MethodTerminalKillClient, func(ctx context.Context, _ json.RawMessage) (any, error) {
		return s.handleTerminalKillClient(ctx, conn, connID)
	})
}

func (s *Server) handleTerminalCreate(ctx context.Context, connID string, raw json.RawMessage) (any, error) {
	var in protocol.TerminalCreateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		fwd := in
		fwd.Ref = protocol.FSRef{Root: ws.Root}
		res, cErr := peer.cli.TerminalCreate(ctx, fwd)
		if cErr != nil {
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		res.Terminal.HostID = ws.HostID
		s.trackConnBrainTerminal(connID, ws.HostID, ws.Root, res.Terminal.ID)
		return *res, nil
	}

	host, releaseHost, hostDone, err := s.openTerminalHost(ctx, ws, prof)
	if err != nil {
		return nil, err
	}
	info, err := s.termMgr.Create(ctx, termservice.CreateSpec{
		WorkspaceKey: ws.Key(),
		HostID:       ws.HostID,
		Root:         ws.Root,
		CwdRel:       in.Cwd,
		Title:        in.Title,
		Rows:         in.Rows,
		Cols:         in.Cols,
		Host:         host,
		ReleaseHost:  releaseHost,
		HostDone:     hostDone,
		OwnerConnID:  connID,
	})
	if err != nil {
		return nil, mapTermServiceErr(err)
	}
	return protocol.TerminalCreateResult{Terminal: termInfoToProtocol(info)}, nil
}

func (s *Server) handleTerminalList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.TerminalListParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		res, cErr := peer.cli.TerminalList(ctx, protocol.TerminalListParams{Ref: protocol.FSRef{Root: ws.Root}})
		if cErr != nil {
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		for i := range res.Terminals {
			res.Terminals[i].HostID = ws.HostID
		}
		return *res, nil
	}

	list := s.termMgr.List(ws.Key())
	out := make([]protocol.TerminalInfo, 0, len(list))
	for _, info := range list {
		out = append(out, termInfoToProtocol(info))
	}
	return protocol.TerminalListResult{Terminals: out}, nil
}

func (s *Server) handleTerminalAttach(ctx context.Context, conn *jsonrpc.Conn, connID string, raw json.RawMessage) (any, error) {
	var in protocol.TerminalAttachParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	termID := strings.TrimSpace(in.TermID)
	if termID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "termId is required"}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		// Subscribe before calling Attach so no live chunk arriving immediately
		// after the remote Attach response is dropped before registration.
		s.addBrainTerminalSub(ws.HostID, ws.Root, termID, peer, conn)
		fwd := in
		fwd.Ref = protocol.FSRef{Root: ws.Root}
		res, cErr := peer.cli.TerminalAttach(ctx, fwd)
		if cErr != nil {
			s.removeBrainTerminalSub(ws.HostID, termID, conn)
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		if !res.Terminal.Running {
			s.removeBrainTerminalSub(ws.HostID, termID, conn)
		} else {
			// An attaching client co-owns the terminal so its disconnect arms
			// (and its re-attach cancels) the brain-side orphan timer.
			s.trackConnBrainTerminal(connID, ws.HostID, ws.Root, termID)
		}
		res.Terminal.HostID = ws.HostID
		return *res, nil
	}

	subID := terminalSubID(connID, termID)
	res, err := s.termMgr.Attach(
		ws.Key(),
		termID,
		connID,
		subID,
		in.Rows,
		in.Cols,
		func(tid string, data []byte) {
			_ = conn.Notify(s.bgCtx, protocol.NotifyEvent, protocol.Event{
				Type:     protocol.EventTerminalOutput,
				HostID:   ws.HostID,
				Root:     ws.Root,
				TermID:   tid,
				TermData: data,
			})
		},
		func(info termservice.Info) {
			_ = conn.Notify(s.bgCtx, protocol.NotifyEvent, protocol.Event{
				Type:     protocol.EventTerminalExit,
				HostID:   info.HostID,
				Root:     info.Root,
				TermID:   info.ID,
				ExitCode: info.ExitCode,
				Text:     info.ExitReason,
			})
		},
	)
	if err != nil {
		return nil, mapTermServiceErr(err)
	}
	return protocol.TerminalAttachResult{
		Terminal: termInfoToProtocol(res.Info),
		Replay:   res.Replay,
	}, nil
}

func (s *Server) handleTerminalDetach(ctx context.Context, conn *jsonrpc.Conn, connID string, raw json.RawMessage) (any, error) {
	var in protocol.TerminalIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	termID := strings.TrimSpace(in.TermID)
	if termID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "termId is required"}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		lastLocal := s.removeBrainTerminalSub(ws.HostID, termID, conn)
		if lastLocal {
			if peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof); bErr == nil {
				_, _ = peer.cli.TerminalDetach(ctx, protocol.TerminalIDParams{
					Ref:    protocol.FSRef{Root: ws.Root},
					TermID: termID,
				})
			}
		}
		return protocol.OKResult{OK: true}, nil
	}

	if err := s.termMgr.Detach(ws.Key(), termID, terminalSubID(connID, termID)); err != nil {
		if errors.Is(err, termservice.ErrNotFound) {
			return protocol.OKResult{OK: true}, nil
		}
		return nil, mapTermServiceErr(err)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleTerminalWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.TerminalWriteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	termID := strings.TrimSpace(in.TermID)
	if termID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "termId is required"}
	}
	if len(in.Data) > protocol.MaxTerminalWriteBytes {
		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("terminal input exceeds %d bytes", protocol.MaxTerminalWriteBytes),
		}
	}
	if wsFast, fastErr := s.resolveWorkspaceArg(in.Ref.HostID, in.Ref.Root, "ref.root"); fastErr == nil && s.termMgr.HasTerminal(wsFast.Key(), termID) {
		if err := s.termMgr.Write(wsFast.Key(), termID, in.Data); err != nil {
			return nil, mapTermServiceErr(err)
		}
		return protocol.OKResult{OK: true}, nil
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		fwd := in
		fwd.Ref = protocol.FSRef{Root: ws.Root}
		res, cErr := peer.cli.TerminalWrite(ctx, fwd)
		if cErr != nil {
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		return *res, nil
	}

	if err := s.termMgr.Write(ws.Key(), termID, in.Data); err != nil {
		return nil, mapTermServiceErr(err)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleTerminalResize(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.TerminalResizeParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	termID := strings.TrimSpace(in.TermID)
	if termID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "termId is required"}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		fwd := in
		fwd.Ref = protocol.FSRef{Root: ws.Root}
		res, cErr := peer.cli.TerminalResize(ctx, fwd)
		if cErr != nil {
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		return *res, nil
	}

	if err := s.termMgr.Resize(ws.Key(), termID, in.Rows, in.Cols); err != nil {
		return nil, mapTermServiceErr(err)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleTerminalRename(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.TerminalRenameParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	termID := strings.TrimSpace(in.TermID)
	if termID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "termId is required"}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		fwd := in
		fwd.Ref = protocol.FSRef{Root: ws.Root}
		res, cErr := peer.cli.TerminalRename(ctx, fwd)
		if cErr != nil {
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		res.HostID = ws.HostID
		return *res, nil
	}

	info, err := s.termMgr.Rename(ws.Key(), termID, in.Title)
	if err != nil {
		return nil, mapTermServiceErr(err)
	}
	return termInfoToProtocol(info), nil
}

func (s *Server) handleTerminalAck(ctx context.Context, connID string, raw json.RawMessage) (any, error) {
	var in protocol.TerminalAckParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	termID := strings.TrimSpace(in.TermID)
	if termID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "termId is required"}
	}
	if wsFast, fastErr := s.resolveWorkspaceArg(in.Ref.HostID, in.Ref.Root, "ref.root"); fastErr == nil && s.termMgr.HasTerminal(wsFast.Key(), termID) {
		if err := s.termMgr.Ack(wsFast.Key(), termID, terminalSubID(connID, termID), in.Bytes); err != nil {
			if errors.Is(err, termservice.ErrNotFound) {
				return protocol.OKResult{OK: true}, nil
			}
			return nil, mapTermServiceErr(err)
		}
		return protocol.OKResult{OK: true}, nil
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		fwd := in
		fwd.Ref = protocol.FSRef{Root: ws.Root}
		res, cErr := peer.cli.TerminalAck(ctx, fwd)
		if cErr != nil {
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		return *res, nil
	}

	if err := s.termMgr.Ack(ws.Key(), termID, terminalSubID(connID, termID), in.Bytes); err != nil {
		if errors.Is(err, termservice.ErrNotFound) {
			return protocol.OKResult{OK: true}, nil
		}
		return nil, mapTermServiceErr(err)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleTerminalKill(ctx context.Context, conn *jsonrpc.Conn, connID string, raw json.RawMessage) (any, error) {
	var in protocol.TerminalIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	termID := strings.TrimSpace(in.TermID)
	if termID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "termId is required"}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		s.removeBrainTerminalSub(ws.HostID, termID, conn)
		s.untrackConnBrainTerminal(connID, ws.HostID, termID)
		peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
		if bErr != nil {
			return nil, bErr
		}
		res, cErr := peer.cli.TerminalKill(ctx, protocol.TerminalIDParams{
			Ref:    protocol.FSRef{Root: ws.Root},
			TermID: termID,
		})
		if cErr != nil {
			return nil, mapBrainRemoteTerminalErr(ws.HostID, cErr)
		}
		return *res, nil
	}

	if err := s.termMgr.Kill(ws.Key(), termID); err != nil {
		if errors.Is(err, termservice.ErrNotFound) {
			return protocol.OKResult{OK: true}, nil
		}
		return nil, mapTermServiceErr(err)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleTerminalKillClient(ctx context.Context, conn *jsonrpc.Conn, connID string) (any, error) {
	s.termMgr.KillConn(connID)
	owned := s.takeConnBrainTerminals(connID, conn)
	for _, bt := range owned {
		prof, resolvedID, err := s.lookupRemoteProfile(bt.hostID)
		if err != nil || !prof.BrainRemote.Enabled {
			continue
		}
		peer, pErr := s.getBrainPeer(ctx, resolvedID, prof)
		if pErr != nil {
			continue
		}
		killCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, _ = peer.cli.TerminalKill(killCtx, protocol.TerminalIDParams{
			Ref:    protocol.FSRef{Root: bt.root},
			TermID: bt.termID,
		})
		cancel()
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) detachConnFromAllTerminals(conn *jsonrpc.Conn, connID string) {
	if s.termMgr != nil {
		s.termMgr.DetachConn(connID)
	}
	released := s.releaseConnBrainTerminals(connID)
	orphaned := s.removeAllBrainTerminalSubsForConn(conn)
	s.armBrainTermOrphans(released)
	if len(orphaned) == 0 {
		return
	}
	s.spawnBackground(func(bgCtx context.Context) {
		for _, bt := range orphaned {
			prof, resolvedID, err := s.lookupRemoteProfile(bt.hostID)
			if err != nil || !prof.BrainRemote.Enabled {
				continue
			}
			peer := s.existingBrainPeer(resolvedID)
			if peer == nil {
				continue
			}
			dCtx, cancel := context.WithTimeout(bgCtx, 2*time.Second)
			_, _ = peer.cli.TerminalDetach(dCtx, protocol.TerminalIDParams{
				Ref:    protocol.FSRef{Root: bt.root},
				TermID: bt.termID,
			})
			cancel()
		}
	})
}

func (s *Server) resolveTerminalWorkspace(ref protocol.FSRef) (storage.Workspace, config.RemoteHostProfile, bool, error) {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return storage.Workspace{}, config.RemoteHostProfile{}, false, err
	}
	if !ws.IsRemote() {
		if err := s.requireAuthorizedWorkspace(ws); err != nil {
			return storage.Workspace{}, config.RemoteHostProfile{}, false, err
		}
		return ws, config.RemoteHostProfile{}, false, nil
	}
	prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
	if err != nil {
		return storage.Workspace{}, config.RemoteHostProfile{}, false, err
	}
	ws.HostID = resolvedID
	if prof.BrainRemote.Enabled {
		return ws, prof, true, nil
	}
	if err := s.requireAuthorizedWorkspace(ws); err != nil {
		return storage.Workspace{}, config.RemoteHostProfile{}, false, err
	}
	return ws, prof, false, nil
}

func (s *Server) openTerminalHost(ctx context.Context, ws storage.Workspace, prof config.RemoteHostProfile) (tools.Host, func(), <-chan struct{}, error) {
	wsKey := ws.Key()
	runAsUser := s.resolveRunAsUser(wsKey)
	if !ws.IsRemote() {
		if runAsUser != "" {
			lease, err := s.sudoPool.Acquire(ctx, ws.Root, runAsUser, s.hostPolicyFor(wsKey))
			if err != nil {
				return nil, nil, nil, err
			}
			return lease, lease.Release, lease.HostDone(), nil
		}
		if s.envCache != nil {
			return s.envCache.HostFor(ws.Root), nil, nil, nil
		}
		return tools.LocalHost{}, nil, nil, nil
	}
	if err := s.ensureRemoteBinary(ctx, ws.HostID, prof); err != nil {
		return nil, nil, nil, err
	}
	lease, err := s.remotePool.Acquire(ctx, remote.AcquireRequest{
		HostID:    ws.HostID,
		Root:      ws.Root,
		RunAsUser: runAsUser,
		Profile:   prof,
		Policy:    s.hostPolicyFor(wsKey),
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return lease, lease.Release, lease.HostDone(), nil
}

func (s *Server) onBrainPeerTerminalEvent(hostID string, peer *brainRemotePeer, ev protocol.Event) {
	if ev.TermID == "" {
		return
	}
	if ev.Type != protocol.EventTerminalOutput && ev.Type != protocol.EventTerminalExit {
		return
	}
	ev.HostID = hostID
	key := brainTermKey{hostID: hostID, termID: ev.TermID}
	isExit := ev.Type == protocol.EventTerminalExit

	s.mu.Lock()
	var targets []*brainTermSub
	if subs := s.remoteTermSubs[key]; subs != nil {
		for c, sub := range subs {
			if sub.peer != peer {
				continue
			}
			targets = append(targets, sub)
			if isExit {
				delete(subs, c)
			}
		}
		if isExit && len(subs) == 0 {
			delete(s.remoteTermSubs, key)
		}
	}
	if isExit {
		for cid, owned := range s.connBrainTerms {
			delete(owned, key)
			if len(owned) == 0 {
				delete(s.connBrainTerms, cid)
			}
		}
		s.cancelBrainTermOrphanLocked(key)
	}
	s.mu.Unlock()

	for _, sub := range targets {
		sub.enqueue(ev)
		if isExit {
			sub.closeAfterDrain()
		}
	}
}

func (s *Server) onBrainPeerDisconnectedTerminals(hostID string, peer *brainRemotePeer) {
	s.mu.Lock()
	type deadSub struct {
		termID string
		root   string
		sub    *brainTermSub
	}
	var dead []deadSub
	var deadKeys []brainTermKey
	for key, subs := range s.remoteTermSubs {
		if key.hostID != hostID {
			continue
		}
		for c, sub := range subs {
			if sub.peer != peer {
				continue
			}
			dead = append(dead, deadSub{termID: key.termID, root: sub.root, sub: sub})
			delete(subs, c)
		}
		if len(subs) == 0 {
			delete(s.remoteTermSubs, key)
			deadKeys = append(deadKeys, key)
		}
	}
	if len(deadKeys) > 0 || s.brainPeers[hostID] == nil {
		for cid, owned := range s.connBrainTerms {
			for key := range owned {
				if key.hostID == hostID {
					delete(owned, key)
				}
			}
			if len(owned) == 0 {
				delete(s.connBrainTerms, cid)
			}
		}
		// The peer connection is gone, so the remote daemon's own orphan
		// grace now owns reaping; brain-side timers would only fail.
		for key := range s.brainOrphans.entries {
			if key.hostID == hostID {
				s.cancelBrainTermOrphanLocked(key)
			}
		}
	}
	s.mu.Unlock()

	code := -1
	for _, d := range dead {
		d.sub.enqueue(protocol.Event{
			Type:     protocol.EventTerminalExit,
			HostID:   hostID,
			Root:     d.root,
			TermID:   d.termID,
			ExitCode: &code,
			Text:     "disconnected",
		})
		d.sub.closeAfterDrain()
	}
}

func (s *Server) addBrainTerminalSub(hostID, root, termID string, peer *brainRemotePeer, conn *jsonrpc.Conn) {
	key := brainTermKey{hostID: hostID, termID: termID}
	s.mu.Lock()
	if s.remoteTermSubs == nil {
		s.remoteTermSubs = make(map[brainTermKey]map[*jsonrpc.Conn]*brainTermSub)
	}
	subs := s.remoteTermSubs[key]
	if subs == nil {
		subs = make(map[*jsonrpc.Conn]*brainTermSub)
		s.remoteTermSubs[key] = subs
	}
	prev := subs[conn]
	subs[conn] = newBrainTermSub(s.bgCtx, conn, peer, root, termID)
	s.mu.Unlock()
	if prev != nil {
		prev.closeImmediate()
	}
}

func (s *Server) removeBrainTerminalSub(hostID, termID string, conn *jsonrpc.Conn) (lastLocal bool) {
	key := brainTermKey{hostID: hostID, termID: termID}
	s.mu.Lock()
	var prev *brainTermSub
	subs := s.remoteTermSubs[key]
	if subs != nil {
		prev = subs[conn]
		delete(subs, conn)
		if len(subs) == 0 {
			delete(s.remoteTermSubs, key)
			lastLocal = true
		}
	}
	s.mu.Unlock()
	if prev != nil {
		prev.closeImmediate()
	}
	return lastLocal
}

func (s *Server) removeAllBrainTerminalSubsForConn(conn *jsonrpc.Conn) []brainTermOwned {
	s.mu.Lock()
	var orphaned []brainTermOwned
	var toClose []*brainTermSub
	for key, subs := range s.remoteTermSubs {
		sub, ok := subs[conn]
		if !ok {
			continue
		}
		toClose = append(toClose, sub)
		delete(subs, conn)
		if len(subs) == 0 {
			delete(s.remoteTermSubs, key)
			orphaned = append(orphaned, brainTermOwned{
				hostID: key.hostID,
				root:   sub.root,
				termID: key.termID,
			})
		}
	}
	s.mu.Unlock()
	for _, sub := range toClose {
		sub.closeImmediate()
	}
	return orphaned
}

// releaseConnBrainTerminals drops connID's brain-remote terminal ownership and
// returns the terminals no other connection still owns, i.e. the candidates
// for an orphan-grace timer.
func (s *Server) releaseConnBrainTerminals(connID string) []brainTermOwned {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.connBrainTerms[connID]
	delete(s.connBrainTerms, connID)
	var released []brainTermOwned
	for key, bt := range m {
		// Only other connections' ownership matters here: this connection's
		// own subscriptions are removed after release, and
		// armBrainTermOrphans re-checks subscriptions before arming.
		otherOwner := false
		for _, owned := range s.connBrainTerms {
			if _, ok := owned[key]; ok {
				otherOwner = true
				break
			}
		}
		if !otherOwner {
			released = append(released, bt)
		}
	}
	return released
}

// brainTermOwnedLocked reports whether any local connection still owns or is
// subscribed to key. Callers must hold s.mu.
func (s *Server) brainTermOwnedLocked(key brainTermKey) bool {
	if len(s.remoteTermSubs[key]) > 0 {
		return true
	}
	for _, owned := range s.connBrainTerms {
		if _, ok := owned[key]; ok {
			return true
		}
	}
	return false
}

// armBrainTermOrphans starts a generation-guarded orphan-grace timer for each
// candidate terminal that is still unowned. The remote daemon cannot reap
// these on its own because the brain's peer connection keeps it owned there.
func (s *Server) armBrainTermOrphans(candidates []brainTermOwned) {
	if len(candidates) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grace := s.brainOrphans.grace
	if grace <= 0 {
		grace = brainTermOrphanGrace
	}
	for _, bt := range candidates {
		key := brainTermKey{hostID: bt.hostID, termID: bt.termID}
		if s.brainTermOwnedLocked(key) {
			continue
		}
		s.cancelBrainTermOrphanLocked(key)
		if s.brainOrphans.entries == nil {
			s.brainOrphans.entries = make(map[brainTermKey]brainTermOrphan)
		}
		s.brainOrphans.seq++
		gen := s.brainOrphans.seq
		owned := bt
		s.brainOrphans.entries[key] = brainTermOrphan{
			gen:   gen,
			root:  bt.root,
			timer: time.AfterFunc(grace, func() { s.expireBrainTermOrphan(owned, gen) }),
		}
	}
}

// cancelBrainTermOrphanLocked stops and forgets key's orphan timer, if any.
// Callers must hold s.mu.
func (s *Server) cancelBrainTermOrphanLocked(key brainTermKey) {
	if e, ok := s.brainOrphans.entries[key]; ok {
		e.timer.Stop()
		delete(s.brainOrphans.entries, key)
	}
}

// expireBrainTermOrphan kills the remote terminal once its grace elapses,
// unless the timer was superseded or a client re-attached in the meantime.
func (s *Server) expireBrainTermOrphan(bt brainTermOwned, gen uint64) {
	key := brainTermKey{hostID: bt.hostID, termID: bt.termID}
	s.mu.Lock()
	e, ok := s.brainOrphans.entries[key]
	if !ok || e.gen != gen {
		s.mu.Unlock()
		return
	}
	delete(s.brainOrphans.entries, key)
	owned := s.brainTermOwnedLocked(key)
	expire := s.brainOrphans.expire
	s.mu.Unlock()
	if owned {
		return
	}
	if expire != nil {
		expire(bt)
		return
	}
	s.spawnBackground(func(bgCtx context.Context) {
		prof, resolvedID, err := s.lookupRemoteProfile(bt.hostID)
		if err != nil || !prof.BrainRemote.Enabled {
			return
		}
		peer := s.existingBrainPeer(resolvedID)
		if peer == nil {
			return
		}
		kCtx, cancel := context.WithTimeout(bgCtx, brainTermKillTimeout)
		defer cancel()
		if _, kErr := peer.cli.TerminalKill(kCtx, protocol.TerminalIDParams{
			Ref:    protocol.FSRef{Root: bt.root},
			TermID: bt.termID,
		}); kErr != nil {
			slog.Debug("daemon: brain orphan terminal kill failed", "host", bt.hostID, "termId", bt.termID, "error", kErr)
		}
	})
}

func (s *Server) trackConnBrainTerminal(connID, hostID, root, termID string) {
	s.mu.Lock()
	if s.connBrainTerms == nil {
		s.connBrainTerms = make(map[string]map[brainTermKey]brainTermOwned)
	}
	m := s.connBrainTerms[connID]
	if m == nil {
		m = make(map[brainTermKey]brainTermOwned)
		s.connBrainTerms[connID] = m
	}
	key := brainTermKey{hostID: hostID, termID: termID}
	m[key] = brainTermOwned{
		hostID: hostID,
		root:   root,
		termID: termID,
	}
	s.cancelBrainTermOrphanLocked(key)
	s.mu.Unlock()
}

func (s *Server) untrackConnBrainTerminal(connID, hostID, termID string) {
	s.mu.Lock()
	key := brainTermKey{hostID: hostID, termID: termID}
	if m := s.connBrainTerms[connID]; m != nil {
		delete(m, key)
		if len(m) == 0 {
			delete(s.connBrainTerms, connID)
		}
	}
	// Only the explicit kill path untracks; the terminal is going away.
	s.cancelBrainTermOrphanLocked(key)
	s.mu.Unlock()
}

func (s *Server) takeConnBrainTerminals(connID string, conn *jsonrpc.Conn) []brainTermOwned {
	s.mu.Lock()
	m := s.connBrainTerms[connID]
	delete(s.connBrainTerms, connID)
	var toClose []*brainTermSub
	out := make([]brainTermOwned, 0, len(m))
	for key, bt := range m {
		otherSubs := false
		if subs := s.remoteTermSubs[key]; subs != nil {
			if sub := subs[conn]; sub != nil {
				toClose = append(toClose, sub)
				delete(subs, conn)
			}
			if len(subs) == 0 {
				delete(s.remoteTermSubs, key)
			} else {
				otherSubs = true
			}
		}
		otherOwner := false
		for _, otherMap := range s.connBrainTerms {
			if _, ok := otherMap[key]; ok {
				otherOwner = true
				break
			}
		}
		if !otherSubs && !otherOwner {
			out = append(out, bt)
			s.cancelBrainTermOrphanLocked(key)
		}
	}
	s.mu.Unlock()
	for _, sub := range toClose {
		sub.closeImmediate()
	}
	return out
}

func (s *Server) existingBrainPeer(hostID string) *brainRemotePeer {
	s.mu.Lock()
	peer := s.brainPeers[hostID]
	s.mu.Unlock()
	if peer == nil || !peer.alive() {
		return nil
	}
	select {
	case <-peer.ready:
		if peer.err != nil || peer.cli == nil {
			return nil
		}
		return peer
	default:
		return nil
	}
}

func terminalSubID(connID, termID string) string {
	return connID + ":" + termID
}

// formatWireTime renders t as the RFC 3339 (nanosecond, UTC) string used by
// Protocol v2 timestamp fields, returning "" for the zero time so omitempty
// omits unknown or not-yet-reached instants.
func formatWireTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func termInfoToProtocol(info termservice.Info) protocol.TerminalInfo {
	return protocol.TerminalInfo{
		ID:         info.ID,
		HostID:     info.HostID,
		Root:       info.Root,
		Cwd:        info.Cwd,
		Title:      info.Title,
		Shell:      info.Shell,
		Rows:       info.Rows,
		Cols:       info.Cols,
		PID:        info.PID,
		Running:    info.Running,
		ExitCode:   info.ExitCode,
		ExitReason: info.ExitReason,
		CreatedAt:  formatWireTime(info.CreatedAt),
		ExitedAt:   formatWireTime(info.ExitedAt),
	}
}

func mapTermServiceErr(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		return err
	}
	switch {
	case errors.Is(err, termservice.ErrNotFound):
		return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownTerminal, Message: err.Error()}
	case errors.Is(err, termservice.ErrLimitReached):
		return &jsonrpc.RPCError{Code: protocol.ErrCodeTerminalLimit, Message: err.Error()}
	case errors.Is(err, termservice.ErrPermissionDenied):
		return &jsonrpc.RPCError{Code: protocol.ErrCodePermissionDenied, Message: err.Error()}
	case errors.Is(err, termservice.ErrInvalidArg), errors.Is(err, termservice.ErrExited):
		return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	default:
		return &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: err.Error()}
	}
}

func mapBrainRemoteTerminalErr(hostID string, err error) error {
	if client.IsRPCErrorCode(err, jsonrpc.ErrMethodNotFound) {
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodeHostVersionSkew,
			Message: fmt.Sprintf("update Sagittarius on %s to open integrated terminals", hostID),
		}
	}
	return err
}
