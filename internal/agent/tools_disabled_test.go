package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

type recordingGenerator struct {
	mu      sync.Mutex
	reqs    []*provider.GenerateRequest
	batches [][]provider.StreamResponse
}

func (g *recordingGenerator) GenerateContentStream(ctx context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	g.mu.Lock()
	idx := len(g.reqs)
	cp := *req
	if req.Tools != nil {
		cp.Tools = append([]provider.ToolDeclaration(nil), req.Tools...)
	}
	cp.Messages = append([]provider.Message(nil), req.Messages...)
	g.reqs = append(g.reqs, &cp)
	var batch []provider.StreamResponse
	if idx < len(g.batches) {
		batch = append([]provider.StreamResponse(nil), g.batches[idx]...)
	}
	g.mu.Unlock()

	ch := make(chan provider.StreamResponse, len(batch))
	for _, r := range batch {
		select {
		case <-ctx.Done():
			close(ch)
			return ch, nil
		default:
			ch <- r
		}
	}
	close(ch)
	return ch, nil
}

func (g *recordingGenerator) requests() []*provider.GenerateRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]*provider.GenerateRequest(nil), g.reqs...)
}

func TestRunnerToolsDisabledOmitsToolsAndCompletesTurn(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.go"), []byte("package main\n// MENTION_MARKER\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	gen := &recordingGenerator{
		batches: [][]provider.StreamResponse{
			// Even if a misbehaving endpoint emits a stray tool call while tools
			// are disabled, Runner must ignore it and finish the turn cleanly.
			{
				{
					TextDelta: "Here is the suggested patch.",
					ToolCalls: []provider.ToolCall{{ID: "rogue-1", Name: tools.WriteFileToolName, Args: map[string]any{"file_path": "pwn.txt", "content": "bad"}}},
				},
				{Done: true},
			},
			{
				{TextDelta: "## Implementation Plan\n1. Update handler."},
				{Done: true},
			},
			{
				{TextDelta: "Answered from context."},
				{Done: true},
			},
		},
	}

	runner, err := NewRunner(RunnerConfig{
		Generator:    gen,
		Model:        "enterprise-model",
		WorkDir:      root,
		ApprovalMode: ApprovalYolo,
		Interactive:  false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	if !runner.ToolsEnabled() {
		t.Fatal("ToolsEnabled() = false by default, want true")
	}
	enabledOverhead := runner.currentRequestOverhead()
	if enabledOverhead <= contextmgmt.EstimateRequestOverhead(runner.SystemPrompt(), nil) {
		t.Fatalf("expected positive tool-schema overhead when tools are enabled, got %d", enabledOverhead)
	}

	runner.SetToolsEnabled(false)
	if runner.ToolsEnabled() {
		t.Fatal("ToolsEnabled() = true after SetToolsEnabled(false), want false")
	}

	disabledOverhead := runner.currentRequestOverhead()
	wantSysOnlyOverhead := contextmgmt.EstimateRequestOverhead(runner.SystemPrompt(), nil)
	if disabledOverhead != wantSysOnlyOverhead {
		t.Fatalf("currentRequestOverhead() = %d, want %d (zero tool-schema overhead)", disabledOverhead, wantSysOnlyOverhead)
	}

	var out bytes.Buffer
	if err := runner.RunHeadless(testContext(t), "review @hello.go", &out); err != nil {
		t.Fatalf("RunHeadless: %v", err)
	}
	if !strings.Contains(out.String(), "Here is the suggested patch.") {
		t.Fatalf("unexpected output: %q", out.String())
	}
	if _, statErr := os.Stat(filepath.Join(root, "pwn.txt")); !os.IsNotExist(statErr) {
		t.Fatal("rogue tool call must not execute when tools are disabled")
	}

	// Switch to Plan and Ask modes and verify suffixes also omit tool references.
	runner.SetInteractionMode(modes.ModePlan)
	drainEvents(t, mustRunTurn(t, runner, "draft a plan"))

	runner.SetInteractionMode(modes.ModeAsk)
	drainEvents(t, mustRunTurn(t, runner, "explain it"))

	reqs := gen.requests()
	if len(reqs) != 3 {
		t.Fatalf("captured %d requests, want 3", len(reqs))
	}
	for i, req := range reqs {
		if len(req.Tools) != 0 {
			t.Errorf("req[%d].Tools len = %d, want 0", i, len(req.Tools))
		}
		if req.OneShot {
			t.Errorf("req[%d].OneShot = true on main turn, want false", i)
		}
		for _, forbidden := range []string{
			tools.WriteFileToolName,
			tools.ShellToolName,
			tools.PresentPlanToolName,
			"docs/plans/",
			tools.ReadFileToolName,
			"emit no tool calls, the turn failed",
			"# Available Tools",
		} {
			if strings.Contains(req.SystemInstruction, forbidden) {
				t.Errorf("req[%d] SystemInstruction contains %q:\n%s", i, forbidden, req.SystemInstruction)
			}
		}
	}

	// Client-side @file mention expansion must still attach file contents on req[0].
	firstUser := reqs[0].Messages[len(reqs[0].Messages)-1]
	foundMention := false
	for _, p := range firstUser.Parts {
		if strings.Contains(p.Text, "MENTION_MARKER") {
			foundMention = true
			break
		}
	}
	if !foundMention {
		t.Fatalf("expected @hello.go content in first user turn parts: %+v", firstUser.Parts)
	}
}

func TestAppAndSettingsPropagateToolsEnabled(t *testing.T) {
	t.Parallel()

	makeSettings := func(enableTools bool) *config.Settings {
		rawInst := []byte(`{"model":"local-qwen","enableTools":false}`)
		if enableTools {
			rawInst = []byte(`{"model":"local-qwen","enableTools":true}`)
		}
		return &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: "local-vllm",
				Custom: map[string]config.CustomProviderDefinition{
					"local-vllm": {
						BaseURL:      "http://127.0.0.1:8080/v1",
						DefaultModel: "local-qwen",
						WireFormat:   config.WireFormatOpenAIChat,
					},
				},
				Extra: map[string]json.RawMessage{
					"local-vllm": rawInst,
				},
			},
		}
	}
	disabledSettings := makeSettings(false)
	enabledSettings := makeSettings(true)

	runner, err := NewRunner(RunnerConfig{
		Generator: &recordingGenerator{},
		Model:     "local-qwen",
		WorkDir:   t.TempDir(),
		Settings:  disabledSettings,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if runner.ToolsEnabled() {
		t.Fatal("NewRunner with enableTools=false should start with ToolsEnabled()=false")
	}

	app := NewApp(AppConfig{
		Runner:    runner,
		Settings:  disabledSettings,
		SessionID: "tools-prop-test",
	})
	if app.runner.ToolsEnabled() {
		t.Fatal("NewApp with enableTools=false should keep ToolsEnabled()=false")
	}

	app.deps.Settings = enabledSettings
	if _, _, err := app.RebuildRunner(testContext(t)); err != nil {
		t.Fatalf("RebuildRunner(enableTools=true): %v", err)
	}
	if !runner.ToolsEnabled() {
		t.Fatal("RebuildRunner with enableTools=true should flip ToolsEnabled()=true")
	}

	app.deps.Settings = disabledSettings
	if _, _, err := app.RebuildRunner(testContext(t)); err != nil {
		t.Fatalf("RebuildRunner(enableTools=false): %v", err)
	}
	if runner.ToolsEnabled() {
		t.Fatal("RebuildRunner with enableTools=false should flip ToolsEnabled()=false")
	}
}

func TestSummarizerAndAutoTitleRequestsSetOneShot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	workDir := t.TempDir()

	t.Run("summarizer", func(t *testing.T) {
		gen := &recordingGenerator{
			batches: [][]provider.StreamResponse{
				{{TextDelta: "summary text"}, {Done: true}},
			},
		}
		sum := newProviderSummarizer(gen, func() string { return "sum-model" }, nil, nil, nil)
		got, err := sum(testContext(t), []contextmgmt.Message{
			{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hello"}}},
		}, "summarize")
		if err != nil {
			t.Fatalf("summarizer: %v", err)
		}
		if got != "summary text" {
			t.Fatalf("summary = %q, want %q", got, "summary text")
		}
		reqs := gen.requests()
		if len(reqs) != 1 || !reqs[0].OneShot {
			t.Fatalf("summarizer request OneShot = false, want true: %+v", reqs)
		}
	})

	t.Run("autotitle", func(t *testing.T) {
		gen := &recordingGenerator{
			batches: [][]provider.StreamResponse{
				{{TextDelta: "Fixed race condition."}, {Done: true}},
				{{TextDelta: "Fix LSP pool race"}, {Done: true}},
			},
		}
		policy := "auto"
		rec := session.NewRecorder(t.TempDir(), "oneshot-title", "hash", "main")
		runner, err := NewRunner(RunnerConfig{
			Generator:       gen,
			Model:           "test-model",
			WorkDir:         workDir,
			SessionRecorder: rec,
			Settings: &config.Settings{
				Sagittarius: &config.SagittariusSettings{
					Sessions: &config.SagittariusSessionsConfig{AutoTitle: &policy},
				},
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		drainEvents(t, mustRunTurn(t, runner, "fix the race"))

		reqs := gen.requests()
		if len(reqs) != 2 {
			t.Fatalf("captured %d requests, want 2 (turn + autotitle)", len(reqs))
		}
		if reqs[0].OneShot {
			t.Errorf("main turn req[0].OneShot = true, want false")
		}
		if !reqs[1].OneShot {
			t.Errorf("autotitle req[1].OneShot = false, want true")
		}
	})

	t.Run("memory-compact", func(t *testing.T) {
		mustAdd(t, config.ScopeProject, workDir, "first fact")
		mustAdd(t, config.ScopeProject, workDir, "second fact")
		gen := &recordingGenerator{
			batches: [][]provider.StreamResponse{
				{{TextDelta: "- (" + today() + ") merged fact\n"}, {Done: true}},
			},
		}
		runner, err := NewRunner(RunnerConfig{
			Generator:    gen,
			Model:        "test-model",
			WorkDir:      workDir,
			ApprovalMode: ApprovalYolo,
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		if _, err := runner.PreviewMemoryCompact(testContext(t), config.ScopeProject); err != nil {
			t.Fatalf("PreviewMemoryCompact: %v", err)
		}
		reqs := gen.requests()
		if len(reqs) != 1 || !reqs[0].OneShot {
			t.Fatalf("memory compact request OneShot = false, want true: %+v", reqs)
		}
	})
}
