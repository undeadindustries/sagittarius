package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// DialOptions configures DialOrStartDaemon.
type DialOptions struct {
	SocketPath    string
	BinaryPath    string
	ClientName    string
	ClientVersion string
	AutoSpawn     bool
	// PreserveLiveSession skips idle version-mismatch daemon rotation when the
	// caller is attaching to a specific in-memory session ID (for example a
	// `sagittarius --gui` handoff before its first turn is persisted).
	PreserveLiveSession bool
	Timeout             time.Duration
}

// DaemonUpdateStatus describes how NotifyDaemonUpdated handled a running
// local daemon after an on-disk binary upgrade.
type DaemonUpdateStatus string

const (
	// DaemonAutoSpawnedEnv is set to "1" when a client auto-spawns a detached
	// background daemon so the daemon enables its default idle timeout while
	// leaving explicit `sagittarius daemon run` and installed services persistent.
	DaemonAutoSpawnedEnv = "SAGITTARIUS_DAEMON_AUTOSPAWNED"

	// DaemonUpdateNotRunning indicates no local daemon was listening.
	DaemonUpdateNotRunning DaemonUpdateStatus = "not_running"
	// DaemonUpdateRestarted indicates an idle daemon was stopped and replaced.
	DaemonUpdateRestarted DaemonUpdateStatus = "restarted"
	// DaemonUpdateScheduled indicates active turns were in flight and the
	// daemon will shut down automatically once they finish.
	DaemonUpdateScheduled DaemonUpdateStatus = "scheduled"
)

// Client speaks Protocol v2 over a bidirectional JSON-RPC 2.0 stream,
// supporting multiplexed session subscriptions on a single connection.
type Client struct {
	conn      *jsonrpc.Conn
	localUnix bool

	subSeq  atomic.Uint64
	subsMu  sync.RWMutex
	allSubs map[uint64]func(protocol.Event)
	bySess  map[string]map[uint64]func(protocol.Event)

	done     chan struct{}
	doneOnce sync.Once
}

// New constructs a Client over rw. Call Serve(ctx) in a goroutine before
// issuing requests.
func New(rw io.ReadWriteCloser) *Client {
	c := &Client{
		conn:    jsonrpc.New(rw, jsonrpc.WithMaxFrameBytes(protocol.MaxFrameBytes)),
		allSubs: make(map[uint64]func(protocol.Event)),
		bySess:  make(map[string]map[uint64]func(protocol.Event)),
		done:    make(chan struct{}),
	}
	c.conn.Handle(protocol.NotifyEvent, c.handleEvent)
	return c
}

// Dial connects to an existing daemon Unix socket without auto-spawning.
func Dial(ctx context.Context, socketPath string) (*Client, error) {
	if strings.TrimSpace(socketPath) == "" {
		var err error
		socketPath, err = DefaultSocketPath()
		if err != nil {
			return nil, err
		}
	}
	var d net.Dialer
	rawConn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	c := New(rawConn)
	c.localUnix = true
	go func() { _ = c.Serve(context.Background()) }()
	return c, nil
}

// IsLocalUnix reports whether this client is connected to a local per-user
// daemon Unix domain socket (as opposed to a remote TLS/TCP or SSH stream).
func (c *Client) IsLocalUnix() bool {
	return c != nil && c.localUnix
}

// SetLocalUnix marks whether this client targets a local Unix daemon. Used by
// tests constructing in-memory pipe clients.
func (c *Client) SetLocalUnix(local bool) {
	if c != nil {
		c.localUnix = local
	}
}

// DialStream wraps an arbitrary bidirectional stream (for example `ssh host
// sagittarius daemon bridge` stdio), starts the background read loop, and
// performs the Protocol v2 initialize handshake.
func DialStream(ctx context.Context, rw io.ReadWriteCloser, peer protocol.PeerInfo) (*Client, *protocol.InitializeResult, error) {
	if rw == nil {
		return nil, nil, errors.New("client: stream is nil")
	}
	if peer.Name == "" {
		peer.Name = "sagittarius-client"
	}
	if peer.Version == "" {
		peer.Version = "dev"
	}
	c := New(rw)
	go func() { _ = c.Serve(context.Background()) }()
	initRes, err := c.Initialize(ctx, peer)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	return c, initRes, nil
}

// DialRawDaemonConn connects to the user's Unix daemon socket (auto-spawning
// `sagittarius daemon` if not yet running) and returns the raw un-handshaked
// net.Conn so `sagittarius daemon bridge` can pipe stdio end-to-end.
func DialRawDaemonConn(ctx context.Context, socketPath, binaryPath string) (net.Conn, error) {
	sockPath := strings.TrimSpace(socketPath)
	if sockPath == "" {
		var err error
		sockPath, err = DefaultSocketPath()
		if err != nil {
			return nil, err
		}
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err == nil {
		return conn, nil
	}
	if spawnErr := spawnDaemonBackground(ctx, binaryPath, sockPath); spawnErr != nil {
		return nil, fmt.Errorf("spawn daemon: %w (initial dial: %w)", spawnErr, err)
	}
	backoff := 20 * time.Millisecond
	for {
		conn, err = d.DialContext(ctx, "unix", sockPath)
		if err == nil {
			return conn, nil
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("wait for daemon socket %s: %w", sockPath, err)
		case <-timer.C:
		}
		if backoff < 200*time.Millisecond {
			backoff *= 2
		}
	}
}

// DialOrStartDaemon connects to the user's daemon socket (auto-spawning
// `sagittarius daemon` when AutoSpawn is true and no daemon is listening) and
// completes the Protocol v2 initialize handshake.
func DialOrStartDaemon(ctx context.Context, opts DialOptions) (*Client, *protocol.InitializeResult, error) {
	sockPath := strings.TrimSpace(opts.SocketPath)
	if sockPath == "" {
		var err error
		sockPath, err = DefaultSocketPath()
		if err != nil {
			return nil, nil, err
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	clientName := opts.ClientName
	if clientName == "" {
		clientName = "sagittarius-cli"
	}
	clientVersion := strings.TrimSpace(opts.ClientVersion)
	if clientVersion == "" {
		clientVersion = "dev"
	}

	c, err := Dial(dialCtx, sockPath)
	spawnedFresh := false
	if err != nil {
		if !opts.AutoSpawn {
			return nil, nil, err
		}
		if spawnErr := spawnDaemonBackground(dialCtx, opts.BinaryPath, sockPath); spawnErr != nil {
			return nil, nil, fmt.Errorf("spawn daemon: %w (initial dial: %w)", spawnErr, err)
		}
		c, err = waitForDaemon(dialCtx, sockPath)
		if err != nil {
			return nil, nil, err
		}
		spawnedFresh = true
	}

	peer := protocol.PeerInfo{
		Name:    clientName,
		Version: clientVersion,
	}
	initRes, err := c.Initialize(dialCtx, peer)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}

	if !spawnedFresh && opts.AutoSpawn && !opts.PreserveLiveSession {
		if rotated, rotRes, rotErr := maybeRotateDaemon(dialCtx, c, initRes, opts, sockPath, peer); rotErr == nil && rotated != nil {
			return rotated, rotRes, nil
		}
	}
	return c, initRes, nil
}

// maybeRotateDaemon replaces an idle outdated daemon at most once per
// DialOrStartDaemon call, or schedules a graceful when-idle shutdown when
// active turns are running. If no better replacement binary is available, the
// existing connection is kept intact rather than stranding the caller.
func maybeRotateDaemon(
	ctx context.Context,
	cur *Client,
	initRes *protocol.InitializeResult,
	opts DialOptions,
	sockPath string,
	peer protocol.PeerInfo,
) (*Client, *protocol.InitializeResult, error) {
	skewed := initRes.Daemon.RestartPending
	verMismatch := !VersionsCompatible(peer.Version, initRes.Daemon.Version)
	if !skewed && !verMismatch {
		return nil, nil, nil
	}
	if initRes.Daemon.ActiveTurns > 0 {
		_, _ = cur.DaemonShutdown(ctx, true)
		return nil, nil, nil
	}

	bin, err := resolveSpawnBinary(ctx, opts.BinaryPath)
	if err != nil {
		return nil, nil, err
	}
	if !skewed {
		candVer, pErr := ProbeCLIVersion(ctx, bin)
		if pErr != nil || candVer == "" || candVer == "dev" || candVer == NormalizeBuildVersion(initRes.Daemon.Version) {
			return nil, nil, nil
		}
	}

	sdRes, err := cur.DaemonShutdown(ctx, false)
	if err != nil || !sdRes.ShuttingDown {
		return nil, nil, err
	}
	waitClientAndSocketClosed(ctx, cur, sockPath)

	if err := startDaemonProcess(bin, sockPath); err != nil {
		return nil, nil, err
	}
	next, err := waitForDaemon(ctx, sockPath)
	if err != nil {
		return nil, nil, err
	}
	nextInit, err := next.Initialize(ctx, peer)
	if err != nil {
		_ = next.Close()
		return nil, nil, err
	}
	return next, nextInit, nil
}

// NotifyDaemonUpdated informs a running local daemon that the CLI binary on
// disk has been updated. Idle daemons are shut down and (when newBinaryPath is
// non-empty and the caller is not the daemon process itself) immediately
// respawned so background caches warm right away; busy daemons are scheduled
// to exit cleanly as soon as active turns complete.
func NotifyDaemonUpdated(ctx context.Context, socketPath, newBinaryPath string) DaemonUpdateStatus {
	sockPath := strings.TrimSpace(socketPath)
	if sockPath == "" {
		var err error
		sockPath, err = DefaultSocketPath()
		if err != nil {
			return DaemonUpdateNotRunning
		}
	}
	c, err := Dial(ctx, sockPath)
	if err != nil {
		return DaemonUpdateNotRunning
	}

	if info, iErr := c.DaemonInfo(ctx); iErr == nil && info.PID == os.Getpid() {
		// Called from /update install inside the daemon itself: schedule the
		// shutdown asynchronously so the in-flight slash RPC can reply first.
		_ = c.Close()
		go func(sp string) {
			time.Sleep(100 * time.Millisecond)
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if selfCli, dErr := Dial(bgCtx, sp); dErr == nil {
				_, _ = selfCli.DaemonShutdown(bgCtx, true)
				_ = selfCli.Close()
			}
		}(sockPath)
		return DaemonUpdateScheduled
	}

	res, err := c.DaemonShutdown(ctx, true)
	if err != nil {
		_ = c.Close()
		return DaemonUpdateNotRunning
	}
	if !res.ShuttingDown {
		_ = c.Close()
		return DaemonUpdateScheduled
	}
	waitClientAndSocketClosed(ctx, c, sockPath)

	if bin := strings.TrimSpace(newBinaryPath); bin != "" {
		if spawnErr := spawnDaemonBackground(ctx, bin, sockPath); spawnErr == nil {
			if fresh, wErr := waitForDaemon(ctx, sockPath); wErr == nil {
				_ = fresh.Close()
			}
		}
	}
	return DaemonUpdateRestarted
}

func resolveSpawnBinary(ctx context.Context, binaryPath string) (string, error) {
	if explicit := strings.TrimSpace(binaryPath); explicit != "" {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			exe = ""
		}
		return resolveCLIBinary(ctx, exe, explicit, ProbeDaemonCLI)
	}
	return ResolveCLIBinary(ctx)
}

// spawnDaemonBackground starts `<cli> daemon --socket socketPath` detached
// from this process. An explicit binaryPath is vetted exactly like the
// SAGITTARIUS_BIN override so no caller can re-exec itself or a legacy CLI.
func spawnDaemonBackground(ctx context.Context, binaryPath, socketPath string) error {
	bin, err := resolveSpawnBinary(ctx, binaryPath)
	if err != nil {
		return err
	}
	return startDaemonProcess(bin, socketPath)
}

func startDaemonProcess(bin, socketPath string) error {
	args := []string{"daemon", "--socket", socketPath}
	cmd := exec.Command(bin, args...)
	cmd.Stdin = nil
	if os.Getenv(DaemonAutoSpawnedEnv) == "" {
		cmd.Env = append(os.Environ(), DaemonAutoSpawnedEnv+"=1")
	}
	if home, err := ensureGlobalHome(); err == nil {
		// Run from the Sagittarius home rather than inheriting the caller's
		// cwd (which is "/" for Finder-launched apps).
		cmd.Dir = home
		logsDir := filepath.Join(home, "logs")
		if mkErr := os.MkdirAll(logsDir, 0o700); mkErr == nil {
			if logF, openErr := os.OpenFile(filepath.Join(logsDir, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); openErr == nil {
				cmd.Stdout = logF
				cmd.Stderr = logF
				defer func() { _ = logF.Close() }()
			}
		}
	}
	detachDaemonProcess(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s daemon: %w", bin, err)
	}
	// Reap the child if it exits while we live so it never lingers as a
	// zombie; its exit status is reported via the socket dial, not here.
	go func() { _ = cmd.Wait() }()
	return nil
}

func waitClientAndSocketClosed(ctx context.Context, c *Client, socketPath string) {
	select {
	case <-c.Done():
	case <-ctx.Done():
	}
	_ = c.Close()

	for {
		probe, err := net.DialTimeout("unix", socketPath, 100*time.Millisecond)
		if err != nil {
			return
		}
		_ = probe.Close()
		timer := time.NewTimer(15 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func waitForDaemon(ctx context.Context, socketPath string) (*Client, error) {
	backoff := 25 * time.Millisecond
	var lastErr error
	for {
		c, err := Dial(ctx, socketPath)
		if err == nil {
			return c, nil
		}
		lastErr = err
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			if lastErr != nil {
				return nil, fmt.Errorf("wait for daemon at %s: %w", socketPath, lastErr)
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
		if backoff < 200*time.Millisecond {
			backoff *= 2
		}
	}
}

// Serve runs the underlying JSON-RPC read loop until ctx ends or peer closes,
// then closes Done so holders of a cached Client can detect a dead connection
// without a probe round-trip.
func (c *Client) Serve(ctx context.Context) error {
	err := c.conn.Serve(ctx)
	c.doneOnce.Do(func() { close(c.done) })
	return err
}

// Done is closed once the connection's read loop has ended (peer closed,
// Close called, or stream error). A Client whose Done is closed is unusable.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Close closes the underlying connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// OnEvent subscribes fn to every notification event across all sessions.
func (c *Client) OnEvent(fn func(protocol.Event)) func() {
	if fn == nil {
		return func() {}
	}
	id := c.subSeq.Add(1)
	c.subsMu.Lock()
	c.allSubs[id] = fn
	c.subsMu.Unlock()
	return func() {
		c.subsMu.Lock()
		delete(c.allSubs, id)
		c.subsMu.Unlock()
	}
}

// SubscribeSession subscribes fn to events matching sessionID. fn runs on the
// connection's notification worker and must not block (see jsonrpc.Conn.Handle).
func (c *Client) SubscribeSession(sessionID string, fn func(protocol.Event)) func() {
	if fn == nil || sessionID == "" {
		return func() {}
	}
	id := c.subSeq.Add(1)
	c.subsMu.Lock()
	m := c.bySess[sessionID]
	if m == nil {
		m = make(map[uint64]func(protocol.Event))
		c.bySess[sessionID] = m
	}
	m[id] = fn
	c.subsMu.Unlock()
	return func() {
		c.subsMu.Lock()
		if cur := c.bySess[sessionID]; cur != nil {
			delete(cur, id)
			if len(cur) == 0 {
				delete(c.bySess, sessionID)
			}
		}
		c.subsMu.Unlock()
	}
}

func (c *Client) handleEvent(_ context.Context, raw json.RawMessage) (any, error) {
	var ev protocol.Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, err
	}
	c.subsMu.RLock()
	callbacks := make([]func(protocol.Event), 0, len(c.allSubs)+len(c.bySess[ev.SessionID]))
	for _, fn := range c.allSubs {
		callbacks = append(callbacks, fn)
	}
	for _, fn := range c.bySess[ev.SessionID] {
		callbacks = append(callbacks, fn)
	}
	c.subsMu.RUnlock()

	for _, fn := range callbacks {
		fn(ev)
	}
	return nil, nil
}

// Initialize negotiates Protocol v2 and returns the daemon's descriptor and
// capabilities.
func (c *Client) Initialize(ctx context.Context, peer protocol.PeerInfo) (*protocol.InitializeResult, error) {
	var out protocol.InitializeResult
	err := c.conn.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           peer,
		Capabilities: protocol.Capabilities{
			Images:     true,
			Operations: true,
			Settings:   true,
			Overlays:   true,
			FS:         true,
		},
	}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DaemonInfo queries daemon runtime telemetry.
func (c *Client) DaemonInfo(ctx context.Context) (*protocol.DaemonDescriptor, error) {
	var out protocol.DaemonDescriptor
	if err := c.conn.Call(ctx, protocol.MethodDaemonInfo, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DaemonShutdown requests daemon shutdown (immediately or when idle).
func (c *Client) DaemonShutdown(ctx context.Context, whenIdle bool) (*protocol.DaemonShutdownResult, error) {
	var out protocol.DaemonShutdownResult
	if err := c.conn.Call(ctx, protocol.MethodDaemonShutdown, protocol.DaemonShutdownParams{WhenIdle: whenIdle}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DaemonTLSReload asks a running local daemon to reload its pinned client TLS
// registry and immediately disconnect revoked or downgraded TCP clients.
func (c *Client) DaemonTLSReload(ctx context.Context) (*protocol.DaemonTLSReloadResult, error) {
	var out protocol.DaemonTLSReloadResult
	if err := c.conn.Call(ctx, protocol.MethodDaemonTLSReload, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AppCheckUpdate queries the daemon for the latest published Sagittarius
// release and reports whether an update is available.
func (c *Client) AppCheckUpdate(ctx context.Context) (*protocol.AppCheckUpdateResult, error) {
	var out protocol.AppCheckUpdateResult
	if err := c.conn.Call(ctx, protocol.MethodAppCheckUpdate, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectList lists registered workspaces.
func (c *Client) ProjectList(ctx context.Context) (*protocol.ProjectListResult, error) {
	var out protocol.ProjectListResult
	if err := c.conn.Call(ctx, protocol.MethodProjectList, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectOpen validates and registers a workspace root.
func (c *Client) ProjectOpen(ctx context.Context, root string) (*protocol.ProjectRef, error) {
	var out protocol.ProjectRef
	if err := c.conn.Call(ctx, protocol.MethodProjectOpen, protocol.ProjectOpenParams{Root: root}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectCreate creates a workspace directory and registers it.
func (c *Client) ProjectCreate(ctx context.Context, path string, gitInit bool) (*protocol.ProjectRef, error) {
	var out protocol.ProjectRef
	if err := c.conn.Call(ctx, protocol.MethodProjectCreate, protocol.ProjectCreateParams{Path: path, GitInit: gitInit}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionList lists persisted and live sessions.
func (c *Client) SessionList(ctx context.Context, root, scope string) (*protocol.SessionListResult, error) {
	var out protocol.SessionListResult
	if err := c.conn.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{Root: root, Scope: scope}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionNew creates a new managed session in the daemon.
func (c *Client) SessionNew(ctx context.Context, p protocol.SessionNewParams) (*protocol.SessionHandle, error) {
	var out protocol.SessionHandle
	if err := c.conn.Call(ctx, protocol.MethodSessionNew, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionResume opens or joins an existing session in the daemon.
func (c *Client) SessionResume(ctx context.Context, p protocol.SessionResumeParams) (*protocol.SessionHandle, error) {
	var out protocol.SessionHandle
	if err := c.conn.Call(ctx, protocol.MethodSessionResume, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionFork forks an existing session into an isolated child session (for
// example a /btw Side Question) and returns the new session handle.
func (c *Client) SessionFork(ctx context.Context, params protocol.SessionForkParams) (*protocol.SessionForkResult, error) {
	var out protocol.SessionForkResult
	if err := c.conn.Call(ctx, protocol.MethodSessionFork, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionPromote promotes a Side Question session into a standalone main
// conversation and returns the updated session handle.
func (c *Client) SessionPromote(ctx context.Context, sessionID string) (*protocol.SessionPromoteResult, error) {
	var out protocol.SessionPromoteResult
	if err := c.conn.Call(ctx, protocol.MethodSessionPromote, protocol.SessionPromoteParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionRewind rewinds an idle session to before params.TargetTurn (within
// protocol.MaxRewindTurnsBack) and optionally performs a best-effort undo of
// agent file edits from the rewound turns.
func (c *Client) SessionRewind(ctx context.Context, params protocol.SessionRewindParams) (*protocol.SessionRewindResult, error) {
	var out protocol.SessionRewindResult
	if err := c.conn.Call(ctx, protocol.MethodSessionRewind, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionAttach attaches this connection to sessionID, replaying events after
// afterSeq.
func (c *Client) SessionAttach(ctx context.Context, sessionID string, afterSeq uint64) (*protocol.SessionAttachResult, error) {
	var out protocol.SessionAttachResult
	if err := c.conn.Call(ctx, protocol.MethodSessionAttach, protocol.SessionAttachParams{
		SessionID: sessionID,
		AfterSeq:  afterSeq,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionDetach unsubscribes this connection from sessionID's live events.
func (c *Client) SessionDetach(ctx context.Context, sessionID string) error {
	return c.conn.Call(ctx, protocol.MethodSessionDetach, protocol.SessionIDParams{SessionID: sessionID}, nil)
}

// SessionClose closes sessionID in the daemon.
func (c *Client) SessionClose(ctx context.Context, sessionID string) error {
	return c.conn.Call(ctx, protocol.MethodSessionClose, protocol.SessionIDParams{SessionID: sessionID}, nil)
}

// SessionSnapshot fetches resync state for sessionID with the daemon's
// default transcript page.
func (c *Client) SessionSnapshot(ctx context.Context, sessionID string) (*protocol.SessionSnapshotResult, error) {
	return c.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{SessionID: sessionID})
}

// SessionSnapshotWithParams fetches resync state with an explicit page limit,
// or with OmitTranscript to refresh only the handle and pending interactions.
func (c *Client) SessionSnapshotWithParams(ctx context.Context, p protocol.SessionSnapshotParams) (*protocol.SessionSnapshotResult, error) {
	var out protocol.SessionSnapshotResult
	if err := c.conn.Call(ctx, protocol.MethodSessionSnapshot, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionHistory fetches transcript entries older than p.Before so clients
// can page scrollback on demand instead of loading a whole chat up front.
func (c *Client) SessionHistory(ctx context.Context, p protocol.SessionHistoryParams) (*protocol.SessionHistoryResult, error) {
	var out protocol.SessionHistoryResult
	if err := c.conn.Call(ctx, protocol.MethodSessionHistory, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Prompt submits a turn and returns its assigned turnId immediately.
func (c *Client) Prompt(ctx context.Context, sessionID string, content []protocol.ContentBlock) (string, error) {
	return c.PromptWithMeta(ctx, sessionID, content, "", "")
}

// PromptWithMeta submits a turn with optional clientID and origin metadata so
// the daemon can cross-echo prompts to peer subscribers without duplicating
// the bubble on the originating client.
func (c *Client) PromptWithMeta(ctx context.Context, sessionID string, content []protocol.ContentBlock, clientID, origin string) (string, error) {
	var out protocol.PromptResult
	if err := c.conn.Call(ctx, protocol.MethodSessionPrompt, protocol.PromptParams{
		SessionID: sessionID,
		Content:   content,
		ClientID:  clientID,
		Origin:    origin,
	}, &out); err != nil {
		return "", err
	}
	return out.TurnID, nil
}

// Cancel cancels the active turn on sessionID.
func (c *Client) Cancel(ctx context.Context, sessionID, turnID string) error {
	return c.conn.Call(ctx, protocol.MethodSessionCancel, protocol.CancelParams{
		SessionID: sessionID,
		TurnID:    turnID,
	}, nil)
}

// Pause requests a graceful drain-and-park on a Team Lead session.
func (c *Client) Pause(ctx context.Context, sessionID, turnID, note string) (string, error) {
	var out protocol.PauseResult
	if err := c.conn.Call(ctx, protocol.MethodSessionPause, protocol.PauseParams{
		SessionID: sessionID,
		TurnID:    turnID,
		Note:      note,
	}, &out); err != nil {
		return "", err
	}
	return out.State, nil
}

// ResumePaused resumes a parked Team Lead session with an optional steering note.
func (c *Client) ResumePaused(ctx context.Context, p protocol.ResumePausedParams) (string, error) {
	var out protocol.PromptResult
	if err := c.conn.Call(ctx, protocol.MethodSessionResumePaused, p, &out); err != nil {
		return "", err
	}
	return out.TurnID, nil
}

// RespondInteraction submits an approval decision or ask_user answer.
func (c *Client) RespondInteraction(ctx context.Context, p protocol.InteractionRespondParams) error {
	return c.conn.Call(ctx, protocol.MethodInteractionRespond, p, nil)
}

// OpsList lists callable slash operations for sessionID.
func (c *Client) OpsList(ctx context.Context, sessionID string) (*protocol.OpsListResult, error) {
	var out protocol.OpsListResult
	if err := c.conn.Call(ctx, protocol.MethodOpsList, protocol.SessionIDParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OpsInvoke executes a slash operation on sessionID.
func (c *Client) OpsInvoke(ctx context.Context, p protocol.OpsInvokeParams) (*protocol.OpsInvokeResult, error) {
	var out protocol.OpsInvokeResult
	if err := c.conn.Call(ctx, protocol.MethodOpsInvoke, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Complete requests slash or @mention completions.
func (c *Client) Complete(ctx context.Context, p protocol.CompleteParams) (*protocol.CompleteResult, error) {
	var out protocol.CompleteResult
	if err := c.conn.Call(ctx, protocol.MethodComplete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SettingsSchema returns the daemon's curated settings schema.
func (c *Client) SettingsSchema(ctx context.Context) (*protocol.SettingsSchemaResult, error) {
	var out protocol.SettingsSchemaResult
	if err := c.conn.Call(ctx, protocol.MethodSettingsSchema, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SettingsGet fetches scoped setting values and their current version.
func (c *Client) SettingsGet(ctx context.Context, scope, root string) (*protocol.SettingsGetResult, error) {
	var out protocol.SettingsGetResult
	if err := c.conn.Call(ctx, protocol.MethodSettingsGet, protocol.SettingsGetParams{Scope: scope, Root: root}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SettingsSet writes one setting key (with optional optimistic IfVersion).
func (c *Client) SettingsSet(ctx context.Context, p protocol.SettingsSetParams) (*protocol.SettingsWriteResult, error) {
	var out protocol.SettingsWriteResult
	if err := c.conn.Call(ctx, protocol.MethodSettingsSet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SettingsClear clears one setting key from scope.
func (c *Client) SettingsClear(ctx context.Context, p protocol.SettingsClearParams) (*protocol.SettingsWriteResult, error) {
	var out protocol.SettingsWriteResult
	if err := c.conn.Call(ctx, protocol.MethodSettingsClear, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// IsRPCErrorCode reports whether err is a *jsonrpc.RPCError with code.
func IsRPCErrorCode(err error, code int) bool {
	rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err)
	return ok && rpcErr.Code == code
}

// CallRaw invokes an arbitrary JSON-RPC method on the underlying connection and
// returns the raw JSON result payload.
func (c *Client) CallRaw(ctx context.Context, method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.conn.Call(ctx, method, params, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}
