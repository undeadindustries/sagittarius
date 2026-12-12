package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/prompt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestCloneMessagesDeepCopyIsolation(t *testing.T) {
	t.Parallel()

	if got := provider.CloneMessages(nil); got != nil {
		t.Fatalf("CloneMessages(nil) = %v, want nil", got)
	}
	if got := provider.CloneMessages([]provider.Message{}); got != nil {
		t.Fatalf("CloneMessages(empty) = %v, want nil", got)
	}

	orig := []provider.Message{
		{
			Role: provider.RoleUser,
			Parts: []provider.Part{
				{
					Text: "check this image",
					InlineData: &provider.InlineData{
						MIMEType: "image/png",
						Data:     []byte{1, 2, 3},
					},
				},
			},
		},
		{
			Role:     provider.RoleModel,
			Provider: "gemini-apikey",
			Model:    "gemini-2.5-pro",
			Wire:     config.WireFormatGemini,
			Parts: []provider.Part{
				{
					Text:             "calling tool",
					Reasoning:        "thinking",
					ThoughtSignature: []byte{9, 8, 7},
					RedactedThinking: "opaque",
					FunctionCall: &provider.ToolCall{
						ID:   "call-1",
						Name: "read_file",
						Args: map[string]any{
							"file_path": "main.go",
							"nested":    map[string]any{"k": "v"},
						},
					},
				},
			},
		},
		{
			Role: provider.RoleUser,
			Parts: []provider.Part{
				{
					FunctionResponse: &provider.FunctionResponse{
						Name:   "read_file",
						CallID: "call-1",
						Response: map[string]any{
							"content": "package main",
							"list":    []any{"a", "b"},
						},
					},
				},
			},
		},
	}

	cloned := provider.CloneMessages(orig)
	if !reflect.DeepEqual(cloned, orig) {
		t.Fatalf("CloneMessages mismatch:\ngot:  %#v\nwant: %#v", cloned, orig)
	}

	// Mutate every cloned pointer/slice/map and confirm orig is unchanged.
	cloned[0].Parts[0].InlineData.Data[0] = 99
	cloned[1].Parts[0].ThoughtSignature[0] = 42
	cloned[1].Parts[0].FunctionCall.Args["file_path"] = "mutated.go"
	cloned[1].Parts[0].FunctionCall.Args["nested"].(map[string]any)["k"] = "mutated"
	cloned[2].Parts[0].FunctionResponse.Response["content"] = "mutated"
	cloned[2].Parts[0].FunctionResponse.Response["list"].([]any)[0] = "z"

	if orig[0].Parts[0].InlineData.Data[0] != 1 {
		t.Fatal("InlineData.Data was aliased")
	}
	if orig[1].Parts[0].ThoughtSignature[0] != 9 {
		t.Fatal("ThoughtSignature was aliased")
	}
	if orig[1].Parts[0].FunctionCall.Args["file_path"] != "main.go" {
		t.Fatal("ToolCall.Args was aliased")
	}
	if orig[1].Parts[0].FunctionCall.Args["nested"].(map[string]any)["k"] != "v" {
		t.Fatal("nested ToolCall.Args map was aliased")
	}
	if orig[2].Parts[0].FunctionResponse.Response["content"] != "package main" {
		t.Fatal("FunctionResponse.Response was aliased")
	}
	if orig[2].Parts[0].FunctionResponse.Response["list"].([]any)[0] != "a" {
		t.Fatal("nested FunctionResponse.Response slice was aliased")
	}
}

func TestSnapshotForForkSanitizationAndBridge(t *testing.T) {
	t.Parallel()

	call1 := provider.ToolCall{ID: "c1", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "a.go"}}
	call2 := provider.ToolCall{ID: "c2", Name: tools.ReadFileToolName, Args: map[string]any{"file_path": "b.go"}}
	resp1 := provider.FunctionResponse{Name: tools.ReadFileToolName, CallID: "c1", Response: map[string]any{"content": "ok"}}

	tests := []struct {
		name           string
		history        []provider.Message
		wantLen        int
		wantLastRole   provider.Role
		wantBridge     bool
		wantPreview    string
		wantPrefixKept int
	}{
		{
			name:        "empty history",
			history:     nil,
			wantLen:     0,
			wantPreview: "",
		},
		{
			name: "completed turn needs no bridge",
			history: []provider.Message{
				{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hello"}}},
				{Role: provider.RoleModel, Parts: []provider.Part{{Text: "hi there"}}},
			},
			wantLen:        2,
			wantLastRole:   provider.RoleModel,
			wantBridge:     false,
			wantPreview:    "hi there",
			wantPrefixKept: 2,
		},
		{
			name: "trailing user appends synthetic model bridge",
			history: []provider.Message{
				{Role: provider.RoleUser, Parts: []provider.Part{{Text: "first"}}},
				{Role: provider.RoleModel, Parts: []provider.Part{{Text: "reply"}}},
				{Role: provider.RoleUser, Parts: []provider.Part{{Text: "line one\n\tline two"}}},
			},
			wantLen:        4,
			wantLastRole:   provider.RoleModel,
			wantBridge:     true,
			wantPreview:    "line one line two",
			wantPrefixKept: 3,
		},
		{
			name: "trailing unpaired FunctionCall stripped and bridged",
			history: []provider.Message{
				{Role: provider.RoleUser, Parts: []provider.Part{{Text: "read a.go"}}},
				{Role: provider.RoleModel, Parts: []provider.Part{{FunctionCall: &call1}}},
			},
			wantLen:        2,
			wantLastRole:   provider.RoleModel,
			wantBridge:     true,
			wantPreview:    "read a.go",
			wantPrefixKept: 1,
		},
		{
			name: "paired tool exchange preserved when stripping later unpaired call",
			history: []provider.Message{
				{Role: provider.RoleUser, Parts: []provider.Part{{Text: "inspect files"}}},
				{Role: provider.RoleModel, Parts: []provider.Part{{FunctionCall: &call1}}},
				{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &resp1}}},
				{Role: provider.RoleModel, Parts: []provider.Part{{FunctionCall: &call2}}},
			},
			wantLen:        4,
			wantLastRole:   provider.RoleModel,
			wantBridge:     true,
			wantPreview:    "inspect files",
			wantPrefixKept: 3,
		},
		{
			name: "orphaned trailing FunctionResponse dropped",
			history: []provider.Message{
				{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hello"}}},
				{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &resp1}}},
			},
			wantLen:        2,
			wantLastRole:   provider.RoleModel,
			wantBridge:     true,
			wantPreview:    "hello",
			wantPrefixKept: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, err := NewRunner(RunnerConfig{
				Generator:   &fakeGenerator{},
				Model:       "test",
				WorkDir:     t.TempDir(),
				Interactive: false,
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			runner.historyMu.Lock()
			runner.history = provider.CloneMessages(tc.history)
			runner.historyMu.Unlock()

			snap := runner.SnapshotForFork()
			if len(snap.Messages) != tc.wantLen {
				t.Fatalf("len(Messages) = %d, want %d (%#v)", len(snap.Messages), tc.wantLen, snap.Messages)
			}
			if snap.BranchedFromPreview != tc.wantPreview {
				t.Fatalf("BranchedFromPreview = %q, want %q", snap.BranchedFromPreview, tc.wantPreview)
			}
			if tc.wantLen > 0 {
				last := snap.Messages[len(snap.Messages)-1]
				if last.Role != tc.wantLastRole {
					t.Fatalf("last.Role = %q, want %q", last.Role, tc.wantLastRole)
				}
				hasBridge := len(last.Parts) == 1 && last.Parts[0].Text == forkBridgeModelText
				if hasBridge != tc.wantBridge {
					t.Fatalf("hasBridge = %v, want %v (last=%#v)", hasBridge, tc.wantBridge, last)
				}
			}
			if tc.wantPrefixKept > 0 {
				if !reflect.DeepEqual(snap.Messages[:tc.wantPrefixKept], tc.history[:tc.wantPrefixKept]) {
					t.Fatalf("KV prefix [0..%d) altered:\ngot:  %#v\nwant: %#v",
						tc.wantPrefixKept, snap.Messages[:tc.wantPrefixKept], tc.history[:tc.wantPrefixKept])
				}
			}
		})
	}
}

func TestSetSideQuestionTogglesPromptSuffix(t *testing.T) {
	t.Parallel()

	runner, err := NewRunner(RunnerConfig{
		Generator:    &fakeGenerator{},
		Model:        "test",
		WorkDir:      t.TempDir(),
		Interactive:  false,
		SideQuestion: true,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if !runner.SideQuestion() {
		t.Fatal("SideQuestion() = false, want true")
	}
	req := runner.buildGenerateRequest()
	if !strings.Contains(req.SystemInstruction, prompt.SideQuestionSuffix()) {
		t.Fatal("expected SideQuestionSuffix in SystemInstruction when SideQuestion=true")
	}

	runner.SetSideQuestion(false)
	if runner.SideQuestion() {
		t.Fatal("SideQuestion() = true after SetSideQuestion(false)")
	}
	req = runner.buildGenerateRequest()
	if strings.Contains(req.SystemInstruction, prompt.SideQuestionSuffix()) {
		t.Fatal("SideQuestionSuffix still present after SetSideQuestion(false)")
	}
}

type blockingStreamGenerator struct {
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (g *blockingStreamGenerator) GenerateContentStream(ctx context.Context, _ *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	g.calls.Add(1)
	ch := make(chan provider.StreamResponse, 4)
	go func() {
		defer close(ch)
		ch <- provider.StreamResponse{TextDelta: "main-start "}
		select {
		case g.started <- struct{}{}:
		default:
		}
		select {
		case <-g.release:
			ch <- provider.StreamResponse{TextDelta: "main-end", Done: true}
		case <-ctx.Done():
			ch <- provider.StreamResponse{Error: ctx.Err(), Done: true}
		}
	}()
	return ch, nil
}

type captureGenerator struct {
	mu    sync.Mutex
	reqs  []*provider.GenerateRequest
	reply string
}

func (g *captureGenerator) GenerateContentStream(_ context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	g.mu.Lock()
	g.reqs = append(g.reqs, req)
	reply := g.reply
	g.mu.Unlock()
	ch := make(chan provider.StreamResponse, 2)
	ch <- provider.StreamResponse{TextDelta: reply, Done: true}
	close(ch)
	return ch, nil
}

func TestAskBtwConcurrentWithStreamingMainTurn(t *testing.T) {
	t.Parallel()

	parentGen := &blockingStreamGenerator{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	childGen := &captureGenerator{reply: "42 is the answer"}
	var childGenCreated atomic.Int32

	runner, err := NewRunner(RunnerConfig{
		Generator:   parentGen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
		SubagentGenerator: func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
			childGenCreated.Add(1)
			return childGen, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	ctx := t.Context()
	mainStream, err := runner.RunTurn(ctx, "do a long main task")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	// Drain main stream concurrently so it never blocks.
	mainDone := make(chan struct{})
	go func() {
		defer close(mainDone)
		for range mainStream {
		}
	}()

	// Wait until main turn is actively streaming mid-turn.
	<-parentGen.started
	if !runner.TurnActive() {
		t.Fatal("expected parent TurnActive() == true while streaming")
	}

	// Run /btw concurrently while main turn is mid-stream.
	btwStream, err := runner.AskBtw(ctx, "what is the answer?")
	if err != nil {
		t.Fatalf("AskBtw: %v", err)
	}
	var gotText strings.Builder
	var sawDone bool
	for ev := range btwStream {
		switch ev.Type {
		case ui.StreamTextDelta:
			gotText.WriteString(ev.Text)
		case ui.StreamError:
			t.Fatalf("unexpected StreamError from AskBtw: %v", ev.Err)
		case ui.StreamDone:
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatal("AskBtw stream did not emit StreamDone")
	}
	if gotText.String() != "42 is the answer" {
		t.Fatalf("btw text = %q, want %q", gotText.String(), "42 is the answer")
	}
	if runner.LastBtwAnswer() != "42 is the answer" {
		t.Fatalf("LastBtwAnswer() = %q, want %q", runner.LastBtwAnswer(), "42 is the answer")
	}
	if childGenCreated.Load() != 1 {
		t.Fatalf("SubagentGenerator called %d times, want 1", childGenCreated.Load())
	}
	if parentGen.calls.Load() != 1 {
		t.Fatalf("parent generator called %d times, want 1 (btw must not share parent generator)", parentGen.calls.Load())
	}

	// Verify child request had SideQuestionSuffix and valid user->model->user alternation.
	childGen.mu.Lock()
	if len(childGen.reqs) != 1 {
		t.Fatalf("child reqs = %d, want 1", len(childGen.reqs))
	}
	req := childGen.reqs[0]
	childGen.mu.Unlock()

	if !strings.Contains(req.SystemInstruction, prompt.SideQuestionSuffix()) {
		t.Fatal("child SystemInstruction missing SideQuestionSuffix")
	}
	if len(req.Messages) != 3 {
		t.Fatalf("child Messages len = %d, want 3 (parent user, bridge model, btw user); got %#v", len(req.Messages), req.Messages)
	}
	if req.Messages[0].Role != provider.RoleUser ||
		req.Messages[1].Role != provider.RoleModel ||
		req.Messages[2].Role != provider.RoleUser {
		t.Fatalf("child Messages roles = [%s, %s, %s], want [user, model, user]",
			req.Messages[0].Role, req.Messages[1].Role, req.Messages[2].Role)
	}

	// Release main turn and verify parent history contains zero /btw messages.
	close(parentGen.release)
	<-mainDone

	hist := runner.History()
	if len(hist) != 2 {
		t.Fatalf("parent history len = %d, want 2 (main user + main model); got %#v", len(hist), hist)
	}
	for _, m := range hist {
		for _, p := range m.Parts {
			if strings.Contains(p.Text, "what is the answer?") || strings.Contains(p.Text, "42 is the answer") {
				t.Fatalf("parent history polluted with /btw content: %#v", m)
			}
		}
	}
}

type fakeMCPTool struct {
	name     string
	readOnly bool
}

func (f *fakeMCPTool) Name() string { return f.name }
func (f *fakeMCPTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        f.name,
		Description: "fake mcp tool",
		Parameters:  map[string]any{"type": "object"},
	}
}
func (f *fakeMCPTool) RequiresConfirmation() bool { return true }
func (f *fakeMCPTool) ReadOnlyHint() bool         { return f.readOnly }
func (f *fakeMCPTool) Execute(_ context.Context, _ map[string]any) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}

func TestWithAutoDenyConfirmations(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	samplePath := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(samplePath, []byte("hello btw\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("fetched content"))
	}))
	defer srv.Close()

	ws, err := tools.NewWorkspace(dir)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	reg := tools.NewBuiltinRegistry(ws, tools.WithWebTools(false, true, nil, true, 0))
	reg.Register(&fakeMCPTool{name: "mcp_docs_get", readOnly: true})
	reg.Register(&fakeMCPTool{name: "mcp_jira_create", readOnly: false})

	sched := tools.NewScheduler(
		reg,
		tools.Policy{Mode: tools.ApprovalDefault},
		false,
		func() modes.Mode { return modes.ModeAgent },
		ws,
		tools.WithAutoDenyConfirmations(btwAutoDenyReason),
	)

	var confirmEvents int
	emit := func(ev ui.StreamEvent) {
		if ev.Type == ui.StreamToolConfirm {
			confirmEvents++
		}
	}

	tests := []struct {
		name     string
		call     provider.ToolCall
		wantDeny bool
	}{
		{
			name: "read_file allowed without confirmation",
			call: provider.ToolCall{
				ID:   "c-read",
				Name: tools.ReadFileToolName,
				Args: map[string]any{tools.ParamFilePath: "hello.txt"},
			},
			wantDeny: false,
		},
		{
			name: "web_fetch allowed without confirmation",
			call: provider.ToolCall{
				ID:   "c-fetch",
				Name: tools.WebFetchToolName,
				Args: map[string]any{tools.ParamURL: srv.URL},
			},
			wantDeny: false,
		},
		{
			name: "VerdictReadOnly shell command allowed without confirmation",
			call: provider.ToolCall{
				ID:   "c-sh-ro",
				Name: tools.ShellToolName,
				Args: map[string]any{tools.ShellParamCommand: "pwd"},
			},
			wantDeny: false,
		},
		{
			name: "read-only MCP tool allowed without confirmation",
			call: provider.ToolCall{
				ID:   "c-mcp-ro",
				Name: "mcp_docs_get",
				Args: map[string]any{},
			},
			wantDeny: false,
		},
		{
			name: "write_file auto-denied with btw reason",
			call: provider.ToolCall{
				ID:   "c-write",
				Name: tools.WriteFileToolName,
				Args: map[string]any{tools.ParamFilePath: "new.txt", tools.WriteFileParamContent: "nope"},
			},
			wantDeny: true,
		},
		{
			name: "VerdictUnknown shell command auto-denied with btw reason",
			call: provider.ToolCall{
				ID:   "c-sh-unk",
				Name: tools.ShellToolName,
				Args: map[string]any{tools.ShellParamCommand: "./custom_script.sh"},
			},
			wantDeny: true,
		},
		{
			name: "VerdictMutating shell command auto-denied with btw reason",
			call: provider.ToolCall{
				ID:   "c-sh-mut",
				Name: tools.ShellToolName,
				Args: map[string]any{tools.ShellParamCommand: "rm -f hello.txt"},
			},
			wantDeny: true,
		},
		{
			name: "non-read-only MCP tool auto-denied with btw reason",
			call: provider.ToolCall{
				ID:   "c-mcp-rw",
				Name: "mcp_jira_create",
				Args: map[string]any{},
			},
			wantDeny: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resps, execErr := sched.Execute(t.Context(), []provider.ToolCall{tc.call}, emit)
			if execErr != nil {
				t.Fatalf("Execute: %v", execErr)
			}
			if len(resps) != 1 {
				t.Fatalf("len(resps) = %d, want 1", len(resps))
			}
			errMsg, _ := resps[0].Response["error"].(string)
			if tc.wantDeny {
				if errMsg != btwAutoDenyReason {
					t.Fatalf("error = %q, want %q (resp=%#v)", errMsg, btwAutoDenyReason, resps[0].Response)
				}
			} else if errMsg != "" {
				t.Fatalf("unexpected error for allowed tool %s: %q", tc.call.Name, errMsg)
			}
		})
	}

	if confirmEvents != 0 {
		t.Fatalf("emitted %d StreamToolConfirm events, want 0", confirmEvents)
	}
}

func TestSlashCopyBtwAndBtwFallback(t *testing.T) {
	t.Parallel()

	runner, err := NewRunner(RunnerConfig{
		Generator:   &fakeGenerator{},
		Model:       "test",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	app := &App{runner: runner}
	hooks := &appHooks{app: app}
	proc := slash.NewProcessor()
	deps := slash.Deps{Hooks: hooks}

	// Before any /btw answer exists.
	res := proc.Process(t.Context(), "/copy btw", deps)
	if !res.Handled {
		t.Fatal("/copy btw was not handled")
	}
	if res.Clipboard != "" {
		t.Fatalf("Clipboard = %q, want empty", res.Clipboard)
	}
	if len(res.Messages) == 0 || !strings.Contains(res.Messages[0], "No /btw answer") {
		t.Fatalf("Messages = %v, want 'No /btw answer' notice", res.Messages)
	}

	// After a /btw answer is recorded.
	runner.setLastBtwAnswer("short side answer")
	if app.LastBtwAnswer() != "short side answer" {
		t.Fatalf("app.LastBtwAnswer() = %q, want %q", app.LastBtwAnswer(), "short side answer")
	}
	res = proc.Process(t.Context(), "/copy btw", deps)
	if !res.Handled || res.Clipboard != "short side answer" {
		t.Fatalf("res = %+v, want Handled=true Clipboard=%q", res, "short side answer")
	}

	// /btw fallback returns DialogBtw and is registered MidTurn + Interactive.
	res = proc.Process(t.Context(), "/btw", deps)
	if !res.Handled || res.OpenDialog != slash.DialogBtw {
		t.Fatalf("/btw res = %+v, want Handled=true OpenDialog=%q", res, slash.DialogBtw)
	}
	cmd, _ := proc.Registry().LookupExact([]string{"btw"})
	if cmd == nil || !cmd.Interactive || !cmd.MidTurn {
		t.Fatalf("/btw command metadata = %+v, want Interactive=true MidTurn=true", cmd)
	}
	copyBtw, _ := proc.Registry().LookupExact([]string{"copy", "btw"})
	if copyBtw == nil || !copyBtw.MidTurn {
		t.Fatalf("/copy btw command metadata = %+v, want MidTurn=true", copyBtw)
	}
}

type writeAttemptGenerator struct {
	mu       sync.Mutex
	calls    int
	reqs     []*provider.GenerateRequest
	filePath string
}

func (g *writeAttemptGenerator) GenerateContentStream(_ context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	g.mu.Lock()
	g.calls++
	callNum := g.calls
	g.reqs = append(g.reqs, req)
	fp := g.filePath
	g.mu.Unlock()

	ch := make(chan provider.StreamResponse, 2)
	if callNum == 1 {
		ch <- provider.StreamResponse{
			ToolCalls: []provider.ToolCall{{
				ID:   "call-write-1",
				Name: tools.WriteFileToolName,
				Args: map[string]any{
					tools.ParamFilePath:         fp,
					tools.WriteFileParamContent: "must not be written",
				},
			}},
			Done: true,
		}
	} else {
		ch <- provider.StreamResponse{TextDelta: "write blocked", Done: true}
	}
	close(ch)
	return ch, nil
}

func TestAskBtwInheritsReadOnlyPosture(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		approvalMode ApprovalMode
		grants       []string
	}{
		{
			name:         "readonly on with ApprovalYolo hard-denies write_file",
			approvalMode: ApprovalYolo,
		},
		{
			name:         "readonly on with ApprovalAutoEdit hard-denies write_file",
			approvalMode: ApprovalAutoEdit,
		},
		{
			name:         "readonly on with write_file session grant hard-denies write_file",
			approvalMode: ApprovalDefault,
			grants:       []string{tools.WriteFileToolName},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			childGen := &writeAttemptGenerator{filePath: "blocked.txt"}

			runner, err := NewRunner(RunnerConfig{
				Generator:            &fakeGenerator{},
				Model:                "test-model",
				WorkDir:              dir,
				ApprovalMode:         tc.approvalMode,
				InitialMode:          modes.ModeAgent,
				InitialSessionGrants: tc.grants,
				Interactive:          false,
				SubagentGenerator: func(context.Context, *config.Settings) (provider.ContentGenerator, error) {
					return childGen, nil
				},
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			defer func() { _ = runner.Close() }()

			if err := runner.SetReadOnly(true); err != nil {
				t.Fatalf("SetReadOnly(true): %v", err)
			}

			stream, err := runner.AskBtw(t.Context(), "create blocked.txt")
			if err != nil {
				t.Fatalf("AskBtw: %v", err)
			}

			var sawToolError bool
			for ev := range stream {
				if ev.Type == ui.StreamError {
					t.Fatalf("unexpected StreamError: %v", ev.Err)
				}
				if ev.Type == ui.StreamToolResult && ev.ToolName == tools.WriteFileToolName && ev.IsError {
					sawToolError = true
				}
			}

			if !sawToolError {
				t.Fatal("expected write_file StreamToolResult with IsError=true under /readonly on")
			}
			if _, statErr := os.Stat(filepath.Join(dir, "blocked.txt")); !os.IsNotExist(statErr) {
				t.Fatalf("blocked.txt was created despite /readonly on (statErr=%v)", statErr)
			}

			childGen.mu.Lock()
			reqs := childGen.reqs
			childGen.mu.Unlock()
			if len(reqs) < 2 {
				t.Fatalf("child generator saw %d requests, want >= 2", len(reqs))
			}
			var gotErr string
			for _, msg := range reqs[1].Messages {
				for _, p := range msg.Parts {
					if p.FunctionResponse != nil && p.FunctionResponse.Name == tools.WriteFileToolName {
						gotErr, _ = p.FunctionResponse.Response["error"].(string)
					}
				}
			}
			if !strings.Contains(strings.ToLower(gotErr), "read-only") {
				t.Fatalf("write_file FunctionResponse error = %q, want read-only denial", gotErr)
			}
		})
	}
}
