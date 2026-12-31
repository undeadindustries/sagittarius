package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	stdpath "path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// mappedRemoteHost simulates an SSH workspace Host whose virtual POSIX paths
// (/remote/...) live under backingDir on the local test machine, so any stray
// os.WriteFile("/remote/...") call fails immediately while Host calls succeed.
type mappedRemoteHost struct {
	tools.LocalHost
	virtualPrefix string
	backingDir    string
	homeDir       string
	tempDir       string
	onWrite       func(virtualPath string)
}

func newMappedRemoteHost(t *testing.T) (*mappedRemoteHost, string, string) {
	t.Helper()
	backing := t.TempDir()
	h := &mappedRemoteHost{
		virtualPrefix: "/remote",
		backingDir:    backing,
		homeDir:       "/remote/home/rob",
		tempDir:       "/remote/home/rob/.sagittarius/tmp",
	}
	remoteWS := "/remote/home/rob/src/benchmarks"
	remoteSpill := "/remote/home/rob/.sagittarius/tmp/spark1-benchmarks/spill"
	if err := h.MkdirAll(remoteWS, 0o755); err != nil {
		t.Fatalf("MkdirAll remoteWS: %v", err)
	}
	return h, remoteWS, remoteSpill
}

func (h *mappedRemoteHost) mapPath(p string) (string, error) {
	clean := stdpath.Clean(p)
	if clean != h.virtualPrefix && !strings.HasPrefix(clean, h.virtualPrefix+"/") {
		return "", fmt.Errorf("%w: virtual remote path %q outside %s", fs.ErrPermission, p, h.virtualPrefix)
	}
	rel := strings.TrimPrefix(clean, h.virtualPrefix)
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return h.backingDir, nil
	}
	return filepath.Join(h.backingDir, filepath.FromSlash(rel)), nil
}

func (h *mappedRemoteHost) Info(_ context.Context) (tools.HostInfo, error) {
	return tools.HostInfo{
		OS:       "linux",
		Arch:     "arm64",
		Hostname: "spark1",
		Shell:    "/bin/bash",
		Home:     h.homeDir,
		TempDir:  h.tempDir,
		User:     "rob",
		IsRemote: true,
		HostID:   "spark1",
	}, nil
}

func (h *mappedRemoteHost) ReadFile(p string) ([]byte, error) {
	real, err := h.mapPath(p)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(real)
}

func (h *mappedRemoteHost) ReadFileRange(p string, offset int64, length int) ([]byte, error) {
	real, err := h.mapPath(p)
	if err != nil {
		return nil, err
	}
	return h.LocalHost.ReadFileRange(real, offset, length)
}

func (h *mappedRemoteHost) WriteFile(p string, data []byte, perm fs.FileMode) error {
	if h.onWrite != nil {
		h.onWrite(p)
	}
	real, err := h.mapPath(p)
	if err != nil {
		return err
	}
	return os.WriteFile(real, data, perm)
}

func (h *mappedRemoteHost) Stat(p string) (fs.FileInfo, error) {
	real, err := h.mapPath(p)
	if err != nil {
		return nil, err
	}
	return os.Stat(real)
}

func (h *mappedRemoteHost) Lstat(p string) (fs.FileInfo, error) {
	real, err := h.mapPath(p)
	if err != nil {
		return nil, err
	}
	return os.Lstat(real)
}

func (h *mappedRemoteHost) ReadDir(p string) ([]fs.DirEntry, error) {
	real, err := h.mapPath(p)
	if err != nil {
		return nil, err
	}
	return os.ReadDir(real)
}

func (h *mappedRemoteHost) MkdirAll(p string, perm fs.FileMode) error {
	if h.onWrite != nil {
		h.onWrite(p)
	}
	real, err := h.mapPath(p)
	if err != nil {
		return err
	}
	return os.MkdirAll(real, perm)
}

func (h *mappedRemoteHost) Remove(p string) error {
	real, err := h.mapPath(p)
	if err != nil {
		return err
	}
	return os.Remove(real)
}

func (h *mappedRemoteHost) Rename(oldPath, newPath string) error {
	oldReal, err := h.mapPath(oldPath)
	if err != nil {
		return err
	}
	newReal, err := h.mapPath(newPath)
	if err != nil {
		return err
	}
	return os.Rename(oldReal, newReal)
}

func (h *mappedRemoteHost) EvalSymlinks(p string) (string, error) {
	if _, err := h.Stat(p); err != nil {
		return "", err
	}
	return stdpath.Clean(p), nil
}

type spillReadbackGenerator struct {
	round          int
	extractedSpill string
	toolResultText string
}

func (g *spillReadbackGenerator) GenerateContentStream(_ context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	g.round++
	ch := make(chan provider.StreamResponse, 2)
	if g.round == 1 {
		for _, m := range req.Messages {
			for _, p := range m.Parts {
				var text string
				if p.FunctionResponse != nil {
					text, _ = p.FunctionResponse.Response["output"].(string)
				} else {
					text = p.Text
				}
				for _, marker := range []string{"For full output see: ", "For full content see: "} {
					if idx := strings.Index(text, marker); idx >= 0 {
						rest := text[idx+len(marker):]
						if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
							g.extractedSpill = strings.TrimSpace(rest[:nl])
						} else {
							g.extractedSpill = strings.TrimSpace(rest)
						}
					}
				}
			}
		}
		if g.extractedSpill == "" {
			close(ch)
			return nil, fmt.Errorf("expected capped message with spill path in outbound request")
		}
		ch <- provider.StreamResponse{
			ToolCalls: []provider.ToolCall{{
				ID:   "call_read_spill",
				Name: tools.ReadFileToolName,
				Args: map[string]any{"file_path": g.extractedSpill, "start_line": 1, "end_line": 5},
			}},
			Done: true,
		}
		close(ch)
		return ch, nil
	}

	for _, m := range req.Messages {
		for _, p := range m.Parts {
			if p.FunctionResponse != nil && p.FunctionResponse.CallID == "call_read_spill" {
				if errStr, _ := p.FunctionResponse.Response["error"].(string); errStr != "" {
					close(ch)
					return nil, fmt.Errorf("read_file rejected spill path %q: %s", g.extractedSpill, errStr)
				}
				g.toolResultText, _ = p.FunctionResponse.Response["content"].(string)
			}
		}
	}
	ch <- provider.StreamResponse{TextDelta: "read back ok", Done: true}
	close(ch)
	return ch, nil
}

func TestCapOffloadWritesToRemoteSpillOutsideHistoryLockAndReadFileSucceeds(t *testing.T) {
	t.Parallel()
	remoteHost, remoteWS, remoteSpill := newMappedRemoteHost(t)

	gen := &spillReadbackGenerator{}
	runner, err := NewRunner(RunnerConfig{
		Generator:       gen,
		Model:           "test-model",
		WorkDir:         remoteWS,
		Host:            remoteHost,
		SpillDir:        remoteSpill,
		ApprovalMode:    ApprovalYolo,
		ProjectBoundary: true,
		Interactive:     false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	// Verify no Host filesystem write ever runs while runner.historyMu is held.
	remoteHost.onWrite = func(virtualPath string) {
		if !runner.historyMu.TryLock() {
			t.Errorf("Host write to %q occurred while runner.historyMu was held!", virtualPath)
			return
		}
		runner.historyMu.Unlock()
	}

	// Compute overhead so ContextLimit leaves ~2,500 tokens for messages: smaller
	// than hugePrompt (~5,500 tokens) so CapOversizedMessages fires on round 1,
	// and roomy enough for the ~400-token capped prompt + ~100-token read_file slice
	// on round 2.
	reqSample := runner.buildGenerateRequest()
	overhead := contextmgmt.EstimateRequestOverhead(reqSample.SystemInstruction, reqSample.Tools)
	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:      true,
		ContextLimit: int(float64(overhead+2500)/0.85) + 100,
	})
	runner.SetContextManager(mgr)

	hugePrompt := "UNIQUE_SKILL_SENTINEL_HEAD\n" + strings.Repeat("skill body line for sqlite3 engineering\n", 550) + "UNIQUE_SKILL_SENTINEL_TAIL\n"
	events, err := runner.RunTurn(testContext(t), hugePrompt)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	gotEvents := collectEvents(t, events)
	for _, ev := range gotEvents {
		if ev.Type == ui.StreamError {
			t.Fatalf("unexpected StreamError: text=%q err=%v", ev.Text, ev.Err)
		}
	}

	if !strings.HasPrefix(gen.extractedSpill, remoteSpill+"/sagittarius-spill-") {
		t.Fatalf("extracted spill path = %q, want prefix %q", gen.extractedSpill, remoteSpill+"/sagittarius-spill-")
	}
	if !strings.Contains(gen.toolResultText, "UNIQUE_SKILL_SENTINEL_HEAD") {
		t.Fatalf("read_file content missing sentinel (len=%d): %q", len(gen.toolResultText), gen.toolResultText)
	}
}

func TestCompressorOffloadWritesToRemoteSpillAndReadFileSucceeds(t *testing.T) {
	t.Parallel()
	remoteHost, remoteWS, remoteSpill := newMappedRemoteHost(t)

	readbackGen := &spillReadbackGenerator{}
	sumGen := &fakeGenerator{
		batches: [][]provider.StreamResponse{
			{{TextDelta: "<state_snapshot>summary</state_snapshot>", Done: true}},
			{{TextDelta: "<state_snapshot>summary</state_snapshot>", Done: true}},
		},
	}
	runner, err := NewRunner(RunnerConfig{
		Generator:       readbackGen,
		Model:           "gpt-4o",
		WorkDir:         remoteWS,
		Host:            remoteHost,
		SpillDir:        remoteSpill,
		ApprovalMode:    ApprovalYolo,
		ProjectBoundary: true,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	settings := &config.Settings{Providers: &config.ProvidersSettings{
		Active: string(config.BuiltInOpenAI),
		OpenAI: &config.ProviderInstanceConfig{},
	}}
	mgr := NewContextManager(settings, sumGen, runner.Model, runner.CompressionModel,
		func() string { return string(config.BuiltInOpenAI) }, func() string { return "agent" }, "sess-compress", nil, nil)
	if mgr == nil {
		t.Fatal("expected non-nil context manager")
	}
	runner.SetContextManager(mgr)

	// Two ~180 KB tool outputs (~90K tokens total) exceed Compressor's 50K
	// tool-response budget, so truncateHistoryToBudget truncates the earlier one
	// via Runner.saveSpillOffload onto remoteHost's spillDir.
	hugeToolOut := "COMPRESS_HEAD_MARKER\n" + strings.Repeat("grep match line in remote repo\n", 6_000) + "COMPRESS_TAIL_MARKER\n"
	runner.ReplaceHistory([]provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: strings.Repeat("old context ", 20_000)}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "old reply"}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "search 1"}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{FunctionCall: &provider.ToolCall{ID: "c_grep_1", Name: "grep_search"}}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &provider.FunctionResponse{
			CallID:   "c_grep_1",
			Name:     "grep_search",
			Response: map[string]any{"output": hugeToolOut},
		}}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{FunctionCall: &provider.ToolCall{ID: "c_grep_2", Name: "grep_search"}}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &provider.FunctionResponse{
			CallID:   "c_grep_2",
			Name:     "grep_search",
			Response: map[string]any{"output": hugeToolOut},
		}}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "done"}}},
	}, nil)

	info, err := runner.ForceCompress(testContext(t))
	if err != nil {
		t.Fatalf("ForceCompress: %v", err)
	}
	if info.Status != contextmgmt.Compressed {
		t.Fatalf("ForceCompress status = %v, want Compressed", info.Status)
	}

	entries, err := remoteHost.ReadDir(remoteSpill)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected spill file in remote spillDir %q (err=%v, count=%d)", remoteSpill, err, len(entries))
	}
	// Seed a direct reference to the written remote spill file so RunTurn drives
	// read_file through the real Scheduler with ProjectBoundary: true.
	spillPath := stdpath.Join(remoteSpill, entries[0].Name())
	runner.ReplaceHistory([]provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "For full output see: " + spillPath + "\npreview"}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "ack"}}},
	}, nil)
	events, err := runner.RunTurn(testContext(t), "read the compressed grep spill")
	if err != nil {
		t.Fatalf("RunTurn after ForceCompress: %v", err)
	}
	for _, ev := range collectEvents(t, events) {
		if ev.Type == ui.StreamError {
			t.Fatalf("unexpected StreamError reading compressed spill: text=%q err=%v", ev.Text, ev.Err)
		}
	}
	if !strings.HasPrefix(readbackGen.extractedSpill, remoteSpill+"/sagittarius-spill-") {
		t.Fatalf("extracted spill path = %q, want prefix %q", readbackGen.extractedSpill, remoteSpill+"/sagittarius-spill-")
	}
	if !strings.Contains(readbackGen.toolResultText, "COMPRESS_HEAD_MARKER") {
		t.Fatalf("read_file content missing marker: %q", readbackGen.toolResultText)
	}
}

func TestWriteRequestDebugAndExportATIFUseRemoteWorkspaceHost(t *testing.T) {
	t.Parallel()
	remoteHost, remoteWS, remoteSpill := newMappedRemoteHost(t)
	localChatsDir := t.TempDir()
	sessID := "sess-remote-atif"

	rec := session.NewRecorder(localChatsDir, sessID, "remote-hash", "main")
	gen := &fakeGenerator{
		batches: [][]provider.StreamResponse{{{TextDelta: "remote answer", Done: true}}},
	}
	runner, err := NewRunner(RunnerConfig{
		Generator:       gen,
		Model:           "test-model",
		WorkDir:         remoteWS,
		Host:            remoteHost,
		SpillDir:        remoteSpill,
		SessionRecorder: rec,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	events, err := runner.RunTurn(testContext(t), "hello spark1")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	drainEvents(t, events)

	hooks := &appHooks{app: &App{runner: runner, sessionID: sessID}}

	// 1. /chat debug writes to the remote workspace via Host and disambiguates collisions.
	debugPath1, err := hooks.WriteRequestDebug()
	if err != nil {
		t.Fatalf("WriteRequestDebug #1: %v", err)
	}
	if !strings.HasPrefix(debugPath1, remoteWS+"/sagittarius-request-") {
		t.Fatalf("debugPath1 = %q, want prefix %q", debugPath1, remoteWS+"/sagittarius-request-")
	}
	if data, rErr := remoteHost.ReadFile(debugPath1); rErr != nil || len(data) == 0 {
		t.Fatalf("ReadFile(%q) on remoteHost: err=%v len=%d", debugPath1, rErr, len(data))
	}

	debugPath2, err := hooks.WriteRequestDebug()
	if err != nil {
		t.Fatalf("WriteRequestDebug #2: %v", err)
	}
	if debugPath2 == debugPath1 {
		t.Fatalf("expected second WriteRequestDebug not to clobber %q", debugPath1)
	}

	// 2. ExportATIF resolves session from recorder.ChatsDir() and writes via remoteHost.
	atifDefault, err := hooks.ExportATIF("")
	if err != nil {
		t.Fatalf("ExportATIF default: %v", err)
	}
	wantPrefix := remoteWS + "/trajectory-" + sessID
	if !strings.HasPrefix(atifDefault, wantPrefix) {
		t.Fatalf("ExportATIF path = %q, want prefix %q", atifDefault, wantPrefix)
	}
	if data, rErr := remoteHost.ReadFile(atifDefault); rErr != nil || !strings.Contains(string(data), "hello spark1") {
		t.Fatalf("ReadFile(%q) on remoteHost: err=%v body=%q", atifDefault, rErr, string(data))
	}

	// Relative traversal outside remote workspace must be rejected.
	if _, err := hooks.ExportATIF("../escape.json"); err == nil {
		t.Fatal("expected ExportATIF(../escape.json) to reject path outside workspace")
	}

	// Explicit relative path writes once, then refuses to overwrite.
	atifRel, err := hooks.ExportATIF("custom-traj.json")
	if err != nil {
		t.Fatalf("ExportATIF(custom-traj.json): %v", err)
	}
	if atifRel != remoteWS+"/custom-traj.json" {
		t.Fatalf("atifRel = %q, want %q", atifRel, remoteWS+"/custom-traj.json")
	}
	if _, err := hooks.ExportATIF("custom-traj.json"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected collision error on duplicate explicit ExportATIF, got %v", err)
	}

	// Explicit absolute path on the remote host remains allowed.
	if err := remoteHost.MkdirAll("/remote/tmp", 0o755); err != nil {
		t.Fatalf("MkdirAll /remote/tmp: %v", err)
	}
	atifAbs, err := hooks.ExportATIF("/remote/tmp/explicit-abs.json")
	if err != nil {
		t.Fatalf("ExportATIF(/remote/tmp/explicit-abs.json): %v", err)
	}
	if _, err := remoteHost.Stat(atifAbs); errors.Is(err, fs.ErrNotExist) || err != nil {
		t.Fatalf("expected %q on remoteHost, stat err=%v", atifAbs, err)
	}
}
