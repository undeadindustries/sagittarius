package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestMaxToolRoundsOverride(t *testing.T) {
	t.Parallel()

	n := goal.EvaluatorMaxToolRounds
	runner, err := NewRunner(RunnerConfig{
		Generator:             &fakeGenerator{},
		Model:                 "test-model",
		WorkDir:               t.TempDir(),
		MaxToolRoundsOverride: &n,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if got := runner.maxToolRounds(); got != n {
		t.Fatalf("maxToolRounds() = %d, want %d", got, n)
	}
}

func TestEvaluatorRunnerReadOnlyAndPrompt(t *testing.T) {
	t.Parallel()

	parent, err := NewRunner(RunnerConfig{
		Generator:   &fakeGenerator{},
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	child, err := parent.newEvaluatorRunner(testContext(t))
	if err != nil {
		t.Fatalf("newEvaluatorRunner: %v", err)
	}
	t.Cleanup(func() { _ = child.Close() })

	if child.InteractionMode() != modes.ModeAsk {
		t.Fatalf("mode = %s, want ask", child.InteractionMode())
	}
	if got := child.maxToolRounds(); got != goal.EvaluatorMaxToolRounds {
		t.Fatalf("maxToolRounds = %d, want %d", got, goal.EvaluatorMaxToolRounds)
	}
	if _, ok := child.registry.Lookup(tools.TaskToolName); ok {
		t.Fatal("evaluator must not register task")
	}
	if _, ok := child.registry.Lookup("update_goal"); ok {
		t.Fatal("evaluator must not register update_goal")
	}

	allowed, reason := tools.InteractionModeAllow(child.InteractionMode(), tools.WriteFileToolName, map[string]any{
		tools.ParamFilePath:         "out.go",
		tools.WriteFileParamContent: "hi",
	}, nil)
	if allowed {
		t.Fatalf("write_file allowed in evaluator mode: %s", reason)
	}

	child.rebuildSystem()
	child.modelMu.RLock()
	sys := child.system
	child.modelMu.RUnlock()
	if !strings.Contains(sys, "You did not do this work") {
		t.Fatalf("system prompt missing evaluator stance:\n%s", sys)
	}
	if strings.Contains(sys, "Ask mode ACTIVE") {
		t.Fatal("ask-mode suffix leaked into evaluator prompt")
	}
}

func TestEvaluatorNestingRefused(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{sessionKindSubagent, sessionKindEvaluator} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rec := session.NewRecorder(t.TempDir(), "sid-"+kind, "hash", kind)
			parent, err := NewRunner(RunnerConfig{
				Generator:       &fakeGenerator{},
				Model:           "test-model",
				WorkDir:         t.TempDir(),
				SessionRecorder: rec,
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			if _, err := parent.newEvaluatorRunner(testContext(t)); err == nil {
				t.Fatal("expected nesting refusal")
			}
		})
	}
}

func TestEvaluateGoalTurnSelfJudgeWarningOnce(t *testing.T) {
	t.Parallel()

	jsonReply := []provider.StreamResponse{{
		TextDelta: `{"done": false, "reason": "still open"}`,
		Done:      true,
	}}
	gen := &fakeGenerator{batches: [][]provider.StreamResponse{jsonReply, jsonReply}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.SetGoal(&goal.Goal{
		Objective: "document the adapters",
		Status:    goal.StatusActive,
		MaxTurns:  5,
	})

	ctx := testContext(t)
	first := make(chan ui.StreamEvent, 16)
	if !runner.evaluateGoalTurn(ctx, first, "", true) {
		t.Fatal("expected goal to continue")
	}
	close(first)
	if !infoContains(collectEvents(t, first), selfJudgeWarningText) {
		t.Fatal("first evaluation should announce the worker-judges-itself default")
	}

	second := make(chan ui.StreamEvent, 16)
	if !runner.evaluateGoalTurn(ctx, second, "", true) {
		t.Fatal("expected goal to continue on second eval")
	}
	close(second)
	if infoContains(collectEvents(t, second), selfJudgeWarningText) {
		t.Fatal("self-judge warning must fire only once")
	}
}

func TestEvaluateGoalTurnUsesEvaluatorPrompt(t *testing.T) {
	t.Parallel()

	gen := &fakeGenerator{batches: [][]provider.StreamResponse{
		{{TextDelta: `{"done": false, "reason": "gap remains"}`, Done: true}},
	}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.SetGoal(&goal.Goal{Objective: "add a nil guard", Status: goal.StatusActive, MaxTurns: 3})

	out := make(chan ui.StreamEvent, 16)
	if !runner.evaluateGoalTurn(testContext(t), out, "", true) {
		t.Fatal("expected continuation")
	}
	close(out)
	_ = collectEvents(t, out)

	req := gen.lastRequest()
	if req == nil {
		t.Fatal("expected evaluator generate request")
	}
	if !strings.Contains(req.SystemInstruction, "You did not do this work") {
		t.Fatalf("evaluator request missing judge prompt:\n%s", req.SystemInstruction)
	}
	if strings.Contains(req.SystemInstruction, "Ask mode ACTIVE") {
		t.Fatal("ask-mode suffix leaked onto the wire")
	}
}

func TestEvaluateGoalTurnParseRetryThenDone(t *testing.T) {
	t.Parallel()

	gen := &fakeGenerator{batches: [][]provider.StreamResponse{
		{{TextDelta: "I think it is done", Done: true}},
		{{TextDelta: `{"done": true, "reason": "file exists"}`, Done: true}},
	}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.SetGoal(&goal.Goal{Objective: "add hello.txt", Status: goal.StatusActive, MaxTurns: 3})

	out := make(chan ui.StreamEvent, 16)
	if runner.evaluateGoalTurn(testContext(t), out, "", true) {
		t.Fatal("expected goal to complete after retry")
	}
	close(out)
	if runner.Goal().Status != goal.StatusComplete {
		t.Fatalf("status = %s, want complete", runner.Goal().Status)
	}
}

func TestEvaluateGoalTurnParseFailureContinues(t *testing.T) {
	t.Parallel()

	gen := &fakeGenerator{batches: [][]provider.StreamResponse{
		{{TextDelta: "nope", Done: true}},
		{{TextDelta: "still nope", Done: true}},
	}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.SetGoal(&goal.Goal{Objective: "add hello.txt", Status: goal.StatusActive, MaxTurns: 3})

	out := make(chan ui.StreamEvent, 16)
	if !runner.evaluateGoalTurn(testContext(t), out, "", true) {
		t.Fatal("parse failure must not kill the goal")
	}
	close(out)
	events := collectEvents(t, out)
	if !infoContains(events, "could not parse decision") {
		t.Fatalf("expected parse-failure warning, got %+v", events)
	}
	if runner.Goal().Status != goal.StatusActive {
		t.Fatalf("status = %s, want active", runner.Goal().Status)
	}
}

func TestEvaluateGoalTurnDeniesWriteFile(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	gen := &fakeGenerator{batches: [][]provider.StreamResponse{
		{
			{ToolCalls: []provider.ToolCall{{
				Name: tools.WriteFileToolName,
				Args: map[string]any{
					tools.ParamFilePath:         "pwned.txt",
					tools.WriteFileParamContent: "no",
				},
			}}},
			{Done: true},
		},
		{{TextDelta: `{"done": false, "reason": "write was denied"}`, Done: true}},
	}}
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
	runner.SetGoal(&goal.Goal{Objective: "inspect only", Status: goal.StatusActive, MaxTurns: 3})

	out := make(chan ui.StreamEvent, 16)
	_ = runner.evaluateGoalTurn(testContext(t), out, "", true)
	close(out)
	_ = collectEvents(t, out)

	if _, err := os.Stat(filepath.Join(root, "pwned.txt")); !os.IsNotExist(err) {
		t.Fatalf("evaluator wrote a file: %v", err)
	}
}

func TestGoalEvaluatorLabelSelfJudge(t *testing.T) {
	t.Parallel()

	runner, err := NewRunner(RunnerConfig{
		Generator: &fakeGenerator{},
		Model:     "worker-model",
		WorkDir:   t.TempDir(),
		Settings: &config.Settings{
			Providers: &config.ProvidersSettings{Active: "openrouter"},
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	label := runner.GoalEvaluatorLabel()
	if !strings.Contains(label, selfJudgeWarningText) {
		t.Fatalf("label = %q, want self-judge warning", label)
	}
	if !strings.Contains(label, "worker-model") {
		t.Fatalf("label = %q, want worker model", label)
	}
}

func infoContains(events []ui.StreamEvent, needle string) bool {
	for _, ev := range events {
		if ev.Type == ui.StreamInfo && strings.Contains(ev.Text, needle) {
			return true
		}
	}
	return false
}

func TestRunEvaluatorAgentRecoversRoundCapWrapUpDecision(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	oneRound := 1
	gen := &fakeGenerator{
		batches: [][]provider.StreamResponse{
			// Round 1: invokes read_file, exhausting MaxToolRoundsOverride=1.
			{
				{ToolCalls: []provider.ToolCall{{
					ID:   "c1",
					Name: tools.ReadFileToolName,
					Args: map[string]any{tools.ParamFilePath: "hello.txt"},
				}}},
				{Done: true},
			},
			// Wrap-up synthesis stream: emits strict JSON verdict.
			{{TextDelta: `{"evidence":["hello.txt contains hi"],"reason":"verified on wrap-up","done":true}`, Done: true}},
		},
	}

	runner, err := NewRunner(RunnerConfig{
		Generator: gen,
		Model:     "test-model",
		WorkDir:   root,
		Settings: &config.Settings{
			Sagittarius: &config.SagittariusSettings{
				Goal: &config.SagittariusGoalConfig{
					EvaluatorMaxToolRounds: &oneRound,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	g := &goal.Goal{Objective: "verify hello.txt", Status: goal.StatusActive, MaxTurns: 3}
	dec, warn, err := runner.runEvaluatorAgent(testContext(t), g, "worker wrote hello.txt", "", nil)
	if err != nil {
		t.Fatalf("runEvaluatorAgent returned error on round-cap wrap-up: %v", err)
	}
	if warn != "" {
		t.Fatalf("unexpected warn = %q", warn)
	}
	if !dec.Done || dec.Reason != "verified on wrap-up" {
		t.Fatalf("decision = %+v, want done=true reason='verified on wrap-up'", dec)
	}
}

func TestEvaluatorRunnerUsesTargetPinnedSettings(t *testing.T) {
	t.Parallel()

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "gemini-apikey",
			Custom: map[string]config.CustomProviderDefinition{
				"eval-custom": {
					DisplayName:  "Eval Custom",
					BaseURL:      "http://127.0.0.1:1/v1/chat/completions",
					DefaultModel: "eval-default",
					WireFormat:   config.WireFormatOpenAIChat,
				},
			},
		},
		Sagittarius: &config.SagittariusSettings{
			Goal: &config.SagittariusGoalConfig{
				EvaluatorProvider: "eval-custom",
				EvaluatorModel:    "eval-judge-model",
			},
		},
	}

	parent, err := NewRunner(RunnerConfig{
		Generator:   &fakeGenerator{},
		Model:       "gemini-4-neon",
		WorkDir:     t.TempDir(),
		Settings:    settings,
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	child, err := parent.newEvaluatorRunner(testContext(t))
	if err != nil {
		t.Fatalf("newEvaluatorRunner: %v", err)
	}
	t.Cleanup(func() { _ = child.Close() })

	if got := child.ActiveProviderID(); got != "eval-custom" {
		t.Fatalf("child.ActiveProviderID() = %q, want %q", got, "eval-custom")
	}
	if got := child.Model(); got != "eval-judge-model" {
		t.Fatalf("child.Model() = %q, want %q", got, "eval-judge-model")
	}
}

func TestEvaluatorEnterpriseWireWarning(t *testing.T) {
	t.Parallel()

	boolPtr := func(v bool) *bool { return &v }
	cases := []struct {
		name           string
		settings       *config.Settings
		wantEnterprise bool
	}{
		{
			name: "dedicated gemini-enterprise evaluator warns",
			settings: &config.Settings{
				Providers: &config.ProvidersSettings{Active: "gemini-apikey"},
				Sagittarius: &config.SagittariusSettings{
					Goal: &config.SagittariusGoalConfig{
						EvaluatorProvider: "gemini-enterprise",
						EvaluatorModel:    "gemini-4-carbon",
					},
				},
			},
			wantEnterprise: true,
		},
		{
			name: "orchestrator disabled falls back to active gemini-apikey without warning",
			settings: &config.Settings{
				Providers: &config.ProvidersSettings{Active: "gemini-apikey"},
				Sagittarius: &config.SagittariusSettings{
					Orchestrator: &config.SagittariusOrchestratorConfig{Enabled: boolPtr(false)},
					Goal: &config.SagittariusGoalConfig{
						EvaluatorProvider: "gemini-enterprise",
						EvaluatorModel:    "gemini-4-carbon",
					},
				},
			},
			wantEnterprise: false,
		},
		{
			name: "self-judging on active gemini-enterprise warns",
			settings: &config.Settings{
				Providers: &config.ProvidersSettings{Active: "gemini-enterprise"},
			},
			wantEnterprise: true,
		},
		{
			name: "dedicated gemini-apikey evaluator does not warn",
			settings: &config.Settings{
				Providers: &config.ProvidersSettings{Active: "gemini-apikey"},
				Sagittarius: &config.SagittariusSettings{
					Goal: &config.SagittariusGoalConfig{
						EvaluatorProvider: "gemini-apikey",
						EvaluatorModel:    "gemini-4-helium",
					},
				},
			},
			wantEnterprise: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, err := NewRunner(RunnerConfig{
				Generator: &fakeGenerator{},
				Model:     "gemini-4-neon",
				WorkDir:   t.TempDir(),
				Settings:  tc.settings,
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			if got := runner.evaluatorUsesEnterpriseWire(); got != tc.wantEnterprise {
				t.Fatalf("evaluatorUsesEnterpriseWire() = %v, want %v", got, tc.wantEnterprise)
			}
			label := runner.GoalEvaluatorLabel()
			hasNote := strings.Contains(label, enterpriseEvaluatorShortNote)
			if hasNote != tc.wantEnterprise {
				t.Fatalf("GoalEvaluatorLabel() = %q, contains enterprise note = %v, want %v", label, hasNote, tc.wantEnterprise)
			}
		})
	}
}

func TestEvaluateGoalTurnEnterpriseWarningEmittedOnce(t *testing.T) {
	t.Parallel()

	jsonReply := []provider.StreamResponse{{
		TextDelta: `{"done": false, "reason": "still open"}`,
		Done:      true,
	}}
	gen := &fakeGenerator{batches: [][]provider.StreamResponse{jsonReply, jsonReply}}
	runner, err := NewRunner(RunnerConfig{
		Generator: gen,
		Model:     "gemini-4-neon",
		WorkDir:   t.TempDir(),
		Settings: &config.Settings{
			Providers: &config.ProvidersSettings{Active: "gemini-enterprise"},
		},
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.SetGoal(&goal.Goal{
		Objective: "check warning",
		Status:    goal.StatusActive,
		MaxTurns:  5,
	})

	ctx := testContext(t)
	first := make(chan ui.StreamEvent, 16)
	_ = runner.evaluateGoalTurn(ctx, first, "", true)
	close(first)
	if !infoContains(collectEvents(t, first), enterpriseEvaluatorWarningText) {
		t.Fatal("first evaluation should warn about Gemini Enterprise non-native tool calling")
	}

	second := make(chan ui.StreamEvent, 16)
	_ = runner.evaluateGoalTurn(ctx, second, "", true)
	close(second)
	if infoContains(collectEvents(t, second), enterpriseEvaluatorWarningText) {
		t.Fatal("enterprise evaluator warning must fire only once per runner")
	}
}

func TestEvaluateGoalTurnInvokesGoalTurnBoundaryHook(t *testing.T) {
	t.Parallel()

	gen := &fakeGenerator{batches: [][]provider.StreamResponse{
		{{TextDelta: `{"done": false, "reason": "keep going"}`, Done: true}},
	}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.SetGoal(&goal.Goal{
		Objective: "finish task",
		Status:    goal.StatusActive,
		MaxTurns:  5,
	})

	calls := 0
	runner.SetGoalTurnBoundaryHook(func(_ context.Context) {
		calls++
	})

	out := make(chan ui.StreamEvent, 16)
	if !runner.evaluateGoalTurn(testContext(t), out, "", true) {
		t.Fatal("expected goal continuation")
	}
	close(out)
	_ = collectEvents(t, out)

	if calls != 2 {
		t.Fatalf("goalTurnBoundaryHook calls = %d, want 2 (pre-eval and pre-next-turn)", calls)
	}
}
