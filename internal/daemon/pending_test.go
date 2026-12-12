package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type capturedChatRequest struct {
	Model       string   `json:"model"`
	Temperature *float64 `json:"temperature"`
	Reasoning   *struct {
		Effort  string `json:"effort"`
		Enabled bool   `json:"enabled"`
	} `json:"reasoning"`
	Messages []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	} `json:"messages"`
}

func (r capturedChatRequest) systemText() string {
	for _, m := range r.Messages {
		if m.Role == "system" {
			if s, ok := m.Content.(string); ok {
				return s
			}
		}
	}
	return ""
}

type gatedMockLLM struct {
	srv *httptest.Server

	mu       sync.Mutex
	requests []capturedChatRequest
	gates    []chan struct{}
	entered  chan int
}

func newGatedMockLLM(t *testing.T, gateCount int) *gatedMockLLM {
	t.Helper()
	m := &gatedMockLLM{
		gates:   make([]chan struct{}, gateCount),
		entered: make(chan int, 16),
	}
	for i := range gateCount {
		m.gates[i] = make(chan struct{})
	}

	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "model-alpha"},
					{"id": "model-beta"},
					{"id": "model-gamma"},
				},
			})
			return
		}

		bodyBytes, _ := io.ReadAll(r.Body)
		var capReq capturedChatRequest
		_ = json.Unmarshal(bodyBytes, &capReq)

		// Reply immediately to background auto-title calls so turn gates and
		// captured user-turn assertions only observe real conversation turns.
		if strings.Contains(capReq.systemText(), "You title a coding-assistant conversation") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			titleChunk, _ := json.Marshal(map[string]any{
				"id":     "chat-title",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{"role": "assistant", "content": "Mid Turn Test"},
					"finish_reason": "stop",
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", titleChunk)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			return
		}

		m.mu.Lock()
		idx := len(m.requests)
		m.requests = append(m.requests, capReq)
		var gate chan struct{}
		if idx < len(m.gates) {
			gate = m.gates[idx]
		}
		m.mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		firstChunk, _ := json.Marshal(map[string]any{
			"id":     fmt.Sprintf("chat-%d", idx),
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{"role": "assistant", "content": "streaming-"},
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", firstChunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}

		m.entered <- idx

		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}

		finalChunk, _ := json.Marshal(map[string]any{
			"id":     fmt.Sprintf("chat-%d", idx),
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"content": "done"},
				"finish_reason": "stop",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", finalChunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *gatedMockLLM) waitTurnStreaming(t *testing.T, ctx context.Context, wantIdx int) {
	t.Helper()
	for {
		select {
		case got := <-m.entered:
			if got == wantIdx {
				return
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for turn #%d to start streaming", wantIdx)
		}
	}
}

func (m *gatedMockLLM) releaseTurn(idx int) {
	m.mu.Lock()
	gate := m.gates[idx]
	m.mu.Unlock()
	close(gate)
}

func (m *gatedMockLLM) capturedRequests() []capturedChatRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]capturedChatRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

type pendingTestHarness struct {
	ctx        context.Context
	cli        *client.Client
	conn       *jsonrpc.Conn
	sess       protocol.SessionHandle
	providerID string
	llm        *gatedMockLLM
}

func newPendingTestHarness(t *testing.T, gateCount int) *pendingTestHarness {
	t.Helper()
	llm := newGatedMockLLM(t, gateCount)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("PENDING_TEST_KEY", "test-key")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    2 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "pending-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".sagittarius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".sagittarius", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	saved, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
		SessionID:    sess.SessionID,
		ProviderID:   "mock-vllm",
		DisplayName:  "Mock vLLM",
		BaseURL:      llm.srv.URL + "/v1",
		WireFormat:   "openai-chat",
		APIKey:       "secret-key",
		DefaultModel: "model-alpha",
		IsNew:        true,
		Activate:     true,
	})
	if err != nil {
		t.Fatalf("ProvidersSaveCustom: %v", err)
	}

	if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
		SessionID:  sess.SessionID,
		ProviderID: saved.ProviderID,
		Scope:      "global",
		Models:     []string{"model-alpha", "model-beta", "model-gamma"},
	}); err != nil {
		t.Fatalf("ProvidersCurate: %v", err)
	}

	sel, err := cli.ModelsSelect(ctx, protocol.ModelsSelectParams{
		SessionID:  sess.SessionID,
		ProviderID: saved.ProviderID,
		Model:      "model-alpha",
		Scope:      "global",
	})
	if err != nil {
		t.Fatalf("ModelsSelect(model-alpha): %v", err)
	}

	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	rawConn := dialInMemoryServer(t, ctx, srv)
	var rawInit protocol.InitializeResult
	if err := rawConn.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "pending-raw", Version: "1"},
	}, &rawInit); err != nil {
		t.Fatalf("raw Initialize: %v", err)
	}

	return &pendingTestHarness{
		ctx:        ctx,
		cli:        cli,
		conn:       rawConn,
		sess:       sel.Session,
		providerID: saved.ProviderID,
		llm:        llm,
	}
}

func TestMidTurnStagingAndImmediateTurn2Flush(t *testing.T) {
	h := newPendingTestHarness(t, 1)

	var (
		evMu             sync.Mutex
		lastStatusBefore protocol.StatusSnapshot
		turn2ErrCh       = make(chan error, 1)
		turn2DoneCh      = make(chan struct{}, 1)
		turnCount        int
	)

	unsub := h.cli.SubscribeSession(h.sess.SessionID, func(ev protocol.Event) {
		evMu.Lock()
		if ev.Type == protocol.EventStatus && ev.Status != nil {
			lastStatusBefore = *ev.Status
		}
		if ev.Type != protocol.EventTurnDone {
			evMu.Unlock()
			return
		}
		turnCount++
		curTurn := turnCount
		statusAtTurnDone := lastStatusBefore
		evMu.Unlock()

		switch curTurn {
		case 1:
			// Immediately drain queued Turn 2 on turn_done (mirroring Desktop's
			// drainQueue) to prove activeTurnID is cleared and staged config is
			// live BEFORE EventTurnDone arrives.
			go func() {
				if statusAtTurnDone.Pending != nil {
					turn2ErrCh <- fmt.Errorf("status before turn_done still had Pending=%+v, want nil", statusAtTurnDone.Pending)
					return
				}
				if statusAtTurnDone.Mode != "plan" || statusAtTurnDone.Model != "model-beta" ||
					statusAtTurnDone.ReasoningEffort != "high" || statusAtTurnDone.SystemPromptID != "sysadmin" {
					turn2ErrCh <- fmt.Errorf("status before turn_done = %+v, want mode=plan model=model-beta effort=high prompt=sysadmin", statusAtTurnDone)
					return
				}
				_, pErr := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
					Type: protocol.ContentText,
					Text: "turn two prompt",
				}})
				turn2ErrCh <- pErr
			}()
		case 2:
			select {
			case turn2DoneCh <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()

	if _, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "turn one prompt",
	}}); err != nil {
		t.Fatalf("Prompt(turn 1): %v", err)
	}
	h.llm.waitTurnStreaming(t, h.ctx, 0)

	// 1. Stage models/select -> model-beta while Turn 1 streams.
	selRes, err := h.cli.ModelsSelect(h.ctx, protocol.ModelsSelectParams{
		SessionID:  h.sess.SessionID,
		ProviderID: h.providerID,
		Model:      "model-beta",
		Scope:      "project",
	})
	if err != nil {
		t.Fatalf("mid-turn ModelsSelect: %v", err)
	}
	if !selRes.Deferred {
		t.Fatal("mid-turn ModelsSelect returned Deferred=false, want true")
	}
	if selRes.Session.Model != "model-alpha" || selRes.Session.Status.Model != "model-alpha" {
		t.Fatalf("live model mutated mid-turn: handle.Model=%q status.Model=%q, want model-alpha",
			selRes.Session.Model, selRes.Session.Status.Model)
	}
	if selRes.Session.Status.Pending == nil || selRes.Session.Status.Pending.Model != "model-beta" {
		t.Fatalf("Pending after ModelsSelect = %+v, want Model=model-beta", selRes.Session.Status.Pending)
	}

	// 2. Stage models/setting -> temperature=0.25 on model-beta.
	var settingRes protocol.OKResult
	if err := h.conn.Call(h.ctx, protocol.MethodModelsSetting, protocol.ModelsSettingParams{
		SessionID:  h.sess.SessionID,
		ProviderID: h.providerID,
		Model:      "model-beta",
		Scope:      "global",
		Key:        "temperature",
		Value:      "0.25",
	}, &settingRes); err != nil {
		t.Fatalf("mid-turn ModelsSetting: %v", err)
	}
	if !settingRes.Deferred {
		t.Fatal("mid-turn ModelsSetting returned Deferred=false, want true")
	}

	// 3. Stage reasoning/cycle across multiple presses: "" -> none -> low -> medium -> high.
	wantLevels := []string{"none", "low", "medium", "high"}
	for _, wantLevel := range wantLevels {
		cycRes, cErr := h.cli.ReasoningCycle(h.ctx, h.sess.SessionID)
		if cErr != nil {
			t.Fatalf("mid-turn ReasoningCycle(want %s): %v", wantLevel, cErr)
		}
		if !cycRes.Deferred {
			t.Fatalf("ReasoningCycle(%s) returned Deferred=false, want true", wantLevel)
		}
		if cycRes.Level != wantLevel {
			t.Fatalf("ReasoningCycle Level = %q, want %q", cycRes.Level, wantLevel)
		}
		if cycRes.Status.Pending == nil || cycRes.Status.Pending.ReasoningEffort != wantLevel {
			t.Fatalf("Pending.ReasoningEffort = %+v, want %q", cycRes.Status.Pending, wantLevel)
		}
	}

	// 4. Stage prompts/select -> sysadmin.
	promptRes, err := h.cli.PromptsSelect(h.ctx, protocol.PromptsSelectParams{
		SessionID: h.sess.SessionID,
		PresetID:  "sysadmin",
		Scope:     "project",
	})
	if err != nil {
		t.Fatalf("mid-turn PromptsSelect: %v", err)
	}
	if !promptRes.Deferred {
		t.Fatal("mid-turn PromptsSelect returned Deferred=false, want true")
	}
	if promptRes.Status.SystemPromptID != "programmer" {
		t.Fatalf("live SystemPromptID mutated mid-turn to %q, want programmer", promptRes.Status.SystemPromptID)
	}
	if promptRes.Status.Pending == nil || promptRes.Status.Pending.SystemPromptID != "sysadmin" {
		t.Fatalf("Pending after PromptsSelect = %+v, want SystemPromptID=sysadmin", promptRes.Status.Pending)
	}

	// 5. Stage modes/set -> subagents.utility = model-gamma.
	modesRes, err := h.cli.ModesSet(h.ctx, protocol.ModesSetParams{
		SessionID:  h.sess.SessionID,
		Target:     "subagents",
		Slot:       "utility",
		ProviderID: h.providerID,
		Model:      "model-gamma",
		Scope:      "global",
	})
	if err != nil {
		t.Fatalf("mid-turn ModesSet: %v", err)
	}
	if !modesRes.Deferred {
		t.Fatal("mid-turn ModesSet returned Deferred=false, want true")
	}

	// 6. Stage ops/invoke -> mode plan.
	opRes, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
		SessionID: h.sess.SessionID,
		Path:      []string{"mode"},
		Args:      "plan",
	})
	if err != nil {
		t.Fatalf("mid-turn OpsInvoke(mode plan): %v", err)
	}
	if !opRes.Deferred || !opRes.Handled {
		t.Fatalf("mid-turn OpsInvoke(mode plan) = %+v, want Handled=true Deferred=true", opRes)
	}

	// Verify mid-turn snapshot keeps live Turn 1 fields untouched while Pending holds all staged overrides.
	snapMid, err := h.cli.SessionSnapshotWithParams(h.ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot mid-turn: %v", err)
	}
	if snapMid.Session.Mode != "agent" || snapMid.Session.Model != "model-alpha" ||
		snapMid.Session.Status.SystemPromptID != "programmer" {
		t.Fatalf("live snapshot mutated mid-turn: %+v", snapMid.Session)
	}
	p := snapMid.Session.Status.Pending
	if p == nil || p.Mode != "plan" || p.Model != "model-beta" ||
		p.ReasoningEffort != "high" || p.SystemPromptID != "sysadmin" {
		t.Fatalf("mid-turn Status.Pending = %+v, want mode=plan model=model-beta effort=high prompt=sysadmin", p)
	}

	// Release Turn 1 and wait for queued Turn 2 to run and finish.
	h.llm.releaseTurn(0)

	select {
	case err := <-turn2ErrCh:
		if err != nil {
			t.Fatalf("queued Turn 2 on EventTurnDone failed: %v", err)
		}
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 1 EventTurnDone")
	}

	select {
	case <-turn2DoneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 2 EventTurnDone")
	}

	reqs := h.llm.capturedRequests()
	if len(reqs) != 2 {
		t.Fatalf("captured %d outbound chat requests, want 2", len(reqs))
	}

	// Turn 1 outbound request must have used the ORIGINAL model, persona, and mode.
	if reqs[0].Model != "model-alpha" {
		t.Fatalf("Turn 1 request model = %q, want model-alpha", reqs[0].Model)
	}
	if strings.Contains(reqs[0].systemText(), "System Administrator") ||
		strings.Contains(reqs[0].systemText(), "# Plan Mode") {
		t.Fatalf("Turn 1 system prompt leaked staged changes: %q", reqs[0].systemText())
	}

	// Turn 2 outbound request must carry the staged model, temperature, reasoning effort, persona, and Plan mode.
	if reqs[1].Model != "model-beta" {
		t.Fatalf("Turn 2 request model = %q, want model-beta", reqs[1].Model)
	}
	if reqs[1].Temperature == nil || *reqs[1].Temperature != 0.25 {
		t.Fatalf("Turn 2 temperature = %v, want 0.25", reqs[1].Temperature)
	}
	if reqs[1].Reasoning == nil || !reqs[1].Reasoning.Enabled || reqs[1].Reasoning.Effort != "high" {
		t.Fatalf("Turn 2 reasoning = %+v, want enabled effort=high", reqs[1].Reasoning)
	}
	sys2 := reqs[1].systemText()
	if !strings.Contains(sys2, "System Administrator") && !strings.Contains(strings.ToLower(sys2), "systems administrator") {
		t.Fatalf("Turn 2 system prompt missing System Administrator persona: %q", sys2)
	}
	if !strings.Contains(strings.ToLower(sys2), "plan mode") {
		t.Fatalf("Turn 2 system prompt missing Plan Mode suffix: %q", sys2)
	}

	modesGot, err := h.cli.ModesGet(h.ctx, h.sess.SessionID)
	if err != nil {
		t.Fatalf("ModesGet after flush: %v", err)
	}
	foundUtility := false
	for _, sub := range modesGot.Subagents {
		if sub.Slot == "utility" && sub.Model == "model-gamma" {
			foundUtility = true
		}
	}
	if !foundUtility {
		t.Fatalf("ModesGet.Subagents missing staged utility=model-gamma: %+v", modesGot.Subagents)
	}
}

func TestMidTurnCoalescingOrderingAndReadOnlyLift(t *testing.T) {
	h := newPendingTestHarness(t, 1)

	// Enable durable /readonly and enter plan mode before Turn 1 starts so we can
	// verify staging a switch back to agent mode lifts read-only posture just like /mode agent.
	if _, err := h.cli.MemoryMutate(h.ctx, protocol.MemoryMutateParams{
		SessionID: h.sess.SessionID,
		Action:    "setReadOnly",
		ReadOnly:  true,
	}); err != nil {
		t.Fatalf("MemoryMutate(setReadOnly): %v", err)
	}
	if _, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
		SessionID: h.sess.SessionID,
		Path:      []string{"plan"},
	}); err != nil {
		t.Fatalf("OpsInvoke(/plan): %v", err)
	}

	doneCh := make(chan struct{}, 4)
	unsub := h.cli.SubscribeSession(h.sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			doneCh <- struct{}{}
		}
	})
	defer unsub()

	if _, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "coalesce turn one",
	}}); err != nil {
		t.Fatalf("Prompt(turn 1): %v", err)
	}
	h.llm.waitTurnStreaming(t, h.ctx, 0)

	// Stage Model B -> mode ask -> Model C -> mode agent (top-level shortcut).
	for _, m := range []string{"model-beta", "model-gamma"} {
		if _, err := h.cli.ModelsSelect(h.ctx, protocol.ModelsSelectParams{
			SessionID:  h.sess.SessionID,
			ProviderID: h.providerID,
			Model:      m,
			Scope:      "global",
		}); err != nil {
			t.Fatalf("ModelsSelect(%s): %v", m, err)
		}
	}
	if _, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
		SessionID: h.sess.SessionID,
		Path:      []string{"ask"},
	}); err != nil {
		t.Fatalf("OpsInvoke(/ask): %v", err)
	}
	if _, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
		SessionID: h.sess.SessionID,
		Path:      []string{"agent"},
	}); err != nil {
		t.Fatalf("OpsInvoke(/agent): %v", err)
	}

	// Cycle reasoning through a full lap back to "" (default) and verify the
	// "default" wire sentinel keeps Pending.ReasoningEffort visible over JSON.
	for range 5 {
		cyc, cErr := h.cli.ReasoningCycle(h.ctx, h.sess.SessionID)
		if cErr != nil {
			t.Fatalf("ReasoningCycle: %v", cErr)
		}
		if cyc.Level == "" {
			if cyc.Status.Pending == nil || cyc.Status.Pending.ReasoningEffort != "default" {
				t.Fatalf("cleared mid-turn effort Pending = %+v, want ReasoningEffort=\"default\"", cyc.Status.Pending)
			}
		}
	}

	h.llm.releaseTurn(0)
	select {
	case <-doneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 1 completion")
	}

	snapAfter, err := h.cli.SessionSnapshotWithParams(h.ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot after Turn 1: %v", err)
	}
	if snapAfter.Session.Mode != "agent" {
		t.Fatalf("Mode after coalesced switch = %q, want agent", snapAfter.Session.Mode)
	}
	if snapAfter.Session.Model != "model-gamma" {
		t.Fatalf("Model after coalesced switch = %q, want model-gamma", snapAfter.Session.Model)
	}
	if snapAfter.Session.Status.ReadOnly {
		t.Fatal("ReadOnly remained true after staged switch to agent mode; want lifted")
	}
	if snapAfter.Session.Status.Pending != nil {
		t.Fatalf("Pending after turn end = %+v, want nil", snapAfter.Session.Status.Pending)
	}

	// Run Turn 2 to confirm outbound wire request uses model-gamma in agent mode.
	if _, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "coalesce turn two",
	}}); err != nil {
		t.Fatalf("Prompt(turn 2): %v", err)
	}
	select {
	case <-doneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 2 completion")
	}
	reqs := h.llm.capturedRequests()
	if len(reqs) != 2 || reqs[1].Model != "model-gamma" {
		t.Fatalf("Turn 2 request model = %+v, want model-gamma", reqs)
	}
}

func TestMidTurnCancelStillFlushesStagedConfigBeforeTurnDone(t *testing.T) {
	h := newPendingTestHarness(t, 1)

	doneCh := make(chan struct{}, 4)
	unsub := h.cli.SubscribeSession(h.sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			doneCh <- struct{}{}
		}
	})
	defer unsub()

	turn1ID, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "cancel me mid-stream",
	}})
	if err != nil {
		t.Fatalf("Prompt(turn 1): %v", err)
	}
	h.llm.waitTurnStreaming(t, h.ctx, 0)

	if _, err := h.cli.ModelsSelect(h.ctx, protocol.ModelsSelectParams{
		SessionID:  h.sess.SessionID,
		ProviderID: h.providerID,
		Model:      "model-beta",
		Scope:      "global",
	}); err != nil {
		t.Fatalf("mid-turn ModelsSelect: %v", err)
	}
	if _, err := h.cli.PromptsSelect(h.ctx, protocol.PromptsSelectParams{
		SessionID: h.sess.SessionID,
		PresetID:  "sysadmin-lite",
		Scope:     "global",
	}); err != nil {
		t.Fatalf("mid-turn PromptsSelect: %v", err)
	}
	if _, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
		SessionID: h.sess.SessionID,
		Path:      []string{"plan"},
	}); err != nil {
		t.Fatalf("mid-turn OpsInvoke(/plan): %v", err)
	}

	if err := h.cli.Cancel(h.ctx, h.sess.SessionID, turn1ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	select {
	case <-doneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for canceled Turn 1 EventTurnDone")
	}

	// Turn 2 must succeed immediately after cancel's EventTurnDone and run on staged config.
	if _, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "resend after cancel",
	}}); err != nil {
		t.Fatalf("Prompt(turn 2 after cancel): %v", err)
	}
	select {
	case <-doneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 2 EventTurnDone")
	}

	reqs := h.llm.capturedRequests()
	if len(reqs) != 2 {
		t.Fatalf("captured %d requests, want 2", len(reqs))
	}
	if reqs[1].Model != "model-beta" {
		t.Fatalf("Turn 2 model after cancel = %q, want model-beta", reqs[1].Model)
	}
	if !strings.Contains(strings.ToLower(reqs[1].systemText()), "plan mode") {
		t.Fatalf("Turn 2 system prompt after cancel missing plan mode: %q", reqs[1].systemText())
	}
}

func TestMidTurnValidationAndDestructiveOpGates(t *testing.T) {
	h := newPendingTestHarness(t, 1)

	doneCh := make(chan struct{}, 2)
	unsub := h.cli.SubscribeSession(h.sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			doneCh <- struct{}{}
		}
	})
	defer unsub()

	if _, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "hold turn open for validation checks",
	}}); err != nil {
		t.Fatalf("Prompt(turn 1): %v", err)
	}
	h.llm.waitTurnStreaming(t, h.ctx, 0)

	validationCases := []struct {
		name string
		call func() error
	}{
		{
			name: "invalid model in models/select",
			call: func() error {
				_, err := h.cli.ModelsSelect(h.ctx, protocol.ModelsSelectParams{
					SessionID:  h.sess.SessionID,
					ProviderID: h.providerID,
					Model:      "nonexistent-model",
				})
				return err
			},
		},
		{
			name: "unknown provider in models/select",
			call: func() error {
				_, err := h.cli.ModelsSelect(h.ctx, protocol.ModelsSelectParams{
					SessionID:  h.sess.SessionID,
					ProviderID: "nonexistent-provider",
					Model:      "model-alpha",
				})
				return err
			},
		},
		{
			name: "unknown preset in prompts/select",
			call: func() error {
				_, err := h.cli.PromptsSelect(h.ctx, protocol.PromptsSelectParams{
					SessionID: h.sess.SessionID,
					PresetID:  "no-such-custom-prompt",
				})
				return err
			},
		},
		{
			name: "invalid integer in models/setting",
			call: func() error {
				return h.cli.ModelsSetting(h.ctx, protocol.ModelsSettingParams{
					SessionID:  h.sess.SessionID,
					ProviderID: h.providerID,
					Model:      "model-alpha",
					Key:        "contextLimit",
					Value:      "not-an-int",
				})
			},
		},
		{
			name: "negative thinkingBudgetTokens in models/setting",
			call: func() error {
				return h.cli.ModelsSetting(h.ctx, protocol.ModelsSettingParams{
					SessionID:  h.sess.SessionID,
					ProviderID: h.providerID,
					Model:      "model-alpha",
					Key:        "thinkingBudgetTokens",
					Value:      "-10",
				})
			},
		},
		{
			name: "unsupported key in models/setting",
			call: func() error {
				return h.cli.ModelsSetting(h.ctx, protocol.ModelsSettingParams{
					SessionID:  h.sess.SessionID,
					ProviderID: h.providerID,
					Model:      "model-alpha",
					Key:        "bogusKey",
					Value:      "1",
				})
			},
		},
		{
			name: "invalid target in modes/set",
			call: func() error {
				_, err := h.cli.ModesSet(h.ctx, protocol.ModesSetParams{
					SessionID: h.sess.SessionID,
					Target:    "bogusTarget",
					Slot:      "plan",
					Clear:     true,
				})
				return err
			},
		},
		{
			name: "invalid mode slot in modes/set",
			call: func() error {
				_, err := h.cli.ModesSet(h.ctx, protocol.ModesSetParams{
					SessionID:  h.sess.SessionID,
					Target:     "modes",
					Slot:       "bogusMode",
					ProviderID: h.providerID,
					Model:      "model-alpha",
				})
				return err
			},
		},
		{
			name: "unactivated model in modes/set",
			call: func() error {
				_, err := h.cli.ModesSet(h.ctx, protocol.ModesSetParams{
					SessionID:  h.sess.SessionID,
					Target:     "modes",
					Slot:       "plan",
					ProviderID: h.providerID,
					Model:      "unactivated-model",
				})
				return err
			},
		},
		{
			name: "invalid mode in ops/invoke /mode",
			call: func() error {
				_, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
					SessionID: h.sess.SessionID,
					Path:      []string{"mode"},
					Args:      "bogus-mode",
				})
				return err
			},
		},
		{
			name: "trailing args on top-level /plan shortcut",
			call: func() error {
				_, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
					SessionID: h.sess.SessionID,
					Path:      []string{"plan"},
					Args:      "unexpected trailing prompt",
				})
				return err
			},
		},
	}

	for _, tc := range validationCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if !client.IsRPCErrorCode(err, jsonrpc.ErrInvalidParams) {
				t.Fatalf("err = %v, want ErrInvalidParams (%d)", err, jsonrpc.ErrInvalidParams)
			}
		})
	}

	destructiveCases := []struct {
		name string
		call func() error
	}{
		{
			name: "/clear rejected mid-turn",
			call: func() error {
				_, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
					SessionID: h.sess.SessionID,
					Path:      []string{"clear"},
				})
				return err
			},
		},
		{
			name: "/undo rejected mid-turn",
			call: func() error {
				_, err := h.cli.OpsInvoke(h.ctx, protocol.OpsInvokeParams{
					SessionID: h.sess.SessionID,
					Path:      []string{"undo"},
				})
				return err
			},
		},
		{
			name: "providers/removeCustom rejected mid-turn",
			call: func() error {
				return h.cli.ProvidersRemoveCustom(h.ctx, h.sess.SessionID, h.providerID)
			},
		},
	}

	for _, tc := range destructiveCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if !client.IsRPCErrorCode(err, protocol.ErrCodeTurnInProgress) {
				t.Fatalf("err = %v, want ErrCodeTurnInProgress (%d)", err, protocol.ErrCodeTurnInProgress)
			}
		})
	}

	// Confirm none of the rejected operations left anything in Status.Pending.
	snap, err := h.cli.SessionSnapshotWithParams(h.ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if snap.Session.Status.Pending != nil {
		t.Fatalf("Status.Pending after rejected mid-turn calls = %+v, want nil", snap.Session.Status.Pending)
	}

	h.llm.releaseTurn(0)
	select {
	case <-doneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 1 completion")
	}
}

func TestMidTurnClearProjectThenSetGlobalScopeCoalescing(t *testing.T) {
	h := newPendingTestHarness(t, 1)

	// Seed Project-scope overrides for prompt, model setting (temperature), and
	// mode route (plan) before Turn 1 starts so clearing Project + setting Global
	// mid-turn proves the two scopes coalesce independently and apply in order.
	if _, err := h.cli.PromptsSelect(h.ctx, protocol.PromptsSelectParams{
		SessionID: h.sess.SessionID,
		PresetID:  "sysadmin",
		Scope:     "project",
	}); err != nil {
		t.Fatalf("seed project prompt: %v", err)
	}
	if err := h.cli.ModelsSetting(h.ctx, protocol.ModelsSettingParams{
		SessionID:  h.sess.SessionID,
		ProviderID: h.providerID,
		Model:      "model-alpha",
		Scope:      "project",
		Key:        "temperature",
		Value:      "0.9",
	}); err != nil {
		t.Fatalf("seed project temperature: %v", err)
	}
	if _, err := h.cli.ModesSet(h.ctx, protocol.ModesSetParams{
		SessionID:  h.sess.SessionID,
		Target:     "modes",
		Slot:       "plan",
		ProviderID: h.providerID,
		Model:      "model-beta",
		Scope:      "project",
	}); err != nil {
		t.Fatalf("seed project mode route: %v", err)
	}

	doneCh := make(chan struct{}, 4)
	unsub := h.cli.SubscribeSession(h.sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			doneCh <- struct{}{}
		}
	})
	defer unsub()

	if _, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "turn one with project overrides",
	}}); err != nil {
		t.Fatalf("Prompt(turn 1): %v", err)
	}
	h.llm.waitTurnStreaming(t, h.ctx, 0)

	// Mid-turn: clear Project overrides, then set Global overrides. Without scope
	// in slotKey(), the Global calls would evict the Project clears, leaving the
	// stale Project overrides shadowing Global on Turn 2.
	if res, err := h.cli.PromptsSelect(h.ctx, protocol.PromptsSelectParams{
		SessionID: h.sess.SessionID,
		PresetID:  "",
		Scope:     "project",
	}); err != nil || !res.Deferred {
		t.Fatalf("clear project prompt mid-turn: res=%+v err=%v", res, err)
	}
	pRes, err := h.cli.PromptsSelect(h.ctx, protocol.PromptsSelectParams{
		SessionID: h.sess.SessionID,
		PresetID:  "sysadmin-lite",
		Scope:     "global",
	})
	if err != nil || !pRes.Deferred {
		t.Fatalf("set global prompt mid-turn: res=%+v err=%v", pRes, err)
	}
	if pRes.Status.Pending == nil || pRes.Status.Pending.SystemPromptID != "sysadmin-lite" {
		t.Fatalf("mid-turn Status.Pending after clear-project + set-global = %+v, want SystemPromptID=sysadmin-lite", pRes.Status.Pending)
	}

	if err := h.cli.ModelsSetting(h.ctx, protocol.ModelsSettingParams{
		SessionID:  h.sess.SessionID,
		ProviderID: h.providerID,
		Model:      "model-alpha",
		Scope:      "project",
		Key:        "temperature",
		Clear:      true,
	}); err != nil {
		t.Fatalf("clear project temperature mid-turn: %v", err)
	}
	if err := h.cli.ModelsSetting(h.ctx, protocol.ModelsSettingParams{
		SessionID:  h.sess.SessionID,
		ProviderID: h.providerID,
		Model:      "model-alpha",
		Scope:      "global",
		Key:        "temperature",
		Value:      "0.15",
	}); err != nil {
		t.Fatalf("set global temperature mid-turn: %v", err)
	}

	if _, err := h.cli.ModesSet(h.ctx, protocol.ModesSetParams{
		SessionID: h.sess.SessionID,
		Target:    "modes",
		Slot:      "plan",
		Scope:     "project",
		Clear:     true,
	}); err != nil {
		t.Fatalf("clear project plan route mid-turn: %v", err)
	}
	if _, err := h.cli.ModesSet(h.ctx, protocol.ModesSetParams{
		SessionID:  h.sess.SessionID,
		Target:     "modes",
		Slot:       "plan",
		ProviderID: h.providerID,
		Model:      "model-gamma",
		Scope:      "global",
	}); err != nil {
		t.Fatalf("set global plan route mid-turn: %v", err)
	}

	h.llm.releaseTurn(0)
	select {
	case <-doneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 1 completion")
	}

	snapAfter, err := h.cli.SessionSnapshotWithParams(h.ctx, protocol.SessionSnapshotParams{
		SessionID:      h.sess.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		t.Fatalf("SessionSnapshot after Turn 1: %v", err)
	}
	if snapAfter.Session.Status.SystemPromptID != "sysadmin-lite" {
		t.Fatalf("Status.SystemPromptID after flush = %q, want sysadmin-lite (global)", snapAfter.Session.Status.SystemPromptID)
	}

	modesGot, err := h.cli.ModesGet(h.ctx, h.sess.SessionID)
	if err != nil {
		t.Fatalf("ModesGet after flush: %v", err)
	}
	foundPlan := false
	for _, m := range modesGot.Modes {
		if m.Slot == "plan" {
			foundPlan = true
			if m.Model != "model-gamma" {
				t.Fatalf("plan mode route after flush = %q, want model-gamma (global, not stale project model-beta)", m.Model)
			}
		}
	}
	if !foundPlan {
		t.Fatalf("ModesGet missing plan slot: %+v", modesGot.Modes)
	}

	if _, err := h.cli.Prompt(h.ctx, h.sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "turn two expecting global settings",
	}}); err != nil {
		t.Fatalf("Prompt(turn 2): %v", err)
	}
	select {
	case <-doneCh:
	case <-h.ctx.Done():
		t.Fatal("timed out waiting for Turn 2 completion")
	}

	reqs := h.llm.capturedRequests()
	if len(reqs) != 2 {
		t.Fatalf("captured %d requests, want 2", len(reqs))
	}
	if reqs[1].Temperature == nil || *reqs[1].Temperature != 0.15 {
		t.Fatalf("Turn 2 temperature = %v, want 0.15 (global, not stale project 0.9)", reqs[1].Temperature)
	}
	if reqs[0].systemText() == reqs[1].systemText() {
		t.Fatalf("Turn 2 system prompt stayed identical to Turn 1 (project sysadmin still shadowing global sysadmin-lite)")
	}
}

func TestMemoryMutateSetReadOnlyEmitsStatusEvent(t *testing.T) {
	h := newPendingTestHarness(t, 0)

	statusCh := make(chan protocol.StatusSnapshot, 8)
	unsub := h.cli.SubscribeSession(h.sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventStatus && ev.Status != nil {
			statusCh <- *ev.Status
		}
	})
	defer unsub()

	for _, want := range []bool{true, false} {
		if _, err := h.cli.MemoryMutate(h.ctx, protocol.MemoryMutateParams{
			SessionID: h.sess.SessionID,
			Action:    "setReadOnly",
			ReadOnly:  want,
		}); err != nil {
			t.Fatalf("MemoryMutate(setReadOnly=%v): %v", want, err)
		}
		select {
		case st := <-statusCh:
			if st.ReadOnly != want {
				t.Fatalf("EventStatus ReadOnly = %v, want %v", st.ReadOnly, want)
			}
		case <-h.ctx.Done():
			t.Fatalf("timed out waiting for EventStatus after setReadOnly=%v", want)
		}
	}

	// Verify withIdleOp did not double-emit EventStatus.
	select {
	case extra := <-statusCh:
		t.Fatalf("unexpected duplicate EventStatus after setReadOnly: %+v", extra)
	default:
	}
}
