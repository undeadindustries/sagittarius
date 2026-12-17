package daemon

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/fswatch"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	fsWatchSubQueueCap    = 64
	fsWatchUnwatchTimeout = 3 * time.Second
)

type fsWatchTargets struct {
	dirs     []string
	files    []string
	watchGit bool
}

// fsWatchSub buffers workspace-scoped files_changed notifications for one
// JSON-RPC client connection so slow readers never stall OS watcher threads or
// peer subscribers.
type fsWatchSub struct {
	conn    *jsonrpc.Conn
	ctx     context.Context
	cancel  context.CancelFunc
	targets fsWatchTargets

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []protocol.Event
	closed bool
	done   chan struct{}
}

func newFSWatchSub(conn *jsonrpc.Conn, targets fsWatchTargets) *fsWatchSub {
	ctx, cancel := context.WithCancel(context.Background())
	sub := &fsWatchSub{
		conn:    conn,
		ctx:     ctx,
		cancel:  cancel,
		targets: targets,
		done:    make(chan struct{}),
	}
	sub.cond = sync.NewCond(&sub.mu)
	go sub.pump()
	return sub
}

func (sub *fsWatchSub) enqueue(ev protocol.Event) {
	sub.mu.Lock()
	if sub.closed {
		sub.mu.Unlock()
		return
	}
	if len(sub.queue) >= fsWatchSubQueueCap {
		last := &sub.queue[len(sub.queue)-1]
		last.Paths = nil
		last.Overflow = true
		last.GitChanged = last.GitChanged || ev.GitChanged
	} else {
		sub.queue = append(sub.queue, ev)
	}
	sub.cond.Signal()
	sub.mu.Unlock()
}

func (sub *fsWatchSub) pump() {
	defer close(sub.done)
	for {
		sub.mu.Lock()
		for len(sub.queue) == 0 && !sub.closed {
			sub.cond.Wait()
		}
		if sub.closed {
			sub.mu.Unlock()
			return
		}
		ev := sub.queue[0]
		sub.queue = sub.queue[1:]
		if len(sub.queue) == 0 {
			sub.queue = sub.queue[:0]
		}
		sub.mu.Unlock()

		// Best-effort notification: a disconnected client is detached on EOF.
		_ = sub.conn.Notify(sub.ctx, protocol.NotifyEvent, ev)
	}
}

func (sub *fsWatchSub) close() {
	sub.mu.Lock()
	if sub.closed {
		sub.mu.Unlock()
		return
	}
	sub.closed = true
	sub.queue = nil
	sub.cond.Broadcast()
	sub.mu.Unlock()
	// Return without blocking on <-sub.done (matching subscriber.Close and
	// brainTermSub.closeImmediate): conn.Notify writes on a stalled/half-closed
	// socket unblock only when conn.Close() runs, not when ctx cancels.
	sub.cancel()
}

// fsWatchLease captures the optional fs.watch methods implemented by pooled
// ToolHost leases (remote SSH leases and elevated local sudo leases).
type fsWatchLease interface {
	SupportsFSWatch() bool
	WatchFS(ctx context.Context, params protocol.HostFSWatchParams) (protocol.HostFSWatchResult, error)
	UnwatchFS(ctx context.Context) error
	Release()
}

type workspaceWatch struct {
	mgr  *fsWatchManager
	key  string
	ws   storage.Workspace
	kind string // "local" | "local-sudo" | "ssh" | "brain-remote"

	// opMu serializes backend creation, target reconciliation, and teardown for
	// this workspace. It is never acquired by event broadcast callbacks.
	opMu         sync.Mutex
	localWatcher *fswatch.Watcher
	lease        *remote.Lease
	sudoLease    fsWatchLease
	unsubLease   func()
	dead         bool

	// subsMu protects subs and peer so event fan-out never blocks on backend RPCs.
	subsMu sync.Mutex
	peer   *brainRemotePeer
	subs   map[*jsonrpc.Conn]*fsWatchSub
}

func newWorkspaceWatch(mgr *fsWatchManager, key string, ws storage.Workspace, kind string) *workspaceWatch {
	return &workspaceWatch{
		mgr:  mgr,
		key:  key,
		ws:   ws,
		kind: kind,
		subs: make(map[*jsonrpc.Conn]*fsWatchSub),
	}
}

func (ww *workspaceWatch) broadcast(ev protocol.Event) {
	ev.SessionID = ""
	ev.Type = protocol.EventFilesChanged
	ev.HostID = ww.ws.HostID
	ev.Root = ww.ws.Root

	ww.subsMu.Lock()
	if len(ww.subs) == 0 {
		ww.subsMu.Unlock()
		return
	}
	targets := make([]*fsWatchSub, 0, len(ww.subs))
	for _, sub := range ww.subs {
		targets = append(targets, sub)
	}
	ww.subsMu.Unlock()

	for _, sub := range targets {
		sub.enqueue(ev)
	}
}

func (ww *workspaceWatch) onLocalBatch(b fswatch.Batch) {
	ww.broadcast(protocol.Event{
		Paths:      b.Paths,
		GitChanged: b.GitChanged,
		Overflow:   b.Overflow,
	})
}

func (ww *workspaceWatch) onRemoteHostEvent(ev protocol.HostEvent) {
	if ev.Type != protocol.EventHostFSChanged {
		return
	}
	ww.broadcast(protocol.Event{
		Paths:      ev.Paths,
		GitChanged: ev.GitChanged,
		Overflow:   ev.Overflow,
	})
}

func (ww *workspaceWatch) unionTargetsLocked() (dirs []string, files []string, watchGit bool, capped bool) {
	dirSet := make(map[string]struct{})
	fileSet := make(map[string]struct{})
	for _, sub := range ww.subs {
		for _, d := range sub.targets.dirs {
			dirSet[d] = struct{}{}
		}
		for _, f := range sub.targets.files {
			fileSet[f] = struct{}{}
		}
		if sub.targets.watchGit {
			watchGit = true
		}
	}
	dirs = make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	if len(dirs) > protocol.MaxFSWatchDirs {
		dirs = dirs[:protocol.MaxFSWatchDirs]
		capped = true
	}

	files = make([]string, 0, len(fileSet))
	for f := range fileSet {
		files = append(files, f)
	}
	sort.Strings(files)
	if len(files) > protocol.MaxFSWatchFiles {
		files = files[:protocol.MaxFSWatchFiles]
		capped = true
	}
	return dirs, files, watchGit, capped
}

func (ww *workspaceWatch) teardownBackendLocked() {
	if ww.localWatcher != nil {
		w := ww.localWatcher
		ww.localWatcher = nil
		// Close returns after the watcher goroutine exits; onLocalBatch only
		// acquires subsMu/sub.mu so closing under opMu cannot deadlock.
		_ = w.Close()
	}
	if ww.unsubLease != nil {
		unsub := ww.unsubLease
		ww.unsubLease = nil
		unsub()
	}
	if ww.lease != nil {
		l := ww.lease
		ww.lease = nil
		ctx, cancel := context.WithTimeout(context.Background(), fsWatchUnwatchTimeout)
		_ = l.UnwatchFS(ctx)
		cancel()
		l.Release()
	}
	if ww.sudoLease != nil {
		l := ww.sudoLease
		ww.sudoLease = nil
		ctx, cancel := context.WithTimeout(context.Background(), fsWatchUnwatchTimeout)
		_ = l.UnwatchFS(ctx)
		cancel()
		l.Release()
	}
	ww.subsMu.Lock()
	p := ww.peer
	ww.peer = nil
	ww.subsMu.Unlock()
	if p != nil {
		if p.alive() && p.cli != nil {
			ctx, cancel := context.WithTimeout(context.Background(), fsWatchUnwatchTimeout)
			_ = p.cli.FSUnwatch(ctx, protocol.FSUnwatchParams{Ref: protocol.FSRef{Root: ww.ws.Root}})
			cancel()
		}
	}
}

// dropLeaseLocked unsubscribes from and releases the remote lease without
// sending fs.unwatch, for leases whose proxy no longer advertises fs.watch
// (the RPC would only fail). Callers must hold ww.opMu.
func (ww *workspaceWatch) dropLeaseLocked() {
	if ww.unsubLease != nil {
		unsub := ww.unsubLease
		ww.unsubLease = nil
		unsub()
	}
	if ww.lease != nil {
		l := ww.lease
		ww.lease = nil
		l.Release()
	}
	if ww.sudoLease != nil {
		l := ww.sudoLease
		ww.sudoLease = nil
		l.Release()
	}
}

func (ww *workspaceWatch) closeAll() {
	ww.opMu.Lock()
	ww.dead = true
	ww.subsMu.Lock()
	subs := make([]*fsWatchSub, 0, len(ww.subs))
	for k, sub := range ww.subs {
		subs = append(subs, sub)
		delete(ww.subs, k)
	}
	ww.subsMu.Unlock()
	ww.teardownBackendLocked()
	ww.opMu.Unlock()

	for _, sub := range subs {
		sub.close()
	}
}

type fsWatchManager struct {
	srv *Server

	mu         sync.Mutex
	workspaces map[string]*workspaceWatch
	closed     bool
}

func newFSWatchManager(srv *Server) *fsWatchManager {
	return &fsWatchManager{
		srv:        srv,
		workspaces: make(map[string]*workspaceWatch),
	}
}

func (m *fsWatchManager) getOrCreate(key string, ws storage.Workspace, kind string) (*workspaceWatch, bool) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, false
	}
	if existing, ok := m.workspaces[key]; ok {
		if existing.kind == kind {
			m.mu.Unlock()
			return existing, true
		}
		// Host mode switched (for example SSH <-> brain-remote); replace the stale
		// workspace watcher cleanly outside m.mu.
		delete(m.workspaces, key)
		ww := newWorkspaceWatch(m, key, ws, kind)
		m.workspaces[key] = ww
		m.mu.Unlock()
		existing.closeAll()
		return ww, true
	}
	ww := newWorkspaceWatch(m, key, ws, kind)
	m.workspaces[key] = ww
	m.mu.Unlock()
	return ww, true
}

func (m *fsWatchManager) removeIfMatch(key string, ww *workspaceWatch) {
	m.mu.Lock()
	if m.workspaces[key] == ww {
		delete(m.workspaces, key)
	}
	m.mu.Unlock()
}

func (m *fsWatchManager) Watch(ctx context.Context, conn *jsonrpc.Conn, in protocol.FSWatchParams) (protocol.FSWatchResult, error) {
	ws, err := m.srv.resolveWorkspaceArg(in.Ref.HostID, in.Ref.Root, "ref.root")
	if err != nil {
		return protocol.FSWatchResult{}, err
	}

	kind := "local"
	var prof config.RemoteHostProfile
	if ws.IsRemote() {
		var resolvedID string
		prof, resolvedID, err = m.srv.lookupRemoteProfile(ws.HostID)
		if err != nil {
			return protocol.FSWatchResult{}, err
		}
		ws.HostID = resolvedID
		if prof.BrainRemote.Enabled {
			kind = "brain-remote"
		} else {
			kind = "ssh"
		}
	} else if m.srv.resolveRunAsUser(ws.Key()) != "" {
		kind = "local-sudo"
	}

	if kind != "brain-remote" {
		if err := m.srv.requireAuthorizedWorkspace(ws); err != nil {
			return protocol.FSWatchResult{}, err
		}
	}

	key := ws.Key()
	targets := fsWatchTargets{
		dirs:     append([]string(nil), in.Dirs...),
		files:    append([]string(nil), in.Files...),
		watchGit: in.WatchGit,
	}

	// Retry once if we raced with a concurrent teardown removing the old entry.
	for attempt := 0; attempt < 2; attempt++ {
		ww, ok := m.getOrCreate(key, ws, kind)
		if !ok {
			return protocol.FSWatchResult{Active: false, Mode: "poll"}, nil
		}
		res, retry, wErr := m.applyWatch(ctx, ww, conn, targets, prof)
		if retry {
			continue
		}
		return res, wErr
	}
	return protocol.FSWatchResult{Active: false, Mode: "poll"}, nil
}

func (m *fsWatchManager) applyWatch(
	ctx context.Context,
	ww *workspaceWatch,
	conn *jsonrpc.Conn,
	targets fsWatchTargets,
	prof config.RemoteHostProfile,
) (res protocol.FSWatchResult, retry bool, err error) {
	ww.opMu.Lock()
	if ww.dead {
		ww.opMu.Unlock()
		return protocol.FSWatchResult{}, true, nil
	}

	ww.subsMu.Lock()
	sub, existed := ww.subs[conn]
	var prevTargets fsWatchTargets
	if existed {
		prevTargets = sub.targets
		sub.targets = targets
	} else {
		sub = newFSWatchSub(conn, targets)
		ww.subs[conn] = sub
	}
	dirs, files, watchGit, capped := ww.unionTargetsLocked()
	ww.subsMu.Unlock()

	rollback := func() {
		var closeSub *fsWatchSub
		ww.subsMu.Lock()
		if existed {
			if cur, ok := ww.subs[conn]; ok {
				cur.targets = prevTargets
			}
		} else {
			closeSub = ww.subs[conn]
			delete(ww.subs, conn)
		}
		empty := len(ww.subs) == 0
		ww.subsMu.Unlock()
		if empty {
			ww.dead = true
			ww.teardownBackendLocked()
			m.removeIfMatch(ww.key, ww)
		}
		ww.opMu.Unlock()
		if closeSub != nil {
			closeSub.close()
		}
	}

	detachSub := func() {
		ww.subsMu.Lock()
		closeSub := ww.subs[conn]
		delete(ww.subs, conn)
		empty := len(ww.subs) == 0
		ww.subsMu.Unlock()
		if empty {
			ww.dead = true
			ww.teardownBackendLocked()
			m.removeIfMatch(ww.key, ww)
		}
		ww.opMu.Unlock()
		if closeSub != nil {
			closeSub.close()
		}
	}

	switch ww.kind {
	case "local":
		if ww.localWatcher == nil {
			w, wErr := fswatch.New(fswatch.Config{
				Root:           ww.ws.Root,
				ProjectDirName: m.srv.resolveProjectDirName(ww.ws.Key()),
				MaxDirs:        protocol.MaxFSWatchDirs,
				MaxFiles:       protocol.MaxFSWatchFiles,
			}, ww.onLocalBatch)
			if wErr != nil {
				detachSub()
				return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
			}
			ww.localWatcher = w
		}
		st, sErr := ww.localWatcher.SetTargets(dirs, files, watchGit)
		if sErr != nil {
			rollback()
			return protocol.FSWatchResult{}, false, sErr
		}
		ww.opMu.Unlock()
		return protocol.FSWatchResult{
			Active:      true,
			Mode:        "fsnotify",
			WatchedDirs: st.WatchedDirs,
			Partial:     st.Partial || capped,
		}, false, nil

	case "local-sudo":
		if ww.sudoLease != nil && !ww.sudoLease.SupportsFSWatch() {
			ww.dropLeaseLocked()
		}
		if ww.sudoLease == nil {
			wsKey := ww.ws.Key()
			runAsUser := m.srv.resolveRunAsUser(wsKey)
			if runAsUser == "" || m.srv.sudoPool == nil {
				detachSub()
				return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
			}
			rawLease, aErr := m.srv.sudoPool.Acquire(ctx, ww.ws.Root, runAsUser, m.srv.hostPolicyFor(wsKey))
			if aErr != nil {
				rollback()
				return protocol.FSWatchResult{}, false, aErr
			}
			wl, ok := any(rawLease).(fsWatchLease)
			if !ok || !wl.SupportsFSWatch() {
				rawLease.Release()
				detachSub()
				return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
			}
			ww.sudoLease = wl
			if subber, ok := any(rawLease).(interface {
				SubscribeFSWatch(func(protocol.HostEvent)) func()
			}); ok {
				ww.unsubLease = subber.SubscribeFSWatch(ww.onRemoteHostEvent)
			} else if setter, ok := any(rawLease).(interface {
				SetFSWatchHandler(func(protocol.HostEvent))
			}); ok {
				setter.SetFSWatchHandler(ww.onRemoteHostEvent)
				ww.unsubLease = func() { setter.SetFSWatchHandler(nil) }
			}
		}
		hRes, hErr := ww.sudoLease.WatchFS(ctx, protocol.HostFSWatchParams{
			Dirs:     dirs,
			Files:    files,
			WatchGit: watchGit,
		})
		if hErr != nil {
			if client.IsRPCErrorCode(hErr, jsonrpc.ErrMethodNotFound) {
				detachSub()
				return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
			}
			rollback()
			return protocol.FSWatchResult{}, false, hErr
		}
		ww.opMu.Unlock()
		return protocol.FSWatchResult{
			Active:      true,
			Mode:        "fsnotify",
			WatchedDirs: hRes.WatchedDirs,
			Partial:     hRes.Partial || capped,
		}, false, nil

	case "ssh":
		// A reused lease can lose fs.watch support when the pool reconnects
		// to an older (or downgraded) proxy binary. Drop it and fall through
		// to the acquire path, which re-checks support and degrades to
		// polling instead of issuing an RPC the proxy cannot serve.
		if ww.lease != nil && !ww.lease.SupportsFSWatch() {
			ww.dropLeaseLocked()
		}
		if ww.lease == nil {
			if bErr := m.srv.ensureRemoteBinary(ctx, ww.ws.HostID, prof); bErr != nil {
				rollback()
				return protocol.FSWatchResult{}, false, bErr
			}
			wsKey := ww.ws.Key()
			lease, aErr := m.srv.remotePool.Acquire(ctx, remote.AcquireRequest{
				HostID:    ww.ws.HostID,
				Root:      ww.ws.Root,
				RunAsUser: m.srv.resolveRunAsUser(wsKey),
				Profile:   prof,
				Policy:    m.srv.hostPolicyFor(wsKey),
			})
			if aErr != nil {
				rollback()
				return protocol.FSWatchResult{}, false, aErr
			}
			if !lease.SupportsFSWatch() {
				lease.Release()
				detachSub()
				return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
			}
			ww.lease = lease
			ww.unsubLease = lease.SubscribeFSWatch(ww.onRemoteHostEvent)
		}
		hRes, hErr := ww.lease.WatchFS(ctx, protocol.HostFSWatchParams{
			Dirs:     dirs,
			Files:    files,
			WatchGit: watchGit,
		})
		if hErr != nil {
			if client.IsRPCErrorCode(hErr, jsonrpc.ErrMethodNotFound) {
				detachSub()
				return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
			}
			rollback()
			return protocol.FSWatchResult{}, false, hErr
		}
		ww.opMu.Unlock()
		return protocol.FSWatchResult{
			Active:      true,
			Mode:        "remote-fsnotify",
			WatchedDirs: hRes.WatchedDirs,
			Partial:     hRes.Partial || capped,
		}, false, nil

	case "brain-remote":
		peer, pErr := m.srv.getBrainPeer(ctx, ww.ws.HostID, prof)
		if pErr != nil {
			rollback()
			return protocol.FSWatchResult{}, false, pErr
		}
		ww.subsMu.Lock()
		ww.peer = peer
		ww.subsMu.Unlock()
		bRes, bErr := peer.cli.FSWatch(ctx, protocol.FSWatchParams{
			Ref:      protocol.FSRef{Root: ww.ws.Root},
			Dirs:     dirs,
			Files:    files,
			WatchGit: watchGit,
		})
		if bErr != nil {
			if client.IsRPCErrorCode(bErr, jsonrpc.ErrMethodNotFound) {
				detachSub()
				return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
			}
			rollback()
			return protocol.FSWatchResult{}, false, bErr
		}
		if !bRes.Active {
			detachSub()
			return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
		}
		ww.opMu.Unlock()
		mode := bRes.Mode
		if mode == "" || mode == "fsnotify" {
			mode = "remote-fsnotify"
		}
		return protocol.FSWatchResult{
			Active:      true,
			Mode:        mode,
			WatchedDirs: bRes.WatchedDirs,
			Partial:     bRes.Partial || capped,
		}, false, nil
	}

	rollback()
	return protocol.FSWatchResult{Active: false, Mode: "poll"}, false, nil
}

func (m *fsWatchManager) Unwatch(ctx context.Context, conn *jsonrpc.Conn, ref protocol.FSRef) error {
	ws, err := m.srv.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return err
	}
	if ws.IsRemote() {
		if _, resolvedID, lErr := m.srv.lookupRemoteProfile(ws.HostID); lErr == nil {
			ws.HostID = resolvedID
		}
	}
	key := ws.Key()
	m.mu.Lock()
	ww := m.workspaces[key]
	m.mu.Unlock()
	if ww == nil {
		return nil
	}
	m.detachConnFromWorkspace(ctx, ww, conn)
	return nil
}

func (m *fsWatchManager) DetachConn(conn *jsonrpc.Conn) {
	if m == nil || conn == nil {
		return
	}
	m.mu.Lock()
	list := make([]*workspaceWatch, 0, len(m.workspaces))
	for _, ww := range m.workspaces {
		list = append(list, ww)
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), fsWatchUnwatchTimeout)
	defer cancel()
	for _, ww := range list {
		m.detachConnFromWorkspace(ctx, ww, conn)
	}
}

func (m *fsWatchManager) detachConnFromWorkspace(ctx context.Context, ww *workspaceWatch, conn *jsonrpc.Conn) {
	ww.opMu.Lock()
	if ww.dead {
		ww.opMu.Unlock()
		return
	}
	ww.subsMu.Lock()
	sub, ok := ww.subs[conn]
	if !ok {
		ww.subsMu.Unlock()
		ww.opMu.Unlock()
		return
	}
	delete(ww.subs, conn)
	remaining := len(ww.subs)
	var dirs, files []string
	var watchGit bool
	if remaining > 0 {
		dirs, files, watchGit, _ = ww.unionTargetsLocked()
	}
	ww.subsMu.Unlock()

	if remaining == 0 {
		ww.dead = true
		ww.teardownBackendLocked()
		m.removeIfMatch(ww.key, ww)
		ww.opMu.Unlock()
		sub.close()
		return
	}

	// Reconcile the narrowed target union for remaining subscribers.
	switch ww.kind {
	case "local":
		if ww.localWatcher != nil {
			_, _ = ww.localWatcher.SetTargets(dirs, files, watchGit)
		}
	case "local-sudo":
		if ww.sudoLease != nil {
			_, _ = ww.sudoLease.WatchFS(ctx, protocol.HostFSWatchParams{
				Dirs:     dirs,
				Files:    files,
				WatchGit: watchGit,
			})
		}
	case "ssh":
		if ww.lease != nil {
			_, _ = ww.lease.WatchFS(ctx, protocol.HostFSWatchParams{
				Dirs:     dirs,
				Files:    files,
				WatchGit: watchGit,
			})
		}
	case "brain-remote":
		ww.subsMu.Lock()
		p := ww.peer
		ww.subsMu.Unlock()
		if p != nil && p.alive() && p.cli != nil {
			_, _ = p.cli.FSWatch(ctx, protocol.FSWatchParams{
				Ref:      protocol.FSRef{Root: ww.ws.Root},
				Dirs:     dirs,
				Files:    files,
				WatchGit: watchGit,
			})
		}
	}
	ww.opMu.Unlock()
	sub.close()
}

func (m *fsWatchManager) CloseWorkspace(key string) {
	if m == nil || key == "" {
		return
	}
	m.mu.Lock()
	var targets []*workspaceWatch
	for k, ww := range m.workspaces {
		if workspaceKeysMatch(k, key) {
			targets = append(targets, ww)
			delete(m.workspaces, k)
		}
	}
	m.mu.Unlock()
	for _, ww := range targets {
		ww.closeAll()
	}
}

func (m *fsWatchManager) OnBrainPeerEvent(hostID string, peer *brainRemotePeer, ev protocol.Event) {
	if m == nil || peer == nil || ev.Type != protocol.EventFilesChanged || ev.SessionID != "" || ev.Root == "" {
		return
	}
	ws, err := storage.NewRemoteWorkspace(hostID, ev.Root)
	if err != nil {
		return
	}
	key := ws.Key()
	m.mu.Lock()
	ww := m.workspaces[key]
	m.mu.Unlock()
	if ww == nil {
		return
	}
	// Verify peer pointer identity so events from a stale disconnected bridge
	// cannot affect a newer replacement watcher for the same workspace.
	ww.subsMu.Lock()
	matches := ww.kind == "brain-remote" && ww.peer == peer
	ww.subsMu.Unlock()
	if !matches {
		return
	}
	ww.broadcast(protocol.Event{
		Paths:      ev.Paths,
		GitChanged: ev.GitChanged,
		Overflow:   ev.Overflow,
	})
}

func (m *fsWatchManager) OnBrainPeerDisconnected(hostID string, peer *brainRemotePeer) {
	if m == nil || peer == nil {
		return
	}
	m.mu.Lock()
	var targets []*workspaceWatch
	for _, ww := range m.workspaces {
		if ww.kind == "brain-remote" && ww.ws.HostID == hostID {
			targets = append(targets, ww)
		}
	}
	m.mu.Unlock()

	for _, ww := range targets {
		ww.subsMu.Lock()
		matches := ww.peer == peer
		if matches {
			ww.peer = nil // Peer already closed; avoid blocking on FSUnwatch.
		}
		ww.subsMu.Unlock()
		if matches {
			m.removeIfMatch(ww.key, ww)
			ww.closeAll()
		}
	}
}

// CloseRemoteHost tears down all active SSH and brain-remote workspace
// watchers targeting hostID (called on host removal, consent revocation, or
// SSH endpoint / mode changes).
func (m *fsWatchManager) CloseRemoteHost(hostID string) {
	id := strings.TrimSpace(hostID)
	if m == nil || id == "" {
		return
	}
	m.mu.Lock()
	var targets []*workspaceWatch
	for key, ww := range m.workspaces {
		if (ww.kind == "ssh" || ww.kind == "brain-remote") && ww.ws.HostID == id {
			targets = append(targets, ww)
			delete(m.workspaces, key)
		}
	}
	m.mu.Unlock()
	for _, ww := range targets {
		ww.closeAll()
	}
}

func (m *fsWatchManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	list := make([]*workspaceWatch, 0, len(m.workspaces))
	for k, ww := range m.workspaces {
		list = append(list, ww)
		delete(m.workspaces, k)
	}
	m.mu.Unlock()

	for _, ww := range list {
		ww.closeAll()
	}
}

// ActiveWorkspaceWatchCount reports the number of active workspace watchers (for tests).
func (s *Server) ActiveWorkspaceWatchCount() int {
	if s == nil || s.fsWatchMgr == nil {
		return 0
	}
	s.fsWatchMgr.mu.Lock()
	defer s.fsWatchMgr.mu.Unlock()
	return len(s.fsWatchMgr.workspaces)
}

func (s *Server) handleFSWatch(ctx context.Context, conn *jsonrpc.Conn, raw json.RawMessage) (any, error) {
	var in protocol.FSWatchParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if s.fsWatchMgr == nil {
		return protocol.FSWatchResult{Active: false, Mode: "poll"}, nil
	}
	res, err := s.fsWatchMgr.Watch(ctx, conn, in)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Server) handleFSUnwatch(ctx context.Context, conn *jsonrpc.Conn, raw json.RawMessage) (any, error) {
	var in protocol.FSUnwatchParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if s.fsWatchMgr != nil {
		if err := s.fsWatchMgr.Unwatch(ctx, conn, in.Ref); err != nil {
			return nil, err
		}
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) detachConnFromAllFSWatches(conn *jsonrpc.Conn) {
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.DetachConn(conn)
	}
}

func (s *Server) onBrainPeerFSWatchEvent(hostID string, peer *brainRemotePeer, ev protocol.Event) {
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.OnBrainPeerEvent(hostID, peer, ev)
	}
}

func (s *Server) onBrainPeerDisconnectedFSWatches(hostID string, peer *brainRemotePeer) {
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.OnBrainPeerDisconnected(hostID, peer)
	}
}
