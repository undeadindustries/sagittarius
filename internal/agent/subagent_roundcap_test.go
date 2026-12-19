package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

type recordingRoundCapGen struct {
	mu         sync.Mutex
	reqs       []*provider.GenerateRequest
	batches    [][]provider.StreamResponse
	resetCount int
}

func (g *recordingRoundCapGen) ResetResponseChain() {
	g.mu.Lock()
	g.resetCount++
	g.mu.Unlock()
}

func (g *recordingRoundCapGen) GenerateContentStream(_ context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	g.mu.Lock()
	idx := len(g.reqs)
	cloned := *req
	cloned.Messages = append([]provider.Message(nil), req.Messages...)
	cloned.Tools = append([]provider.ToolDeclaration(nil), req.Tools...)
	g.reqs = append(g.reqs, &cloned)
	var batch []provider.StreamResponse
	if idx < len(g.batches) {
		batch = append([]provider.StreamResponse(nil), g.batches[idx]...)
	}
	g.mu.Unlock()

	ch := make(chan provider.StreamResponse, len(batch))
	for _, r := range batch {
		ch <- r
	}
	close(ch)
	return ch, nil
}

func TestResearchSubagentRoundCapGracefulWrapUpPreservesCacheAndTools(t *testing.T) {
	t.Parallel()

	capTwo := 2
	settings := openAISettingsWithModelPins(map[string]int{"parent-model": 100_000})
	settings.Sagittarius.Debug = &config.SagittariusDebugConfig{AssertPromptCache: new(true)}
	settings.Sagittarius.Subagents = &config.SagittariusSubagents{
		Research: &config.SagittariusSubagentClass{
			Enabled:       new(true),
			MaxToolRounds: &capTwo,
		},
	}

	h := newSubagentHarness(t, settings)
	targetFile := filepath.Join(h.parent.WorkDir(), "notes.txt")
	if err := os.WriteFile(targetFile, []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	childGen := &recordingRoundCapGen{
		batches: [][]provider.StreamResponse{
			{{ToolCalls: []provider.ToolCall{{ID: "c1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "notes.txt", "start_line": 1, "end_line": 2}}}}},
			{{ToolCalls: []provider.ToolCall{{ID: "c2", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "notes.txt", "start_line": 2, "end_line": 3}}}}},
			{{
				TextDelta: "OUTCOME: partial\nVerified notes.txt:1-3; remaining callers were not checked.",
				Usage:     &provider.Usage{InputTokens: 320, OutputTokens: 25, CachedTokens: 280},
			}},
		},
	}
	h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
		return childGen, nil
	}

	task := newTaskTool(h.parent, false)
	got, err := task.Execute(context.Background(), map[string]any{
		"description": "Audit notes.txt",
		"prompt":      "Inspect notes.txt thoroughly.",
	})
	if err != nil {
		t.Fatalf("task.Execute returned error on round cap: %v", err)
	}

	if got["status"] != subagentStatusIncomplete {
		t.Errorf("status = %v, want %q", got["status"], subagentStatusIncomplete)
	}
	if got["round_capped"] != true {
		t.Errorf("round_capped = %v, want true", got["round_capped"])
	}
	if got["reported_outcome"] != reportedOutcomePartial {
		t.Errorf("reported_outcome = %v, want %q", got["reported_outcome"], reportedOutcomePartial)
	}
	if _, hasErr := got["error"]; hasErr {
		t.Errorf("incomplete round-capped hand-off must omit error key, got %v", got["error"])
	}
	wantSummary := "Verified notes.txt:1-3; remaining callers were not checked."
	if got["summary"] != wantSummary {
		t.Errorf("summary = %q, want %q", got["summary"], wantSummary)
	}

	childGen.mu.Lock()
	defer childGen.mu.Unlock()
	if len(childGen.reqs) != 3 {
		t.Fatalf("LLM call count = %d, want 3 (2 tool rounds + 1 wrap-up)", len(childGen.reqs))
	}
	if childGen.resetCount != 1 {
		t.Errorf("ResetResponseChain count = %d, want 1 before wrap-up", childGen.resetCount)
	}

	wrapReq := childGen.reqs[2]
	if len(wrapReq.Tools) == 0 {
		t.Fatal("wrap-up request stripped req.Tools; must preserve tool declarations for Anthropic validity and KV cache")
	}
	if !strings.Contains(wrapReq.SystemInstruction, "2 tool-call rounds") {
		t.Errorf("child system prompt missing tool-round budget note:\n%s", wrapReq.SystemInstruction)
	}
	lastMsg := wrapReq.Messages[len(wrapReq.Messages)-1]
	if lastMsg.Role != provider.RoleUser {
		t.Fatalf("wrap-up trailing message role = %q, want %q", lastMsg.Role, provider.RoleUser)
	}
	if len(wrapReq.Messages) >= 2 && wrapReq.Messages[len(wrapReq.Messages)-2].Role == provider.RoleUser {
		t.Fatal("wrap-up produced consecutive RoleUser messages")
	}
	if lastMsg.Parts[0].FunctionResponse == nil {
		t.Fatal("expected trailing RoleUser message to retain FunctionResponse part")
	}
	if !strings.Contains(lastMsg.Parts[len(lastMsg.Parts)-1].Text, "Tool-round budget reached") {
		t.Errorf("expected wrap-up prompt on trailing RoleUser part, got %+v", lastMsg.Parts)
	}
}

func TestSubagentRoundCapWrapUpIgnoresStubbornToolCalls(t *testing.T) {
	t.Parallel()

	capOne := 1
	settings := openAISettingsWithModelPins(map[string]int{"parent-model": 100_000})
	settings.Sagittarius.Subagents = &config.SagittariusSubagents{
		Coding: &config.SagittariusSubagentClass{
			Enabled:       new(true),
			MaxToolRounds: &capOne,
		},
	}

	h := newSubagentHarness(t, settings)
	targetFile := filepath.Join(h.parent.WorkDir(), "a.txt")
	if err := os.WriteFile(targetFile, []byte("initial\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	var childRef *subagent
	childGen := &recordingRoundCapGen{
		batches: [][]provider.StreamResponse{
			{{ToolCalls: []provider.ToolCall{{ID: "c1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "a.txt"}}}}},
			// Stubborn model tries to call write_file on the wrap-up turn alongside text.
			{{
				TextDelta: "OUTCOME: partial\nRead a.txt; ran out of rounds before writing.",
				ToolCalls: []provider.ToolCall{{
					ID:   "forbidden_wrap_write",
					Name: tools.WriteFileToolName,
					Args: map[string]any{"file_path": "a.txt", "content": "MUTATED\n"},
				}},
			}},
		},
	}
	h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
		return childGen, nil
	}

	spec := subagentSpec{
		description: "Edit a.txt",
		mode:        modes.ModeAgent,
		class:       config.SubagentCoding,
		approval:    ApprovalYolo,
	}
	lease, err := tools.ParseWriteLease([]string{"a.txt"})
	if err != nil {
		t.Fatalf("ParseWriteLease: %v", err)
	}
	spec.lease = &lease
	childRef, err = h.parent.newSubagent(context.Background(), spec)
	if err != nil {
		t.Fatalf("newSubagent: %v", err)
	}
	_, runErr := childRef.run(context.Background(), "Update a.txt", func(string) {})
	if runErr == nil || !childRef.roundCapped {
		t.Fatalf("expected roundCapped error, got err=%v roundCapped=%v", runErr, childRef.roundCapped)
	}

	onDisk, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(onDisk) != "initial\n" {
		t.Fatalf("wrap-up executed forbidden write_file: got %q", string(onDisk))
	}

	for _, msg := range childRef.runner.History() {
		for _, p := range msg.Parts {
			if p.FunctionCall != nil && p.FunctionCall.ID == "forbidden_wrap_write" {
				t.Fatalf("orphan FunctionCall leaked into child history: %+v", p.FunctionCall)
			}
		}
	}
}

func TestReviewBatchAcceptsRoundCappedVerdictWithoutRetrying(t *testing.T) {
	t.Parallel()

	capOne := 1
	settings := openAISettingsWithModelPins(map[string]int{"parent-model": 100_000})
	settings.Sagittarius.Subagents = &config.SagittariusSubagents{
		Reviewer: &config.SagittariusSubagentClass{
			Enabled:       new(true),
			MaxToolRounds: &capOne,
		},
	}

	h := newSubagentHarness(t, settings)
	targetFile := filepath.Join(h.parent.WorkDir(), "mod.go")
	if err := os.WriteFile(targetFile, []byte("package mod\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	launches := 0
	h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
		launches++
		return &recordingRoundCapGen{
			batches: [][]provider.StreamResponse{
				{{ToolCalls: []provider.ToolCall{{ID: "r1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "mod.go"}}}}},
				{{TextDelta: "- mod.go:1: missing exported NewClient constructor required by contract\nVERDICT: FAIL"}},
			},
		}, nil
	}

	res, err := h.parent.reviewBatch(
		context.Background(),
		"call-1",
		1,
		"Expose NewClient()",
		[]batchOutcome{{desc: "build mod", summary: "created mod.go"}},
		[]string{"mod.go"},
		func(ui.StreamEvent) {},
	)
	if err != nil {
		t.Fatalf("reviewBatch error: %v", err)
	}
	if launches != 1 {
		t.Errorf("reviewer launches = %d, want 1 (must not retry a round-capped reviewer)", launches)
	}
	if res["verdict"] != reviewVerdictFail {
		t.Errorf("verdict = %v, want %q", res["verdict"], reviewVerdictFail)
	}
	findings, _ := res["findings"].(string)
	if !strings.Contains(findings, "mod.go:1") {
		t.Errorf("findings = %q, want mod.go:1 finding preserved", findings)
	}
}

func TestRunBatchFixPreservesWrittenPathsOnRoundCap(t *testing.T) {
	t.Parallel()

	capTwo := 2
	settings := openAISettingsWithModelPins(map[string]int{"parent-model": 100_000})
	settings.Sagittarius.Subagents = &config.SagittariusSubagents{
		Coding: &config.SagittariusSubagentClass{
			Enabled:       new(true),
			MaxToolRounds: &capTwo,
		},
	}

	h := newSubagentHarness(t, settings)
	targetFile := filepath.Join(h.parent.WorkDir(), "fixme.go")
	if err := os.WriteFile(targetFile, []byte("package fixme\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
		return &recordingRoundCapGen{
			batches: [][]provider.StreamResponse{
				{{ToolCalls: []provider.ToolCall{{ID: "f1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "fixme.go"}}}}},
				{{ToolCalls: []provider.ToolCall{{ID: "f2", Name: tools.WriteFileToolName, Args: map[string]any{"file_path": "fixme.go", "content": "package fixme\n\nfunc Fixed() {}\n"}}}}},
				{{TextDelta: "OUTCOME: partial\nUpdated fixme.go; ran out of rounds before checks."}},
			},
		}, nil
	}

	changed, err := h.parent.runBatchFix(
		context.Background(),
		"call-1",
		1,
		"Provide Fixed()",
		[]string{"fixme.go"},
		"fixme.go:1: missing Fixed()",
		[]string{"fixme.go"},
		func(ui.StreamEvent) {},
	)
	if err != nil {
		t.Fatalf("runBatchFix returned error despite writing leased file: %v", err)
	}
	if !reflect.DeepEqual(changed, []string{"fixme.go"}) {
		t.Errorf("changed = %v, want [fixme.go]", changed)
	}
}

func TestParentRunnerWithoutWrapUpPromptMakesNoExtraCallOnRoundCap(t *testing.T) {
	t.Parallel()

	capOne := 1
	gen := &recordingRoundCapGen{
		batches: [][]provider.StreamResponse{
			{{ToolCalls: []provider.ToolCall{{ID: "p1", Name: tools.ListDirectoryToolName, Args: map[string]any{"dir_path": "."}}}}},
			{{TextDelta: "should never be requested"}},
		},
	}
	runner, err := NewRunner(RunnerConfig{
		Generator:             gen,
		Model:                 "parent-model",
		WorkDir:               t.TempDir(),
		ApprovalMode:          ApprovalYolo,
		Interactive:           false,
		InitialMode:           modes.ModeAgent,
		MaxToolRoundsOverride: &capOne,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	t.Cleanup(func() { _ = runner.Close() })

	stream, err := runner.RunTurn(context.Background(), "list files")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	for range stream {
	}

	gen.mu.Lock()
	defer gen.mu.Unlock()
	if len(gen.reqs) != 1 {
		t.Fatalf("parent LLM call count = %d, want 1 (no wrap-up call without RoundCapWrapUpPrompt)", len(gen.reqs))
	}
}

func TestSubagentRoundCapAsyncWrapUpStreamErrorKeepsRoundCapped(t *testing.T) {
	t.Parallel()

	capOne := 1
	settings := openAISettingsWithModelPins(map[string]int{"parent-model": 100_000})
	settings.Sagittarius.Subagents = &config.SagittariusSubagents{
		Research: &config.SagittariusSubagentClass{
			Enabled:       new(true),
			MaxToolRounds: &capOne,
		},
		Coding: &config.SagittariusSubagentClass{
			Enabled:       new(true),
			MaxToolRounds: &capOne,
		},
	}

	h := newSubagentHarness(t, settings)
	targetFile := filepath.Join(h.parent.WorkDir(), "fixme.go")
	if err := os.WriteFile(targetFile, []byte("package fixme\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	t.Run("research subagent stays incomplete and round_capped on async 503 wrap-up error", func(t *testing.T) {
		h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
			return &recordingRoundCapGen{
				batches: [][]provider.StreamResponse{
					{{ToolCalls: []provider.ToolCall{{ID: "c1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "fixme.go"}}}}},
					{{Error: errors.New("HTTP 503 upstream overloaded")}},
				},
			}, nil
		}

		got, err := newTaskTool(h.parent, false).Execute(context.Background(), map[string]any{
			"description": "Audit fixme.go",
			"prompt":      "Inspect fixme.go.",
		})
		if err != nil {
			t.Fatalf("task.Execute returned error: %v", err)
		}
		if got["status"] != subagentStatusIncomplete {
			t.Errorf("status = %v, want %q", got["status"], subagentStatusIncomplete)
		}
		if got["round_capped"] != true {
			t.Errorf("round_capped = %v, want true", got["round_capped"])
		}
		if _, hasErr := got["error"]; hasErr {
			t.Errorf("expected error key to be omitted on round_capped incomplete hand-off, got %v", got["error"])
		}
	})

	t.Run("runBatchFix retains writtenPaths on async 503 wrap-up error", func(t *testing.T) {
		h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
			return &recordingRoundCapGen{
				batches: [][]provider.StreamResponse{
					{{ToolCalls: []provider.ToolCall{{ID: "f1", Name: tools.WriteFileToolName, Args: map[string]any{"file_path": "fixme.go", "content": "package fixme\n\nfunc Patched() {}\n"}}}}},
					{{Error: errors.New("HTTP 503 upstream overloaded")}},
				},
			}, nil
		}

		changed, err := h.parent.runBatchFix(
			context.Background(),
			"call-err",
			1,
			"Provide Patched()",
			[]string{"fixme.go"},
			"fixme.go:1: missing Patched()",
			[]string{"fixme.go"},
			func(ui.StreamEvent) {},
		)
		if err != nil {
			t.Fatalf("runBatchFix returned error despite writing leased file: %v", err)
		}
		if !reflect.DeepEqual(changed, []string{"fixme.go"}) {
			t.Errorf("changed = %v, want [fixme.go]", changed)
		}
	})
}

func TestReviewBatchRoundCappedEmptyWrapUpReturnsError(t *testing.T) {
	t.Parallel()

	capOne := 1
	settings := openAISettingsWithModelPins(map[string]int{"parent-model": 100_000})
	settings.Sagittarius.Subagents = &config.SagittariusSubagents{
		Reviewer: &config.SagittariusSubagentClass{
			Enabled:       new(true),
			MaxToolRounds: &capOne,
		},
	}

	h := newSubagentHarness(t, settings)
	targetFile := filepath.Join(h.parent.WorkDir(), "mod.go")
	if err := os.WriteFile(targetFile, []byte("package mod\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	launches := 0
	h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
		launches++
		return &recordingRoundCapGen{
			batches: [][]provider.StreamResponse{
				{{ToolCalls: []provider.ToolCall{{ID: "r1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "mod.go"}}}}},
				{{Error: errors.New("HTTP 503 upstream overloaded")}},
			},
		}, nil
	}

	var resultEvent *ui.StreamEvent
	res, err := h.parent.reviewBatch(
		context.Background(),
		"call-empty",
		1,
		"Expose NewClient()",
		[]batchOutcome{{desc: "build mod", summary: "created mod.go"}},
		[]string{"mod.go"},
		func(ev ui.StreamEvent) {
			if ev.Type == ui.StreamToolResult && ev.ToolName == "batch_review" {
				cp := ev
				resultEvent = &cp
			}
		},
	)
	if err != nil {
		t.Fatalf("reviewBatch error: %v", err)
	}
	if launches != 1 {
		t.Errorf("reviewer launches = %d, want 1", launches)
	}
	if res["verdict"] != reviewVerdictError {
		t.Errorf("verdict = %v, want %q", res["verdict"], reviewVerdictError)
	}
	findings, _ := res["findings"].(string)
	if !strings.Contains(findings, roundCapMarker) {
		t.Errorf("findings = %q, want substring %q", findings, roundCapMarker)
	}
	if resultEvent == nil || !resultEvent.IsError {
		t.Errorf("expected IsError=true batch_review card result, got %+v", resultEvent)
	}
}
