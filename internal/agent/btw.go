package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"uuid"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

const (
	// forkBridgeModelText is appended to a forked history when the parent
	// snapshot ends on a RoleUser message (e.g. forked mid-turn before the
	// model replied, or right after stripping an unpaired FunctionCall). It
	// preserves the [0..N-1] KV cache prefix while guaranteeing strict
	// user -> model -> user alternation across every provider wire format.
	forkBridgeModelText = "[Main turn still in progress at fork point.]"

	// forkPreviewMaxRunes caps BranchedFromPreview so origin banners stay
	// single-line and compact.
	forkPreviewMaxRunes = 120

	// btwAutoDenyReason is returned to the model when a TUI /btw side question
	// attempts a tool call that would require interactive user approval.
	btwAutoDenyReason = "side question (/btw) cannot prompt for tool approval; use read-only tools or ask the main conversation to make changes"

	btwCancelWait = 2 * time.Second
)

var errBtwBusy = errors.New("side question already running — wait or press Esc to cancel it")

// ForkSnapshot captures a deep-cloned, wire-valid snapshot of a Runner's
// conversation history suitable for forking a /btw side question.
type ForkSnapshot struct {
	Messages            []provider.Message
	BranchedDuringTurn  bool
	BranchedFromPreview string
}

// SnapshotForFork returns an isolated, deep-cloned copy of the runner's
// conversation history sanitized for forking. Trailing unpaired FunctionCall
// model messages and orphaned FunctionResponse-only user messages are stripped.
// When the remaining history ends on a RoleUser message, a synthetic RoleModel
// bridge is appended so the forked session can immediately append a new user
// message without violating provider role-alternation rules or invalidating the
// [0..N-1] prompt-cache prefix.
func (r *Runner) SnapshotForFork() ForkSnapshot {
	if r == nil {
		return ForkSnapshot{}
	}
	r.historyMu.RLock()
	cloned := provider.CloneMessages(r.history)
	branchedDuringTurn := r.TurnActive()
	r.historyMu.RUnlock()

	preview := extractForkPreview(cloned)
	sanitized := sanitizeHistoryForFork(cloned)

	return ForkSnapshot{
		Messages:            sanitized,
		BranchedDuringTurn:  branchedDuringTurn,
		BranchedFromPreview: preview,
	}
}

func sanitizeHistoryForFork(msgs []provider.Message) []provider.Message {
	for len(msgs) > 0 {
		last := msgs[len(msgs)-1]
		if last.Role == provider.RoleModel && messageHasToolCalls(last) {
			msgs = msgs[:len(msgs)-1]
			continue
		}
		if last.Role == provider.RoleUser && messageIsOnlyFunctionResponses(last) {
			if len(msgs) < 2 || msgs[len(msgs)-2].Role != provider.RoleModel || !messageHasToolCalls(msgs[len(msgs)-2]) {
				msgs = msgs[:len(msgs)-1]
				continue
			}
		}
		break
	}
	if len(msgs) == 0 {
		return nil
	}
	if msgs[len(msgs)-1].Role == provider.RoleUser {
		msgs = append(msgs, provider.Message{
			Role:  provider.RoleModel,
			Parts: []provider.Part{{Text: forkBridgeModelText}},
		})
	}
	return msgs
}

func messageIsOnlyFunctionResponses(msg provider.Message) bool {
	if len(msg.Parts) == 0 {
		return false
	}
	hasResp := false
	for _, p := range msg.Parts {
		if p.FunctionResponse != nil {
			hasResp = true
			continue
		}
		if strings.TrimSpace(p.Text) != "" || p.FunctionCall != nil || p.InlineData != nil {
			return false
		}
	}
	return hasResp
}

func extractForkPreview(msgs []provider.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		var b strings.Builder
		for _, p := range msgs[i].Parts {
			if t := strings.TrimSpace(p.Text); t != "" {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(t)
			}
		}
		text := strings.Join(strings.Fields(b.String()), " ")
		if text == "" {
			continue
		}
		return truncateRunes(text, forkPreviewMaxRunes)
	}
	return ""
}

// SideQuestion reports whether this runner is currently configured with the
// /btw side-question system instruction suffix.
func (r *Runner) SideQuestion() bool {
	if r == nil {
		return false
	}
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return r.sideQuestion
}

// SetSideQuestion enables or disables the /btw side-question system instruction
// suffix and rebuilds the active system prompt. Calling SetSideQuestion(false)
// promotes a forked side question into a normal standalone conversation.
func (r *Runner) SetSideQuestion(enabled bool) {
	if r == nil {
		return
	}
	r.modelMu.Lock()
	changed := r.sideQuestion != enabled
	r.sideQuestion = enabled
	r.modelMu.Unlock()
	if changed {
		r.applyModeSystemSuffix()
	}
}

// LastBtwAnswer returns the most recent completed /btw side-question answer,
// or "" when none has been recorded in this session.
func (r *Runner) LastBtwAnswer() string {
	if r == nil {
		return ""
	}
	r.btwMu.Lock()
	defer r.btwMu.Unlock()
	return r.lastBtwAnswer
}

func (r *Runner) setLastBtwAnswer(answer string) {
	r.btwMu.Lock()
	r.lastBtwAnswer = answer
	r.btwMu.Unlock()
}

// AskBtw runs an isolated /btw side question against a deep-cloned snapshot of
// this runner's conversation history. It streams UI events on the returned
// channel, never mutates the parent's history or session recorder, and records
// the final answer for /copy btw.
func (r *Runner) AskBtw(ctx context.Context, question string) (<-chan ui.StreamEvent, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return nil, fmt.Errorf("side question is empty")
	}
	if r.isSubagent() {
		return nil, fmt.Errorf("side questions are not available inside a subagent")
	}

	childCtx, cancel := context.WithCancel(ctx)
	r.btwMu.Lock()
	if r.btwCancel != nil {
		r.btwMu.Unlock()
		cancel()
		return nil, errBtwBusy
	}
	r.btwCancel = cancel
	r.btwWg.Add(1)
	r.btwMu.Unlock()

	out := make(chan ui.StreamEvent, 16)
	go func() {
		defer r.btwWg.Done()
		defer cancel()
		defer close(out)
		defer func() {
			r.btwMu.Lock()
			r.btwCancel = nil
			r.btwMu.Unlock()
		}()

		answer, err := r.runBtw(childCtx, question, out)
		if err != nil && !errors.Is(err, context.Canceled) {
			select {
			case out <- ui.StreamEvent{Type: ui.StreamError, Err: err}:
			case <-childCtx.Done():
			}
			return
		}
		if err == nil && strings.TrimSpace(answer) != "" {
			r.setLastBtwAnswer(answer)
		}
		select {
		case out <- ui.StreamEvent{Type: ui.StreamDone}:
		case <-childCtx.Done():
		}
	}()
	return out, nil
}

func (r *Runner) runBtw(ctx context.Context, question string, out chan<- ui.StreamEvent) (string, error) {
	sub, err := r.newBtwRunner(ctx)
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := sub.Close(); closeErr != nil {
			slog.Debug("btw: close", "err", closeErr)
		}
	}()

	stream, err := sub.RunTurn(ctx, question)
	if err != nil {
		return "", fmt.Errorf("side question turn: %w", err)
	}
	var answer strings.Builder
	for {
		select {
		case <-ctx.Done():
			return answer.String(), ctx.Err()
		case ev, ok := <-stream:
			if !ok {
				final := answer.String()
				if strings.TrimSpace(final) == "" {
					final = sub.LastAssistantText()
				}
				return final, nil
			}
			if ev.Type == ui.StreamTextDelta {
				answer.WriteString(ev.Text)
			}
			if ev.Type == ui.StreamError && ev.Err != nil {
				return answer.String(), ev.Err
			}
			if ev.Type == ui.StreamDone {
				continue
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return answer.String(), ctx.Err()
			}
		}
	}
}

func (r *Runner) newBtwRunner(ctx context.Context) (*Runner, error) {
	settings := r.settingsSnapshot()
	gen, err := r.newSubagentGenerator(ctx, settings)
	if err != nil {
		return nil, fmt.Errorf("side question generator: %w", err)
	}

	snap := r.SnapshotForFork()
	subID := uuid.New().String()
	root := r.workspace.Root()
	ro := r.ReadOnlyActive()

	child, err := NewRunner(RunnerConfig{
		Generator:             gen,
		Model:                 r.Model(),
		ModelPinned:           true,
		WorkDir:               root,
		Host:                  r.workspace.Host(),
		ApprovalMode:          r.ApprovalMode(),
		Interactive:           false,
		Settings:              settings,
		ProjectBoundary:       r.projectBoundary,
		InitialMode:           r.InteractionMode(),
		Runtime:               r.runtime,
		SpillDir:              r.spillDir,
		ScriptToolEnabled:     config.ScriptToolEnabled(settings, nil),
		OmitSessionTools:      true,
		InitialHistory:        snap.Messages,
		AgentID:               subID,
		FileState:             r.fileState,
		Environment:           r.environment(),
		InitialConstraints:    r.Constraints(),
		InitialReadOnly:       &ro,
		InitialSessionGrants:  r.SessionGrants(),
		ExtraTools:            r.runtimeToolsForChild(ApprovalYolo),
		SubagentGenerator:     r.newSubagentGenerator,
		SideQuestion:          true,
		AutoDenyConfirmations: true,
	})
	if err != nil {
		return nil, fmt.Errorf("side question runner: %w", err)
	}
	if mgr := NewContextManager(settings, gen, child.Model, nil, child.ActiveProviderID,
		func() string { return child.InteractionMode().String() },
		subID, child.RecordUsage, child.OnWillCompress); mgr != nil {
		child.SetContextManager(mgr)
		if parentMgr := r.contextManager(); parentMgr != nil && parentMgr.Enabled() {
			mgr.SeedCalibration(parentMgr.EstimateScale())
		}
	}
	return child, nil
}

func (r *Runner) cancelBtw(wait time.Duration) {
	r.btwMu.Lock()
	cancel := r.btwCancel
	r.btwMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if wait <= 0 {
		return
	}
	done := make(chan struct{})
	go func() {
		r.btwWg.Wait()
		close(done)
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		slog.Warn("btw: still running after cancel wait")
	}
}
