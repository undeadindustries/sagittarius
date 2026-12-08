package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

const brainTermSubQueueCap = 256

// brainTermSub decouples peer.cli's single FIFO notification loop from slow or
// stalled local client connections via a bounded per-subscriber pump goroutine.
type brainTermSub struct {
	conn   *jsonrpc.Conn
	peer   *brainRemotePeer
	root   string
	ch     chan protocol.Event
	stopCh chan struct{}

	mu     sync.Mutex
	closed bool
}

func newBrainTermSub(ctx context.Context, conn *jsonrpc.Conn, peer *brainRemotePeer, root string) *brainTermSub {
	sub := &brainTermSub{
		conn:   conn,
		peer:   peer,
		root:   root,
		ch:     make(chan protocol.Event, brainTermSubQueueCap),
		stopCh: make(chan struct{}),
	}
	go sub.pump(ctx)
	return sub
}

func (sub *brainTermSub) pump(ctx context.Context) {
	for {
		select {
		case <-sub.stopCh:
			return
		case <-ctx.Done():
			return
		case ev, ok := <-sub.ch:
			if !ok {
				return
			}
			_ = sub.conn.Notify(ctx, protocol.NotifyEvent, ev)
		}
	}
}

func (sub *brainTermSub) enqueue(ev protocol.Event) {
	sub.mu.Lock()
	if sub.closed {
		sub.mu.Unlock()
		return
	}
	select {
	case sub.ch <- ev:
	default:
		// Drop excess chunk rather than stalling peer.cli's global notify loop.
	}
	sub.mu.Unlock()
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
	s.clearConnBrainTerminals(connID)
	orphaned := s.removeAllBrainTerminalSubsForConn(conn)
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
	if !ws.IsRemote() {
		if s.envCache != nil {
			return s.envCache.HostFor(ws.Root), nil, nil, nil
		}
		return tools.LocalHost{}, nil, nil, nil
	}
	if err := s.ensureRemoteBinary(ctx, ws.HostID, prof); err != nil {
		return nil, nil, nil, err
	}
	gSnap, _ := s.storeReg.Global().Snapshot()
	lease, err := s.remotePool.Acquire(ctx, remote.AcquireRequest{
		HostID:  ws.HostID,
		Root:    ws.Root,
		Profile: prof,
		Policy:  protocol.HostPolicy{BoundaryEnforced: config.ProjectBoundaryEnforced(gSnap, nil)},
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
	subs[conn] = newBrainTermSub(s.bgCtx, conn, peer, root)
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

func (s *Server) clearConnBrainTerminals(connID string) {
	s.mu.Lock()
	delete(s.connBrainTerms, connID)
	s.mu.Unlock()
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
	m[brainTermKey{hostID: hostID, termID: termID}] = brainTermOwned{
		hostID: hostID,
		root:   root,
		termID: termID,
	}
	s.mu.Unlock()
}

func (s *Server) untrackConnBrainTerminal(connID, hostID, termID string) {
	s.mu.Lock()
	if m := s.connBrainTerms[connID]; m != nil {
		delete(m, brainTermKey{hostID: hostID, termID: termID})
		if len(m) == 0 {
			delete(s.connBrainTerms, connID)
		}
	}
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
		CreatedAt:  info.CreatedAt,
		ExitedAt:   info.ExitedAt,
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
