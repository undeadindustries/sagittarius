package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const brainTermTestWait = 2 * time.Second

// ackRecorder sums compensating TerminalAck credit sent by a brainTermSub.
type ackRecorder struct{ total atomic.Int64 }

func (r *ackRecorder) ack(_ context.Context, n int) { r.total.Add(int64(n)) }

func (r *ackRecorder) waitFor(t *testing.T, want int64) {
	t.Helper()
	deadline := time.Now().Add(brainTermTestWait)
	for time.Now().Before(deadline) {
		if r.total.Load() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("acked bytes = %d, want %d", r.total.Load(), want)
}

// newEventSinkConn returns a jsonrpc.Conn whose notifications are decoded into
// the returned channel, so tests can observe exactly what a client received.
func newEventSinkConn(t *testing.T) (*jsonrpc.Conn, <-chan protocol.Event) {
	t.Helper()
	a, b := net.Pipe()
	events := make(chan protocol.Event, brainTermSubQueueCap+8)
	go func() {
		sc := bufio.NewScanner(b)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			var frame struct {
				Params protocol.Event `json:"params"`
			}
			if err := json.Unmarshal(sc.Bytes(), &frame); err == nil {
				events <- frame.Params
			}
		}
	}()
	c := jsonrpc.New(a)
	t.Cleanup(func() {
		_ = c.Close()
		_ = b.Close()
	})
	return c, events
}

// newUnstartedBrainTermSub builds a subscriber without its pump so a test can
// fill the queue deterministically before deciding when delivery starts.
func newUnstartedBrainTermSub(ctx context.Context, conn *jsonrpc.Conn, ack brainTermAckFunc) *brainTermSub {
	return &brainTermSub{
		conn:   conn,
		root:   "/srv/proj",
		termID: "t1",
		ch:     make(chan protocol.Event, brainTermSubQueueCap),
		stopCh: make(chan struct{}),
		ack:    ack,
		ctx:    ctx,
	}
}

func outputEvent(n int) protocol.Event {
	return protocol.Event{Type: protocol.EventTerminalOutput, TermID: "t1", TermData: make([]byte, n)}
}

func TestBrainTermSubOverflowCreditsDropsAndKeepsExit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const chunk = 100
	const extra = 5
	rec := &ackRecorder{}
	conn, events := newEventSinkConn(t)
	sub := newUnstartedBrainTermSub(ctx, conn, rec.ack)

	for range brainTermSubQueueCap {
		sub.enqueue(outputEvent(chunk))
	}
	for range extra {
		sub.enqueue(outputEvent(chunk)) // queue full: dropped and credited
	}
	code := 0
	sub.enqueue(protocol.Event{Type: protocol.EventTerminalExit, TermID: "t1", ExitCode: &code})
	rec.waitFor(t, extra*chunk)

	sub.closeAfterDrain()
	go sub.pump(ctx)

	outputs := 0
	deadline := time.After(brainTermTestWait)
	for {
		select {
		case ev := <-events:
			switch ev.Type {
			case protocol.EventTerminalOutput:
				outputs++
			case protocol.EventTerminalExit:
				if outputs != brainTermSubQueueCap {
					t.Fatalf("exit delivered after %d outputs, want %d", outputs, brainTermSubQueueCap)
				}
				return
			}
		case <-deadline:
			t.Fatalf("terminal_exit never delivered (outputs=%d)", outputs)
		}
	}
}

func TestBrainTermSubCloseImmediateCreditsUndelivered(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const chunk = 64
	const queued = 10
	rec := &ackRecorder{}
	conn, events := newEventSinkConn(t)
	sub := newUnstartedBrainTermSub(ctx, conn, rec.ack)
	for range queued {
		sub.enqueue(outputEvent(chunk))
	}
	sub.closeImmediate()

	done := make(chan struct{})
	go func() {
		defer close(done)
		sub.pump(ctx)
	}()
	select {
	case <-done:
	case <-time.After(brainTermTestWait):
		t.Fatal("pump did not exit after closeImmediate")
	}
	rec.waitFor(t, queued*chunk)
	select {
	case ev := <-events:
		t.Fatalf("event delivered after closeImmediate: %+v", ev)
	default:
	}
	// Further enqueues after close are ignored and never credited twice.
	sub.enqueue(outputEvent(chunk))
	time.Sleep(20 * time.Millisecond)
	if got := rec.total.Load(); got != queued*chunk {
		t.Fatalf("acked bytes after post-close enqueue = %d, want %d", got, queued*chunk)
	}
}

// TestBrainTermOrphanTimer covers the brain-side orphan grace for brain-remote
// terminals: last owner leaving arms a kill, re-attach cancels it, and a
// remaining owner prevents arming.
func TestBrainTermOrphanTimer(t *testing.T) {
	t.Parallel()
	const grace = 30 * time.Millisecond
	const settle = 150 * time.Millisecond

	tests := []struct {
		name     string
		run      func(s *Server)
		wantKill bool
	}{
		{
			name: "last owner detach kills after grace",
			run: func(s *Server) {
				s.trackConnBrainTerminal("c1", "host1", "/srv/proj", "t1")
				s.detachConnFromAllTerminals(nil, "c1")
			},
			wantKill: true,
		},
		{
			name: "reattach within grace cancels",
			run: func(s *Server) {
				s.trackConnBrainTerminal("c1", "host1", "/srv/proj", "t1")
				s.detachConnFromAllTerminals(nil, "c1")
				s.trackConnBrainTerminal("c2", "host1", "/srv/proj", "t1")
			},
		},
		{
			name: "other owner keeps terminal alive",
			run: func(s *Server) {
				s.trackConnBrainTerminal("c1", "host1", "/srv/proj", "t1")
				s.trackConnBrainTerminal("c2", "host1", "/srv/proj", "t1")
				s.detachConnFromAllTerminals(nil, "c1")
			},
		},
		{
			name: "explicit kill untrack cancels",
			run: func(s *Server) {
				s.trackConnBrainTerminal("c1", "host1", "/srv/proj", "t1")
				s.detachConnFromAllTerminals(nil, "c1")
				s.untrackConnBrainTerminal("c1", "host1", "t1")
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				mu     sync.Mutex
				killed []brainTermOwned
			)
			s := &Server{}
			s.brainOrphans.grace = grace
			s.brainOrphans.expire = func(bt brainTermOwned) {
				mu.Lock()
				killed = append(killed, bt)
				mu.Unlock()
			}
			tc.run(s)
			time.Sleep(settle)

			mu.Lock()
			defer mu.Unlock()
			if got := len(killed) > 0; got != tc.wantKill {
				t.Fatalf("orphan kill fired = %v (%+v), want %v", got, killed, tc.wantKill)
			}
			if tc.wantKill {
				want := brainTermOwned{hostID: "host1", root: "/srv/proj", termID: "t1"}
				if len(killed) != 1 || killed[0] != want {
					t.Fatalf("killed = %+v, want exactly [%+v]", killed, want)
				}
			}
		})
	}
}
