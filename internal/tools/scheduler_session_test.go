package tools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// TestSessionGrantSkipsLaterConfirmations verifies that answering a write_file
// confirmation with ConfirmSession suppresses confirmation for subsequent
// write_file calls in the same scheduler.
func TestSessionGrantSkipsLaterConfirmations(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)
	scheduler := NewScheduler(registry, Policy{Mode: ApprovalDefault}, true, nil, ws)

	var confirms int
	emit := func(ev ui.StreamEvent) {
		if ev.Type == ui.StreamToolConfirm {
			confirms++
			ev.ConfirmReply <- ui.ConfirmSession
		}
	}

	calls := []provider.ToolCall{
		{Name: WriteFileToolName, Args: map[string]any{ParamFilePath: "a.txt", WriteFileParamContent: "one"}},
		{Name: WriteFileToolName, Args: map[string]any{ParamFilePath: "b.txt", WriteFileParamContent: "two"}},
	}
	if _, err := scheduler.Execute(context.Background(), calls, emit); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if confirms != 1 {
		t.Fatalf("confirms = %d, want 1 (session grant should skip the second)", confirms)
	}
	for _, f := range []string{"a.txt", "b.txt"} {
		if !fileExists(filepath.Join(root, f)) {
			t.Fatalf("%s should have been written", f)
		}
	}
}

// TestConfirmOnceDoesNotGrantSession verifies ConfirmOnce approves only the
// single call and the next call still prompts.
func TestConfirmOnceDoesNotGrantSession(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)
	scheduler := NewScheduler(registry, Policy{Mode: ApprovalDefault}, true, nil, ws)

	var confirms int
	emit := func(ev ui.StreamEvent) {
		if ev.Type == ui.StreamToolConfirm {
			confirms++
			ev.ConfirmReply <- ui.ConfirmOnce
		}
	}

	calls := []provider.ToolCall{
		{Name: WriteFileToolName, Args: map[string]any{ParamFilePath: "a.txt", WriteFileParamContent: "one"}},
		{Name: WriteFileToolName, Args: map[string]any{ParamFilePath: "b.txt", WriteFileParamContent: "two"}},
	}
	if _, err := scheduler.Execute(context.Background(), calls, emit); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if confirms != 2 {
		t.Fatalf("confirms = %d, want 2 (once does not grant a session)", confirms)
	}
}

// TestConfirmDiffPreviewAndResult verifies the confirm event carries a unified
// diff preview and the tool result emits the diff instead of "ok".
func TestConfirmDiffPreviewAndResult(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)
	scheduler := NewScheduler(registry, Policy{Mode: ApprovalDefault}, true, nil, ws)

	var preview, result string
	emit := func(ev ui.StreamEvent) {
		switch ev.Type {
		case ui.StreamToolConfirm:
			preview = ev.Diff
			ev.ConfirmReply <- ui.ConfirmOnce
		case ui.StreamToolResult:
			result = ev.Text
		}
	}

	calls := []provider.ToolCall{
		{Name: WriteFileToolName, Args: map[string]any{ParamFilePath: "new.txt", WriteFileParamContent: "hello\nworld\n"}},
	}
	if _, err := scheduler.Execute(context.Background(), calls, emit); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if !strings.Contains(preview, "+hello") || !strings.Contains(preview, "+world") {
		t.Fatalf("confirm preview missing added lines: %q", preview)
	}
	if !strings.Contains(result, "+hello") {
		t.Fatalf("result should be the diff, got %q", result)
	}
}

func TestFormatToolSummary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"write path", WriteFileToolName, map[string]any{ParamFilePath: "pkg/x.go"}, "pkg/x.go"},
		{"shell command", ShellToolName, map[string]any{ShellParamCommand: "go build ./..."}, "go build ./..."},
		{"shell multiline truncated to first line", ShellToolName, map[string]any{ShellParamCommand: "echo a\necho b"}, "echo a"},
		{"research subagent shows its description", TaskToolName, map[string]any{TaskParamDescription: "Research the schema"}, "Research the schema"},
		{"coding subagent shows its description", CodeTaskToolName, map[string]any{TaskParamDescription: "Add retry"}, "Add retry"},
		{"team send with member and prompt", TeamSendToolName, map[string]any{"member_id": "lead-coder", "prompt": "Execute Wave 1\nwith details"}, "lead-coder — Execute Wave 1"},
		{"team send answer", TeamSendToolName, map[string]any{"member_id": "lead-coder", "interaction_id": "q-1", "answer": "Use Option A"}, "answer lead-coder — Use Option A"},
		{"team configure mode and plan approval", TeamConfigureMemberToolName, map[string]any{"member_id": "lead-coder", "mode": "agent", "approve_plan_path": "docs/plans/w1.md"}, "lead-coder → agent (plan approved)"},
		{"team configure model and orchestrator", TeamConfigureMemberToolName, map[string]any{"member_id": "qa", "provider": "anthropic", "model": "claude-opus-4-6", "orchestrator": true}, "qa (anthropic/claude-opus-4-6, orchestrator on)"},
		{"team create member", TeamCreateMemberToolName, map[string]any{"name": "3d-designer", "mode": "plan"}, "3d-designer (plan)"},
		{"team adopt member", TeamCreateMemberToolName, map[string]any{"name": "lead-coder", "adopt_session_id": "sess-1", "mode": "agent"}, "adopt lead-coder (agent)"},
		{"team wait named members", TeamWaitToolName, map[string]any{"member_ids": []any{"lead-coder", "qa"}, "wait_for": "all"}, "lead-coder, qa (all)"},
		{"team wait default", TeamWaitToolName, map[string]any{}, "all active members"},
		{"team release stop only", TeamReleaseMemberToolName, map[string]any{"member_id": "lead-coder", "stop_only": true}, "stop lead-coder"},
		{"team release", TeamReleaseMemberToolName, map[string]any{"member_id": "lead-coder"}, "lead-coder"},
		{"team status", TeamStatusToolName, map[string]any{}, ""},
		{"unknown tool", "grep_search", map[string]any{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := FormatToolSummary(tc.tool, tc.args); got != tc.want {
				t.Fatalf("FormatToolSummary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatToolResult(t *testing.T) {
	t.Parallel()

	t.Run("write_file uses the diff verbatim", func(t *testing.T) {
		t.Parallel()
		text, code, isErr := formatToolResult(WriteFileToolName, map[string]any{"status": "ok"}, "+added")
		if text != "+added" || code != nil || isErr {
			t.Fatalf("got (%q, %v, %v)", text, code, isErr)
		}
	})

	t.Run("shell success carries output and zero exit", func(t *testing.T) {
		t.Parallel()
		text, code, isErr := formatToolResult(ShellToolName, map[string]any{"output": "done", "exit_code": 0}, "")
		if text != "done" || code == nil || *code != 0 || isErr {
			t.Fatalf("got (%q, %v, %v)", text, code, isErr)
		}
	})

	t.Run("shell non-zero exit is an error", func(t *testing.T) {
		t.Parallel()
		text, code, isErr := formatToolResult(ShellToolName, map[string]any{"output": "boom", "exit_code": 2}, "")
		if text != "boom" || code == nil || *code != 2 || !isErr {
			t.Fatalf("got (%q, %v, %v)", text, code, isErr)
		}
	})

	t.Run("error key wins", func(t *testing.T) {
		t.Parallel()
		text, _, isErr := formatToolResult(GrepToolName, map[string]any{"error": "no rg"}, "")
		if text != "no rg" || !isErr {
			t.Fatalf("got (%q, isErr=%v)", text, isErr)
		}
	})

	t.Run("read_file summarizes path and line count", func(t *testing.T) {
		t.Parallel()
		text, _, _ := formatToolResult(ReadFileToolName, map[string]any{"file_path": "a.txt", "content": "x\ny\nz"}, "")
		if text != "Read a.txt (3 lines)" {
			t.Fatalf("got %q", text)
		}
	})

	t.Run("mcp result stringified", func(t *testing.T) {
		t.Parallel()
		text, _, isErr := formatToolResult("mcp_srv_do", map[string]any{"result": "hi there"}, "")
		if text != "hi there" || isErr {
			t.Fatalf("got (%q, isErr=%v)", text, isErr)
		}
	})

	t.Run("team configure summarizes member and plan approval", func(t *testing.T) {
		t.Parallel()
		text, _, isErr := formatToolResult(TeamConfigureMemberToolName, map[string]any{
			"name":               "lead-coder",
			"mode":               "agent",
			"plan_approved":      true,
			"approved_plan_path": "docs/plans/wave-1.md",
		}, "")
		want := "lead-coder · agent · plan approved (docs/plans/wave-1.md)"
		if text != want || isErr {
			t.Fatalf("got (%q, isErr=%v), want %q", text, isErr, want)
		}
	})

	t.Run("team send summarizes status, changed files, and reply", func(t *testing.T) {
		t.Parallel()
		text, _, isErr := formatToolResult(TeamSendToolName, map[string]any{
			"status":   "completed",
			"response": "Implemented Wave 1 combat stances.",
			"daemon_verified": map[string]any{
				"member_name":   "lead-coder",
				"changed_files": []any{"a.luau", "b.luau"},
			},
		}, "")
		want := "lead-coder: completed (2 files changed)\nImplemented Wave 1 combat stances."
		if text != want || isErr {
			t.Fatalf("got (%q, isErr=%v), want %q", text, isErr, want)
		}
	})

	t.Run("team status summarizes budget and members", func(t *testing.T) {
		t.Parallel()
		text, _, isErr := formatToolResult(TeamStatusToolName, map[string]any{
			"member_turns_used": 17,
			"max_member_turns":  60,
			"members": []any{
				map[string]any{"name": "lead-coder", "mode": "plan", "state": "working"},
				map[string]any{"name": "qa", "mode": "agent", "state": "idle"},
			},
		}, "")
		want := "2 members · 17/60 turns\n- lead-coder (plan, working)\n- qa (agent, idle)"
		if text != want || isErr {
			t.Fatalf("got (%q, isErr=%v), want %q", text, isErr, want)
		}
	})

	t.Run("team wait summarizes items", func(t *testing.T) {
		t.Parallel()
		text, _, isErr := formatToolResult(TeamWaitToolName, map[string]any{
			"timed_out": false,
			"items": []any{
				map[string]any{
					"member_name": "lead-coder",
					"status":      "completed",
					"daemon_verified": map[string]any{
						"changed_files": []any{"a.luau"},
					},
				},
			},
		}, "")
		want := "lead-coder: completed (1 file changed)"
		if text != want || isErr {
			t.Fatalf("got (%q, isErr=%v), want %q", text, isErr, want)
		}
	})

	t.Run("team release summarizes stop vs release", func(t *testing.T) {
		t.Parallel()
		text, _, isErr := formatToolResult(TeamReleaseMemberToolName, map[string]any{
			"ok":        true,
			"member_id": "lead-coder",
			"stop_only": true,
		}, "")
		if text != "Stopped lead-coder" || isErr {
			t.Fatalf("got (%q, isErr=%v)", text, isErr)
		}
		text2, _, isErr2 := formatToolResult(TeamReleaseMemberToolName, map[string]any{
			"ok":        true,
			"member_id": "lead-coder",
			"stop_only": false,
		}, "")
		if text2 != "Released lead-coder" || isErr2 {
			t.Fatalf("got (%q, isErr=%v)", text2, isErr2)
		}
	})
}

func TestCapLinesKeepsTail(t *testing.T) {
	t.Parallel()
	in := "1\n2\n3\n4\n5"
	got := capLines(in, 2)
	if !strings.Contains(got, "… 3 more lines") || !strings.HasSuffix(got, "4\n5") {
		t.Fatalf("capLines = %q", got)
	}
}
