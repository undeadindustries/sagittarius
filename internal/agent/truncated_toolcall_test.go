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

func TestTruncatedToolCallIsNotExecuted(t *testing.T) {
	t.Parallel()

	for _, finishReason := range []string{"length", "MAX_TOKENS"} {
		t.Run(finishReason, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			target := filepath.Join(root, "should_not_exist.txt")

			gen := &fakeGenerator{
				batches: [][]provider.StreamResponse{
					{
						{
							ToolCalls: []provider.ToolCall{{
								ID:   "call-trunc-1",
								Name: tools.WriteFileToolName,
								Args: map[string]any{
									tools.ParamFilePath:         target,
									tools.WriteFileParamContent: "truncated partial content",
								},
							}},
							FinishReason: finishReason,
						},
						{Done: true},
					},
					{
						{TextDelta: "retried safely"},
						{Done: true},
					},
				},
			}
			runner, err := NewRunner(RunnerConfig{
				Generator:    gen,
				Model:        "test-model",
				WorkDir:      root,
				ApprovalMode: ApprovalYolo,
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			events, err := runner.RunTurn(testContext(t), "write the file")
			if err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			var gotText strings.Builder
			gotSkipInfo := false
			gotDone := false
			for _, ev := range collectEvents(t, events) {
				switch ev.Type {
				case ui.StreamError:
					t.Fatalf("unexpected error: %q %v", ev.Text, ev.Err)
				case ui.StreamTextDelta:
					gotText.WriteString(ev.Text)
				case ui.StreamInfo:
					if strings.Contains(ev.Text, "Skipped truncated tool call") {
						gotSkipInfo = true
					}
				case ui.StreamDone:
					gotDone = true
				}
			}
			if !gotDone || !gotSkipInfo || !strings.Contains(gotText.String(), "retried safely") {
				t.Fatalf("done=%v skipInfo=%v text=%q", gotDone, gotSkipInfo, gotText.String())
			}
			if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
				t.Fatalf("expected truncated write_file not to run, stat err = %v", statErr)
			}

			lastMsgs := gen.lastRequest().Messages
			var foundErrResp bool
			for _, msg := range lastMsgs {
				for _, p := range msg.Parts {
					if p.FunctionResponse != nil && p.FunctionResponse.CallID == "call-trunc-1" {
						errMsg, _ := p.FunctionResponse.Response["error"].(string)
						if errMsg != truncatedToolCallErrorMsg {
							t.Fatalf("error response = %q, want %q", errMsg, truncatedToolCallErrorMsg)
						}
						foundErrResp = true
					}
				}
			}
			if !foundErrResp {
				t.Fatal("expected synthetic error FunctionResponse for truncated call ID")
			}
		})
	}
}
