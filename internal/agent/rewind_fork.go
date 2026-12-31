package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// RewindResult summarizes the outcome of Runner.RewindLastTurns.
type RewindResult struct {
	PromptText    string
	TurnsRemoved  int
	RevertedFiles []string
	UndoWarnings  []string
}

// SnapshotForForkUpTo returns a sanitized history snapshot covering the
// conversation up through 1-based user turn upToTurn (or upToMsgID when set).
// When both selectors are empty/non-positive, it delegates to SnapshotForFork.
// Passing fullRecord (loaded from the session JSONL) lets forks target turns
// that context compression has already evicted from in-memory Runner history.
func (r *Runner) SnapshotForForkUpTo(
	fullRecord *session.ConversationRecord,
	upToTurn int,
	upToMsgID string,
) (ForkSnapshot, error) {
	if r == nil {
		return ForkSnapshot{}, nil
	}
	upToMsgID = strings.TrimSpace(upToMsgID)
	if upToTurn <= 0 && upToMsgID == "" {
		return r.SnapshotForFork(), nil
	}

	if fullRecord != nil && len(fullRecord.Messages) > 0 {
		msgs, err := sliceRecordThroughTurn(fullRecord, upToTurn, upToMsgID)
		if err != nil {
			return ForkSnapshot{}, err
		}
		// Copy the record without LastCompaction when the fork point precedes
		// or crosses the compaction boundary so pre-compaction turns replay intact.
		sub := *fullRecord
		sub.Messages = msgs
		if sub.LastCompaction != nil && sub.LastCompaction.MessageIndex > len(msgs) {
			sub.LastCompaction = nil
		}
		provMsgs := session.ConvertToProviderHistory(&sub)
		preview := extractForkPreview(provMsgs)
		return ForkSnapshot{
			Messages:            sanitizeHistoryForFork(provMsgs),
			BranchedDuringTurn:  r.TurnActive(),
			BranchedFromPreview: preview,
		}, nil
	}

	// Fallback for temporary / unpersisted sessions: slice in-memory history.
	r.historyMu.RLock()
	cloned := provider.CloneMessages(r.history)
	branchedDuringTurn := r.TurnActive()
	r.historyMu.RUnlock()

	sliced, err := sliceProviderHistoryThroughTurn(cloned, upToTurn)
	if err != nil {
		return ForkSnapshot{}, err
	}
	return ForkSnapshot{
		Messages:            sanitizeHistoryForFork(sliced),
		BranchedDuringTurn:  branchedDuringTurn,
		BranchedFromPreview: extractForkPreview(sliced),
	}, nil
}

// RewindLastTurns rewinds an idle runner back to immediately before 1-based
// user turn targetTurn (capped at protocol.MaxRewindTurnsBack recent prompts).
// When undoFiles is true and snapshots are active, it performs a best-effort
// LIFO undo of tracked agent file edits from targetTurn onward.
func (r *Runner) RewindLastTurns(
	targetTurn int,
	targetMsgID string,
	undoFiles bool,
) (RewindResult, error) {
	if r == nil {
		return RewindResult{}, errors.New("rewind: runner is nil")
	}
	if targetTurn <= 0 {
		return RewindResult{}, errors.New("rewind: targetTurn must be >= 1")
	}
	if !r.turnActive.CompareAndSwap(false, true) {
		return RewindResult{}, ErrSwitchDuringTurn
	}
	defer r.turnActive.Store(false)

	targetMsgID = strings.TrimSpace(targetMsgID)
	effectiveTurn := targetTurn
	var out RewindResult

	if r.sessionRecorder != nil && r.sessionRecorder.LiveFilePath() != "" {
		recPath := r.sessionRecorder.LiveFilePath()
		full, err := session.LoadSession(recPath)
		if err != nil {
			return RewindResult{}, fmt.Errorf("rewind: load session: %w", err)
		}
		userIndices := userTurnMessageIndices(full.Messages)
		totalTurns := len(userIndices)
		if totalTurns == 0 {
			return RewindResult{}, errors.New("rewind: conversation has no user turns")
		}
		resolvedTurn, msgIdx, err := resolveRewindTarget(full.Messages, userIndices, targetTurn, targetMsgID)
		if err != nil {
			return RewindResult{}, err
		}
		effectiveTurn = resolvedTurn
		turnsBack := totalTurns - resolvedTurn + 1
		if turnsBack > protocol.MaxRewindTurnsBack {
			return RewindResult{}, fmt.Errorf(
				"rewind is limited to the last %d prompts (requested %d back); use Fork from Here instead",
				protocol.MaxRewindTurnsBack, turnsBack,
			)
		}

		targetMsg := full.Messages[msgIdx]
		out.PromptText = extractRecordUserText(targetMsg)
		out.TurnsRemoved = turnsBack

		if err := r.sessionRecorder.RecordRewind(targetMsg.ID); err != nil {
			return RewindResult{}, fmt.Errorf("rewind: persist $rewindTo: %w", err)
		}
		trimmed, err := session.LoadSession(recPath)
		if err != nil {
			return RewindResult{}, fmt.Errorf("rewind: reload trimmed session: %w", err)
		}
		r.ReplaceHistory(session.ConvertToProviderHistory(trimmed), trimmed.SessionGrants)
		r.historyMu.Lock()
		r.userTurnCount = effectiveTurn - 1
		r.historyMu.Unlock()
		r.SeedCalibrationFromRecord(trimmed)
	} else {
		// Unpersisted / memory-only session fallback.
		r.historyMu.RLock()
		hist := provider.CloneMessages(r.history)
		r.historyMu.RUnlock()

		userIndices := providerUserTurnIndices(hist)
		totalTurns := len(userIndices)
		if totalTurns == 0 || targetTurn > totalTurns {
			return RewindResult{}, fmt.Errorf("rewind: turn %d out of range (1..%d)", targetTurn, totalTurns)
		}
		turnsBack := totalTurns - targetTurn + 1
		if turnsBack > protocol.MaxRewindTurnsBack {
			return RewindResult{}, fmt.Errorf(
				"rewind is limited to the last %d prompts (requested %d back); use Fork from Here instead",
				protocol.MaxRewindTurnsBack, turnsBack,
			)
		}
		cutIdx := userIndices[targetTurn-1]
		out.PromptText = extractProviderUserText(hist[cutIdx])
		out.TurnsRemoved = turnsBack
		r.ReplaceHistory(hist[:cutIdx], nil)
		r.historyMu.Lock()
		r.userTurnCount = effectiveTurn - 1
		r.historyMu.Unlock()
	}

	if r.snap != nil {
		if undoFiles {
			reverted, warnings, err := r.snap.UndoFromTurnBestEffort(effectiveTurn)
			if err != nil {
				out.UndoWarnings = append(out.UndoWarnings, err.Error())
			} else {
				out.RevertedFiles = reverted
				out.UndoWarnings = warnings
			}
		} else {
			r.snap.DetachTurnsFrom(effectiveTurn)
		}
	}

	return out, nil
}

func isUserTurnMessageRecord(msg *session.MessageRecord) bool {
	if msg == nil || msg.Type != session.MessageTypeUser || msg.Origin == "harness" {
		return false
	}
	var sb strings.Builder
	hasInline := false
	for _, p := range msg.Content {
		if p.Text != "" {
			if sb.Len() > 0 {
				sb.WriteByte('\n')
			}
			sb.WriteString(p.Text)
		}
		if p.InlineData != nil {
			hasInline = true
		}
	}
	text := strings.TrimSpace(sb.String())
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "?") {
		return false
	}
	return text != "" || hasInline
}

func userTurnMessageIndices(msgs []session.MessageRecord) []int {
	var out []int
	for i := range msgs {
		if isUserTurnMessageRecord(&msgs[i]) {
			out = append(out, i)
		}
	}
	return out
}

func sliceRecordThroughTurn(
	rec *session.ConversationRecord,
	upToTurn int,
	upToMsgID string,
) ([]session.MessageRecord, error) {
	userIndices := userTurnMessageIndices(rec.Messages)
	if len(userIndices) == 0 {
		return nil, errors.New("fork: conversation has no user turns")
	}
	turnIdx := -1 // 0-based index into userIndices
	if upToMsgID != "" {
		for ti, mi := range userIndices {
			if rec.Messages[mi].ID == upToMsgID {
				turnIdx = ti
				break
			}
		}
	}
	if turnIdx < 0 {
		if upToTurn < 1 || upToTurn > len(userIndices) {
			return nil, fmt.Errorf("fork: turn %d out of range (1..%d)", upToTurn, len(userIndices))
		}
		turnIdx = upToTurn - 1
	}
	endExclusive := len(rec.Messages)
	if turnIdx+1 < len(userIndices) {
		endExclusive = userIndices[turnIdx+1]
	}
	out := make([]session.MessageRecord, endExclusive)
	copy(out, rec.Messages[:endExclusive])
	return out, nil
}

func resolveRewindTarget(
	msgs []session.MessageRecord,
	userIndices []int,
	targetTurn int,
	targetMsgID string,
) (resolvedTurn int, msgIdx int, err error) {
	if targetMsgID != "" {
		for ti, mi := range userIndices {
			if msgs[mi].ID == targetMsgID {
				return ti + 1, mi, nil
			}
		}
	}
	if targetTurn < 1 || targetTurn > len(userIndices) {
		return 0, 0, fmt.Errorf("rewind: turn %d out of range (1..%d)", targetTurn, len(userIndices))
	}
	return targetTurn, userIndices[targetTurn-1], nil
}

func isSlashOrQuestionText(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, "/") || strings.HasPrefix(t, "?")
}

// CountRecordUserTurns returns the number of genuine 1-based user turns in a
// persisted session record, matching transcript anchors and RewindLastTurns.
func CountRecordUserTurns(msgs []session.MessageRecord) int {
	return len(userTurnMessageIndices(msgs))
}

func isUserTurnProviderMessage(m provider.Message) bool {
	if m.Role != provider.RoleUser || m.Origin == session.OriginHarness || messageIsOnlyFunctionResponses(m) {
		return false
	}
	text := extractProviderUserText(m)
	if isSlashOrQuestionText(text) {
		return false
	}
	return text != "" || messageHasInlineData(m)
}

func providerUserTurnIndices(msgs []provider.Message) []int {
	var out []int
	for i, m := range msgs {
		if isUserTurnProviderMessage(m) {
			out = append(out, i)
		}
	}
	return out
}

func sliceProviderHistoryThroughTurn(msgs []provider.Message, upToTurn int) ([]provider.Message, error) {
	userIndices := providerUserTurnIndices(msgs)
	if len(userIndices) == 0 {
		return nil, errors.New("fork: conversation has no user turns")
	}
	if upToTurn < 1 || upToTurn > len(userIndices) {
		return nil, fmt.Errorf("fork: turn %d out of range (1..%d)", upToTurn, len(userIndices))
	}
	endExclusive := len(msgs)
	if upToTurn < len(userIndices) {
		endExclusive = userIndices[upToTurn]
	}
	return msgs[:endExclusive], nil
}

func messageHasInlineData(m provider.Message) bool {
	for _, p := range m.Parts {
		if p.InlineData != nil {
			return true
		}
	}
	return false
}

func extractRecordUserText(msg session.MessageRecord) string {
	var sb strings.Builder
	for _, p := range msg.Content {
		if p.Text == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(p.Text)
	}
	return strings.TrimSpace(sb.String())
}

func extractProviderUserText(m provider.Message) string {
	var sb strings.Builder
	for _, p := range m.Parts {
		if p.Text == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(p.Text)
	}
	return strings.TrimSpace(sb.String())
}
