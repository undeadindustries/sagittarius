package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type brainRemotePeer struct {
	hostID string
	ready  chan struct{}

	cli    *client.Client
	stream *remote.SSHStream
	err    error

	closeOnce sync.Once
}

func (p *brainRemotePeer) alive() bool {
	select {
	case <-p.ready:
		if p.err != nil || p.cli == nil {
			return false
		}
		select {
		case <-p.cli.Done():
			return false
		default:
			return true
		}
	default:
		// Dial still in flight.
		return true
	}
}

func (p *brainRemotePeer) Close() error {
	var firstErr error
	p.closeOnce.Do(func() {
		select {
		case <-p.ready:
		default:
			return
		}
		if p.cli != nil {
			if err := p.cli.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if p.stream != nil {
			if err := p.stream.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

// brainRemoteOrphanCloseTimeout bounds the remote session/close RPC fired when
// a proxied temporary session's orphan grace expires with no local subscribers.
const brainRemoteOrphanCloseTimeout = 10 * time.Second

type proxiedRemoteSession struct {
	id             string
	ws             storage.Workspace
	gchat          *googleChatSupervisor
	ring           *eventRing
	subQueueCap    int
	coalesceWindow time.Duration
	orphanGrace    time.Duration
	onSessionDead  func(string)

	// reconnectMu serializes on-demand peer reconnections for this proxied
	// session without blocking reads of ps.mu. Lock order: reconnectMu -> s.mu -> ps.mu.
	reconnectMu sync.Mutex

	mu              sync.Mutex
	peer            *brainRemotePeer
	unsub           func()
	remoteLatestSeq uint64
	handle          protocol.SessionHandle
	activeTurnID    string
	hostStateVal    string
	pending         map[string]protocol.InteractionPayload
	subSeq          atomic.Uint64
	subs            map[uint64]*subscriber
	connSubs        map[*jsonrpc.Conn]uint64
	lastActive      atomic.Int64
	orphanTimer     *time.Timer
	closed          bool
}

func newProxiedRemoteSession(
	peer *brainRemotePeer,
	handle protocol.SessionHandle,
	ws storage.Workspace,
	ringMaxEvents, ringMaxBytes, subQueueCap int,
	coalesceWindow, orphanGrace time.Duration,
	onDead func(string),
) *proxiedRemoteSession {
	if orphanGrace <= 0 {
		orphanGrace = defaultTemporaryOrphanGrace
	}
	stampBrainRemoteHandle(&handle, ws.HostID, string(remote.StateReady), nil)
	ps := &proxiedRemoteSession{
		id:             handle.SessionID,
		ws:             ws,
		peer:           peer,
		ring:           newEventRing(ringMaxEvents, ringMaxBytes),
		subQueueCap:    subQueueCap,
		coalesceWindow: coalesceWindow,
		orphanGrace:    orphanGrace,
		onSessionDead:  onDead,
		handle:         handle,
		hostStateVal:   string(remote.StateReady),
		pending:        make(map[string]protocol.InteractionPayload),
		subs:           make(map[uint64]*subscriber),
		connSubs:       make(map[*jsonrpc.Conn]uint64),
	}
	ps.lastActive.Store(time.Now().UnixNano())
	ps.unsub = peer.cli.SubscribeSession(ps.id, ps.onRemoteEvent)
	return ps
}

func stampBrainRemoteStatus(st *protocol.StatusSnapshot, hostID, hostState, sessionID string, gchat *googleChatSupervisor) {
	if st == nil {
		return
	}
	st.HostID = hostID
	if hostState != "" {
		st.HostState = hostState
	} else if st.HostState == "" {
		st.HostState = string(remote.StateReady)
	}
	st.BrainRemote = true
	if gchat != nil {
		bridged, configured, gState, gErr := gchat.SessionStatus(sessionID)
		st.GoogleChatBridged = bridged
		st.GoogleChatConfigured = configured
		st.GoogleChatState = gState
		st.GoogleChatError = gErr
	}
}

func stampBrainRemoteHandle(h *protocol.SessionHandle, hostID, hostState string, gchat *googleChatSupervisor) {
	if h == nil {
		return
	}
	h.HostID = hostID
	stampBrainRemoteStatus(&h.Status, hostID, hostState, h.SessionID, gchat)
}

func (ps *proxiedRemoteSession) currentPeer() *brainRemotePeer {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.peer
}

func (ps *proxiedRemoteSession) hostState() string {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.hostStateVal
}

// rebindPeer attaches this proxied session to a freshly dialed brain-remote
// peer, replaying only missed events when the remote daemon stayed up and
// resetting the remote sequence cursor when the remote daemon restarted.
func (ps *proxiedRemoteSession) rebindPeer(ctx context.Context, peer *brainRemotePeer, resumed *protocol.SessionHandle) error {
	if peer == nil || peer.cli == nil {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeHostUnavailable, Message: "remote peer is unavailable"}
	}
	ps.mu.Lock()
	if ps.closed {
		ps.mu.Unlock()
		return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}
	afterSeq := ps.remoteLatestSeq
	restarted := resumed != nil && resumed.LatestSeq < afterSeq
	if restarted {
		// Remote daemon restarted with a fresh ring; attach from seq 0.
		afterSeq = 0
		ps.remoteLatestSeq = 0
	}
	ps.mu.Unlock()

	newUnsub := peer.cli.SubscribeSession(ps.id, ps.onRemoteEvent)
	attachRes, err := peer.cli.SessionAttach(ctx, ps.id, afterSeq)
	if err != nil {
		newUnsub()
		return err
	}
	needReconcile := restarted
	if attachRes != nil && attachRes.ResyncRequired {
		// Ring wrapped while disconnected; re-attach from the remote's current tail
		// so subsequent live events flow without duplicating ancient history.
		needReconcile = true
		tailSeq := attachRes.Session.LatestSeq
		if _, err := peer.cli.SessionAttach(ctx, ps.id, tailSeq); err != nil {
			newUnsub()
			return err
		}
		ps.mu.Lock()
		ps.remoteLatestSeq = tailSeq
		ps.mu.Unlock()
	}

	var reconciledSnap *protocol.SessionSnapshotResult
	if needReconcile {
		if snap, sErr := peer.cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
			SessionID:      ps.id,
			OmitTranscript: true,
		}); sErr == nil && snap != nil {
			reconciledSnap = snap
		}
	}

	ps.mu.Lock()
	if ps.closed {
		ps.mu.Unlock()
		newUnsub()
		return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}
	oldUnsub := ps.unsub
	ps.peer = peer
	ps.unsub = newUnsub
	if reconciledSnap != nil {
		ps.activeTurnID = reconciledSnap.ActiveTurn
		ps.replacePendingLocked(reconciledSnap.Pending)
	}
	ps.mu.Unlock()

	if oldUnsub != nil {
		oldUnsub()
	}
	return nil
}

func (ps *proxiedRemoteSession) setHostState(state, errMsg string) {
	ps.mu.Lock()
	if ps.closed {
		ps.mu.Unlock()
		return
	}
	ps.hostStateVal = state
	stampBrainRemoteStatus(&ps.handle.Status, ps.ws.HostID, state, ps.id, ps.gchat)
	stCopy := ps.handle.Status
	ps.mu.Unlock()

	ps.emitLocal(protocol.Event{
		SessionID: ps.id,
		Type:      protocol.EventRemoteState,
		HostID:    ps.ws.HostID,
		Root:      ps.ws.Root,
		HostState: state,
		Text:      errMsg,
	})
	ps.emitLocal(protocol.Event{
		SessionID: ps.id,
		Type:      protocol.EventStatus,
		Status:    &stCopy,
	})
}

func (ps *proxiedRemoteSession) emitCurrentStatus() {
	ps.mu.Lock()
	if ps.closed {
		ps.mu.Unlock()
		return
	}
	stampBrainRemoteStatus(&ps.handle.Status, ps.ws.HostID, ps.hostStateVal, ps.id, ps.gchat)
	stCopy := ps.handle.Status
	ps.mu.Unlock()

	ps.emitLocal(protocol.Event{
		SessionID: ps.id,
		Type:      protocol.EventStatus,
		Status:    &stCopy,
	})
}

func (ps *proxiedRemoteSession) Handle() protocol.SessionHandle {
	ps.mu.Lock()
	h := ps.handle
	ps.mu.Unlock()
	h.LatestSeq = ps.ring.LatestSeq()
	stampBrainRemoteHandle(&h, ps.ws.HostID, h.Status.HostState, ps.gchat)
	return h
}

func (ps *proxiedRemoteSession) updateHandle(h protocol.SessionHandle) {
	ps.mu.Lock()
	state := ps.hostStateVal
	stampBrainRemoteHandle(&h, ps.ws.HostID, state, ps.gchat)
	ps.handle = h
	if !h.Status.Temporary {
		ps.cancelOrphanTimerLocked()
	} else {
		ps.maybeArmOrphanTimerLocked()
	}
	ps.mu.Unlock()
	ps.lastActive.Store(time.Now().UnixNano())
}

func (ps *proxiedRemoteSession) HasActiveTurn() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.activeTurnID != ""
}

func (ps *proxiedRemoteSession) onRemoteEvent(ev protocol.Event) {
	ps.lastActive.Store(time.Now().UnixNano())

	ps.mu.Lock()
	if ps.closed {
		ps.mu.Unlock()
		return
	}
	if ev.Seq > ps.remoteLatestSeq {
		ps.remoteLatestSeq = ev.Seq
	}
	state := ps.hostStateVal
	if ev.Status != nil {
		cp := *ev.Status
		stampBrainRemoteStatus(&cp, ps.ws.HostID, state, ps.id, ps.gchat)
		ev.Status = &cp
		ps.handle.Status = cp
		ps.handle.IsPaused = cp.Team != nil && cp.Team.PauseState == teamPauseStatePaused
		if cp.Mode != "" {
			ps.handle.Mode = cp.Mode
		}
		if cp.Model != "" {
			ps.handle.Model = cp.Model
		}
		if cp.Provider != "" {
			ps.handle.Provider = cp.Provider
		}
		if !cp.Temporary {
			ps.cancelOrphanTimerLocked()
		} else {
			ps.maybeArmOrphanTimerLocked()
		}
	}
	if ev.TurnID != "" && ev.Type != protocol.EventTurnDone {
		ps.activeTurnID = ev.TurnID
	}
	switch ev.Type {
	case protocol.EventTurnDone:
		ps.activeTurnID = ""
	case protocol.EventInteractionRequest:
		if ev.Interaction != nil && ev.Interaction.InteractionID != "" {
			ps.pending[ev.Interaction.InteractionID] = *ev.Interaction
		}
	case protocol.EventInteractionResolved:
		if ev.InteractionID != "" {
			delete(ps.pending, ev.InteractionID)
		}
	}
	ps.mu.Unlock()

	ps.emitLocal(ev)

	if ev.Type == protocol.EventSessionClosed {
		_ = ps.closeLocal()
		if ps.onSessionDead != nil {
			ps.onSessionDead(ps.id)
		}
	}
}

func (ps *proxiedRemoteSession) emitLocal(ev protocol.Event) {
	ev.SessionID = ps.id
	seqEv := ps.ring.Append(ev)

	ps.mu.Lock()
	if ps.closed {
		ps.mu.Unlock()
		return
	}
	subs := make([]*subscriber, 0, len(ps.subs))
	for _, sub := range ps.subs {
		subs = append(subs, sub)
	}
	ps.mu.Unlock()

	for _, sub := range subs {
		sub.Enqueue(seqEv)
	}
}

func (ps *proxiedRemoteSession) Attach(conn *jsonrpc.Conn, afterSeq uint64) protocol.SessionAttachResult {
	ps.mu.Lock()
	if prevID, exists := ps.connSubs[conn]; exists {
		if oldSub, ok := ps.subs[prevID]; ok {
			oldSub.Close()
			delete(ps.subs, prevID)
		}
		delete(ps.connSubs, conn)
	}

	replayed, _, resync := ps.ring.ReplayAfter(afterSeq)
	pending := make([]protocol.InteractionPayload, 0, len(ps.pending))
	for _, item := range ps.pending {
		pending = append(pending, item)
	}
	sort.Slice(pending, func(i, j int) bool {
		return pending[i].InteractionID < pending[j].InteractionID
	})

	subID := ps.subSeq.Add(1)
	sub := newSubscriber(subID, ps.id, conn, ps.subQueueCap, ps.coalesceWindow, func(stalledID uint64) {
		ps.mu.Lock()
		if cur, ok := ps.subs[stalledID]; ok {
			delete(ps.subs, stalledID)
			if ps.connSubs[cur.conn] == stalledID {
				delete(ps.connSubs, cur.conn)
			}
			ps.maybeArmOrphanTimerLocked()
		}
		ps.mu.Unlock()
	})
	if !resync {
		sub.SeedReplay(replayed)
		ps.subs[subID] = sub
		ps.connSubs[conn] = subID
		ps.cancelOrphanTimerLocked()
	} else {
		sub.Close()
	}
	ps.mu.Unlock()

	return protocol.SessionAttachResult{
		Session:        ps.Handle(),
		ReplayedEvents: len(replayed),
		ResyncRequired: resync,
		Pending:        pending,
	}
}

func (ps *proxiedRemoteSession) Detach(conn *jsonrpc.Conn) {
	ps.mu.Lock()
	id, ok := ps.connSubs[conn]
	var sub *subscriber
	if ok {
		sub = ps.subs[id]
		delete(ps.subs, id)
		delete(ps.connSubs, conn)
		ps.maybeArmOrphanTimerLocked()
	}
	ps.mu.Unlock()
	if sub != nil {
		sub.Close()
	}
}

func (ps *proxiedRemoteSession) cancelOrphanTimerLocked() {
	if ps.orphanTimer != nil {
		ps.orphanTimer.Stop()
		ps.orphanTimer = nil
	}
}

// maybeArmOrphanTimerLocked starts an orphan-reap countdown when a temporary
// brain-remote session has no attached local subscribers, mirroring
// managedSession.maybeArmOrphanTimerLocked. Because this proxy stays attached
// to the remote daemon, the remote orphan timer cannot fire on a local UI
// crash; closing the remote session from here cleans it up deterministically.
func (ps *proxiedRemoteSession) maybeArmOrphanTimerLocked() {
	if ps.closed || len(ps.subs) > 0 || !ps.handle.Status.Temporary || (ps.gchat != nil && ps.gchat.IsSessionBridged(ps.id)) {
		return
	}
	if ps.orphanTimer != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(ps.orphanGrace, func() {
		ps.mu.Lock()
		if ps.closed || len(ps.subs) > 0 || ps.orphanTimer != timer || !ps.handle.Status.Temporary || (ps.gchat != nil && ps.gchat.IsSessionBridged(ps.id)) {
			if ps.orphanTimer == timer {
				ps.orphanTimer = nil
			}
			ps.mu.Unlock()
			return
		}
		ps.orphanTimer = nil
		ps.mu.Unlock()

		if peer := ps.currentPeer(); peer != nil && peer.cli != nil {
			ctx, cancel := context.WithTimeout(context.Background(), brainRemoteOrphanCloseTimeout)
			err := peer.cli.SessionClose(ctx, ps.id)
			cancel()
			if err != nil {
				slog.Warn("daemon: close orphaned brain-remote temporary session failed",
					"host", ps.ws.HostID, "session", ps.id, "err", err)
			}
		}
		_ = ps.closeLocal()
		if ps.onSessionDead != nil {
			ps.onSessionDead(ps.id)
		}
	})
	ps.orphanTimer = timer
}

func (ps *proxiedRemoteSession) replacePendingLocked(items []protocol.InteractionPayload) {
	ps.pending = make(map[string]protocol.InteractionPayload, len(items))
	for _, item := range items {
		if item.InteractionID != "" {
			ps.pending[item.InteractionID] = item
		}
	}
}

func (ps *proxiedRemoteSession) Snapshot(ctx context.Context, p protocol.SessionSnapshotParams) (*protocol.SessionSnapshotResult, error) {
	p.SessionID = ps.id
	peer := ps.currentPeer()
	if peer == nil || peer.cli == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeHostUnavailable, Message: fmt.Sprintf("brain-remote host %q is disconnected", ps.ws.HostID)}
	}
	snap, err := peer.cli.SessionSnapshotWithParams(ctx, p)
	if err != nil {
		return nil, err
	}
	state := ps.hostState()
	stampBrainRemoteHandle(&snap.Session, ps.ws.HostID, state, ps.gchat)
	latest := ps.ring.LatestSeq()
	snap.LatestSeq = latest
	snap.Session.LatestSeq = latest
	ps.updateHandle(snap.Session)
	ps.mu.Lock()
	ps.activeTurnID = snap.ActiveTurn
	ps.replacePendingLocked(snap.Pending)
	ps.mu.Unlock()
	return snap, nil
}

func (ps *proxiedRemoteSession) forwardRPC(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	ps.lastActive.Store(time.Now().UnixNano())
	peer := ps.currentPeer()
	if peer == nil || peer.cli == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeHostUnavailable, Message: fmt.Sprintf("brain-remote host %q is disconnected", ps.ws.HostID)}
	}
	res, err := peer.cli.CallRaw(ctx, method, raw)
	if err != nil {
		return nil, err
	}
	state := ps.hostState()
	switch method {
	case protocol.MethodSessionPrompt:
		var pr protocol.PromptResult
		if json.Unmarshal(res, &pr) == nil && pr.TurnID != "" {
			ps.mu.Lock()
			ps.activeTurnID = pr.TurnID
			ps.mu.Unlock()
		}
	case protocol.MethodPlanRespond:
		var pr protocol.PlanRespondResult
		if json.Unmarshal(res, &pr) == nil {
			ps.mu.Lock()
			if pr.TurnID != "" {
				ps.activeTurnID = pr.TurnID
			}
			if pr.Mode != "" {
				ps.handle.Mode = pr.Mode
				ps.handle.Status.Mode = pr.Mode
			}
			ps.mu.Unlock()
		}
	case protocol.MethodOpsInvoke:
		var oir protocol.OpsInvokeResult
		if json.Unmarshal(res, &oir) == nil {
			if oir.TurnID != "" {
				ps.mu.Lock()
				ps.activeTurnID = oir.TurnID
				ps.mu.Unlock()
			}
			if oir.UpdateNeedsSudo != nil {
				oir.UpdateNeedsSudo.Remote = true
				return oir, nil
			}
		}
	case protocol.MethodProvidersSwitch:
		var st protocol.StatusSnapshot
		if json.Unmarshal(res, &st) == nil {
			stampBrainRemoteStatus(&st, ps.ws.HostID, state, ps.id, ps.gchat)
			return st, nil
		}
	case protocol.MethodProvidersSaveCustom:
		var sr protocol.ProvidersSaveCustomResult
		if json.Unmarshal(res, &sr) == nil {
			stampBrainRemoteStatus(sr.Status, ps.ws.HostID, state, ps.id, ps.gchat)
			return sr, nil
		}
	case protocol.MethodProvidersCurate:
		var cr protocol.ProvidersCurateResult
		if json.Unmarshal(res, &cr) == nil {
			stampBrainRemoteStatus(cr.Status, ps.ws.HostID, state, ps.id, ps.gchat)
			return cr, nil
		}
	case protocol.MethodSessionYolo:
		var yr protocol.SessionYoloResult
		if json.Unmarshal(res, &yr) == nil {
			stampBrainRemoteStatus(&yr.Status, ps.ws.HostID, state, ps.id, ps.gchat)
			return yr, nil
		}
	case protocol.MethodOnboardingComplete:
		var h protocol.SessionHandle
		if json.Unmarshal(res, &h) == nil {
			stampBrainRemoteHandle(&h, ps.ws.HostID, state, ps.gchat)
			ps.updateHandle(h)
			return h, nil
		}
	case protocol.MethodModelsSelect:
		var mr protocol.ModelsSelectResult
		if json.Unmarshal(res, &mr) == nil {
			stampBrainRemoteHandle(&mr.Session, ps.ws.HostID, state, ps.gchat)
			ps.updateHandle(mr.Session)
			return mr, nil
		}
	case protocol.MethodSessionPromote:
		var pr protocol.SessionPromoteResult
		if json.Unmarshal(res, &pr) == nil {
			stampBrainRemoteHandle(&pr.Session, ps.ws.HostID, state, ps.gchat)
			ps.updateHandle(pr.Session)
			return pr, nil
		}
	case protocol.MethodSessionRewind:
		var rr protocol.SessionRewindResult
		if json.Unmarshal(res, &rr) == nil {
			stampBrainRemoteHandle(&rr.Session, ps.ws.HostID, state, ps.gchat)
			ps.updateHandle(rr.Session)
			return rr, nil
		}
	case protocol.MethodReasoningCycle:
		var rr protocol.ReasoningCycleResult
		if json.Unmarshal(res, &rr) == nil {
			stampBrainRemoteStatus(&rr.Status, ps.ws.HostID, state, ps.id, ps.gchat)
			return rr, nil
		}
	case protocol.MethodPromptsSelect:
		var pr protocol.PromptsSelectResult
		if json.Unmarshal(res, &pr) == nil {
			stampBrainRemoteStatus(&pr.Status, ps.ws.HostID, state, ps.id, ps.gchat)
			return pr, nil
		}
	}
	return res, nil
}

func (ps *proxiedRemoteSession) isClosed() bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.closed
}

func (ps *proxiedRemoteSession) closeLocal() error {
	ps.mu.Lock()
	if ps.closed {
		ps.mu.Unlock()
		return nil
	}
	ps.closed = true
	ps.cancelOrphanTimerLocked()
	unsub := ps.unsub
	ps.unsub = nil
	subs := make([]*subscriber, 0, len(ps.subs))
	for id, sub := range ps.subs {
		subs = append(subs, sub)
		delete(ps.subs, id)
	}
	ps.connSubs = make(map[*jsonrpc.Conn]uint64)
	ps.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	for _, sub := range subs {
		sub.Drain(50 * time.Millisecond)
	}
	return nil
}

func requireBrainRemoteConsent(hostID string, prof config.RemoteHostProfile) error {
	if prof.BrainRemote.HasValidConsent() {
		return nil
	}
	return &jsonrpc.RPCError{
		Code: protocol.ErrCodeConsentRequired,
		Message: fmt.Sprintf(
			"brain-remote mode on host %q requires explicit per-host consent (consent version %d)",
			hostID,
			config.CurrentBrainRemoteConsentVersion,
		),
	}
}

func (s *Server) getBrainPeer(ctx context.Context, hostID string, prof config.RemoteHostProfile) (*brainRemotePeer, error) {
	if err := requireBrainRemoteConsent(hostID, prof); err != nil {
		return nil, err
	}
	if err := s.ensureRemoteBinary(ctx, hostID, prof); err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		return nil, fmt.Errorf("daemon is shutting down")
	}
	if s.brainPeers == nil {
		s.brainPeers = make(map[string]*brainRemotePeer)
	}
	existing := s.brainPeers[hostID]
	if existing != nil && existing.alive() {
		s.mu.Unlock()
		select {
		case <-existing.ready:
			if existing.err != nil {
				return nil, existing.err
			}
			return existing, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	peer := &brainRemotePeer{
		hostID: hostID,
		ready:  make(chan struct{}),
	}
	s.brainPeers[hostID] = peer
	s.mu.Unlock()

	cli, _, stream, err := remote.DialBrainRemote(ctx, remote.BrainDialOptions{
		HostID:          hostID,
		Profile:         prof,
		ClientName:      "sagittarius-daemon-proxy",
		ClientVersion:   version.String(),
		BatchMode:       true,
		SSHBinary:       s.opts.SSHBinary,
		BaseEnv:         s.opts.SSHBaseEnv,
		ExtraRemoteArgs: s.opts.BrainExtraArgs,
	})
	if err != nil {
		peer.err = &jsonrpc.RPCError{
			Code:    protocol.ErrCodeHostUnavailable,
			Message: fmt.Sprintf("brain-remote connect %q: %v", hostID, err),
		}
		close(peer.ready)
		s.mu.Lock()
		if s.brainPeers[hostID] == peer {
			delete(s.brainPeers, hostID)
		}
		s.mu.Unlock()
		return nil, peer.err
	}

	peer.cli = cli
	peer.stream = stream
	cli.OnEvent(func(ev protocol.Event) {
		s.onBrainPeerTerminalEvent(hostID, peer, ev)
		s.onBrainPeerFSWatchEvent(hostID, peer, ev)
		s.onBrainPeerLSPEvent(hostID, peer, ev)
	})
	close(peer.ready)

	s.spawnBackground(func(bgCtx context.Context) {
		select {
		case <-cli.Done():
		case <-bgCtx.Done():
			return
		}
		s.mu.Lock()
		if s.brainPeers[hostID] == peer {
			delete(s.brainPeers, hostID)
		}
		var affected []*proxiedRemoteSession
		for _, ps := range s.proxiedSessions {
			if ps.currentPeer() == peer {
				affected = append(affected, ps)
			}
		}
		s.mu.Unlock()
		for _, ps := range affected {
			ps.setHostState(string(remote.StateDown), "remote daemon bridge disconnected")
		}
		s.broadcastRemoteHostState(hostID, "", remote.StateDown, "remote daemon bridge disconnected")
		s.onBrainPeerDisconnectedTerminals(hostID, peer)
		s.onBrainPeerDisconnectedFSWatches(hostID, peer)
		s.onBrainPeerDisconnectedLSP(hostID, peer)
	})
	return peer, nil
}

// ensureProxiedPeerConnected guarantees that ps holds a live brain-remote peer,
// reconnecting over SSH and resuming/re-attaching the remote session after a
// transient drop or server reboot. State transitions (reconnecting -> ready or
// down) are pushed to attached clients so the UI shows live progress.
func (s *Server) ensureProxiedPeerConnected(ctx context.Context, ps *proxiedRemoteSession) (*brainRemotePeer, error) {
	if ps == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "unknown proxied session"}
	}
	if cur := ps.currentPeer(); cur != nil && cur.alive() {
		return cur, nil
	}

	ps.reconnectMu.Lock()
	defer ps.reconnectMu.Unlock()

	if cur := ps.currentPeer(); cur != nil && cur.alive() {
		return cur, nil
	}
	if ps.isClosed() {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}

	prof, resolvedID, err := s.lookupRemoteProfile(ps.ws.HostID)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimSpace(prof.Label)
	if endpoint == "" {
		endpoint = resolvedID
	}

	ps.setHostState(string(remote.StateReconnecting), "")
	s.broadcastRemoteHostState(resolvedID, ps.ws.Root, remote.StateReconnecting, "")

	dialCtx, cancel := context.WithTimeout(ctx, remotePromptReconnectTimeout)
	defer cancel()

	peer, err := s.getBrainPeer(dialCtx, resolvedID, prof)
	if err != nil {
		ps.setHostState(string(remote.StateDown), err.Error())
		s.broadcastRemoteHostState(resolvedID, ps.ws.Root, remote.StateDown, err.Error())
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeHostUnavailable,
			Message: fmt.Sprintf("Cannot reach %s: %v", endpoint, err),
		}
	}

	resumed, rErr := peer.cli.SessionResume(dialCtx, protocol.SessionResumeParams{
		Root: ps.ws.Root,
		Ref:  ps.id,
	})
	if rErr != nil {
		ps.setHostState(string(remote.StateDown), rErr.Error())
		s.broadcastRemoteHostState(resolvedID, ps.ws.Root, remote.StateDown, rErr.Error())
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeHostUnavailable,
			Message: fmt.Sprintf("Cannot reach %s: %v", endpoint, rErr),
		}
	}
	if resumed != nil {
		ps.updateHandle(*resumed)
	}
	if err := ps.rebindPeer(dialCtx, peer, resumed); err != nil {
		ps.setHostState(string(remote.StateDown), err.Error())
		s.broadcastRemoteHostState(resolvedID, ps.ws.Root, remote.StateDown, err.Error())
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeHostUnavailable,
			Message: fmt.Sprintf("Cannot reach %s: %v", endpoint, err),
		}
	}

	ps.setHostState(string(remote.StateReady), "")
	s.broadcastRemoteHostState(resolvedID, ps.ws.Root, remote.StateReady, "")
	return peer, nil
}

func (s *Server) lookupProxiedSession(sessionID string) *proxiedRemoteSession {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	s.mu.Lock()
	ps := s.proxiedSessions[sessionID]
	s.mu.Unlock()
	return ps
}

func (s *Server) latestProxiedSessionLocked(workspaceKey string) *proxiedRemoteSession {
	var best *proxiedRemoteSession
	var bestAt int64
	for _, ps := range s.proxiedSessions {
		if ps.ws.Key() != workspaceKey {
			continue
		}
		at := ps.lastActive.Load()
		if best == nil || at > bestAt || (at == bestAt && ps.id > best.id) {
			best, bestAt = ps, at
		}
	}
	return best
}

func (s *Server) ensureProxiedSession(ctx context.Context, peer *brainRemotePeer, h protocol.SessionHandle, ws storage.Workspace) (*proxiedRemoteSession, error) {
	s.mu.Lock()
	if s.proxiedSessions == nil {
		s.proxiedSessions = make(map[string]*proxiedRemoteSession)
	}
	if existing, ok := s.proxiedSessions[h.SessionID]; ok && existing.currentPeer() == peer && !existing.isClosed() {
		s.mu.Unlock()
		existing.updateHandle(h)
		return existing, nil
	}
	s.mu.Unlock()

	ps := newProxiedRemoteSession(
		peer,
		h,
		ws,
		s.opts.RingMaxEvents,
		s.opts.RingMaxBytes,
		s.opts.SubQueueCap,
		s.opts.CoalesceWindow,
		s.opts.TemporaryOrphanGrace,
		func(deadID string) {
			if s.gchat != nil {
				s.gchat.OnSessionClosed(deadID)
			}
			s.mu.Lock()
			delete(s.proxiedSessions, deadID)
			s.mu.Unlock()
		},
	)
	ps.gchat = s.gchat
	stampBrainRemoteHandle(&ps.handle, ws.HostID, ps.hostStateVal, s.gchat)
	if _, err := peer.cli.SessionAttach(ctx, h.SessionID, 0); err != nil {
		_ = ps.closeLocal()
		return nil, err
	}

	s.mu.Lock()
	if existing, ok := s.proxiedSessions[h.SessionID]; ok && existing.currentPeer() == peer && !existing.isClosed() {
		s.mu.Unlock()
		_ = ps.closeLocal()
		existing.updateHandle(h)
		return existing, nil
	}
	s.proxiedSessions[h.SessionID] = ps
	s.mu.Unlock()

	// Arm the orphan timer right away for temporary sessions in case the client
	// disconnects before completing SessionAttach.
	ps.mu.Lock()
	ps.maybeArmOrphanTimerLocked()
	ps.mu.Unlock()
	return ps, nil
}

// evictBrainHost closes and removes the cached brain-remote peer and every
// active proxied session for hostID. Called when consent is revoked, the host
// is removed, or its SSH destination/port changes so revoked hosts cannot
// continue serving forwarded RPCs.
func (s *Server) evictBrainHost(hostID string) {
	id := strings.TrimSpace(hostID)
	if id == "" {
		return
	}
	s.mu.Lock()
	var peer *brainRemotePeer
	if s.brainPeers != nil {
		peer = s.brainPeers[id]
		delete(s.brainPeers, id)
	}
	var sessions []*proxiedRemoteSession
	for sid, ps := range s.proxiedSessions {
		if ps != nil && ps.ws.HostID == id {
			sessions = append(sessions, ps)
			delete(s.proxiedSessions, sid)
		}
	}
	s.mu.Unlock()

	for _, ps := range sessions {
		if s.gchat != nil {
			s.gchat.OnSessionClosed(ps.id)
		}
		_ = ps.closeLocal()
	}
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.CloseRemoteHost(id)
	}
	// SSH-mode PTYs for this host run in the local termMgr; kill them too so a
	// removed or re-pointed host leaves no live shells behind.
	if s.termMgr != nil {
		s.termMgr.KillHost(id)
	}
	if peer != nil {
		_ = peer.Close()
	}
}

func (s *Server) openBrainRemoteSession(ctx context.Context, ws storage.Workspace, prof config.RemoteHostProfile, p openManagedParams) (*proxiedRemoteSession, bool, error) {
	peer, err := s.getBrainPeer(ctx, ws.HostID, prof)
	if err != nil {
		return nil, false, err
	}

	var handle *protocol.SessionHandle
	if strings.TrimSpace(p.resume) != "" {
		handle, err = peer.cli.SessionResume(ctx, protocol.SessionResumeParams{
			Root:     ws.Root,
			Ref:      p.resume,
			Mode:     p.mode,
			Model:    p.model,
			Approval: p.approval,
			Yolo:     p.yolo,
			ReadOnly: p.readOnly,
		})
	} else {
		handle, err = peer.cli.SessionNew(ctx, protocol.SessionNewParams{
			Root:      ws.Root,
			Mode:      p.mode,
			Model:     p.model,
			Approval:  p.approval,
			Yolo:      p.yolo,
			ReadOnly:  p.readOnly,
			Temporary: p.temporary,
		})
	}
	if err != nil {
		return nil, false, err
	}
	if resolvedWs, wErr := storage.NewRemoteWorkspace(ws.HostID, handle.Root); wErr == nil {
		ws = resolvedWs
	}
	_, _ = storage.ProjectSlug(ws.Key())

	created := handle.Created
	ps, err := s.ensureProxiedSession(ctx, peer, *handle, ws)
	if err != nil {
		return nil, false, err
	}
	return ps, created, nil
}

// registerSessionAware wraps local so any request carrying a sessionId owned by
// a brain-remote proxiedRemoteSession is forwarded transparently to the remote
// host's daemon.
func (s *Server) registerSessionAware(conn *jsonrpc.Conn, method string, local jsonrpc.Handler) {
	s.registerGuarded(conn, method, func(ctx context.Context, raw json.RawMessage) (any, error) {
		fwdRaw := raw
		if method == protocol.MethodInteractionRespond {
			if p := principalFrom(ctx); p.transport == transportTCP {
				fwdRaw = rewriteInteractionClientID(raw, p.certName)
			}
		}
		if len(raw) > 0 {
			var probe struct {
				SessionID string   `json:"sessionId"`
				Path      []string `json:"path"`
				Op        string   `json:"op"`
				Args      string   `json:"args"`
			}
			if json.Unmarshal(raw, &probe) == nil && strings.TrimSpace(probe.SessionID) != "" {
				if ps := s.lookupProxiedSession(probe.SessionID); ps != nil {
					if method == protocol.MethodOpsInvoke {
						pPath := probe.Path
						if len(pPath) == 0 && strings.TrimSpace(probe.Op) != "" {
							pPath = strings.Fields(strings.TrimPrefix(strings.TrimSpace(probe.Op), "/"))
						}
						if len(pPath) > 0 && (strings.EqualFold(pPath[0], "google-chat") || strings.EqualFold(pPath[0], "gchat")) {
							return s.handleOpsInvoke(ctx, raw)
						}
						if principalFrom(ctx).isGoogleChat() && len(pPath) > 0 && isBlockedGoogleChatOp(pPath[0]) {
							return nil, &jsonrpc.RPCError{
								Code:    protocol.ErrCodePermissionDenied,
								Message: fmt.Sprintf("/%s is blocked from Google Chat for security", strings.ToLower(pPath[0])),
							}
						}
					}
					if method == protocol.MethodSessionYolo && principalFrom(ctx).isGoogleChat() && !ps.Handle().Yolo {
						return nil, &jsonrpc.RPCError{
							Code:    protocol.ErrCodePermissionDenied,
							Message: "enabling YOLO mode from Google Chat is blocked for security; enable YOLO in Desktop or a local terminal",
						}
					}
					if proxiedMethodStartsTurn(method, probe.Path) {
						if err := s.checkCanStartTurn(); err != nil {
							return nil, err
						}
					}
					if shouldReconnectProxiedMethod(method) {
						if _, err := s.ensureProxiedPeerConnected(ctx, ps); err != nil {
							return nil, err
						}
					}
					return ps.forwardRPC(ctx, method, fwdRaw)
				}
			}
		}
		res, err := local(ctx, raw)
		if err != nil && method == protocol.MethodInteractionRespond && client.IsRPCErrorCode(err, protocol.ErrCodeAlreadyResolved) {
			s.mu.Lock()
			proxied := make([]*proxiedRemoteSession, 0, len(s.proxiedSessions))
			for _, ps := range s.proxiedSessions {
				if peer := ps.currentPeer(); peer != nil && peer.alive() {
					proxied = append(proxied, ps)
				}
			}
			s.mu.Unlock()
			for _, ps := range proxied {
				if fwdRes, fwdErr := ps.forwardRPC(ctx, method, fwdRaw); fwdErr == nil {
					return fwdRes, nil
				}
			}
		}
		return res, err
	})
}

func (s *Server) listBrainRemoteSessions(ctx context.Context, hostID, root, scope, parentSessionID string, includeArchived bool, prof config.RemoteHostProfile) (*protocol.SessionListResult, error) {
	peer, err := s.getBrainPeer(ctx, hostID, prof)
	if err != nil {
		return nil, err
	}
	res, err := peer.cli.SessionListFiltered(ctx, protocol.SessionListParams{
		Root:            root,
		Scope:           scope,
		IncludeArchived: includeArchived,
		ParentSessionID: parentSessionID,
	})
	if err != nil {
		return nil, err
	}
	out := make([]protocol.SessionSummary, 0, len(res.Sessions))
	for _, item := range res.Sessions {
		item.HostID = hostID
		if s.gchat != nil {
			item.GoogleChatBridged = s.gchat.IsSessionBridged(item.SessionID)
		}
		if item.Root != "" {
			if ws, wErr := storage.NewRemoteWorkspace(hostID, item.Root); wErr == nil {
				if slug, sErr := storage.ProjectSlug(ws.Key()); sErr == nil {
					item.Slug = slug
				}
			}
		}
		out = append(out, item)
	}
	return &protocol.SessionListResult{
		Sessions:    out,
		Checkpoints: res.Checkpoints,
	}, nil
}

func (s *Server) maybeForwardBrainRemoteSettings(ctx context.Context, method, rawScope, rawHostID, rawRoot string, raw json.RawMessage) (any, bool, error) {
	if strings.TrimSpace(rawHostID) == "" && !storage.IsRemoteWorkspaceKey(rawRoot) {
		return nil, false, nil
	}
	if method == protocol.MethodSettingsSet || method == protocol.MethodSettingsClear {
		var keyProbe struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(raw, &keyProbe) == nil && strings.HasPrefix(strings.TrimSpace(keyProbe.Key), "sagittarius.chat.googleChat.") {
			// Google Chat bridge runs on the local daemon, so its global settings
			// must always be stored locally rather than on the remote SSH host.
			return nil, false, nil
		}
	}
	ws, err := s.resolveWorkspaceArg(rawHostID, rawRoot, "root")
	if err != nil {
		return nil, false, nil
	}
	if !ws.IsRemote() {
		return nil, false, nil
	}
	prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
	if err != nil {
		return nil, true, err
	}
	if !prof.BrainRemote.Enabled {
		return nil, false, nil
	}
	ws.HostID = resolvedID
	peer, err := s.getBrainPeer(ctx, ws.HostID, prof)
	if err != nil {
		return nil, true, err
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, true, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	delete(payload, "hostId")
	if strings.TrimSpace(rawScope) == "" || strings.EqualFold(strings.TrimSpace(rawScope), "global") {
		payload["root"] = ""
	} else {
		payload["root"] = ws.Root
	}
	resBytes, err := peer.cli.CallRaw(ctx, method, payload)
	if err != nil {
		return nil, true, err
	}
	if method == protocol.MethodSettingsGet {
		var sg protocol.SettingsGetResult
		if json.Unmarshal(resBytes, &sg) == nil {
			sg.HostID = ws.HostID
			return sg, true, nil
		}
	}
	return resBytes, true, nil
}

func shouldReconnectProxiedMethod(method string) bool {
	return method != protocol.MethodComplete
}

func proxiedMethodStartsTurn(method string, opPath []string) bool {
	switch method {
	case protocol.MethodSessionPrompt, protocol.MethodSessionResumePaused, protocol.MethodPlanRespond:
		return true
	case protocol.MethodOpsInvoke:
		if len(opPath) == 0 {
			return false
		}
		head := strings.ToLower(strings.TrimSpace(opPath[0]))
		if head == "proceed" {
			return true
		}
		if len(opPath) >= 2 && (head == "team" || head == "goal") && strings.EqualFold(strings.TrimSpace(opPath[1]), "resume") {
			return true
		}
		return false
	default:
		return false
	}
}

func isLatestSessionRef(ref string) bool {
	trimmed := strings.TrimSpace(ref)
	return trimmed == "" || trimmed == session.ResumeLatest
}
