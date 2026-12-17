package termservice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
)

// Operational caps and flow-control budgets for workspace terminals.
const (
	DefaultReplayBytes           = 256 * 1024
	DefaultCreditBytes           = 512 * 1024
	DefaultReadChunkBytes        = 32 * 1024
	DefaultOrphanGrace           = 60 * time.Second
	MaxTerminalsPerWorkspace     = 8
	MaxTotalTerminals            = 24
	DefaultMaxExitedPerWorkspace = 8
	MaxWriteBytes                = 64 * 1024
	MaxTitleRunes                = 80
	subDrainTimeout              = 2 * time.Second

	MinRows     = 2
	MaxRows     = 500
	DefaultRows = 24
	MinCols     = 8
	MaxCols     = 1000
	DefaultCols = 80
)

// Sentinel errors returned by Manager methods so daemon handlers can map them
// cleanly to Protocol v2 error codes.
var (
	ErrNotFound         = errors.New("terminal not found")
	ErrLimitReached     = errors.New("terminal limit reached")
	ErrPermissionDenied = errors.New("terminal path outside workspace")
	ErrInvalidArg       = errors.New("invalid terminal argument")
	ErrClosed           = errors.New("terminal manager closed")
	ErrExited           = errors.New("terminal process has exited")
)

// Info is the immutable metadata snapshot for one managed terminal session.
type Info struct {
	ID           string
	WorkspaceKey string
	HostID       string
	Root         string
	Cwd          string
	Title        string
	Shell        string
	Rows         uint16
	Cols         uint16
	PID          int
	Running      bool
	ExitCode     *int
	ExitReason   string
	CreatedAt    time.Time
	ExitedAt     time.Time
}

// CreateSpec configures a new interactive terminal session.
type CreateSpec struct {
	WorkspaceKey string
	HostID       string
	Root         string
	CwdRel       string
	Title        string
	Rows         uint16
	Cols         uint16
	Host         tools.Host
	// ReleaseHost, when non-nil, is called exactly once after the PTY exits and
	// cleanup finishes (e.g. releasing a remote.Pool SSH lease).
	ReleaseHost func()
	// HostDone, when non-nil, closes if the underlying remote transport drops so
	// the terminal reports a "disconnected" exit promptly.
	HostDone    <-chan struct{}
	OwnerConnID string
}

// AttachResult returns the terminal snapshot alongside any buffered scrollback.
type AttachResult struct {
	Info   Info
	Replay []byte
}

// OutputHandler receives raw PTY byte slices for a subscribed terminal.
type OutputHandler func(termID string, data []byte)

// ExitHandler receives the terminal exit notification once a PTY terminates.
type ExitHandler func(info Info)

// ManagerOptions tunes Manager timers and budgets (primarily for fast tests).
type ManagerOptions struct {
	ReplayBytes        int
	CreditBytes        int
	OrphanGrace        time.Duration
	MaxPerWorkspace    int
	MaxTotal           int
	OnTerminalExitHook func(info Info) // optional daemon-level callback (e.g. refresh files)
}

// Manager supervises interactive PTY sessions across all workspaces.
type Manager struct {
	replayBytes     int
	creditBytes     int
	orphanGrace     time.Duration
	maxPerWorkspace int
	maxTotal        int
	onExitHook      func(info Info)

	mu     sync.Mutex
	closed bool
	terms  map[string]*managedTerminal
	wg     sync.WaitGroup
}

// NewManager creates a Manager with sensible production defaults for any zero option.
func NewManager(opts ManagerOptions) *Manager {
	if opts.ReplayBytes <= 0 {
		opts.ReplayBytes = DefaultReplayBytes
	}
	if opts.CreditBytes <= 0 {
		opts.CreditBytes = DefaultCreditBytes
	}
	if opts.OrphanGrace <= 0 {
		opts.OrphanGrace = DefaultOrphanGrace
	}
	if opts.MaxPerWorkspace <= 0 {
		opts.MaxPerWorkspace = MaxTerminalsPerWorkspace
	}
	if opts.MaxTotal <= 0 {
		opts.MaxTotal = MaxTotalTerminals
	}
	return &Manager{
		replayBytes:     opts.ReplayBytes,
		creditBytes:     opts.CreditBytes,
		orphanGrace:     opts.OrphanGrace,
		maxPerWorkspace: opts.MaxPerWorkspace,
		maxTotal:        opts.MaxTotal,
		onExitHook:      opts.OnTerminalExitHook,
		terms:           make(map[string]*managedTerminal),
	}
}

type termSub struct {
	id     string
	connID string
	onOut  OutputHandler
	onExit ExitHandler
	termID string
	mu     sync.Mutex
	cond   *sync.Cond
	queue  [][]byte
	closed bool
	// aborted is set by abort (detach/replacement) so the pump discards any
	// remaining queue and never invokes onOut again, unlike a drain close
	// (PTY exit) which flushes queued output before onExit.
	aborted bool
	doneCh  chan struct{}
	credit  int
}

func newTermSub(id, connID, termID string, initialCredit int, onOut OutputHandler, onExit ExitHandler) *termSub {
	s := &termSub{
		id:     id,
		connID: connID,
		termID: termID,
		onOut:  onOut,
		onExit: onExit,
		credit: initialCredit,
		doneCh: make(chan struct{}),
	}
	s.cond = sync.NewCond(&s.mu)
	go s.pump()
	return s
}

func (s *termSub) enqueue(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	s.mu.Lock()
	if !s.closed {
		s.queue = append(s.queue, chunk)
		s.cond.Signal()
	}
	s.mu.Unlock()
}

// close marks the subscriber closed while letting the pump flush whatever is
// already queued. Used only on PTY exit so the final output precedes onExit.
func (s *termSub) close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		s.cond.Broadcast()
	}
	s.mu.Unlock()
}

// abort closes the subscriber and discards its pending queue without waiting.
// A detached or replaced subscriber must not keep delivering stale output: a
// replacement Attach already returned a replay snapshot covering those bytes,
// so flushing them would duplicate output on the client.
func (s *termSub) abort() {
	s.mu.Lock()
	s.closed = true
	s.aborted = true
	clear(s.queue)
	s.queue = nil
	s.cond.Broadcast()
	s.mu.Unlock()
}

// closeImmediate aborts the subscriber and waits (bounded by subDrainTimeout)
// for its pump to exit so no onOut call races the caller's next action.
func (s *termSub) closeImmediate() {
	s.abort()
	waitSubsDone([]*termSub{s}, subDrainTimeout)
}

// waitSubsDone waits for every pump in subs to exit, sharing one deadline so
// detaching many wedged subscribers costs at most timeout in total.
func waitSubsDone(subs []*termSub, timeout time.Duration) {
	if len(subs) == 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for _, sub := range subs {
		select {
		case <-sub.doneCh:
		case <-timer.C:
			slog.Debug("termservice: timed out waiting for aborted subscriber", "termId", sub.termID, "subId", sub.id)
			return
		}
	}
}

func (s *termSub) pump() {
	defer close(s.doneCh)
	for {
		s.mu.Lock()
		for len(s.queue) == 0 && !s.closed {
			s.cond.Wait()
		}
		if s.aborted || (len(s.queue) == 0 && s.closed) {
			s.mu.Unlock()
			return
		}
		// Coalesce queued chunks up to DefaultReadChunkBytes while keeping
		// first-chunk interactive echo latency at zero.
		var batch []byte
		if len(s.queue) == 1 {
			batch = s.queue[0]
			s.queue = s.queue[:0]
		} else {
			total := 0
			take := 0
			for take < len(s.queue) {
				n := len(s.queue[take])
				if take > 0 && total+n > DefaultReadChunkBytes {
					break
				}
				total += n
				take++
			}
			batch = make([]byte, 0, total)
			for i := 0; i < take; i++ {
				batch = append(batch, s.queue[i]...)
			}
			remaining := copy(s.queue, s.queue[take:])
			clear(s.queue[remaining:])
			s.queue = s.queue[:remaining]
		}
		s.mu.Unlock()

		if s.onOut != nil && len(batch) > 0 && !s.isAborted() {
			s.onOut(s.termID, batch)
		}
	}
}

func (s *termSub) isAborted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aborted
}

type managedTerminal struct {
	mgr         *Manager
	id          string
	wsKey       string
	hostID      string
	root        string
	cwd         string
	shell       string
	createdAt   time.Time
	pty         tools.PTYProcess
	releaseOnce sync.Once
	releaseHost func()
	hostDone    <-chan struct{}

	mu          sync.Mutex
	creditCond  *sync.Cond
	title       string
	rows        uint16
	cols        uint16
	pid         int
	running     bool
	closing     bool
	killed      bool
	exitCode    *int
	exitReason  string
	exitedAt    time.Time
	ring        *byteRing
	subs        map[string]*termSub
	owners      map[string]struct{}
	orphanTimer *time.Timer
	orphanGen   uint64
	writeMu     sync.Mutex
}

// Create validates spec, starts a new PTY process on spec.Host, and registers
// it under spec.WorkspaceKey. On failure, spec.ReleaseHost is invoked.
func (m *Manager) Create(ctx context.Context, spec CreateSpec) (Info, error) {
	release := func() {
		if spec.ReleaseHost != nil {
			spec.ReleaseHost()
		}
	}
	if spec.Host == nil || strings.TrimSpace(spec.WorkspaceKey) == "" || strings.TrimSpace(spec.Root) == "" {
		release()
		return Info{}, fmt.Errorf("%w: workspace root and host are required", ErrInvalidArg)
	}

	// Enforce caps before spawning subprocesses.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		release()
		return Info{}, ErrClosed
	}
	wsRunning := 0
	totalRunning := 0
	for _, t := range m.terms {
		t.mu.Lock()
		isRunning := t.running
		t.mu.Unlock()
		if !isRunning {
			continue
		}
		totalRunning++
		if t.wsKey == spec.WorkspaceKey {
			wsRunning++
		}
	}
	if wsRunning >= m.maxPerWorkspace || totalRunning >= m.maxTotal {
		m.mu.Unlock()
		release()
		return Info{}, fmt.Errorf("%w (workspace %d/%d, total %d/%d)", ErrLimitReached, wsRunning, m.maxPerWorkspace, totalRunning, m.maxTotal)
	}
	m.mu.Unlock()

	hostInfo, err := spec.Host.Info(ctx)
	if err != nil {
		release()
		return Info{}, fmt.Errorf("terminal host info: %w", err)
	}
	isWindows := strings.EqualFold(hostInfo.OS, "windows")

	cwdAbs, cwdRel, err := resolveConfinedCwd(spec.Host, spec.Root, spec.CwdRel, isWindows)
	if err != nil {
		release()
		return Info{}, err
	}

	baseEnv, err := spec.Host.Env(ctx)
	if err != nil {
		release()
		return Info{}, fmt.Errorf("terminal host env: %w", err)
	}
	shellPath, shellArgs, defaultTitle := resolveInteractiveShell(spec.Host, hostInfo, baseEnv)
	env := buildTerminalEnv(baseEnv, shellPath, isWindows)
	title := sanitizeTitle(spec.Title)
	if title == "" {
		title = defaultTitle
	}
	rows := clampRows(spec.Rows)
	cols := clampCols(spec.Cols)

	ptyProc, err := spec.Host.StartPTY(ctx, tools.ProcessSpec{
		Path: shellPath,
		Args: shellArgs,
		Dir:  cwdAbs,
		Env:  env,
		Rows: rows,
		Cols: cols,
	})
	if err != nil {
		release()
		return Info{}, fmt.Errorf("start terminal PTY (%s): %w", shellPath, err)
	}

	termID := newTermID()
	mt := &managedTerminal{
		mgr:         m,
		id:          termID,
		wsKey:       spec.WorkspaceKey,
		hostID:      spec.HostID,
		root:        spec.Root,
		cwd:         cwdRel,
		shell:       defaultTitle,
		createdAt:   time.Now().UTC(),
		pty:         ptyProc,
		releaseHost: spec.ReleaseHost,
		hostDone:    spec.HostDone,
		title:       title,
		rows:        rows,
		cols:        cols,
		pid:         ptyProc.PID(),
		running:     true,
		ring:        newByteRing(m.replayBytes),
		subs:        make(map[string]*termSub),
		owners:      make(map[string]struct{}),
	}
	mt.creditCond = sync.NewCond(&mt.mu)
	if spec.OwnerConnID != "" {
		mt.owners[spec.OwnerConnID] = struct{}{}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = ptyProc.KillGroup()
		_ = ptyProc.Close()
		_ = ptyProc.Wait()
		mt.releaseHostOnce()
		return Info{}, ErrClosed
	}
	// Re-check caps under lock to eliminate TOCTOU on concurrent Create calls.
	wsRunning, totalRunning = 0, 0
	for _, t := range m.terms {
		t.mu.Lock()
		isRunning := t.running
		t.mu.Unlock()
		if !isRunning {
			continue
		}
		totalRunning++
		if t.wsKey == spec.WorkspaceKey {
			wsRunning++
		}
	}
	if wsRunning >= m.maxPerWorkspace || totalRunning >= m.maxTotal {
		m.mu.Unlock()
		_ = ptyProc.KillGroup()
		_ = ptyProc.Close()
		_ = ptyProc.Wait()
		mt.releaseHostOnce()
		return Info{}, fmt.Errorf("%w (workspace %d/%d, total %d/%d)", ErrLimitReached, wsRunning, m.maxPerWorkspace, totalRunning, m.maxTotal)
	}
	m.terms[termID] = mt
	m.wg.Add(1)
	m.mu.Unlock()

	go mt.run()
	return mt.info(), nil
}

// List returns all tracked terminals for wsKey sorted oldest-first.
func (m *Manager) List(wsKey string) []Info {
	m.mu.Lock()
	var list []*managedTerminal
	for _, t := range m.terms {
		if t.wsKey == wsKey {
			list = append(list, t)
		}
	}
	m.mu.Unlock()

	out := make([]Info, 0, len(list))
	for _, t := range list {
		out = append(out, t.info())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Attach subscribes a client to termID, returning its current Info and an exact
// replay snapshot of buffered output with zero gap or overlap against live events.
func (m *Manager) Attach(wsKey, termID, connID, subID string, rows, cols uint16, onOut OutputHandler, onExit ExitHandler) (AttachResult, error) {
	t, err := m.lookup(wsKey, termID)
	if err != nil {
		return AttachResult{}, err
	}
	if strings.TrimSpace(subID) == "" {
		return AttachResult{}, fmt.Errorf("%w: subscriber id required", ErrInvalidArg)
	}

	var prevSub *termSub
	t.mu.Lock()
	if t.orphanTimer != nil {
		t.orphanTimer.Stop()
		t.orphanTimer = nil
		t.orphanGen++
	}
	if connID != "" {
		t.owners[connID] = struct{}{}
	}
	replay := t.ring.Snapshot()
	if t.running && !t.closing {
		if existing, ok := t.subs[subID]; ok {
			prevSub = existing
		}
		t.subs[subID] = newTermSub(subID, connID, t.id, m.creditBytes, onOut, onExit)
		t.creditCond.Broadcast()
	}
	info := t.infoLocked()
	if t.closing {
		info.Running = false
	}
	t.mu.Unlock()

	if prevSub != nil {
		prevSub.closeImmediate()
	}
	if rows > 0 && cols > 0 && info.Running {
		if rErr := m.Resize(wsKey, termID, rows, cols); rErr == nil {
			info = t.info()
		}
	}
	return AttachResult{Info: info, Replay: replay}, nil
}

// Detach removes a single subscriber from termID.
func (m *Manager) Detach(wsKey, termID, subID string) error {
	t, err := m.lookup(wsKey, termID)
	if err != nil {
		return err
	}
	t.mu.Lock()
	sub := t.subs[subID]
	delete(t.subs, subID)
	t.creditCond.Broadcast()
	t.mu.Unlock()
	if sub != nil {
		sub.closeImmediate()
	}
	return nil
}

// DetachConn detaches every terminal subscription belonging to connID and
// schedules an orphan-grace reap timer for any running terminal owned solely by
// disconnected connections.
func (m *Manager) DetachConn(connID string) {
	if connID == "" {
		return
	}
	m.mu.Lock()
	terms := make([]*managedTerminal, 0, len(m.terms))
	for _, t := range m.terms {
		terms = append(terms, t)
	}
	m.mu.Unlock()

	var aborted []*termSub
	for _, t := range terms {
		var toClose []*termSub
		evictExited := false
		t.mu.Lock()
		for subID, sub := range t.subs {
			if sub.connID == connID {
				delete(t.subs, subID)
				toClose = append(toClose, sub)
			}
		}
		_, wasOwner := t.owners[connID]
		delete(t.owners, connID)
		t.creditCond.Broadcast()
		if t.running && !t.closing && wasOwner && len(t.owners) == 0 && len(t.subs) == 0 && t.orphanTimer == nil {
			t.orphanGen++
			gen := t.orphanGen
			t.orphanTimer = time.AfterFunc(m.orphanGrace, func() {
				m.reapOrphan(t, gen)
			})
		} else if !t.running && wasOwner && len(t.owners) == 0 && len(t.subs) == 0 {
			evictExited = true
		}
		t.mu.Unlock()
		for _, sub := range toClose {
			sub.abort()
		}
		aborted = append(aborted, toClose...)
		if evictExited {
			m.deleteIfExited(t.id)
		}
	}
	waitSubsDone(aborted, subDrainTimeout)
}

func (m *Manager) reapOrphan(t *managedTerminal, gen uint64) {
	t.mu.Lock()
	if t.orphanGen != gen || !t.running || t.closing || len(t.subs) > 0 || len(t.owners) > 0 {
		if t.orphanGen == gen {
			t.orphanTimer = nil
		}
		t.mu.Unlock()
		return
	}
	t.orphanTimer = nil
	t.orphanGen++
	t.closing = true
	t.killed = true
	if t.exitReason == "" {
		t.exitReason = "killed"
	}
	t.creditCond.Broadcast()
	t.mu.Unlock()
	m.deleteTerminal(t.id)
	_ = m.killTerminal(t, "killed")
}

// KillConn immediately terminates and removes every terminal owned by connID
// (called on graceful desktop app shutdown).
func (m *Manager) KillConn(connID string) {
	if connID == "" {
		return
	}
	m.mu.Lock()
	var victims []*managedTerminal
	for _, t := range m.terms {
		t.mu.Lock()
		_, isOwner := t.owners[connID]
		delete(t.owners, connID)
		noOtherOwners := len(t.owners) == 0
		t.mu.Unlock()
		if isOwner && noOtherOwners {
			victims = append(victims, t)
		}
	}
	m.mu.Unlock()

	for _, t := range victims {
		m.deleteTerminal(t.id)
		_ = m.killTerminal(t, "killed")
	}
}

// KillWorkspace terminates and removes all terminals associated with wsKey.
func (m *Manager) KillWorkspace(wsKey string) {
	m.killMatching(func(t *managedTerminal) bool { return t.wsKey == wsKey })
}

// KillHost terminates and removes every terminal running on remote hostID.
// The daemon calls it when a host profile is removed or its SSH endpoint
// changes, so PTYs bound to the old transport cannot outlive the profile.
// An empty hostID (the local machine) is ignored rather than killing every
// local terminal.
func (m *Manager) KillHost(hostID string) {
	if strings.TrimSpace(hostID) == "" {
		return
	}
	m.killMatching(func(t *managedTerminal) bool { return t.hostID == hostID })
}

// killMatching removes every terminal accepted by match from the registry and
// then kills each one outside m.mu, since killing touches the PTY.
func (m *Manager) killMatching(match func(t *managedTerminal) bool) {
	m.mu.Lock()
	var victims []*managedTerminal
	for id, t := range m.terms {
		if match(t) {
			victims = append(victims, t)
			delete(m.terms, id)
		}
	}
	m.mu.Unlock()

	for _, t := range victims {
		// A KillGroup failure means the group already exited; the reader
		// goroutine still records the exit and releases the host lease.
		_ = m.killTerminal(t, "killed")
	}
}

// HasTerminal reports whether termID is currently registered under wsKey.
// The daemon uses it as a hot-path check on terminal/write and terminal/ack to
// avoid re-reading projects.json or remote host settings on every keystroke.
func (m *Manager) HasTerminal(wsKey, termID string) bool {
	if m == nil || termID == "" {
		return false
	}
	m.mu.Lock()
	t, ok := m.terms[termID]
	m.mu.Unlock()
	return ok && t.wsKey == wsKey
}

// Write forwards raw input bytes to termID's PTY master.
func (m *Manager) Write(wsKey, termID string, data []byte) error {
	if len(data) > MaxWriteBytes {
		return fmt.Errorf("%w: input exceeds %d bytes", ErrInvalidArg, MaxWriteBytes)
	}
	t, err := m.lookup(wsKey, termID)
	if err != nil {
		return err
	}
	t.mu.Lock()
	running := t.running
	t.mu.Unlock()
	if !running {
		return ErrExited
	}
	if len(data) == 0 {
		return nil
	}
	t.writeMu.Lock()
	_, wErr := t.pty.Write(data)
	t.writeMu.Unlock()
	if wErr != nil {
		return fmt.Errorf("terminal write: %w", wErr)
	}
	return nil
}

// Resize updates the PTY window dimensions when supported by the host PTY.
func (m *Manager) Resize(wsKey, termID string, rows, cols uint16) error {
	t, err := m.lookup(wsKey, termID)
	if err != nil {
		return err
	}
	clampedRows := clampRows(rows)
	clampedCols := clampCols(cols)

	t.mu.Lock()
	if !t.running {
		t.mu.Unlock()
		return ErrExited
	}
	if t.rows == clampedRows && t.cols == clampedCols {
		t.mu.Unlock()
		return nil
	}
	t.rows = clampedRows
	t.cols = clampedCols
	t.mu.Unlock()

	if resizer, ok := t.pty.(tools.PTYResizer); ok {
		if err := resizer.Resize(clampedRows, clampedCols); err != nil {
			return fmt.Errorf("terminal resize: %w", err)
		}
	}
	return nil
}

// Rename updates the user-visible label of termID.
func (m *Manager) Rename(wsKey, termID, title string) (Info, error) {
	clean := sanitizeTitle(title)
	if clean == "" {
		return Info{}, fmt.Errorf("%w: title is required", ErrInvalidArg)
	}
	t, err := m.lookup(wsKey, termID)
	if err != nil {
		return Info{}, err
	}
	t.mu.Lock()
	t.title = clean
	info := t.infoLocked()
	t.mu.Unlock()
	return info, nil
}

// Ack credits n consumed bytes back to subID's flow-control window.
func (m *Manager) Ack(wsKey, termID, subID string, n int) error {
	if n <= 0 {
		return nil
	}
	t, err := m.lookup(wsKey, termID)
	if err != nil {
		return err
	}
	t.mu.Lock()
	if sub, ok := t.subs[subID]; ok {
		maxCredit := 2 * m.creditBytes
		if n >= maxCredit-sub.credit {
			sub.credit = maxCredit
		} else {
			sub.credit += n
		}
		t.creditCond.Broadcast()
	}
	t.mu.Unlock()
	return nil
}

// Kill terminates termID's process group and removes the terminal entry.
func (m *Manager) Kill(wsKey, termID string) error {
	t, err := m.lookup(wsKey, termID)
	if err != nil {
		return err
	}
	m.deleteTerminal(termID)
	return m.killTerminal(t, "killed")
}

// ActiveCount reports how many terminal PTYs are currently running.
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.terms {
		t.mu.Lock()
		if t.running && !t.closing {
			n++
		}
		t.mu.Unlock()
	}
	return n
}

// Close kills every running terminal and waits for all background reader
// goroutines to release their host leases and file descriptors.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	terms := make([]*managedTerminal, 0, len(m.terms))
	for id, t := range m.terms {
		terms = append(terms, t)
		delete(m.terms, id)
	}
	m.mu.Unlock()

	for _, t := range terms {
		_ = m.killTerminal(t, "killed")
	}
	m.wg.Wait()
	return nil
}

func (m *Manager) lookup(wsKey, termID string) (*managedTerminal, error) {
	m.mu.Lock()
	t := m.terms[termID]
	m.mu.Unlock()
	if t == nil || (wsKey != "" && t.wsKey != wsKey) {
		return nil, ErrNotFound
	}
	return t, nil
}

func (m *Manager) deleteTerminal(termID string) {
	m.mu.Lock()
	delete(m.terms, termID)
	m.mu.Unlock()
}

func (m *Manager) deleteIfExited(termID string) {
	m.mu.Lock()
	if t, ok := m.terms[termID]; ok {
		t.mu.Lock()
		running := t.running
		t.mu.Unlock()
		if !running {
			delete(m.terms, termID)
		}
	}
	m.mu.Unlock()
}

func (m *Manager) killTerminal(t *managedTerminal, reason string) error {
	t.mu.Lock()
	if t.orphanTimer != nil {
		t.orphanTimer.Stop()
		t.orphanTimer = nil
		t.orphanGen++
	}
	alreadyStopped := !t.running
	t.closing = true
	t.killed = true
	if t.exitReason == "" {
		t.exitReason = reason
	}
	t.creditCond.Broadcast()
	t.mu.Unlock()

	if alreadyStopped {
		return nil
	}
	killErr := t.pty.KillGroup()
	_ = t.pty.Close()
	return killErr
}

func (t *managedTerminal) releaseHostOnce() {
	t.releaseOnce.Do(func() {
		if t.releaseHost != nil {
			t.releaseHost()
		}
	})
}

func (t *managedTerminal) info() Info {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.infoLocked()
}

func (t *managedTerminal) infoLocked() Info {
	var codeCopy *int
	if t.exitCode != nil {
		v := *t.exitCode
		codeCopy = &v
	}
	return Info{
		ID:           t.id,
		WorkspaceKey: t.wsKey,
		HostID:       t.hostID,
		Root:         t.root,
		Cwd:          t.cwd,
		Title:        t.title,
		Shell:        t.shell,
		Rows:         t.rows,
		Cols:         t.cols,
		PID:          t.pid,
		Running:      t.running,
		ExitCode:     codeCopy,
		ExitReason:   t.exitReason,
		CreatedAt:    t.createdAt,
		ExitedAt:     t.exitedAt,
	}
}

func (t *managedTerminal) run() {
	defer t.mgr.wg.Done()
	defer t.releaseHostOnce()

	stopWatch := make(chan struct{})
	if t.hostDone != nil {
		go func() {
			select {
			case <-t.hostDone:
				t.mu.Lock()
				if t.running && t.exitReason == "" {
					t.exitReason = "disconnected"
				}
				t.closing = true
				t.creditCond.Broadcast()
				t.mu.Unlock()
				_ = t.pty.Close()
			case <-stopWatch:
			}
		}()
	}

	buf := make([]byte, DefaultReadChunkBytes)
	for {
		// Apply credit-based backpressure while at least one subscriber is attached.
		t.mu.Lock()
		for !t.closing && len(t.subs) > 0 && t.anySubExhaustedLocked() {
			t.creditCond.Wait()
		}
		closing := t.closing
		t.mu.Unlock()
		if closing {
			break
		}

		n, err := t.pty.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			t.dispatchOutput(chunk)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				slog.Debug("termservice: pty read ended", "termId", t.id, "error", err)
			}
			break
		}
	}

	close(stopWatch)
	waitErr := t.pty.Wait()
	_ = t.pty.Close()

	code := t.pty.ExitCode()
	if waitErr != nil {
		if ec, ok := tools.ExitStatus(waitErr); ok {
			code = ec
		} else if code == 0 {
			code = -1
		}
	}

	t.mu.Lock()
	if t.orphanTimer != nil {
		t.orphanTimer.Stop()
		t.orphanTimer = nil
		t.orphanGen++
	}
	t.running = false
	t.exitCode = &code
	if t.exitReason == "" {
		if t.hostDone != nil {
			select {
			case <-t.hostDone:
				t.exitReason = "disconnected"
			default:
			}
		}
		if t.exitReason == "" {
			t.exitReason = "exited"
		}
	}
	t.exitedAt = time.Now().UTC()
	killed := t.killed
	info := t.infoLocked()
	subs := make([]*termSub, 0, len(t.subs))
	for id, sub := range t.subs {
		subs = append(subs, sub)
		delete(t.subs, id)
	}
	t.creditCond.Broadcast()
	t.mu.Unlock()

	if killed {
		t.mgr.deleteIfExited(t.id)
	} else {
		t.mgr.pruneExitedWorkspace(t.wsKey)
	}

	// Drain every subscriber's output queue before firing onExit so the final
	// prompt/exit text is never delivered after the exit banner, bounded so a
	// wedged client cannot stall exit notification for healthy subscribers or
	// prevent host lease release.
	drainTimer := time.NewTimer(subDrainTimeout)
	defer drainTimer.Stop()
	for _, sub := range subs {
		sub.close()
		if !drainTimer.Stop() {
			select {
			case <-drainTimer.C:
			default:
			}
		}
		drainTimer.Reset(subDrainTimeout)
		select {
		case <-sub.doneCh:
		case <-drainTimer.C:
			slog.Debug("termservice: timed out draining terminal subscriber", "termId", t.id, "subId", sub.id)
		}
		if sub.onExit != nil {
			sub.onExit(info)
		}
	}
	if t.mgr.onExitHook != nil {
		t.mgr.onExitHook(info)
	}
}

func (m *Manager) pruneExitedWorkspace(wsKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type exitedItem struct {
		id       string
		exitedAt time.Time
	}
	var exited []exitedItem
	for id, t := range m.terms {
		if t.wsKey != wsKey {
			continue
		}
		t.mu.Lock()
		isExitedIdle := !t.running && len(t.subs) == 0
		at := t.exitedAt
		t.mu.Unlock()
		if isExitedIdle {
			exited = append(exited, exitedItem{id: id, exitedAt: at})
		}
	}
	if len(exited) <= DefaultMaxExitedPerWorkspace {
		return
	}
	sort.Slice(exited, func(i, j int) bool {
		if !exited[i].exitedAt.Equal(exited[j].exitedAt) {
			return exited[i].exitedAt.Before(exited[j].exitedAt)
		}
		return exited[i].id < exited[j].id
	})
	drop := len(exited) - DefaultMaxExitedPerWorkspace
	for i := 0; i < drop; i++ {
		delete(m.terms, exited[i].id)
	}
}

func (t *managedTerminal) anySubExhaustedLocked() bool {
	for _, sub := range t.subs {
		if sub.credit <= 0 {
			return true
		}
	}
	return false
}

func (t *managedTerminal) dispatchOutput(chunk []byte) {
	t.mu.Lock()
	t.ring.Write(chunk)
	for _, sub := range t.subs {
		sub.credit -= len(chunk)
		sub.enqueue(chunk)
	}
	t.mu.Unlock()
}

func resolveConfinedCwd(host tools.Host, root, cwdRel string, isWindows bool) (absPath, cleanRel string, err error) {
	cleanRel, err = cleanRelSubdir(cwdRel)
	if err != nil {
		return "", "", err
	}

	canonRoot := cleanHostPath(root, isWindows)
	if resolved, eErr := host.EvalSymlinks(root); eErr == nil && strings.TrimSpace(resolved) != "" {
		canonRoot = cleanHostPath(resolved, isWindows)
	}

	if cleanRel == "" {
		return canonRoot, "", nil
	}

	candidate := joinHostPath(canonRoot, cleanRel, isWindows)
	resolved, err := host.EvalSymlinks(candidate)
	if err != nil {
		return "", "", fmt.Errorf("%w: cwd %q: %v", ErrPermissionDenied, cleanRel, err)
	}
	resolved = cleanHostPath(resolved, isWindows)
	if !isWithinRoot(canonRoot, resolved, isWindows) {
		return "", "", fmt.Errorf("%w: cwd %q resolves outside workspace root", ErrPermissionDenied, cleanRel)
	}
	fi, err := host.Stat(resolved)
	if err != nil {
		return "", "", fmt.Errorf("%w: stat cwd %q: %v", ErrInvalidArg, cleanRel, err)
	}
	if !fi.IsDir() {
		return "", "", fmt.Errorf("%w: cwd %q is not a directory", ErrInvalidArg, cleanRel)
	}
	return resolved, cleanRel, nil
}

func cleanRelSubdir(raw string) (string, error) {
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", fmt.Errorf("%w: cwd contains control characters", ErrInvalidArg)
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		return "", nil
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") || strings.HasPrefix(trimmed, "~") {
		return "", fmt.Errorf("%w: cwd must be workspace-relative", ErrPermissionDenied)
	}
	if len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return "", fmt.Errorf("%w: drive-qualified cwd is not allowed", ErrPermissionDenied)
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	parts := strings.Split(norm, "/")
	clean := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", fmt.Errorf("%w: parent traversal in cwd", ErrPermissionDenied)
		}
		clean = append(clean, seg)
	}
	return strings.Join(clean, "/"), nil
}

func cleanHostPath(p string, isWindows bool) string {
	if isWindows {
		return filepath.Clean(p)
	}
	return path.Clean(p)
}

func joinHostPath(root, rel string, isWindows bool) string {
	if isWindows {
		return filepath.Join(root, filepath.FromSlash(rel))
	}
	return path.Join(root, rel)
}

func isWithinRoot(root, target string, isWindows bool) bool {
	if isWindows {
		r := strings.ToLower(strings.TrimRight(root, `\/`))
		t := strings.ToLower(strings.TrimRight(target, `\/`))
		if r == t {
			return true
		}
		return strings.HasPrefix(t, r+`\`) || strings.HasPrefix(t, r+`/`)
	}
	r := strings.TrimRight(root, "/")
	if r == "" {
		r = "/"
	}
	if target == r {
		return true
	}
	if r == "/" {
		return strings.HasPrefix(target, "/")
	}
	return strings.HasPrefix(target, r+"/")
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func buildTerminalEnv(base []string, shellPath string, isWindows bool) []string {
	overrides := map[string]string{
		"TERM":         "xterm-256color",
		"COLORTERM":    "truecolor",
		"TERM_PROGRAM": "Sagittarius",
	}
	overrideOrder := []string{"TERM", "COLORTERM", "TERM_PROGRAM"}
	if !isWindows && strings.TrimSpace(shellPath) != "" {
		overrides["SHELL"] = shellPath
		overrideOrder = append(overrideOrder, "SHELL")
	}
	out := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]bool, len(overrides))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if upper == "NO_COLOR" {
			continue
		}
		if val, replace := overrides[k]; replace {
			if !seen[k] {
				out = append(out, k+"="+val)
				seen[k] = true
			}
			continue
		}
		out = append(out, entry)
	}
	for _, k := range overrideOrder {
		if !seen[k] {
			out = append(out, k+"="+overrides[k])
		}
	}
	return out
}

func isNonInteractiveShell(shellPath string) bool {
	base := strings.ToLower(path.Base(strings.TrimSpace(shellPath)))
	return base == "nologin" || base == "false"
}

func lookupEnvValue(env []string, key string) string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func resolveInteractiveShell(host tools.Host, info tools.HostInfo, env []string) (shellPath string, args []string, title string) {
	if strings.EqualFold(info.OS, "windows") {
		for _, candidate := range []string{"pwsh", "powershell"} {
			if p, err := host.LookPath(env, candidate); err == nil && p != "" {
				return p, []string{"-NoLogo"}, candidate
			}
		}
		return "powershell.exe", []string{"-NoLogo"}, "powershell"
	}

	candidates := make([]string, 0, 6)
	addCandidate := func(c string) {
		c = strings.TrimSpace(c)
		if c == "" || isNonInteractiveShell(c) || slices.Contains(candidates, c) {
			return
		}
		candidates = append(candidates, c)
	}
	addCandidate(info.Shell)
	addCandidate(lookupEnvValue(env, "SHELL"))
	if strings.EqualFold(info.OS, "darwin") {
		addCandidate("/bin/zsh")
		addCandidate("/bin/bash")
		addCandidate("/bin/sh")
	} else {
		addCandidate("/bin/bash")
		addCandidate("/bin/zsh")
		addCandidate("/bin/sh")
	}

	// Probe via host.LookPath rather than host.Stat: on remote SSH/IAP and
	// local sudo -u workspaces, host.Stat is *os.Root-confined to the workspace
	// directory and rejects /bin/bash or /bin/zsh, whereas host.LookPath checks
	// host executable paths outside the workspace root.
	chosen := ""
	for _, c := range candidates {
		if p, err := host.LookPath(env, c); err == nil && p != "" {
			chosen = p
			break
		}
		if strings.HasPrefix(c, "/") {
			if fi, err := host.Stat(c); err == nil && !fi.IsDir() {
				chosen = c
				break
			}
		}
	}
	if chosen == "" {
		if p, err := host.LookPath(env, "sh"); err == nil && p != "" {
			chosen = p
		} else {
			chosen = "/bin/sh"
		}
	}

	base := path.Base(chosen)
	if slices.Contains([]string{"zsh", "bash", "fish", "ksh"}, base) {
		return chosen, []string{"-l"}, base
	}
	return chosen, nil, base
}

func sanitizeTitle(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if count >= MaxTitleRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

func clampRows(v uint16) uint16 {
	if v == 0 {
		return DefaultRows
	}
	if v < MinRows {
		return MinRows
	}
	if v > MaxRows {
		return MaxRows
	}
	return v
}

func clampCols(v uint16) uint16 {
	if v == 0 {
		return DefaultCols
	}
	if v < MinCols {
		return MinCols
	}
	if v > MaxCols {
		return MaxCols
	}
	return v
}

func newTermID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "term_" + hex.EncodeToString(b[:])
}
