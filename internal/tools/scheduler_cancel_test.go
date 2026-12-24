package tools

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// blockingTaskStub is a subagent tool that blocks until its context ends, so a
// test can cancel one sibling mid-batch.
type blockingTaskStub struct {
	started chan struct{}
	cause   error
}

func (t *blockingTaskStub) Name() string               { return TaskToolName }
func (t *blockingTaskStub) Description() string        { return "blocking probe" }
func (t *blockingTaskStub) RequiresConfirmation() bool { return false }
func (t *blockingTaskStub) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: TaskToolName}
}
func (t *blockingTaskStub) Execute(ctx context.Context, _ map[string]any) (map[string]any, error) {
	close(t.started)
	<-ctx.Done()
	t.cause = context.Cause(ctx)
	return nil, ctx.Err()
}

// TestPerChildCancelStopsOnlyThatChild: canceling one sibling's call ID ends
// that child with ErrSubagentCanceledByUser while the other completes, and the
// batch itself succeeds.
func TestPerChildCancelStopsOnlyThatChild(t *testing.T) {
	t.Parallel()

	blocking := &blockingTaskStub{started: make(chan struct{})}
	quick := &sleepTaskStub{delay: 50 * time.Millisecond}
	// IsSubagentTool keys on the tool name, so both siblings share one
	// registered tool; the dispatching stub routes by an arg.
	dispatch := &dispatchTaskStub{blocking: blocking, quick: quick}
	registry := &Registry{
		byName:  map[string]Tool{TaskToolName: dispatch},
		aliases: map[string]string{},
	}

	var mu sync.Mutex
	cancels := map[string]context.CancelCauseFunc{}
	s := NewScheduler(registry, Policy{}, false, nil, nil,
		WithSubagentCancelRegistry(func(callID string, cancel context.CancelCauseFunc) func() {
			mu.Lock()
			cancels[callID] = cancel
			mu.Unlock()
			return func() {
				mu.Lock()
				delete(cancels, callID)
				mu.Unlock()
			}
		}))

	calls := []provider.ToolCall{
		{ID: "a", Name: TaskToolName, Args: map[string]any{"which": "blocking"}},
		{ID: "b", Name: TaskToolName, Args: map[string]any{"which": "quick"}},
	}
	type outcome struct {
		responses []provider.FunctionResponse
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		responses, err := s.Execute(context.Background(), calls, func(ui.StreamEvent) {})
		done <- outcome{responses, err}
	}()

	<-blocking.started
	mu.Lock()
	cancelA := cancels["a"]
	mu.Unlock()
	if cancelA == nil {
		t.Fatal("call a was never registered")
	}
	cancelA(ErrSubagentCanceledByUser)

	got := <-done
	if got.err != nil {
		t.Fatalf("Execute: %v (a sibling cancel must not fail the batch)", got.err)
	}
	if !errors.Is(blocking.cause, ErrSubagentCanceledByUser) {
		t.Errorf("blocking child's cause = %v, want ErrSubagentCanceledByUser", blocking.cause)
	}
	var aResp, bResp *provider.FunctionResponse
	for i := range got.responses {
		switch got.responses[i].CallID {
		case "a":
			aResp = &got.responses[i]
		case "b":
			bResp = &got.responses[i]
		}
	}
	if aResp == nil || bResp == nil {
		t.Fatalf("responses = %+v, want slots for a and b", got.responses)
	}
	if aResp.Response["error"] == nil {
		t.Error("canceled child a must carry an error in its slot")
	}
	if bResp.Response["error"] != nil {
		t.Errorf("sibling b must be unaffected, got %v", bResp.Response)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(cancels) != 0 {
		t.Errorf("registry still holds %d entries after the batch", len(cancels))
	}
}

// dispatchTaskStub routes by the "which" arg so two siblings can behave
// differently under one tool name.
type dispatchTaskStub struct {
	blocking *blockingTaskStub
	quick    *sleepTaskStub
}

func (d *dispatchTaskStub) Name() string               { return TaskToolName }
func (d *dispatchTaskStub) Description() string        { return "dispatch" }
func (d *dispatchTaskStub) RequiresConfirmation() bool { return false }
func (d *dispatchTaskStub) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: TaskToolName}
}
func (d *dispatchTaskStub) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	if args["which"] == "blocking" {
		return d.blocking.Execute(ctx, args)
	}
	return d.quick.Execute(ctx, args)
}

// TestPerChildCancelParentStillPropagates: canceling the parent context (turn
// cancel) reaches the child as plain context.Canceled — never the per-child
// sentinel — and propagates out of Execute so the turn ends without running
// remaining tools.
func TestPerChildCancelParentStillPropagates(t *testing.T) {
	t.Parallel()

	blocking := &blockingTaskStub{started: make(chan struct{})}
	dispatch := &dispatchTaskStub{blocking: blocking, quick: &sleepTaskStub{}}
	registry := &Registry{
		byName:  map[string]Tool{TaskToolName: dispatch},
		aliases: map[string]string{},
	}
	s := NewScheduler(registry, Policy{}, false, nil, nil,
		WithSubagentCancelRegistry(func(string, context.CancelCauseFunc) func() { return func() {} }))

	ctx, cancel := context.WithCancel(context.Background())
	type outcome struct {
		responses []provider.FunctionResponse
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		responses, err := s.Execute(ctx, []provider.ToolCall{
			{ID: "a", Name: TaskToolName, Args: map[string]any{"which": "blocking"}},
		}, func(ui.StreamEvent) {})
		done <- outcome{responses, err}
	}()
	<-blocking.started
	cancel()
	got := <-done
	if !errors.Is(got.err, context.Canceled) {
		t.Errorf("Execute err = %v, want context.Canceled", got.err)
	}
	if !errors.Is(blocking.cause, context.Canceled) {
		t.Errorf("cause = %v, want plain context.Canceled for a turn cancel", blocking.cause)
	}
	if errors.Is(blocking.cause, ErrSubagentCanceledByUser) {
		t.Error("a turn cancel must not masquerade as a user cancel of one child")
	}
	if len(got.responses) != 1 || got.responses[0].Response["error"] == nil {
		t.Errorf("responses = %+v, want one error slot", got.responses)
	}
}

type simpleBlockingTool struct {
	name    string
	started chan struct{}
	ran     *bool
	mu      sync.Mutex
}

func (t *simpleBlockingTool) Name() string               { return t.name }
func (t *simpleBlockingTool) Description() string        { return "test tool" }
func (t *simpleBlockingTool) RequiresConfirmation() bool { return false }
func (t *simpleBlockingTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: t.name}
}
func (t *simpleBlockingTool) Execute(ctx context.Context, _ map[string]any) (map[string]any, error) {
	t.mu.Lock()
	if t.ran != nil {
		*t.ran = true
	}
	t.mu.Unlock()
	if t.started != nil {
		close(t.started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return map[string]any{"ok": true}, nil
}

// TestTurnCancelStopsRemainingSequentialTools proves that canceling a parent
// context during a sequential tool aborts the batch immediately without starting
// later tools in the same round.
func TestTurnCancelStopsRemainingSequentialTools(t *testing.T) {
	t.Parallel()

	first := &simpleBlockingTool{name: "probe_block", started: make(chan struct{})}
	secondRan := false
	second := &simpleBlockingTool{name: "probe_next", ran: &secondRan}
	registry := &Registry{
		byName: map[string]Tool{
			first.Name():  first,
			second.Name(): second,
		},
		aliases: map[string]string{},
	}
	s := NewScheduler(registry, Policy{}, false, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	type outcome struct {
		responses []provider.FunctionResponse
		err       error
	}
	done := make(chan outcome, 1)
	var eventsMu sync.Mutex
	var events []ui.StreamEvent
	go func() {
		responses, err := s.Execute(ctx, []provider.ToolCall{
			{ID: "c1", Name: first.Name()},
			{ID: "c2", Name: second.Name()},
		}, func(ev ui.StreamEvent) {
			eventsMu.Lock()
			events = append(events, ev)
			eventsMu.Unlock()
		})
		done <- outcome{responses, err}
	}()

	<-first.started
	cancel()
	got := <-done
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("Execute err = %v, want context.Canceled", got.err)
	}
	second.mu.Lock()
	ran := secondRan
	second.mu.Unlock()
	if ran {
		t.Fatal("trailing tool executed despite turn cancel")
	}
	eventsMu.Lock()
	defer eventsMu.Unlock()
	for _, ev := range events {
		if ev.ToolCallID == "c2" {
			t.Fatalf("unexpected stream event for unstarted call c2: %+v", ev)
		}
	}
}

type swallowingCancelTool struct {
	started chan struct{}
}

func (t *swallowingCancelTool) Name() string               { return "swallow_cancel" }
func (t *swallowingCancelTool) Description() string        { return "swallows cancel" }
func (t *swallowingCancelTool) RequiresConfirmation() bool { return false }
func (t *swallowingCancelTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: t.Name()}
}
func (t *swallowingCancelTool) Execute(ctx context.Context, _ map[string]any) (map[string]any, error) {
	close(t.started)
	<-ctx.Done()
	// Simulate a tool wrapper that returns an inline error map with nil error.
	return map[string]any{"error": ctx.Err().Error()}, nil
}

func TestTurnCancelPropagatesEvenWhenToolSwallowsError(t *testing.T) {
	t.Parallel()

	tool := &swallowingCancelTool{started: make(chan struct{})}
	registry := &Registry{
		byName:  map[string]Tool{tool.Name(): tool},
		aliases: map[string]string{},
	}
	s := NewScheduler(registry, Policy{}, false, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	type outcome struct {
		responses []provider.FunctionResponse
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		responses, err := s.Execute(ctx, []provider.ToolCall{
			{ID: "c1", Name: tool.Name()},
		}, func(ui.StreamEvent) {})
		done <- outcome{responses, err}
	}()

	<-tool.started
	cancel()
	got := <-done
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("Execute err = %v, want context.Canceled even when tool returned nil error", got.err)
	}
	if len(got.responses) != 1 || got.responses[0].CallID != "c1" {
		t.Fatalf("responses = %+v, want c1 preserved", got.responses)
	}
}

type confirmRequiredTool struct {
	name string
	ran  bool
}

func (t *confirmRequiredTool) Name() string               { return t.name }
func (t *confirmRequiredTool) Description() string        { return "confirm required tool" }
func (t *confirmRequiredTool) RequiresConfirmation() bool { return true }
func (t *confirmRequiredTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: t.name}
}
func (t *confirmRequiredTool) Execute(_ context.Context, _ map[string]any) (map[string]any, error) {
	t.ran = true
	return map[string]any{"ok": true}, nil
}

// TestBeforeToolHookFailsClosedOnCancel proves that canceling ctx while a
// BeforeTool hook runs aborts execution instead of failing open into the tool.
func TestBeforeToolHookFailsClosedOnCancel(t *testing.T) {
	t.Parallel()

	tool := &confirmRequiredTool{name: "mutator_probe"}
	registry := &Registry{
		byName:  map[string]Tool{tool.Name(): tool},
		aliases: map[string]string{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := NewScheduler(registry, Policy{Mode: ApprovalYolo}, true, nil, nil,
		WithHooks(func(hCtx context.Context, _ string, _ map[string]any) (map[string]any, bool, string, error) {
			cancel()
			return nil, false, "", hCtx.Err()
		}, nil),
	)

	_, err := s.Execute(ctx, []provider.ToolCall{{ID: "c1", Name: tool.Name()}}, func(ui.StreamEvent) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute err = %v, want context.Canceled", err)
	}
	if tool.ran {
		t.Fatal("tool executed despite BeforeTool hook cancellation")
	}
}

// TestRequestApprovalPrefersContextCanceledOverAfterFuncReply proves that when
// both ctx.Done() and a synthetic ConfirmDeny on ConfirmReply become ready
// simultaneously (as with daemon context.AfterFunc), requestApproval returns
// ctx.Err() deterministically instead of ConfirmDeny.
func TestRequestApprovalPrefersContextCanceledOverAfterFuncReply(t *testing.T) {
	t.Parallel()

	tool := &confirmRequiredTool{name: "confirm_probe"}
	registry := &Registry{
		byName:  map[string]Tool{tool.Name(): tool},
		aliases: map[string]string{},
	}
	s := NewScheduler(registry, Policy{Mode: ApprovalDefault}, true, nil, nil)

	for range 20 {
		ctx, cancel := context.WithCancel(context.Background())
		emit := func(ev ui.StreamEvent) {
			if ev.Type == ui.StreamToolConfirm && ev.ConfirmReply != nil {
				cancel()
				ev.ConfirmReply <- ui.ConfirmDeny
			}
		}
		_, err := s.requestApproval(ctx, tool.Name(), tool.Name(), "c1", nil, emit, false, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("requestApproval err = %v, want context.Canceled", err)
		}
	}
}
