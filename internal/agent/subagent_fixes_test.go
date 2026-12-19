package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
)

// TestReviewerStartFailureIsNonFatal: the coding child writes, then the
// batch reviewer cannot be built (its pinned provider's generator fails). The
// hand-off must still succeed, keep files_changed, and carry a batch_review
// with verdict "error" — not abort the turn, and not trigger the turn guard
// (an error is not a FAIL the parent can fix).
func TestReviewerStartFailureIsNonFatal(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	root := t.TempDir()
	seedFile(t, root, "alpha/a.txt", "before")

	snapMgr, err := snapshot.NewManager(root, "review-fail", snapshot.Options{})
	if err != nil {
		t.Fatalf("snapshot.NewManager: %v", err)
	}
	gen := newRoutedGenerator(map[string][][]provider.StreamResponse{
		"PARENT": {
			{
				{ToolCalls: []provider.ToolCall{codeTaskCall("c1", "alpha work", "TASK-ALPHA", "alpha/**")}},
				{Done: true},
			},
			{{TextDelta: "done", Done: true}},
		},
		"TASK-ALPHA": {
			{
				{ToolCalls: []provider.ToolCall{writeCall("a1", "alpha/a.txt", "after")}},
				{Done: true},
			},
			{{TextDelta: "alpha finished", Done: true}},
		},
	})
	on := true
	settings := &config.Settings{
		Sagittarius: &config.SagittariusSettings{
			Subagents: &config.SagittariusSubagents{
				Coding:   &config.SagittariusSubagentClass{Enabled: &on},
				Reviewer: &config.SagittariusSubagentClass{Enabled: &on, Provider: "openrouter", Model: "broken"},
			},
		},
	}
	parent, err := NewRunner(RunnerConfig{
		Generator:    gen,
		Model:        "test-model",
		WorkDir:      root,
		ApprovalMode: ApprovalYolo,
		Settings:     settings,
		Snapshotter:  snapMgr,
		SubagentGenerator: func(_ context.Context, s *config.Settings) (provider.ContentGenerator, error) {
			if s.ActiveProvider() == "openrouter" {
				return nil, errors.New("no credential for pinned provider")
			}
			return gen, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	t.Cleanup(func() { _ = parent.Close() })

	drainToSlice(t, mustRunTurn(t, parent, "PARENT"))

	resp := codeTaskResponses(t, parent)[0]
	files, _ := resp["files_changed"].([]string)
	if len(files) != 1 {
		t.Errorf("files_changed = %v, want the child's write", resp["files_changed"])
	}
	review, ok := resp["batch_review"].(map[string]any)
	if !ok {
		t.Fatalf("hand-off has no batch_review block: %v", resp)
	}
	if review["verdict"] != reviewVerdictError {
		t.Errorf("verdict = %v, want error", review["verdict"])
	}
	if f, _ := review["findings"].(string); !strings.Contains(f, "could not start") {
		t.Errorf("findings = %q, want the start failure", f)
	}
	if review["status"] == "needs_changes" {
		t.Error("a reviewer error is not needs_changes — the parent cannot fix our failure")
	}
	if n := userMessagesContaining(parent, "The batch review still has unresolved findings"); n != 0 {
		t.Errorf("a reviewer error must not trigger the turn guard, got %d reminders", n)
	}
}

// TestAppendRereadNoticeKeepsSummary: the stale-read notice must extend the
// hand-off summary, not replace it — on a failed run the summary is the only
// line explaining what went wrong.
func TestAppendRereadNoticeKeepsSummary(t *testing.T) {
	t.Parallel()

	result := map[string]any{"summary": "subagent failed: boom", "result": "subagent failed: boom"}
	appendRereadNotice(result, "[NOTE: re-read a.go]")
	for _, key := range []string{"summary", "result"} {
		v, _ := result[key].(string)
		if !strings.Contains(v, "subagent failed: boom") || !strings.Contains(v, "[NOTE: re-read a.go]") {
			t.Errorf("%s = %q, want failure message plus notice", key, v)
		}
	}
	if result["stale_warnings"] != "[NOTE: re-read a.go]" {
		t.Errorf("stale_warnings = %v", result["stale_warnings"])
	}

	empty := map[string]any{"summary": ""}
	appendRereadNotice(empty, "[NOTE]")
	if empty["summary"] != "[NOTE]" {
		t.Errorf("empty summary = %q, want just the notice (no leading blank lines)", empty["summary"])
	}

	untouched := map[string]any{"summary": "fine"}
	appendRereadNotice(untouched, "")
	if untouched["summary"] != "fine" || untouched["stale_warnings"] != nil {
		t.Errorf("empty notice must be a no-op, got %v", untouched)
	}
}

// TestFailedLaunchReleasesAttempt: with a budget of 1, a child that cannot be
// built must not consume the attempt. The second call should hit the same
// construction error, not "reached max attempts". Covers both tools.
func TestFailedLaunchReleasesAttempt(t *testing.T) {
	t.Parallel()

	one := 1
	settings := openAISettingsWithModelPins(nil)
	settings.Sagittarius.Subagents = &config.SagittariusSubagents{MaxAttempts: &one}
	h := newSubagentHarness(t, settings)
	h.parent.newSubagentGenerator = func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
		return nil, errors.New("no credential for pinned provider")
	}

	code := newCodeTaskTool(h.parent)
	research := newTaskTool(h.parent, false)
	for i := 0; i < 2; i++ {
		_, err := code.Execute(context.Background(), codeTaskArgs("fix it", "PROMPT", "a/**"))
		if err == nil || strings.Contains(err.Error(), "max attempts") {
			t.Fatalf("code_task call %d: err = %v, want the construction error, not the budget refusal", i+1, err)
		}
		_, err = research.Execute(context.Background(), map[string]any{
			"description": "look it up",
			"prompt":      "PROMPT",
		})
		if err == nil || strings.Contains(err.Error(), "max attempts") {
			t.Fatalf("task call %d: err = %v, want the construction error, not the budget refusal", i+1, err)
		}
	}
}

func TestTaskToolDescriptionRunScriptHintGated(t *testing.T) {
	t.Parallel()
	withoutScript := newTaskTool(nil, false).Declaration().Description
	if strings.Contains(withoutScript, "run_script") {
		t.Fatalf("task description without run_script should not mention run_script: %q", withoutScript)
	}
	withScript := newTaskTool(nil, true).Declaration().Description
	if !strings.Contains(withScript, "run_script") {
		t.Fatalf("task description with run_script should mention run_script: %q", withScript)
	}
}

func TestReleaseSubagentAttempt(t *testing.T) {
	t.Parallel()

	r := attemptsRunner(t, nil)
	if _, _, err := r.claimSubagentAttempt(config.SubagentCoding, "x", nil); err != nil {
		t.Fatalf("claim 1: %v", err)
	}
	if _, _, err := r.claimSubagentAttempt(config.SubagentCoding, "x", nil); err != nil {
		t.Fatalf("claim 2: %v", err)
	}
	r.releaseSubagentAttempt(config.SubagentCoding, "x", nil)
	if n, _, err := r.claimSubagentAttempt(config.SubagentCoding, "x", nil); err != nil || n != 2 {
		t.Fatalf("after release: attempt=%d err=%v, want attempt 2", n, err)
	}
	// Releasing an unknown key is a no-op.
	r.releaseSubagentAttempt(config.SubagentCoding, "never-claimed", nil)
}
