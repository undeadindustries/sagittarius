package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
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
