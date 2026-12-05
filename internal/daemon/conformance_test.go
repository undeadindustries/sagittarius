package daemon_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func startConformanceMockLLM(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)

		sawTool := false
		lastUser := ""
		for i := len(body.Messages) - 1; i >= 0; i-- {
			if body.Messages[i].Role == "user" {
				lastUser = string(body.Messages[i].Content)
				for j := i + 1; j < len(body.Messages); j++ {
					if body.Messages[j].Role == "tool" {
						sawTool = true
					}
				}
				break
			}
		}

		if strings.Contains(lastUser, "PROVIDER_REJECT") {
			http.Error(w, `{"error":{"message":"rejected by mock provider"}}`, http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		emit := func(chunk map[string]any) {
			b, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		}

		switch {
		case !sawTool && strings.Contains(lastUser, "WRITE_FILE:"):
			target := "out.txt"
			if idx := strings.Index(lastUser, "WRITE_FILE:"); idx >= 0 {
				fields := strings.Fields(lastUser[idx+len("WRITE_FILE:"):])
				if len(fields) > 0 {
					target = strings.Trim(fields[0], `"`)
				}
			}
			args, _ := json.Marshal(map[string]string{
				"file_path": target,
				"content":   "approved-payload\n",
			})
			emit(map[string]any{
				"id":     "m-tool",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_write_1",
							"type":  "function",
							"function": map[string]any{
								"name":      "write_file",
								"arguments": string(args),
							},
						}},
					},
					"finish_reason": "tool_calls",
				}},
			})
		default:
			emit(map[string]any{
				"id":     "m-text",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{"role": "assistant", "content": "healthy reply for " + lastUser},
					"finish_reason": "stop",
				}},
			})
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setupConformanceDaemon(t *testing.T, opts daemon.ServerOptions) (string, *daemon.Server) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("CONF_API_KEY", "test-conf-key")

	llm := startConformanceMockLLM(t)
	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{
  "providers": {
    "active": "mock",
    "custom": {
      "mock": {
        "displayName": "Mock",
        "baseUrl": %q,
        "apiKeyEnvVar": "CONF_API_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "conf-model"
      }
    }
  },
  "sagittarius": {
    "sessions": { "autoTitle": "off" },
    "verify": { "autoCheckAfterWrite": false }
  }
}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(sagDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "sag-conf-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	opts.SocketPath = sockPath
	opts.SkipLoginShellEnv = true
	srv, err := daemon.NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln, err := daemon.Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeListener(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		<-done
	})
	return sockPath, srv
}

func dialInitializedClient(t *testing.T, ctx context.Context, sockPath, name string) *client.Client {
	t.Helper()
	cli, err := client.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial(%s): %v", name, err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: name, Version: "2.0-test"}); err != nil {
		t.Fatalf("Initialize(%s): %v", name, err)
	}
	return cli
}

// TestProtocolV2MultiClientApprovalFirstWinsAndTimeoutDenies verifies two
// clients attached to one session both receive interaction_request, the first
// responder wins while the second gets already_resolved (-32007), both receive
// interaction_resolved, and an unanswered request denies on timeout.
func TestProtocolV2MultiClientApprovalFirstWinsAndTimeoutDenies(t *testing.T) {
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{
		ConfirmTimeout: 250 * time.Millisecond,
		CoalesceWindow: 5 * time.Millisecond,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cliA := dialInitializedClient(t, ctx, sockPath, "gui-client")
	cliB := dialInitializedClient(t, ctx, sockPath, "tui-client")

	repo := t.TempDir()
	sess, err := cliA.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Approval: "default"})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	reqA := make(chan protocol.InteractionPayload, 4)
	resA := make(chan protocol.Event, 4)
	doneA := make(chan struct{}, 4)
	cliA.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventInteractionRequest:
			if ev.Interaction != nil {
				reqA <- *ev.Interaction
			}
		case protocol.EventInteractionResolved:
			resA <- ev
		case protocol.EventTurnDone:
			doneA <- struct{}{}
		}
	})

	reqB := make(chan protocol.InteractionPayload, 4)
	resB := make(chan protocol.Event, 4)
	cliB.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventInteractionRequest:
			if ev.Interaction != nil {
				reqB <- *ev.Interaction
			}
		case protocol.EventInteractionResolved:
			resB <- ev
		}
	})

	if _, err := cliA.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach A: %v", err)
	}
	if _, err := cliB.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach B: %v", err)
	}

	// Turn 1: client A approves first; client B's competing response gets -32007.
	if _, err := cliA.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "WRITE_FILE: approved.txt",
	}}); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}

	var ia, ib protocol.InteractionPayload
	select {
	case ia = <-reqA:
	case <-ctx.Done():
		t.Fatal("timed out waiting for interaction_request on client A")
	}
	select {
	case ib = <-reqB:
	case <-ctx.Done():
		t.Fatal("timed out waiting for interaction_request on client B")
	}
	if ia.InteractionID != ib.InteractionID {
		t.Fatalf("mismatched interaction IDs: %q vs %q", ia.InteractionID, ib.InteractionID)
	}

	if err := cliA.RespondInteraction(ctx, protocol.InteractionRespondParams{
		SessionID:     sess.SessionID,
		InteractionID: ia.InteractionID,
		Decision:      protocol.DecisionOnce,
		ClientID:      "gui-client",
	}); err != nil {
		t.Fatalf("first RespondInteraction failed: %v", err)
	}

	err = cliB.RespondInteraction(ctx, protocol.InteractionRespondParams{
		SessionID:     sess.SessionID,
		InteractionID: ib.InteractionID,
		Decision:      protocol.DecisionDeny,
		ClientID:      "tui-client",
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeAlreadyResolved) {
		t.Fatalf("second RespondInteraction err = %v, want code %d (already_resolved)", err, protocol.ErrCodeAlreadyResolved)
	}

	for name, ch := range map[string]<-chan protocol.Event{"A": resA, "B": resB} {
		select {
		case resolved := <-ch:
			if resolved.Decision != protocol.DecisionOnce || resolved.AnsweredBy != "gui-client" {
				t.Fatalf("client %s interaction_resolved = %+v", name, resolved)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for interaction_resolved on client %s", name)
		}
	}

	select {
	case <-doneA:
	case <-ctx.Done():
		t.Fatal("timed out waiting for turn 1 completion")
	}
	if _, err := os.Stat(filepath.Join(repo, "approved.txt")); err != nil {
		t.Fatalf("approved.txt was not written: %v", err)
	}

	// Turn 2: neither client answers -> 250ms deadline denies fail-closed.
	if _, err := cliA.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "WRITE_FILE: denied-by-timeout.txt",
	}}); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	<-reqA
	<-reqB

	select {
	case resolved := <-resA:
		if resolved.Decision != protocol.DecisionDeny || resolved.AnsweredBy != "timeout" {
			t.Fatalf("timeout resolution = %+v, want deny by timeout", resolved)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for timeout auto-deny")
	}
	select {
	case <-doneA:
	case <-ctx.Done():
		t.Fatal("timed out waiting for turn 2 completion")
	}
	if _, err := os.Stat(filepath.Join(repo, "denied-by-timeout.txt")); !os.IsNotExist(err) {
		t.Fatal("denied-by-timeout.txt must not exist when approval timed out")
	}
}

// TestProtocolV2ReconnectReplayAndStalledClientResync verifies (1) a client
// reconnecting with afterSeq receives exact missed events in monotonic order,
// and (2) a stalled subscriber whose queue overflows gets resync_required
// without blocking a fast subscriber and recovers via session/snapshot.
func TestProtocolV2ReconnectReplayAndStalledClientResync(t *testing.T) {
	sockPath, srv := setupConformanceDaemon(t, daemon.ServerOptions{
		SubQueueCap:    3,
		CoalesceWindow: 0,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	fast := dialInitializedClient(t, ctx, sockPath, "fast-client")
	repo := t.TempDir()
	sess, err := fast.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	// SubQueueCap applies to every subscriber, so the fast client can overflow
	// too when its pump is briefly descheduled. It then recovers like a real
	// client: re-attach after the last seq it saw (replay ring) and drop
	// replayed duplicates.
	var fastMu sync.Mutex
	var fastEvents []protocol.Event
	var fastLastSeq uint64
	turnDone := make(chan struct{}, 8)
	fastResync := make(chan struct{}, 1)
	fast.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventResyncRequired {
			select {
			case fastResync <- struct{}{}:
			default:
			}
			return
		}
		fastMu.Lock()
		if ev.Seq != 0 && ev.Seq <= fastLastSeq {
			fastMu.Unlock()
			return
		}
		if ev.Seq != 0 {
			fastLastSeq = ev.Seq
		}
		fastEvents = append(fastEvents, ev)
		fastMu.Unlock()
		if ev.Type == protocol.EventTurnDone {
			turnDone <- struct{}{}
		}
	})
	if _, err := fast.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(fast): %v", err)
	}

	// Attach a synchronous net.Pipe() peer (zero kernel socket buffer) that
	// stops reading immediately after session/attach so the first outbound
	// Notify blocks its pump and the next >SubQueueCap (3) events overflow its
	// queue and trigger resync_required without blocking fast.
	srvPipe, slowPipe := net.Pipe()
	go srv.ServeStream(ctx, srvPipe)
	defer func() {
		_ = slowPipe.Close()
		_ = srvPipe.Close()
	}()

	slowReader := bufio.NewReader(slowPipe)
	sendSlow := func(id int, method string, params any) {
		p, _ := json.Marshal(params)
		line := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`+"\n", id, method, p)
		doneW := make(chan error, 1)
		go func() {
			_, wErr := slowPipe.Write([]byte(line))
			doneW <- wErr
		}()
		if _, rErr := slowReader.ReadString('\n'); rErr != nil {
			t.Fatalf("slowReader: %v", rErr)
		}
		if wErr := <-doneW; wErr != nil {
			t.Fatalf("slowPipe write: %v", wErr)
		}
	}
	sendSlow(1, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "slow", Version: "1"},
	})
	sendSlow(2, protocol.MethodSessionAttach, protocol.SessionAttachParams{
		SessionID: sess.SessionID,
		AfterSeq:  0,
	})

	// Stop reading from slowPipe while emitting > SubQueueCap events.
	for range 6 {
		if _, err := fast.OpsInvoke(ctx, protocol.OpsInvokeParams{
			SessionID: sess.SessionID,
			Path:      []string{"mode", "show"},
		}); err != nil {
			t.Fatalf("OpsInvoke: %v", err)
		}
	}

	// Fast client is completely unblocked; run a real prompt turn to populate
	// transcript and advance seq.
	if _, err := fast.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "hello replay world",
	}}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
waitTurn:
	for {
		select {
		case <-turnDone:
			break waitTurn
		case <-fastResync:
			fastMu.Lock()
			after := fastLastSeq
			fastMu.Unlock()
			if _, err := fast.SessionAttach(ctx, sess.SessionID, after); err != nil {
				t.Fatalf("SessionAttach(fast resync): %v", err)
			}
		case <-ctx.Done():
			t.Fatal("fast client blocked by slow subscriber")
		}
	}

	// Resume reading from slowPipe: after the single blocked in-flight frame,
	// the next frame must be resync_required.
	sawResync := false
	_ = slowPipe.SetReadDeadline(time.Now().Add(2 * time.Second))
	for range 10 {
		line, rErr := slowReader.ReadString('\n')
		if strings.Contains(line, `"type":"resync_required"`) {
			sawResync = true
			break
		}
		if rErr != nil {
			break
		}
	}
	if !sawResync {
		t.Fatal("expected stalled subscriber to receive resync_required event")
	}

	// Verify SessionSnapshot recovers the full conversation transcript.
	snap, err := fast.SessionSnapshot(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if len(snap.Transcript) < 2 {
		t.Fatalf("Snapshot transcript = %+v, want user + assistant turns", snap.Transcript)
	}

	// Verify reconnect with afterSeq replays missed events in strict monotonic order.
	fastMu.Lock()
	checkpointSeq := fastEvents[2].Seq
	fastMu.Unlock()

	reconnected := dialInitializedClient(t, ctx, sockPath, "reconnected-client")
	var replayed []protocol.Event
	var repMu sync.Mutex
	reconnected.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		repMu.Lock()
		replayed = append(replayed, ev)
		repMu.Unlock()
	})
	attachRes, err := reconnected.SessionAttach(ctx, sess.SessionID, checkpointSeq)
	if err != nil {
		t.Fatalf("SessionAttach(reconnect): %v", err)
	}
	if attachRes.ResyncRequired || attachRes.ReplayedEvents == 0 {
		t.Fatalf("unexpected attach result: %+v", attachRes)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		repMu.Lock()
		n := len(replayed)
		repMu.Unlock()
		if n >= attachRes.ReplayedEvents {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	repMu.Lock()
	defer repMu.Unlock()
	if len(replayed) < attachRes.ReplayedEvents {
		t.Fatalf("received %d replayed events, want %d", len(replayed), attachRes.ReplayedEvents)
	}
	prev := checkpointSeq
	for _, ev := range replayed {
		if ev.Seq <= prev {
			t.Fatalf("non-monotonic replay seq: got %d after %d", ev.Seq, prev)
		}
		prev = ev.Seq
	}
}

// TestProtocolV2SessionPanicIsolationAndConcurrentSettings verifies a panic in
// one session's turn is recovered without affecting a sibling session, and
// concurrent settings/set calls preserve both updates and enforce ifVersion.
func TestProtocolV2SessionPanicIsolationAndConcurrentSettings(t *testing.T) {
	var crashSessionID atomic.Value
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{
		CoalesceWindow: 5 * time.Millisecond,
		BeforeTurnHook: func(sessionID string) {
			if target, _ := crashSessionID.Load().(string); target != "" && sessionID == target {
				panic("simulated session panic")
			}
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cliA := dialInitializedClient(t, ctx, sockPath, "client-a")
	cliB := dialInitializedClient(t, ctx, sockPath, "client-b")

	repoCrash := t.TempDir()
	repoHealthy := t.TempDir()

	sessCrash, err := cliA.SessionNew(ctx, protocol.SessionNewParams{Root: repoCrash, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew(crash): %v", err)
	}
	sessHealthy, err := cliB.SessionNew(ctx, protocol.SessionNewParams{Root: repoHealthy, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew(healthy): %v", err)
	}
	crashSessionID.Store(sessCrash.SessionID)

	crashClosed := make(chan struct{}, 1)
	cliA.SubscribeSession(sessCrash.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventSessionClosed {
			select {
			case crashClosed <- struct{}{}:
			default:
			}
		}
	})
	healthyText := make(chan string, 4)
	healthyDone := make(chan struct{}, 1)
	settingsNotified := make(chan protocol.Event, 8)
	cliB.SubscribeSession(sessHealthy.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventText:
			healthyText <- ev.Text
		case protocol.EventTurnDone:
			healthyDone <- struct{}{}
		case protocol.EventSettingsChanged:
			settingsNotified <- ev
		}
	})

	if _, err := cliA.SessionAttach(ctx, sessCrash.SessionID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := cliB.SessionAttach(ctx, sessHealthy.SessionID, 0); err != nil {
		t.Fatal(err)
	}

	// 1. Crash session A -> daemon catches panic and closes session A cleanly.
	if _, err := cliA.Prompt(ctx, sessCrash.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "trigger crash",
	}}); err != nil {
		t.Fatalf("Prompt(crash): %v", err)
	}
	select {
	case <-crashClosed:
	case <-ctx.Done():
		t.Fatal("timed out waiting for panicked session to emit session_closed")
	}

	// 2. Sibling session B continues serving turns normally.
	if _, err := cliB.Prompt(ctx, sessHealthy.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "still alive",
	}}); err != nil {
		t.Fatalf("Prompt(healthy) after sibling panic: %v", err)
	}
	select {
	case <-healthyDone:
	case <-ctx.Done():
		t.Fatal("healthy session did not complete turn")
	}
	var collected strings.Builder
	for len(healthyText) > 0 {
		collected.WriteString(<-healthyText)
	}
	if !strings.Contains(collected.String(), "healthy reply") {
		t.Fatalf("healthy output = %q", collected.String())
	}

	// 3. Concurrent settings/set from cliA and cliB both persist without lost
	// updates, emit settings_changed, and enforce stale ifVersion (-32008).
	initialGet, err := cliA.SettingsGet(ctx, "global", "")
	if err != nil {
		t.Fatalf("SettingsGet: %v", err)
	}

	var g errgroup.Group
	g.Go(func() error {
		_, sErr := cliA.SettingsSet(ctx, protocol.SettingsSetParams{
			Scope: "global",
			Key:   "ui.theme",
			Value: "greyscale",
		})
		return sErr
	})
	g.Go(func() error {
		_, sErr := cliB.SettingsSet(ctx, protocol.SettingsSetParams{
			Scope: "global",
			Key:   "sagittarius.maxToolRounds",
			Value: "55",
		})
		return sErr
	})
	if err := g.Wait(); err != nil {
		t.Fatalf("concurrent SettingsSet failed: %v", err)
	}

	select {
	case <-settingsNotified:
	case <-ctx.Done():
		t.Fatal("expected settings_changed event on attached session")
	}

	afterGet, err := cliA.SettingsGet(ctx, "global", "")
	if err != nil {
		t.Fatalf("SettingsGet(after): %v", err)
	}
	vals := map[string]string{}
	for _, r := range afterGet.Rows {
		if r.Key != "" {
			vals[r.Key] = r.Value
		}
	}
	if vals["ui.theme"] != "greyscale" || vals["sagittarius.maxToolRounds"] != "55" {
		t.Fatalf("concurrent settings write lost an update: theme=%q rounds=%q", vals["ui.theme"], vals["sagittarius.maxToolRounds"])
	}

	_, err = cliA.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope:     "global",
		Key:       "ui.theme",
		Value:     "default",
		IfVersion: initialGet.Version,
	})
	if !client.IsRPCErrorCode(err, protocol.ErrCodeSettingsConflict) {
		t.Fatalf("stale IfVersion error = %v, want code %d (settings_conflict)", err, protocol.ErrCodeSettingsConflict)
	}
}

// TestProtocolV2TurnDoneAfterProviderError verifies a turn that fails inside
// the runner (which ends its stream without StreamDone) still emits exactly
// one turn_done, so attached clients never wait forever.
func TestProtocolV2TurnDoneAfterProviderError(t *testing.T) {
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{CoalesceWindow: 5 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli := dialInitializedClient(t, ctx, sockPath, "error-client")
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir(), Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	var turnDones atomic.Int32
	sawError := make(chan struct{}, 1)
	done := make(chan struct{}, 4)
	cli.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventError:
			select {
			case sawError <- struct{}{}:
			default:
			}
		case protocol.EventTurnDone:
			turnDones.Add(1)
			done <- struct{}{}
		}
	})
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	if _, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "PROVIDER_REJECT please",
	}}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("turn_done never arrived after a provider error")
	}
	select {
	case <-sawError:
	default:
		t.Fatal("expected an error event before turn_done")
	}

	// The session must accept the next turn, and the failed turn must not have
	// produced a duplicate turn_done.
	if _, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "recovered",
	}}); err != nil {
		t.Fatalf("Prompt after failed turn: %v", err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("second turn did not complete")
	}
	if got := turnDones.Load(); got != 2 {
		t.Fatalf("turn_done count = %d, want 2 (one per turn)", got)
	}
}

// TestProtocolV2ResumeLatestPicksMostRecentlyActive verifies session/resume
// with ref "latest" on a root that has several live sessions returns the one
// with the most recent activity, not an arbitrary map entry.
func TestProtocolV2ResumeLatestPicksMostRecentlyActive(t *testing.T) {
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{CoalesceWindow: 5 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli := dialInitializedClient(t, ctx, sockPath, "resume-client")
	repo := t.TempDir()
	older, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew(older): %v", err)
	}
	if _, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Yolo: true}); err != nil {
		t.Fatalf("SessionNew(newer): %v", err)
	}

	done := make(chan struct{}, 1)
	cli.SubscribeSession(older.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			done <- struct{}{}
		}
	})
	if _, err := cli.SessionAttach(ctx, older.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if _, err := cli.Prompt(ctx, older.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "touch"}}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("turn did not complete")
	}

	for i := range 5 {
		got, err := cli.SessionResume(ctx, protocol.SessionResumeParams{Root: repo})
		if err != nil {
			t.Fatalf("SessionResume #%d: %v", i, err)
		}
		if got.SessionID != older.SessionID {
			t.Fatalf("SessionResume #%d = %s, want most recently active %s", i, got.SessionID, older.SessionID)
		}
	}
}

// TestProtocolV2OpsListRequiresSession verifies ops/list rejects a missing
// sessionId instead of returning an empty list that looks like "no operations".
func TestProtocolV2OpsListRequiresSession(t *testing.T) {
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli := dialInitializedClient(t, ctx, sockPath, "ops-client")
	_, err := cli.OpsList(ctx, "")
	if !client.IsRPCErrorCode(err, protocol.ErrCodeUnknownSession) {
		t.Fatalf("OpsList(\"\") err = %v, want code %d", err, protocol.ErrCodeUnknownSession)
	}
}

// TestProtocolV2ClearKeepsOneSessionListEntry covers /clear through
// ops/invoke: the recorder rotates to a fresh record while the daemon handle
// stays put. session/list must report the session once, live, under the
// handle clients hold, and session/resume of that handle must return the same
// live session instead of reopening the abandoned record.
func TestProtocolV2ClearKeepsOneSessionListEntry(t *testing.T) {
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{CoalesceWindow: 5 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cli := dialInitializedClient(t, ctx, sockPath, "clear-client")
	repo := t.TempDir()
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	done := make(chan struct{}, 4)
	cli.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			done <- struct{}{}
		}
	})
	if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	prompt := func(text string) {
		t.Helper()
		if _, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: text}}); err != nil {
			t.Fatalf("Prompt(%q): %v", text, err)
		}
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatalf("turn %q did not complete", text)
		}
	}

	prompt("before clear")
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{SessionID: sess.SessionID, Path: []string{"clear"}}); err != nil {
		t.Fatalf("OpsInvoke(clear): %v", err)
	}
	prompt("after clear")

	list, err := cli.SessionListFiltered(ctx, protocol.SessionListParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	var matches, live int
	var recordID string
	for _, s := range list.Sessions {
		if s.SessionID == sess.SessionID {
			matches++
			recordID = s.RecordID
		}
		if s.Live {
			live++
		}
	}
	if matches != 1 || live != 1 {
		t.Fatalf("session list = %+v, want exactly one live entry under handle %s", list.Sessions, sess.SessionID)
	}
	// /clear rotated the record, so the live row must name the new record;
	// session/delete after close targets it, not the handle.
	if recordID == "" || recordID == sess.SessionID {
		t.Fatalf("live entry recordId = %q, want the rotated record (handle %s)", recordID, sess.SessionID)
	}

	got, err := cli.SessionResume(ctx, protocol.SessionResumeParams{Root: repo, Ref: sess.SessionID})
	if err != nil {
		t.Fatalf("SessionResume(handle): %v", err)
	}
	if got.SessionID != sess.SessionID || got.Created {
		t.Fatalf("SessionResume(handle) = %+v, want the existing live session", got)
	}
}

// TestProtocolV2StatusReportsBranch checks the desktop topbar's branch badge
// source: a local workspace's .git/HEAD branch rides on the status snapshot
// and on the live session list row, and no background processes are counted.
func TestProtocolV2StatusReportsBranch(t *testing.T) {
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{CoalesceWindow: 5 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	repo := t.TempDir()
	const branch = "feature/status-branch"
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o600); err != nil {
		t.Fatalf("write HEAD: %v", err)
	}

	cli := dialInitializedClient(t, ctx, sockPath, "branch-client")
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if sess.Status.Branch != branch {
		t.Fatalf("status branch = %q, want %q", sess.Status.Branch, branch)
	}
	if sess.Status.RunningBgProcs != 0 {
		t.Fatalf("runningBgProcs = %d, want 0", sess.Status.RunningBgProcs)
	}
	list, err := cli.SessionListFiltered(ctx, protocol.SessionListParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	for _, s := range list.Sessions {
		if s.SessionID == sess.SessionID && s.Branch != branch {
			t.Fatalf("live row branch = %q, want %q", s.Branch, branch)
		}
	}
}

// TestProtocolV2ProvidersSecretRejectsBlankKey guards the desktop "Save Key"
// button: a blank submission must fail rather than silently delete the stored
// key (SetAPIKey treats "" as delete). Clearing goes through clear=true.
func TestProtocolV2ProvidersSecretRejectsBlankKey(t *testing.T) {
	sockPath, _ := setupConformanceDaemon(t, daemon.ServerOptions{CoalesceWindow: 5 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cli := dialInitializedClient(t, ctx, sockPath, "secret-client")
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir(), Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	_, err = cli.ProvidersSecret(ctx, protocol.ProvidersSecretParams{
		SessionID: sess.SessionID, ProviderID: "openai", Kind: "apiKey", Value: "   ",
	})
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.ErrInvalidParams {
		t.Fatalf("blank key err = %v, want invalid params", err)
	}
	if _, err := cli.ProvidersSecret(ctx, protocol.ProvidersSecretParams{
		SessionID: sess.SessionID, ProviderID: "openai", Kind: "apiKey", Clear: true,
	}); err != nil {
		t.Fatalf("clear key: %v", err)
	}
}
