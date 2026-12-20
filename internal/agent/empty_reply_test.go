package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/trajectory"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// TestEmptyReplyAfterToolWork covers a model that does its tool work and then
// sends an empty closing reply, which Gemini does routinely. That must not be
// reported as a context-window error: the runner asks once for a summary and,
// if the model stays silent, ends the turn normally with a note.
func TestEmptyReplyAfterToolWork(t *testing.T) {
	t.Parallel()

	readRound := []provider.StreamResponse{
		{ToolCalls: []provider.ToolCall{{
			Name: tools.ReadFileToolName,
			Args: map[string]any{tools.ParamFilePath: "data.txt"},
		}}},
		{Done: true},
	}
	empty := []provider.StreamResponse{{Done: true}}

	tests := []struct {
		name       string
		batches    [][]provider.StreamResponse
		wantText   string
		wantNotice bool
		wantCalls  int
	}{
		{
			name:      "nudge produces the summary",
			batches:   [][]provider.StreamResponse{readRound, empty, {{TextDelta: "read data.txt"}, {Done: true}}},
			wantText:  "read data.txt",
			wantCalls: 3,
		},
		{
			name:       "silent after nudge ends with a notice",
			batches:    [][]provider.StreamResponse{readRound, empty, empty},
			wantNotice: true,
			wantCalls:  3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "data.txt"), []byte("payload"), 0o644); err != nil {
				t.Fatal(err)
			}
			gen := &fakeGenerator{batches: tt.batches}
			runner, err := NewRunner(RunnerConfig{
				Generator:    gen,
				Model:        "test-model",
				WorkDir:      root,
				ApprovalMode: ApprovalYolo,
				Interactive:  false,
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			events, err := runner.RunTurn(testContext(t), "read data.txt")
			if err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			var text strings.Builder
			notice, done := false, false
			for _, ev := range collectEvents(t, events) {
				switch ev.Type {
				case ui.StreamError:
					t.Fatalf("unexpected error event: %q %v", ev.Text, ev.Err)
				case ui.StreamTextDelta:
					text.WriteString(ev.Text)
				case ui.StreamInfo:
					if ev.Text == emptySummaryNotice {
						notice = true
					}
				case ui.StreamDone:
					done = true
				}
			}
			if !done {
				t.Fatal("turn ended without StreamDone")
			}
			if notice != tt.wantNotice {
				t.Fatalf("notice = %v, want %v", notice, tt.wantNotice)
			}
			if tt.wantText != "" && !strings.Contains(text.String(), tt.wantText) {
				t.Fatalf("text = %q, want it to contain %q", text.String(), tt.wantText)
			}
			if got := gen.calls(); got != tt.wantCalls {
				t.Fatalf("generator calls = %d, want %d (one nudge at most)", got, tt.wantCalls)
			}
			last := gen.lastRequest().Messages
			if final := last[len(last)-1]; final.Role != provider.RoleUser || final.Parts[0].Text != emptySummaryNudge {
				t.Fatalf("last request ends on %+v, want the summary nudge", final)
			}
		})
	}
}

func TestEmptyReplyCodingSubagentZeroWritesNudgeAndFail(t *testing.T) {
	t.Parallel()

	readRound := []provider.StreamResponse{
		{ToolCalls: []provider.ToolCall{{
			Name: tools.ReadFileToolName,
			Args: map[string]any{tools.ParamFilePath: "seed.txt"},
		}}},
		{Done: true},
	}
	writeRound := []provider.StreamResponse{
		{ToolCalls: []provider.ToolCall{{
			Name: tools.WriteFileToolName,
			Args: map[string]any{
				tools.ParamFilePath:         "out.txt",
				tools.WriteFileParamContent: "delivered",
			},
		}}},
		{Done: true},
	}
	empty := []provider.StreamResponse{{Done: true}}
	reasoningOnly := []provider.StreamResponse{{ReasoningDelta: "thinking through layout...", Done: true}}

	newLeasedChild := func(t *testing.T, root string, batches [][]provider.StreamResponse) (*subagent, *fakeGenerator) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "seed.txt"), []byte("seed"), 0o644); err != nil {
			t.Fatal(err)
		}
		lease, err := tools.ParseWriteLease([]string{"out.txt"})
		if err != nil {
			t.Fatalf("ParseWriteLease: %v", err)
		}
		gen := &fakeGenerator{batches: batches}
		runner, err := NewRunner(RunnerConfig{
			Generator:    gen,
			Model:        "test-model",
			WorkDir:      root,
			ApprovalMode: ApprovalYolo,
			Interactive:  false,
			WriteLease:   &lease,
			AgentID:      "sub-1",
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		return &subagent{runner: runner, id: "sub-1", desc: "write out.txt"}, gen
	}

	t.Run("plain empty reply after read_file nudges continuation and recovers", func(t *testing.T) {
		t.Parallel()
		child, gen := newLeasedChild(t, t.TempDir(), [][]provider.StreamResponse{
			readRound,
			empty,
			writeRound,
			{{TextDelta: "OUTCOME: completed\nWrote out.txt."}, {Done: true}},
		})
		if _, err := child.run(testContext(t), "build out.txt", func(string) {}); err != nil {
			t.Fatalf("child.run: %v", err)
		}
		if got := gen.calls(); got != 4 {
			t.Fatalf("generator calls = %d, want 4", got)
		}
		res := buildSubagentResult(child, "coding", nil, 1, 2)
		if res["status"] != subagentStatusCompleted {
			t.Fatalf("status = %v, want completed (%v)", res["status"], res)
		}
		files := stringList(res["files_changed"])
		if len(files) != 1 || files[0] != "out.txt" {
			t.Fatalf("files_changed = %v, want [out.txt]", files)
		}
	})

	t.Run("reasoning-only reply with zero writes nudges continuation instead of exiting", func(t *testing.T) {
		t.Parallel()
		child, gen := newLeasedChild(t, t.TempDir(), [][]provider.StreamResponse{
			reasoningOnly,
			writeRound,
			{{TextDelta: "OUTCOME: completed\nWrote out.txt."}, {Done: true}},
		})
		if _, err := child.run(testContext(t), "build out.txt", func(string) {}); err != nil {
			t.Fatalf("child.run: %v", err)
		}
		if got := gen.calls(); got != 3 {
			t.Fatalf("generator calls = %d, want 3", got)
		}
		res := buildSubagentResult(child, "coding", nil, 1, 2)
		if res["status"] != subagentStatusCompleted {
			t.Fatalf("status = %v, want completed (%v)", res["status"], res)
		}
	})

	t.Run("leased child that already wrote a file still gets emptySummaryNudge", func(t *testing.T) {
		t.Parallel()
		child, gen := newLeasedChild(t, t.TempDir(), [][]provider.StreamResponse{
			writeRound,
			empty,
			{{TextDelta: "OUTCOME: completed\nWrote out.txt."}, {Done: true}},
		})
		if _, err := child.run(testContext(t), "build out.txt", func(string) {}); err != nil {
			t.Fatalf("child.run: %v", err)
		}
		// Inspect history to confirm emptySummaryNudge (not emptyCodingContinueNudge) was sent after writeRound.
		foundSummaryNudge := false
		for _, m := range child.runner.History() {
			if m.Role == provider.RoleUser && len(m.Parts) > 0 && m.Parts[0].Text == emptySummaryNudge {
				foundSummaryNudge = true
			}
		}
		if !foundSummaryNudge {
			t.Fatalf("expected emptySummaryNudge when files were already written (calls=%d)", gen.calls())
		}
	})

	t.Run("silent zero-write coding subagent is classified as failed", func(t *testing.T) {
		t.Parallel()
		child, gen := newLeasedChild(t, t.TempDir(), [][]provider.StreamResponse{
			readRound,
			empty,
			empty,
		})
		if _, err := child.run(testContext(t), "build out.txt", func(string) {}); err != nil {
			t.Fatalf("child.run: %v", err)
		}
		last := gen.lastRequest().Messages
		if final := last[len(last)-1]; final.Role != provider.RoleUser || final.Parts[0].Text != emptyCodingContinueNudge {
			t.Fatalf("last request ends on %+v, want emptyCodingContinueNudge", final)
		}
		res := buildSubagentResult(child, "coding", nil, 1, 2)
		if res["status"] != subagentStatusFailed {
			t.Fatalf("status = %v, want failed (%v)", res["status"], res)
		}
		if errText, _ := res["error"].(string); errText == "" {
			t.Fatalf("expected non-empty error field on failed zero-write handoff: %v", res)
		}
		if next, _ := res["next_step"].(string); !strings.Contains(next, "without writing any files") {
			t.Fatalf("next_step = %q, want explicit recovery instruction", next)
		}
	})

	t.Run("non-empty explanation with zero writes remains completed", func(t *testing.T) {
		t.Parallel()
		child, _ := newLeasedChild(t, t.TempDir(), [][]provider.StreamResponse{
			{{TextDelta: "Already implemented; nothing to change."}, {Done: true}},
		})
		if _, err := child.run(testContext(t), "build out.txt", func(string) {}); err != nil {
			t.Fatalf("child.run: %v", err)
		}
		res := buildSubagentResult(child, "coding", nil, 1, 2)
		if res["status"] != subagentStatusCompleted {
			t.Fatalf("status = %v, want completed when non-empty explanation given (%v)", res["status"], res)
		}
	})

	t.Run("preamble text on earlier tool round does not mask silent zero-write failure", func(t *testing.T) {
		t.Parallel()
		preambleRead := []provider.StreamResponse{
			{TextDelta: "Let me inspect seed.txt first."},
			{ToolCalls: []provider.ToolCall{{
				Name: tools.ReadFileToolName,
				Args: map[string]any{tools.ParamFilePath: "seed.txt"},
			}}},
			{Done: true},
		}
		child, _ := newLeasedChild(t, t.TempDir(), [][]provider.StreamResponse{
			preambleRead,
			empty,
			empty,
		})
		if _, err := child.run(testContext(t), "build out.txt", func(string) {}); err != nil {
			t.Fatalf("child.run: %v", err)
		}
		res := buildSubagentResult(child, "coding", nil, 1, 2)
		if res["status"] != subagentStatusFailed {
			t.Fatalf("status = %v, want failed when final turn is empty despite earlier preamble (%v)", res["status"], res)
		}
	})

	t.Run("research subagent reasoning-only empty reply is nudged and fails if still empty", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		gen := &fakeGenerator{batches: [][]provider.StreamResponse{
			reasoningOnly,
			empty,
		}}
		runner, err := NewRunner(RunnerConfig{
			Generator:    gen,
			Model:        "test-model",
			WorkDir:      root,
			ApprovalMode: ApprovalYolo,
			Interactive:  false,
			AgentID:      "research-1",
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		child := &subagent{runner: runner, id: "research-1", desc: "investigate"}
		if _, err := child.run(testContext(t), "check layout", func(string) {}); err != nil {
			t.Fatalf("child.run: %v", err)
		}
		if got := gen.calls(); got != 2 {
			t.Fatalf("generator calls = %d, want 2 (reasoning-only + summary nudge)", got)
		}
		res := buildSubagentResult(child, "research", nil, 1, 2)
		if res["status"] != subagentStatusFailed {
			t.Fatalf("research empty status = %v, want failed (%v)", res["status"], res)
		}
		if errText, _ := res["error"].(string); !strings.Contains(errText, "no final response") {
			t.Fatalf("research empty error = %q, want no final response", errText)
		}
	})
}

func TestSoloParentReasoningOnlyEmptyReply(t *testing.T) {
	t.Parallel()

	autoTitleOff := string(config.AutoTitleOff)
	newSoloRunner := func(t *testing.T, root string, batches [][]provider.StreamResponse) (*Runner, *fakeGenerator) {
		t.Helper()
		gen := &fakeGenerator{batches: batches}
		rec := session.NewRecorder(t.TempDir(), "solo-"+strings.ReplaceAll(t.Name(), "/", "_"), "hash", "main")
		settings := &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: "openrouter",
				Custom: map[string]config.CustomProviderDefinition{
					"openrouter": {WireFormat: config.WireFormatOpenAIChat, BaseURL: "https://openrouter.ai/api/v1"},
				},
				Extra: nil,
			},
			Sagittarius: &config.SagittariusSettings{
				Sessions: &config.SagittariusSessionsConfig{AutoTitle: &autoTitleOff},
			},
		}
		// Explicitly disable replay reasoning history so KeepReasoningHistory == false.
		if err := provider.SetProviderReasoningHistory(settings, "openrouter", string(config.ReasoningHistoryNone)); err != nil {
			t.Fatalf("SetProviderReasoningHistory: %v", err)
		}
		runner, err := NewRunner(RunnerConfig{
			Generator:       gen,
			Model:           "qwen/qwen4-35b-a3b",
			WorkDir:         root,
			ApprovalMode:    ApprovalYolo,
			Interactive:     false,
			InitialMode:     modes.ModeAgent,
			SessionRecorder: rec,
			Settings:        settings,
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		t.Cleanup(func() { _ = runner.Close() })
		return runner, gen
	}

	reasoningOnlyWithUsage := func(inTok, outTok, reasonTok int, cost float64) []provider.StreamResponse {
		return []provider.StreamResponse{
			{ReasoningDelta: "planning the changes internally..."},
			{Usage: &provider.Usage{
				InputTokens:     inTok,
				OutputTokens:    outTok,
				ReasoningTokens: reasonTok,
				CostUSD:         cost,
				CostKnown:       true,
			}},
			{Done: true},
		}
	}

	writeRound := []provider.StreamResponse{
		{ToolCalls: []provider.ToolCall{{
			ID:   "call-write-1",
			Name: tools.WriteFileToolName,
			Args: map[string]any{
				tools.ParamFilePath:         "out.txt",
				tools.WriteFileParamContent: "ok",
			},
		}}},
		{Done: true},
	}

	readWithPreambleRound := []provider.StreamResponse{
		{TextDelta: "Let me inspect input.txt first."},
		{ToolCalls: []provider.ToolCall{{
			ID:   "call-read-1",
			Name: tools.ReadFileToolName,
			Args: map[string]any{tools.ParamFilePath: "input.txt"},
		}}},
		{Done: true},
	}

	t.Run("turn-1 reasoning-only nudges and preserves round-1 ATIF telemetry on recovery", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner, gen := newSoloRunner(t, root, [][]provider.StreamResponse{
			reasoningOnlyWithUsage(120, 45, 45, 0.0025),
			writeRound,
			{{TextDelta: "Created out.txt."}, {Done: true}},
		})

		var stdout bytes.Buffer
		if err := runner.RunHeadless(testContext(t), "write out.txt", &stdout); err != nil {
			t.Fatalf("RunHeadless: %v", err)
		}
		if gen.calls() != 3 {
			t.Fatalf("calls = %d, want 3", gen.calls())
		}
		// Verify round-1 KeepReasoningHistory was false and round-2 saw emptyParentContinueNudge.
		foundNudge := false
		for _, m := range runner.History() {
			if m.Role == provider.RoleUser && len(m.Parts) > 0 && m.Parts[0].Text == emptyParentContinueNudge {
				foundNudge = true
			}
		}
		if !foundNudge {
			t.Fatal("expected emptyParentContinueNudge in runner history")
		}

		loaded, err := session.LoadSession(runner.SessionFilePath())
		if err != nil {
			t.Fatalf("LoadSession: %v", err)
		}
		if loaded.Outcome != session.OutcomeDone {
			t.Fatalf("Outcome = %q, want %q", loaded.Outcome, session.OutcomeDone)
		}
		traj, err := trajectory.FromSession(loaded, nil, trajectory.Options{})
		if err != nil {
			t.Fatalf("FromSession: %v", err)
		}
		if errs := trajectory.Validate(traj); len(errs) > 0 {
			t.Fatalf("trajectory.Validate errors: %+v", errs)
		}
		if traj.FinalMetrics == nil || traj.FinalMetrics.TotalCompletionTokens == nil || *traj.FinalMetrics.TotalCompletionTokens < 45 {
			t.Fatalf("FinalMetrics lost round-1 completion tokens: %+v", traj.FinalMetrics)
		}
		if traj.FinalMetrics.TotalCostUSD == nil || *traj.FinalMetrics.TotalCostUSD < 0.0025 {
			t.Fatalf("FinalMetrics lost round-1 cost: %+v", traj.FinalMetrics)
		}
		if got, _ := traj.FinalMetrics.Extra["reasoning_tokens"].(int); got < 45 {
			t.Fatalf("FinalMetrics reasoning_tokens = %v, want >= 45", traj.FinalMetrics.Extra)
		}
	})

	t.Run("turn-1 reasoning-only staying empty fails headless RunTurn and records ATIF error outcome", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner, gen := newSoloRunner(t, root, [][]provider.StreamResponse{
			reasoningOnlyWithUsage(100, 30, 30, 0.0010),
			reasoningOnlyWithUsage(140, 20, 20, 0.0008),
		})

		var stdout bytes.Buffer
		err := runner.RunHeadless(testContext(t), "write out.txt", &stdout)
		if err == nil {
			t.Fatal("RunHeadless returned nil, want non-nil error after empty reasoning retries exhausted")
		}
		if !strings.Contains(err.Error(), emptyReasoningReplyMsg) {
			t.Fatalf("err = %v, want %q", err, emptyReasoningReplyMsg)
		}
		if gen.calls() != 2 {
			t.Fatalf("calls = %d, want 2", gen.calls())
		}

		loaded, err := session.LoadSession(runner.SessionFilePath())
		if err != nil {
			t.Fatalf("LoadSession: %v", err)
		}
		if loaded.Outcome != session.OutcomeError {
			t.Fatalf("Outcome = %q, want %q", loaded.Outcome, session.OutcomeError)
		}
		traj, err := trajectory.FromSession(loaded, nil, trajectory.Options{})
		if err != nil {
			t.Fatalf("FromSession: %v", err)
		}
		if errs := trajectory.Validate(traj); len(errs) > 0 {
			t.Fatalf("trajectory.Validate errors: %+v", errs)
		}
		if got, _ := traj.FinalMetrics.Extra["outcome"].(string); got != session.OutcomeError {
			t.Fatalf("ATIF outcome = %v, want %q", got, session.OutcomeError)
		}
		if traj.FinalMetrics.TotalPromptTokens == nil || *traj.FinalMetrics.TotalPromptTokens != 240 {
			t.Fatalf("TotalPromptTokens = %v, want 240 (100+140)", traj.FinalMetrics.TotalPromptTokens)
		}
		if traj.FinalMetrics.TotalCompletionTokens == nil || *traj.FinalMetrics.TotalCompletionTokens != 50 {
			t.Fatalf("TotalCompletionTokens = %v, want 50 (30+20)", traj.FinalMetrics.TotalCompletionTokens)
		}
		if traj.FinalMetrics.TotalCostUSD == nil || *traj.FinalMetrics.TotalCostUSD < 0.0017 {
			t.Fatalf("TotalCostUSD = %v, want ~0.0018", traj.FinalMetrics.TotalCostUSD)
		}
	})

	t.Run("post-exploration zero-write reasoning-only collapses get continue nudge and fail if silent", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "input.txt"), []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
		runner, gen := newSoloRunner(t, root, [][]provider.StreamResponse{
			readWithPreambleRound,
			reasoningOnlyWithUsage(200, 60, 60, 0.003),
			reasoningOnlyWithUsage(240, 25, 25, 0.001),
		})
		events, err := runner.RunTurn(testContext(t), "modify input.txt")
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		var errText string
		for _, ev := range collectEvents(t, events) {
			if ev.Type == ui.StreamError {
				errText = ev.Text
			}
		}
		if errText != emptyReasoningReplyMsg {
			t.Fatalf("StreamError = %q, want %q", errText, emptyReasoningReplyMsg)
		}
		if gen.calls() != 3 {
			t.Fatalf("calls = %d, want 3", gen.calls())
		}
		last := gen.lastRequest().Messages
		if final := last[len(last)-1]; final.Role != provider.RoleUser || final.Parts[0].Text != emptyParentContinueNudge {
			t.Fatalf("last nudge = %+v, want emptyParentContinueNudge", final)
		}
		if got := loadedSessionOutcome(t, runner); got != session.OutcomeError {
			t.Fatalf("Outcome = %q, want %q", got, session.OutcomeError)
		}
	})

	t.Run("turn-1 reasoning-only recovers with write and then ends silently without false error", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner, _ := newSoloRunner(t, root, [][]provider.StreamResponse{
			reasoningOnlyWithUsage(100, 30, 30, 0.001),
			writeRound,
			{{Done: true}},
		})
		events, err := runner.RunTurn(testContext(t), "write out.txt")
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		sawNotice := false
		for _, ev := range collectEvents(t, events) {
			if ev.Type == ui.StreamError {
				t.Fatalf("unexpected StreamError after successful file write: %+v", ev)
			}
			if ev.Type == ui.StreamInfo && ev.Text == emptySummaryNotice {
				sawNotice = true
			}
		}
		if !sawNotice {
			t.Fatal("expected emptySummaryNotice after write + silent close")
		}
		if got := loadedSessionOutcome(t, runner); got != session.OutcomeDone {
			t.Fatalf("Outcome = %q, want %q", got, session.OutcomeDone)
		}
	})

	t.Run("multi-turn isolates wroteInTurn so turn 2 without writes still fails on reasoning collapse", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner, _ := newSoloRunner(t, root, [][]provider.StreamResponse{
			writeRound,
			{{TextDelta: "Turn 1 done."}, {Done: true}},
			readWithPreambleRound,
			reasoningOnlyWithUsage(150, 40, 40, 0.002),
			reasoningOnlyWithUsage(180, 20, 20, 0.001),
		})
		if err := runner.RunHeadless(testContext(t), "write out.txt", &bytes.Buffer{}); err != nil {
			t.Fatalf("Turn 1 RunHeadless: %v", err)
		}
		err := runner.RunHeadless(testContext(t), "now inspect and fix", &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), emptyReasoningReplyMsg) {
			t.Fatalf("Turn 2 RunHeadless err = %v, want %q", err, emptyReasoningReplyMsg)
		}
		if got := loadedSessionOutcome(t, runner); got != session.OutcomeError {
			t.Fatalf("Turn 2 Outcome = %q, want %q", got, session.OutcomeError)
		}
	})

	t.Run("ModeDebug recovers with file write and silent close without false error", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		runner, _ := newSoloRunner(t, root, [][]provider.StreamResponse{
			reasoningOnlyWithUsage(100, 30, 30, 0.001),
			writeRound,
			{{Done: true}},
		})
		runner.SetInteractionMode(modes.ModeDebug)
		events, err := runner.RunTurn(testContext(t), "fix bug in out.txt")
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		sawNotice := false
		for _, ev := range collectEvents(t, events) {
			if ev.Type == ui.StreamError {
				t.Fatalf("unexpected StreamError in ModeDebug after write: %+v", ev)
			}
			if ev.Type == ui.StreamInfo && ev.Text == emptySummaryNotice {
				sawNotice = true
			}
		}
		if !sawNotice {
			t.Fatal("expected emptySummaryNotice in ModeDebug after write + silent close")
		}
		if got := loadedSessionOutcome(t, runner); got != session.OutcomeDone {
			t.Fatalf("Outcome = %q, want %q", got, session.OutcomeDone)
		}
	})

	t.Run("canceled empty reasoning round returns context error and drains cleanly", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		ctx, cancel := context.WithCancel(testContext(t))
		// Emit >8 reasoning deltas (filling out cap=8) then Done, canceling ctx mid-stream.
		gen := &cancelOnEmptyGen{cancel: cancel}
		rec := session.NewRecorder(t.TempDir(), "solo-cancel-empty", "hash", "main")
		runner, err := NewRunner(RunnerConfig{
			Generator:       gen,
			Model:           "qwen/qwen4-35b-a3b",
			WorkDir:         root,
			ApprovalMode:    ApprovalYolo,
			Interactive:     false,
			InitialMode:     modes.ModeAgent,
			SessionRecorder: rec,
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		t.Cleanup(func() { _ = runner.Close() })

		err = runner.RunHeadless(ctx, "do work", &bytes.Buffer{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunHeadless err = %v, want context.Canceled", err)
		}
		if runner.turnActive.Load() {
			t.Fatal("turnActive still true after RunHeadless returned (runAgentLoop leaked)")
		}
	})
}

type cancelOnEmptyGen struct {
	cancel context.CancelFunc
}

func (g *cancelOnEmptyGen) GenerateContentStream(_ context.Context, _ *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	ch := make(chan provider.StreamResponse, 16)
	for range 12 {
		ch <- provider.StreamResponse{ReasoningDelta: "thinking..."}
	}
	ch <- provider.StreamResponse{Done: true}
	close(ch)
	g.cancel()
	return ch, nil
}
