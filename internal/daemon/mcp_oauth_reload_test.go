package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// mcpReloadWaitTimeout bounds every wait in these tests so a regression
// fails fast instead of hanging the suite.
const mcpReloadWaitTimeout = 2 * time.Second

func newMCPReloadTestSession(t *testing.T, id string) *managedSession {
	t.Helper()
	ms := newManagedSession(sessionParams{
		handleID:      id,
		eng:           &engine.Session{SessionID: id},
		app:           agent.NewApp(agent.AppConfig{}),
		parentCtx:     context.Background(),
		ringMaxEvents: 64,
		ringMaxBytes:  64 * 1024,
		subQueueCap:   16,
	})
	t.Cleanup(func() { _ = ms.Close("test") })
	return ms
}

// countingReload returns a reload func that records each call and the ctx it
// received, failing with err when non-nil.
func countingReload(calls *atomic.Int32, gotCtx *atomic.Value, err error) mcpReloadFunc {
	return func(ctx context.Context) (string, error) {
		calls.Add(1)
		if gotCtx != nil {
			gotCtx.Store(ctx)
		}
		return "reloaded", err
	}
}

func eventsOfType(ms *managedSession, typ string) []protocol.Event {
	events, _, _ := ms.ring.ReplayAfter(0)
	var out []protocol.Event
	for _, ev := range events {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func TestRunMCPOAuthReloadIdleAndClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		closeFirst  bool
		reloadErr   error
		wantCalls   int32
		wantStatus  bool
		wantErrText string
	}{
		{name: "idle_session_reloads_and_emits_status", wantCalls: 1, wantStatus: true},
		{name: "closed_session_skips_reload", closeFirst: true, wantCalls: 0},
		{
			name:        "reload_failure_surfaces_error_event",
			reloadErr:   errors.New("server unreachable"),
			wantCalls:   1,
			wantStatus:  true,
			wantErrText: "server unreachable",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ms := newMCPReloadTestSession(t, "sess-"+tc.name)
			if tc.closeFirst {
				if err := ms.Close("test"); err != nil {
					t.Fatalf("Close: %v", err)
				}
			}
			var calls atomic.Int32
			var gotCtx atomic.Value
			ms.runMCPOAuthReload(countingReload(&calls, &gotCtx, tc.reloadErr))

			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("reload calls = %d, want %d", got, tc.wantCalls)
			}
			if tc.wantCalls > 0 {
				ctx, ok := gotCtx.Load().(context.Context)
				if !ok {
					t.Fatal("reload ctx not recorded")
				}
				if _, hasDeadline := ctx.Deadline(); !hasDeadline {
					t.Fatal("reload ctx must carry the reload timeout")
				}
			}
			if tc.closeFirst {
				// Close emits its own lifecycle events; the call count above
				// is the contract for this case.
				return
			}
			if got := len(eventsOfType(ms, protocol.EventStatus)) > 0; got != tc.wantStatus {
				t.Fatalf("status emitted = %v, want %v", got, tc.wantStatus)
			}
			errs := eventsOfType(ms, protocol.EventError)
			if tc.wantErrText == "" {
				if len(errs) != 0 {
					t.Fatalf("unexpected error events: %+v", errs)
				}
				return
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Text, tc.wantErrText) || !errs[0].IsError {
				t.Fatalf("error events = %+v, want one containing %q", errs, tc.wantErrText)
			}
		})
	}
}

// TestRunMCPOAuthReloadDeferredDuringActiveTurn proves a sign-in finishing
// mid-turn does not swap the tool registry under the running turn: the
// reload is staged and applied exactly once by the turn teardown.
func TestRunMCPOAuthReloadDeferredDuringActiveTurn(t *testing.T) {
	t.Parallel()
	ms := newMCPReloadTestSession(t, "sess-mcp-reload-active")

	release := make(chan struct{})
	started := make(chan struct{})
	turnDone := make(chan struct{})
	ms.onTurnEnd = func() { close(turnDone) }

	ms.opMu.Lock()
	_, err := ms.startTurnOpLocked(func(context.Context) (<-chan ui.StreamEvent, error) {
		close(started)
		ch := make(chan ui.StreamEvent)
		go func() {
			<-release
			close(ch)
		}()
		return ch, nil
	})
	ms.opMu.Unlock()
	if err != nil {
		t.Fatalf("startTurnOpLocked: %v", err)
	}
	select {
	case <-started:
	case <-time.After(mcpReloadWaitTimeout):
		t.Fatal("turn did not start")
	}

	var calls atomic.Int32
	ms.runMCPOAuthReload(countingReload(&calls, nil, nil))
	if got := calls.Load(); got != 0 {
		t.Fatalf("reload ran during active turn (%d calls)", got)
	}
	ms.mu.Lock()
	staged := ms.pendingMCPReload != nil
	ms.mu.Unlock()
	if !staged {
		t.Fatal("reload not staged for turn teardown")
	}

	close(release)
	select {
	case <-turnDone:
	case <-time.After(mcpReloadWaitTimeout):
		t.Fatal("turn did not finish")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("reload calls after teardown = %d, want 1", got)
	}
	ms.mu.Lock()
	staged = ms.pendingMCPReload != nil
	ms.mu.Unlock()
	if staged {
		t.Fatal("pending reload not cleared by teardown")
	}
}

// TestScheduleMCPOAuthReloadDoesNotBlock guards against the deadlock where
// the flow's onSuccess (running inside the flow's completion once) blocks on
// opMu while a dialog op holding opMu waits on that once to cancel flows.
func TestScheduleMCPOAuthReloadDoesNotBlock(t *testing.T) {
	t.Parallel()
	ms := newMCPReloadTestSession(t, "sess-mcp-reload-async")

	done := make(chan struct{})
	ran := make(chan struct{})
	ms.opMu.Lock()
	go func() {
		ms.scheduleMCPOAuthReload(func(context.Context) (string, error) {
			close(ran)
			return "", nil
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(mcpReloadWaitTimeout):
		ms.opMu.Unlock()
		t.Fatal("scheduleMCPOAuthReload blocked while opMu was held")
	}
	select {
	case <-ran:
		ms.opMu.Unlock()
		t.Fatal("reload ran without opMu")
	default:
	}
	ms.opMu.Unlock()
	select {
	case <-ran:
	case <-time.After(mcpReloadWaitTimeout):
		t.Fatal("scheduled reload never ran after opMu was released")
	}
}

// TestMCPDialogDepsSatisfyDaemonSeams pins the optional interfaces the
// daemon type-asserts on; a silent miss would fall back to the unsnapshotted
// StartOAuth path and the URL-blind token probe.
func TestMCPDialogDepsSatisfyDaemonSeams(t *testing.T) {
	t.Parallel()
	deps := agent.NewApp(agent.AppConfig{}).MCPDialogDeps()
	if _, ok := deps.(mcpOAuthTargetStarter); !ok {
		t.Error("MCP dialog deps do not implement mcpOAuthTargetStarter")
	}
	if _, ok := deps.(mcpOAuthEndpointLister); !ok {
		t.Error("MCP dialog deps do not implement mcpOAuthEndpointLister")
	}
	if _, ok := deps.(mcpNoKeychainLister); !ok {
		t.Error("MCP dialog deps do not implement mcpNoKeychainLister")
	}
}

func TestIsMCPReloadOpPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path []string
		want bool
	}{
		{[]string{"mcp", "reload"}, true},
		{[]string{"MCP", "Reload"}, true},
		{[]string{"mcp", "list"}, false},
		{[]string{"mcp"}, false},
		{[]string{"tools", "reload"}, false},
		{nil, false},
	}
	for _, tc := range cases {
		if got := isMCPReloadOpPath(tc.path); got != tc.want {
			t.Errorf("isMCPReloadOpPath(%v) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestScheduleMCPReloadActiveTurnDefersWithReason(t *testing.T) {
	t.Parallel()
	ms := newMCPReloadTestSession(t, "sess-mcp-fanout-active")

	ms.mu.Lock()
	ms.activeTurnID = "turn-1"
	ms.mu.Unlock()

	var calls atomic.Int32
	ms.runMCPReload(mcpReloadReasonCrossSession, countingReload(&calls, nil, errors.New("boom")))
	if got := calls.Load(); got != 0 {
		t.Fatalf("reload ran during active turn: calls=%d, want 0", got)
	}

	ms.opMu.Lock()
	ms.flushPendingMCPReloadLocked()
	ms.opMu.Unlock()

	if got := calls.Load(); got != 1 {
		t.Fatalf("flushPendingMCPReloadLocked calls = %d, want 1", got)
	}
	errs := eventsOfType(ms, protocol.EventError)
	if len(errs) != 1 || !strings.Contains(errs[0].Text, mcpReloadReasonCrossSession+": boom") {
		t.Fatalf("error events = %+v, want reason %q", errs, mcpReloadReasonCrossSession+": boom")
	}
}
