package daemon

import (
	"sync/atomic"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/ui"
)

// TestRunAfterStreamOrdering pins the contract the CompleteGrillAfter path
// relies on: every source event is forwarded in order, and the after hook has
// run before the output channel closes (so the supervisor's final status
// snapshot observes the grill transition).
func TestRunAfterStreamOrdering(t *testing.T) {
	src := make(chan ui.StreamEvent, 3)
	src <- ui.StreamEvent{Type: ui.StreamTextDelta, Text: "a"}
	src <- ui.StreamEvent{Type: ui.StreamTextDelta, Text: "b"}
	src <- ui.StreamEvent{Type: ui.StreamDone}
	close(src)

	var afterCalls atomic.Int32
	out := runAfterStream(src, func() { afterCalls.Add(1) })

	var got []string
	for ev := range out {
		got = append(got, ev.Text)
	}
	// The channel is closed only after the hook returns, so it must have
	// run exactly once by the time the range loop exits.
	if len(got) != 3 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("forwarded = %q, want [a b \"\"]", got)
	}
	if n := afterCalls.Load(); n != 1 {
		t.Fatalf("after calls = %d, want 1", n)
	}
}
