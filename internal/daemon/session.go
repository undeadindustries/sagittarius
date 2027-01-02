package daemon

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	// subscriberDrainTimeout bounds how long Close waits for each attached
	// client to receive the final session_closed event.
	subscriberDrainTimeout = time.Second
	// defaultTemporaryOrphanGrace is how long a temporary session survives
	// with zero attached subscribers before the daemon closes and deletes it.
	// Short enough to reap crashed clients; long enough to survive a bridge
	// reconnect blip.
	defaultTemporaryOrphanGrace = 2 * time.Minute
	// remotePromptReconnectTimeout bounds how long a turn waits to re-establish
	// a dropped SSH connection before reporting the endpoint as unreachable.
	remotePromptReconnectTimeout = 15 * time.Second
)

// remoteConnector abstracts the remote SSH link check required before starting
// a turn on a remote workspace session.
type remoteConnector interface {
	EnsureConnected(ctx context.Context) error
}

type pendingInteraction struct {
	payload      protocol.InteractionPayload
	confirmReply chan ui.ConfirmDecision
	askReply     chan ui.AskAnswer
	timer        *time.Timer
	stopCancel   func() bool
	resolved     bool
}

type managedSession struct {
	id             string
	eng            *engine.Session
	app            *agent.App
	team           *teamCoordinator
	gchat          *googleChatSupervisor
	logger         *slog.Logger
	ctx            context.Context
	cancel         context.CancelFunc
	confirmTimeout time.Duration
	orphanGrace    time.Duration
	subQueueCap    int
	coalesceWindow time.Duration
	beforeTurnHook func(sessionID string)
	onSessionDead  func(sessionID string)
	onTurnEnd      func()
	onDiskMutation func(ms *managedSession, snapRoot string, relPaths []string)
	allowNewTurn   func() error
	turnStartRLock func() func()
	warmupDone     chan struct{}

	// opMu serializes App-level mutations (RebuildRunner, InvokeOperation) and
	// turn starts per session so a rebuild never swaps the runner under a turn
	// that is starting, while keeping ms.mu non-blocking for event streaming.
	opMu sync.Mutex
	// builtGlobalVer and builtProjectVer record the settings versions the
	// runner was last built from (guarded by opMu) so duplicate store change
	// events skip redundant rebuilds. Only paths that actually Refresh and
	// rebuild may advance them; see withIdleOp.
	builtGlobalVer  uint64
	builtProjectVer uint64

	// lastActive is the UnixNano time of the most recent emitted event, used to
	// pick a deterministic "latest" live session per root.
	lastActive atomic.Int64

	// transcripts caches the JSONL-built scrollback keyed by file stat, so
	// session/snapshot and session/history on an idle chat skip re-parsing.
	transcripts transcriptCache

	mu                   sync.Mutex
	closed               bool
	testElevatedApproval bool
	ring                 *eventRing
	subSeq               atomic.Uint64
	subs                 map[uint64]*subscriber
	connSubs             map[*jsonrpc.Conn]uint64
	interactions         map[string]*pendingInteraction
	pending              []pendingEntry
	activeTurnID         string
	activeTurnStartedAt  time.Time
	activeTools          map[string]activeToolSnapshot
	turnCancel           context.CancelFunc
	turnIdleCh           chan struct{}
	opSeq                atomic.Uint64
	opCancels            map[uint64]context.CancelFunc
	rebuildPending       bool
	// pendingMCPReload is an MCP reload staged (after OAuth sign-in or a
	// cross-session MCP reload/mutation) while a turn was running, because
	// swapping the tool registry mid-turn is unsafe. The supervised-turn
	// teardown runs it under opMu; nil means none is staged.
	pendingMCPReload       func(context.Context) (string, error)
	pendingMCPReloadReason string
	bgWG                   sync.WaitGroup
	leasedRoot             string
	hostStateVal           string
	remoteConn             remoteConnector
	remoteHostLabel        string
	runAsUser              string
	sideQuestion           bool
	parentSessionID        string
	branchedFromPreview    string
	branchedDuringTurn     bool
	orphanTimer            *time.Timer
	changesTimer           *time.Timer
}

type sessionParams struct {
	// handleID is the daemon handle clients address; empty means
	// eng.SessionID. See openManagedSession for when they differ.
	handleID        string
	eng             *engine.Session
	app             *agent.App
	team            *teamCoordinator
	gchat           *googleChatSupervisor
	leasedRoot      string
	hostState       string
	remoteConn      remoteConnector
	remoteHostLabel string
	runAsUser       string
	parentCtx       context.Context
	logger          *slog.Logger
	ringMaxEvents   int
	ringMaxBytes    int
	subQueueCap     int
	coalesceWindow  time.Duration
	confirmTimeout  time.Duration
	orphanGrace     time.Duration
	beforeTurnHook  func(sessionID string)
	onSessionDead   func(sessionID string)
	onTurnEnd       func()
	onDiskMutation  func(ms *managedSession, snapRoot string, relPaths []string)
	allowNewTurn    func() error
	turnStartRLock  func() func()
}

func newManagedSession(p sessionParams) *managedSession {
	ctx, cancel := context.WithCancel(p.parentCtx)
	var timeout time.Duration
	if p.confirmTimeout > 0 {
		timeout = p.confirmTimeout
	}
	orphanGrace := p.orphanGrace
	if orphanGrace <= 0 {
		orphanGrace = defaultTemporaryOrphanGrace
	}
	handleID := p.handleID
	if handleID == "" {
		handleID = p.eng.SessionID
	}
	ms := &managedSession{
		id:              handleID,
		eng:             p.eng,
		app:             p.app,
		team:            p.team,
		gchat:           p.gchat,
		logger:          p.logger,
		ctx:             ctx,
		cancel:          cancel,
		confirmTimeout:  timeout,
		orphanGrace:     orphanGrace,
		subQueueCap:     p.subQueueCap,
		coalesceWindow:  p.coalesceWindow,
		beforeTurnHook:  p.beforeTurnHook,
		onSessionDead:   p.onSessionDead,
		onTurnEnd:       p.onTurnEnd,
		onDiskMutation:  p.onDiskMutation,
		allowNewTurn:    p.allowNewTurn,
		turnStartRLock:  p.turnStartRLock,
		ring:            newEventRing(p.ringMaxEvents, p.ringMaxBytes),
		subs:            make(map[uint64]*subscriber),
		connSubs:        make(map[*jsonrpc.Conn]uint64),
		interactions:    make(map[string]*pendingInteraction),
		opCancels:       make(map[uint64]context.CancelFunc),
		leasedRoot:      p.leasedRoot,
		hostStateVal:    p.hostState,
		remoteConn:      p.remoteConn,
		remoteHostLabel: p.remoteHostLabel,
		runAsUser:       p.runAsUser,
	}
	if p.eng != nil {
		ms.sideQuestion = p.eng.SideQuestion
		ms.parentSessionID = p.eng.ParentSessionID
		ms.branchedFromPreview = p.eng.BranchedFromPreview
		ms.branchedDuringTurn = p.eng.BranchedDuringTurn
	}
	if p.eng != nil && p.eng.Docs != nil {
		ms.builtGlobalVer = p.eng.Docs.GlobalVersion()
		ms.builtProjectVer = p.eng.Docs.ProjectVersion()
	}
	ms.lastActive.Store(time.Now().UnixNano())
	if p.eng != nil && p.eng.Docs != nil {
		if proj := p.eng.Docs.ProjectSnapshot(); proj != nil {
			if ignored := config.AuditDisallowedProjectSettings(proj); len(ignored) > 0 {
				ms.emit(protocol.Event{
					Type: protocol.EventInfo,
					Text: fmt.Sprintf("Ignored disallowed global-only project settings (%s).", strings.Join(ignored, ", ")),
				})
			}
		}
	}
	if p.eng != nil && p.eng.Runner != nil {
		if snap := p.eng.Runner.Snapshots(); snap != nil {
			snap.OnChange(ms.scheduleChangesUpdated)
		}
		p.eng.Runner.SetGoalTurnBoundaryHook(ms.flushPendingAtGoalBoundary)
	}
	ms.warmupDone = make(chan struct{})
	if p.eng == nil || p.eng.Warmup == nil {
		close(ms.warmupDone)
	} else {
		warmupFn := p.eng.Warmup
		go func() {
			var closeOnce sync.Once
			markWarm := func() { closeOnce.Do(func() { close(ms.warmupDone) }) }
			defer markWarm()
			warmupFn(ms.ctx)
			markWarm()
			if ms.ctx.Err() != nil {
				return
			}
			ms.mu.Lock()
			closed := ms.closed
			ms.mu.Unlock()
			if !closed {
				ms.emitCurrentStatus()
			}
		}()
	}
	return ms
}

func (ms *managedSession) isWarmingUp() bool {
	if ms == nil || ms.warmupDone == nil {
		return false
	}
	select {
	case <-ms.warmupDone:
		return false
	default:
		return true
	}
}

// waitWarmup blocks until deferred MCP discovery and SessionStart hooks finish
// so turns, settings rebuilds, and MCP/tool listings observe a complete runtime.
// Callers must invoke waitWarmup BEFORE acquiring opMu.
func (ms *managedSession) waitWarmup(ctx context.Context) error {
	if ms == nil || ms.warmupDone == nil {
		return nil
	}
	var msDone <-chan struct{}
	if ms.ctx != nil {
		msDone = ms.ctx.Done()
	}
	var reqDone <-chan struct{}
	if ctx != nil {
		reqDone = ctx.Done()
	}
	select {
	case <-ms.warmupDone:
		return nil
	case <-msDone:
		return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	case <-reqDone:
		return ctx.Err()
	}
}

func (ms *managedSession) liveTitle() string {
	if ms.eng != nil && ms.eng.Runner != nil {
		if s := strings.TrimSpace(ms.eng.Runner.SessionSummary()); s != "" {
			return s
		}
	}
	return "New chat"
}

// recordID returns the session-record ID the runner is currently writing.
// It starts equal to ms.id but diverges once /clear, /chat fork, or /chat
// resume rotates the recorder; ms.id stays the stable daemon handle clients
// address, while recordID names the JSONL file on disk. Falls back to ms.id
// when recording is disabled.
func (ms *managedSession) recordID() string {
	if ms != nil && ms.eng != nil && ms.eng.Runner != nil {
		if id := strings.TrimSpace(ms.eng.Runner.CurrentSessionID()); id != "" {
			return id
		}
	}
	return ms.id
}

func (ms *managedSession) workspaceKey() string {
	if ms == nil || ms.eng == nil {
		return ""
	}
	if key := ms.eng.Workspace.Key(); key != "" {
		return key
	}
	return ms.eng.Root
}

func (ms *managedSession) hostState() string {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.hostStateVal
}

func (ms *managedSession) setHostState(state string) {
	ms.mu.Lock()
	ms.hostStateVal = state
	ms.mu.Unlock()
}

func (ms *managedSession) remoteEndpointName() string {
	if label := strings.TrimSpace(ms.remoteHostLabel); label != "" {
		return label
	}
	if ms.eng != nil {
		if hostID := strings.TrimSpace(ms.eng.Workspace.HostID); hostID != "" {
			return hostID
		}
	}
	return "remote host"
}

// ensureRemoteConnected verifies the remote SSH ToolHost link before a turn
// invokes the model. It is a fast no-op for local sessions and already-ready
// SSH leases; when a host is degraded or down it wakes or triggers a bounded
// reconnect cancellable via turnCtx.
func (ms *managedSession) ensureRemoteConnected(turnCtx context.Context) error {
	if ms.remoteConn == nil {
		return nil
	}
	dialCtx, cancel := context.WithTimeout(turnCtx, remotePromptReconnectTimeout)
	defer cancel()
	if err := ms.remoteConn.EnsureConnected(dialCtx); err != nil {
		if turnCtx.Err() != nil {
			return turnCtx.Err()
		}
		return fmt.Errorf("cannot reach %s: %w", ms.remoteEndpointName(), err)
	}
	return nil
}

func (ms *managedSession) isSideQuestion() bool {
	if ms == nil {
		return false
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.sideQuestion
}

func (ms *managedSession) sideQuestionMeta() (sideQ bool, parentID, preview string, duringTurn bool) {
	if ms == nil {
		return false, "", "", false
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.sideQuestion, ms.parentSessionID, ms.branchedFromPreview, ms.branchedDuringTurn
}

func (ms *managedSession) Handle() protocol.SessionHandle {
	activeID := config.NormalizeProviderID(ms.eng.Runner.ActiveProviderID())
	provLabel := config.ProviderDisplayID(activeID)
	needsOnboarding := engine.StartupNeedsOnboarding(ms.ctx, ms.eng.Docs, ms.eng.Runner)
	notice := ""
	if !needsOnboarding {
		if genErr := ms.eng.Runner.GeneratorError(); genErr != nil {
			notice = genErr.Error()
		}
	}
	sideQ, parentID, preview, duringTurn := ms.sideQuestionMeta()
	var isTeamLead, isPaused bool
	var leasedByID, teamMemberName string
	if ms.team != nil {
		isTeamLead, leasedByID, teamMemberName = ms.team.SummaryBadges(ms.id)
		isPaused = ms.team.IsPaused(ms.id)
	}
	return protocol.SessionHandle{
		SessionID:           ms.id,
		Root:                ms.eng.Root,
		HostID:              ms.eng.Workspace.HostID,
		Mode:                ms.eng.Runner.InteractionMode().String(),
		Model:               ms.eng.Runner.Model(),
		Provider:            provLabel,
		Yolo:                ms.eng.Runner.ApprovalMode() == agent.ApprovalYolo,
		NeedsOnboarding:     needsOnboarding,
		Notice:              notice,
		LoadedMemoryFiles:   ms.eng.Runner.LoadedMemoryFiles(),
		Status:              ms.statusSnapshot(),
		LatestSeq:           ms.ring.LatestSeq(),
		SideQuestion:        sideQ,
		ParentSessionID:     parentID,
		BranchedFromPreview: preview,
		BranchedDuringTurn:  duringTurn,
		RunAsUser:           ms.runAsUser,
		General:             ms.eng.Workspace.HostID == "" && storage.IsGeneralWorkspace(ms.eng.Root),
		IsTeamLead:          isTeamLead,
		IsPaused:            isPaused,
		LeasedBySessionID:   leasedByID,
		TeamMemberName:      teamMemberName,
	}
}

func (ms *managedSession) HasActiveTurn() bool {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.activeTurnID != ""
}

func (ms *managedSession) Attach(conn *jsonrpc.Conn, afterSeq uint64) protocol.SessionAttachResult {
	ms.mu.Lock()
	if prevID, exists := ms.connSubs[conn]; exists {
		if oldSub, ok := ms.subs[prevID]; ok {
			oldSub.Close()
			delete(ms.subs, prevID)
		}
		delete(ms.connSubs, conn)
	}

	replayed, _, resync := ms.ring.ReplayAfter(afterSeq)
	pending := ms.pendingInteractionsLocked()

	subID := ms.subSeq.Add(1)
	sub := newSubscriber(subID, ms.id, conn, ms.subQueueCap, ms.coalesceWindow, func(stalledID uint64) {
		ms.mu.Lock()
		if cur, ok := ms.subs[stalledID]; ok {
			delete(ms.subs, stalledID)
			if ms.connSubs[cur.conn] == stalledID {
				delete(ms.connSubs, cur.conn)
			}
			ms.maybeArmOrphanTimerLocked()
		}
		ms.mu.Unlock()
	})

	if !resync {
		sub.SeedReplay(replayed)
		ms.subs[subID] = sub
		ms.connSubs[conn] = subID
		ms.cancelOrphanTimerLocked()
	} else {
		sub.Close()
	}
	ms.mu.Unlock()

	return protocol.SessionAttachResult{
		Session:        ms.Handle(),
		ReplayedEvents: len(replayed),
		ResyncRequired: resync,
		Pending:        pending,
	}
}

func (ms *managedSession) Detach(conn *jsonrpc.Conn) {
	ms.mu.Lock()
	id, ok := ms.connSubs[conn]
	var sub *subscriber
	if ok {
		sub = ms.subs[id]
		delete(ms.subs, id)
		delete(ms.connSubs, conn)
		ms.maybeArmOrphanTimerLocked()
	}
	ms.mu.Unlock()
	if sub != nil {
		sub.Close()
	}
}

func (ms *managedSession) isTemporary() bool {
	return ms != nil && ms.eng != nil && ms.eng.Runner != nil && ms.eng.Runner.Temporary()
}

func (ms *managedSession) cancelOrphanTimerLocked() {
	if ms.orphanTimer != nil {
		ms.orphanTimer.Stop()
		ms.orphanTimer = nil
	}
}

// maybeArmOrphanTimerLocked starts the orphan-reap countdown when a temporary
// session has no attached subscribers. Caller must hold ms.mu. The timer
// callback acquires ms.mu only to check state, then closes the session outside
// the lock so no mutex is ever held across I/O.
func (ms *managedSession) maybeArmOrphanTimerLocked() {
	if ms.closed || len(ms.subs) > 0 || !ms.isTemporary() || (ms.team != nil && ms.team.IsPinned(ms.id)) || (ms.gchat != nil && ms.gchat.IsSessionBridged(ms.id)) {
		return
	}
	if ms.orphanTimer != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(ms.orphanGrace, func() {
		ms.mu.Lock()
		if ms.closed || len(ms.subs) > 0 || ms.orphanTimer != timer || !ms.isTemporary() || (ms.team != nil && ms.team.IsPinned(ms.id)) || (ms.gchat != nil && ms.gchat.IsSessionBridged(ms.id)) {
			if ms.orphanTimer == timer {
				ms.orphanTimer = nil
			}
			ms.mu.Unlock()
			return
		}
		ms.orphanTimer = nil
		ms.mu.Unlock()

		if ms.onSessionDead != nil {
			ms.onSessionDead(ms.id)
		}
		if err := ms.Close("temporary chat orphaned"); err != nil && ms.logger != nil {
			ms.logger.Warn("orphan temporary session close failed", "error", err)
		}
	})
	ms.orphanTimer = timer
}

// Snapshot returns resync state with the default transcript tail page.
func (ms *managedSession) Snapshot() protocol.SessionSnapshotResult {
	return ms.SnapshotWithParams(protocol.SessionSnapshotParams{SessionID: ms.id})
}

// SnapshotWithParams returns resync state with the newest transcript page
// bounded by p.Limit and MaxTranscriptPageBytes, so a weeks-long chat opens
// with one small frame; older entries come from History. OmitTranscript
// skips transcript work for clients that only need the handle and pending
// interactions refreshed.
func (ms *managedSession) SnapshotWithParams(p protocol.SessionSnapshotParams) protocol.SessionSnapshotResult {
	ms.mu.Lock()
	activeTurn := ms.activeTurnID
	activeTurnStartedAt := ms.activeTurnStartedAt
	latestSeq := ms.ring.LatestSeq()
	pending := ms.pendingInteractionsLocked()
	var activeTools map[string]activeToolSnapshot
	if activeTurn != "" && len(ms.activeTools) > 0 {
		activeTools = make(map[string]activeToolSnapshot, len(ms.activeTools))
		for id, snap := range ms.activeTools {
			if snap.exitCode != nil {
				ec := *snap.exitCode
				snap.exitCode = &ec
			}
			activeTools[id] = snap
		}
	}
	ms.mu.Unlock()

	startedAtStr := ""
	if activeTurn != "" && !activeTurnStartedAt.IsZero() {
		startedAtStr = activeTurnStartedAt.UTC().Format(time.RFC3339Nano)
	}

	res := protocol.SessionSnapshotResult{
		Session:             ms.Handle(),
		LatestSeq:           latestSeq,
		ActiveTurn:          activeTurn,
		ActiveTurnStartedAt: startedAtStr,
		Transcript:          []protocol.TranscriptEntry{},
		Pending:             pending,
	}
	if p.OmitTranscript {
		return res
	}
	full := ms.fullTranscript()
	total := len(full.entries)
	res.Transcript, res.TranscriptStart = full.sliceBefore(total, p.Limit, protocol.MaxTranscriptPageBytes)
	overlayActiveTurnTools(res.Transcript, activeTurn, activeTools)
	res.TotalTranscript = total
	var turnFileCounts map[int]int
	if ms.eng != nil && ms.eng.Runner != nil {
		if sm := ms.eng.Runner.Snapshots(); sm != nil {
			turnFileCounts = sm.TurnFileCounts()
		}
	}
	res.Turns = buildTurnAnchors(full.entries, turnFileCounts)
	return res
}

// RewindSession rewinds an idle managed session back to before TargetTurn
// (within protocol.MaxRewindTurnsBack), optionally performing best-effort file
// undo, invalidates the cached transcript, and broadcasts updated status.
func (ms *managedSession) RewindSession(
	ctx context.Context,
	p protocol.SessionRewindParams,
) (protocol.SessionRewindResult, error) {
	if err := ms.waitWarmup(ctx); err != nil {
		return protocol.SessionRewindResult{}, err
	}
	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	if err := ms.canStartTurnLocked(); err != nil {
		return protocol.SessionRewindResult{}, err
	}
	if p.UndoFiles {
		if snap := ms.snapshotManager(); snap != nil {
			fromTurn := max(1, p.TargetTurn-protocol.MaxRewindTurnsBack)
			unlock, lockErr := lockAndCheckUndoPaths(ms, snap, snap.TurnPathsFrom(fromTurn))
			if lockErr != nil {
				return protocol.SessionRewindResult{}, lockErr
			}
			defer unlock()
		}
	}
	res, err := ms.eng.Runner.RewindLastTurns(p.TargetTurn, p.TargetMessageID, p.UndoFiles)
	if err != nil {
		return protocol.SessionRewindResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: err.Error(),
		}
	}
	ms.transcripts.invalidate()
	if ms.team != nil {
		ms.team.ClearPausedState(ms)
	}
	if len(res.RevertedFiles) > 0 {
		ms.notifyDiskMutation(res.RevertedFiles)
	}
	ms.emitCurrentStatus()
	return protocol.SessionRewindResult{
		Session:       ms.Handle(),
		PromptText:    res.PromptText,
		TurnsRemoved:  res.TurnsRemoved,
		RevertedFiles: res.RevertedFiles,
		UndoWarnings:  res.UndoWarnings,
	}, nil
}

// History returns the page of transcript entries strictly before p.Before.
// A cursor beyond the current total (the chat was cleared or rewound since
// the client's snapshot) is clamped rather than rejected.
func (ms *managedSession) History(p protocol.SessionHistoryParams) protocol.SessionHistoryResult {
	full := ms.fullTranscript()
	total := len(full.entries)
	before := max(0, min(p.Before, total))
	entries, start := full.sliceBefore(before, p.Limit, protocol.MaxTranscriptPageBytes)
	return protocol.SessionHistoryResult{Entries: entries, Start: start, End: before, Total: total}
}

func (ms *managedSession) pendingInteractionsLocked() []protocol.InteractionPayload {
	if len(ms.interactions) == 0 {
		return nil
	}
	out := make([]protocol.InteractionPayload, 0, len(ms.interactions))
	for _, pi := range ms.interactions {
		if !pi.resolved {
			out = append(out, pi.payload)
		}
	}
	return out
}

func (ms *managedSession) emit(ev protocol.Event) protocol.Event {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return ev
	}
	ev.SessionID = ms.id
	ms.trackActiveToolEventLocked(ev)
	sequenced := ms.ring.Append(ev)
	ms.lastActive.Store(time.Now().UnixNano())
	for _, sub := range ms.subs {
		sub.Enqueue(sequenced)
	}
	ms.mu.Unlock()
	return sequenced
}

func (ms *managedSession) trackActiveToolEventLocked(ev protocol.Event) {
	if ms.activeTurnID == "" || ev.ToolCallID == "" {
		return
	}
	switch ev.Type {
	case protocol.EventToolStart:
		if ms.activeTools == nil {
			ms.activeTools = make(map[string]activeToolSnapshot)
		}
		ms.activeTools[ev.ToolCallID] = activeToolSnapshot{
			status: toolStatusRunning,
		}
	case protocol.EventToolOutput:
		if ms.activeTools == nil {
			ms.activeTools = make(map[string]activeToolSnapshot)
		}
		cur := ms.activeTools[ev.ToolCallID]
		if cur.status == "" {
			cur.status = toolStatusRunning
		}
		if ev.ToolName == tools.ShellToolName {
			if len(ev.Text) > maxHistoricalToolPreviewBytes {
				cur.preview = truncateUTF8(ev.Text, maxHistoricalToolPreviewBytes) + previewTruncatedSuffix
				cur.truncated = true
			} else {
				cur.preview = ev.Text
				cur.truncated = false
			}
		} else if len(cur.preview) < maxHistoricalToolPreviewBytes {
			next := cur.preview + ev.Text
			if len(next) > maxHistoricalToolPreviewBytes {
				cur.preview = truncateUTF8(next, maxHistoricalToolPreviewBytes) + previewTruncatedSuffix
				cur.truncated = true
			} else {
				cur.preview = next
			}
		}
		ms.activeTools[ev.ToolCallID] = cur
	case protocol.EventToolResult:
		if ms.activeTools == nil {
			ms.activeTools = make(map[string]activeToolSnapshot)
		}
		status := toolStatusDone
		if ev.IsError {
			status = toolStatusError
		}
		preview := ev.Text
		truncated := false
		if len(preview) > maxHistoricalToolPreviewBytes {
			preview = truncateUTF8(preview, maxHistoricalToolPreviewBytes) + previewTruncatedSuffix
			truncated = true
		}
		var exitCode *int
		if ev.ExitCode != nil {
			ec := *ev.ExitCode
			exitCode = &ec
		}
		ms.activeTools[ev.ToolCallID] = activeToolSnapshot{
			status:    status,
			preview:   preview,
			truncated: truncated,
			exitCode:  exitCode,
		}
	}
}

func (ms *managedSession) StartPrompt(ctx context.Context, blocks []protocol.ContentBlock) (string, error) {
	return ms.StartPromptWithMeta(ctx, blocks, "", "")
}

// StartPromptWithMeta starts a turn on ms and broadcasts a peer user
// EventScrollback inside onClaimed carrying clientID/origin/imageCount so all
// attached surfaces (Desktop GUI, TUI --attach, Google Chat) render prompts
// submitted from another surface live without double-rendering on the sender.
func (ms *managedSession) StartPromptWithMeta(ctx context.Context, blocks []protocol.ContentBlock, clientID, origin string) (string, error) {
	opCtx, releaseOp := ms.trackCancellableOp(ctx)
	defer releaseOp()

	prompt, err := decodePromptBlocksWithStager(blocks, func(name, mime string, data []byte) (string, error) {
		return ms.stageBinaryAttachment(opCtx, name, mime, data)
	})
	if err != nil {
		return "", err
	}
	prompt.Origin = strings.TrimSpace(origin)

	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	if err := ms.canStartTurnLocked(); err != nil {
		return "", err
	}
	if err := opCtx.Err(); err != nil {
		return "", err
	}
	prePending := ms.takePending()
	if !ms.isWarmingUp() {
		ms.applyPendingEntriesLocked(opCtx, prePending)
		prePending = nil
		ms.refreshIfStaleLocked(opCtx)
	}
	if err := opCtx.Err(); err != nil {
		return "", err
	}

	onClaimed := func() {
		if prompt.Origin == session.OriginHarness {
			return
		}
		ms.mu.Lock()
		claimedTurnID := ms.activeTurnID
		ms.mu.Unlock()
		cleanText, attachedBlocks := stripAttachedFileBlocks(prompt.Text)
		if cleanText == "" && (len(prompt.Images)+attachedBlocks) > 0 {
			cleanText = "(attachment)"
		}
		ms.emit(protocol.Event{
			TurnID:         claimedTurnID,
			Type:           protocol.EventScrollback,
			ScrollbackRole: "user",
			Origin:         prompt.Origin,
			ClientID:       strings.TrimSpace(clientID),
			ImageCount:     len(prompt.Images),
			Text:           cleanText,
		})
	}

	return ms.startTurnOpWithHookLocked(onClaimed, func(turnCtx context.Context) (<-chan ui.StreamEvent, error) {
		if err := ms.waitWarmup(turnCtx); err != nil {
			return nil, err
		}
		ms.opMu.Lock()
		defer ms.opMu.Unlock()
		if len(prePending) > 0 {
			ms.applyPendingEntriesLocked(turnCtx, prePending)
		}
		ms.refreshIfStaleLocked(turnCtx)
		return ms.app.HandlePrompt(turnCtx, prompt)
	})
}

// refreshIfStaleLocked applies any settings change that landed while warmup
// was still in flight before the turn starts. Caller must hold opMu.
func (ms *managedSession) refreshIfStaleLocked(ctx context.Context) {
	ms.refreshIfStaleWithEmitLocked(ctx, true)
}

func (ms *managedSession) refreshIfStaleWithEmitLocked(ctx context.Context, emitStatus bool) {
	if ms.eng == nil || ms.eng.Docs == nil {
		return
	}
	needRebuild := ms.builtGlobalVer < ms.eng.Docs.GlobalVersion() ||
		ms.builtProjectVer < ms.eng.Docs.ProjectVersion()
	ms.mu.Lock()
	if ms.rebuildPending {
		ms.rebuildPending = false
		needRebuild = true
	}
	ms.mu.Unlock()
	if !needRebuild {
		return
	}
	globalVer, projectVer := ms.eng.Docs.Refresh()
	if _, _, err := ms.app.RebuildRunner(ctx); err != nil {
		ms.logger.Warn("rebuild runner before turn failed", "error", err)
		return
	}
	ms.builtGlobalVer = globalVer
	ms.builtProjectVer = projectVer
	if emitStatus {
		// The rebuilt runner may carry a new model, provider, or posture; push it
		// so attached clients do not keep showing the pre-change status.
		ms.emitCurrentStatus()
	}
}

// canStartTurnLocked verifies that the daemon is accepting new turns and that
// this session is open and idle. Caller must hold opMu.
func (ms *managedSession) canStartTurnLocked() error {
	if ms.allowNewTurn != nil {
		if err := ms.allowNewTurn(); err != nil {
			return err
		}
	}
	ms.mu.Lock()
	closed := ms.closed
	busy := ms.activeTurnID != ""
	ms.mu.Unlock()
	if closed {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}
	if busy {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeTurnInProgress, Message: "a turn is already in progress"}
	}
	if ms.team != nil && ms.team.IsPausing(ms.id) {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeTurnInProgress, Message: "session is currently pausing"}
	}
	return nil
}

// startTurnOpLocked claims the session's single turn slot and launches start
// under the supervisor. The caller must hold opMu so Rebuild cannot observe
// "no active turn" and then swap the runner while this turn is starting.
func (ms *managedSession) startTurnOpLocked(start func(context.Context) (<-chan ui.StreamEvent, error)) (string, error) {
	return ms.startTurnOpWithHookLocked(nil, start)
}

// startTurnOpWithHookLocked claims the turn slot under opMu, invokes onClaimed
// synchronously (so scrollback chips land strictly after validation succeeds
// and strictly before the turn's first streamed event), and spawns the turn.
func (ms *managedSession) startTurnOpWithHookLocked(
	onClaimed func(),
	start func(context.Context) (<-chan ui.StreamEvent, error),
) (string, error) {
	return ms.startTurnOpWithHooksLocked(onClaimed, nil, start)
}

func (ms *managedSession) startTurnOpWithHooksLocked(
	onClaimed func(),
	onFinished func(turnID string, streamErr error, userCanceled bool),
	start func(context.Context) (<-chan ui.StreamEvent, error),
) (string, error) {
	return ms.startTurnOpInternalLocked(onClaimed, onFinished, false, start)
}

func (ms *managedSession) startTurnOpInternalLocked(
	onClaimed func(),
	onFinished func(turnID string, streamErr error, userCanceled bool),
	isTeamTurn bool,
	start func(context.Context) (<-chan ui.StreamEvent, error),
) (string, error) {
	var unlockTurnStart func()
	if ms.turnStartRLock != nil {
		unlockTurnStart = ms.turnStartRLock()
	}
	if err := ms.canStartTurnLocked(); err != nil {
		if unlockTurnStart != nil {
			unlockTurnStart()
		}
		return "", err
	}

	var releaseHumanGate func()
	if !isTeamTurn && ms.team != nil {
		rel, gateErr := ms.team.TryAcquireHumanWorkspaceGate(ms)
		if gateErr != nil {
			if unlockTurnStart != nil {
				unlockTurnStart()
			}
			return "", gateErr
		}
		if rel != nil {
			releaseHumanGate = sync.OnceFunc(rel)
		}
	}

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		if releaseHumanGate != nil {
			releaseHumanGate()
		}
		if unlockTurnStart != nil {
			unlockTurnStart()
		}
		return "", &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}
	if ms.activeTurnID != "" {
		ms.mu.Unlock()
		if releaseHumanGate != nil {
			releaseHumanGate()
		}
		if unlockTurnStart != nil {
			unlockTurnStart()
		}
		return "", &jsonrpc.RPCError{Code: protocol.ErrCodeTurnInProgress, Message: "a turn is already in progress"}
	}
	turnID := "turn-" + uuid.New().String()
	turnCtx, turnCancel := context.WithCancel(ms.ctx)
	ms.activeTurnID = turnID
	ms.activeTurnStartedAt = time.Now().UTC()
	ms.activeTools = nil
	ms.turnCancel = turnCancel
	ms.turnIdleCh = make(chan struct{})
	ms.mu.Unlock()
	if unlockTurnStart != nil {
		unlockTurnStart()
	}

	if onClaimed != nil {
		onClaimed()
	}
	if ms.team != nil {
		ms.team.OnSessionTurnStateChanged(ms.id)
	}
	go ms.runSupervisedTurn(turnCtx, turnCancel, turnID, releaseHumanGate, onFinished, start)
	return turnID, nil
}

// WaitForTurnIdle blocks until ms has no active turn, ms closes, or ctx is
// canceled. It never holds ms.mu or ms.opMu while waiting.
func (ms *managedSession) WaitForTurnIdle(ctx context.Context) error {
	for {
		ms.mu.Lock()
		if ms.closed {
			ms.mu.Unlock()
			return errors.New("session is closed")
		}
		busy := ms.activeTurnID != ""
		ch := ms.turnIdleCh
		ms.mu.Unlock()
		if !busy || ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ms.ctx.Done():
			return ms.ctx.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (ms *managedSession) clearActiveTurnLocked(turnID string) {
	if turnID == "" || ms.activeTurnID == turnID {
		ms.activeTurnID = ""
		ms.activeTurnStartedAt = time.Time{}
		ms.activeTools = nil
		ms.turnCancel = nil
		if ms.turnIdleCh != nil {
			close(ms.turnIdleCh)
			ms.turnIdleCh = nil
		}
	}
}

// StartTeamPrompt dispatches a prompt from a Team Lead into this leased Team
// Member session, emitting a real-time Team Lead scrollback bubble for attached
// spectators and invoking onFinished once the turn settles.
func (ms *managedSession) StartTeamPrompt(
	promptText string,
	images []ui.Image,
	onFinished func(turnID string, streamErr error, userCanceled bool),
) (string, error) {
	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	if err := ms.canStartTurnLocked(); err != nil {
		return "", err
	}
	prePending := ms.takePending()
	if !ms.isWarmingUp() {
		ms.applyPendingEntriesLocked(ms.ctx, prePending)
		prePending = nil
		ms.refreshIfStaleLocked(ms.ctx)
	}
	onClaimed := func() {
		ms.mu.Lock()
		claimedTurnID := ms.activeTurnID
		ms.mu.Unlock()
		ms.emit(protocol.Event{
			TurnID:         claimedTurnID,
			Type:           protocol.EventScrollback,
			ScrollbackRole: "user",
			Origin:         session.OriginTeamLead,
			Text:           promptText,
		})
	}
	return ms.startTurnOpInternalLocked(onClaimed, onFinished, true, func(turnCtx context.Context) (<-chan ui.StreamEvent, error) {
		if err := ms.waitWarmup(turnCtx); err != nil {
			return nil, err
		}
		ms.opMu.Lock()
		defer ms.opMu.Unlock()
		if len(prePending) > 0 {
			ms.applyPendingEntriesLocked(turnCtx, prePending)
		}
		ms.refreshIfStaleLocked(turnCtx)
		return ms.app.HandlePrompt(turnCtx, ui.Prompt{
			Text:   promptText,
			Images: images,
			Origin: session.OriginTeamLead,
		})
	})
}

func (ms *managedSession) runSupervisedTurn(
	turnCtx context.Context,
	turnCancel context.CancelFunc,
	turnID string,
	releaseHumanGate func(),
	onFinished func(turnID string, streamErr error, userCanceled bool),
	start func(context.Context) (<-chan ui.StreamEvent, error),
) {
	var lastStreamErr error
	turnUserCanceled := false
	// The runner signals completion by closing its channel and does not always
	// send StreamDone first (several error paths just return), so turn_done is
	// guaranteed here exactly once per turn.
	turnDoneSent := false
	emitTurnDone := func(paused bool) {
		if turnDoneSent {
			return
		}
		turnDoneSent = true
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventTurnDone, Paused: paused})
	}

	defer func() {
		r := recover()
		wasTurnCanceled := turnCtx.Err() != nil && ms.ctx.Err() == nil
		turnCancel()
		if r != nil {
			ms.mu.Lock()
			ms.clearActiveTurnLocked(turnID)
			ms.rebuildPending = false
			ms.pendingMCPReload = nil
			ms.pendingMCPReloadReason = ""
			ms.mu.Unlock()

			if releaseHumanGate != nil {
				releaseHumanGate()
			}
			if ms.team != nil {
				ms.team.OnSessionTurnStateChanged(ms.id)
			}

			stack := string(debug.Stack())
			ms.logger.Error("session turn panicked; isolating crash to session",
				"panic", fmt.Sprint(r),
				"stack", stack,
			)
			ms.emit(protocol.Event{
				TurnID: turnID,
				Type:   protocol.EventError,
				Text:   fmt.Sprintf("internal session crash: %v", r),
			})
			emitTurnDone(false)
			if onFinished != nil {
				onFinished(turnID, fmt.Errorf("panic: %v", r), false)
			}
			_ = ms.Close("panic")
			if ms.onSessionDead != nil {
				ms.onSessionDead(ms.id)
			}
			if ms.onTurnEnd != nil {
				ms.onTurnEnd()
			}
			return
		}

		var pauseOut agent.PauseOutcome
		if ms.eng != nil && ms.eng.Runner != nil {
			pauseOut = ms.eng.Runner.LastTurnPauseOutcome()
		}
		if pauseOut.Paused {
			ms.clearPendingModeSwitch()
			if ms.team != nil {
				ms.team.CompletePause(ms, pauseOut)
			}
		} else if ms.team != nil {
			ms.team.AbortPauseOnCancel(ms.id)
		}

		// Flush any staged next-turn configuration and deferred settings
		// rebuild synchronously under opMu, then clear activeTurnID before
		// emitting final status and turn_done so a client draining its prompt
		// queue on turn_done never hits ErrCodeTurnInProgress or stale config.
		ms.opMu.Lock()
		ms.mu.Lock()
		open := !ms.closed && ms.ctx.Err() == nil
		ms.mu.Unlock()
		if open {
			ms.applyPendingNextTurnLocked(ms.ctx)
			ms.refreshIfStaleWithEmitLocked(ms.ctx, false)
			ms.flushPendingMCPReloadLocked()
		}
		ms.mu.Lock()
		ms.clearActiveTurnLocked(turnID)
		ms.rebuildPending = false
		ms.pendingMCPReload = nil
		ms.pendingMCPReloadReason = ""
		ms.mu.Unlock()
		ms.opMu.Unlock()

		if releaseHumanGate != nil {
			releaseHumanGate()
		}
		if ms.team != nil {
			ms.team.OnSessionTurnStateChanged(ms.id)
		}

		ms.emitCurrentStatus()
		emitTurnDone(pauseOut.Paused)
		if onFinished != nil {
			if wasTurnCanceled {
				turnUserCanceled = true
			}
			onFinished(turnID, lastStreamErr, turnUserCanceled)
		}
		if ms.onTurnEnd != nil {
			ms.onTurnEnd()
		}
	}()

	if ms.beforeTurnHook != nil {
		ms.beforeTurnHook(ms.id)
	}

	if err := ms.ensureRemoteConnected(turnCtx); err != nil {
		userCanceled := errors.Is(err, context.Canceled) && turnCtx.Err() != nil && ms.ctx.Err() == nil
		turnUserCanceled = userCanceled
		lastStreamErr = err
		if !userCanceled {
			msg := err.Error()
			if strings.HasPrefix(msg, "cannot reach ") {
				msg = "C" + msg[1:]
			}
			ms.emit(protocol.Event{
				TurnID:  turnID,
				Type:    protocol.EventError,
				Text:    msg,
				IsError: true,
			})
		}
		return
	}

	events, err := start(turnCtx)
	if err != nil {
		userCanceled := errors.Is(err, context.Canceled) && turnCtx.Err() != nil && ms.ctx.Err() == nil
		turnUserCanceled = userCanceled
		lastStreamErr = err
		if !userCanceled {
			ms.emit(protocol.Event{
				TurnID:  turnID,
				Type:    protocol.EventError,
				Text:    err.Error(),
				IsError: true,
			})
		}
		return
	}

	for ev := range events {
		if ev.Type == ui.StreamDone {
			continue
		}
		if ev.Type == ui.StreamError && ev.Err != nil {
			lastStreamErr = ev.Err
		}
		ms.handleStreamEvent(turnCtx, turnID, ev)
	}
}

func (ms *managedSession) handleStreamEvent(turnCtx context.Context, turnID string, ev ui.StreamEvent) {
	switch ev.Type {
	case ui.StreamTextDelta:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventText, Text: ev.Text})
	case ui.StreamReasoningDelta:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventReasoning, Text: ev.Text})
	case ui.StreamToolStart:
		ms.emit(protocol.Event{
			TurnID:     turnID,
			Type:       protocol.EventToolStart,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
			Badge:      ev.Badge,
		})
	case ui.StreamToolOutput:
		ms.emit(protocol.Event{
			TurnID:     turnID,
			Type:       protocol.EventToolOutput,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
		})
	case ui.StreamToolResult:
		var previews []protocol.ToolImagePreview
		if len(ev.Images) > 0 {
			previews = make([]protocol.ToolImagePreview, 0, len(ev.Images))
			for _, img := range ev.Images {
				p := protocol.ToolImagePreview{
					MIMEType: img.MIMEType,
					Width:    img.Width,
					Height:   img.Height,
					Bytes:    img.Bytes,
					Path:     img.Path,
				}
				if len(img.Data) > 0 {
					p.Data = base64.StdEncoding.EncodeToString(img.Data)
				}
				previews = append(previews, p)
			}
		}
		ms.emit(protocol.Event{
			TurnID:     turnID,
			Type:       protocol.EventToolResult,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
			Diff:       ev.Diff,
			ExitCode:   ev.ExitCode,
			IsError:    ev.IsError,
			Paths:      ev.Paths,
			ToolImages: previews,
		})
		if ev.ToolName == "ask_user" || ev.ToolName == "update_goal" {
			ms.emitCurrentStatus()
		}
	case ui.StreamInfo:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventInfo, Text: ev.Text})
	case ui.StreamError:
		text := ev.Text
		if text == "" && ev.Err != nil {
			text = ev.Err.Error()
		}
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventError, Text: text, IsError: true})
	case ui.StreamThinkingBudget:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventThinkingBudget, Text: ev.Text})
	case ui.StreamClearScrollback:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventScrollbackReset})
	case ui.StreamScrollback:
		role := "user"
		switch ev.ScrollbackRole {
		case ui.ScrollbackAssistant:
			role = "assistant"
		case ui.ScrollbackInfo:
			role = "info"
		}
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventScrollback, ScrollbackRole: role, Text: ev.Text})
	case ui.StreamOpenDialog:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventOpenDialog, Dialog: string(ev.Dialog)})
	case ui.StreamCopyToClipboard:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventCopyToClipboard, Text: ev.Text})
	case ui.StreamSetTheme:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventThemeChanged, Text: ev.Text})
	case ui.StreamToolConfirm:
		ms.registerConfirmInteraction(turnCtx, turnID, ev)
	case ui.StreamAskUser:
		ms.emitCurrentStatus()
		ms.registerAskInteraction(turnCtx, turnID, ev)
	case ui.StreamStatusSync:
		if len(ev.Paths) > 0 {
			ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventFilesChanged, Paths: ev.Paths})
		}
		ms.emitCurrentStatus()
	case ui.StreamPlanReady:
		if ev.Plan != nil {
			ms.emit(protocol.Event{
				TurnID:     turnID,
				Type:       protocol.EventPlanReady,
				ToolName:   ev.ToolName,
				ToolCallID: ev.ToolCallID,
				Plan: &protocol.PlanCard{
					Path:    ev.Plan.Path,
					Title:   ev.Plan.Title,
					Summary: ev.Plan.Summary,
				},
			})
		}
	case ui.StreamExecSudoUpdate:
		bin := strings.TrimSpace(ev.Text)
		if bin == "" {
			bin = "sagittarius"
		}
		ms.emit(protocol.Event{
			TurnID:  turnID,
			Type:    protocol.EventError,
			Text:    fmt.Sprintf("Interactive sudo self-update is not available in daemon sessions; run `sudo %s --self-update` manually on the host.", bin),
			IsError: true,
		})
	}
}

func (ms *managedSession) registerConfirmInteraction(turnCtx context.Context, turnID string, ev ui.StreamEvent) {
	id := "int-" + uuid.New().String()
	var deadlineStr string
	if ms.confirmTimeout > 0 {
		deadlineStr = time.Now().UTC().Add(ms.confirmTimeout).Format(time.RFC3339Nano)
	}
	payload := protocol.InteractionPayload{
		InteractionID: id,
		Kind:          protocol.InteractionConfirm,
		ToolName:      ev.ToolName,
		ToolCallID:    ev.ToolCallID,
		Text:          ev.Text,
		Diff:          ev.Diff,
		Deadline:      deadlineStr,
		OneShotOnly:   ev.OneShotOnly,
	}

	pi := &pendingInteraction{
		payload:      payload,
		confirmReply: ev.ConfirmReply,
	}

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		if ev.ConfirmReply != nil {
			select {
			case ev.ConfirmReply <- ui.ConfirmDeny:
			default:
			}
		}
		return
	}
	if ms.confirmTimeout > 0 {
		pi.timer = time.AfterFunc(ms.confirmTimeout, func() {
			_ = ms.resolveConfirm(id, protocol.DecisionDeny, "timeout", true)
		})
	}
	ms.interactions[id] = pi
	ms.mu.Unlock()

	if ms.logger != nil {
		ms.logger.Info("interaction requested",
			slog.String("session_id", ms.id),
			slog.String("interaction_id", id),
			slog.String("kind", protocol.InteractionConfirm),
			slog.String("tool", ev.ToolName),
		)
	}

	ms.emit(protocol.Event{
		TurnID:      turnID,
		Type:        protocol.EventInteractionRequest,
		Interaction: &payload,
	})
	if ms.team != nil {
		ms.team.OnMemberConfirmRequested(ms.id, turnID, payload)
	}

	stopCancel := context.AfterFunc(turnCtx, func() {
		_ = ms.resolveConfirm(id, protocol.DecisionDeny, "canceled", false)
	})
	ms.mu.Lock()
	if pi.resolved {
		ms.mu.Unlock()
		stopCancel()
		return
	}
	pi.stopCancel = stopCancel
	ms.mu.Unlock()
}

func (ms *managedSession) registerAskInteraction(turnCtx context.Context, turnID string, ev ui.StreamEvent) {
	id := "int-" + uuid.New().String()
	var deadlineStr string
	if ms.confirmTimeout > 0 {
		deadlineStr = time.Now().UTC().Add(ms.confirmTimeout).Format(time.RFC3339Nano)
	}
	opts := make([]protocol.AskOption, 0, len(ev.AskOptions))
	for _, o := range ev.AskOptions {
		opts = append(opts, protocol.AskOption{Label: o.Label, Description: o.Description})
	}
	payload := protocol.InteractionPayload{
		InteractionID: id,
		Kind:          protocol.InteractionAsk,
		Question:      ev.AskQuestion,
		Options:       opts,
		Recommended:   ev.AskRecommended,
		Deadline:      deadlineStr,
	}

	pi := &pendingInteraction{
		payload:  payload,
		askReply: ev.AskReply,
	}

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		if ev.AskReply != nil {
			select {
			case ev.AskReply <- ui.AskAnswer{Index: -1}:
			default:
			}
		}
		return
	}
	if ms.confirmTimeout > 0 {
		pi.timer = time.AfterFunc(ms.confirmTimeout, func() {
			_ = ms.resolveAsk(id, protocol.AskAnswerPayload{Index: -1}, "timeout", true)
		})
	}
	ms.interactions[id] = pi
	ms.mu.Unlock()

	if ms.logger != nil {
		ms.logger.Info("interaction requested",
			slog.String("session_id", ms.id),
			slog.String("interaction_id", id),
			slog.String("kind", protocol.InteractionAsk),
		)
	}

	ms.emit(protocol.Event{
		TurnID:      turnID,
		Type:        protocol.EventInteractionRequest,
		Interaction: &payload,
	})
	if ms.team != nil {
		ms.team.OnMemberAskRequested(ms.id, payload)
	}

	stopCancel := context.AfterFunc(turnCtx, func() {
		_ = ms.resolveAsk(id, protocol.AskAnswerPayload{Index: -1}, "canceled", false)
	})
	ms.mu.Lock()
	if pi.resolved {
		ms.mu.Unlock()
		stopCancel()
		return
	}
	pi.stopCancel = stopCancel
	ms.mu.Unlock()
}

// PendingInteractionKind returns the kind ("confirm" or "ask") of a currently
// pending interaction on ms without mutating it.
func (ms *managedSession) PendingInteractionKind(id string) (string, bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	pi, ok := ms.interactions[id]
	if !ok || pi.resolved {
		return "", false
	}
	return pi.payload.Kind, true
}

func (ms *managedSession) pendingConfirmPayloads() []protocol.InteractionPayload {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if len(ms.interactions) == 0 {
		return nil
	}
	var out []protocol.InteractionPayload
	for _, pi := range ms.interactions {
		if !pi.resolved && pi.payload.Kind == protocol.InteractionConfirm {
			out = append(out, pi.payload)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InteractionID < out[j].InteractionID })
	return out
}

func (ms *managedSession) hasPendingAsk() bool {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for _, pi := range ms.interactions {
		if !pi.resolved && pi.payload.Kind == protocol.InteractionAsk {
			return true
		}
	}
	return false
}

func (ms *managedSession) RespondInteraction(in protocol.InteractionRespondParams) error {
	ms.mu.Lock()
	pi, ok := ms.interactions[in.InteractionID]
	ms.mu.Unlock()
	if !ok {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeAlreadyResolved, Message: "unknown or expired interaction"}
	}
	by := strings.TrimSpace(in.ClientID)
	if by == "" {
		by = "client"
	}
	if pi.payload.Kind == protocol.InteractionAsk {
		if ms.team != nil && ms.team.IsTeamTurnActive(ms.id) {
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodePermissionDenied,
				Message: "Team Lead is answering this clarifying question — click Detach from Team or run /team detach to answer directly",
			}
		}
		ans := protocol.AskAnswerPayload{Index: -1}
		if in.Answer != nil {
			ans = *in.Answer
		}
		return ms.resolveAsk(in.InteractionID, ans, by, false)
	}
	return ms.resolveConfirm(in.InteractionID, in.Decision, by, false)
}

func (ms *managedSession) resolveConfirm(id, rawDecision, by string, timedOut bool) error {
	ms.mu.Lock()
	pi, ok := ms.interactions[id]
	if !ok || pi.resolved {
		ms.mu.Unlock()
		return &jsonrpc.RPCError{Code: protocol.ErrCodeAlreadyResolved, Message: "interaction already resolved"}
	}
	pi.resolved = true
	delete(ms.interactions, id)
	stopCancel := pi.stopCancel
	timer := pi.timer
	ms.mu.Unlock()

	if stopCancel != nil {
		stopCancel()
	}
	if timer != nil {
		timer.Stop()
	}

	decision := ui.ConfirmDeny
	norm := protocol.DecisionDeny
	switch strings.ToLower(strings.TrimSpace(rawDecision)) {
	case protocol.DecisionOnce:
		decision = ui.ConfirmOnce
		norm = protocol.DecisionOnce
	case protocol.DecisionSession:
		decision = ui.ConfirmSession
		norm = protocol.DecisionSession
	default:
		if timedOut {
			decision = ui.ConfirmTimeout
		}
	}

	if ms.logger != nil {
		if timedOut {
			ms.logger.Info("interaction timed out",
				slog.String("session_id", ms.id),
				slog.String("interaction_id", id),
				slog.String("kind", protocol.InteractionConfirm),
				slog.String("tool", pi.payload.ToolName),
			)
		} else {
			ms.logger.Info("interaction resolved",
				slog.String("session_id", ms.id),
				slog.String("interaction_id", id),
				slog.String("kind", protocol.InteractionConfirm),
				slog.String("tool", pi.payload.ToolName),
				slog.String("decision", norm),
				slog.String("by", by),
			)
		}
	}

	if pi.confirmReply != nil {
		select {
		case pi.confirmReply <- decision:
		default:
		}
	}

	ms.emit(protocol.Event{
		Type:          protocol.EventInteractionResolved,
		InteractionID: id,
		Decision:      norm,
		AnsweredBy:    by,
	})
	if ms.team != nil {
		ms.team.OnMemberConfirmResolved(ms.id, id, norm, by)
	}
	return nil
}

func (ms *managedSession) resolveAsk(id string, ans protocol.AskAnswerPayload, by string, timedOut bool) error {
	ms.mu.Lock()
	pi, ok := ms.interactions[id]
	if !ok || pi.resolved {
		ms.mu.Unlock()
		return &jsonrpc.RPCError{Code: protocol.ErrCodeAlreadyResolved, Message: "interaction already resolved"}
	}
	pi.resolved = true
	delete(ms.interactions, id)
	stopCancel := pi.stopCancel
	timer := pi.timer
	ms.mu.Unlock()

	if stopCancel != nil {
		stopCancel()
	}
	if timer != nil {
		timer.Stop()
	}

	if ms.logger != nil {
		if timedOut {
			ms.logger.Info("interaction timed out",
				slog.String("session_id", ms.id),
				slog.String("interaction_id", id),
				slog.String("kind", protocol.InteractionAsk),
			)
		} else {
			askDecision := "answered"
			if ans.Index < 0 && strings.TrimSpace(ans.Text) == "" {
				askDecision = "skipped"
			}
			ms.logger.Info("interaction resolved",
				slog.String("session_id", ms.id),
				slog.String("interaction_id", id),
				slog.String("kind", protocol.InteractionAsk),
				slog.String("decision", askDecision),
				slog.String("by", by),
			)
		}
	}

	if pi.askReply != nil {
		select {
		case pi.askReply <- ui.AskAnswer{Index: ans.Index, Text: ans.Text}:
		default:
		}
	}

	ms.emit(protocol.Event{
		Type:          protocol.EventInteractionResolved,
		InteractionID: id,
		Decision:      ans.Text,
		AnsweredBy:    by,
	})
	if ms.team != nil {
		ms.team.OnMemberAskResolved(ms.id, id)
	}
	return nil
}

// trackCancellableOp derives a child context registered on ms.opCancels so an
// unscoped CancelTurn("") (pre-turn or slash-op Stop) cancels in-flight
// StartPrompt staging/warmup or InvokeOperation work immediately.
func (ms *managedSession) trackCancellableOp(ctx context.Context) (context.Context, func()) {
	opCtx, cancel := context.WithCancel(ctx)
	id := ms.opSeq.Add(1)
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		cancel()
		return opCtx, func() {}
	}
	if ms.opCancels == nil {
		ms.opCancels = make(map[uint64]context.CancelFunc)
	}
	ms.opCancels[id] = cancel
	ms.mu.Unlock()

	var once sync.Once
	return opCtx, func() {
		once.Do(func() {
			ms.mu.Lock()
			delete(ms.opCancels, id)
			ms.mu.Unlock()
			cancel()
		})
	}
}

// CancelTurn cancels the active turn. An empty turnID (or one matching the
// active turn) cancels whatever is running plus, when empty, in-flight slash
// operations; a stale non-empty turnID while another turn runs is a no-op.
func (ms *managedSession) CancelTurn(turnID string) {
	ms.cancelTurn(turnID, false)
}

// CancelTurnStrict cancels only when turnID names the exact active turn, or
// when turnID is empty and the session is idle (cancelling slash operations
// only). It closes the check-then-act window on Team-leased members where a
// queued Team Lead turn can dispatch between the caller's ownership check and
// the cancel, so a human Stop can never land on a turn it did not observe.
func (ms *managedSession) CancelTurnStrict(turnID string) {
	ms.cancelTurn(turnID, true)
}

// ActiveTurnID returns the ID of the running turn, or "" when idle.
func (ms *managedSession) ActiveTurnID() string {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.activeTurnID
}

func (ms *managedSession) cancelTurn(turnID string, strict bool) {
	ms.mu.Lock()
	if strict && ms.activeTurnID != turnID {
		ms.mu.Unlock()
		return
	}
	if turnID != "" && ms.activeTurnID != "" && ms.activeTurnID != turnID {
		ms.mu.Unlock()
		return
	}
	cancel := ms.turnCancel
	var opCancels []context.CancelFunc
	if turnID == "" && len(ms.opCancels) > 0 {
		opCancels = make([]context.CancelFunc, 0, len(ms.opCancels))
		for _, fn := range ms.opCancels {
			opCancels = append(opCancels, fn)
		}
	}
	ms.mu.Unlock()
	if ms.eng != nil && ms.eng.Runner != nil {
		ms.eng.Runner.ClearPauseRequest()
	}
	if ms.team != nil {
		ms.team.AbortPauseOnCancel(ms.id)
	}
	if cancel != nil {
		cancel()
	}
	for _, fn := range opCancels {
		fn()
	}
	if ms.team != nil {
		ms.team.OnLeadCancel(ms.id)
	}
}

// clearPendingModeSwitch removes any staged mid-turn mode switch so pausing a
// Team Lead turn never accidentally triggers DeactivateLead during teardown.
func (ms *managedSession) clearPendingModeSwitch() {
	if ms == nil {
		return
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if len(ms.pending) == 0 {
		return
	}
	kept := ms.pending[:0]
	for _, e := range ms.pending {
		if e.kind == pendingKindMode {
			continue
		}
		kept = append(kept, e)
	}
	if len(kept) == 0 {
		ms.pending = nil
	} else {
		ms.pending = kept
	}
}

// rebuildTarget names the settings tier and version a rebuild must reflect.
// A zero version forces the rebuild regardless of what was last built.
type rebuildTarget struct {
	scope   config.SettingScope
	version uint64
}

// scheduleSettingsRebuild queues an asynchronous settings rebuild tracked by
// ms.bgWG so session Close never races an in-flight rebuild. Calling bgWG.Go
// while holding ms.mu guarantees Add never races Close's Wait.
func (ms *managedSession) scheduleSettingsRebuild(target rebuildTarget) {
	if ms == nil {
		return
	}
	ms.mu.Lock()
	if ms.closed || ms.ctx.Err() != nil {
		ms.mu.Unlock()
		return
	}
	ms.bgWG.Go(func() {
		ms.rebuildForSettings(ms.ctx, target)
	})
	ms.mu.Unlock()
}

// rebuildForSettings rebuilds the runner so it picks up a settings change. It
// skips the rebuild when the runner already reflects target.version, and
// defers it to the end of the active turn instead of swapping the runner
// mid-turn.
func (ms *managedSession) rebuildForSettings(ctx context.Context, target rebuildTarget) {
	if err := ms.waitWarmup(ctx); err != nil {
		return
	}
	ms.opMu.Lock()
	opLocked := true
	defer func() {
		if opLocked {
			ms.opMu.Unlock()
		}
	}()

	if target.version != 0 {
		built := ms.builtGlobalVer
		if target.scope == config.ScopeProject {
			built = ms.builtProjectVer
		}
		if built >= target.version {
			return
		}
	}

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return
	}
	if ms.activeTurnID != "" {
		ms.rebuildPending = true
		ms.mu.Unlock()
		return
	}
	ms.mu.Unlock()

	globalVer, projectVer := ms.eng.Docs.Refresh()
	if _, _, err := ms.app.RebuildRunner(ctx); err != nil {
		ms.logger.Warn("rebuild runner after settings change failed", "error", err)
		return
	}
	ms.builtGlobalVer = globalVer
	ms.builtProjectVer = projectVer
	// The rebuilt runner may carry a new model, provider, or posture; push it
	// so attached clients do not keep showing the pre-change status.
	ms.emitCurrentStatus()
}

func (ms *managedSession) InvokeOperation(ctx context.Context, path []string, args string) (protocol.OpsInvokeResult, error) {
	opCtx, releaseOp := ms.trackCancellableOp(ctx)
	defer releaseOp()

	if err := ms.waitWarmup(opCtx); err != nil {
		return protocol.OpsInvokeResult{}, err
	}
	// /team commands coordinate across sessions (for example /team attach
	// acquires the target member's opMu) and are MidTurn-safe, so run them
	// without holding ms.opMu to obey the single-opMu lock hierarchy.
	if len(path) > 0 && strings.EqualFold(strings.TrimSpace(path[0]), "team") {
		if err := opCtx.Err(); err != nil {
			return protocol.OpsInvokeResult{}, err
		}
		sub, subArgs := splitTeamSubcommand(path, args)
		switch sub {
		case "pause":
			if ms.team == nil {
				return protocol.OpsInvokeResult{}, fmt.Errorf("team pause requires the multi-session daemon")
			}
			state, err := ms.team.RequestPause(ms, "", subArgs)
			if err != nil {
				return protocol.OpsInvokeResult{}, err
			}
			msg := "Team Lead paused."
			if state == teamPauseStatePausing {
				msg = "Pausing Team Lead after the current step finishes…"
			}
			ms.emit(protocol.Event{Type: protocol.EventInfo, Text: msg + "\n"})
			snap := ms.statusSnapshot()
			ms.emit(protocol.Event{Type: protocol.EventStatus, Status: &snap})
			return protocol.OpsInvokeResult{Handled: true, Messages: msg}, nil
		case "resume":
			if ms.team == nil {
				return protocol.OpsInvokeResult{}, fmt.Errorf("team resume requires the multi-session daemon")
			}
			turnID, err := ms.team.ResumePaused(opCtx, ms, nil, subArgs, "", "", false)
			if err != nil {
				return protocol.OpsInvokeResult{}, err
			}
			return protocol.OpsInvokeResult{Handled: true, TurnID: turnID}, nil
		}
		res := ms.app.InvokeOperation(opCtx, path, args)
		if res.Err != nil {
			return protocol.OpsInvokeResult{}, res.Err
		}
		out := protocol.OpsInvokeResult{
			Handled:  res.Handled,
			Messages: strings.Join(res.Messages, "\n"),
		}
		if out.Messages != "" {
			ms.emit(protocol.Event{Type: protocol.EventInfo, Text: out.Messages + "\n"})
		}
		snap := ms.statusSnapshot()
		ms.emit(protocol.Event{Type: protocol.EventStatus, Status: &snap})
		return out, nil
	}
	// Unify /goal pause and /goal resume with Team Lead Pause/Resume so a
	// Team Lead running /goal drains at the current tool round and never has
	// split-brain resume paths.
	if len(path) >= 2 && strings.EqualFold(strings.TrimSpace(path[0]), "goal") && ms.team != nil && ms.eng != nil && ms.eng.Runner != nil {
		sub := strings.ToLower(strings.TrimSpace(path[1]))
		if sub == "pause" && ms.eng.Runner.InteractionMode() == modes.ModeTeamLead {
			if _, err := ms.team.RequestPause(ms, "", args); err != nil {
				return protocol.OpsInvokeResult{}, err
			}
			msg := "Pausing Team Lead and /goal after the current step finishes…"
			if !ms.HasActiveTurn() {
				msg = "Team Lead and /goal paused."
			}
			ms.emit(protocol.Event{Type: protocol.EventInfo, Text: msg + "\n"})
			snap := ms.statusSnapshot()
			ms.emit(protocol.Event{Type: protocol.EventStatus, Status: &snap})
			return protocol.OpsInvokeResult{Handled: true, Messages: msg}, nil
		}
		if sub == "resume" && ms.team.IsPaused(ms.id) {
			turnID, err := ms.team.ResumePaused(opCtx, ms, nil, args, "", "", true)
			if err != nil {
				return protocol.OpsInvokeResult{}, err
			}
			return protocol.OpsInvokeResult{Handled: true, TurnID: turnID}, nil
		}
	}

	ms.opMu.Lock()
	opLocked := true
	defer func() {
		if opLocked {
			ms.opMu.Unlock()
		}
	}()
	if err := opCtx.Err(); err != nil {
		return protocol.OpsInvokeResult{}, err
	}
	if ms.team != nil && ms.team.IsLeadBusyForMember(ms.id) && !isBusyMemberAllowedSlashOp(path) {
		return protocol.OpsInvokeResult{}, ms.team.CheckHumanPromptAllowed(ms)
	}
	if ms.team != nil && isProjectWriteSlashOp(path) {
		if err := ms.team.CheckProjectWriteAllowed(ms); err != nil {
			return protocol.OpsInvokeResult{}, err
		}
	}
	if len(path) > 0 && strings.EqualFold(strings.TrimSpace(path[0]), "proceed") {
		if err := ms.canStartTurnLocked(); err != nil {
			return protocol.OpsInvokeResult{}, err
		}
	} else if ms.HasActiveTurn() {
		if targetMode, isModeSwitch, modeErr := parseMidTurnModeSwitch(path, args); isModeSwitch {
			if modeErr != nil {
				return protocol.OpsInvokeResult{}, modeErr
			}
			ms.stagePending(pendingEntry{
				kind: pendingKindMode,
				mode: targetMode,
			})
			ms.emitCurrentStatus()
			return protocol.OpsInvokeResult{
				Handled:  true,
				Messages: fmt.Sprintf("Mode set to %s for next turn.", targetMode.String()),
				Deferred: true,
			}, nil
		}
		if !operationAllowedMidTurn(ms.app.SlashOperations(), path) {
			// Match the TUI: only commands flagged MidTurn run beside a live
			// turn. Holding opMu keeps a new turn from starting under us.
			return protocol.OpsInvokeResult{}, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeTurnInProgress,
				Message: fmt.Sprintf("/%s can't run while a turn is in progress", strings.Join(path, " ")),
			}
		}
	}
	if !ms.HasActiveTurn() {
		ms.applyPendingNextTurnLocked(opCtx)
		ms.refreshIfStaleLocked(opCtx)
	}
	if err := opCtx.Err(); err != nil {
		return protocol.OpsInvokeResult{}, err
	}
	if len(path) > 0 && strings.EqualFold(strings.TrimSpace(path[0]), "undo") {
		if snap := ms.snapshotManager(); snap != nil {
			n := parseUndoCountArg(args)
			unlock, lockErr := lockAndCheckUndoPaths(ms, snap, snap.TopUndoPaths(n))
			if lockErr != nil {
				return protocol.OpsInvokeResult{}, lockErr
			}
			defer unlock()
		}
	}
	prevMode := ms.eng.Runner.InteractionMode()
	res := ms.app.InvokeOperation(opCtx, path, args)
	if res.Handled && len(path) > 0 && strings.EqualFold(strings.TrimSpace(path[0]), "clear") && ms.team != nil {
		ms.team.OnSessionClosing(ms.id)
	}
	if res.SudoUpdate != nil {
		return protocol.OpsInvokeResult{
			Handled: true,
			UpdateNeedsSudo: &protocol.UpdateSudoInfo{
				Dir:        res.SudoUpdate.Dir,
				TargetPath: res.SudoUpdate.TargetPath,
				Version:    res.SudoUpdate.Version,
			},
		}, nil
	}
	if res.Err != nil {
		return protocol.OpsInvokeResult{}, res.Err
	}
	out := protocol.OpsInvokeResult{
		Handled:    res.Handled,
		Messages:   strings.Join(res.Messages, "\n"),
		OpenDialog: string(res.OpenDialog),
		Quit:       res.Quit,
		ThemeName:  res.ThemeName,
		Clipboard:  res.Clipboard,
	}
	if res.ClearScrollback {
		if ms.team != nil {
			ms.team.ClearPausedState(ms)
		}
		ms.emit(protocol.Event{Type: protocol.EventScrollbackReset})
	}
	for _, entry := range res.Scrollback {
		role := "user"
		switch entry.Role {
		case slash.ScrollAssistant:
			role = "assistant"
		case slash.ScrollInfo:
			role = "info"
		}
		ms.emit(protocol.Event{Type: protocol.EventScrollback, ScrollbackRole: role, Text: entry.Text})
	}
	if out.Messages != "" {
		ms.emit(protocol.Event{Type: protocol.EventInfo, Text: out.Messages + "\n"})
	}
	if len(res.ChangedPaths) > 0 {
		ms.notifyDiskMutation(res.ChangedPaths)
	}
	if res.SubmitPrompt != "" {
		if ms.team != nil {
			if err := ms.team.CheckHumanPromptAllowed(ms); err != nil {
				return protocol.OpsInvokeResult{}, err
			}
			ms.team.ClearPausedState(ms)
		}
		submit := res.SubmitPrompt
		completeGrill := res.CompleteGrillAfter
		reloadMemory := res.ReloadMemoryAfter
		var onClaimed func()
		if kind, card, count, ok := planflow.ParseResponse(submit); ok {
			onClaimed = func() {
				ms.emitPlanResponseScrollback(kind, card, count, submit)
			}
		}
		tid, err := ms.startTurnOpWithHookLocked(onClaimed, func(ctx context.Context) (<-chan ui.StreamEvent, error) {
			events, err := ms.eng.Runner.RunTurn(ctx, submit)
			if err != nil || (!completeGrill && !reloadMemory) {
				return events, err
			}
			// Post-turn bookkeeping lands before the supervisor publishes
			// the final status, so clients see the new memory count.
			return runAfterStream(events, func() {
				if completeGrill {
					ms.app.CompleteGrillAfterSpec()
				}
				if reloadMemory {
					ms.app.ReloadMemoryAfterTurn()
				}
			}), nil
		})
		if err != nil {
			if ms.eng.Runner.InteractionMode() != prevMode {
				_, _ = ms.app.SetInteractionMode(ctx, prevMode)
			}
			return out, err
		}
		out.TurnID = tid
	}
	// Sync orphan timer when /chat temp or /chat keep toggles temporary mode.
	ms.mu.Lock()
	if ms.isTemporary() {
		ms.maybeArmOrphanTimerLocked()
	} else {
		ms.cancelOrphanTimerLocked()
	}
	ms.mu.Unlock()

	snap := ms.statusSnapshot()
	ms.emit(protocol.Event{
		Type:   protocol.EventStatus,
		Status: &snap,
	})
	if res.CloseSession {
		if ms.onSessionDead != nil {
			ms.onSessionDead(ms.id)
		}
		opLocked = false
		ms.opMu.Unlock()
		_ = ms.Close("archived")
	}
	return out, nil
}

// operationAllowedMidTurn resolves path to the longest registered operation
// prefix and reports its MidTurn flag. Paths that match nothing pass so the
// slash processor reports the unknown command itself.
func operationAllowedMidTurn(ops []slash.Operation, path []string) bool {
	best := -1
	allowed := true
	for _, op := range ops {
		if len(op.Path) > len(path) || len(op.Path) <= best {
			continue
		}
		match := true
		for i, part := range op.Path {
			if !strings.EqualFold(part, strings.TrimSpace(path[i])) {
				match = false
				break
			}
		}
		if match {
			best = len(op.Path)
			allowed = op.MidTurn
		}
	}
	return allowed
}

// runAfterStream forwards every event from src and calls after once src is
// closed, before closing the returned channel. The daemon uses it for
// post-turn bookkeeping (CompleteGrillAfter) that must land before the
// supervisor publishes the final status snapshot. The supervisor always
// drains the returned channel to completion, so the forwarder cannot leak.
func runAfterStream(src <-chan ui.StreamEvent, after func()) <-chan ui.StreamEvent {
	out := make(chan ui.StreamEvent)
	go func() {
		defer close(out)
		for ev := range src {
			out <- ev
		}
		after()
	}()
	return out
}

func (ms *managedSession) Close(reason string) error {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return nil
	}
	cancel := ms.turnCancel
	type pendingRef struct {
		id   string
		kind string
	}
	pending := make([]pendingRef, 0, len(ms.interactions))
	for id, pi := range ms.interactions {
		pending = append(pending, pendingRef{id: id, kind: pi.payload.Kind})
	}
	ms.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ms.team != nil {
		ms.team.OnSessionClosing(ms.id)
	}
	for _, p := range pending {
		if p.kind == protocol.InteractionAsk {
			_ = ms.resolveAsk(p.id, protocol.AskAnswerPayload{Index: -1}, "closed", false)
			continue
		}
		_ = ms.resolveConfirm(p.id, protocol.DecisionDeny, "closed", false)
	}

	ms.emit(protocol.Event{
		Type: protocol.EventSessionClosed,
		Text: reason,
	})

	if snap := ms.snapshotManager(); snap != nil {
		snap.OnChange(nil)
	}
	ms.mu.Lock()
	ms.closed = true
	ms.clearActiveTurnLocked("")
	ms.pending = nil
	ms.cancelOrphanTimerLocked()
	ms.cancelChangesTimerLocked()
	subs := make([]*subscriber, 0, len(ms.subs))
	for id, sub := range ms.subs {
		subs = append(subs, sub)
		delete(ms.subs, id)
	}
	clear(ms.connSubs)
	ms.mu.Unlock()

	var drained sync.WaitGroup
	for _, sub := range subs {
		drained.Go(func() { sub.Drain(subscriberDrainTimeout) })
	}
	drained.Wait()
	if ms.cancel != nil {
		ms.cancel()
	}
	if ms.warmupDone != nil {
		<-ms.warmupDone
	}
	ms.bgWG.Wait()
	return ms.eng.Close()
}

const (
	attachmentDirPerm      = 0o700
	attachmentFilePerm     = 0o600
	maxAttachmentNameByte  = 80
	unstagedAttachmentPath = "<unstaged>"
)

func noopAttachmentStager(_, _ string, _ []byte) (string, error) {
	return unstagedAttachmentPath, nil
}

// decodePromptBlocksNoStage validates and decodes prompt content blocks
// without staging binary attachments to disk. Pre-authorization inspection
// must use this helper so unauthenticated or under-privileged requests cannot
// write files before capability checks succeed.
func decodePromptBlocksNoStage(blocks []protocol.ContentBlock) (ui.Prompt, error) {
	return decodePromptBlocksWithStager(blocks, noopAttachmentStager)
}

func decodePromptBlocks(blocks []protocol.ContentBlock) (ui.Prompt, error) {
	return decodePromptBlocksWithStager(blocks, nil)
}

func decodePromptBlocksWithStager(
	blocks []protocol.ContentBlock,
	stage func(name, mime string, data []byte) (string, error),
) (ui.Prompt, error) {
	var p ui.Prompt
	appendText := func(seg string) {
		if seg == "" {
			return
		}
		if p.Text != "" {
			p.Text += "\n"
		}
		p.Text += seg
	}
	for _, b := range blocks {
		switch b.Type {
		case protocol.ContentText, "":
			appendText(b.Text)
		case protocol.ContentResource:
			if b.Data == "" {
				appendText(b.Text)
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(b.Data)
			if err != nil {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: fmt.Sprintf("invalid base64 attachment payload: %v", err),
				}
			}
			if len(raw) == 0 {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: "attachment is empty",
				}
			}
			if len(raw) > promptimg.DefaultMaxBytes {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: fmt.Sprintf("attachment is %d bytes (max %d)", len(raw), promptimg.DefaultMaxBytes),
				}
			}
			normMIME := promptimg.NormalizeMIME(b.MIMEType)
			if normMIME == "" && strings.HasSuffix(strings.ToLower(strings.TrimSpace(b.URI)), ".pdf") {
				normMIME = promptimg.MIMEPDF
			}
			if normMIME == promptimg.MIMEPDF {
				if err := promptimg.ValidateInline(promptimg.MIMEPDF, len(raw)); err != nil {
					return p, &jsonrpc.RPCError{
						Code:    protocol.ErrCodeInvalidImage,
						Message: err.Error(),
					}
				}
				p.Images = append(p.Images, ui.Image{MIMEType: promptimg.MIMEPDF, Data: raw})
				continue
			}
			displayName := firstNonEmptyTrimmed(b.URI, b.Text, "attachment.bin")
			mimeAttr := firstNonEmptyTrimmed(normMIME, "application/octet-stream")
			stager := stage
			if stager == nil {
				stager = defaultStageBinaryAttachment
			}
			stagedPath, err := stager(displayName, mimeAttr, raw)
			if err != nil {
				return p, &jsonrpc.RPCError{
					Code:    jsonrpc.ErrInternal,
					Message: fmt.Sprintf("stage attachment %q: %v", displayName, err),
				}
			}
			tag := fmt.Sprintf(
				`<attached_file name="%s" mime="%s" bytes="%d" path="%s"/>`,
				escapeXMLAttr(displayName),
				escapeXMLAttr(mimeAttr),
				len(raw),
				escapeXMLAttr(stagedPath),
			)
			appendText(tag)
		case protocol.ContentImage:
			normMIME := promptimg.NormalizeMIME(b.MIMEType)
			if !promptimg.Allowed(normMIME) {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: fmt.Sprintf("unsupported image MIME type %q", b.MIMEType),
				}
			}
			raw, err := base64.StdEncoding.DecodeString(b.Data)
			if err != nil {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: fmt.Sprintf("invalid base64 image payload: %v", err),
				}
			}
			if err := promptimg.Validate(normMIME, len(raw)); err != nil {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: err.Error(),
				}
			}
			p.Images = append(p.Images, ui.Image{MIMEType: normMIME, Data: raw})
		default:
			return p, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("unsupported content block type %q", b.Type),
			}
		}
	}
	return p, nil
}

func (ms *managedSession) stageBinaryAttachment(ctx context.Context, name, _ string, data []byte) (string, error) {
	if ms == nil || ms.eng == nil {
		return defaultStageBinaryAttachment(name, "", data)
	}
	host := ms.eng.Runtime.Host()
	wsKey := ms.eng.Workspace.Key()
	if strings.TrimSpace(wsKey) == "" {
		wsKey = ms.eng.Root
	}
	hostInfo, _ := host.Info(ctx)
	if (ms.eng.Workspace.IsRemote() || hostInfo.IsRemote) && strings.TrimSpace(hostInfo.Home) != "" {
		slug, err := storage.ProjectSlug(wsKey)
		if err != nil {
			return "", fmt.Errorf("resolve project slug: %w", err)
		}
		attachDir := path.Join(strings.TrimSpace(hostInfo.Home), ".sagittarius", "tmp", slug, "attachments")
		return writeStagedAttachmentRemote(host, attachDir, name, data)
	}
	if tmpDir, err := storage.ProjectTmpDir(wsKey); err == nil {
		return writeStagedAttachmentLocal(filepath.Join(tmpDir, "attachments"), name, data)
	}
	return defaultStageBinaryAttachment(name, "", data)
}

func defaultStageBinaryAttachment(name, _ string, data []byte) (string, error) {
	base, err := storage.TmpDir()
	if err != nil {
		base = filepath.Join(os.TempDir(), "sagittarius-tmp")
	}
	return writeStagedAttachmentLocal(filepath.Join(base, "attachments"), name, data)
}

func writeStagedAttachmentLocal(attachDir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(attachDir, attachmentDirPerm); err != nil {
		return "", fmt.Errorf("create attachments dir: %w", err)
	}
	dst := filepath.Join(attachDir, uniqueAttachmentFilename(name))
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, attachmentFilePerm)
	if err != nil {
		return "", fmt.Errorf("open attachment file: %w", err)
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("write attachment file: %w", writeErr)
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("close attachment file: %w", closeErr)
	}
	return dst, nil
}

func writeStagedAttachmentRemote(host tools.Host, attachDir, name string, data []byte) (string, error) {
	if err := host.MkdirAll(attachDir, attachmentDirPerm); err != nil {
		return "", fmt.Errorf("create remote attachments dir: %w", err)
	}
	dst := path.Join(attachDir, uniqueAttachmentFilename(name))
	if err := host.WriteFile(dst, data, attachmentFilePerm); err != nil {
		return "", fmt.Errorf("write remote attachment file: %w", err)
	}
	return dst, nil
}

func uniqueAttachmentFilename(rawName string) string {
	var randBuf [4]byte
	_, _ = rand.Read(randBuf[:])
	prefix := hex.EncodeToString(randBuf[:])
	return prefix + "-" + sanitizeAttachmentFilename(rawName)
}

func sanitizeAttachmentFilename(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	var b strings.Builder
	for i := 0; i < len(trimmed) && b.Len() < maxAttachmentNameByte; i++ {
		c := trimmed[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlnum || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	clean := strings.TrimLeft(b.String(), ".")
	if clean == "" {
		return "attachment.bin"
	}
	return clean
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func escapeXMLAttr(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
		"\n", " ",
		"\r", " ",
	)
	return r.Replace(s)
}
