package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/lsp"
	"github.com/undeadindustries/sagittarius/internal/redact"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	// maxEditorLSPSessions caps live editor language servers daemon-wide.
	// Servers like rust-analyzer and jdtls hold hundreds of MiB each, so a
	// handful of open languages is the most a workstation should carry
	// alongside the agent's own diagnostics pool.
	maxEditorLSPSessions = 3
	// editorLSPIdleTimeout stops a server once its last document closed and
	// nothing reopened one; the editor restarts it on demand.
	editorLSPIdleTimeout = 5 * time.Minute
	// editorLSPStopGrace bounds the polite shutdown/exit handshake before
	// the process is killed.
	editorLSPStopGrace = 2 * time.Second
	// editorLSPQueueDepth bounds both the server-bound write queue and the
	// client-bound event queue. A peer that falls this far behind is stuck,
	// and buffering further would only grow daemon memory without bound.
	editorLSPQueueDepth = 256
	// editorLSPWriteQueueBytes caps the bytes waiting in one session's
	// server-bound queue. The depth cap alone would still allow 256 editor
	// messages of up to 2 MiB each per session.
	editorLSPWriteQueueBytes = 16 << 20
	// editorLSPEventQueueBytes caps the encoded bytes waiting in one
	// session's client-bound event queue, for the same reason.
	editorLSPEventQueueBytes = 32 << 20
	// lspEventEnvelopeReserve is the room left in a Protocol v2 frame for the
	// notification envelope around an encoded event.
	lspEventEnvelopeReserve = 1 << 10
	// maxLSPEventBytes is the largest encoded event that still fits a frame.
	// JSON string escaping can grow a server message several-fold (a '<'
	// becomes six bytes), so the check runs on the encoded event, not on the
	// raw message.
	maxLSPEventBytes = protocol.MaxFrameBytes - lspEventEnvelopeReserve
	// lspResponseTooLarge is the error the editor gets in place of a server
	// response that cannot fit one frame.
	lspResponseTooLarge = "response too large for the editor relay"
	// editorLSPStderrRingBytes keeps the tail of server stderr for crash
	// reports. Stderr is never relayed live.
	editorLSPStderrRingBytes = 64 << 10
	// editorLSPExitDetailBytes caps the stderr tail attached to lsp_exit.
	editorLSPExitDetailBytes = 4 << 10
	// editorLSPReadBufferBytes sizes the stdout reader; it must exceed any
	// single LSP header line.
	editorLSPReadBufferBytes = 64 << 10
	// editorLSPSessionIDBytes is the entropy in a session id. Ids are not
	// secrets (ownership is checked per connection) but must not collide.
	editorLSPSessionIDBytes = 12
)

// editorLSPKey identifies a reusable editor language server. Keying by server
// command (not languageId) lets typescript, typescriptreact, javascript, and
// javascriptreact share one typescript-language-server per workspace.
type editorLSPKey struct {
	connID    string
	workspace string
	server    string
}

// editorLSPSpawn describes one server to start.
type editorLSPSpawn struct {
	key     editorLSPKey
	conn    *jsonrpc.Conn
	host    tools.Host
	env     []string
	root    string
	command string
	args    []string
	filter  *lspFilter
	release func()
	// hostDone, when non-nil, closes when a remote host connection drops.
	hostDone <-chan struct{}
}

// editorLSPManager owns every editor language server the daemon runs on
// behalf of desktop editors. It enforces the daemon-wide cap with LRU
// eviction of idle servers and ties each server's lifetime to the
// connection that started it.
type editorLSPManager struct {
	logger      *slog.Logger
	maxSessions int
	idleTimeout time.Duration
	stopGrace   time.Duration
	now         func() time.Time
	// newStarter builds the process starter for a host; tests substitute it.
	newStarter func(host tools.Host, stderr io.Writer) lsp.StartProcessFunc
	// resolveServer maps an editor languageId to a server; tests substitute it.
	resolveServer func(languageID string) (editorLSPServer, bool)
	// writeBudget and eventBudget are the per-session queue byte caps;
	// tests shrink them.
	writeBudget int64
	eventBudget int64

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	byID     map[string]*editorLSPSession
	byKey    map[editorLSPKey]*editorLSPSession
	reserved int
	// liveConns holds the connections that may own sessions. StopConn
	// removes an entry under mu, and Start only registers a session while
	// its connection is still listed, so a connection that drops while its
	// lsp/start is spawning a server can never leave that server behind. It
	// only ever holds currently open connections, so it stays bounded.
	liveConns map[string]struct{}
}

func newEditorLSPManager(logger *slog.Logger) *editorLSPManager {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &editorLSPManager{
		logger:        logger,
		maxSessions:   maxEditorLSPSessions,
		idleTimeout:   editorLSPIdleTimeout,
		stopGrace:     editorLSPStopGrace,
		now:           time.Now,
		newStarter:    agent.NewHostLSPStarter,
		resolveServer: editorLSPServerForLanguage,
		writeBudget:   editorLSPWriteQueueBytes,
		eventBudget:   editorLSPEventQueueBytes,
		ctx:           ctx,
		cancel:        cancel,
		byID:          make(map[string]*editorLSPSession),
		byKey:         make(map[editorLSPKey]*editorLSPSession),
		liveConns:     make(map[string]struct{}),
	}
}

var (
	errEditorLSPClosed = errors.New("editor language servers are shutting down")
	// errEditorLSPConnGone means the requesting connection dropped before
	// its server was registered; the server has been stopped.
	errEditorLSPConnGone = errors.New("editor connection closed during lsp/start")
)

// OpenConn lists connID as able to own sessions. The server calls it when a
// connection starts serving and StopConn when it ends.
func (m *editorLSPManager) OpenConn(connID string) {
	m.mu.Lock()
	m.liveConns[connID] = struct{}{}
	m.mu.Unlock()
}

func editorLSPLimitError(n int) error {
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodeLSPLimit,
		Message: fmt.Sprintf("all %d editor language server slots are in use by open documents; close files in another language and retry", n),
	}
}

// existing returns the live session for key, or nil.
func (m *editorLSPManager) existing(key editorLSPKey) *editorLSPSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.byKey[key]
	if sess != nil {
		sess.touch(m.now())
	}
	return sess
}

// reserve claims a slot for a new session, evicting the least recently used
// idle server when the cap is reached. It returns an existing session for
// key instead when one appeared meanwhile.
func (m *editorLSPManager) reserve(key editorLSPKey) (*editorLSPSession, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errEditorLSPClosed
	}
	if _, live := m.liveConns[key.connID]; !live {
		m.mu.Unlock()
		return nil, errEditorLSPConnGone
	}
	if sess := m.byKey[key]; sess != nil {
		sess.touch(m.now())
		m.mu.Unlock()
		return sess, nil
	}
	var victim *editorLSPSession
	if len(m.byID)+m.reserved >= m.maxSessions {
		for _, sess := range m.byID {
			if sess.filter.OpenDocs() > 0 {
				continue
			}
			if victim == nil || sess.lastUsedAt().Before(victim.lastUsedAt()) {
				victim = sess
			}
		}
		if victim == nil {
			m.mu.Unlock()
			return nil, editorLSPLimitError(m.maxSessions)
		}
		m.removeLocked(victim)
	}
	m.reserved++
	m.mu.Unlock()
	if victim != nil {
		victim.terminate(protocol.LSPExitEvicted, "stopped to free a language server slot", true, true)
	}
	return nil, nil
}

func (m *editorLSPManager) unreserve() {
	m.mu.Lock()
	m.reserved--
	m.mu.Unlock()
}

func (m *editorLSPManager) removeLocked(sess *editorLSPSession) {
	if m.byID[sess.id] == sess {
		delete(m.byID, sess.id)
	}
	if m.byKey[sess.key] == sess {
		delete(m.byKey, sess.key)
	}
}

func (m *editorLSPManager) remove(sess *editorLSPSession) {
	m.mu.Lock()
	m.removeLocked(sess)
	m.mu.Unlock()
}

// lookup returns the session id owned by connID, or nil. A session owned by a
// different connection is reported as missing so ids cannot be probed.
func (m *editorLSPManager) lookup(id, connID string) *editorLSPSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.byID[id]
	if sess == nil || sess.key.connID != connID {
		return nil
	}
	return sess
}

// Start reuses the live session for spec.key or launches a new server.
func (m *editorLSPManager) Start(ctx context.Context, spec editorLSPSpawn) (*editorLSPSession, error) {
	existing, err := m.reserve(spec.key)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}
	sess, err := m.spawn(ctx, spec)
	if err != nil {
		m.unreserve()
		return nil, err
	}
	m.mu.Lock()
	m.reserved--
	if m.closed {
		m.mu.Unlock()
		sess.discard()
		return nil, errEditorLSPClosed
	}
	if _, live := m.liveConns[spec.key.connID]; !live {
		m.mu.Unlock()
		sess.discard()
		return nil, errEditorLSPConnGone
	}
	if other := m.byKey[spec.key]; other != nil {
		other.touch(m.now())
		m.mu.Unlock()
		sess.discard()
		return other, nil
	}
	m.byID[sess.id] = sess
	m.byKey[spec.key] = sess
	// Count the session goroutines while holding m.mu and before the
	// session becomes visible to CloseAll, so its wg.Wait can never race an
	// Add from zero.
	m.wg.Add(sess.goroutineCount())
	m.mu.Unlock()
	sess.run()
	return sess, nil
}

func newEditorLSPSessionID() (string, error) {
	var b [editorLSPSessionIDBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate lsp session id: %w", err)
	}
	return "lsp_" + hex.EncodeToString(b[:]), nil
}

// spawn starts the server process. The process context derives from the
// manager, not the request, so the server outlives the lsp/start call.
func (m *editorLSPManager) spawn(ctx context.Context, spec editorLSPSpawn) (*editorLSPSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id, err := newEditorLSPSessionID()
	if err != nil {
		return nil, err
	}
	ring := newLSPStderrRing(editorLSPStderrRingBytes)
	procCtx, cancel := context.WithCancel(m.ctx)
	proc, err := m.newStarter(spec.host, ring)(procCtx, spec.root, spec.env, spec.command, spec.args)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("start %s: %w", spec.command, err)
	}
	sess := &editorLSPSession{
		id:          id,
		key:         spec.key,
		server:      spec.command,
		filter:      spec.filter,
		proc:        proc,
		release:     spec.release,
		hostDone:    spec.hostDone,
		stderr:      ring,
		mgr:         m,
		cancel:      cancel,
		writeQ:      make(chan []byte, editorLSPQueueDepth),
		writeBudget: m.writeBudget,
		stopCh:      make(chan struct{}),
		readerDone:  make(chan struct{}),
		writerDone:  make(chan struct{}),
		shutdownAck: make(chan struct{}),
		lastUsed:    m.now(),
	}
	sess.pump = newLSPEventPump(spec.conn, m.eventBudget, func() {
		sess.terminate(protocol.LSPExitOverflow, "editor connection fell behind the language server", false, true)
	})
	return sess, nil
}

// StopConn stops every server a dropped connection owned and delists the
// connection so an lsp/start still in flight for it cannot register a new
// one. No lsp_exit event is sent because the connection is gone.
func (m *editorLSPManager) StopConn(connID string) {
	m.mu.Lock()
	delete(m.liveConns, connID)
	var owned []*editorLSPSession
	for _, sess := range m.byID {
		if sess.key.connID == connID {
			owned = append(owned, sess)
		}
	}
	m.mu.Unlock()
	for _, sess := range owned {
		sess.terminate(protocol.LSPExitDisconnected, "", true, false)
	}
}

// StopWorkspace stops every editor language server running in workspace wsKey
// (for example when workspace sudo elevation changes or a project is forgotten).
func (m *editorLSPManager) StopWorkspace(wsKey string) {
	if m == nil || strings.TrimSpace(wsKey) == "" {
		return
	}
	m.mu.Lock()
	var owned []*editorLSPSession
	for _, sess := range m.byID {
		if workspaceKeysMatch(sess.key.workspace, wsKey) {
			owned = append(owned, sess)
		}
	}
	m.mu.Unlock()
	for _, sess := range owned {
		sess.terminate(protocol.LSPExitStopped, "", true, true)
	}
}

// StopRemoteHost stops every editor language server running on remote hostID
// (for example when a remote host profile is removed).
func (m *editorLSPManager) StopRemoteHost(hostID string) {
	id := strings.TrimSpace(hostID)
	if m == nil || id == "" {
		return
	}
	prefix := "ssh://" + id + "/"
	m.mu.Lock()
	var owned []*editorLSPSession
	for _, sess := range m.byID {
		if strings.HasPrefix(sess.key.workspace, prefix) {
			owned = append(owned, sess)
		}
	}
	m.mu.Unlock()
	for _, sess := range owned {
		sess.terminate(protocol.LSPExitStopped, "", true, true)
	}
}

// ActiveCount reports live sessions (tests and diagnostics).
func (m *editorLSPManager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.byID)
}

// CloseAll kills every server and waits for their goroutines. Used at daemon
// shutdown, after client connections are closed, so no handshake is
// attempted.
func (m *editorLSPManager) CloseAll() {
	m.mu.Lock()
	m.closed = true
	all := make([]*editorLSPSession, 0, len(m.byID))
	for _, sess := range m.byID {
		all = append(all, sess)
	}
	m.mu.Unlock()
	for _, sess := range all {
		sess.terminate(protocol.LSPExitStopped, "", false, false)
	}
	m.wg.Wait()
	m.cancel()
}

// editorLSPSession is one running editor language server. Three goroutines
// serve it: a writer draining writeQ into stdin, a reader parsing stdout
// frames through the filter, and an event pump delivering to the owning
// connection.
type editorLSPSession struct {
	id       string
	key      editorLSPKey
	server   string
	filter   *lspFilter
	proc     *lsp.ProcessHandle
	release  func()
	hostDone <-chan struct{}
	stderr   *lspStderrRing
	pump     *lspEventPump
	mgr      *editorLSPManager
	cancel   context.CancelFunc

	writeQ      chan []byte
	writeBudget int64
	// writeQueued is the byte total of frames in writeQ.
	writeQueued atomic.Int64
	stopCh      chan struct{}
	readerDone  chan struct{}
	writerDone  chan struct{}
	shutdownAck chan struct{}
	ackOnce     sync.Once

	mu          sync.Mutex
	lastUsed    time.Time
	idleGen     uint64
	idleTimer   *time.Timer
	terminating bool
	clientExit  bool
}

// SessionID is the public id the editor addresses.
func (s *editorLSPSession) SessionID() string { return s.id }

// discard kills a process that lost the race to become a live session. No
// session goroutine was ever started for it, so there is nothing to drain,
// and the host lease stays with the caller, which still owns it.
func (s *editorLSPSession) discard() {
	s.cancel()
	if err := s.proc.Kill(); err != nil {
		s.mgr.logger.Debug("editor lsp: kill discarded server", "server", s.server, "error", err)
	}
}

// goroutineCount is the number of manager-tracked goroutines run starts.
func (s *editorLSPSession) goroutineCount() int {
	if s.hostDone != nil {
		return 4
	}
	return 3
}

// run starts the session goroutines and arms the idle timer (a server that
// never receives a didOpen should not live until the connection drops). The
// caller has already added goroutineCount to the manager WaitGroup.
func (s *editorLSPSession) run() {
	m := s.mgr
	go func() {
		defer m.wg.Done()
		s.writeLoop()
	}()
	go func() {
		defer m.wg.Done()
		s.readLoop()
	}()
	go func() {
		defer m.wg.Done()
		s.pump.run(m.ctx)
	}()
	if s.hostDone != nil {
		go func() {
			defer m.wg.Done()
			select {
			case <-s.hostDone:
				s.terminate(protocol.LSPExitDisconnected, "remote host connection lost", false, true)
			case <-s.stopCh:
			}
		}()
	}
	s.noteDocs(s.filter.OpenDocs())
}

func (s *editorLSPSession) touch(now time.Time) {
	s.mu.Lock()
	s.lastUsed = now
	s.mu.Unlock()
}

func (s *editorLSPSession) lastUsedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastUsed
}

func (s *editorLSPSession) isTerminating() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminating
}

// noteDocs records activity and arms or disarms the idle timer based on the
// number of open documents.
func (s *editorLSPSession) noteDocs(open int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastUsed = s.mgr.now()
	if s.terminating {
		return
	}
	if open > 0 {
		if s.idleTimer != nil {
			s.idleTimer.Stop()
			s.idleTimer = nil
		}
		s.idleGen++
		return
	}
	if s.idleTimer != nil {
		return
	}
	s.idleGen++
	gen := s.idleGen
	s.idleTimer = time.AfterFunc(s.mgr.idleTimeout, func() { s.onIdle(gen) })
}

func (s *editorLSPSession) onIdle(gen uint64) {
	s.mu.Lock()
	stale := gen != s.idleGen || s.terminating
	s.mu.Unlock()
	if stale || s.filter.OpenDocs() > 0 {
		return
	}
	s.terminate(protocol.LSPExitIdle, "stopped after five idle minutes", true, true)
}

// Send filters one editor message and queues the result. It returns an error
// only when the session is already gone.
func (s *editorLSPSession) Send(raw []byte) error {
	if s.isTerminating() {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownLSPSession, Message: "editor language server has stopped"}
	}
	v := s.filter.FromClient(raw)
	if v.Violation != "" {
		s.terminate(protocol.LSPExitViolation, v.Violation, false, true)
		return nil
	}
	if v.ClientExit {
		s.mu.Lock()
		s.clientExit = true
		s.mu.Unlock()
	}
	for _, msg := range v.Forward {
		if !s.enqueue(msg) {
			return nil
		}
	}
	if v.Reply != nil {
		s.emitMessage(v.Reply)
	}
	s.noteDocs(v.OpenDocs)
	return nil
}

// enqueue queues a frame for the server without blocking; a full queue (by
// count or bytes) means the server stopped reading, so the session is
// killed.
func (s *editorLSPSession) enqueue(msg []byte) bool {
	n := int64(len(msg))
	if s.writeQueued.Add(n) > s.writeBudget {
		s.writeQueued.Add(-n)
		s.terminate(protocol.LSPExitOverflow, "language server stopped reading its input", false, true)
		return false
	}
	select {
	case s.writeQ <- msg:
		return true
	default:
		s.writeQueued.Add(-n)
		s.terminate(protocol.LSPExitOverflow, "language server stopped reading its input", false, true)
		return false
	}
}

// emitMessage relays one LSP message to the editor. A message that cannot
// fit one Protocol v2 frame is not worth killing the session over: a
// response becomes a RequestFailed error so the editor's request settles,
// and a notification is dropped.
func (s *editorLSPSession) emitMessage(msg []byte) {
	raw, err := lspMessageEvent(s.id, string(msg))
	if err != nil {
		s.mgr.logger.Debug("editor lsp: dropped message the relay cannot carry", "server", s.server, "bytes", len(msg), "error", err)
		return
	}
	if !s.pump.enqueue(raw) {
		s.terminate(protocol.LSPExitOverflow, "editor connection fell behind the language server", false, true)
	}
}

var errLSPEventTooLarge = errors.New("lsp message does not fit one protocol frame")

// encodeLSPEvent encodes ev exactly as jsonrpc.Conn.Notify will put it on
// the wire (json.Marshal escapes HTML characters, and Notify passes a
// json.RawMessage through unchanged), so its length is the real frame cost.
func encodeLSPEvent(ev protocol.Event) (json.RawMessage, error) {
	b, err := json.Marshal(ev)
	if err != nil {
		return nil, fmt.Errorf("encode %s event: %w", ev.Type, err)
	}
	return b, nil
}

// lspMessageEvent encodes an lsp_message event for sessionID. When the
// encoded event would overflow a frame, a response is replaced with a
// RequestFailed error for the same id; anything else yields
// errLSPEventTooLarge so the caller drops it.
func lspMessageEvent(sessionID, msg string) (json.RawMessage, error) {
	raw, err := encodeLSPEvent(protocol.Event{Type: protocol.EventLSPMessage, LSPSessionID: sessionID, LSPMessage: msg})
	if err != nil {
		return nil, err
	}
	if len(raw) <= maxLSPEventBytes {
		return raw, nil
	}
	var m lspMessage
	if json.Unmarshal([]byte(msg), &m) != nil || m.Method != "" || !m.hasID() {
		return nil, errLSPEventTooLarge
	}
	reply := lspErrorReply(m.ID, lspCodeRequestFailed, lspResponseTooLarge)
	raw, err = encodeLSPEvent(protocol.Event{Type: protocol.EventLSPMessage, LSPSessionID: sessionID, LSPMessage: string(reply)})
	if err != nil {
		return nil, err
	}
	if len(raw) > maxLSPEventBytes {
		return nil, errLSPEventTooLarge
	}
	return raw, nil
}

// writeLoop owns stdin. A nil frame is the close-stdin sentinel used by the
// graceful stop.
func (s *editorLSPSession) writeLoop() {
	defer close(s.writerDone)
	for {
		select {
		case msg := <-s.writeQ:
			s.writeQueued.Add(-int64(len(msg)))
			if msg == nil {
				if err := s.proc.Stdin.Close(); err != nil {
					s.mgr.logger.Debug("editor lsp: close stdin", "server", s.server, "error", err)
				}
				return
			}
			if err := lsp.WriteFrame(s.proc.Stdin, msg); err != nil {
				s.terminate(protocol.LSPExitCrashed, s.crashDetail("language server input closed"), false, true)
				return
			}
		case <-s.stopCh:
			return
		}
	}
}

// readLoop parses server frames through the filter.
func (s *editorLSPSession) readLoop() {
	defer close(s.readerDone)
	br := bufio.NewReaderSize(s.proc.Stdout, editorLSPReadBufferBytes)
	for {
		body, err := lsp.ReadFrame(br, protocol.MaxLSPServerMessageBytes)
		if err != nil {
			s.onReadError(err)
			return
		}
		v := s.filter.FromServer(body)
		if v.Fatal != "" {
			s.terminate(protocol.LSPExitCrashed, s.crashDetail(v.Fatal), false, true)
			return
		}
		if v.ShutdownAck {
			s.ackOnce.Do(func() { close(s.shutdownAck) })
		}
		if v.ToServer != nil && !s.enqueue(v.ToServer) {
			return
		}
		if v.ToClient != nil {
			s.emitMessage(v.ToClient)
		}
	}
}

func (s *editorLSPSession) onReadError(err error) {
	s.mu.Lock()
	terminating, clientExit := s.terminating, s.clientExit
	s.mu.Unlock()
	switch {
	case terminating:
	case errors.Is(err, lsp.ErrFrameTooLarge):
		s.terminate(protocol.LSPExitOverflow, fmt.Sprintf("language server message exceeded %d bytes", protocol.MaxLSPServerMessageBytes), false, true)
	case clientExit:
		s.terminate(protocol.LSPExitStopped, "", false, true)
	default:
		s.terminate(protocol.LSPExitCrashed, s.crashDetail("language server exited"), false, true)
	}
}

// crashDetail appends the redacted stderr tail to summary.
func (s *editorLSPSession) crashDetail(summary string) string {
	tail := strings.TrimSpace(redact.Secrets(s.stderr.Tail(editorLSPExitDetailBytes)))
	if tail == "" {
		return summary
	}
	return summary + ": " + tail
}

// terminate stops the session exactly once. graceful runs the LSP
// shutdown/exit handshake first; notify sends lsp_exit to the owning
// connection. The slot is freed immediately; teardown runs in the background
// so callers on the request or reader path never block on it.
func (s *editorLSPSession) terminate(reason, detail string, graceful, notify bool) {
	s.mu.Lock()
	if s.terminating {
		s.mu.Unlock()
		return
	}
	s.terminating = true
	// Add under s.mu: anyone who observes terminating (CloseAll included)
	// therefore happens after this Add, so wg.Wait never races it from zero.
	s.mgr.wg.Add(1)
	s.idleGen++
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.mu.Unlock()
	s.mgr.remove(s)
	go func() {
		defer s.mgr.wg.Done()
		s.teardown(reason, detail, graceful, notify)
	}()
}

func (s *editorLSPSession) teardown(reason, detail string, graceful, notify bool) {
	grace := time.NewTimer(s.mgr.stopGrace)
	defer grace.Stop()
	if graceful {
		s.gracefulStop(grace.C)
	}
	s.cancel()
	if err := s.proc.Kill(); err != nil {
		s.mgr.logger.Debug("editor lsp: kill", "server", s.server, "error", err)
	}
	select {
	case <-s.readerDone:
	case <-time.After(s.mgr.stopGrace):
		s.mgr.logger.Warn("editor lsp: server output did not close after kill", "server", s.server)
	}
	close(s.stopCh)
	if s.release != nil {
		s.release()
	}
	var final json.RawMessage
	if notify {
		raw, err := encodeLSPEvent(protocol.Event{
			Type:         protocol.EventLSPExit,
			LSPSessionID: s.id,
			LSPReason:    reason,
			Text:         detail,
		})
		if err != nil {
			s.mgr.logger.Warn("editor lsp: encode exit event", "server", s.server, "error", err)
		}
		final = raw
	}
	s.pump.finish(final)
}

// gracefulStop sends shutdown, waits for the reply, sends exit, closes stdin,
// and waits for the server to close stdout, all bounded by deadline.
func (s *editorLSPSession) gracefulStop(deadline <-chan time.Time) {
	put := func(msg []byte) bool {
		// These small control frames bypass the byte budget (the stop must
		// proceed) but stay in the accounting writeLoop subtracts from.
		n := int64(len(msg))
		s.writeQueued.Add(n)
		select {
		case s.writeQ <- msg:
			return true
		case <-s.writerDone:
		case <-s.readerDone:
		case <-deadline:
		}
		s.writeQueued.Add(-n)
		return false
	}
	if !put(lspShutdownRequest()) {
		return
	}
	select {
	case <-s.shutdownAck:
	case <-s.readerDone:
		return
	case <-deadline:
		return
	}
	if !put(lspExitNotification()) || !put(nil) {
		return
	}
	select {
	case <-s.readerDone:
	case <-deadline:
	}
}

// lspEventPump delivers pre-encoded events to one connection in order.
// Producers never block: a queue full by count or by bytes reports false so
// the caller can kill the session rather than stall the server reader or an
// RPC handler.
type lspEventPump struct {
	conn       *jsonrpc.Conn
	queue      chan json.RawMessage
	final      chan json.RawMessage
	done       chan struct{}
	onOverflow func()
	finishOnce sync.Once
	budget     int64
	// queued is the byte total of events in queue.
	queued atomic.Int64
}

func newLSPEventPump(conn *jsonrpc.Conn, budget int64, onOverflow func()) *lspEventPump {
	return &lspEventPump{
		conn:       conn,
		queue:      make(chan json.RawMessage, editorLSPQueueDepth),
		final:      make(chan json.RawMessage, 1),
		done:       make(chan struct{}),
		onOverflow: onOverflow,
		budget:     budget,
	}
}

func (p *lspEventPump) enqueue(raw json.RawMessage) bool {
	select {
	case <-p.done:
		return true
	default:
	}
	n := int64(len(raw))
	if p.queued.Add(n) > p.budget {
		p.queued.Add(-n)
		return false
	}
	select {
	case p.queue <- raw:
		return true
	default:
		p.queued.Add(-n)
		return false
	}
}

// finish delivers whatever is queued, then raw (when non-nil), then stops
// the pump.
func (p *lspEventPump) finish(raw json.RawMessage) {
	p.finishOnce.Do(func() { p.final <- raw })
}

func (p *lspEventPump) run(ctx context.Context) {
	defer close(p.done)
	for {
		select {
		case raw := <-p.queue:
			p.queued.Add(-int64(len(raw)))
			p.send(ctx, raw)
		case last := <-p.final:
			for {
				select {
				case queued := <-p.queue:
					p.queued.Add(-int64(len(queued)))
					p.send(ctx, queued)
					continue
				default:
				}
				break
			}
			if last != nil {
				p.send(ctx, last)
			}
			return
		case <-ctx.Done():
			return
		}
	}
}

func (p *lspEventPump) send(ctx context.Context, raw json.RawMessage) {
	if p.conn == nil {
		return
	}
	err := p.conn.Notify(ctx, protocol.NotifyEvent, raw)
	if err == nil {
		return
	}
	// Producers size-check events before queueing, so a frame-size error
	// here is a backstop for an encoding mismatch, not an expected path.
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.ErrFrameTooLarge && p.onOverflow != nil {
		p.onOverflow()
	}
	// Any other error means the connection is closing; StopConn reaps the
	// session when the connection's serve loop exits.
}

// lspStderrRing keeps the most recent bytes of server stderr. It is written
// by the process's stderr copier and read only when building crash detail.
type lspStderrRing struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newLSPStderrRing(maxBytes int) *lspStderrRing {
	return &lspStderrRing{max: maxBytes}
}

// Write never fails so a chatty server cannot break its own stderr pipe.
func (r *lspStderrRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	if n >= r.max {
		r.buf = append(r.buf[:0], p[n-r.max:]...)
		return n, nil
	}
	if over := len(r.buf) + n - r.max; over > 0 {
		r.buf = append(r.buf[:0], r.buf[over:]...)
	}
	r.buf = append(r.buf, p...)
	return n, nil
}

// Tail returns up to n of the most recent bytes.
func (r *lspStderrRing) Tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) <= n {
		return string(r.buf)
	}
	return string(r.buf[len(r.buf)-n:])
}
