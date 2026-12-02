package daemon

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
)

// TestSubscriberDrainDeliversQueuedEvents verifies Drain flushes events that
// are already queued (including a delta still inside its coalesce window)
// before the subscriber shuts down, which session teardown relies on to
// deliver session_closed.
func TestSubscriberDrainDeliversQueuedEvents(t *testing.T) {
	t.Parallel()
	serverSide, clientSide := net.Pipe()
	t.Cleanup(func() {
		_ = serverSide.Close()
		_ = clientSide.Close()
	})

	lines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(clientSide)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	conn := jsonrpc.New(serverSide)
	sub := newSubscriber(1, "sess-1", conn, 16, time.Hour, nil)
	sub.Enqueue(protocol.Event{Seq: 1, Type: protocol.EventText, TurnID: "t1", Text: "partial"})
	sub.Enqueue(protocol.Event{Seq: 2, Type: protocol.EventSessionClosed, Text: "closed"})

	drained := make(chan struct{})
	go func() {
		sub.Drain(5 * time.Second)
		close(drained)
	}()

	var got []string
	deadline := time.After(3 * time.Second)
	for len(got) < 2 {
		select {
		case line := <-lines:
			got = append(got, line)
		case <-deadline:
			t.Fatalf("received %d of 2 events before timeout: %v", len(got), got)
		}
	}
	if !strings.Contains(got[0], `"partial"`) || !strings.Contains(got[1], protocol.EventSessionClosed) {
		t.Fatalf("events out of order or missing: %v", got)
	}

	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not return after the queue emptied")
	}
	if stalled := sub.Enqueue(protocol.Event{Seq: 3, Type: protocol.EventInfo}); stalled {
		t.Fatal("Enqueue after Drain must be a no-op")
	}
}

// TestSubscriberDrainTimesOutOnStuckPeer verifies Drain returns within its
// timeout when the peer never reads, so session teardown cannot hang.
func TestSubscriberDrainTimesOutOnStuckPeer(t *testing.T) {
	t.Parallel()
	serverSide, clientSide := net.Pipe()
	t.Cleanup(func() {
		_ = serverSide.Close()
		_ = clientSide.Close()
	})

	conn := jsonrpc.New(serverSide)
	sub := newSubscriber(1, "sess-1", conn, 16, 0, nil)
	sub.Enqueue(protocol.Event{Seq: 1, Type: protocol.EventSessionClosed})

	start := time.Now()
	sub.Drain(100 * time.Millisecond)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Drain took %v with a stuck peer, want about 100ms", elapsed)
	}
}
