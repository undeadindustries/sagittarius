package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestReadFileTool(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	path := filepath.Join(root, "hello.txt")
	if err := os.WriteFile(path, []byte("line1\nline2\nline3"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	tool := newReadFileTool(ws, "")

	tests := []struct {
		name    string
		args    map[string]any
		want    string
		wantErr bool
	}{
		{
			name: "full file",
			args: map[string]any{ParamFilePath: "hello.txt"},
			want: "line1\nline2\nline3",
		},
		{
			name: "line range",
			args: map[string]any{
				ParamFilePath:          "hello.txt",
				ReadFileParamStartLine: 2,
				ReadFileParamEndLine:   2,
			},
			want: "line2",
		},
		{
			name:    "traversal blocked",
			args:    map[string]any{ParamFilePath: "../outside.txt"},
			wantErr: true,
		},
	}

	ctx := context.Background()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tool.Execute(ctx, tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got["content"] != tt.want {
				t.Fatalf("content = %q, want %q", got["content"], tt.want)
			}
		})
	}
}

func TestSliceLinesMatchesSplitJoin(t *testing.T) {
	t.Parallel()

	refSlice := func(data []byte, start int, hasStart bool, end int, hasEnd bool) (string, string) {
		lines := strings.Split(string(data), "\n")
		if hasStart && start < 1 {
			return "", "start_line must be >= 1"
		}
		if hasEnd && end < 1 {
			return "", "end_line must be >= 1"
		}
		from := 1
		if hasStart {
			from = start
		}
		to := len(lines)
		if hasEnd {
			to = end
		}
		if from > len(lines) {
			return "", ""
		}
		if to > len(lines) {
			to = len(lines)
		}
		if from > to {
			return "", "start_line cannot be greater than end_line"
		}
		return strings.Join(lines[from-1:to], "\n"), ""
	}

	inputs := []string{
		"",
		"\n",
		"\n\n",
		"single",
		"a\nb\n",
		"line1\nline2\nline3",
		"line1\r\nline2\r\nline3\r\n",
	}
	type rng struct {
		start    int
		hasStart bool
		end      int
		hasEnd   bool
	}
	ranges := []rng{
		{0, true, 1, true},
		{1, true, 0, true},
		{1, true, 1, true},
		{1, true, 2, true},
		{1, true, 3, true},
		{1, true, 10, true},
		{2, true, 2, true},
		{2, true, 3, true},
		{2, true, 1, true},
		{3, true, 3, true},
		{3, true, 2, true},
		{4, true, 4, true},
		{10, true, 5, true},
		{2, true, 0, false},
		{10, true, 0, false},
		{0, false, 1, true},
		{0, false, 2, true},
		{0, false, 10, true},
	}

	for _, in := range inputs {
		data := []byte(in)
		for _, r := range ranges {
			want, wantErr := refSlice(data, r.start, r.hasStart, r.end, r.hasEnd)
			gotBytes, err := sliceLines(data, r.start, r.hasStart, r.end, r.hasEnd)
			if wantErr != "" {
				if err == nil || err.Error() != wantErr {
					t.Errorf("sliceLines(%q, %+v) err = %v, want %q", in, r, err, wantErr)
				}
				continue
			}
			if err != nil {
				t.Errorf("sliceLines(%q, %+v) unexpected err = %v", in, r, err)
				continue
			}
			if string(gotBytes) != want {
				t.Errorf("sliceLines(%q, %+v) = %q, want %q", in, r, string(gotBytes), want)
			}
		}
	}
}

func TestReadFileToolSpillPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	spillDir := t.TempDir()
	spillPath := filepath.Join(spillDir, spillFilePrefix+"page"+spillFileSuffix)
	content := "line1\nline2\nline3\nline4"
	if err := os.WriteFile(spillPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := newReadFileTool(ws, spillDir)
	ctx := context.Background()

	got, err := tool.Execute(ctx, map[string]any{ParamFilePath: spillPath})
	if err != nil {
		t.Fatalf("read spill: %v", err)
	}
	if got["content"] != content {
		t.Fatalf("content = %q, want %q", got["content"], content)
	}

	paged, err := tool.Execute(ctx, map[string]any{
		ParamFilePath:          spillPath,
		ReadFileParamStartLine: 2,
		ReadFileParamEndLine:   3,
	})
	if err != nil {
		t.Fatalf("page spill: %v", err)
	}
	if paged["content"] != "line2\nline3" {
		t.Fatalf("paged content = %q", paged["content"])
	}

	outside := filepath.Join(t.TempDir(), "secrets.txt")
	if err := os.WriteFile(outside, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(ctx, map[string]any{ParamFilePath: outside}); err == nil {
		t.Fatal("expected out-of-root absolute path to be rejected")
	}
}

func TestWriteFileConfirmation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)

	tests := []struct {
		name        string
		mode        ApprovalMode
		wantFile    bool
		wantConfirm bool
	}{
		{name: "default denies headless write", mode: ApprovalDefault, wantFile: false, wantConfirm: true},
		{name: "auto_edit allows headless write", mode: ApprovalAutoEdit, wantFile: true, wantConfirm: false},
		{name: "yolo allows headless write", mode: ApprovalYolo, wantFile: true, wantConfirm: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			policy := Policy{Mode: tt.mode}
			tool, ok := registry.Lookup(WriteFileToolName)
			if !ok {
				t.Fatal("write_file not registered")
			}
			if policy.NeedsConfirmation(tool) != tt.wantConfirm {
				t.Fatalf("NeedsConfirmation = %v, want %v", policy.NeedsConfirmation(tool), tt.wantConfirm)
			}

			scheduler := NewScheduler(registry, policy, false, nil, ws)
			var confirms int
			emit := func(ev ui.StreamEvent) {
				if ev.Type == ui.StreamToolConfirm {
					confirms++
				}
			}
			// Each parallel subtest writes its own file so they cannot collide
			// on a shared target under the shared workspace root.
			fileName := string(tt.mode) + "-out.txt"
			_, err := scheduler.Execute(context.Background(), []provider.ToolCall{{
				Name: WriteFileToolName,
				Args: map[string]any{
					ParamFilePath:         fileName,
					WriteFileParamContent: "data",
				},
			}}, emit)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if confirms != 0 {
				t.Fatalf("headless confirms = %d, want 0", confirms)
			}

			target := filepath.Join(root, fileName)
			if fileExists(target) != tt.wantFile {
				t.Fatalf("file exists = %v, want %v", fileExists(target), tt.wantFile)
			}
		})
	}
}

func TestShellBlockedWhenDenied(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)
	policy := Policy{Mode: ApprovalDefault}
	scheduler := NewScheduler(registry, policy, false, nil, ws)

	emit := func(ui.StreamEvent) {}
	responses, err := scheduler.Execute(context.Background(), []provider.ToolCall{{
		Name: ShellToolName,
		Args: map[string]any{ShellParamCommand: "echo hello"},
	}}, emit)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(responses) != 1 {
		t.Fatalf("responses = %d, want 1", len(responses))
	}
	want := "tool requires confirmation but this session is non-interactive (subagent or headless); no one can approve it"
	if responses[0].Response["error"] != want {
		t.Fatalf("response = %#v, want %q", responses[0].Response, want)
	}

	tool, ok := registry.Lookup(ShellToolName)
	if !ok {
		t.Fatal("shell tool missing")
	}
	_, execErr := tool.Execute(context.Background(), map[string]any{
		ShellParamCommand: "rm -rf /tmp/sagittarius-test",
	})
	if execErr == nil {
		t.Fatal("dangerous rm -rf should be blocked by shell tool")
	}
}

func TestSchedulerApprovalTimeoutDistinguishedFromUserDenyAndShortCircuitsBatch(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)
	scheduler := NewScheduler(registry, Policy{Mode: ApprovalDefault}, true, nil, ws)

	confirms := 0
	emit := func(ev ui.StreamEvent) {
		if ev.Type == ui.StreamToolConfirm && ev.ConfirmReply != nil {
			confirms++
			ev.ConfirmReply <- ui.ConfirmTimeout
		}
	}

	calls := []provider.ToolCall{
		{
			ID:   "call-1",
			Name: WriteFileToolName,
			Args: map[string]any{ParamFilePath: "a.txt", WriteFileParamContent: "hello"},
		},
		{
			ID:   "call-2",
			Name: WriteFileToolName,
			Args: map[string]any{ParamFilePath: "b.txt", WriteFileParamContent: "world"},
		},
	}
	responses, err := scheduler.Execute(context.Background(), calls, emit)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if confirms != 1 {
		t.Fatalf("confirms = %d, want 1 (sibling call must short-circuit after first timeout)", confirms)
	}
	if len(responses) != 2 {
		t.Fatalf("responses = %d, want 2", len(responses))
	}
	for i, r := range responses {
		if r.Response["code"] != string(ErrCodeApprovalTimeout) {
			t.Fatalf("responses[%d].code = %v, want %q", i, r.Response["code"], ErrCodeApprovalTimeout)
		}
		errMsg, _ := r.Response["error"].(string)
		if strings.Contains(errMsg, "user denied tool execution") {
			t.Fatalf("responses[%d].error = %q, must not claim user denied", i, errMsg)
		}
	}
}

func TestToolSchemaOpenAICompat(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)
	decls := registry.ListDeclarations()
	if len(decls) < 5 {
		t.Fatalf("declarations = %d, want at least 5", len(decls))
	}

	for _, decl := range decls {
		if decl.Name == "" {
			t.Fatal("empty tool name")
		}
		if typ, _ := decl.Parameters["type"].(string); typ != "object" {
			t.Fatalf("tool %s parameters type = %v, want object", decl.Name, decl.Parameters["type"])
		}
		if _, ok := decl.Parameters["properties"]; !ok {
			t.Fatalf("tool %s missing properties", decl.Name)
		}
	}

	openai := provider.ToolDeclarationsToOpenAI(decls)
	if len(openai) != len(decls) {
		t.Fatalf("openai tools = %d, want %d", len(openai), len(decls))
	}
	for _, tool := range openai {
		if tool.Type != "function" || tool.Function.Name == "" {
			t.Fatalf("invalid openai tool %#v", tool)
		}
	}
}

func TestRipgrepIntegration(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not in PATH")
	}

	root := t.TempDir()
	path := filepath.Join(root, "search.txt")
	if err := os.WriteFile(path, []byte("findme here\nother\nfindme again"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	tool := newGrepTool(ws, "")
	got, err := tool.Execute(context.Background(), map[string]any{
		ParamPattern: "findme",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	matches, _ := got["matches"].(string)
	if matches == "" || matches == "(no matches)" {
		t.Fatalf("matches = %q, want hits", matches)
	}
}

func TestPathTraversalBlocked(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ws.ResolvePath("../../etc/passwd")
	if err == nil {
		t.Fatal("expected traversal outside workspace to fail")
	}
}

func TestIsDangerousCommand(t *testing.T) {
	t.Parallel()
	if !IsDangerousCommand("rm -rf /tmp") {
		t.Fatal("rm -rf should be dangerous")
	}
	if IsDangerousCommand("echo hello") {
		t.Fatal("echo should not be dangerous")
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
