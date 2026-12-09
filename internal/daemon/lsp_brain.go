package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// brainLSPKey names a language server session on a brain-remote peer.
type brainLSPKey struct {
	hostID   string
	remoteID string
}

// brainLSPSession maps a local editor session id onto a peer daemon's
// session. The peer runs the server and applies the full relay policy; this
// daemon only renames ids and preserves event order per editor connection.
type brainLSPSession struct {
	localID  string
	remoteID string
	hostID   string
	connID   string
	peer     *brainRemotePeer
	pump     *lspEventPump
}

// brainLSPRelay tracks brain-remote editor language server sessions. It has
// its own mutex so peer event delivery never contends with Server.mu.
type brainLSPRelay struct {
	mu       sync.Mutex
	byLocal  map[string]*brainLSPSession
	byRemote map[brainLSPKey]*brainLSPSession
	// liveConns holds open editor connections. closeConn removes an entry
	// under mu, and insert refuses connections not listed, so a connection
	// that drops while its lsp/start waits on the peer cannot leave a
	// mapping (and a peer server) behind. Only open connections are listed,
	// so it stays bounded.
	liveConns map[string]struct{}
}

// openConn lists connID as able to own sessions.
func (r *brainLSPRelay) openConn(connID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.liveConns == nil {
		r.liveConns = make(map[string]struct{})
	}
	r.liveConns[connID] = struct{}{}
}

// closeConn delists connID and returns the sessions it owned, atomically
// with respect to insert.
func (r *brainLSPRelay) closeConn(connID string) []*brainLSPSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.liveConns, connID)
	var out []*brainLSPSession
	for _, b := range r.byLocal {
		if b.connID == connID {
			out = append(out, b)
		}
	}
	return out
}

func (r *brainLSPRelay) lookup(localID, connID string) *brainLSPSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.byLocal[localID]
	if b == nil || b.connID != connID {
		return nil
	}
	return b
}

func (r *brainLSPRelay) byRemoteID(hostID, remoteID string, peer *brainRemotePeer) *brainLSPSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.byRemote[brainLSPKey{hostID: hostID, remoteID: remoteID}]
	if b == nil || b.peer != peer {
		return nil
	}
	return b
}

// insert registers b unless the peer session is already mapped, in which
// case it returns the existing mapping. It fails with errEditorLSPConnGone
// when b's connection has already closed.
func (r *brainLSPRelay) insert(b *brainLSPSession) (*brainLSPSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, live := r.liveConns[b.connID]; !live {
		return nil, errEditorLSPConnGone
	}
	if r.byLocal == nil {
		r.byLocal = make(map[string]*brainLSPSession)
		r.byRemote = make(map[brainLSPKey]*brainLSPSession)
	}
	key := brainLSPKey{hostID: b.hostID, remoteID: b.remoteID}
	if existing := r.byRemote[key]; existing != nil {
		return existing, nil
	}
	r.byLocal[b.localID] = b
	r.byRemote[key] = b
	return nil, nil
}

func (r *brainLSPRelay) remove(b *brainLSPSession) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byLocal[b.localID] != b {
		return false
	}
	delete(r.byLocal, b.localID)
	delete(r.byRemote, brainLSPKey{hostID: b.hostID, remoteID: b.remoteID})
	return true
}

// finish unmaps b and ends its event stream, with an lsp_exit event when
// reason is set. It is idempotent.
func (r *brainLSPRelay) finish(b *brainLSPSession, reason, detail string) {
	if !r.remove(b) {
		return
	}
	var final json.RawMessage
	if reason != "" {
		raw, err := encodeLSPEvent(protocol.Event{Type: protocol.EventLSPExit, LSPSessionID: b.localID, LSPReason: reason, Text: detail})
		if err == nil {
			final = raw
		}
	}
	b.pump.finish(final)
}

func (r *brainLSPRelay) collect(match func(*brainLSPSession) bool) []*brainLSPSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*brainLSPSession
	for _, b := range r.byLocal {
		if match(b) {
			out = append(out, b)
		}
	}
	return out
}

// startBrainLSP forwards lsp/start to the peer daemon that owns the
// workspace. The local global setting is honored first so the desktop
// toggle works the same for every workspace; the peer then applies its own
// project override.
func (s *Server) startBrainLSP(ctx context.Context, conn *jsonrpc.Conn, connID string, ws storage.Workspace, prof config.RemoteHostProfile, in protocol.LSPStartParams) (any, error) {
	docs, rel, err := s.storeReg.OpenDocuments("")
	if err != nil {
		return nil, fmt.Errorf("lsp/start: open settings: %w", err)
	}
	enabled := config.EditorLSPEnabled(docs.Merged())
	rel()
	if !enabled {
		return lspUnavailable(protocol.LSPUnavailableDisabled, "", ""), nil
	}

	peer, err := s.getBrainPeer(ctx, ws.HostID, prof)
	if err != nil {
		return nil, err
	}
	fwd := in
	fwd.Ref = protocol.FSRef{Root: ws.Root}
	res, err := peer.cli.LSPStart(ctx, fwd)
	if err != nil {
		if client.IsRPCErrorCode(err, jsonrpc.ErrMethodNotFound) {
			return lspUnavailable(protocol.LSPUnavailableUnsupported, "", ""), nil
		}
		return nil, err
	}
	if !res.Available {
		return *res, nil
	}

	localID, err := newEditorLSPSessionID()
	if err != nil {
		return nil, err
	}
	b := &brainLSPSession{localID: localID, remoteID: res.SessionID, hostID: ws.HostID, connID: connID, peer: peer}
	b.pump = newLSPEventPump(conn, editorLSPEventQueueBytes, func() { s.brainLSPOverflow(b) })
	existing, err := s.brainLSP.insert(b)
	if err != nil {
		// The editor connection dropped while the peer was starting the
		// server; nobody will ever stop it through this daemon.
		s.stopBrainLSPRemote(b)
		return nil, fmt.Errorf("lsp/start: %w", err)
	}
	if existing != nil {
		if existing.connID != connID {
			// The peer shares one server per (peer connection, workspace,
			// server), and every local window reaches the peer over the same
			// bridge connection. Two windows must not drive one server.
			return nil, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeLSPLimit,
				Message: fmt.Sprintf("the %s language server for this workspace on %s is in use by another window", res.Server, ws.HostID),
			}
		}
		return protocol.LSPStartResult{Available: true, SessionID: existing.localID, RootURI: res.RootURI, Server: res.Server}, nil
	}
	if !s.spawnBackground(b.pump.run) {
		s.brainLSP.remove(b)
		return nil, fmt.Errorf("lsp/start: %w", errEditorLSPClosed)
	}
	return protocol.LSPStartResult{Available: true, SessionID: localID, RootURI: res.RootURI, Server: res.Server}, nil
}

// brainLSPOverflow ends a session whose editor connection fell behind and
// asks the peer to stop the server.
func (s *Server) brainLSPOverflow(b *brainLSPSession) {
	s.brainLSP.finish(b, protocol.LSPExitOverflow, "editor connection fell behind the language server")
	s.stopBrainLSPRemote(b)
}

func (s *Server) stopBrainLSPRemote(b *brainLSPSession) {
	s.spawnBackground(func(ctx context.Context) {
		if _, err := b.peer.cli.LSPStop(ctx, protocol.LSPStopParams{SessionID: b.remoteID}); err != nil {
			// Best effort: the peer reaps the server anyway when its
			// connection drops or the idle timer fires.
			s.logger.Debug("brain-remote lsp/stop failed", "host", b.hostID, "error", err)
		}
	})
}

// onBrainPeerLSPEvent relays a peer's lsp_message and lsp_exit events to the
// owning editor connection under the local session id.
func (s *Server) onBrainPeerLSPEvent(hostID string, peer *brainRemotePeer, ev protocol.Event) {
	if ev.Type != protocol.EventLSPMessage && ev.Type != protocol.EventLSPExit {
		return
	}
	if ev.LSPSessionID == "" {
		return
	}
	b := s.brainLSP.byRemoteID(hostID, ev.LSPSessionID, peer)
	if b == nil {
		return
	}
	if ev.Type == protocol.EventLSPExit {
		s.brainLSP.finish(b, ev.LSPReason, ev.Text)
		return
	}
	raw, err := lspMessageEvent(b.localID, ev.LSPMessage)
	if err != nil {
		s.logger.Debug("brain-remote lsp: dropped message the relay cannot carry", "host", hostID, "bytes", len(ev.LSPMessage), "error", err)
		return
	}
	if !b.pump.enqueue(raw) {
		s.brainLSPOverflow(b)
	}
}

// onBrainPeerDisconnectedLSP ends every session served by a peer whose
// bridge connection dropped.
func (s *Server) onBrainPeerDisconnectedLSP(hostID string, peer *brainRemotePeer) {
	for _, b := range s.brainLSP.collect(func(b *brainLSPSession) bool { return b.hostID == hostID && b.peer == peer }) {
		s.brainLSP.finish(b, protocol.LSPExitDisconnected, "remote daemon bridge disconnected")
	}
}

// stopConnBrainLSP unmaps a dropped editor connection's brain sessions and
// stops them on their peers. No event is sent: the connection is gone.
func (s *Server) stopConnBrainLSP(connID string) {
	for _, b := range s.brainLSP.closeConn(connID) {
		s.brainLSP.finish(b, "", "")
		s.stopBrainLSPRemote(b)
	}
}

// mapBrainRemoteLSPErr turns a peer that predates editor language servers
// into a clear upgrade message.
func mapBrainRemoteLSPErr(hostID string, err error) error {
	if client.IsRPCErrorCode(err, jsonrpc.ErrMethodNotFound) {
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodeHostVersionSkew,
			Message: fmt.Sprintf("update Sagittarius on %s to use editor language features", hostID),
		}
	}
	return err
}
