package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestRepeatToolTracker(t *testing.T) {
	t.Parallel()

	t.Run("canonicalizes map keys and escalates at 3, 5, 8", func(t *testing.T) {
		t.Parallel()
		var tr repeatToolTracker
		callA := []provider.ToolCall{{ID: "c1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "a.go", "start_line": 1}}}
		callB := []provider.ToolCall{{ID: "c2", Name: tools.ReadFileToolName, Args: map[string]any{"start_line": 1, "file_path": "a.go"}}}
		okResp := []provider.FunctionResponse{{CallID: "c1", Name: tools.ReadFileToolName, Response: map[string]any{"content": "ok"}}}

		var got []int
		for round := 1; round <= 9; round++ {
			calls := callA
			if round%2 == 0 {
				calls = callB
			}
			msg := tr.Observe(calls, okResp)
			if msg != "" {
				got = append(got, round)
				if round >= 5 && !strings.Contains(msg, `"file_path":"a.go"`) {
					t.Fatalf("round %d detailed reminder missing args preview: %q", round, msg)
				}
			}
		}
		if len(got) != 3 || got[0] != 3 || got[1] != 5 || got[2] != 8 {
			t.Fatalf("reminder rounds = %v, want [3 5 8]", got)
		}
	})

	t.Run("counts denied calls too", func(t *testing.T) {
		t.Parallel()
		var tr repeatToolTracker
		calls := []provider.ToolCall{{ID: "d1", Name: tools.ShellToolName, Args: map[string]any{"command": "rm -rf /tmp/x"}}}
		denied := []provider.FunctionResponse{{CallID: "d1", Name: tools.ShellToolName, Response: map[string]any{"error": "permission denied"}}}
		for round := 1; round <= 2; round++ {
			if msg := tr.Observe(calls, denied); msg != "" {
				t.Fatalf("unexpected early reminder on denied round %d: %q", round, msg)
			}
		}
		if msg := tr.Observe(calls, denied); !strings.Contains(msg, "3 rounds in a row") {
			t.Fatalf("expected reminder on 3rd denied call, got %q", msg)
		}
	})

	t.Run("exempts successful wait_until but counts failing wait_until", func(t *testing.T) {
		t.Parallel()
		var tr repeatToolTracker
		calls := []provider.ToolCall{{ID: "w1", Name: tools.WaitUntilToolName, Args: map[string]any{"command": "true"}}}
		okResp := []provider.FunctionResponse{{CallID: "w1", Name: tools.WaitUntilToolName, Response: map[string]any{"status": "ok"}}}
		for range 6 {
			if msg := tr.Observe(calls, okResp); msg != "" {
				t.Fatalf("successful wait_until should not trigger reminder, got %q", msg)
			}
		}
		errResp := []provider.FunctionResponse{{CallID: "w1", Name: tools.WaitUntilToolName, Response: map[string]any{"error": "timeout"}}}
		for round := 1; round <= 2; round++ {
			if msg := tr.Observe(calls, errResp); msg != "" {
				t.Fatalf("unexpected early reminder on failing wait_until round %d: %q", round, msg)
			}
		}
		if msg := tr.Observe(calls, errResp); msg == "" {
			t.Fatal("expected reminder on 3rd failing wait_until")
		}
	})
}

func TestRunawayStreamWatch(t *testing.T) {
	t.Parallel()

	t.Run("detects repeated prose loop", func(t *testing.T) {
		t.Parallel()
		var w runawayStreamWatch
		chunk := "I will now fix this exact bug carefully and thoroughly without skipping anything.\n"
		triggered := false
		for range 400 {
			if w.Add(chunk) {
				triggered = true
				break
			}
		}
		if !triggered {
			t.Fatal("expected runawayStreamWatch to detect repeated prose loop")
		}
		if len(w.tail) > runawayTailBytes {
			t.Fatalf("tail len = %d, exceeds cap %d", len(w.tail), runawayTailBytes)
		}
	})

	t.Run("does not trigger on distinct SQL INSERT rows", func(t *testing.T) {
		t.Parallel()
		var w runawayStreamWatch
		for i := range 500 {
			row := fmt.Sprintf("INSERT INTO events (id, name, payload) VALUES (%d, 'evt_%d', 'payload_value_%d');\n", i, i, i*7)
			if w.Add(row) {
				t.Fatalf("false positive on distinct SQL INSERT row %d", i)
			}
		}
	})

	t.Run("runner replaces runaway stream output with placeholder", func(t *testing.T) {
		t.Parallel()
		loopLine := "This model is stuck repeating the exact same sentence forever and ever.\n"
		var batches []provider.StreamResponse
		for range 400 {
			batches = append(batches, provider.StreamResponse{TextDelta: loopLine})
		}
		batches = append(batches, provider.StreamResponse{Done: true})

		gen := &fakeGenerator{batches: [][]provider.StreamResponse{batches}}
		runner, err := NewRunner(RunnerConfig{
			Generator:    gen,
			Model:        "test-model",
			WorkDir:      t.TempDir(),
			ApprovalMode: ApprovalYolo,
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		events, err := runner.RunTurn(testContext(t), "generate something")
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		gotPlaceholder := false
		gotErr := false
		for _, ev := range collectEvents(t, events) {
			if ev.Type == ui.StreamInfo && ev.Text == runawayRepetitionPlaceholder {
				gotPlaceholder = true
			}
			if ev.Type == ui.StreamError {
				gotErr = true
			}
		}
		if !gotPlaceholder || !gotErr {
			t.Fatalf("gotPlaceholder=%v gotErr=%v, want both true", gotPlaceholder, gotErr)
		}
		hist := runner.History()
		last := hist[len(hist)-1]
		if len(last.Parts) == 0 || last.Parts[0].Text != runawayRepetitionPlaceholder {
			t.Fatalf("last history message = %+v, want placeholder", last)
		}
	})
}
