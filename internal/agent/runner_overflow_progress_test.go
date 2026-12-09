package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
)

// overflowProgressHistory builds a small alternating history whose estimate is
// far below any configured window, mimicking an under-calibrated estimator
// that believes the conversation fits even though the provider rejected it.
func overflowProgressHistory(turns int) []provider.Message {
	var history []provider.Message
	for i := range turns {
		body := fmt.Sprintf("turn %d ", i) + strings.Repeat("words ", 30)
		history = append(history,
			provider.Message{Role: provider.RoleUser, Parts: []provider.Part{{Text: body}}},
			provider.Message{Role: provider.RoleModel, Parts: []provider.Part{{Text: body}}},
		)
	}
	return history
}

// TestTruncateHistoryForOverflowAlwaysMakesProgress pins that an overflow
// retry always sends less history than the rejected request, even when the
// computed budget target is larger than the current estimate.
func TestTruncateHistoryForOverflowAlwaysMakesProgress(t *testing.T) {
	t.Parallel()

	const configuredWindow = 1_000_000
	tests := []struct {
		name           string
		overErr        error
		wantScaleRaise bool
	}{
		{
			name: "limit only",
			overErr: &provider.ContextOverflowError{
				Limit: 500_000,
				Err:   fmt.Errorf("%w: limit only", provider.ErrContextOverflow),
			},
			wantScaleRaise: true,
		},
		{
			name: "actual below estimate target",
			overErr: &provider.ContextOverflowError{
				Actual: 600_000,
				Limit:  500_000,
				Err:    fmt.Errorf("%w: both counts", provider.ErrContextOverflow),
			},
			wantScaleRaise: true,
		},
		{
			name:    "no counts",
			overErr: fmt.Errorf("%w: too many tokens", provider.ErrContextOverflow),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, err := NewRunner(RunnerConfig{Generator: &fakeGenerator{}, Model: "test-model", WorkDir: t.TempDir()})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{Enabled: true, ContextLimit: configuredWindow})
			runner.SetContextManager(mgr)
			history := overflowProgressHistory(10)
			runner.ReplaceHistory(history, nil)
			scaleBefore := mgr.EstimateScale()
			rawEstimate := runner.estimateMessages(history)

			req := &provider.GenerateRequest{SystemInstruction: "system"}
			runner.truncateHistoryForOverflow(req, rawEstimate, tc.overErr, 0, nil)

			runner.historyMu.RLock()
			got := len(runner.history)
			runner.historyMu.RUnlock()
			if got >= len(history) {
				t.Fatalf("history len after overflow truncation = %d, want < %d", got, len(history))
			}
			if tc.wantScaleRaise && mgr.EstimateScale() <= scaleBefore {
				t.Errorf("EstimateScale = %v, want raised above %v", mgr.EstimateScale(), scaleBefore)
			}
		})
	}
}

// TestForceCompressNoOpLeavesSessionUntouched pins that a manual /compress
// that compresses nothing (here: an empty summary, which Manager.ForceCompress
// reports with the input history) does not record a $compact marker; a bogus
// marker would make resume drop messages that were never summarized.
func TestForceCompressNoOpLeavesSessionUntouched(t *testing.T) {
	t.Parallel()

	rec := session.NewRecorder(t.TempDir(), "sess-noop-compress", "hash", "main")
	rec.RecordUserMessage("hello")
	runner, err := NewRunner(RunnerConfig{
		Generator:       &fakeGenerator{},
		Model:           "test-model",
		WorkDir:         t.TempDir(),
		SessionRecorder: rec,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summarize := func(context.Context, []contextmgmt.Message, string) (string, error) {
		return "", nil
	}
	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:          true,
		ContextLimit:     100_000,
		PreserveFraction: 0.3,
		Summarize:        summarize,
	})
	history := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hello"}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "hi"}}},
	}
	runner.ReplaceHistory(history, nil)
	runner.SetContextManager(mgr)

	info, err := runner.ForceCompress(context.Background())
	if err != nil {
		t.Fatalf("ForceCompress: %v", err)
	}
	if compressionChangedHistory(info.Status) {
		t.Fatalf("status = %v, want a no-op status for an empty summary", info.Status)
	}
	runner.historyMu.RLock()
	gotLen := len(runner.history)
	runner.historyMu.RUnlock()
	if gotLen != len(history) {
		t.Fatalf("history len = %d, want unchanged %d", gotLen, len(history))
	}
	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if loaded.LastCompaction != nil {
		t.Fatalf("LastCompaction = %+v, want nil after a no-op compress", loaded.LastCompaction)
	}
}
