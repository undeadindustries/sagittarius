package remote

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/symbols"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// ConnState describes the lifecycle state of a pooled remote SSH ToolHost.
type ConnState string

const (
	StateIdle         ConnState = "idle"
	StateConnecting   ConnState = "connecting"
	StateReady        ConnState = "ready"
	StateReconnecting ConnState = "reconnecting"
	StateDown         ConnState = "down"
)

const (
	defaultInitialReconnectDelay = 500 * time.Millisecond
	defaultMaxReconnectDelay     = 10 * time.Second
	defaultMaxReconnectAttempts  = 10
)

// ConnStatePriority orders connection states so degraded or recovering links
// take precedence over healthy or idle ones when summarizing a multi-workspace
// host.
func ConnStatePriority(st ConnState) int {
	switch st {
	case StateDown:
		return 4
	case StateReconnecting:
		return 3
	case StateConnecting:
		return 2
	case StateReady:
		return 1
	default:
		return 0
	}
}

// StateEvent reports a transition in a remote host entry's connection state.
type StateEvent struct {
	HostID        string
	Root          string
	State         ConnState
	LastError     string
	RemoteOS      string
	RemoteArch    string
	RemoteVersion string
}

// PoolOptions configures a remote ToolHost connection Pool.
type PoolOptions struct {
	BatchMode             bool
	SSHBinary             string
	ControlDir            string
	ClientVersion         string
	BaseEnv               []string
	OnStateChange         func(StateEvent)
	InitialReconnectDelay time.Duration
	MaxReconnectDelay     time.Duration
	MaxReconnectAttempts  int
}

// AcquireRequest describes a workspace connection requested from Pool.Acquire.
type AcquireRequest struct {
	HostID    string
	Root      string
	RunAsUser string
	Profile   config.RemoteHostProfile
	Policy    protocol.HostPolicy
}

// Pool manages refcounted SSH `sagittarius proxy` connections keyed by
// `(hostID, cleanRoot, runAsUser)` so multiple sessions on the same remote
// project share one multiplexed JSON-RPC link and automatically reconnect after
// transient network drops.
type Pool struct {
	opts PoolOptions
	// dialFunc overrides poolEntry.dialOnce in tests so reconnect and eviction
	// lifecycles can be tested deterministically without spawning ssh.
	dialFunc func(ctx context.Context, e *poolEntry) (*toolhost.RemoteHost, *SSHStream, error)

	mu      sync.Mutex
	entries map[string]*poolEntry
	closed  bool
}

type poolEntry struct {
	pool      *Pool
	key       string
	hostID    string
	root      string
	runAsUser string
	profile   config.RemoteHostProfile
	policy    protocol.HostPolicy

	mu            sync.Mutex
	cond          *sync.Cond
	wg            sync.WaitGroup
	refs          int
	state         ConnState
	lastErr       string
	remoteOS      string
	remoteArch    string
	remoteVersion string
	host          *toolhost.RemoteHost
	stream        *SSHStream
	hasConnected  bool
	reconnecting  bool
	closed        bool
	closedCh      chan struct{}
	closeChOnce   sync.Once
	wakeCh        chan struct{}

	// watchMu serializes every fs.watch/fs.unwatch RPC for this entry
	// (Lease.WatchFS, Lease.UnwatchFS, reapplyFSWatchAfterReconnect) so the
	// remembered watchTargets and the proxy's live watch set cannot diverge
	// when a reconnect re-apply races a caller's update. Lock order: watchMu
	// before mu; mu is never held across the RPC.
	watchMu        sync.Mutex
	watchTargets   *protocol.HostFSWatchParams
	watchSubs      map[uint64]func(protocol.HostEvent)
	nextWatchSubID uint64
}

// NewPool constructs an empty remote ToolHost connection pool.
func NewPool(opts PoolOptions) *Pool {
	return &Pool{
		opts:    opts,
		entries: make(map[string]*poolEntry),
	}
}

func poolKey(hostID, root, runAsUser string) string {
	return hostID + "\x00" + CleanRemotePath(root) + "\x00" + strings.TrimSpace(runAsUser)
}

// EvictWorkspace closes and removes all pooled connections for (hostID, root)
// regardless of runAsUser so switching per-workspace elevation forces fresh
// proxy connections under the new user.
func (p *Pool) EvictWorkspace(hostID, root string) {
	if p == nil {
		return
	}
	cleanRoot := CleanRemotePath(root)
	p.mu.Lock()
	var evicted []*poolEntry
	for k, e := range p.entries {
		if e.hostID == hostID && e.root == cleanRoot {
			evicted = append(evicted, e)
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()

	for _, e := range evicted {
		e.shutdown()
	}
}

// EvictHost closes and removes all pooled connections for hostID across every
// workspace and runAsUser so editing or removing a host profile stops any
// active watchHost or reconnectLoop goroutines before stale credentials or
// endpoints can be redialed.
func (p *Pool) EvictHost(hostID string) {
	if p == nil {
		return
	}
	id := strings.TrimSpace(hostID)
	if id == "" {
		return
	}
	p.mu.Lock()
	var evicted []*poolEntry
	for k, e := range p.entries {
		if e.hostID == id {
			evicted = append(evicted, e)
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()

	for _, e := range evicted {
		e.shutdown()
	}
}

// HostSnapshot returns the deterministic aggregate state for every active or
// cached host ID, prioritizing degraded/reconnecting states over ready/idle
// ones and breaking ties by workspace root so map iteration order never leaks.
func (p *Pool) HostSnapshot() map[string]StateEvent {
	p.mu.Lock()
	entries := make([]*poolEntry, 0, len(p.entries))
	for _, e := range p.entries {
		entries = append(entries, e)
	}
	p.mu.Unlock()

	out := make(map[string]StateEvent, len(entries))
	for _, e := range entries {
		ev := e.snapshot()
		prev, exists := out[ev.HostID]
		if !exists {
			out[ev.HostID] = ev
			continue
		}
		evPrio := ConnStatePriority(ev.State)
		prevPrio := ConnStatePriority(prev.State)
		if evPrio > prevPrio || (evPrio == prevPrio && ev.Root < prev.Root) {
			out[ev.HostID] = ev
		}
	}
	return out
}

// TryReconnectHost triggers one non-blocking reconnect probe on every pooled
// workspace entry for hostID currently stuck in StateDown.
func (p *Pool) TryReconnectHost(hostID string) {
	if p == nil || hostID == "" {
		return
	}
	p.mu.Lock()
	var targets []*poolEntry
	for _, e := range p.entries {
		if e.hostID == hostID {
			targets = append(targets, e)
		}
	}
	p.mu.Unlock()

	for _, e := range targets {
		e.tryAsyncReconnect()
	}
}

// Acquire returns a refcounted Lease implementing tools.Host for req. Calling
// Lease.Release decrements the reference count and closes the SSH link when the
// last session on `(hostID, root)` closes.
func (p *Pool) Acquire(ctx context.Context, req AcquireRequest) (*Lease, error) {
	runAsUser, err := config.ValidateRunAsUser(req.RunAsUser)
	if err != nil {
		return nil, fmt.Errorf("acquire remote host: %w", err)
	}
	cleanRoot := CleanRemotePath(req.Root)
	key := poolKey(req.HostID, cleanRoot, runAsUser)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("remote pool is closed")
	}
	e, ok := p.entries[key]
	if !ok {
		e = &poolEntry{
			pool:      p,
			key:       key,
			hostID:    req.HostID,
			root:      cleanRoot,
			runAsUser: runAsUser,
			profile:   req.Profile,
			policy:    req.Policy,
			state:     StateIdle,
			closedCh:  make(chan struct{}),
			wakeCh:    make(chan struct{}, 1),
		}
		e.cond = sync.NewCond(&e.mu)
		p.entries[key] = e
	}
	e.mu.Lock()
	e.refs++
	e.profile = req.Profile
	e.policy = req.Policy
	e.mu.Unlock()
	p.mu.Unlock()

	if _, err := e.ensureConnected(ctx); err != nil {
		p.releaseEntry(e)
		return nil, err
	}

	return &Lease{entry: e}, nil
}

// Close tears down all pooled SSH connections immediately.
func (p *Pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	entries := make([]*poolEntry, 0, len(p.entries))
	for k, e := range p.entries {
		entries = append(entries, e)
		delete(p.entries, k)
	}
	p.mu.Unlock()

	for _, e := range entries {
		e.shutdown()
	}
	return nil
}

func (p *Pool) releaseEntry(e *poolEntry) {
	e.mu.Lock()
	e.refs--
	remaining := e.refs
	e.mu.Unlock()
	if remaining > 0 {
		return
	}

	p.mu.Lock()
	e.mu.Lock()
	if e.refs <= 0 && !e.closed {
		e.closed = true
		delete(p.entries, e.key)
		e.mu.Unlock()
		p.mu.Unlock()
		e.shutdown()
		return
	}
	e.mu.Unlock()
	p.mu.Unlock()
}

func (e *poolEntry) snapshotLocked() StateEvent {
	return StateEvent{
		HostID:        e.hostID,
		Root:          e.root,
		State:         e.state,
		LastError:     e.lastErr,
		RemoteOS:      e.remoteOS,
		RemoteArch:    e.remoteArch,
		RemoteVersion: e.remoteVersion,
	}
}

func (e *poolEntry) snapshot() StateEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked()
}

func (e *poolEntry) notifyState() {
	if e.pool.opts.OnStateChange == nil {
		return
	}
	e.notifyStateEvent(e.snapshot())
}

func (e *poolEntry) notifyStateEvent(ev StateEvent) {
	if e.pool.opts.OnStateChange == nil {
		return
	}
	e.pool.opts.OnStateChange(ev)
}

func (e *poolEntry) signalClosed() {
	if e.closedCh == nil {
		return
	}
	e.closeChOnce.Do(func() {
		close(e.closedCh)
	})
}

func (e *poolEntry) signalWake() {
	if e.wakeCh == nil {
		return
	}
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *poolEntry) shutdown() {
	e.mu.Lock()
	e.closed = true
	e.signalClosed()
	rh := e.host
	st := e.stream
	e.host = nil
	e.stream = nil
	e.state = StateIdle
	e.watchTargets = nil
	e.watchSubs = nil
	e.cond.Broadcast()
	e.mu.Unlock()

	if rh != nil {
		_ = rh.Close()
	}
	if st != nil {
		_ = st.Close()
	}
	e.wg.Wait()
}

func (e *poolEntry) dialContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	if e.closedCh == nil {
		return ctx, cancel
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-e.closedCh:
			cancel()
		case <-ctx.Done():
		case <-done:
		}
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			close(done)
			cancel()
		})
	}
}

func (e *poolEntry) ensureConnected(ctx context.Context) (*toolhost.RemoteHost, error) {
	stop := context.AfterFunc(ctx, func() {
		e.mu.Lock()
		e.cond.Broadcast()
		e.mu.Unlock()
	})
	defer stop()

	e.mu.Lock()
	for e.reconnecting && !e.closed {
		if ctx.Err() != nil {
			lastErr := strings.TrimSpace(e.lastErr)
			e.mu.Unlock()
			if lastErr != "" && !errors.Is(ctx.Err(), context.Canceled) {
				return nil, fmt.Errorf("%s (%w)", lastErr, ctx.Err())
			}
			return nil, ctx.Err()
		}
		e.signalWake()
		e.cond.Wait()
	}
	if e.closed {
		e.mu.Unlock()
		return nil, toolhost.ErrHostUnavailable
	}
	if e.host != nil && e.state == StateReady {
		rh := e.host
		e.mu.Unlock()
		return rh, nil
	}

	e.reconnecting = true
	if e.hasConnected || e.state == StateDown {
		e.state = StateReconnecting
	} else {
		e.state = StateConnecting
	}
	e.mu.Unlock()
	e.notifyState()

	rh, st, err := e.dialOnce(ctx)
	var info tools.HostInfo
	if err == nil && rh != nil {
		info, _ = rh.Info(ctx)
	}

	e.mu.Lock()
	e.reconnecting = false
	if e.closed {
		e.cond.Broadcast()
		e.mu.Unlock()
		if rh != nil {
			_ = rh.Close()
		}
		if st != nil {
			_ = st.Close()
		}
		return nil, toolhost.ErrHostUnavailable
	}
	if err != nil {
		e.state = StateDown
		e.lastErr = err.Error()
		e.cond.Broadcast()
		e.mu.Unlock()
		e.notifyState()
		return nil, err
	}
	e.host = rh
	e.stream = st
	rh.SetFSWatchHandler(e.dispatchFSWatchEvent)
	e.hasConnected = true
	e.state = StateReady
	e.lastErr = ""
	e.remoteOS = info.OS
	e.remoteArch = info.Arch
	e.remoteVersion = rh.HostVersion()
	hasWatch := e.watchTargets != nil
	ev := e.snapshotLocked()
	e.cond.Broadcast()
	ready := make(chan struct{})
	e.wg.Go(func() {
		<-ready
		e.watchHost(rh)
	})
	if hasWatch {
		e.wg.Go(func() {
			<-ready
			e.reapplyFSWatchAfterReconnect(rh)
		})
	}
	e.mu.Unlock()
	defer close(ready)
	e.notifyStateEvent(ev)
	return rh, nil
}

func (e *poolEntry) watchHost(rh *toolhost.RemoteHost) {
	<-rh.Done()
	e.handleUnexpectedDrop(rh, rh.ServeErr())
}

func (e *poolEntry) dialOnce(ctx context.Context) (*toolhost.RemoteHost, *SSHStream, error) {
	if e.pool != nil && e.pool.dialFunc != nil {
		return e.pool.dialFunc(ctx, e)
	}
	e.mu.Lock()
	prof := e.profile
	policy := e.policy
	e.mu.Unlock()

	remoteCmd, err := BuildRemoteProxyCommand(prof.ProxyPath, e.root, e.runAsUser)
	if err != nil {
		return nil, nil, err
	}
	controlMaster := true
	if prof.ControlMaster != nil {
		controlMaster = *prof.ControlMaster
	}

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	// OpenSSH subprocess lifetime is bound to StartSSH's ctx via exec.CommandContext,
	// so keep it on context.Background() past the caller's connect context.
	// Native GCP IAP uses ctx only during token/GCE/WebSocket/SSH handshakes and
	// leaves the multiplexed client and session decoupled once started.
	startCtx := context.Background()
	if prof.IAP != nil {
		startCtx = ctx
	}
	stream, err := StartSSH(startCtx, SSHDialOptions{
		Destination:   prof.SSH,
		IAP:           prof.IAP,
		Port:          prof.Port,
		RemoteCommand: remoteCmd,
		BatchMode:     e.pool.opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    e.pool.opts.ControlDir,
		SSHBinary:     e.pool.opts.SSHBinary,
		BaseEnv:       e.pool.opts.BaseEnv,
		RunAsUser:     e.runAsUser,
	})
	if err != nil {
		return nil, nil, err
	}

	rh, err := toolhost.Connect(ctx, stream, toolhost.RemoteOptions{
		HostID:        e.hostID,
		ClientVersion: e.pool.opts.ClientVersion,
		Policy:        policy,
	})
	if err != nil {
		_ = stream.Close()
		return nil, nil, stream.FormatError(err)
	}
	return rh, stream, nil
}

func (e *poolEntry) handleUnexpectedDrop(dropped *toolhost.RemoteHost, dropErr error) {
	e.mu.Lock()
	if e.closed || e.host != dropped {
		e.mu.Unlock()
		return
	}
	oldStream := e.stream
	e.host = nil
	e.stream = nil
	if e.reconnecting {
		e.mu.Unlock()
		if oldStream != nil {
			_ = oldStream.Close()
		}
		return
	}
	e.reconnecting = true
	e.state = StateReconnecting
	if dropErr != nil {
		e.lastErr = dropErr.Error()
	}
	ev := e.snapshotLocked()
	ready := make(chan struct{})
	e.wg.Go(func() {
		<-ready
		e.reconnectLoop()
	})
	e.mu.Unlock()
	defer close(ready)

	if oldStream != nil {
		_ = oldStream.Close()
	}
	e.notifyStateEvent(ev)
}

func (e *poolEntry) reconnectSettings() (initialDelay, maxDelay time.Duration, attempts int) {
	initialDelay = e.pool.opts.InitialReconnectDelay
	if initialDelay <= 0 {
		initialDelay = defaultInitialReconnectDelay
	}
	maxDelay = e.pool.opts.MaxReconnectDelay
	if maxDelay <= 0 {
		maxDelay = defaultMaxReconnectDelay
	}
	attempts = e.pool.opts.MaxReconnectAttempts
	if attempts <= 0 {
		attempts = defaultMaxReconnectAttempts
	}
	return initialDelay, maxDelay, attempts
}

func (e *poolEntry) tryAsyncReconnect() {
	e.mu.Lock()
	if e.closed || e.reconnecting || e.state != StateDown {
		e.mu.Unlock()
		return
	}
	e.reconnecting = true
	e.state = StateReconnecting
	ev := e.snapshotLocked()
	ready := make(chan struct{})
	e.wg.Go(func() {
		<-ready
		e.reconnectOnceFromDown()
	})
	e.mu.Unlock()
	defer close(ready)
	e.notifyStateEvent(ev)
}

func (e *poolEntry) reconnectOnceFromDown() {
	dialCtx, cancel := e.dialContext(15 * time.Second)
	rh, st, err := e.dialOnce(dialCtx)
	cancel()

	if err == nil {
		info, _ := rh.Info(context.Background())
		e.mu.Lock()
		if e.closed {
			e.reconnecting = false
			e.cond.Broadcast()
			e.mu.Unlock()
			if rh != nil {
				_ = rh.Close()
			}
			if st != nil {
				_ = st.Close()
			}
			return
		}
		e.host = rh
		e.stream = st
		rh.SetFSWatchHandler(e.dispatchFSWatchEvent)
		e.hasConnected = true
		e.reconnecting = false
		e.state = StateReady
		e.lastErr = ""
		e.remoteOS = info.OS
		e.remoteArch = info.Arch
		e.remoteVersion = rh.HostVersion()
		hasWatch := e.watchTargets != nil
		ev := e.snapshotLocked()
		e.cond.Broadcast()
		ready := make(chan struct{})
		e.wg.Go(func() {
			<-ready
			e.watchHost(rh)
		})
		if hasWatch {
			e.wg.Go(func() {
				<-ready
				e.reapplyFSWatchAfterReconnect(rh)
			})
		}
		e.mu.Unlock()
		defer close(ready)
		e.notifyStateEvent(ev)
		return
	}

	e.mu.Lock()
	e.reconnecting = false
	if !e.closed {
		e.state = StateDown
		e.lastErr = err.Error()
	}
	e.cond.Broadcast()
	e.mu.Unlock()
	if !e.isClosed() {
		e.notifyState()
	}
}

func (e *poolEntry) isClosed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed
}

func (e *poolEntry) reconnectLoop() {
	delay, maxDelay, maxAttempts := e.reconnectSettings()
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if e.isClosed() {
			return
		}
		if attempt > 1 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-e.wakeCh:
				timer.Stop()
			case <-e.closedCh:
				timer.Stop()
				return
			}
			delay = min(delay*2, maxDelay)
		}

		dialCtx, cancel := e.dialContext(15 * time.Second)
		rh, st, err := e.dialOnce(dialCtx)
		cancel()
		if err == nil {
			info, _ := rh.Info(context.Background())
			e.mu.Lock()
			if e.closed {
				e.reconnecting = false
				e.cond.Broadcast()
				e.mu.Unlock()
				if rh != nil {
					_ = rh.Close()
				}
				if st != nil {
					_ = st.Close()
				}
				return
			}
			e.host = rh
			e.stream = st
			rh.SetFSWatchHandler(e.dispatchFSWatchEvent)
			e.hasConnected = true
			e.reconnecting = false
			e.state = StateReady
			e.lastErr = ""
			e.remoteOS = info.OS
			e.remoteArch = info.Arch
			e.remoteVersion = rh.HostVersion()
			hasWatch := e.watchTargets != nil
			ev := e.snapshotLocked()
			e.cond.Broadcast()
			ready := make(chan struct{})
			e.wg.Go(func() {
				<-ready
				e.watchHost(rh)
			})
			if hasWatch {
				e.wg.Go(func() {
					<-ready
					e.reapplyFSWatchAfterReconnect(rh)
				})
			}
			e.mu.Unlock()
			defer close(ready)
			e.notifyStateEvent(ev)
			return
		}

		e.mu.Lock()
		e.lastErr = err.Error()
		e.mu.Unlock()
	}

	e.mu.Lock()
	e.reconnecting = false
	if !e.closed {
		e.state = StateDown
	}
	e.cond.Broadcast()
	e.mu.Unlock()
	if !e.isClosed() {
		e.notifyState()
	}
}

// Lease is a refcounted handle to a pooled remote ToolHost implementing
// tools.Host and its optional accelerator interfaces.
type Lease struct {
	entry       *poolEntry
	releaseOnce sync.Once
}

var _ config.PooledProjectFS = (*Lease)(nil)

// ProjectFSPoolEntry reports the underlying pool entry and whether it remains
// open so config.ProjectStore treats sibling leases over the same live SSH
// ToolHost as identical without re-reading project settings on every RPC.
func (l *Lease) ProjectFSPoolEntry() (any, bool) {
	if l == nil || l.entry == nil {
		return nil, false
	}
	l.entry.mu.Lock()
	closed := l.entry.closed
	l.entry.mu.Unlock()
	if closed {
		return nil, false
	}
	return l.entry, true
}

// Release decrements the pool reference count for this workspace.
func (l *Lease) Release() {
	if l == nil || l.entry == nil {
		return
	}
	l.releaseOnce.Do(func() {
		l.entry.pool.releaseEntry(l.entry)
	})
}

// State returns the current connection state snapshot of the underlying host.
func (l *Lease) State() StateEvent {
	if l == nil || l.entry == nil {
		return StateEvent{State: StateDown}
	}
	return l.entry.snapshot()
}

// TryReconnect starts a single non-blocking reconnect attempt if the lease's
// underlying SSH link is currently in StateDown.
func (l *Lease) TryReconnect() {
	if l == nil || l.entry == nil {
		return
	}
	l.entry.tryAsyncReconnect()
}

// EnsureConnected verifies that the underlying SSH ToolHost link is ready,
// waking or triggering a reconnect when the link is degraded or down. It
// returns nil immediately when the connection is already StateReady.
func (l *Lease) EnsureConnected(ctx context.Context) error {
	if l == nil || l.entry == nil {
		return toolhost.ErrHostUnavailable
	}
	_, err := l.entry.ensureConnected(ctx)
	return err
}

// HostDone returns a channel that closes when the lease's active RemoteHost
// transport disconnects (or immediately if no connection is active).
func (l *Lease) HostDone() <-chan struct{} {
	if l == nil || l.entry == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	l.entry.mu.Lock()
	h := l.entry.host
	closedCh := l.entry.closedCh
	l.entry.mu.Unlock()
	if h != nil {
		return h.Done()
	}
	return closedCh
}

// SupportsFSWatch reports whether the active remote proxy advertised fs.watch.
func (l *Lease) SupportsFSWatch() bool {
	if l == nil || l.entry == nil {
		return false
	}
	l.entry.mu.Lock()
	h := l.entry.host
	l.entry.mu.Unlock()
	return h != nil && h.SupportsFSWatch()
}

// WatchFS configures focused filesystem watching on the pooled remote proxy
// and remembers the target set so automatic SSH reconnects re-apply it.
//
// The targets are published before the RPC (under watchMu) so a reconnect
// re-apply queued behind this call always sees the newest set; on failure the
// previous set is restored because the caller treats the update as rejected.
func (l *Lease) WatchFS(ctx context.Context, params protocol.HostFSWatchParams) (protocol.HostFSWatchResult, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return protocol.HostFSWatchResult{}, err
	}
	e := l.entry
	e.watchMu.Lock()
	defer e.watchMu.Unlock()

	cp := cloneHostFSWatchParams(params)
	e.mu.Lock()
	prev := e.watchTargets
	if !e.closed {
		e.watchTargets = &cp
	}
	e.mu.Unlock()

	res, err := h.WatchFS(ctx, params)
	if err != nil {
		e.mu.Lock()
		if !e.closed {
			e.watchTargets = prev
		}
		e.mu.Unlock()
		return protocol.HostFSWatchResult{}, fmt.Errorf("remote fs watch: %w", err)
	}
	return res, nil
}

// UnwatchFS clears the remembered watch targets and stops remote watching.
func (l *Lease) UnwatchFS(ctx context.Context) error {
	if l == nil || l.entry == nil {
		return nil
	}
	e := l.entry
	e.watchMu.Lock()
	defer e.watchMu.Unlock()
	e.mu.Lock()
	e.watchTargets = nil
	h := e.host
	e.mu.Unlock()
	if h == nil {
		return nil
	}
	if err := h.UnwatchFS(ctx); err != nil {
		return fmt.Errorf("remote fs unwatch: %w", err)
	}
	return nil
}

// SubscribeFSWatch registers fn to receive EventHostFSChanged notifications
// from the pooled remote proxy (including synthetic catch-up overflows after
// SSH reconnects) and returns an idempotent unsubscribe function.
func (l *Lease) SubscribeFSWatch(fn func(protocol.HostEvent)) func() {
	if l == nil || l.entry == nil || fn == nil {
		return func() {}
	}
	e := l.entry
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return func() {}
	}
	if e.watchSubs == nil {
		e.watchSubs = make(map[uint64]func(protocol.HostEvent))
	}
	e.nextWatchSubID++
	id := e.nextWatchSubID
	e.watchSubs[id] = fn
	e.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Lock()
			delete(e.watchSubs, id)
			e.mu.Unlock()
		})
	}
}

func (e *poolEntry) dispatchFSWatchEvent(ev protocol.HostEvent) {
	e.mu.Lock()
	if len(e.watchSubs) == 0 {
		e.mu.Unlock()
		return
	}
	subs := make([]func(protocol.HostEvent), 0, len(e.watchSubs))
	for _, fn := range e.watchSubs {
		subs = append(subs, fn)
	}
	e.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

// reapplyFSWatchAfterReconnect re-sends the remembered watch targets to a
// freshly reconnected proxy. It runs under watchMu so it cannot interleave
// with a caller's WatchFS/UnwatchFS; it re-reads the targets after acquiring
// the lock and skips when they were cleared or a newer reconnect superseded rh.
func (e *poolEntry) reapplyFSWatchAfterReconnect(rh *toolhost.RemoteHost) {
	if rh == nil || !rh.SupportsFSWatch() {
		return
	}
	e.watchMu.Lock()
	defer e.watchMu.Unlock()
	e.mu.Lock()
	if e.closed || e.host != rh || e.watchTargets == nil {
		e.mu.Unlock()
		return
	}
	targets := cloneHostFSWatchParams(*e.watchTargets)
	e.mu.Unlock()

	ctx, cancel := e.dialContext(10 * time.Second)
	defer cancel()
	if _, err := rh.WatchFS(ctx, targets); err != nil {
		return
	}
	e.dispatchFSWatchEvent(protocol.HostEvent{
		Type:       protocol.EventHostFSChanged,
		Overflow:   true,
		GitChanged: true,
	})
}

func cloneHostFSWatchParams(p protocol.HostFSWatchParams) protocol.HostFSWatchParams {
	return protocol.HostFSWatchParams{
		Dirs:     slices.Clone(p.Dirs),
		Files:    slices.Clone(p.Files),
		WatchGit: p.WatchGit,
	}
}

func (l *Lease) activeHost(ctx context.Context) (*toolhost.RemoteHost, error) {
	if l == nil || l.entry == nil {
		return nil, toolhost.ErrHostUnavailable
	}
	return l.entry.ensureConnected(ctx)
}

func (l *Lease) activeHostDefault() (*toolhost.RemoteHost, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return l.activeHost(ctx)
}

func (l *Lease) Info(ctx context.Context) (tools.HostInfo, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return tools.HostInfo{}, err
	}
	return h.Info(ctx)
}

func (l *Lease) Env(ctx context.Context) ([]string, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return nil, err
	}
	return h.Env(ctx)
}

func (l *Lease) LookPath(env []string, name string) (string, error) {
	h, err := l.activeHostDefault()
	if err != nil {
		return "", err
	}
	return h.LookPath(env, name)
}

func (l *Lease) ReadFile(path string) ([]byte, error) {
	h, err := l.activeHostDefault()
	if err != nil {
		return nil, err
	}
	return h.ReadFile(path)
}

func (l *Lease) ReadFileRange(path string, offset int64, length int) ([]byte, error) {
	h, err := l.activeHostDefault()
	if err != nil {
		return nil, err
	}
	return h.ReadFileRange(path, offset, length)
}

func (l *Lease) WriteFile(path string, data []byte, perm fs.FileMode) error {
	h, err := l.activeHostDefault()
	if err != nil {
		return err
	}
	return h.WriteFile(path, data, perm)
}

// BeginStagedWrite implements tools.StagedWriter, pinning the upload handle to
// the active RemoteHost instance so mid-upload disconnects fail closed instead
// of sending an unknown uploadId to a reconnected proxy.
func (l *Lease) BeginStagedWrite(ctx context.Context, path string, perm fs.FileMode) (tools.StagedUpload, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return nil, err
	}
	return h.BeginStagedWrite(ctx, path, perm)
}

func (l *Lease) Stat(path string) (fs.FileInfo, error) {
	h, err := l.activeHostDefault()
	if err != nil {
		return nil, err
	}
	return h.Stat(path)
}

func (l *Lease) Lstat(path string) (fs.FileInfo, error) {
	h, err := l.activeHostDefault()
	if err != nil {
		return nil, err
	}
	return h.Lstat(path)
}

func (l *Lease) ReadDir(path string) ([]fs.DirEntry, error) {
	h, err := l.activeHostDefault()
	if err != nil {
		return nil, err
	}
	return h.ReadDir(path)
}

func (l *Lease) MkdirAll(path string, perm fs.FileMode) error {
	h, err := l.activeHostDefault()
	if err != nil {
		return err
	}
	return h.MkdirAll(path, perm)
}

func (l *Lease) Remove(path string) error {
	h, err := l.activeHostDefault()
	if err != nil {
		return err
	}
	return h.Remove(path)
}

func (l *Lease) Rename(oldPath, newPath string) error {
	h, err := l.activeHostDefault()
	if err != nil {
		return err
	}
	return h.Rename(oldPath, newPath)
}

func (l *Lease) EvalSymlinks(path string) (string, error) {
	h, err := l.activeHostDefault()
	if err != nil {
		return "", err
	}
	return h.EvalSymlinks(path)
}

func (l *Lease) WalkFiles(ctx context.Context, root string, skipDirs map[string]bool, maxEntries int) ([]string, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return nil, err
	}
	return h.WalkFiles(ctx, root, skipDirs, maxEntries)
}

func (l *Lease) FindSymbols(ctx context.Context, searchPath, symbolQuery, kind string, maxResults int) (int, []symbols.Tag, bool, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return 0, nil, false, err
	}
	return h.FindSymbols(ctx, searchPath, symbolQuery, kind, maxResults)
}

func (l *Lease) ProcessAlive(pid int) bool {
	h, err := l.activeHostDefault()
	if err != nil {
		return false
	}
	return h.ProcessAlive(pid)
}

func (l *Lease) KillProcess(pid, pgid int) error {
	h, err := l.activeHostDefault()
	if err != nil {
		return err
	}
	return h.KillProcess(pid, pgid)
}

func (l *Lease) Command(ctx context.Context, spec tools.ProcessSpec) (tools.Process, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return nil, err
	}
	return h.Command(ctx, spec)
}

func (l *Lease) StartPTY(ctx context.Context, spec tools.ProcessSpec) (tools.PTYProcess, error) {
	h, err := l.activeHost(ctx)
	if err != nil {
		return nil, err
	}
	return h.StartPTY(ctx, spec)
}
