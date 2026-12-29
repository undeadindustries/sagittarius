package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

const maxResumeMemberSummaryRunes = 1200

// PauseOutcome records the state captured when runAgentLoop parked cleanly in
// response to RequestPause. Callers (such as the daemon's teamCoordinator) read
// this right after the turn finishes to persist TeamPauseSnapshot.
type PauseOutcome struct {
	Paused        bool
	WroteInTurn   bool
	WasMidTurn    bool
	WasGoalActive bool
	OriginPrompt  string
	Note          string
}

// RequestPause asks an active runAgentLoop to finish its current tool round or
// model reply cleanly, run any registered pauseDrainHook, and park without
// canceling context or aborting in-flight tool work.
func (r *Runner) RequestPause(note string) {
	if r == nil {
		return
	}
	r.pauseMu.Lock()
	r.pauseRequested = true
	r.pauseNote = strings.TrimSpace(note)
	r.pauseMu.Unlock()
}

// ClearPauseRequest clears any pending graceful-pause request (for example when
// escalating to an immediate CancelTurn, exiting a turn, or starting a fresh turn).
func (r *Runner) ClearPauseRequest() {
	if r == nil {
		return
	}
	r.pauseMu.Lock()
	r.pauseRequested = false
	r.pauseNote = ""
	r.pauseMu.Unlock()
}

// PauseRequested reports whether a graceful pause has been requested for the
// current turn, along with the optional user note.
func (r *Runner) PauseRequested() (bool, string) {
	if r == nil {
		return false, ""
	}
	r.pauseMu.Lock()
	defer r.pauseMu.Unlock()
	return r.pauseRequested, r.pauseNote
}

// SetPauseDrainHook registers an optional hook invoked right before runAgentLoop
// parks on a graceful pause. The daemon uses this to wait for any wait=false
// async Team Member turns to reach a settled state before emitting EventTurnDone.
func (r *Runner) SetPauseDrainHook(fn func(ctx context.Context, emit func(ui.StreamEvent)) error) {
	if r == nil {
		return
	}
	r.pauseMu.Lock()
	r.pauseDrainHook = fn
	r.pauseMu.Unlock()
}

// SeedResumedTurnState carries pre-pause turn progress (such as wroteInTurn)
// into the next runAgentLoop so /goal stall detection credits file writes that
// occurred before the pause/reboot boundary.
func (r *Runner) SeedResumedTurnState(wroteInTurn bool) {
	if r == nil {
		return
	}
	r.pauseMu.Lock()
	r.seedWroteInTurn = wroteInTurn
	r.pauseMu.Unlock()
}

func (r *Runner) takeSeededWroteInTurn() bool {
	r.pauseMu.Lock()
	v := r.seedWroteInTurn
	r.seedWroteInTurn = false
	r.pauseMu.Unlock()
	return v
}

func (r *Runner) clearLastPauseOutcome() {
	r.pauseMu.Lock()
	r.lastPause = PauseOutcome{}
	r.pauseMu.Unlock()
}

func (r *Runner) recordPauseOutcome(out PauseOutcome) {
	r.pauseMu.Lock()
	r.lastPause = out
	r.pauseRequested = false
	r.pauseNote = ""
	r.pauseMu.Unlock()
}

// LastTurnPauseOutcome returns the pause outcome from the most recently
// completed turn (Paused == false if the turn ended normally, errored, or was
// hard-canceled).
func (r *Runner) LastTurnPauseOutcome() PauseOutcome {
	if r == nil {
		return PauseOutcome{}
	}
	r.pauseMu.Lock()
	defer r.pauseMu.Unlock()
	return r.lastPause
}

// ResetResponseChain clears provider-side response chaining state (such as
// OpenAI Responses previous_response_id) so a resumed turn sends complete
// history including trailing function_call_output items.
func (r *Runner) ResetResponseChain() {
	if r == nil {
		return
	}
	r.resetResponseChain()
}

// RecordHarnessResumeContext appends a hidden OriginHarness continuation context
// message to both Runner.history and the session JSONL before starting a
// user-steered resumed turn, keeping the user's visible chat bubble and /rewind
// anchor completely clean of internal harness metadata.
func (r *Runner) RecordHarnessResumeContext(text string) {
	trimmed := strings.TrimSpace(text)
	if r == nil || trimmed == "" {
		return
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:   provider.RoleUser,
		Origin: session.OriginHarness,
		Parts:  []provider.Part{{Text: trimmed}},
	})
	r.historyMu.Unlock()
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordHarnessMessage(trimmed)
	}
}

// ReactivateGoalForResume transitions a paused /goal back to StatusActive (or
// StatusInterviewing when InterviewPending is set) without zeroing TurnCount,
// extending MaxTurns only if the previous turn had already reached MaxTurns.
func (r *Runner) ReactivateGoalForResume(defaultStepTurns int) *goal.Goal {
	if r == nil {
		return nil
	}
	var snap *goal.Snapshot
	var cloned *goal.Goal
	interviewingChanged := false
	r.goalMu.Lock()
	if r.activeGoal != nil && r.activeGoal.Status != goal.StatusComplete {
		prevStatus := r.activeGoal.Status
		if defaultStepTurns > 0 && r.activeGoal.TurnCount >= r.activeGoal.MaxTurns {
			r.activeGoal.MaxTurns = r.activeGoal.TurnCount + defaultStepTurns
		}
		r.activeGoal.TokensBaseline = r.TotalSessionTokens()
		r.activeGoal.StallCount = 0
		r.activeGoal.Note = ""
		if r.activeGoal.InterviewPending {
			r.activeGoal.Status = goal.StatusInterviewing
		} else {
			r.activeGoal.Status = goal.StatusActive
		}
		interviewingChanged = (prevStatus == goal.StatusInterviewing) != (r.activeGoal.Status == goal.StatusInterviewing)
		snap = r.activeGoal.ToSnapshot()
		cloned = r.activeGoal.Clone()
	}
	r.goalMu.Unlock()
	if snap != nil && r.sessionRecorder != nil {
		if err := r.sessionRecorder.SetGoal(snap); err != nil {
			slog.Warn("session: failed to persist reactivated goal", "err", err)
		}
	}
	if interviewingChanged {
		r.refreshSystemAtRebuild("goal")
	}
	if cloned != nil {
		r.syncContextGauge()
	}
	return cloned
}

// maybeDrainAndPark checks whether a graceful pause was requested and, if so,
// invokes any registered pauseDrainHook, records PauseOutcome, and returns true
// so runAgentLoop can exit cleanly with OutcomePaused.
func (r *Runner) maybeDrainAndPark(
	ctx context.Context,
	emit func(ui.StreamEvent),
	userInput string,
	wroteInTurn bool,
	wasMidTurn bool,
) (parked bool, drainErr error) {
	req, note := r.PauseRequested()
	if !req || ctx.Err() != nil {
		return false, nil
	}

	r.pauseMu.Lock()
	hook := r.pauseDrainHook
	r.pauseMu.Unlock()
	if hook != nil {
		if err := hook(ctx, emit); err != nil {
			r.ClearPauseRequest()
			return false, err
		}
		if stillReq, _ := r.PauseRequested(); !stillReq || ctx.Err() != nil {
			return false, ctx.Err()
		}
	}

	r.goalMu.RLock()
	wasGoalActive := r.activeGoal != nil &&
		(r.activeGoal.Status == goal.StatusActive || r.activeGoal.Status == goal.StatusInterviewing)
	r.goalMu.RUnlock()

	r.clearThinkingCut()
	r.recordPauseOutcome(PauseOutcome{
		Paused:        true,
		WroteInTurn:   wroteInTurn,
		WasMidTurn:    wasMidTurn,
		WasGoalActive: wasGoalActive,
		OriginPrompt:  userInput,
		Note:          note,
	})
	return true, nil
}

// BuildPausedResumePrompt constructs the OriginHarness continuation prompt used
// when resuming a paused Team Lead session. It always produces a non-empty
// RoleUser text message (advancing the active-turn boundary cleanly for Gemini
// 3+/4 and Anthropic across cold restarts), includes a restart notice whenever
// the daemon/OS restarted while paused, surfaces any unreported async member
// completions harvested during drain (including SpillPath and UTF-8-safe
// truncation), and anchors /goal progress when active.
func BuildPausedResumePrompt(
	pause *session.TeamPauseSnapshot,
	activeGoal *goal.Goal,
	hostRestarted bool,
	pendingResults []session.TeamPendingResultSnapshot,
	userNote string,
) string {
	var b strings.Builder
	b.WriteString("[Session resumed after user pause]\n")
	if hostRestarted {
		b.WriteString("Environment note: The daemon or host machine restarted while paused. Any previously running background processes, dev servers, or terminal shells are no longer running—re-verify or restart them if needed.\n")
	}
	if len(pendingResults) > 0 {
		b.WriteString("\nCompleted background team member results harvested while pausing:\n")
		for _, pr := range pendingResults {
			name := pr.MemberName
			if name == "" {
				name = pr.MemberSessionID
			}
			fmt.Fprintf(&b, "- %s: %s", name, pr.Outcome)
			if len(pr.ChangedFiles) > 0 {
				fmt.Fprintf(&b, " (%d changed file(s): %s)", len(pr.ChangedFiles), strings.Join(pr.ChangedFiles, ", "))
			}
			if pr.PlanPath != "" {
				if pr.PlanSHA256 != "" {
					fmt.Fprintf(&b, " [plan: %s sha256=%s]", pr.PlanPath, pr.PlanSHA256)
				} else {
					fmt.Fprintf(&b, " [plan: %s]", pr.PlanPath)
				}
			}
			if pr.SpillPath != "" {
				fmt.Fprintf(&b, " [full reply spill file: %s]", pr.SpillPath)
			}
			b.WriteByte('\n')
			if strings.TrimSpace(pr.TurnError) != "" {
				fmt.Fprintf(&b, "  error: %s\n", strings.TrimSpace(pr.TurnError))
			} else if strings.TrimSpace(pr.Response) != "" {
				summary := truncateRunes(strings.TrimSpace(pr.Response), maxResumeMemberSummaryRunes)
				fmt.Fprintf(&b, "  summary: %s\n", summary)
			}
		}
	}
	if activeGoal != nil {
		switch activeGoal.Status {
		case goal.StatusActive:
			fmt.Fprintf(&b, "\nActive /goal (Turn %d/%d): %s\n", activeGoal.TurnCount, activeGoal.MaxTurns, activeGoal.Objective)
			if activeGoal.SpecPath != "" {
				fmt.Fprintf(&b, "Spec file: %s\n", activeGoal.SpecPath)
			}
			if passed, total := activeGoal.CriteriaProgress(); total > 0 {
				fmt.Fprintf(&b, "Acceptance Criteria Progress: %d/%d passed\n", passed, total)
				if rem := activeGoal.UncheckedCriteria(); len(rem) > 0 {
					b.WriteString("Remaining unchecked criteria:\n")
					for _, c := range rem {
						fmt.Fprintf(&b, "- [ ] [%s] (%s) %s\n", c.ID, c.Category, c.Description)
					}
				}
			}
		case goal.StatusInterviewing:
			fmt.Fprintf(&b, "\nActive /goal discovery interview: %s\nContinue the discovery interview from where it paused.\n", activeGoal.Objective)
		}
	}
	if trimmed := strings.TrimSpace(userNote); trimmed != "" {
		fmt.Fprintf(&b, "\nUser steering note on resume:\n%s\n", trimmed)
	}
	if pause != nil && pause.WasMidTurn {
		b.WriteString("\nContinue seamlessly from the tool results and team state above without redoing completed work.")
	} else {
		b.WriteString("\nContinue seamlessly from where work left off without redoing completed work.")
	}
	return b.String()
}
