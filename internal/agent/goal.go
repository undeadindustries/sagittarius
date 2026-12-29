package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

const (
	// maxEvaluatorTurnImages caps how many recent in-memory tool screenshots
	// are forwarded directly to the evaluator child per turn.
	maxEvaluatorTurnImages = 4
	// maxGoalStallTurns pauses an autonomous goal after this many consecutive
	// worker turns with zero file writes and zero newly-passing criteria.
	maxGoalStallTurns = 5
	// goalCheckCommandTimeout bounds each deterministic backtick check command.
	goalCheckCommandTimeout = 30 * time.Second
	// goalCheckOutputTailBytes caps captured output per deterministic check.
	goalCheckOutputTailBytes = 4000
)

func emitGoalStream(ctx context.Context, out chan<- ui.StreamEvent, ev ui.StreamEvent) {
	if out == nil {
		return
	}
	select {
	case <-ctx.Done():
	case out <- ev:
	}
}

// SetGoalTurnBoundaryHook registers an optional callback invoked between
// autonomous /goal turns (right before goal evaluation and before continuing
// to the next worker turn) when no provider stream or tool call is running.
// Daemon sessions use this to flush staged next-turn settings so mid-goal
// Orchestrator, subagent, evaluator, or model edits take effect immediately.
func (r *Runner) SetGoalTurnBoundaryHook(fn func(context.Context)) {
	r.goalMu.Lock()
	r.goalTurnBoundaryHook = fn
	r.goalMu.Unlock()
}

func (r *Runner) invokeGoalTurnBoundaryHook(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	r.goalMu.RLock()
	fn := r.goalTurnBoundaryHook
	r.goalMu.RUnlock()
	if fn != nil {
		fn(ctx)
	}
}

// parkGoalForPlanReview transitions an active /goal into StatusBlocked when
// the model called present_plan in this turn so the autonomous goal loop waits
// for human review rather than immediately evaluating and continuing.
func (r *Runner) parkGoalForPlanReview(ctx context.Context, out chan<- ui.StreamEvent) bool {
	r.goalMu.Lock()
	if r.activeGoal == nil || r.activeGoal.Status != goal.StatusActive {
		r.goalMu.Unlock()
		return false
	}
	r.activeGoal.Status = goal.StatusBlocked
	r.activeGoal.Note = "awaiting user plan review"
	snap := r.activeGoal.ToSnapshot()
	r.goalMu.Unlock()

	if r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetGoal(snap)
	}
	r.syncContextGauge()
	emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamStatusSync})
	return true
}

// ResumeBlockedGoalForPlanProceed reactivates a goal parked in StatusBlocked
// when the user explicitly approves a presented plan. It returns a rollback
// closure that restores the prior status and note if starting the turn fails.
func (r *Runner) ResumeBlockedGoalForPlanProceed() func() {
	r.goalMu.Lock()
	if r.activeGoal == nil || r.activeGoal.Status != goal.StatusBlocked {
		r.goalMu.Unlock()
		return nil
	}
	prevStatus := r.activeGoal.Status
	prevNote := r.activeGoal.Note
	r.activeGoal.Status = goal.StatusActive
	r.activeGoal.Note = "plan approved by user"
	snap := r.activeGoal.ToSnapshot()
	r.goalMu.Unlock()

	if r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetGoal(snap)
	}
	r.syncContextGauge()
	return func() {
		r.goalMu.Lock()
		if r.activeGoal != nil {
			r.activeGoal.Status = prevStatus
			r.activeGoal.Note = prevNote
			snap := r.activeGoal.ToSnapshot()
			r.goalMu.Unlock()
			if r.sessionRecorder != nil {
				_ = r.sessionRecorder.SetGoal(snap)
			}
			r.syncContextGauge()
			return
		}
		r.goalMu.Unlock()
	}
}

// evaluateGoalTurn evaluates the active goal, if any, and returns true if the
// loop should continue to the next iteration. It emits appropriate stream events.
func (r *Runner) evaluateGoalTurn(ctx context.Context, out chan<- ui.StreamEvent, lastAssistantText string, wroteInTurn bool) bool {
	r.goalMu.RLock()
	active := r.activeGoal != nil && r.activeGoal.Status == goal.StatusActive
	r.goalMu.RUnlock()

	if !active {
		return false
	}

	// Flush any staged mid-turn settings (e.g. Utility/evaluator model or
	// Orchestrator toggle) before resolving evaluator settings and running
	// the evaluator child.
	r.invokeGoalTurnBoundaryHook(ctx)

	r.goalMu.Lock()
	if r.activeGoal == nil || r.activeGoal.Status != goal.StatusActive {
		r.goalMu.Unlock()
		return false
	}
	r.activeGoal.TurnCount++
	g := r.activeGoal.Clone()
	snap := r.activeGoal.ToSnapshot()
	r.goalMu.Unlock()

	if r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetGoal(snap)
	}

	// Notify status change to UI (footer + daemon status sync)
	r.syncContextGauge()
	emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamStatusSync})

	settings := r.settingsSnapshot()
	timeoutSecs := goal.DefaultEvaluatorTimeoutSeconds
	if settings != nil && settings.Sagittarius != nil && settings.Sagittarius.Goal != nil && settings.Sagittarius.Goal.EvaluatorTimeout != nil && *settings.Sagittarius.Goal.EvaluatorTimeout > 0 {
		timeoutSecs = *settings.Sagittarius.Goal.EvaluatorTimeout
	}

	if !r.hasDedicatedEvaluator() {
		r.evaluatorSelfJudgeWarned.Do(func() {
			emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamInfo, Text: "Evaluator: " + r.GoalEvaluatorLabel()})
		})
	}
	if r.evaluatorUsesEnterpriseWire() {
		r.evaluatorEnterpriseWarned.Do(func() {
			emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamInfo, Text: enterpriseEvaluatorWarningText})
		})
	}

	early, limitStatus, stop := goal.CheckCapsWithTokens(g, r.TotalSessionTokens())
	if stop {
		r.recordGoalCapStop(early, limitStatus)
		r.syncContextGauge()
		emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamStatusSync})
		emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamInfo, Text: fmt.Sprintf("Goal paused/blocked: %s (run '/goal resume' to continue or '/goal clear' to dismiss)", early.Reason)})
		return false
	}

	detContext := r.runGoalDeterministicChecks(ctx, g.Objective)
	if ctx.Err() != nil {
		return false
	}
	transcript := r.GoalTranscript()
	turnImages := r.latestTurnToolImages(maxEvaluatorTurnImages)

	evalCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSecs)*time.Second)
	defer cancel()

	dec, warn, err := r.runEvaluatorAgent(evalCtx, g, transcript, detContext, turnImages)
	if err != nil {
		slog.Error("goal evaluation failed", "err", err)
		r.pauseGoalOnError(fmt.Sprintf("evaluator failed: %v", err))
		r.syncContextGauge()
		emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamStatusSync})
		emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamError, Err: formatGoalEvalError(err, ctx.Err(), timeoutSecs, g.TurnCount, g.MaxTurns)})
		return false
	}
	if warn != "" {
		emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamInfo, Text: warn})
	}

	dec, stalled, updated := r.recordGoalDecision(dec, wroteInTurn)
	r.syncContextGauge()
	emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamStatusSync})

	if dec.Done {
		emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamInfo, Text: fmt.Sprintf("Goal achieved: %s", dec.Reason)})
		return false
	}
	if stalled {
		emitGoalStream(ctx, out, ui.StreamEvent{
			Type: ui.StreamInfo,
			Text: fmt.Sprintf("Goal paused after %d consecutive stalled turns with no writes or criterion progress. Last evaluator reason: %s", maxGoalStallTurns, dec.Reason),
		})
		return false
	}

	if updated == nil || updated.Status != goal.StatusActive {
		emitGoalStream(ctx, out, ui.StreamEvent{Type: ui.StreamInfo, Text: fmt.Sprintf("Goal paused/blocked: %s", dec.Reason)})
		return false
	}

	specDrifted := r.checkGoalSpecDrift(updated)
	contPrompt := buildGoalContinuationPrompt(updated, dec.Reason, specDrifted)
	r.appendUserMessage(contPrompt, false)
	// Flush any settings staged while the evaluator was running so the next
	// autonomous worker turn picks them up immediately.
	r.invokeGoalTurnBoundaryHook(ctx)
	return true
}

func (r *Runner) recordGoalCapStop(early goal.Decision, limitStatus goal.Status) {
	r.goalMu.Lock()
	var snap *goal.Snapshot
	if r.activeGoal != nil && r.activeGoal.Status == goal.StatusActive {
		r.activeGoal.Status = limitStatus
		r.activeGoal.LastReason = early.Reason
		snap = r.activeGoal.ToSnapshot()
	}
	r.goalMu.Unlock()
	if snap != nil && r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetGoal(snap)
	}
}

func (r *Runner) recordGoalDecision(dec goal.Decision, wroteInTurn bool) (reconciled goal.Decision, stalled bool, snapshot *goal.Goal) {
	r.goalMu.Lock()
	if r.activeGoal == nil {
		r.goalMu.Unlock()
		return dec, false, nil
	}
	dec, progressed := goal.ReconcileCriteria(r.activeGoal, dec)
	r.activeGoal.LastReason = dec.Reason
	if dec.Done {
		r.activeGoal.Status = goal.StatusComplete
		r.activeGoal.InterviewPending = false
		r.activeGoal.StallCount = 0
	} else if r.activeGoal.Status == goal.StatusActive {
		if wroteInTurn || progressed {
			r.activeGoal.StallCount = 0
		} else {
			r.activeGoal.StallCount++
			if r.activeGoal.StallCount >= maxGoalStallTurns {
				r.activeGoal.Status = goal.StatusPaused
				r.activeGoal.Note = fmt.Sprintf("Auto-paused after %d consecutive turns without writes or criterion progress", maxGoalStallTurns)
				stalled = true
			}
		}
	}
	persisted := r.activeGoal.ToSnapshot()
	cloned := r.activeGoal.Clone()
	r.goalMu.Unlock()

	if r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetGoal(persisted)
	}
	return dec, stalled, cloned
}

func (r *Runner) checkGoalSpecDrift(g *goal.Goal) bool {
	if g == nil || g.SpecPath == "" || g.SpecSHA256 == "" || r.workspace == nil {
		return false
	}
	abs, err := r.workspace.ResolvePath(g.SpecPath)
	if err != nil {
		return false
	}
	data, err := r.workspace.Host().ReadFile(abs)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) != g.SpecSHA256
}

func buildGoalContinuationPrompt(g *goal.Goal, evalReason string, specDrifted bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Goal continuation — Turn %d/%d] The objective is not yet satisfied.\n\nObjective: %s\n",
		g.TurnCount, g.MaxTurns, g.Objective)
	if g.SpecPath != "" {
		fmt.Fprintf(&b, "Spec file: %s (re-read via read_file if earlier context was compressed)\n", g.SpecPath)
	}
	if specDrifted {
		b.WriteString("Note: the spec file on disk was modified; authoritative acceptance criteria remain locked in goal state.\n")
	}
	if passed, total := g.CriteriaProgress(); total > 0 {
		fmt.Fprintf(&b, "Acceptance Criteria Progress: %d/%d passed\nRemaining unchecked criteria:\n", passed, total)
		for _, c := range g.UncheckedCriteria() {
			fmt.Fprintf(&b, "- [ ] [%s] (%s) %s — verify: %s\n", c.ID, c.Category, c.Description, c.Verification)
		}
	}
	fmt.Fprintf(&b, "\nEvaluator: %s\n\nFocus on the remaining gaps above and verify your work mechanically and visually. Do not ask the user for input.", evalReason)
	return b.String()
}

// BuildGoalResumePrompt constructs the prompt submitted when the user invokes
// `/goal resume` after an interruption, cap stop, or manual pause. It anchors
// the worker on the saved objective, spec, and remaining criteria, and avoids
// redoing work if the previous turn had already finished when an evaluator
// timeout or transient failure occurred.
func BuildGoalResumePrompt(g *goal.Goal, userNote string, specDrifted bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Goal resumed — Turn %d/%d]\n\nObjective: %s\n",
		g.TurnCount, g.MaxTurns, g.Objective)
	if g.SpecPath != "" {
		fmt.Fprintf(&b, "Spec file: %s (re-read via read_file if earlier context was compressed)\n", g.SpecPath)
	}
	if specDrifted {
		b.WriteString("Note: the spec file on disk was modified; authoritative acceptance criteria remain locked in goal state.\n")
	}
	if passed, total := g.CriteriaProgress(); total > 0 {
		fmt.Fprintf(&b, "Acceptance Criteria Progress: %d/%d passed\n", passed, total)
		if rem := g.UncheckedCriteria(); len(rem) > 0 {
			b.WriteString("Remaining unchecked criteria:\n")
			for _, c := range rem {
				fmt.Fprintf(&b, "- [ ] [%s] (%s) %s — verify: %s\n", c.ID, c.Category, c.Description, c.Verification)
			}
		}
	}
	if strings.TrimSpace(g.LastReason) != "" {
		fmt.Fprintf(&b, "\nLast status/evaluator note: %s\n", g.LastReason)
	}
	if trimmed := strings.TrimSpace(userNote); trimmed != "" {
		fmt.Fprintf(&b, "User resume note: %s\n", trimmed)
	}
	b.WriteString("\nInspect the current workspace state first. If the previous turn already completed and verified all acceptance criteria (for example, if only the evaluator timed out), do not redo finished work — summarize the verified state concisely and end your turn so the Goal Evaluator can verify completion. Otherwise, continue from where work left off. Do not ask the user for input.")
	return b.String()
}

func formatGoalEvalError(err, parentCtxErr error, timeoutSecs, turnCount, maxTurns int) error {
	if parentCtxErr != nil {
		return fmt.Errorf(
			"goal: evaluation canceled (%w). Goal paused at turn %d/%d — run '/goal resume' to continue from where it left off, '/goal done' if complete, or '/goal clear' to dismiss",
			err, turnCount, maxTurns,
		)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf(
			"goal: evaluator timed out after %ds (%w). Goal paused at turn %d/%d — run '/goal resume' to retry from where it left off, '/goal done' if the work is already complete, '/goal clear' to dismiss, or increase 'sagittarius.goal.evaluatorTimeout' in /settings",
			timeoutSecs, err, turnCount, maxTurns,
		)
	}
	return fmt.Errorf(
		"goal: evaluate: %w. Goal paused at turn %d/%d — run '/goal resume' to retry from where it left off, '/goal done' if the work is already complete, or '/goal clear' to dismiss",
		err, turnCount, maxTurns,
	)
}

func (r *Runner) pauseGoalOnError(reason string) {
	r.goalMu.Lock()
	var snap *goal.Snapshot
	if r.activeGoal != nil && r.activeGoal.Status == goal.StatusActive {
		r.activeGoal.Status = goal.StatusPaused
		r.activeGoal.LastReason = reason
		snap = r.activeGoal.ToSnapshot()
	}
	r.goalMu.Unlock()
	if snap != nil && r.sessionRecorder != nil {
		if err := r.sessionRecorder.SetGoal(snap); err != nil {
			slog.Warn("session: failed to persist paused goal", "err", err)
		}
	}
}

// suspendGoalIfInterrupted ensures an autonomous `/goal` never lingers in
// StatusActive after runAgentLoop exits (for example on provider stream errors,
// max tool rounds, or user cancellation), keeping normal chat unaffected while
// preserving progress for `/goal resume`. Discovery interviews stay in
// StatusInterviewing across normal user Q&A turns and auto-pause only on
// abnormal turn exits.
func (r *Runner) suspendGoalIfInterrupted(ctxErr error, normalTurnDone bool, turnOutcome string, out chan<- ui.StreamEvent) {
	pauseNote := ""
	if turnOutcome == session.OutcomePaused {
		pauseNote = strings.TrimSpace(r.LastTurnPauseOutcome().Note)
	}
	userPauseLabel := "Paused by user"
	if pauseNote != "" {
		userPauseLabel = "Paused by user: " + pauseNote
	}

	r.goalMu.Lock()
	var snap *goal.Snapshot
	leftInterview := false
	if r.activeGoal != nil {
		switch r.activeGoal.Status {
		case goal.StatusActive:
			r.activeGoal.Status = goal.StatusPaused
			switch {
			case turnOutcome == session.OutcomePaused:
				r.activeGoal.Note = userPauseLabel
			case ctxErr != nil || turnOutcome == session.OutcomeCanceled:
				r.activeGoal.Note = "Canceled — run '/goal resume' to continue"
			case turnOutcome == session.OutcomeMaxRounds:
				r.activeGoal.Note = "Stopped at max tool rounds — run '/goal resume' to continue"
			default:
				r.activeGoal.Note = "Interrupted before completion — run '/goal resume' to continue"
			}
			snap = r.activeGoal.ToSnapshot()
		case goal.StatusInterviewing:
			if turnOutcome == session.OutcomePaused || !normalTurnDone {
				r.activeGoal.Status = goal.StatusPaused
				r.activeGoal.InterviewPending = true
				leftInterview = true
				if turnOutcome == session.OutcomePaused {
					r.activeGoal.Note = userPauseLabel
				} else {
					r.activeGoal.Note = "Interview interrupted — run '/goal resume' to continue"
				}
				snap = r.activeGoal.ToSnapshot()
			}
		}
	}
	r.goalMu.Unlock()

	if snap == nil {
		return
	}
	if leftInterview {
		r.refreshSystemAtRebuild("goal")
	}
	if r.sessionRecorder != nil {
		if err := r.sessionRecorder.SetGoal(snap); err != nil {
			slog.Warn("session: failed to persist interrupted goal", "err", err)
		}
	}
	r.syncContextGauge()
	if out != nil {
		select {
		case out <- ui.StreamEvent{Type: ui.StreamStatusSync}:
		default:
		}
	}
}

// latestTurnToolImages collects up to maxCount unmasked FunctionResponse.Images
// produced during the worker's active turn (since r.turnStartHistoryIdx).
// Images stay strictly in memory (zero disk temp files) and are passed straight
// into newEvaluatorRunner via RunTurnParts.
func (r *Runner) latestTurnToolImages(maxCount int) []ui.Image {
	if maxCount <= 0 {
		return nil
	}
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()

	floor := max(0, r.turnStartHistoryIdx)
	if floor >= len(r.history) {
		floor = 0
	}

	var rev []ui.Image
	for i := len(r.history) - 1; i >= floor && len(rev) < maxCount; i-- {
		msg := r.history[i]
		if msg.Role != provider.RoleUser {
			continue
		}
		isGoalContBoundary := false
		for j := len(msg.Parts) - 1; j >= 0 && len(rev) < maxCount; j-- {
			p := msg.Parts[j]
			if p.FunctionResponse == nil {
				if floor == 0 && strings.HasPrefix(p.Text, "[Goal continuation") {
					isGoalContBoundary = true
				}
				continue
			}
			fr := p.FunctionResponse
			for k := len(fr.Images) - 1; k >= 0 && len(rev) < maxCount; k-- {
				img := fr.Images[k]
				if len(img.Data) == 0 {
					continue
				}
				rev = append(rev, ui.Image{
					MIMEType: img.MIMEType,
					Data:     append([]byte(nil), img.Data...),
					Width:    img.Width,
					Height:   img.Height,
				})
			}
		}
		if isGoalContBoundary {
			break
		}
	}
	if len(rev) == 0 {
		return nil
	}
	// Restore chronological order.
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

// boundedTailWriter is a concurrency-safe io.Writer that retains at most max
// trailing bytes and trims to a valid UTF-8 rune start when truncated. Safe to
// pass simultaneously as both Stdout and Stderr on RemoteHost.Command.
type boundedTailWriter struct {
	mu        sync.Mutex
	max       int
	buf       []byte
	truncated bool
}

func (w *boundedTailWriter) Write(p []byte) (int, error) {
	n := len(p)
	if n == 0 || w.max <= 0 {
		return n, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if n >= w.max {
		if len(w.buf) > 0 || n > w.max {
			w.truncated = true
		}
		w.buf = append(w.buf[:0], p[n-w.max:]...)
		return n, nil
	}
	if overflow := len(w.buf) + n - w.max; overflow > 0 {
		w.truncated = true
		copy(w.buf, w.buf[overflow:])
		w.buf = w.buf[:len(w.buf)-overflow]
	}
	w.buf = append(w.buf, p...)
	return n, nil
}

func (w *boundedTailWriter) String() string {
	w.mu.Lock()
	data := append([]byte(nil), w.buf...)
	truncated := w.truncated
	w.mu.Unlock()

	if truncated {
		trim := 0
		for trim < len(data) && trim < utf8.UTFMax-1 && !utf8.RuneStart(data[trim]) {
			trim++
		}
		data = data[trim:]
		return "... (earlier output truncated)\n" + string(data)
	}
	return string(data)
}

// runGoalDeterministicChecks runs allowlisted backtick verification commands
// directly through the workspace's tools.Host (resolved argv, zero `sh -c` or
// `powershell -Command`) with login-shell environment and bounded tail buffers.
func (r *Runner) runGoalDeterministicChecks(ctx context.Context, objective string) string {
	commands := goal.ExtractCheckCommands(objective)
	if len(commands) == 0 {
		return ""
	}
	host := r.hostOrLocal()
	env, envErr := host.Env(ctx)
	if envErr != nil {
		// Fall back to the host's default process environment if login-shell lookup fails.
		env = nil
	}

	var grp errgroup.Group
	results := make([]string, len(commands))
	for i, cmdStr := range commands {
		grp.Go(func() error {
			argv, ok := goal.ParseCheckCommandArgv(cmdStr)
			if !ok {
				results[i] = fmt.Sprintf("Command: %s\nSkipped: rejected by check allowlist", cmdStr)
				return nil
			}
			cmdCtx, cancel := context.WithTimeout(ctx, goalCheckCommandTimeout)
			defer cancel()

			exePath := argv[0]
			if resolved, lookErr := host.LookPath(env, argv[0]); lookErr == nil && resolved != "" {
				exePath = resolved
			}

			tail := &boundedTailWriter{max: goalCheckOutputTailBytes}
			spec := tools.ProcessSpec{
				Path:   exePath,
				Args:   argv[1:],
				Dir:    r.workDir,
				Env:    env,
				Stdout: tail,
				Stderr: tail,
			}
			proc, err := host.Command(cmdCtx, spec)
			if err == nil {
				err = proc.Wait()
			}
			outStr := tail.String()
			if err != nil {
				results[i] = fmt.Sprintf("Command: %s\nError: %v\nOutput:\n%s", cmdStr, err, outStr)
			} else {
				results[i] = fmt.Sprintf("Command: %s\nSuccess\nOutput:\n%s", cmdStr, outStr)
			}
			return nil
		})
	}
	_ = grp.Wait()
	return strings.Join(results, "\n\n")
}

func (r *Runner) appendUserMessage(text string, isRealUser bool) {
	r.historyMu.Lock()
	r.turnStartHistoryIdx = len(r.history)
	msg := provider.Message{
		Role:  provider.RoleUser,
		Parts: []provider.Part{{Text: text}},
	}
	r.history = append(r.history, msg)
	r.historyMu.Unlock()

	if r.sessionRecorder != nil {
		if isRealUser {
			r.sessionRecorder.RecordUserMessage(text)
		} else {
			r.sessionRecorder.RecordHarnessMessage(text)
		}
	}
}

// GoalTranscript returns a summary of the transcript for the evaluator.
func (r *Runner) GoalTranscript() string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()

	var out strings.Builder
	start := 0
	if len(r.history) > 20 {
		start = len(r.history) - 20
	}
	for i := start; i < len(r.history); i++ {
		msg := r.history[i]
		if msg.Role == provider.RoleUser {
			out.WriteString("User:\n")
		} else {
			out.WriteString("Assistant:\n")
		}
		for _, p := range msg.Parts {
			if p.Text != "" {
				out.WriteString(p.Text)
				out.WriteByte('\n')
			}
			if p.FunctionCall != nil {
				fmt.Fprintf(&out, "Tool Call: %s\n", p.FunctionCall.Name)
			}
			if p.FunctionResponse != nil {
				if len(p.FunctionResponse.Images) > 0 {
					fmt.Fprintf(&out, "Tool Result: %s (%d image(s) returned)\n", p.FunctionResponse.Name, len(p.FunctionResponse.Images))
				} else {
					fmt.Fprintf(&out, "Tool Result: %s\n", p.FunctionResponse.Name)
				}
			}
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func (r *Runner) Goal() *goal.Goal {
	r.goalMu.RLock()
	defer r.goalMu.RUnlock()
	return r.activeGoal.Clone()
}

func (r *Runner) SetGoal(g *goal.Goal) {
	r.goalMu.Lock()
	prevInterview := r.activeGoal != nil && r.activeGoal.Status == goal.StatusInterviewing
	prevObj := ""
	if r.activeGoal != nil {
		prevObj = r.activeGoal.Objective
	}
	r.activeGoal = g.Clone()
	nowInterview := r.activeGoal != nil && r.activeGoal.Status == goal.StatusInterviewing
	nowObj := ""
	var snap *goal.Snapshot
	if r.activeGoal != nil {
		nowObj = r.activeGoal.Objective
		snap = r.activeGoal.ToSnapshot()
	}
	r.goalMu.Unlock()

	if r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetGoal(snap)
	}
	if prevInterview != nowInterview || (nowInterview && prevObj != nowObj) {
		r.refreshSystemAtRebuild("goal")
	}
}

// UpdateGoal mutates the active goal under goalMu and persists its snapshot to
// the session JSONL off-lock. Returns an error if no goal is active or fn fails.
func (r *Runner) UpdateGoal(fn func(*goal.Goal) error) error {
	r.goalMu.Lock()
	if r.activeGoal == nil {
		r.goalMu.Unlock()
		return fmt.Errorf("no active goal")
	}
	prevInterview := r.activeGoal.Status == goal.StatusInterviewing
	prevObj := r.activeGoal.Objective
	if err := fn(r.activeGoal); err != nil {
		r.goalMu.Unlock()
		return err
	}
	nowInterview := r.activeGoal.Status == goal.StatusInterviewing
	nowObj := r.activeGoal.Objective
	snap := r.activeGoal.ToSnapshot()
	r.goalMu.Unlock()

	if r.sessionRecorder != nil {
		_ = r.sessionRecorder.SetGoal(snap)
	}
	if prevInterview != nowInterview || (nowInterview && prevObj != nowObj) {
		r.refreshSystemAtRebuild("goal")
	}
	return nil
}

// TotalSessionTokens returns the cumulative token usage for the session.
func (r *Runner) TotalSessionTokens() int {
	r.metrics.mu.Lock()
	defer r.metrics.mu.Unlock()
	return r.metrics.inputTokens + r.metrics.outputTokens
}
