package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	teamPauseStateNone    = ""
	teamPauseStatePausing = "pausing"
	teamPauseStatePaused  = "paused"
)

var errGoalPauseNoop = errors.New("goal already non-active")

func newDaemonBootID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("boot-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}

// splitTeamSubcommand normalizes both path=["team","pause"] args="note" and
// path=["team"] args="pause note" into (subcommand, remainingArgs).
func splitTeamSubcommand(path []string, args string) (string, string) {
	if len(path) >= 2 {
		return strings.ToLower(strings.TrimSpace(path[1])), strings.TrimSpace(args)
	}
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return "", ""
	}
	fields := strings.Fields(trimmed)
	head := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	return head, rest
}

// IsPaused reports whether sessionID is a live Team Lead currently parked in a
// durable Paused state.
func (tc *teamCoordinator) IsPaused(sessionID string) bool {
	if tc == nil || sessionID == "" {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	ts := tc.teams[sessionID]
	return ts != nil && ts.active && ts.pauseSnap != nil
}

// IsPausing reports whether sessionID is currently draining active work toward
// a graceful Pause boundary.
func (tc *teamCoordinator) IsPausing(sessionID string) bool {
	if tc == nil || sessionID == "" {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	ts := tc.teams[sessionID]
	return ts != nil && ts.active && ts.pausing
}

func cancelTeamDrainLocked(ts *teamState) {
	if ts == nil {
		return
	}
	if ts.drainCancel != nil {
		ts.drainCancel()
		ts.drainCancel = nil
	}
}

// pauseWaitingSummaryLocked summarizes which leased members are still finishing
// their current step or awaiting human tool approval during a graceful drain.
// Caller must hold tc.mu.
func pauseWaitingSummaryLocked(ts *teamState) string {
	if ts == nil {
		return ""
	}
	var approvals []string
	var running []string
	for _, m := range ts.members {
		if m.activeTurn == nil || !m.activeTurn.running || m.activeTurn.question != nil {
			continue
		}
		name := strings.TrimSpace(m.name)
		if name == "" {
			name = m.memberID
		}
		if m.pendingConfirmCount > 0 {
			approvals = append(approvals, name)
		} else {
			running = append(running, name)
		}
	}
	sort.Strings(approvals)
	sort.Strings(running)
	if len(approvals) > 0 {
		return "approval for " + strings.Join(approvals, ", ")
	}
	if len(running) > 0 {
		return strings.Join(running, ", ")
	}
	return ""
}

// hasInFlightMembersLocked reports whether any leased member has a running or
// queued turn that has not yet reached a reporting boundary. Caller holds tc.mu.
func hasInFlightMembersLocked(ts *teamState) bool {
	if ts == nil {
		return false
	}
	for _, m := range ts.members {
		if m.activeTurn != nil && m.activeTurn.running && m.activeTurn.question == nil {
			return true
		}
	}
	return false
}

// RequestPause requests a graceful drain-and-park on a Team Lead session.
// Unlike CancelTurn, it never cancels active contexts or aborts running Team
// Members; it lets the current tool round and any wait=false members finish
// cleanly, then persists TeamPauseSnapshot to disk.
func (tc *teamCoordinator) RequestPause(leadMS *managedSession, turnID, note string) (string, error) {
	if tc == nil || leadMS == nil || leadMS.eng == nil || leadMS.eng.Runner == nil {
		return "", &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "session is not ready",
		}
	}
	if leadMS.eng.Runner.InteractionMode() != modes.ModeTeamLead {
		return "", &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "graceful pause is only supported in team-lead mode",
		}
	}
	if err := tc.EnsureLeadInitialized(leadMS.ctx, leadMS); err != nil {
		return "", err
	}

	leadMS.mu.Lock()
	activeTurn := leadMS.activeTurnID
	leadMS.mu.Unlock()
	if turnID != "" && activeTurn != "" && activeTurn != turnID {
		return teamPauseStateNone, nil
	}

	trimmedNote := strings.TrimSpace(note)
	leadMS.clearPendingModeSwitch()

	var state string
	var needAsyncDrain bool
	var drainCtx context.Context
	var drainCancel context.CancelFunc

	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return "", fmt.Errorf("team state not initialized")
	}
	switch {
	case ts.pauseSnap != nil && activeTurn == "":
		state = teamPauseStatePaused
	case activeTurn != "":
		cancelTeamDrainLocked(ts)
		ts.pausing = true
		ts.pauseNote = trimmedNote
		ts.pauseSnap = nil
		state = teamPauseStatePausing
	case hasInFlightMembersLocked(ts):
		// Lead itself is idle, but wait=false background members are still running.
		wasPausing := ts.pausing
		ts.pausing = true
		ts.pauseNote = trimmedNote
		ts.pauseSnap = nil
		state = teamPauseStatePausing
		if !wasPausing {
			drainCtx, drainCancel = context.WithCancel(leadMS.ctx)
			ts.drainCancel = drainCancel
			needAsyncDrain = true
		}
	default:
		// Both Lead and all leased members are idle: park immediately.
		cancelTeamDrainLocked(ts)
		ts.pausing = false
		ts.pauseNote = ""
		wasGoalActive := false
		if g := leadMS.eng.Runner.Goal(); g != nil && (g.Status == goal.StatusActive || g.Status == goal.StatusInterviewing) {
			wasGoalActive = true
		}
		ts.pauseSnap = &session.TeamPauseSnapshot{
			PausedAt:      time.Now().UTC().Format(time.RFC3339),
			DaemonBootID:  tc.bootID,
			WasGoalActive: wasGoalActive,
			WasMidTurn:    false,
			Note:          trimmedNote,
		}
		state = teamPauseStatePaused
	}
	tc.mu.Unlock()

	if activeTurn != "" {
		leadMS.eng.Runner.RequestPause(trimmedNote)
	}
	if state == teamPauseStatePaused {
		tc.pauseGoalIfActive(leadMS, trimmedNote)
		tc.persistTeamState(leadMS)
	}
	leadMS.emitCurrentStatus()
	tc.OnSessionTurnStateChanged(leadMS.id)

	if needAsyncDrain {
		wasGoalActive := false
		if g := leadMS.eng.Runner.Goal(); g != nil && (g.Status == goal.StatusActive || g.Status == goal.StatusInterviewing) {
			wasGoalActive = true
		}
		// Hold leadMS.mu around bgWG.Go so Add never races Close's bgWG.Wait.
		leadMS.mu.Lock()
		if leadMS.closed || leadMS.ctx.Err() != nil {
			leadMS.mu.Unlock()
			drainCancel()
			tc.AbortPauseOnCancel(leadMS.id)
			return teamPauseStateNone, nil
		}
		leadMS.bgWG.Go(func() {
			defer drainCancel()
			if err := tc.DrainForPause(drainCtx, leadMS, nil); err != nil {
				return
			}
			tc.CompletePause(leadMS, agent.PauseOutcome{
				Paused:        true,
				WasGoalActive: wasGoalActive,
				Note:          trimmedNote,
			})
			leadMS.emitCurrentStatus()
		})
		leadMS.mu.Unlock()
	}
	return state, nil
}

// DrainForPause waits until every in-flight leased member turn reaches a
// settled or question state, updating TeamLeadStatus.PauseWaitingOn as members
// finish. If ctx is canceled or ts.pausing is cleared (for example when the
// user clicks "Stop Now"), DrainForPause returns context.Canceled immediately.
func (tc *teamCoordinator) DrainForPause(ctx context.Context, leadMS *managedSession, emit func(ui.StreamEvent)) error {
	if tc == nil || leadMS == nil {
		return nil
	}
	lastWaiting := ""
	for {
		tc.mu.Lock()
		ts := tc.teams[leadMS.id]
		if ts == nil || !ts.pausing {
			tc.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			return context.Canceled
		}
		if !hasInFlightMembersLocked(ts) {
			tc.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		}
		waiting := pauseWaitingSummaryLocked(ts)
		ch := ts.notifyCh
		tc.mu.Unlock()

		if waiting != lastWaiting {
			lastWaiting = waiting
			leadMS.emitCurrentStatus()
			if emit != nil && waiting != "" {
				emit(ui.StreamEvent{
					Type: ui.StreamInfo,
					Text: fmt.Sprintf("Pausing — waiting on %s…", waiting),
				})
			}
		}

		select {
		case <-ctx.Done():
			tc.AbortPauseOnCancel(leadMS.id)
			return ctx.Err()
		case <-ch:
		}
	}
}

// CompletePause transitions a draining Team Lead session into durable Paused
// state and persists TeamPauseSnapshot (plus unreported wait=false results and
// any pending member ask_user questions) to JSONL.
func (tc *teamCoordinator) CompletePause(leadMS *managedSession, outcome agent.PauseOutcome) {
	if tc == nil || leadMS == nil || !outcome.Paused {
		return
	}
	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil || !ts.pausing {
		tc.mu.Unlock()
		return
	}
	note := strings.TrimSpace(outcome.Note)
	if note == "" {
		note = ts.pauseNote
	}
	cancelTeamDrainLocked(ts)
	ts.pausing = false
	ts.pauseNote = ""
	ts.pauseSnap = &session.TeamPauseSnapshot{
		PausedAt:      time.Now().UTC().Format(time.RFC3339),
		DaemonBootID:  tc.bootID,
		OriginPrompt:  outcome.OriginPrompt,
		WroteInTurn:   outcome.WroteInTurn,
		WasGoalActive: outcome.WasGoalActive,
		WasMidTurn:    outcome.WasMidTurn,
		Note:          note,
	}
	tc.mu.Unlock()

	tc.pauseGoalIfActive(leadMS, note)
	tc.persistTeamState(leadMS)
	tc.OnSessionTurnStateChanged(leadMS.id)
}

// AbortPauseOnCancel clears any in-progress drain state when the user escalates
// to immediate CancelTurn ("Stop Now") or when a turn exits without parking.
func (tc *teamCoordinator) AbortPauseOnCancel(leadSessionID string) {
	if tc == nil || leadSessionID == "" {
		return
	}
	changed := false
	tc.mu.Lock()
	if ts := tc.teams[leadSessionID]; ts != nil && (ts.pausing || ts.drainCancel != nil) {
		cancelTeamDrainLocked(ts)
		ts.pausing = false
		ts.pauseNote = ""
		ts.broadcastLocked()
		changed = true
	}
	tc.mu.Unlock()
	if changed {
		tc.OnSessionTurnStateChanged(leadSessionID)
	}
}

// ClearPausedState clears durable and in-memory pause state and pending async
// results (used on Rewind, /clear, non-resume slash turns, or DeactivateLead).
func (tc *teamCoordinator) ClearPausedState(leadMS *managedSession) {
	if tc == nil || leadMS == nil {
		return
	}
	if leadMS.eng != nil && leadMS.eng.Runner != nil {
		leadMS.eng.Runner.ClearPauseRequest()
	}
	changed := false
	tc.mu.Lock()
	if ts := tc.teams[leadMS.id]; ts != nil {
		if ts.pausing || ts.pauseSnap != nil || ts.pauseNote != "" || len(ts.pendingResults) > 0 || ts.drainCancel != nil {
			cancelTeamDrainLocked(ts)
			ts.pausing = false
			ts.pauseNote = ""
			ts.pauseSnap = nil
			ts.pendingResults = nil
			ts.broadcastLocked()
			changed = true
		}
	}
	tc.mu.Unlock()
	if changed {
		tc.persistTeamState(leadMS)
	}
}

func (tc *teamCoordinator) pauseGoalIfActive(leadMS *managedSession, note string) {
	if leadMS == nil || leadMS.eng == nil || leadMS.eng.Runner == nil {
		return
	}
	_ = leadMS.eng.Runner.UpdateGoal(func(g *goal.Goal) error {
		if g.Status != goal.StatusActive && g.Status != goal.StatusInterviewing {
			return errGoalPauseNoop
		}
		if g.Status == goal.StatusInterviewing {
			g.InterviewPending = true
		}
		g.Status = goal.StatusPaused
		if strings.TrimSpace(note) != "" {
			g.Note = "Paused by user: " + strings.TrimSpace(note)
		} else {
			g.Note = "Paused by user"
		}
		return nil
	})
}

// ResumePaused clears the parked Pause state on leadMS, restores /goal when
// WasGoalActive or forceGoal is set, resets provider response chaining (OpenAI
// Responses safety), seeds pre-pause wroteInTurn, harvests unreported wait=false
// results, and starts the resumed turn. When userBlocks or userNote are supplied,
// the internal continuation context is recorded separately as OriginHarness so
// only the user's clean steering message and attachments appear in scrollback,
// transcripts, and /rewind.
func (tc *teamCoordinator) ResumePaused(
	ctx context.Context,
	leadMS *managedSession,
	userBlocks []protocol.ContentBlock,
	userNote string,
	clientID string,
	origin string,
	forceGoal bool,
) (string, error) {
	if tc == nil || leadMS == nil || leadMS.eng == nil || leadMS.eng.Runner == nil {
		return "", &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "session is not ready",
		}
	}
	if leadMS.HasActiveTurn() || tc.IsPausing(leadMS.id) {
		return "", &jsonrpc.RPCError{
			Code:    protocol.ErrCodeTurnInProgress,
			Message: "a turn is already in progress",
		}
	}

	var pauseCopy *session.TeamPauseSnapshot
	var pending []session.TeamPendingResultSnapshot

	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil || ts.pauseSnap == nil {
		tc.mu.Unlock()
		return "", &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "session is not paused",
		}
	}
	cp := *ts.pauseSnap
	pauseCopy = &cp
	if len(ts.pendingResults) > 0 {
		pending = append([]session.TeamPendingResultSnapshot(nil), ts.pendingResults...)
		ts.pendingResults = nil
	}
	for _, m := range ts.members {
		if m.activeTurn != nil && !m.activeTurn.running && !m.activeTurn.reported {
			m.activeTurn.reported = true
			recID := m.recordID
			if recID == "" {
				recID = m.memberID
			}
			pending = append(pending, session.TeamPendingResultSnapshot{
				MemberSessionID: recID,
				MemberName:      m.name,
				Outcome:         m.activeTurn.outcome,
				Response:        m.activeTurn.response,
				TurnError:       m.activeTurn.turnErr,
				SpillPath:       m.activeTurn.spillPath,
				ChangedFiles:    append([]string(nil), m.activeTurn.changedFiles...),
				PlanPath:        m.activeTurn.planPath,
				PlanSHA256:      m.activeTurn.planSHA256,
			})
		}
	}
	cancelTeamDrainLocked(ts)
	ts.pausing = false
	ts.pauseNote = ""
	ts.pauseSnap = nil
	tc.mu.Unlock()

	tc.persistTeamState(leadMS)

	runner := leadMS.eng.Runner
	runner.ClearPauseRequest()
	runner.ResetResponseChain()
	runner.SeedResumedTurnState(pauseCopy.WroteInTurn)

	var activeGoal *goal.Goal
	if g := runner.Goal(); g != nil && (pauseCopy.WasGoalActive || forceGoal) {
		stepTurns := 25
		if s := leadMS.eng.Docs.Merged(); s != nil && s.Sagittarius != nil && s.Sagittarius.Goal != nil && s.Sagittarius.Goal.MaxTurns != nil && *s.Sagittarius.Goal.MaxTurns > 0 {
			stepTurns = *s.Sagittarius.Goal.MaxTurns
		}
		activeGoal = runner.ReactivateGoalForResume(stepTurns)
	}

	hostRestarted := pauseCopy.DaemonBootID != "" && pauseCopy.DaemonBootID != tc.bootID
	harnessText := agent.BuildPausedResumePrompt(pauseCopy, activeGoal, hostRestarted, pending, "")

	var blocks []protocol.ContentBlock
	effectiveOrigin := session.OriginHarness
	trimmedNote := strings.TrimSpace(userNote)
	switch {
	case len(userBlocks) > 0:
		runner.RecordHarnessResumeContext(harnessText)
		blocks = userBlocks
		effectiveOrigin = strings.TrimSpace(origin)
	case trimmedNote != "":
		runner.RecordHarnessResumeContext(harnessText)
		blocks = []protocol.ContentBlock{{Type: protocol.ContentText, Text: trimmedNote}}
		effectiveOrigin = strings.TrimSpace(origin)
	default:
		blocks = []protocol.ContentBlock{{Type: protocol.ContentText, Text: harnessText}}
	}

	turnID, err := leadMS.StartPromptWithMeta(ctx, blocks, clientID, effectiveOrigin)
	if err != nil {
		tc.mu.Lock()
		if ts := tc.teams[leadMS.id]; ts != nil && ts.pauseSnap == nil {
			ts.pauseSnap = pauseCopy
			if len(pending) > 0 && len(userBlocks) == 0 && trimmedNote == "" {
				ts.pendingResults = pending
			}
		}
		tc.mu.Unlock()
		tc.persistTeamState(leadMS)
		leadMS.emitCurrentStatus()
		return "", err
	}
	leadMS.emitCurrentStatus()
	return turnID, nil
}
