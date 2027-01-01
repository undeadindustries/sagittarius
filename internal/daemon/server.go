package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/termservice"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// ServerOptions configures a daemon Server.
type ServerOptions struct {
	SocketPath     string
	Logger         *slog.Logger
	RingMaxEvents  int
	RingMaxBytes   int
	SubQueueCap    int
	CoalesceWindow time.Duration
	// ConfirmTimeout bounds how long pending tool confirmations and ask_user
	// prompts wait before auto-denying. Zero (the default) waits until a client
	// responds, the turn is canceled, or the session closes.
	ConfirmTimeout time.Duration
	// ExpectedPeerUID overrides os.Geteuid() in tests; negative disables
	// override and uses os.Geteuid().
	ExpectedPeerUID int
	// SkipLoginShellEnv uses os.Environ() instead of spawning $SHELL -ilc (used
	// by fast unit tests).
	SkipLoginShellEnv bool
	// EnvCaptureFunc overrides tools.CaptureLoginEnv when SkipLoginShellEnv is
	// false (used by pre-warm tests to avoid spawning real login shells).
	EnvCaptureFunc func(ctx context.Context, dir string) ([]string, error)
	// SkewCheckFunc, when non-nil, reports whether the on-disk binary has been
	// replaced since daemon startup.
	SkewCheckFunc func() bool
	// OnIdleRestart is called once when version skew or shutdown(whenIdle=true)
	// drains to zero active turns. Nil defaults to stopping the server.
	OnIdleRestart func()
	// BeforeTurnHook is an optional test hook run inside each turn's recover
	// boundary before executing the turn.
	BeforeTurnHook func(sessionID string)
	// SSHBinary overrides the system `ssh` binary path (used by deterministic
	// fake-ssh tests).
	SSHBinary string
	// SSHBaseEnv overrides os.Environ() before scrubbing when spawning `ssh`.
	SSHBaseEnv []string
	// BrainExtraArgs appends optional arguments (such as `--socket <path>` in
	// tests) to `sagittarius daemon bridge` when dialing brain-remote hosts.
	BrainExtraArgs []string
	// ProvisionFunc installs or upgrades the remote sagittarius binary after
	// explicit confirmation.
	ProvisionFunc func(ctx context.Context, hostID string, prof config.RemoteHostProfile) (protocol.RemoteProvisionResult, error)
	// ProbeFunc overrides remote.ProbeHost for remote/test and the pre-connect
	// binary check (used by deterministic version-skew tests).
	ProbeFunc func(ctx context.Context, opts remote.ProbeOptions) (protocol.RemoteTestResult, error)
	// TCPConfig optionally overrides global daemon.tcp settings (used by tests).
	TCPConfig *config.DaemonTCPSettings
	// TLSStore optionally overrides the default <home>/daemon/tls store (used by tests).
	TLSStore *tlsca.Store
	// TCPHandshakeTimeout overrides the default 10s mTLS handshake deadline.
	TCPHandshakeTimeout time.Duration
	// MaxTCPConns overrides the default concurrent TCP connection cap (32).
	MaxTCPConns int
	// IdleExitAfter, when positive, stops a ListenAndServe daemon once it has
	// had no connected clients, no running turn, and no running background
	// processes for this long. Zero disables idle exit.
	IdleExitAfter time.Duration
	// IdleExitExplicit marks IdleExitAfter as an explicit user/test override
	// (SAGITTARIUS_DAEMON_IDLE_EXIT) rather than the implicit auto-spawn
	// default, so it applies even when a TCP+mTLS listener is active.
	IdleExitExplicit bool
	// WatchInterval overrides how often the lifecycle watchdog checks the
	// socket path and idle state (default 2s; tests use milliseconds).
	WatchInterval time.Duration
	// TemporaryOrphanGrace overrides how long an unattached temporary session
	// stays alive before being closed and deleted (default 2m; tests inject short durations).
	TemporaryOrphanGrace time.Duration
	// CheckUpdateFunc optionally overrides GitHub release probing in app/checkUpdate
	// (used by deterministic unit tests).
	CheckUpdateFunc func(ctx context.Context) (protocol.AppCheckUpdateResult, error)
	// DiscoverGCPFunc optionally overrides GCEResolver.ListInstances in
	// remote/discoverGCP (used by deterministic unit tests).
	DiscoverGCPFunc func(ctx context.Context, project string, cfg *config.GCPIAPConfig) ([]remote.DiscoveredGCEInstance, error)
	// GoogleChatFactory optionally overrides Google Chat REST client and Pub/Sub
	// subscriber construction (used by deterministic integration tests).
	GoogleChatFactory GoogleChatFactory
}

const (
	// defaultUpdateRepo is the GitHub repository queried by app/checkUpdate.
	defaultUpdateRepo = "undeadindustries/sagittarius"
	// appUpdateCheckTimeout bounds outbound GitHub release lookups.
	appUpdateCheckTimeout = 10 * time.Second
	// maxPrewarmProjects bounds how many registered workspaces warm their
	// login-shell environment at daemon startup so historical projects.json
	// entries cannot trigger unbounded shell startups.
	maxPrewarmProjects = 12
	// prewarmConcurrency bounds concurrent login-shell captures during startup.
	prewarmConcurrency = 2
	// shutdownReplyGrace lets an in-flight JSON-RPC response flush before the
	// daemon closes its listener and active connections.
	shutdownReplyGrace = 15 * time.Millisecond
)

// Server is the per-user multi-session daemon supervisor and Protocol v2 host.
type Server struct {
	opts      ServerOptions
	logger    *slog.Logger
	startedAt time.Time
	homeDir   string
	expectedU int

	storeReg    *config.StoreRegistry
	envCache    *tools.EnvCache
	lspPools    *projectLSPPools
	remotePool  *remote.Pool
	sudoPool    *toolhost.LocalSudoPool
	gceResolver *remote.GCEResolver

	exePath string
	exeHash [32]byte
	hasHash bool

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWg     sync.WaitGroup

	mu              sync.Mutex
	ln              net.Listener
	tcpLn           net.Listener
	tcpStatus       *protocol.TCPListenerInfo
	tlsStore        *tlsca.Store
	tlsReg          *tlsca.Registry
	tcpConns        map[string][]*tcpConnEntry
	sessions        map[string]*managedSession
	proxiedSessions map[string]*proxiedRemoteSession
	brainPeers      map[string]*brainRemotePeer
	fsSems          map[string]chan struct{}
	fsUploads       map[string]*daemonStagedUpload
	lastTrashSweep  map[string]time.Time
	termMgr         *termservice.Manager
	fsWatchMgr      *fsWatchManager
	editorLSP       *editorLSPManager
	team            *teamCoordinator
	gchat           *googleChatSupervisor
	brainLSP        brainLSPRelay
	remoteTermSubs  map[brainTermKey]map[*jsonrpc.Conn]*brainTermSub
	connBrainTerms  map[string]map[brainTermKey]brainTermOwned
	brainOrphans    brainTermOrphans
	connSeq         atomic.Uint64
	remoteGate      remoteGate
	pathMigrateMu   sync.RWMutex
	conns           map[*jsonrpc.Conn]struct{}
	restartPending  bool
	idleShutdown    bool
	evicted         bool
	closed          atomic.Bool
	doneCh          chan struct{}
}

// NewServer constructs a daemon Server ready to Serve on a Listener or Conn.
func NewServer(opts ServerOptions) (*Server, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	home, err := storage.EnsureGlobalHome()
	if err != nil {
		return nil, err
	}
	storeReg, err := config.NewStoreRegistry(nil)
	if err != nil {
		return nil, err
	}
	expectedUID := os.Geteuid()
	if opts.ExpectedPeerUID > 0 {
		expectedUID = opts.ExpectedPeerUID
	}
	if opts.CoalesceWindow == 0 {
		opts.CoalesceWindow = defaultCoalesceWindow
	}

	envCache := tools.NewEnvCacheWithCapture(opts.EnvCaptureFunc)
	if opts.SkipLoginShellEnv {
		envCache = &tools.EnvCache{}
	}

	_ = tools.SweepStaleShellArtifacts("", 0)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	s := &Server{
		opts:            opts,
		logger:          logger,
		startedAt:       time.Now().UTC(),
		homeDir:         home,
		expectedU:       expectedUID,
		storeReg:        storeReg,
		envCache:        envCache,
		lspPools:        newProjectLSPPools(),
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		sessions:        make(map[string]*managedSession),
		proxiedSessions: make(map[string]*proxiedRemoteSession),
		brainPeers:      make(map[string]*brainRemotePeer),
		conns:           make(map[*jsonrpc.Conn]struct{}),
		tcpConns:        make(map[string][]*tcpConnEntry),
		doneCh:          make(chan struct{}),
	}
	s.remotePool = remote.NewPool(remote.PoolOptions{
		BatchMode:     true,
		ClientVersion: version.String(),
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.SSHBaseEnv,
		OnStateChange: s.onRemoteStateChange,
	})
	s.sudoPool = toolhost.NewLocalSudoPool()
	s.gceResolver = remote.NewGCEResolver(nil)
	s.termMgr = termservice.NewManager(termservice.ManagerOptions{
		OnTerminalExitHook: func(info termservice.Info) {
			s.emitWorkspaceFilesChanged(protocol.FSRef{HostID: info.HostID, Root: info.Root}, []string{""})
		},
	})
	s.fsWatchMgr = newFSWatchManager(s)
	s.editorLSP = newEditorLSPManager(logger)
	s.team = newTeamCoordinator(s)
	s.gchat = newGoogleChatSupervisor(s)

	if exe, exeErr := os.Executable(); exeErr == nil {
		if sum, hErr := hashFile(exe); hErr == nil {
			s.exePath = exe
			s.exeHash = sum
			s.hasHash = true
		}
	}

	storeReg.Subscribe(s.onSettingsChanged)
	return s, nil
}

func hashFile(path string) ([32]byte, error) {
	var zero [32]byte
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, err
	}
	return sha256.Sum256(data), nil
}

// ListenAndServe binds opts.SocketPath (or ResolveSocketPath when empty) under
// an exclusive <socket>.lock and serves connections until ctx is cancelled or
// Shutdown completes. Its lifecycle watchdog rebinds the socket if only the
// socket file was unlinked, or drains and exits if the directory/lock was
// removed, another daemon took over the path, or IdleExitAfter elapsed.
func (s *Server) ListenAndServe(ctx context.Context) error {
	sockPath := strings.TrimSpace(s.opts.SocketPath)
	if sockPath == "" {
		var err error
		sockPath, err = ResolveSocketPath()
		if err != nil {
			return err
		}
		s.opts.SocketPath = sockPath
	}
	ln, err := Listen(sockPath)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := ln.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			s.logger.Warn("daemon socket cleanup failed", "socket", sockPath, "error", closeErr)
		}
	}()
	if dl, ok := ln.(*daemonListener); ok {
		go s.watchLifecycle(ctx, dl)
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener accepts connections on ln, enforcing peer-UID checks on every
// Unix socket client before reading protocol frames.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()

	if !s.opts.SkipLoginShellEnv {
		s.PrewarmRegisteredProjects()
	}
	s.spawnBackground(func(_ context.Context) { s.sweepTemporaryAll() })
	s.startConfiguredTCPListener(ctx)

	stop := context.AfterFunc(ctx, func() {
		s.logger.Info("daemon stopping", "cause", context.Cause(ctx))
		_ = s.Close()
	})
	defer stop()

	for {
		rawConn, err := ln.Accept()
		if err != nil {
			if s.isEvicted() && !s.closed.Load() && ctx.Err() == nil {
				// Listener was closed early on eviction so no new client can
				// connect or contend on <sock>.lock while in-flight turns drain.
				select {
				case <-s.doneCh:
				case <-ctx.Done():
				}
				return nil
			}
			if s.closed.Load() || ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.serveRawConn(ctx, rawConn)
	}
}

func (s *Server) serveRawConn(ctx context.Context, rawConn net.Conn) {
	if _, isUnix := rawConn.(*net.UnixConn); isUnix {
		if err := VerifyPeerUID(rawConn, s.expectedU); err != nil {
			s.logger.Warn("rejected unauthorized socket peer", "error", err)
			deny := fmt.Sprintf(`{"jsonrpc":"2.0","id":null,"error":{"code":%d,"message":%q}}`+"\n",
				protocol.ErrCodePermissionDenied, err.Error())
			_, _ = io.WriteString(rawConn, deny)
			_ = rawConn.Close()
			return
		}
		ctx = withPrincipal(ctx, localPrincipal(transportUnix))
	}
	s.ServeStream(ctx, rawConn)
}

// ServeStream serves Protocol v2 on an already-authenticated byte stream (used
// by in-process pipes and stdio bridges).
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) {
	conn := jsonrpc.New(rw, jsonrpc.WithMaxFrameBytes(protocol.MaxFrameBytes))
	connID := fmt.Sprintf("conn_%d", s.connSeq.Add(1))
	s.registerHandlers(conn, connID)

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.conns[conn] = struct{}{}
	s.mu.Unlock()
	// Editor language servers may only be registered for listed
	// connections; StopConn and stopConnBrainLSP delist them below.
	s.editorLSP.OpenConn(connID)
	s.brainLSP.openConn(connID)

	defer func() {
		s.detachConnFromAllSessions(conn)
		s.detachConnFromAllTerminals(conn, connID)
		s.detachConnFromAllFSWatches(conn)
		s.editorLSP.StopConn(connID)
		s.stopConnBrainLSP(connID)
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()

	_ = conn.Serve(ctx)
}

// serveInternalBridgeStream serves Protocol v2 on an in-daemon loopback pipe
// for the Google Chat bridge without counting toward external human connections
// in s.conns, and tags the caller with googleChatPrincipal() so remote YOLO
// escalation is blocked at the server boundary.
func (s *Server) serveInternalBridgeStream(ctx context.Context, rw io.ReadWriteCloser) {
	conn := jsonrpc.New(rw, jsonrpc.WithMaxFrameBytes(protocol.MaxFrameBytes))
	connID := fmt.Sprintf("gchat_%d", s.connSeq.Add(1))
	s.registerHandlers(conn, connID)

	if s.closed.Load() {
		_ = conn.Close()
		return
	}
	defer func() {
		s.detachConnFromAllSessions(conn)
		_ = conn.Close()
	}()
	_ = conn.Serve(withPrincipal(ctx, googleChatPrincipal()))
}

// Close tears down the listener, active connections, managed sessions,
// background env pre-warmers, and refcounted LSP pools idempotently.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed.Swap(true) {
		s.mu.Unlock()
		return nil
	}
	close(s.doneCh)
	s.bgCancel()

	ln := s.ln
	tcpLn := s.tcpLn
	conns := make([]*jsonrpc.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	sessions := make([]*managedSession, 0, len(s.sessions))
	for id, ms := range s.sessions {
		sessions = append(sessions, ms)
		delete(s.sessions, id)
	}
	proxied := make([]*proxiedRemoteSession, 0, len(s.proxiedSessions))
	for id, ps := range s.proxiedSessions {
		proxied = append(proxied, ps)
		delete(s.proxiedSessions, id)
	}
	peers := make([]*brainRemotePeer, 0, len(s.brainPeers))
	for id, peer := range s.brainPeers {
		peers = append(peers, peer)
		delete(s.brainPeers, id)
	}
	uploads := make([]*daemonStagedUpload, 0, len(s.fsUploads))
	for id, up := range s.fsUploads {
		uploads = append(uploads, up)
		delete(s.fsUploads, id)
	}
	var brainTermSubs []*brainTermSub
	for key, subs := range s.remoteTermSubs {
		for _, sub := range subs {
			brainTermSubs = append(brainTermSubs, sub)
		}
		delete(s.remoteTermSubs, key)
	}
	s.connBrainTerms = nil
	s.mu.Unlock()

	for _, up := range uploads {
		up.abortAndClose()
	}

	if ln != nil {
		_ = ln.Close()
	}
	if tcpLn != nil {
		_ = tcpLn.Close()
	}
	// Close client connections before termMgr.Close() so any subscriber blocked
	// on a stalled socket write unblocks immediately instead of wedging shutdown.
	for _, c := range conns {
		_ = c.Close()
	}
	for _, sub := range brainTermSubs {
		sub.closeImmediate()
	}
	for _, ms := range sessions {
		_ = ms.Close("daemon_shutdown")
	}
	for _, ps := range proxied {
		_ = ps.closeLocal()
	}
	for _, peer := range peers {
		_ = peer.Close()
	}
	if s.termMgr != nil {
		_ = s.termMgr.Close()
	}
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.Close()
	}
	if s.gchat != nil {
		s.gchat.Close()
	}
	// After connections close (so no lsp_exit is attempted) and before the
	// remote pool closes (so remote servers release their leases first).
	s.editorLSP.CloseAll()
	s.lspPools.CloseAll()
	if s.remotePool != nil {
		_ = s.remotePool.Close()
	}
	if s.sudoPool != nil {
		_ = s.sudoPool.Close()
	}
	s.bgWg.Wait()
	return nil
}

// spawnBackground runs fn in a tracked goroutine tied to the Server lifecycle.
// Synchronizing s.closed and s.bgWg.Add under s.mu guarantees Add never races
// Close's s.bgWg.Wait.
func (s *Server) spawnBackground(fn func(context.Context)) bool {
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		return false
	}
	s.bgWg.Add(1)
	ctx := s.bgCtx
	s.mu.Unlock()

	go func() {
		defer s.bgWg.Done()
		fn(ctx)
	}()
	return true
}

// PrewarmRegisteredProjects captures login-shell environments in the background
// for the most recently active registered projects so the first session/new or
// session/resume in each workspace does not block on $SHELL -ilc startup.
func (s *Server) PrewarmRegisteredProjects() {
	if s.opts.SkipLoginShellEnv {
		return
	}
	s.spawnBackground(func(ctx context.Context) {
		roots := recentProjectRootsForPrewarm(maxPrewarmProjects)
		if s.opts.EnvCaptureFunc == nil {
			if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
				cleanHome := filepath.Clean(home)
				if info, sErr := os.Stat(cleanHome); sErr == nil && info.IsDir() && !slices.Contains(roots, cleanHome) {
					roots = append([]string{cleanHome}, roots...)
				}
			}
		}
		if len(roots) == 0 {
			return
		}
		ch := make(chan string, len(roots))
		for _, r := range roots {
			ch <- r
		}
		close(ch)

		workers := min(prewarmConcurrency, len(roots))
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for root := range ch {
					if ctx.Err() != nil {
						return
					}
					_, _ = s.envCache.Get(ctx, root)
				}
			})
		}
		wg.Wait()
	})
}

func (s *Server) warmProjectEnvAsync(root string) {
	if s.opts.SkipLoginShellEnv || strings.TrimSpace(root) == "" || storage.IsRemoteWorkspaceKey(root) {
		return
	}
	s.spawnBackground(func(ctx context.Context) {
		_, _ = s.envCache.Get(ctx, root)
	})
}

func recentProjectRootsForPrewarm(limit int) []string {
	if limit <= 0 {
		return nil
	}
	projects, err := storage.ListProjects()
	if err != nil || len(projects) == 0 {
		return nil
	}
	type candidate struct {
		root    string
		modTime time.Time
	}
	candidates := make([]candidate, 0, len(projects))
	for root := range projects {
		if storage.IsRemoteWorkspaceKey(root) {
			continue
		}
		info, sErr := os.Stat(root)
		if sErr != nil || !info.IsDir() {
			continue
		}
		candidates = append(candidates, candidate{
			root:    root,
			modTime: latestProjectActivity(root, info.ModTime()),
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].root < candidates[j].root
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	out := make([]string, len(candidates))
	for i, c := range candidates {
		out[i] = c.root
	}
	return out
}

func latestProjectActivity(root string, fallback time.Time) time.Time {
	best := fallback
	chatsDir, err := session.ChatsDir(root)
	if err != nil {
		return best
	}
	entries, err := os.ReadDir(chatsDir)
	if err != nil {
		return best
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if fi, iErr := entry.Info(); iErr == nil && fi.ModTime().After(best) {
			best = fi.ModTime()
		}
	}
	return best
}

// ActiveLSPPoolCount reports how many per-project LSP pools are currently held
// (for tests).
func (s *Server) ActiveLSPPoolCount() int {
	return s.lspPools.ActiveCount()
}

func (s *Server) detachConnFromAllSessions(conn *jsonrpc.Conn) {
	s.mu.Lock()
	sessions := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		sessions = append(sessions, ms)
	}
	proxied := make([]*proxiedRemoteSession, 0, len(s.proxiedSessions))
	for _, ps := range s.proxiedSessions {
		proxied = append(proxied, ps)
	}
	s.mu.Unlock()

	for _, ms := range sessions {
		ms.Detach(conn)
	}
	for _, ps := range proxied {
		ps.Detach(conn)
	}
}

func (s *Server) onSettingsChanged(ev config.ChangeEvent) {
	s.mu.Lock()
	sessions := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		if ev.Scope == config.ScopeGlobal || ms.workspaceKey() == ev.Root || ms.eng.Root == ev.Root {
			sessions = append(sessions, ms)
		}
	}
	s.mu.Unlock()

	if ev.Scope == config.ScopeGlobal && s.gchat != nil {
		s.gchat.OnGlobalSettingsChanged()
	}
	target := rebuildTarget{scope: ev.Scope, version: ev.Version}
	for _, ms := range sessions {
		ms.emit(protocol.Event{
			Type:        protocol.EventSettingsChanged,
			Scope:       ev.Scope.String(),
			Root:        ev.Root,
			SettingsVer: ev.Version,
		})
		// Store notifications run synchronously on the writer's goroutine,
		// which may be a slash operation holding this session's opMu, so the
		// rebuild must not run inline.
		ms.scheduleSettingsRebuild(target)
	}
}

func (s *Server) checkBinarySkew(drainIfIdle bool) bool {
	if s.opts.SkewCheckFunc != nil {
		if s.opts.SkewCheckFunc() {
			s.mu.Lock()
			s.restartPending = true
			s.mu.Unlock()
		}
	} else if s.hasHash && s.exePath != "" {
		if cur, err := hashFile(s.exePath); err == nil && cur != s.exeHash {
			s.mu.Lock()
			s.restartPending = true
			s.mu.Unlock()
		}
	}
	s.mu.Lock()
	pending := s.restartPending
	s.mu.Unlock()
	if pending && drainIfIdle {
		s.maybeDrainIdle()
	}
	return pending
}

func (s *Server) activeCounts() (sessions, turns int) {
	s.mu.Lock()
	list := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		list = append(list, ms)
	}
	proxied := make([]*proxiedRemoteSession, 0, len(s.proxiedSessions))
	for _, ps := range s.proxiedSessions {
		proxied = append(proxied, ps)
	}
	s.mu.Unlock()

	sessions = len(list) + len(proxied)
	for _, ms := range list {
		if ms.HasActiveTurn() {
			turns++
		}
	}
	for _, ps := range proxied {
		if ps.HasActiveTurn() {
			turns++
		}
	}
	return sessions, turns
}

func (s *Server) runningBackgroundProcs() int {
	s.mu.Lock()
	list := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		list = append(list, ms)
	}
	s.mu.Unlock()

	count := 0
	for _, ms := range list {
		for _, p := range ms.app.ListBackgroundProcesses() {
			if p.Status == bgproc.StatusRunning {
				count++
			}
		}
	}
	return count
}

func (s *Server) hasActiveTCPListener() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tcpLn != nil
}

func (s *Server) isEvicted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.evicted
}

func (s *Server) checkCanOpenSession() error {
	if s.closed.Load() {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeDaemonDraining, Message: "daemon is shutting down"}
	}
	s.mu.Lock()
	evicted := s.evicted
	s.mu.Unlock()
	if evicted {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeDaemonDraining, Message: "daemon is draining for shutdown"}
	}
	return nil
}

func (s *Server) checkCanStartTurn() error {
	if s.closed.Load() {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeDaemonDraining, Message: "daemon is shutting down"}
	}
	s.mu.Lock()
	draining := s.evicted || s.idleShutdown
	s.mu.Unlock()
	if draining {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeDaemonDraining, Message: "daemon is draining for shutdown; wait for active turns to finish"}
	}
	return nil
}

func (s *Server) maybeDrainIdle() {
	_, turns := s.activeCounts()
	if turns > 0 {
		return
	}
	s.mu.Lock()
	shouldTrigger := s.restartPending || s.idleShutdown
	s.restartPending = false
	s.idleShutdown = false
	s.mu.Unlock()
	if !shouldTrigger {
		return
	}
	if s.opts.OnIdleRestart != nil {
		go s.opts.OnIdleRestart()
		return
	}
	go func() {
		time.Sleep(shutdownReplyGrace)
		_ = s.Close()
	}()
}

func (s *Server) descriptor(drainIfIdle bool) protocol.DaemonDescriptor {
	skew := s.checkBinarySkew(drainIfIdle)
	sessCount, turnCount := s.activeCounts()
	return protocol.DaemonDescriptor{
		Version:        version.String(),
		Commit:         version.Commit,
		PID:            os.Getpid(),
		StartedAt:      s.startedAt.Format(time.RFC3339),
		Home:           s.homeDir,
		SocketPath:     s.opts.SocketPath,
		ActiveSessions: sessCount,
		ActiveTurns:    turnCount,
		RestartPending: skew,
		TCP:            s.tcpStatusCopy(),
	}
}

func (s *Server) registerHandlers(conn *jsonrpc.Conn, connID string) {
	s.registerGuarded(conn, protocol.MethodInitialize, s.handleInitialize)
	s.registerGuarded(conn, protocol.MethodDaemonInfo, s.handleDaemonInfo)
	s.registerGuarded(conn, protocol.MethodDaemonShutdown, s.handleDaemonShutdown)
	s.registerGuarded(conn, protocol.MethodDaemonTLSReload, s.handleDaemonTLSReload)
	s.registerGuarded(conn, protocol.MethodAppCheckUpdate, s.handleAppCheckUpdate)

	s.registerGuarded(conn, protocol.MethodProjectList, s.handleProjectList)
	s.registerGuarded(conn, protocol.MethodProjectOpen, s.handleProjectOpen)
	s.registerGuarded(conn, protocol.MethodProjectCreate, s.handleProjectCreate)
	s.registerGuarded(conn, protocol.MethodProjectForget, s.handleProjectForget)
	s.registerGuarded(conn, protocol.MethodProjectSetRunAs, s.handleProjectSetRunAs)

	s.registerGuarded(conn, protocol.MethodSessionList, s.handleSessionList)
	s.registerGuarded(conn, protocol.MethodSessionNew, s.handleSessionNew)
	s.registerGuarded(conn, protocol.MethodSessionResume, s.handleSessionResume)
	s.registerGuarded(conn, protocol.MethodSessionFork, s.handleSessionFork)
	s.registerSessionAware(conn, protocol.MethodSessionPromote, s.handleSessionPromote)
	s.registerSessionAware(conn, protocol.MethodSessionRewind, s.handleSessionRewind)
	s.registerGuarded(conn, protocol.MethodSessionAttach, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleSessionAttach(ctx, conn, raw)
	})
	s.registerGuarded(conn, protocol.MethodSessionDetach, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleSessionDetach(ctx, conn, raw)
	})
	s.registerGuarded(conn, protocol.MethodSessionClose, s.handleSessionClose)
	s.registerGuarded(conn, protocol.MethodSessionDelete, s.handleSessionDelete)
	s.registerGuarded(conn, protocol.MethodSessionArchive, s.handleSessionArchive)
	s.registerGuarded(conn, protocol.MethodSessionSnapshot, s.handleSessionSnapshot)
	s.registerSessionAware(conn, protocol.MethodSessionHistory, s.handleSessionHistory)

	s.registerSessionAware(conn, protocol.MethodSessionPrompt, s.handleSessionPrompt)
	s.registerSessionAware(conn, protocol.MethodSessionCancel, s.handleSessionCancel)
	s.registerSessionAware(conn, protocol.MethodSessionPause, s.handleSessionPause)
	s.registerSessionAware(conn, protocol.MethodSessionResumePaused, s.handleSessionResumePaused)
	s.registerSessionAware(conn, protocol.MethodInteractionRespond, s.handleInteractionRespond)

	s.registerSessionAware(conn, protocol.MethodOpsList, s.handleOpsList)
	s.registerSessionAware(conn, protocol.MethodOpsInvoke, s.handleOpsInvoke)
	s.registerSessionAware(conn, protocol.MethodComplete, s.handleComplete)
	s.registerSessionAware(conn, protocol.MethodPlanGet, s.handlePlanGet)
	s.registerSessionAware(conn, protocol.MethodPlanSave, s.handlePlanSave)
	s.registerSessionAware(conn, protocol.MethodPlanRespond, s.handlePlanRespond)
	s.registerSessionAware(conn, protocol.MethodTeamConfigure, s.handleTeamConfigure)
	s.registerSessionAware(conn, protocol.MethodTeamTakeOver, s.handleTeamTakeOver)
	s.registerGuarded(conn, protocol.MethodGoogleChatStatus, s.handleGoogleChatStatus)
	s.registerGuarded(conn, protocol.MethodGoogleChatSet, s.handleGoogleChatSet)
	s.registerFSHandlers(conn)
	s.registerChangesHandlers(conn)
	s.registerTerminalHandlers(conn, connID)
	s.registerLSPHandlers(conn, connID)

	s.registerGuarded(conn, protocol.MethodSettingsSchema, s.handleSettingsSchema)
	s.registerGuarded(conn, protocol.MethodSettingsGet, s.handleSettingsGet)
	s.registerGuarded(conn, protocol.MethodSettingsSet, s.handleSettingsSet)
	s.registerGuarded(conn, protocol.MethodSettingsClear, s.handleSettingsClear)

	s.registerOverlayHandlers(conn)
	s.registerRemoteHandlers(conn)
}

func (s *Server) handleInitialize(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.InitializeParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
	}
	if len(in.ProtocolVersions) > 0 && !slices.Contains(in.ProtocolVersions, protocol.ProtocolVersion) {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeVersionMismatch,
			Message: fmt.Sprintf("unsupported protocol versions %v; daemon speaks v%d", in.ProtocolVersions, protocol.ProtocolVersion),
		}
	}
	// Report RestartPending without self-closing mid-handshake so connecting
	// clients can complete Initialize and coordinate a clean daemon rotation
	// instead of receiving an abrupt EOF.
	return protocol.InitializeResult{
		ProtocolVersion: protocol.ProtocolVersion,
		Daemon:          s.descriptor(false),
		Capabilities: protocol.Capabilities{
			Images:       true,
			Operations:   true,
			Settings:     true,
			ToolHost:     true,
			Overlays:     true,
			FS:           true,
			FSCopyAcross: true,
			FSWatch:      true,
			Changes:      true,
			Terminal:     true,
			EditorLSP:    true,
		},
		CredentialBackend: credentials.DescribeStorage(ctx),
		HostOS:            runtime.GOOS,
		HostArch:          runtime.GOARCH,
		Principal:         principalInfoFor(principalFrom(ctx)),
	}, nil
}

func (s *Server) handleDaemonInfo(_ context.Context, _ json.RawMessage) (any, error) {
	return s.descriptor(true), nil
}

func (s *Server) handleAppCheckUpdate(ctx context.Context, _ json.RawMessage) (any, error) {
	if s.opts.CheckUpdateFunc != nil {
		return s.opts.CheckUpdateFunc(ctx)
	}
	checkCtx, cancel := context.WithTimeout(ctx, appUpdateCheckTimeout)
	defer cancel()

	currentVer := strings.TrimSpace(version.Version)
	if currentVer == "" {
		currentVer = "dev"
	}
	rel, err := selfupdate.CheckLatest(checkCtx, defaultUpdateRepo)
	if err != nil {
		return nil, fmt.Errorf("check for updates: %w", err)
	}
	return protocol.AppCheckUpdateResult{
		CurrentVersion:  currentVer,
		LatestVersion:   rel.TagName,
		UpdateAvailable: selfupdate.IsNewer(currentVer, rel.TagName),
		ReleaseURL:      rel.HTMLURL,
	}, nil
}

func (s *Server) handleDaemonShutdown(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.DaemonShutdownParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
	}
	if in.WhenIdle {
		_, turns := s.activeCounts()
		if turns > 0 {
			s.mu.Lock()
			s.idleShutdown = true
			s.mu.Unlock()
			s.maybeDrainIdle()
			return protocol.DaemonShutdownResult{ShuttingDown: false, RestartPending: true}, nil
		}
	}
	s.mu.Lock()
	s.evicted = true
	s.idleShutdown = true
	s.mu.Unlock()
	go func() {
		time.Sleep(shutdownReplyGrace)
		_ = s.Close()
	}()
	return protocol.DaemonShutdownResult{ShuttingDown: true}, nil
}

func (s *Server) handleProjectList(_ context.Context, _ json.RawMessage) (any, error) {
	projects, err := storage.ListProjects()
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(projects))
	for key := range projects {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	s.mu.Lock()
	liveProjects := make(map[string]bool, len(s.sessions))
	for _, ms := range s.sessions {
		if ms.eng != nil {
			liveProjects[ms.eng.Workspace.Key()] = true
		}
	}
	s.mu.Unlock()

	out := make([]protocol.ProjectRef, 0, len(keys))
	for _, key := range keys {
		ws, pErr := storage.ParseWorkspace(key)
		if pErr != nil {
			ws = storage.Workspace{Root: key}
		}
		count := 0
		hasIsolated := false
		if chatsDir, cErr := session.ChatsDir(key); cErr == nil {
			if infos, lErr := session.ListSessions(chatsDir, ""); lErr == nil {
				count = len(session.FilterSessions(infos, session.ListFilter{IncludeArchived: true}))
				for _, info := range infos {
					if info.Isolated {
						hasIsolated = true
						break
					}
				}
			}
		}
		if count == 0 && hasIsolated && !liveProjects[key] {
			continue
		}
		isGeneral := ws.HostID == "" && storage.IsGeneralWorkspace(ws.Root)
		if isGeneral && count == 0 && !liveProjects[key] {
			continue
		}
		out = append(out, protocol.ProjectRef{
			Root:      ws.Root,
			HostID:    ws.HostID,
			Slug:      projects[key],
			Sessions:  count,
			RunAsUser: s.resolveRunAsUser(key),
			General:   isGeneral,
		})
	}
	return protocol.ProjectListResult{Projects: out}, nil
}

func (s *Server) handleProjectOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProjectOpenParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ws, err := s.resolveWorkspaceArg(in.HostID, in.Root, "project root")
	if err != nil {
		if strings.TrimSpace(in.HostID) == "" && !storage.IsRemoteWorkspaceKey(in.Root) && errors.Is(err, fs.ErrPermission) {
			clean := canonicalizeReadablePrefix(strings.TrimSpace(in.Root))
			return nil, enrichPermissionError(err, storage.Workspace{Root: clean}, clean)
		}
		return nil, err
	}
	if ws.IsRemote() {
		prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return nil, pErr
		}
		ws.HostID = resolvedID
		if prof.BrainRemote.Enabled {
			peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
			if bErr != nil {
				return nil, bErr
			}
			ref, oErr := peer.cli.ProjectOpen(ctx, ws.Root)
			if oErr != nil {
				return nil, enrichPermissionError(oErr, ws, ws.Root)
			}
			if rws, wErr := storage.NewRemoteWorkspace(ws.HostID, ref.Root); wErr == nil {
				ws = rws
			}
			slug, sErr := storage.ProjectSlug(ws.Key())
			if sErr != nil {
				return nil, sErr
			}
			return protocol.ProjectRef{Root: ws.Root, HostID: ws.HostID, Slug: slug, Sessions: ref.Sessions, RunAsUser: ref.RunAsUser}, nil
		}
		probeOpts := s.probeOpts(prof)
		probeOpts.RunAsUser = s.resolveRunAsUser(ws.Key())
		resolvedRoot, rErr := remote.ResolveRemoteDir(ctx, probeOpts, ws.Root)
		if rErr != nil {
			return nil, enrichPermissionError(rErr, ws, ws.Root)
		}
		ws.Root = resolvedRoot
	} else {
		runAsUser := s.resolveRunAsUser(ws.Key())
		var (
			info os.FileInfo
			sErr error
		)
		if runAsUser != "" {
			lease, lErr := s.sudoPool.Acquire(ctx, ws.Root, runAsUser, s.hostPolicyFor(ws.Key()))
			if lErr != nil {
				return nil, lErr
			}
			info, sErr = lease.Stat(ws.Root)
			lease.Release()
		} else {
			info, sErr = os.Stat(ws.Root)
		}
		if sErr != nil {
			return nil, enrichPermissionError(sErr, ws, ws.Root)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("project/open: %q is not a directory", ws.Root)
		}
	}
	wsKey := ws.Key()
	slug, err := storage.ProjectSlug(wsKey)
	if err != nil {
		return nil, err
	}
	s.warmProjectEnvAsync(wsKey)
	count := 0
	if chatsDir, cErr := session.ChatsDir(wsKey); cErr == nil {
		if infos, lErr := session.ListSessions(chatsDir, ""); lErr == nil {
			count = len(session.FilterSessions(infos, session.ListFilter{IncludeArchived: true}))
		}
	}
	return protocol.ProjectRef{
		Root:      ws.Root,
		HostID:    ws.HostID,
		Slug:      slug,
		Sessions:  count,
		RunAsUser: s.resolveRunAsUser(wsKey),
		General:   ws.HostID == "" && storage.IsGeneralWorkspace(ws.Root),
	}, nil
}

func (s *Server) handleProjectCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProjectCreateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if strings.TrimSpace(in.HostID) != "" || storage.IsRemoteWorkspaceKey(in.Path) {
		ws, err := s.resolveWorkspaceArg(in.HostID, in.Path, "project path")
		if err != nil {
			return nil, err
		}
		prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
		if err != nil {
			return nil, err
		}
		ws.HostID = resolvedID
		if prof.BrainRemote.Enabled {
			peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
			if bErr != nil {
				return nil, bErr
			}
			ref, cErr := peer.cli.ProjectCreate(ctx, ws.Root, in.GitInit)
			if cErr != nil {
				return nil, enrichPermissionError(cErr, ws, ws.Root)
			}
			if rws, wErr := storage.NewRemoteWorkspace(ws.HostID, ref.Root); wErr == nil {
				ws = rws
			}
			slug, sErr := storage.ProjectSlug(ws.Key())
			if sErr != nil {
				return nil, sErr
			}
			return protocol.ProjectRef{Root: ws.Root, HostID: ws.HostID, Slug: slug, Sessions: ref.Sessions, RunAsUser: ref.RunAsUser}, nil
		}
		probeOpts := s.probeOpts(prof)
		probeOpts.RunAsUser = s.resolveRunAsUser(ws.Key())
		resolvedRoot, err := remote.CreateRemoteDir(ctx, probeOpts, ws.Root, in.GitInit)
		if err != nil {
			return nil, enrichPermissionError(err, ws, ws.Root)
		}
		ws.Root = resolvedRoot
		slug, err := storage.ProjectSlug(ws.Key())
		if err != nil {
			return nil, err
		}
		return protocol.ProjectRef{Root: ws.Root, HostID: ws.HostID, Slug: slug, Sessions: 0, RunAsUser: s.resolveRunAsUser(ws.Key())}, nil
	}
	path := strings.TrimSpace(in.Path)
	if path == "" || !filepath.IsAbs(path) {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: "project path must be a non-empty absolute path"}
	}
	clean := filepath.Clean(path)
	runAs := ""
	if runtime.GOOS != "windows" {
		runAs = s.resolveRunAsUser(canonicalizeReadablePrefix(clean))
		if runAs == "" {
			runAs = s.resolveRunAsUser(clean)
		}
	}
	if runAs != "" {
		mkdirCmd := exec.CommandContext(ctx, "sudo", "-n", "-H", "-u", runAs, "--", "mkdir", "-p", "--", clean)
		if out, err := mkdirCmd.CombinedOutput(); err != nil {
			msg := strings.TrimSpace(string(out))
			if msg != "" {
				return nil, enrichPermissionError(fmt.Errorf("project/create (sudo -u %s): %w: %s", runAs, err, msg), storage.Workspace{Root: clean}, clean)
			}
			return nil, enrichPermissionError(fmt.Errorf("project/create (sudo -u %s): %w", runAs, err), storage.Workspace{Root: clean}, clean)
		}
		if in.GitInit {
			gitCmd := exec.CommandContext(ctx, "sudo", "-n", "-H", "-u", runAs, "--", "git", "init", "-q", clean)
			if out, err := gitCmd.CombinedOutput(); err != nil {
				return nil, fmt.Errorf("git init (sudo -u %s): %w: %s", runAs, err, strings.TrimSpace(string(out)))
			}
		}
	} else {
		if err := os.MkdirAll(clean, 0o755); err != nil {
			return nil, enrichPermissionError(fmt.Errorf("project/create: %w", err), storage.Workspace{Root: clean}, clean)
		}
		if in.GitInit {
			cmd := exec.CommandContext(ctx, "git", "init", "-q", clean)
			if out, err := cmd.CombinedOutput(); err != nil {
				return nil, fmt.Errorf("git init: %w: %s", err, strings.TrimSpace(string(out)))
			}
		}
	}
	root, err := canonicalProjectRoot(clean, "project path")
	if err != nil {
		if runAs != "" && errors.Is(err, fs.ErrPermission) {
			root = canonicalizeReadablePrefix(clean)
		} else {
			return nil, err
		}
	}
	slug, err := storage.ProjectSlug(root)
	if err != nil {
		return nil, err
	}
	s.warmProjectEnvAsync(root)
	return protocol.ProjectRef{Root: root, Slug: slug, Sessions: 0, RunAsUser: s.resolveRunAsUser(root)}, nil
}

// handleProjectSetRunAs persists or clears a per-workspace `sudo -u <user>`
// elevation target in global settings, evicts existing pooled ToolHost leases,
// and closes live idle sessions for that workspace so clients reconnect under
// the new user identity.
func (s *Server) handleProjectSetRunAs(ctx context.Context, raw json.RawMessage) (any, error) {
	if principalFrom(ctx).isGoogleChat() {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: "changing workspace sudo user from Google Chat is blocked for security",
		}
	}
	var in protocol.ProjectSetRunAsParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	cleanUser, err := config.ValidateRunAsUser(in.User)
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ws, err := s.resolveWorkspaceArg(in.HostID, in.Root, "root")
	if err != nil {
		// Allow setting runAsUser on a local workspace whose parent directory is
		// currently inaccessible to the unprivileged daemon user.
		if strings.TrimSpace(in.HostID) == "" && !storage.IsRemoteWorkspaceKey(in.Root) &&
			errors.Is(err, fs.ErrPermission) && filepath.IsAbs(strings.TrimSpace(in.Root)) {
			ws = storage.Workspace{Root: canonicalizeReadablePrefix(strings.TrimSpace(in.Root))}
		} else {
			return nil, err
		}
	}
	return s.setRunAsForWorkspace(ctx, ws, cleanUser, "")
}

// setRunAsForWorkspace is the single authoritative daemon implementation for
// changing a workspace's sudo -u target user, shared by project/setRunAs and
// daemon-hosted /sudo slash invocations. When deferCloseID is non-empty, that
// session is detached immediately from s.sessions and closed right after its
// InvokeOperation releases opMu so the in-flight RPC returns cleanly.
func (s *Server) setRunAsForWorkspace(ctx context.Context, ws storage.Workspace, rawUser, deferCloseID string) (protocol.ProjectSetRunAsResult, error) {
	cleanUser, err := config.ValidateRunAsUser(rawUser)
	if err != nil {
		return protocol.ProjectSetRunAsResult{}, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if ws.IsRemote() {
		prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return protocol.ProjectSetRunAsResult{}, pErr
		}
		ws.HostID = resolvedID
		if prof.BrainRemote.Enabled {
			peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
			if bErr != nil {
				return protocol.ProjectSetRunAsResult{}, bErr
			}
			res, fErr := peer.cli.ProjectSetRunAs(ctx, protocol.ProjectSetRunAsParams{
				Root: ws.Root,
				User: cleanUser,
			})
			if fErr != nil {
				return protocol.ProjectSetRunAsResult{}, fErr
			}
			wsKey := ws.Key()
			_, ver, mErr := s.storeReg.Global().Mutate(0, func(gs *config.Settings) error {
				if cleanUser == "" {
					return gs.ClearRunAsUserForWorkspace(wsKey)
				}
				return gs.SetRunAsUserForWorkspace(wsKey, cleanUser)
			})
			if mErr != nil {
				s.logger.Warn("mirror brain-remote runAsUser in local global settings failed", "workspace", wsKey, "error", mErr)
			} else {
				s.mu.Lock()
				conns := make([]*jsonrpc.Conn, 0, len(s.conns))
				for c := range s.conns {
					conns = append(conns, c)
				}
				s.mu.Unlock()
				evMsg := protocol.Event{
					Type:        protocol.EventSettingsChanged,
					Scope:       config.ScopeGlobal.String(),
					HostID:      ws.HostID,
					Root:        ws.Root,
					SettingsVer: ver,
				}
				for _, c := range conns {
					_ = c.Notify(context.Background(), protocol.NotifyEvent, evMsg)
				}
			}
			res.HostID = ws.HostID
			return *res, nil
		}
	} else if cleanUser != "" && runtime.GOOS == "windows" {
		return protocol.ProjectSetRunAsResult{}, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "sudo -u is not supported on Windows"}
	}

	wsKey := ws.Key()
	s.pathMigrateMu.Lock()
	var matching []*managedSession
	s.mu.Lock()
	for _, ms := range s.sessions {
		if ms != nil && workspaceKeysMatch(ms.workspaceKey(), wsKey) {
			matching = append(matching, ms)
		}
	}
	s.mu.Unlock()

	for _, ms := range matching {
		if ms.HasActiveTurn() {
			s.pathMigrateMu.Unlock()
			return protocol.ProjectSetRunAsResult{}, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeTurnInProgress,
				Message: "cannot change runAsUser while an agent turn is active in this workspace",
			}
		}
	}

	_, ver, err := s.storeReg.Global().Mutate(0, func(gs *config.Settings) error {
		if cleanUser == "" {
			return gs.ClearRunAsUserForWorkspace(wsKey)
		}
		return gs.SetRunAsUserForWorkspace(wsKey, cleanUser)
	})
	if err != nil {
		s.pathMigrateMu.Unlock()
		return protocol.ProjectSetRunAsResult{}, fmt.Errorf("project/setRunAs: %w", err)
	}
	if s.storeReg != nil {
		s.storeReg.EvictProject(wsKey)
	}

	// Detach idle workspace sessions while holding pathMigrateMu so no new turn
	// can start on a session bound to the old ToolHost identity.
	closing := make([]*managedSession, 0, len(matching))
	var deferred *managedSession
	reconnected := 0
	s.mu.Lock()
	for _, ms := range matching {
		if cur, ok := s.sessions[ms.id]; ok && cur == ms {
			delete(s.sessions, ms.id)
			reconnected++
			if deferCloseID != "" && ms.id == deferCloseID {
				deferred = ms
			} else {
				closing = append(closing, ms)
			}
		}
	}
	conns := make([]*jsonrpc.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	s.pathMigrateMu.Unlock()

	for _, ms := range closing {
		_ = ms.Close("run_as_changed")
	}
	if s.termMgr != nil {
		s.termMgr.KillWorkspace(wsKey)
	}
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.CloseWorkspace(wsKey)
	}
	s.editorLSP.StopWorkspace(wsKey)
	s.abortFSUploadsForWorkspace(wsKey)
	if ws.IsRemote() {
		if s.remotePool != nil {
			s.remotePool.EvictWorkspace(ws.HostID, ws.Root)
		}
	} else if s.sudoPool != nil {
		s.sudoPool.EvictRoot(ws.Root)
	}

	evMsg := protocol.Event{
		Type:        protocol.EventSettingsChanged,
		Scope:       config.ScopeGlobal.String(),
		HostID:      ws.HostID,
		Root:        ws.Root,
		SettingsVer: ver,
	}
	for _, c := range conns {
		_ = c.Notify(context.Background(), protocol.NotifyEvent, evMsg)
	}

	if deferred != nil {
		msToClose := deferred
		if s.gchat != nil {
			s.gchat.OnSessionClosed(msToClose.id)
		}
		if !s.spawnBackground(func(context.Context) {
			msToClose.opMu.Lock()
			msToClose.mu.Lock()
			alreadyClosed := msToClose.closed
			msToClose.mu.Unlock()
			msToClose.opMu.Unlock()
			if !alreadyClosed {
				_ = msToClose.Close("run_as_changed")
			}
		}) {
			_ = msToClose.Close("run_as_changed")
		}
	}

	return protocol.ProjectSetRunAsResult{
		Root:        ws.Root,
		HostID:      ws.HostID,
		User:        cleanUser,
		Reconnected: reconnected,
	}, nil
}

func formatDaemonSudoConfirmation(res protocol.ProjectSetRunAsResult) string {
	unit := "sessions"
	if res.Reconnected == 1 {
		unit = "session"
	}
	if strings.TrimSpace(res.User) == "" {
		if res.Reconnected > 0 {
			return fmt.Sprintf("Workspace sudo elevation disabled (reconnected %d %s).", res.Reconnected, unit)
		}
		return "Workspace sudo elevation disabled."
	}
	if res.Reconnected > 0 {
		return fmt.Sprintf("Workspace sudo elevation set to %s (reconnected %d %s).", res.User, res.Reconnected, unit)
	}
	return fmt.Sprintf("Workspace sudo elevation set to %s.", res.User)
}

func (s *Server) handleSessionList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionListParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
	}

	projects := map[string]string{}
	filterKey := ""
	filterHostOnly := strings.TrimSpace(in.HostID)
	parentFilter := strings.TrimSpace(in.ParentSessionID)
	if strings.TrimSpace(in.Root) != "" {
		ws, err := s.resolveWorkspaceArg(in.HostID, in.Root, "root")
		if err != nil {
			return nil, err
		}
		if ws.IsRemote() {
			prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
			if pErr == nil {
				ws.HostID = resolvedID
				if prof.BrainRemote.Enabled {
					remoteRes, bErr := s.listBrainRemoteSessions(ctx, ws.HostID, ws.Root, in.Scope, parentFilter, in.IncludeArchived, prof)
					if bErr != nil {
						return nil, bErr
					}
					return *remoteRes, nil
				}
			}
		}
		key := ws.Key()
		allProjects, err := storage.ListProjects()
		if err != nil {
			return nil, err
		}
		if slug, ok := lookupProjectSlug(allProjects, key); ok {
			projects[key] = slug
		}
		filterKey = key
		filterHostOnly = ""
	} else {
		var err error
		allProjects, err := storage.ListProjects()
		if err != nil {
			return nil, err
		}
		if filterHostOnly != "" {
			prof, resolvedID, pErr := s.lookupRemoteProfile(filterHostOnly)
			if pErr == nil {
				filterHostOnly = resolvedID
				if prof.BrainRemote.Enabled {
					remoteRes, bErr := s.listBrainRemoteSessions(ctx, filterHostOnly, "", in.Scope, parentFilter, in.IncludeArchived, prof)
					if bErr != nil {
						return nil, bErr
					}
					return *remoteRes, nil
				}
			}
		}
		for k, slug := range allProjects {
			if filterHostOnly != "" {
				ws, _ := storage.ParseWorkspace(k)
				if ws.HostID != filterHostOnly {
					continue
				}
			}
			projects[k] = slug
		}
	}

	s.mu.Lock()
	liveIDs := make(map[string]*managedSession, len(s.sessions))
	// byRecord maps the record each live session is currently writing to its
	// handle, so a rotated session (/clear, /chat fork) lists once, under
	// its stable handle, instead of as a phantom live entry for the old
	// record plus an unattachable duplicate for the new one.
	byRecord := make(map[string]*managedSession, len(s.sessions))
	for id, ms := range s.sessions {
		liveIDs[id] = ms
		byRecord[ms.recordID()] = ms
	}
	proxiedLive := make(map[string]*proxiedRemoteSession, len(s.proxiedSessions))
	for id, ps := range s.proxiedSessions {
		proxiedLive[id] = ps
	}
	s.mu.Unlock()

	parentRecordFilter := parentFilter
	if parentFilter != "" {
		if parentMS, ok := liveIDs[parentFilter]; ok {
			if recID := parentMS.recordID(); recID != "" {
				parentRecordFilter = recID
			}
		}
	}
	matchesParent := func(pid string) bool {
		if pid == "" {
			return false
		}
		return pid == parentFilter || pid == parentRecordFilter
	}

	seen := make(map[string]bool)
	type persistedLeaseBadge struct {
		leadID     string
		memberName string
	}
	persistedLeases := make(map[string]persistedLeaseBadge)
	var out []protocol.SessionSummary
	keys := make([]string, 0, len(projects))
	for k := range projects {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, projKey := range keys {
		ws, pErr := storage.ParseWorkspace(projKey)
		if pErr != nil {
			ws = storage.Workspace{Root: projKey}
		}
		slug := projects[projKey]
		chatsDir, err := session.ChatsDir(projKey)
		if err != nil {
			continue
		}
		var infos []session.SessionInfo
		if parentFilter != "" {
			infos, err = session.ListSideQuestions(chatsDir, parentRecordFilter)
			if err == nil && parentFilter != parentRecordFilter {
				if extra, eErr := session.ListSideQuestions(chatsDir, parentFilter); eErr == nil {
					infos = append(infos, extra...)
				}
			}
		} else {
			infos, err = session.ListSessions(chatsDir, "")
		}
		if err != nil {
			continue
		}
		tmpDir, _ := storage.ProjectTmpDir(projKey)
		for _, info := range infos {
			listID, live, recordID, model := info.ID, false, "", ""
			branch := info.Branch
			msgCount := info.MessageCount
			isTemp := info.Temporary
			isSideQ := info.SideQuestion
			parentID := info.ParentSessionID
			preview := info.BranchedFromPreview
			duringTurn := info.BranchedDuringTurn
			if owner, ok := byRecord[info.ID]; ok {
				listID, live = owner.id, true
				seen[owner.id] = true
				isTemp = owner.isTemporary()
				liveSideQ, liveParent, livePreview, liveDuring := owner.sideQuestionMeta()
				isSideQ = liveSideQ
				if liveParent != "" {
					parentID = liveParent
				}
				if livePreview != "" {
					preview = livePreview
				}
				duringTurn = duringTurn || liveDuring
				if owner.id != info.ID {
					recordID = info.ID
				}
				// Live rows show the runner's current model and live local
				// branch, like the not-yet-persisted rows below, so /model and
				// branch switches show up immediately.
				if owner.eng != nil && owner.eng.Runner != nil {
					model = owner.eng.Runner.Model()
					msgCount = max(msgCount, len(owner.eng.Runner.History()))
				}
				if owner.eng != nil && owner.eng.Workspace.HostID == "" {
					if liveBranch := session.CurrentBranch(owner.eng.Root); liveBranch != "" {
						branch = liveBranch
					}
				}
			} else if _, handleTaken := liveIDs[info.ID]; handleTaken {
				// The live handle that started this record has rotated to
				// another record (/clear, /chat fork) and is listed under
				// that one. Listing the abandoned record too would put two
				// rows with the same ID in the sidebar, so it stays hidden
				// until the handle closes; /chat resume inside the session
				// can still reach it, and session/resume gives it a fresh
				// handle.
				continue
			} else if tmpDir != "" {
				st, _ := session.Probe(tmpDir, info.ID)
				live = st == session.ProbeLive
			}
			if parentFilter != "" {
				if !isSideQ || !matchesParent(parentID) {
					continue
				}
			} else {
				if isSideQ || info.Isolated || (info.Kind != "" && info.Kind != "main") {
					continue
				}
			}
			// Non-live temporary records are never listed (even before a sweep runs).
			if isTemp && !live {
				continue
			}
			// Non-live archived records are hidden unless the caller opted in.
			if info.Archived && !in.IncludeArchived && !live {
				continue
			}
			isLead, leasedByID, memberName := s.team.SummaryBadges(listID)
			isPaused := s.team.IsPaused(listID)
			if !live && !isLead && info.IsTeamLead {
				isLead = true
			}
			if !live && info.IsPaused {
				isPaused = true
			}
			if !live && info.IsTeamLead && !info.Archived && !isTemp {
				for _, m := range info.TeamMembers {
					mid := strings.TrimSpace(m.SessionID)
					if mid == "" || mid == listID {
						continue
					}
					if _, exists := persistedLeases[mid]; !exists {
						persistedLeases[mid] = persistedLeaseBadge{
							leadID:     listID,
							memberName: strings.TrimSpace(m.Name),
						}
					}
				}
			}
			out = append(out, protocol.SessionSummary{
				SessionID:           listID,
				Slug:                slug,
				Root:                ws.Root,
				HostID:              ws.HostID,
				Title:               info.DisplayName,
				Branch:              branch,
				Model:               model,
				Live:                live,
				Updated:             info.LastUpdated,
				RecordID:            recordID,
				MessageCount:        msgCount,
				Archived:            info.Archived,
				Temporary:           isTemp,
				SideQuestion:        isSideQ,
				ParentSessionID:     parentID,
				BranchedFromPreview: preview,
				BranchedDuringTurn:  duringTurn,
				RunAsUser:           s.resolveRunAsUser(projKey),
				General:             ws.HostID == "" && storage.IsGeneralWorkspace(ws.Root),
				IsTeamLead:          isLead,
				IsPaused:            isPaused,
				LeasedBySessionID:   leasedByID,
				TeamMemberName:      memberName,
				GoogleChatBridged:   s.gchat != nil && s.gchat.IsSessionBridged(listID),
			})
		}
	}

	// Include newly created daemon sessions that have not yet written a user
	// turn to JSONL.
	for id, ms := range liveIDs {
		if seen[id] {
			continue
		}
		isSideQ, parentID, preview, duringTurn := ms.sideQuestionMeta()
		if parentFilter != "" {
			if !isSideQ || !matchesParent(parentID) {
				continue
			}
		} else if isSideQ {
			continue
		}
		msKey := ms.workspaceKey()
		if filterKey != "" && filterKey != msKey {
			continue
		}
		if filterHostOnly != "" && ms.eng.Workspace.HostID != filterHostOnly {
			continue
		}
		slug, _ := storage.ProjectSlug(msKey)
		updated := ""
		if ts := ms.lastActive.Load(); ts > 0 {
			updated = time.Unix(0, ts).UTC().Format(time.RFC3339Nano)
		}
		recordID := ms.recordID()
		if recordID == id {
			recordID = ""
		}
		branch := ""
		if ms.eng.Workspace.HostID == "" {
			branch = session.CurrentBranch(ms.eng.Root)
		}
		msgCount := 0
		if ms.eng != nil && ms.eng.Runner != nil {
			msgCount = len(ms.eng.Runner.History())
		}
		isLead, leasedByID, memberName := s.team.SummaryBadges(id)
		isPaused := s.team.IsPaused(id)
		out = append(out, protocol.SessionSummary{
			SessionID:           id,
			RecordID:            recordID,
			Branch:              branch,
			Slug:                slug,
			Root:                ms.eng.Root,
			HostID:              ms.eng.Workspace.HostID,
			Title:               ms.liveTitle(),
			Model:               ms.eng.Runner.Model(),
			Live:                true,
			Updated:             updated,
			MessageCount:        msgCount,
			Temporary:           ms.isTemporary(),
			SideQuestion:        isSideQ,
			ParentSessionID:     parentID,
			BranchedFromPreview: preview,
			BranchedDuringTurn:  duringTurn,
			RunAsUser:           s.resolveRunAsUser(msKey),
			General:             ms.eng.Workspace.HostID == "" && storage.IsGeneralWorkspace(ms.eng.Root),
			IsTeamLead:          isLead,
			IsPaused:            isPaused,
			LeasedBySessionID:   leasedByID,
			TeamMemberName:      memberName,
			GoogleChatBridged:   s.gchat != nil && s.gchat.IsSessionBridged(id),
		})
	}
	for id, ps := range proxiedLive {
		if seen[id] {
			continue
		}
		h := ps.Handle()
		if parentFilter != "" {
			if !h.SideQuestion || !matchesParent(h.ParentSessionID) {
				continue
			}
		} else if h.SideQuestion {
			continue
		}
		psKey := ps.ws.Key()
		if filterKey != "" && filterKey != psKey {
			continue
		}
		if filterHostOnly != "" && ps.ws.HostID != filterHostOnly {
			continue
		}
		slug, _ := storage.ProjectSlug(psKey)
		updated := ""
		if ts := ps.lastActive.Load(); ts > 0 {
			updated = time.Unix(0, ts).UTC().Format(time.RFC3339Nano)
		}
		out = append(out, protocol.SessionSummary{
			SessionID:           id,
			Slug:                slug,
			Root:                ps.ws.Root,
			HostID:              ps.ws.HostID,
			Title:               "Remote chat",
			Model:               h.Model,
			Live:                true,
			Updated:             updated,
			Temporary:           h.Status.Temporary,
			SideQuestion:        h.SideQuestion,
			ParentSessionID:     h.ParentSessionID,
			BranchedFromPreview: h.BranchedFromPreview,
			BranchedDuringTurn:  h.BranchedDuringTurn,
			RunAsUser:           firstNonEmpty(h.RunAsUser, h.Status.RunAsUser, s.resolveRunAsUser(psKey)),
			GoogleChatBridged:   s.gchat != nil && s.gchat.IsSessionBridged(id),
		})
	}
	if len(persistedLeases) > 0 {
		for i := range out {
			if out[i].Live || out[i].LeasedBySessionID != "" || out[i].IsTeamLead {
				continue
			}
			if badge, ok := persistedLeases[out[i].SessionID]; ok {
				out[i].LeasedBySessionID = badge.leadID
				out[i].TeamMemberName = badge.memberName
			}
		}
	}
	var checkpoints []protocol.CheckpointSummary
	if filterKey != "" {
		if _, registered := projects[filterKey]; registered {
			if chatsDir, cErr := session.ChatsDir(filterKey); cErr == nil {
				if cpInfos, lErr := session.ListCheckpoints(chatsDir); lErr == nil && len(cpInfos) > 0 {
					checkpoints = make([]protocol.CheckpointSummary, 0, len(cpInfos))
					for _, cp := range cpInfos {
						checkpoints = append(checkpoints, protocol.CheckpointSummary{
							Tag:          cp.Tag,
							UpdatedAt:    cp.UpdatedAt,
							MessageCount: cp.MessageCount,
							Model:        cp.Model,
						})
					}
				}
			}
		}
	}
	return protocol.SessionListResult{
		Sessions:    out,
		Checkpoints: checkpoints,
	}, nil
}

func (s *Server) handleSessionNew(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := s.checkCanOpenSession(); err != nil {
		return nil, err
	}
	var in protocol.SessionNewParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if in.General {
		if strings.TrimSpace(in.HostID) != "" {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "general chat cannot target a remote host"}
		}
		if trimmedRoot := strings.TrimSpace(in.Root); trimmedRoot != "" && !storage.IsGeneralWorkspace(trimmedRoot) {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "general chat cannot specify a project root"}
		}
		generalRoot, gErr := storage.GeneralWorkspaceRoot()
		if gErr != nil {
			return nil, fmt.Errorf("resolve general workspace: %w", gErr)
		}
		in.Root = generalRoot
	}
	p := openManagedParams{
		root:      in.Root,
		hostID:    in.HostID,
		mode:      in.Mode,
		model:     in.Model,
		approval:  in.Approval,
		yolo:      in.Yolo,
		readOnly:  in.ReadOnly,
		temporary: in.Temporary,
	}
	if ws, wErr := s.resolveWorkspaceArg(in.HostID, in.Root, "workspace root"); wErr == nil && ws.IsRemote() {
		prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return nil, pErr
		}
		ws.HostID = resolvedID
		if prof.BrainRemote.Enabled {
			ps, created, bErr := s.openBrainRemoteSession(ctx, ws, prof, p)
			if bErr != nil {
				return nil, bErr
			}
			h := ps.Handle()
			h.Created = created
			return h, nil
		}
	}
	ms, created, err := s.openManagedSession(ctx, p)
	if err != nil {
		return nil, err
	}
	h := ms.Handle()
	h.Created = created
	return h, nil
}

func (s *Server) handleSessionResume(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := s.checkCanOpenSession(); err != nil {
		return nil, err
	}
	var in protocol.SessionResumeParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if strings.TrimSpace(in.Ref) == "" {
		in.Ref = session.ResumeLatest
	}
	// If the requested session is already live in this daemon, return its
	// handle directly so multiple clients share one managedSession.
	s.mu.Lock()
	if existing := s.liveSessionForRecordLocked(strings.TrimSpace(in.Ref)); existing != nil {
		s.mu.Unlock()
		s.maybeWakeRemoteSession(existing)
		return existing.Handle(), nil
	}
	if existingProxied, ok := s.proxiedSessions[strings.TrimSpace(in.Ref)]; ok {
		s.mu.Unlock()
		return existingProxied.Handle(), nil
	}
	s.mu.Unlock()
	if isLatestSessionRef(in.Ref) && strings.TrimSpace(in.Root) != "" {
		ws, err := s.resolveWorkspaceArg(in.HostID, in.Root, "workspace root")
		if err != nil {
			return nil, err
		}
		if ws.IsRemote() {
			if _, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID); pErr == nil {
				ws.HostID = resolvedID
			}
		}
		s.mu.Lock()
		latest := s.latestLiveSessionLocked(ws.Key())
		latestProxied := s.latestProxiedSessionLocked(ws.Key())
		s.mu.Unlock()
		if latest != nil {
			s.maybeWakeRemoteSession(latest)
			return latest.Handle(), nil
		}
		if latestProxied != nil {
			return latestProxied.Handle(), nil
		}
	}

	p := openManagedParams{
		root:     in.Root,
		hostID:   in.HostID,
		resume:   in.Ref,
		mode:     in.Mode,
		model:    in.Model,
		approval: in.Approval,
		yolo:     in.Yolo,
		readOnly: in.ReadOnly,
	}
	if ws, wErr := s.resolveWorkspaceArg(in.HostID, in.Root, "workspace root"); wErr == nil && ws.IsRemote() {
		prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return nil, pErr
		}
		ws.HostID = resolvedID
		if prof.BrainRemote.Enabled {
			ps, created, bErr := s.openBrainRemoteSession(ctx, ws, prof, p)
			if bErr != nil {
				return nil, bErr
			}
			h := ps.Handle()
			h.Created = created
			return h, nil
		}
	}

	ms, created, err := s.openManagedSession(ctx, p)
	if err != nil {
		return nil, err
	}
	h := ms.Handle()
	h.Created = created
	return h, nil
}

// liveSessionForRecordLocked returns the live session ref names: either its
// stable handle ID (what clients hold and the session list reports), or the
// record its recorder currently writes after /clear or /chat fork rotated it.
// The handle wins so a client re-resuming its own handle never forks a second
// session onto the abandoned record. The caller must hold s.mu.
func (s *Server) liveSessionForRecordLocked(ref string) *managedSession {
	if ref == "" {
		return nil
	}
	if ms, ok := s.sessions[ref]; ok {
		return ms
	}
	for _, ms := range s.sessions {
		if ms.recordID() == ref {
			return ms
		}
	}
	return nil
}

// liveSessionForRecord returns the live session matching ref (handle ID or
// active record ID), or nil if none is live. Safe to call without s.mu.
func (s *Server) liveSessionForRecord(ref string) *managedSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveSessionForRecordLocked(strings.TrimSpace(ref))
}

// latestLiveSessionLocked returns the most recently active live session on
// workspaceKey, or nil. Ties break on session ID so the choice never depends
// on map iteration order. The caller must hold s.mu.
func (s *Server) latestLiveSessionLocked(workspaceKey string) *managedSession {
	var best *managedSession
	var bestAt int64
	for _, ms := range s.sessions {
		if ms.workspaceKey() != workspaceKey || ms.isTemporary() || ms.isSideQuestion() {
			continue
		}
		at := ms.lastActive.Load()
		if best == nil || at > bestAt || (at == bestAt && ms.id > best.id) {
			best, bestAt = ms, at
		}
	}
	return best
}

// canonicalProjectRoot validates a client-supplied root and resolves it with
// storage.CanonicalRoot. Live sessions are keyed by the engine's canonical
// root, so a client naming the same directory through a symlink must still
// find them. what names the field in the workspace_required error.
func canonicalProjectRoot(raw, what string) (string, error) {
	root := strings.TrimSpace(raw)
	if root == "" || !filepath.IsAbs(root) {
		return "", &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: what + " must be a non-empty absolute path"}
	}
	canonical, err := storage.CanonicalRoot(root)
	if err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	return canonical, nil
}

type openManagedParams struct {
	sessionID              string
	root                   string
	hostID                 string
	resume                 string
	mode                   string
	model                  string
	approval               string
	yolo                   bool
	readOnly               bool
	temporary              bool
	sideQuestion           bool
	parentSessionID        string
	branchedFromPreview    string
	branchedDuringTurn     bool
	initialHistory         []provider.Message
	initialSummary         string
	initialChatSettings    *config.Settings
	autoDenyConfirmations  bool
	skipTeamLeadAutoResume bool
}

// openManagedSession opens an engine session and registers it. The bool is
// false when a concurrent resume of the same session won the race and the
// already-registered session is returned instead.
func (s *Server) openManagedSession(ctx context.Context, p openManagedParams) (*managedSession, bool, error) {
	ws, err := s.resolveWorkspaceArg(p.hostID, p.root, "workspace root")
	if err != nil {
		return nil, false, err
	}

	approvalMode := agent.ApprovalDefault
	if p.yolo {
		approvalMode = agent.ApprovalYolo
	} else if raw := strings.TrimSpace(p.approval); raw != "" {
		parsed, err := agent.ParseApprovalMode(raw)
		if err != nil {
			return nil, false, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
		approvalMode = parsed
	}

	var modeOverride *modes.Mode
	if raw := strings.TrimSpace(p.mode); raw != "" {
		parsed, err := modes.ParseMode(raw)
		if err != nil {
			return nil, false, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
		modeOverride = &parsed
	}

	var readOnlyPtr *bool
	if p.readOnly {
		ro := true
		readOnlyPtr = &ro
	}

	var host tools.Host
	var hostEnv []string
	var releaseLease func()
	var remoteConn remoteConnector
	remoteHostLabel := ""
	leasedRoot := ws.Root
	initialHostState := ""

	runAsUser := ""
	if ws.IsRemote() {
		prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return nil, false, pErr
		}
		ws.HostID = resolvedID
		remoteHostLabel = strings.TrimSpace(prof.Label)
		if remoteHostLabel == "" {
			remoteHostLabel = ws.HostID
		}
		if gErr := s.ensureRemoteBinary(ctx, ws.HostID, prof); gErr != nil {
			return nil, false, gErr
		}
		wsKey := ws.Key()
		runAsUser = s.resolveRunAsUser(wsKey)
		policy := s.hostPolicyFor(wsKey)
		lease, lErr := s.remotePool.Acquire(ctx, remote.AcquireRequest{
			HostID:    ws.HostID,
			Root:      ws.Root,
			RunAsUser: runAsUser,
			Profile:   prof,
			Policy:    policy,
		})
		if lErr != nil {
			return nil, false, lErr
		}
		host = lease
		remoteConn = lease
		releaseLease = lease.Release
		initialHostState = string(lease.State().State)
		hostEnv, _ = lease.Env(ctx)
	} else if localRunAs := s.resolveRunAsUser(ws.Key()); localRunAs != "" {
		runAsUser = localRunAs
		lease, lErr := s.sudoPool.Acquire(ctx, ws.Root, runAsUser, s.hostPolicyFor(ws.Key()))
		if lErr != nil {
			return nil, false, lErr
		}
		host = lease
		releaseLease = lease.Release
		hostEnv, _ = lease.Env(ctx)
	} else if s.opts.SkipLoginShellEnv {
		host = tools.LocalHost{}
		hostEnv, _ = host.Env(ctx)
	} else {
		hostEnv, _ = s.envCache.Get(ctx, ws.Root)
		host = s.envCache.HostFor(ws.Root)
	}

	pool, releasePool := s.lspPools.Acquire(ws.Key(), hostEnv)
	var closeOnce sync.Once
	onClose := func() {
		closeOnce.Do(func() {
			releasePool()
			if releaseLease != nil {
				releaseLease()
			}
		})
	}

	sessID := strings.TrimSpace(p.sessionID)
	if sessID == "" {
		sessID = engine.NewSessionID()
	}
	var teamCtrl *sessionTeamController
	var teamCtrlIface agent.TeamController
	if !p.sideQuestion && s.team != nil {
		teamCtrl = &sessionTeamController{srv: s}
		teamCtrlIface = teamCtrl
	}
	engSess, err := engine.OpenSession(ctx, engine.Options{
		Root:                  ws.Root,
		Workspace:             ws,
		SessionID:             sessID,
		Interactive:           true,
		ModelOverride:         p.model,
		Resume:                p.resume,
		Temporary:             p.temporary,
		SideQuestion:          p.sideQuestion,
		ParentSessionID:       p.parentSessionID,
		BranchedFromPreview:   p.branchedFromPreview,
		BranchedDuringTurn:    p.branchedDuringTurn,
		InitialHistory:        p.initialHistory,
		InitialSummary:        p.initialSummary,
		InitialChatSettings:   p.initialChatSettings,
		TeamController:        teamCtrlIface,
		AutoDenyConfirmations: p.autoDenyConfirmations,
		ApprovalMode:          approvalMode,
		ModeOverride:          modeOverride,
		ReadOnly:              readOnlyPtr,
		Host:                  host,
		StoreRegistry:         s.storeReg,
		LSPPool:               pool,
		OnClose:               onClose,
		DeferWarmup:           true,
	})
	if err != nil {
		onClose()
		return nil, false, err
	}

	activeID := config.NormalizeProviderID(engSess.Runner.ActiveProviderID())
	provLabel := config.ProviderDisplayID(activeID)
	if provLabel == "" && engSess.Docs != nil {
		if ep, epErr := provider.ResolveEndpointConfig(engSess.Docs.Merged()); epErr == nil {
			provLabel = config.ProviderDisplayID(ep.ProviderID)
		}
	}
	if provLabel == "" {
		provLabel = "Setup required"
	}
	runtimeProv := engine.StartupRuntimeProviderID(engSess.Docs, activeID, engSess.BaseProviderID)

	// The record ID doubles as the handle ID unless a live session already
	// holds that handle but its recorder has rotated to another record
	// (/clear, /chat fork). Resuming the abandoned record is a distinct
	// conversation, so it gets a fresh handle instead of aliasing the
	// unrelated live one. Decided before construction because the session's
	// warmup goroutine and /sudo callback reference its ID.
	handleID := engSess.SessionID
	s.mu.Lock()
	if existing, ok := s.sessions[handleID]; ok && existing.recordID() != handleID {
		handleID = engine.NewSessionID()
	}
	s.mu.Unlock()

	wsForSudo := engSess.Workspace
	app := agent.NewApp(agent.AppConfig{
		Runner:                 engSess.Runner,
		Runtime:                engSess.Runtime,
		ProviderLabel:          provLabel,
		Model:                  engSess.Runner.Model(),
		Loader:                 engSess.Docs.Loader(),
		Settings:               engSess.Docs.Global,
		Documents:              engSess.Docs,
		SessionID:              engSess.SessionID,
		BaseProviderID:         engSess.BaseProviderID,
		RuntimeProviderID:      runtimeProv,
		RunAsUser:              runAsUser,
		DisableInteractiveSudo: true,
		SetRunAsUser: func(callCtx context.Context, user string) (string, error) {
			res, sErr := s.setRunAsForWorkspace(callCtx, wsForSudo, user, handleID)
			if sErr != nil {
				return "", sErr
			}
			return formatDaemonSudoConfirmation(res), nil
		},
	})

	slug, _ := storage.ProjectSlug(engSess.Workspace.Key())
	sessLogger := s.logger.With("session", engSess.SessionID, "project", slug)

	ms := newManagedSession(sessionParams{
		handleID:        handleID,
		eng:             engSess,
		app:             app,
		team:            s.team,
		gchat:           s.gchat,
		leasedRoot:      leasedRoot,
		hostState:       initialHostState,
		remoteConn:      remoteConn,
		remoteHostLabel: remoteHostLabel,
		runAsUser:       runAsUser,
		parentCtx:       context.Background(),
		logger:          sessLogger,
		ringMaxEvents:   s.opts.RingMaxEvents,
		ringMaxBytes:    s.opts.RingMaxBytes,
		subQueueCap:     s.opts.SubQueueCap,
		coalesceWindow:  s.opts.CoalesceWindow,
		confirmTimeout:  s.opts.ConfirmTimeout,
		orphanGrace:     s.opts.TemporaryOrphanGrace,
		beforeTurnHook:  s.opts.BeforeTurnHook,
		onSessionDead: func(deadID string) {
			s.team.OnSessionClosing(deadID)
			if s.gchat != nil {
				s.gchat.OnSessionClosed(deadID)
			}
			s.mu.Lock()
			delete(s.sessions, deadID)
			s.mu.Unlock()
		},
		onTurnEnd:      s.maybeDrainIdle,
		onDiskMutation: s.notifyChangesDiskMutation,
		allowNewTurn:   s.checkCanStartTurn,
		turnStartRLock: func() func() {
			s.pathMigrateMu.RLock()
			return s.pathMigrateMu.RUnlock
		},
	})
	if teamCtrl != nil {
		teamCtrl.bind(ms)
		if engSess.Runner.InteractionMode() == modes.ModeTeamLead {
			if initErr := s.team.EnsureLeadInitialized(ctx, ms); initErr != nil {
				if strings.EqualFold(strings.TrimSpace(p.mode), modes.ModeTeamLead.String()) || strings.EqualFold(strings.TrimSpace(p.mode), "lead") {
					_ = ms.Close("team_lead_init_failed")
					return nil, false, initErr
				}
				// Resumed session whose workspace is now locked by another Lead:
				// downgrade cleanly to ModeAsk rather than stranding it in LEAD.
				_, _ = ms.app.SetInteractionModeByLead(ctx, modes.ModeAsk)
			}
		}
	}

	s.mu.Lock()
	if s.closed.Load() || s.evicted {
		s.mu.Unlock()
		_ = ms.Close("daemon_shutdown")
		return nil, false, &jsonrpc.RPCError{Code: protocol.ErrCodeDaemonDraining, Message: "daemon is draining for shutdown"}
	}
	if existing, dup := s.sessions[ms.id]; dup {
		s.mu.Unlock()
		_ = ms.Close("duplicate_resume")
		return existing, false, nil
	}
	s.sessions[ms.id] = ms
	s.mu.Unlock()

	if ms.isTemporary() {
		ms.mu.Lock()
		ms.maybeArmOrphanTimerLocked()
		ms.mu.Unlock()
	}

	if teamCtrl != nil {
		if engSess.Runner.InteractionMode() == modes.ModeTeamLead {
			s.team.RestorePersistedMembers(ctx, ms)
		} else if !p.skipTeamLeadAutoResume && strings.TrimSpace(p.resume) != "" && !ms.isSideQuestion() && !s.team.IsLeased(ms.id) {
			s.maybeResumeOwningTeamLead(ctx, ms)
		}
	}

	return ms, true, nil
}

// maybeResumeOwningTeamLead locates an active persisted Team Lead that lists
// memberMS's record ID and resumes it so cold member-first restarts re-attach
// the team immediately.
func (s *Server) maybeResumeOwningTeamLead(ctx context.Context, memberMS *managedSession) {
	if s == nil || memberMS == nil || memberMS.eng == nil || s.closed.Load() || ctx.Err() != nil {
		return
	}
	recID := strings.TrimSpace(memberMS.recordID())
	if recID == "" {
		return
	}
	ownKey := memberMS.workspaceKey()
	allProjects, err := storage.ListProjects()
	if err != nil {
		return
	}
	keys := make([]string, 0, len(allProjects))
	for k := range allProjects {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		iOwn := keys[i] == ownKey
		jOwn := keys[j] == ownKey
		if iOwn != jOwn {
			return iOwn
		}
		return keys[i] < keys[j]
	})

	for _, projKey := range keys {
		ws, pErr := storage.ParseWorkspace(projKey)
		if pErr != nil || ws.IsRemote() {
			continue
		}
		chatsDir, cErr := session.ChatsDir(projKey)
		if cErr != nil {
			continue
		}
		infos, lErr := session.ListSessions(chatsDir, "")
		if lErr != nil {
			continue
		}
		for _, info := range infos {
			if !info.IsTeamLead || info.Archived || info.Temporary || info.ID == recID {
				continue
			}
			ownsMember := false
			for _, m := range info.TeamMembers {
				if strings.TrimSpace(m.SessionID) == recID {
					ownsMember = true
					break
				}
			}
			if !ownsMember {
				continue
			}
			if live := s.liveSessionForRecord(info.ID); live != nil {
				return
			}
			leadCtx, cancelLead := context.WithTimeout(ctx, teamMemberRestoreTimeout)
			_, _, oErr := s.openManagedSession(leadCtx, openManagedParams{
				root:                   ws.Root,
				hostID:                 ws.HostID,
				resume:                 info.ID,
				skipTeamLeadAutoResume: true,
			})
			cancelLead()
			if oErr != nil && s.logger != nil {
				s.logger.Warn("team: could not auto-resume owning Team Lead",
					slog.String("lead_id", info.ID),
					slog.String("member_id", recID),
					slog.String("error", oErr.Error()),
				)
			}
			return
		}
	}
}

func (s *Server) lookupSession(sessionID string) (*managedSession, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "sessionId is required"}
	}
	s.mu.Lock()
	ms, ok := s.sessions[sessionID]
	s.mu.Unlock()
	if !ok {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: fmt.Sprintf("unknown session %q", sessionID)}
	}
	return ms, nil
}

func (s *Server) maybeWakeRemoteSession(ms *managedSession) {
	if ms == nil || ms.eng == nil || s.remotePool == nil {
		return
	}
	hostID := strings.TrimSpace(ms.eng.Workspace.HostID)
	if hostID == "" || ms.hostState() != string(remote.StateDown) {
		return
	}
	s.remotePool.TryReconnectHost(hostID)
}

func (s *Server) handleSessionAttach(_ context.Context, conn *jsonrpc.Conn, raw json.RawMessage) (any, error) {
	var in protocol.SessionAttachParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if ps := s.lookupProxiedSession(in.SessionID); ps != nil {
		return ps.Attach(conn, in.AfterSeq), nil
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	res := ms.Attach(conn, in.AfterSeq)
	s.maybeWakeRemoteSession(ms)
	return res, nil
}

func (s *Server) handleSessionDetach(_ context.Context, conn *jsonrpc.Conn, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if ps := s.lookupProxiedSession(in.SessionID); ps != nil {
		ps.Detach(conn)
		return map[string]bool{"ok": true}, nil
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	ms.Detach(conn)
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSessionClose(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	sid := strings.TrimSpace(in.SessionID)
	s.mu.Lock()
	ms, ok := s.sessions[sid]
	if ok {
		delete(s.sessions, ms.id)
	}
	ps, okProxied := s.proxiedSessions[sid]
	if okProxied {
		delete(s.proxiedSessions, ps.id)
	}
	s.mu.Unlock()
	if okProxied {
		if s.gchat != nil {
			s.gchat.OnSessionClosed(ps.id)
		}
		_ = ps.closeLocal()
		if peer := ps.currentPeer(); peer != nil && peer.cli != nil {
			_ = peer.cli.SessionClose(ctx, sid)
		}
		return map[string]bool{"ok": true}, nil
	}
	if !ok {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: fmt.Sprintf("unknown session %q", in.SessionID)}
	}
	s.team.OnSessionClosing(ms.id)
	if s.gchat != nil {
		s.gchat.OnSessionClosed(ms.id)
	}
	_ = ms.Close("closed")
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSessionSnapshot(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionSnapshotParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if ps := s.lookupProxiedSession(in.SessionID); ps != nil {
		if _, err := s.ensureProxiedPeerConnected(ctx, ps); err != nil {
			return nil, err
		}
		return ps.Snapshot(ctx, in)
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	return ms.SnapshotWithParams(in), nil
}

// handleSessionHistory serves older transcript pages for local sessions.
// Brain-remote sessions never reach it: registerSessionAware forwards them
// to the owning peer.
func (s *Server) handleSessionHistory(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionHistoryParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	return ms.History(in), nil
}

func (s *Server) handleSessionPrompt(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := s.checkCanStartTurn(); err != nil {
		return nil, err
	}
	var in protocol.PromptParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanPromptAllowed(ms); err != nil {
		return nil, err
	}
	sanitizeExternalPromptMeta(ctx, &in.ClientID, &in.Origin)
	if prompt, decErr := decodePromptBlocksNoStage(in.Content); decErr == nil {
		if slash.IsBangInput(prompt.Text) {
			if principalFrom(ctx).isGoogleChat() {
				return nil, &jsonrpc.RPCError{
					Code:    protocol.ErrCodePermissionDenied,
					Message: "direct shell execution (!cmd) from Google Chat is blocked for security",
				}
			}
			if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
				return nil, err
			}
		} else if slash.IsSlashInput(prompt.Text) {
			parts := parseOpParts(nil, prompt.Text)
			if principalFrom(ctx).isGoogleChat() && len(parts) > 0 && isBlockedGoogleChatOp(parts[0]) {
				return nil, &jsonrpc.RPCError{
					Code:    protocol.ErrCodePermissionDenied,
					Message: fmt.Sprintf("/%s is blocked from Google Chat for security", strings.ToLower(parts[0])),
				}
			}
			if isProjectWriteSlashOp(parts) {
				if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
					return nil, err
				}
			}
		}
	}
	if s.team != nil && s.team.IsPaused(ms.id) && !ms.HasActiveTurn() {
		if prompt, decErr := decodePromptBlocksNoStage(in.Content); decErr == nil {
			if slash.IsSlashInput(prompt.Text) {
				parts := parseOpParts(nil, prompt.Text)
				if len(parts) >= 2 && strings.EqualFold(parts[0], "team") && strings.EqualFold(parts[1], "resume") {
					note := strings.TrimSpace(strings.Join(parts[2:], " "))
					turnID, err := s.team.ResumePaused(ctx, ms, nil, note, in.ClientID, in.Origin, false)
					if err != nil {
						return nil, err
					}
					return protocol.PromptResult{TurnID: turnID}, nil
				}
				if len(parts) >= 2 && strings.EqualFold(parts[0], "goal") && strings.EqualFold(parts[1], "resume") {
					note := strings.TrimSpace(strings.Join(parts[2:], " "))
					turnID, err := s.team.ResumePaused(ctx, ms, nil, note, in.ClientID, in.Origin, true)
					if err != nil {
						return nil, err
					}
					return protocol.PromptResult{TurnID: turnID}, nil
				}
				if len(parts) >= 1 && strings.EqualFold(parts[0], "clear") {
					s.team.ClearPausedState(ms)
				}
				// Non-turn slash commands (e.g. /diff, /stats, /team status) run below
				// without clearing Paused.
			} else if !slash.IsBangInput(prompt.Text) {
				// Route all user prompts (including ContentImage and ContentResource
				// attachments) through ResumePaused so response chaining, wroteInTurn,
				// and /goal reactivation are preserved while staging files normally.
				turnID, err := s.team.ResumePaused(ctx, ms, in.Content, "", in.ClientID, in.Origin, false)
				if err != nil {
					return nil, err
				}
				return protocol.PromptResult{TurnID: turnID}, nil
			}
		}
	}
	turnID, err := ms.StartPromptWithMeta(ctx, in.Content, in.ClientID, in.Origin)
	if err != nil {
		return nil, err
	}
	return protocol.PromptResult{TurnID: turnID}, nil
}

func sanitizeExternalPromptMeta(ctx context.Context, clientID, origin *string) {
	p := principalFrom(ctx)
	if clientID != nil && p.transport == transportTCP {
		*clientID = p.certName
	}
	if origin == nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(*origin)) {
	case session.OriginHarness, session.OriginTeamLead:
		*origin = ""
	case session.OriginGoogleChat:
		if !p.isGoogleChat() {
			*origin = ""
		}
	}
}

func (s *Server) handleSessionPause(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.PauseParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	state, err := s.team.RequestPause(ms, in.TurnID, in.Note)
	if err != nil {
		return nil, err
	}
	return protocol.PauseResult{State: state}, nil
}

func (s *Server) handleSessionResumePaused(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ResumePausedParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	sanitizeExternalPromptMeta(ctx, &in.ClientID, &in.Origin)
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	turnID, err := s.team.ResumePaused(ctx, ms, nil, in.Note, in.ClientID, in.Origin, false)
	if err != nil {
		return nil, err
	}
	return protocol.PromptResult{TurnID: turnID}, nil
}

func (s *Server) handleSessionCancel(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.CancelParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if s.team == nil || !s.team.IsLeased(ms.id) {
		ms.CancelTurn(in.TurnID)
		return map[string]bool{"ok": true}, nil
	}
	// Leased member: resolve the exact turn the human is stopping, refuse it
	// if the Team Lead owns it, and cancel strictly by ID so a queued Team
	// turn that dispatches after this check is never cancelled by accident.
	target := in.TurnID
	if target == "" {
		target = ms.ActiveTurnID()
	}
	if s.team.OwnsTeamTurn(ms.id, target) {
		title := s.team.LeasedByTitle(ms.id)
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("this turn was started by Team Lead %q — pause/stop Team Lead or click Detach from Team", title),
		}
	}
	ms.CancelTurnStrict(target)
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleInteractionRespond(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.InteractionRespondParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if p := principalFrom(ctx); p.transport == transportTCP {
		// Ignore client-supplied clientId over TCP so audit trails always
		// record the authenticated certificate name.
		in.ClientID = p.certName
	}
	if strings.TrimSpace(in.InteractionID) == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "interactionId is required"}
	}
	if strings.TrimSpace(in.SessionID) != "" {
		ms, err := s.lookupSession(in.SessionID)
		if err != nil {
			return nil, err
		}
		if err := ms.RespondInteraction(in); err != nil {
			return nil, err
		}
		return protocol.InteractionRespondResult{OK: true}, nil
	}

	s.mu.Lock()
	list := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		list = append(list, ms)
	}
	s.mu.Unlock()

	for _, ms := range list {
		err := ms.RespondInteraction(in)
		if err == nil {
			return protocol.InteractionRespondResult{OK: true}, nil
		}
	}
	return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeAlreadyResolved, Message: "interaction already resolved or unknown"}
}

func (s *Server) handleOpsList(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
	}
	// Operations depend on per-session state (mode, MCP servers, skills), so an
	// empty list for a missing sessionId would be indistinguishable from "no
	// operations"; lookupSession rejects it explicitly.
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	var ops []protocol.OperationDescriptor
	for _, op := range ms.app.SlashOperations() {
		ops = append(ops, protocol.OperationDescriptor{
			Op:          strings.Join(op.Path, " "),
			Path:        op.Path,
			Description: op.Description,
			Args:        op.Args,
			Interactive: op.Interactive,
			MidTurn:     op.MidTurn,
			Hidden:      op.Hidden,
		})
	}
	return protocol.OpsListResult{Operations: ops}, nil
}

func (s *Server) handleOpsInvoke(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.OpsInvokeParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	path := in.Path
	if len(path) == 0 && strings.TrimSpace(in.Op) != "" {
		trimmed := strings.TrimPrefix(strings.TrimSpace(in.Op), "/")
		path = strings.Fields(trimmed)
	}
	if len(path) == 0 {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "op or path is required"}
	}
	if principalFrom(ctx).isGoogleChat() && isBlockedGoogleChatOp(path[0]) {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("/%s is blocked from Google Chat for security", strings.ToLower(path[0])),
		}
	}
	if strings.EqualFold(path[0], "google-chat") || strings.EqualFold(path[0], "gchat") {
		sid := strings.TrimSpace(in.SessionID)
		ms, msErr := s.lookupSession(sid)
		ps := s.lookupProxiedSession(sid)
		if msErr != nil && ps == nil {
			return nil, msErr
		}
		subArgs := strings.TrimSpace(strings.Join(path[1:], " "))
		if trimmedArgs := strings.TrimSpace(in.Args); trimmedArgs != "" {
			if subArgs != "" {
				subArgs += " " + trimmedArgs
			} else {
				subArgs = trimmedArgs
			}
		}
		res, opErr := s.handleGoogleChatSlashOp(ctx, sid, subArgs)
		if opErr != nil {
			return nil, opErr
		}
		if res.Messages != "" && !principalFrom(ctx).isGoogleChat() {
			if ms != nil {
				ms.emit(protocol.Event{Type: protocol.EventInfo, Text: res.Messages + "\n"})
			} else if ps != nil {
				ps.emitLocal(protocol.Event{Type: protocol.EventInfo, Text: res.Messages + "\n"})
			}
		}
		return res, nil
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	res, err := ms.InvokeOperation(ctx, path, in.Args)
	if err != nil {
		return nil, err
	}
	if res.Handled && isMCPReloadOpPath(path) {
		s.scheduleMCPReloadForOtherSessions(ms.id, config.ScopeGlobal, "")
	}
	return res, nil
}

func (s *Server) handleComplete(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.CompleteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	var comps ui.Completions
	if in.Cursor > 0 && (isAtMentionAtCursor(in.Input, in.Cursor) || !strings.HasPrefix(strings.TrimSpace(in.Input), "/")) {
		comps = ms.app.CompleteMention(in.Input, in.Cursor)
	} else {
		comps = ms.app.Complete(in.Input)
	}
	items := make([]protocol.CompleteItem, 0, len(comps.Items))
	for _, it := range comps.Items {
		items = append(items, protocol.CompleteItem{
			Label:       it.Label,
			Description: it.Description,
			Insert:      it.Insert,
			AppendSpace: it.AppendSpace,
		})
	}
	return protocol.CompleteResult{Items: items, ReplaceFrom: comps.ReplaceFrom}, nil
}

// isAtMentionAtCursor reports whether the whitespace-delimited token ending at
// byte offset cursor starts with a single '@', matching atmention.Index.Complete
// so "@file" and "@skill:" completion work even on lines starting with "/".
func isAtMentionAtCursor(input string, cursor int) bool {
	if cursor <= 0 {
		return false
	}
	if cursor > len(input) {
		cursor = len(input)
	}
	start := cursor
	for start > 0 {
		c := input[start-1]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			break
		}
		start--
	}
	if start >= cursor || input[start] != '@' {
		return false
	}
	if start+1 < cursor && input[start+1] == '@' {
		return false
	}
	return true
}

func parseSettingScope(raw string) (config.SettingScope, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "global":
		return config.ScopeGlobal, nil
	case "project":
		return config.ScopeProject, nil
	default:
		return config.ScopeGlobal, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown scope %q (want global or project)", raw)}
	}
}

func (s *Server) openSettingsDocs(ctx context.Context, scope config.SettingScope, rawHostID, rawRoot string) (*config.Documents, storage.Workspace, func(), error) {
	rawHostID = strings.TrimSpace(rawHostID)
	rawRoot = strings.TrimSpace(rawRoot)
	if rawRoot == "" && rawHostID == "" {
		if scope == config.ScopeProject {
			return nil, storage.Workspace{}, nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: "project scope requires an absolute root"}
		}
		docs, rel, err := s.storeReg.OpenDocuments("")
		return docs, storage.Workspace{}, rel, err
	}

	ws, err := s.resolveWorkspaceArg(rawHostID, rawRoot, "root")
	if err != nil {
		if scope == config.ScopeGlobal {
			docs, rel, gErr := s.storeReg.OpenDocuments("")
			return docs, storage.Workspace{}, rel, gErr
		}
		return nil, storage.Workspace{}, nil, err
	}

	if !ws.IsRemote() && storage.IsGeneralWorkspace(ws.Root) {
		if scope == config.ScopeProject {
			return nil, storage.Workspace{}, nil, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeWorkspaceReq,
				Message: config.ErrNoProjectScope.Error(),
			}
		}
		docs, rel, gErr := s.storeReg.OpenDocuments("")
		return docs, storage.Workspace{}, rel, gErr
	}

	var rel func()
	var docs *config.Documents
	if ws.IsRemote() {
		prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return nil, storage.Workspace{}, nil, pErr
		}
		ws.HostID = resolvedID
		wsKey := ws.Key()
		policy := s.hostPolicyFor(wsKey)
		lease, lErr := s.remotePool.Acquire(ctx, remote.AcquireRequest{
			HostID:    ws.HostID,
			Root:      ws.Root,
			RunAsUser: s.resolveRunAsUser(wsKey),
			Profile:   prof,
			Policy:    policy,
		})
		if lErr != nil {
			return nil, storage.Workspace{}, nil, lErr
		}
		if resolved, eErr := lease.EvalSymlinks(ws.Root); eErr == nil && strings.TrimSpace(resolved) != "" {
			ws.Root = resolved
		}
		var docsRel func()
		docs, docsRel, err = s.storeReg.OpenDocumentsWithHost(ws.Key(), ws.Root, ws.HostID, lease)
		if err != nil {
			lease.Release()
			return nil, storage.Workspace{}, nil, err
		}
		rel = func() {
			docsRel()
			lease.Release()
		}
	} else if runAsUser := s.resolveRunAsUser(ws.Key()); runAsUser != "" {
		wsKey := ws.Key()
		lease, lErr := s.sudoPool.Acquire(ctx, ws.Root, runAsUser, s.hostPolicyFor(wsKey))
		if lErr != nil {
			return nil, storage.Workspace{}, nil, lErr
		}
		if resolved, eErr := lease.EvalSymlinks(ws.Root); eErr == nil && strings.TrimSpace(resolved) != "" {
			ws.Root = resolved
		}
		var docsRel func()
		docs, docsRel, err = s.storeReg.OpenDocumentsWithHost(ws.Key(), ws.Root, "", lease)
		if err != nil {
			lease.Release()
			return nil, storage.Workspace{}, nil, err
		}
		rel = func() {
			docsRel()
			lease.Release()
		}
	} else {
		docs, rel, err = s.storeReg.OpenDocuments(ws.Root)
		if err != nil {
			return nil, storage.Workspace{}, nil, err
		}
	}

	if scope == config.ScopeProject && !docs.ProjectAvailable() {
		rel()
		return nil, storage.Workspace{}, nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: config.ErrNoProjectScope.Error()}
	}
	return docs, ws, rel, nil
}

func (s *Server) handleSettingsSchema(_ context.Context, _ json.RawMessage) (any, error) {
	docs, rel, err := s.storeReg.OpenDocuments("")
	if err != nil {
		return nil, err
	}
	defer rel()

	schema := config.SettingsSchema(docs)
	rows := make([]protocol.SettingSchemaRow, 0, len(schema))
	for _, d := range schema {
		rows = append(rows, protocol.SettingSchemaRow{
			Key:          d.Key,
			Label:        d.Label,
			Description:  d.Description,
			DefaultValue: d.DefaultValue,
			Kind:         d.Kind.String(),
			Choices:      d.Choices,
			ReadOnly:     d.ReadOnly,
			Surface:      string(d.Surface),
		})
	}
	return protocol.SettingsSchemaResult{Rows: rows}, nil
}

func (s *Server) handleSettingsGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SettingsGetParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
	}
	if res, handled, fwdErr := s.maybeForwardBrainRemoteSettings(ctx, protocol.MethodSettingsGet, in.Scope, in.HostID, in.Root, raw); handled {
		return res, fwdErr
	}
	scope, err := parseSettingScope(in.Scope)
	if err != nil {
		return nil, err
	}
	docs, ws, rel, err := s.openSettingsDocs(ctx, scope, in.HostID, in.Root)
	if err != nil {
		return nil, err
	}
	defer rel()

	entries := agent.ListScopedSettings(ctx, docs, scope)
	rows := make([]protocol.SettingValueRow, 0, len(entries))
	for _, e := range entries {
		val := e.Value
		if e.Kind == config.KindSecret {
			val = ""
		}
		rows = append(rows, protocol.SettingValueRow{
			Key:          e.Key,
			Label:        e.Label,
			Description:  e.Description,
			Kind:         e.Kind.String(),
			Value:        val,
			DefaultValue: e.DefaultValue,
			MergedValue:  e.MergedValue,
			Inherited:    e.Inherited,
			DefinedHere:  e.DefinedHere,
			Choices:      e.Choices,
			ReadOnly:     e.ReadOnly,
			GlobalOnly:   e.GlobalOnly,
			Surface:      string(e.Surface),
			StatusText:   e.StatusText,
		})
	}

	ver := docs.GlobalVersion()
	if scope == config.ScopeProject {
		ver = docs.ProjectVersion()
	}
	globalDir, _ := config.ResolveSagittariusDir()
	return protocol.SettingsGetResult{
		Scope:            scope.String(),
		Root:             docs.WorkDir(),
		HostID:           ws.HostID,
		Version:          ver,
		ProjectAvailable: docs.ProjectAvailable(),
		GlobalDirDisplay: config.FormatGlobalDirDisplay(globalDir),
		ProjectDirName:   docs.ProjectDirName(),
		Rows:             rows,
	}, nil
}

func (s *Server) handleSettingsSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SettingsSetParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if principalFrom(ctx).isGoogleChat() && strings.Contains(strings.ToLower(in.Key), "yolo") && !strings.EqualFold(strings.TrimSpace(in.Value), "false") {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: "enabling YOLO mode from Google Chat is blocked for security; enable YOLO in Desktop or a local terminal",
		}
	}
	if res, handled, fwdErr := s.maybeForwardBrainRemoteSettings(ctx, protocol.MethodSettingsSet, in.Scope, in.HostID, in.Root, raw); handled {
		return res, fwdErr
	}
	scope, err := parseSettingScope(in.Scope)
	if err != nil {
		return nil, err
	}
	isPathSetting := in.Key == config.GlobalDirSettingKey || in.Key == config.ProjectDirSettingKey
	pathMigrateLocked := false
	if isPathSetting {
		s.pathMigrateMu.Lock()
		pathMigrateLocked = true
		defer func() {
			if pathMigrateLocked {
				s.pathMigrateMu.Unlock()
			}
		}()
		if s.anyActiveTurn() {
			return nil, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeTurnInProgress,
				Message: "cannot change directory paths while a turn is active",
			}
		}
	}
	docs, ws, rel, err := s.openSettingsDocs(ctx, scope, in.HostID, in.Root)
	if err != nil {
		return nil, err
	}
	defer rel()

	res, err := agent.ApplyScopedSettingWithResult(ctx, docs, scope, in.IfVersion, in.Key, in.Value)
	if err != nil {
		if errors.Is(err, config.ErrSettingsConflict) {
			return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeSettingsConflict, Message: err.Error()}
		}
		if scope == config.ScopeProject {
			return nil, enrichPermissionError(err, ws, ws.Root)
		}
		return nil, err
	}
	for _, p := range res.ReboundProjects {
		if rErr := s.rebindProjectStore(ctx, p.WorkspaceKey, p.WorkDir, p.ProjectDir); rErr != nil {
			s.logger.Warn("rebind project store after global projectDir change failed",
				"workspace", p.WorkspaceKey, "projectDir", p.ProjectDir, "error", rErr)
		}
	}
	targetVer := res.Version
	if isPathSetting {
		// Force synchronous rebuild so live sessions reflect rebound ProjectStores
		// and migrated project folders before the RPC returns. Mark rebuildPending
		// before releasing pathMigrateMu so any turn blocked on RLock refreshes
		// before executing, while avoiding holding pathMigrateMu across ms.opMu.
		targetVer = 0
		s.markMatchingSessionsRebuildPending(scope, ws.Key())
		pathMigrateLocked = false
		s.pathMigrateMu.Unlock()
	}
	s.rebuildMatchingSessions(ctx, rebuildTarget{scope: scope, version: targetVer}, ws.Key())
	return protocol.SettingsWriteResult{
		Version:         res.Version,
		Notice:          res.Notice,
		RestartRequired: res.RestartRequired,
	}, nil
}

func (s *Server) handleSettingsClear(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SettingsClearParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if res, handled, fwdErr := s.maybeForwardBrainRemoteSettings(ctx, protocol.MethodSettingsClear, in.Scope, in.HostID, in.Root, raw); handled {
		return res, fwdErr
	}
	scope, err := parseSettingScope(in.Scope)
	if err != nil {
		return nil, err
	}
	isPathSetting := in.Key == config.GlobalDirSettingKey || in.Key == config.ProjectDirSettingKey
	pathMigrateLocked := false
	if isPathSetting {
		s.pathMigrateMu.Lock()
		pathMigrateLocked = true
		defer func() {
			if pathMigrateLocked {
				s.pathMigrateMu.Unlock()
			}
		}()
		if s.anyActiveTurn() {
			return nil, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeTurnInProgress,
				Message: "cannot change directory paths while a turn is active",
			}
		}
	}
	docs, ws, rel, err := s.openSettingsDocs(ctx, scope, in.HostID, in.Root)
	if err != nil {
		return nil, err
	}
	defer rel()

	res, err := agent.ClearScopedSettingWithResult(ctx, docs, scope, in.IfVersion, in.Key)
	if err != nil {
		if errors.Is(err, config.ErrSettingsConflict) {
			return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeSettingsConflict, Message: err.Error()}
		}
		if scope == config.ScopeProject {
			return nil, enrichPermissionError(err, ws, ws.Root)
		}
		return nil, err
	}
	for _, p := range res.ReboundProjects {
		if rErr := s.rebindProjectStore(ctx, p.WorkspaceKey, p.WorkDir, p.ProjectDir); rErr != nil {
			s.logger.Warn("rebind project store after global projectDir clear failed",
				"workspace", p.WorkspaceKey, "projectDir", p.ProjectDir, "error", rErr)
		}
	}
	targetVer := res.Version
	if isPathSetting {
		targetVer = 0
		s.markMatchingSessionsRebuildPending(scope, ws.Key())
		pathMigrateLocked = false
		s.pathMigrateMu.Unlock()
	}
	s.rebuildMatchingSessions(ctx, rebuildTarget{scope: scope, version: targetVer}, ws.Key())
	return protocol.SettingsWriteResult{
		Version:         res.Version,
		Notice:          res.Notice,
		RestartRequired: res.RestartRequired,
	}, nil
}

// rebindProjectStore reloads a cached ProjectStore after a projectDir change,
// acquiring a local sudo lease when the workspace runs under sudo -u so reading
// the migrated settings file does not hit EACCES.
func (s *Server) rebindProjectStore(ctx context.Context, wsKey, workDir, projectDir string) error {
	var pfs config.ProjectFS
	var release func()
	if !storage.IsRemoteWorkspaceKey(wsKey) && workDir != "" && s.sudoPool != nil {
		if runAs := s.resolveRunAsUser(wsKey); runAs != "" {
			lease, err := s.sudoPool.Acquire(ctx, workDir, runAs, s.hostPolicyFor(wsKey))
			if err != nil {
				return err
			}
			pfs = lease
			release = lease.Release
		}
	}
	if release != nil {
		defer release()
	}
	return s.storeReg.RebindProjectDir(wsKey, workDir, projectDir, pfs)
}

func (s *Server) markMatchingSessionsRebuildPending(scope config.SettingScope, wsKey string) {
	s.mu.Lock()
	list := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		if ms == nil {
			continue
		}
		if scope == config.ScopeGlobal || ms.workspaceKey() == wsKey || (ms.eng != nil && ms.eng.Root == wsKey) {
			list = append(list, ms)
		}
	}
	s.mu.Unlock()

	for _, ms := range list {
		ms.mu.Lock()
		if !ms.closed {
			ms.rebuildPending = true
		}
		ms.mu.Unlock()
	}
}

// anyActiveTurn reports whether any managed session currently has a turn in
// flight. Path-override migrations refuse to run while any turn is active to
// avoid torn JSONL or snapshot writes.
func (s *Server) anyActiveTurn() bool {
	s.mu.Lock()
	sessions := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		if ms != nil {
			sessions = append(sessions, ms)
		}
	}
	s.mu.Unlock()
	for _, ms := range sessions {
		ms.mu.Lock()
		busy := ms.activeTurnID != ""
		ms.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}

// globalSettings returns the current global settings snapshot, or nil when the
// store registry is unavailable.
func (s *Server) globalSettings() *config.Settings {
	if s == nil || s.storeReg == nil || s.storeReg.Global() == nil {
		return nil
	}
	gSnap, _ := s.storeReg.Global().Snapshot()
	return gSnap
}

// resolveRunAsUser returns the configured per-workspace sudo -u user for wsKey
// from global settings, or "" when elevation is disabled.
func (s *Server) resolveRunAsUser(wsKey string) string {
	return config.ResolveRunAsUser(s.globalSettings(), wsKey)
}

// resolveProjectDirName returns the effective project directory name for wsKey
// from the current global settings snapshot.
func (s *Server) resolveProjectDirName(wsKey string) string {
	return config.ResolveProjectDirName(s.globalSettings(), wsKey)
}

// enrichPermissionError decorates permission-denied filesystem and project
// errors with structured protocol.PermissionErrorData (including SuggestedUser
// on local Unix hosts) so clients can offer one-click `sudo -u <user>` recovery.
func enrichPermissionError(err error, ws storage.Workspace, targetPath string) error {
	if err == nil {
		return nil
	}
	lookupLocalSuggested := func(pathHint string) string {
		if ws.IsRemote() {
			return ""
		}
		statTarget := strings.TrimSpace(pathHint)
		if statTarget == "" {
			statTarget = ws.Root
		} else if !filepath.IsAbs(statTarget) && ws.Root != "" {
			statTarget = filepath.Join(ws.Root, filepath.FromSlash(statTarget))
		}
		if user := toolhost.LookupOwnerUsername(statTarget); user != "" {
			return user
		}
		if ws.Root != "" && statTarget != ws.Root {
			return toolhost.LookupOwnerUsername(ws.Root)
		}
		return ""
	}

	if rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err); ok {
		if rpcErr.Code != protocol.ErrCodePermissionDenied {
			return err
		}
		var data protocol.PermissionErrorData
		switch d := rpcErr.Data.(type) {
		case protocol.PermissionErrorData:
			data = d
		case *protocol.PermissionErrorData:
			if d != nil {
				data = *d
			}
		case map[string]any:
			if kind, _ := d["kind"].(string); kind != "permission" {
				return err
			}
			data.Kind = "permission"
			data.Path, _ = d["path"].(string)
			data.SuggestedUser, _ = d["suggestedUser"].(string)
			data.Root, _ = d["root"].(string)
			data.HostID, _ = d["hostId"].(string)
		case json.RawMessage:
			if uErr := json.Unmarshal(d, &data); uErr != nil {
				return err
			}
		default:
			return err
		}
		if data.Kind != "permission" {
			return err
		}
		if data.Path == "" {
			data.Path = targetPath
		}
		data.Root = ws.Root
		data.HostID = ws.HostID
		if data.SuggestedUser == "" {
			data.SuggestedUser = lookupLocalSuggested(data.Path)
		}
		return &jsonrpc.RPCError{
			Code:    rpcErr.Code,
			Message: rpcErr.Message,
			Data:    data,
		}
	}

	if errors.Is(err, fs.ErrPermission) || (ws.IsRemote() && isRemotePermissionDenied(err)) {
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: err.Error(),
			Data: protocol.PermissionErrorData{
				Kind:          "permission",
				Path:          targetPath,
				SuggestedUser: lookupLocalSuggested(targetPath),
				Root:          ws.Root,
				HostID:        ws.HostID,
			},
		}
	}
	return err
}

func isRemotePermissionDenied(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "permission denied")
}

// hostPolicyFor builds the remote ToolHost confinement policy for wsKey from
// the latest global settings snapshot.
func (s *Server) hostPolicyFor(wsKey string) protocol.HostPolicy {
	var gSnap *config.Settings
	if s != nil && s.storeReg != nil && s.storeReg.Global() != nil {
		gSnap, _ = s.storeReg.Global().Snapshot()
	}
	return protocol.HostPolicy{
		BoundaryEnforced: config.ProjectBoundaryEnforced(gSnap, nil),
		ProjectDirName:   config.ResolveProjectDirName(gSnap, wsKey),
	}
}

// rebuildMatchingSessions rebuilds affected sessions before the settings RPC
// replies, so a client that writes a setting and immediately prompts uses the
// new configuration. The asynchronous store-change rebuild then sees the
// version already applied and skips.
func (s *Server) rebuildMatchingSessions(ctx context.Context, target rebuildTarget, wsKey string) {
	s.mu.Lock()
	list := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		if target.scope == config.ScopeGlobal || ms.workspaceKey() == wsKey || ms.eng.Root == wsKey {
			list = append(list, ms)
		}
	}
	s.mu.Unlock()

	for _, ms := range list {
		ms.rebuildForSettings(ctx, target)
	}
}
