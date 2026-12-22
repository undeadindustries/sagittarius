package agent

import (
	"context"
	"fmt"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// attachInteractionModeGate wires plan/ask read-only enforcement into the scheduler.
func (r *Runner) attachInteractionModeGate() {
	r.regMu.Lock()
	defer r.regMu.Unlock()
	if r.registry == nil {
		return
	}
	r.mergeSchedulerGrantsLocked()
	r.scheduler = tools.NewScheduler(
		r.registry,
		approvalToPolicy(r.ApprovalMode()),
		r.interactive,
		r.InteractionMode,
		r.workspace,
		r.schedulerOptions()...,
	)
}

// subagentConcurrency resolves the live fan-out cap for the scheduler option.
// It reads the current settings snapshot on every call so a /settings change
// applies to the very next batch with no rebuild.
func (r *Runner) subagentConcurrency() int {
	return config.ResolveSubagentMaxConcurrent(r.sagittariusSettings(), config.DefaultSubagentMaxConcurrent)
}

// schedulerOptions returns the project-boundary and snapshot options shared by
// every scheduler the runner builds. A nil snapshot manager is passed as a nil
// Snapshotter interface (not a typed-nil) so the scheduler's nil check works.
func (r *Runner) schedulerOptions() []tools.SchedulerOption {
	opts := []tools.SchedulerOption{
		tools.WithProjectBoundary(r.projectBoundary),
		tools.WithSubagentConcurrency(r.subagentConcurrency),
	}
	// Batch review (AD-153) belongs to the parent only: children cannot
	// delegate, so they never have a code_task batch to finalize. The cancel
	// registry follows the same rule — a child's scheduler never runs
	// subagent calls, so there is nothing to register.
	if !r.isSubagent() {
		opts = append(opts, tools.WithSubagentBatchFinalizer(r.runBatchReview))
		opts = append(opts, tools.WithSubagentCancelRegistry(r.registerSubagentCancel))
		opts = append(opts, tools.WithSubagentDenialObserver(func(call provider.ToolCall, reasonCode, detail string) {
			if r.sessionRecorder != nil {
				r.sessionRecorder.RecordEvent("subagent_denial", map[string]any{
					"tool":        call.Name,
					"call_id":     call.ID,
					"reason_code": reasonCode,
					"reason":      detail,
				})
			}
		}))
		opts = append(opts, tools.WithShellStdinRegistry(r.registerShellStdin))
	}
	if r.snap != nil {
		opts = append(opts, tools.WithSnapshotter(r.snap))
	}
	opts = append(opts,
		tools.WithSessionGrants(r.initialSessionGrants),
		tools.WithSessionGrantRecorder(func(toolName string) {
			r.rememberSessionGrant(toolName)
			if r.sessionRecorder != nil {
				_ = r.sessionRecorder.RecordSessionGrant(toolName)
			}
		}),
		tools.WithReadOnlyPolicy(r.readOnlyPolicy),
		tools.WithHooks(r.beforeToolHook, r.afterToolHook),
		tools.WithAgentID(r.agentID),
		tools.WithFileState(r.fileState),
	)
	if r.writeLease != nil {
		opts = append(opts, tools.WithWriteLease(*r.writeLease))
	}
	if r.autoDenyConfirmations {
		opts = append(opts, tools.WithAutoDenyConfirmations(btwAutoDenyReason))
	}
	return opts
}

// registerSubagentCancel publishes a subagent call's cancel function for the
// call's lifetime and returns the unregister func the scheduler defers.
func (r *Runner) registerSubagentCancel(callID string, cancel context.CancelCauseFunc) func() {
	r.subagentCancelsMu.Lock()
	r.subagentCancels[callID] = cancel
	r.subagentCancelsMu.Unlock()
	return func() {
		r.subagentCancelsMu.Lock()
		delete(r.subagentCancels, callID)
		r.subagentCancelsMu.Unlock()
	}
}

// CancelSubagent stops one in-flight subagent by its tool call ID (or a
// harness child's derived card ID), leaving its siblings and the turn
// running. It returns false when no such child is running — a settled child's
// entry is already gone, so a stale card cannot cancel a later call that
// happens to reuse the ID space.
func (r *Runner) CancelSubagent(callID string) bool {
	r.subagentCancelsMu.Lock()
	cancel, ok := r.subagentCancels[callID]
	r.subagentCancelsMu.Unlock()
	if !ok {
		return false
	}
	cancel(tools.ErrSubagentCanceledByUser)
	return true
}

// registerShellStdin publishes an in-flight shell tool call's PTYStdin handle
// for the call's lifetime and returns the unregister func the scheduler defers.
func (r *Runner) registerShellStdin(callID string, stdin *tools.PTYStdin) func() {
	r.shellStdinsMu.Lock()
	r.shellStdins[callID] = stdin
	r.shellStdinsMu.Unlock()
	return func() {
		r.shellStdinsMu.Lock()
		delete(r.shellStdins, callID)
		r.shellStdinsMu.Unlock()
	}
}

// WriteShellInput routes keystrokes into the active PTY master for the given
// tool call ID. Returns tools.ErrPTYClosed when the call is not found.
func (r *Runner) WriteShellInput(callID string, p []byte) error {
	r.shellStdinsMu.Lock()
	stdin, ok := r.shellStdins[callID]
	r.shellStdinsMu.Unlock()
	if !ok || stdin == nil {
		return tools.ErrPTYClosed
	}
	_, err := stdin.Write(p)
	return err
}

// SetShellFocus updates the focus state of the shell call's PTY handle.
func (r *Runner) SetShellFocus(callID string, on bool) {
	r.shellStdinsMu.Lock()
	stdin := r.shellStdins[callID]
	r.shellStdinsMu.Unlock()
	if stdin != nil {
		stdin.SetFocused(on)
	}
}

// readOnlyPolicy reports whether the agent should force read-only tool gating.
// It returns PolicyStrict for grill mode, PolicyInspect while the durable
// /readonly posture is set, or PolicyNone otherwise. Nothing else may gate
// tools: the interaction mode owns its own gate, and a posture the user never
// asked for has no way out (see AD-107).
func (r *Runner) readOnlyPolicy() tools.ReadOnlyPolicy {
	g := r.Grill()
	if g != nil && g.Status != grill.StatusSummarizing && g.Status != grill.StatusComplete {
		return tools.PolicyStrict
	}

	r.modelMu.RLock()
	posture := r.readOnlyPosture
	r.modelMu.RUnlock()

	if posture {
		return tools.PolicyInspect
	}

	if ag := r.Goal(); ag != nil && ag.Status == goal.StatusInterviewing {
		return tools.PolicyGoalInterview
	}

	// A leased subagent writes through write_file and edit, which the lease
	// bounds. Shell cannot be bounded that way, so it stays inspection-only.
	if r.writeLease != nil {
		return tools.PolicyShellInspect
	}

	return tools.PolicyNone
}

// grillDirectiveConfig resolves the interrogation directive tuning from
// sagittarius.grill settings, defaulting Recommend to true (the documented
// default) when unset.
func (r *Runner) grillDirectiveConfig() grill.DirectiveConfig {
	cfg := grill.DirectiveConfig{Recommend: true}
	if s := r.sagittariusSettings(); s != nil && s.Grill != nil {
		if s.Grill.MaxQuestions != nil {
			cfg.MaxQuestions = *s.Grill.MaxQuestions
		}
		if s.Grill.Recommend != nil {
			cfg.Recommend = *s.Grill.Recommend
		}
	}
	return cfg
}

// rememberSessionGrant records a session-wide tool approval in runner state so
// scheduler rebuilds (SetRegistry, attachInteractionModeGate) keep the grant.
func (r *Runner) rememberSessionGrant(toolName string) {
	r.regMu.Lock()
	defer r.regMu.Unlock()
	r.appendInitialSessionGrantLocked(toolName)
}

func (r *Runner) appendInitialSessionGrantLocked(toolName string) {
	for _, g := range r.initialSessionGrants {
		if g == toolName {
			return
		}
	}
	r.initialSessionGrants = append(r.initialSessionGrants, toolName)
}

// mergeSchedulerGrantsLocked copies live scheduler grants into initialSessionGrants
// before rebuilding the scheduler so in-session approvals survive SetRegistry.
func (r *Runner) mergeSchedulerGrantsLocked() {
	if r.scheduler == nil {
		return
	}
	for _, g := range r.scheduler.SessionGrants() {
		r.appendInitialSessionGrantLocked(g)
	}
}

// SnapshotDiff renders the net unified diff of files changed this session,
// optionally filtered by a path substring. Returns "" when snapshots are
// disabled or nothing changed.
func (r *Runner) SnapshotDiff(pathFilter string) (string, error) {
	if r.snap == nil {
		return "", nil
	}
	return r.snap.Diff(pathFilter)
}

// SnapshotUndo reverts the last n recorded file changes and returns the
// restored relative paths. When force is false, files modified externally
// since the agent wrote them refuse to revert with snapshot.ErrExternalModification.
func (r *Runner) SnapshotUndo(n int, force bool) ([]string, error) {
	if r.snap == nil {
		return nil, fmt.Errorf("snapshots are disabled")
	}
	return r.snap.UndoWithOptions(n, snapshot.UndoOptions{Force: force})
}

// SnapshotEnabled reports whether file snapshots are active for this session.
func (r *Runner) SnapshotEnabled() bool {
	return r.snap != nil
}

// Snapshots returns the session's snapshot Manager, or nil when snapshots are
// disabled. Used by the daemon's changes/* handlers and change notifications.
func (r *Runner) Snapshots() *snapshot.Manager {
	return r.snap
}

// HasPendingChanges reports whether any file has a net change this session
// according to the snapshot store. Clients use it to show or hide the diff and
// undo affordances, so /undo and /diff state stays truthful after edits are
// reverted. Always false when snapshots are disabled.
func (r *Runner) HasPendingChanges() bool {
	return len(r.snap.ChangedFiles()) > 0
}

// toolRegistry returns the active tool registry under the registry lock.
func (r *Runner) toolRegistry() *tools.Registry {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	return r.registry
}

// toolScheduler returns the active tool scheduler under the registry lock.
func (r *Runner) toolScheduler() *tools.Scheduler {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	return r.scheduler
}
