package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	defaultRingMaxEvents    = 4096
	defaultRingMaxBytes     = 8 * 1024 * 1024
	defaultSubscriberQueue  = 256
	defaultCoalesceWindow   = 50 * time.Millisecond
	defaultCoalesceMaxBytes = 4 * 1024
	estimatedEventOverheadB = 128
)

type sizedEvent struct {
	ev   protocol.Event
	size int
}

// eventRing assigns monotonic per-session sequence numbers and retains a
// bounded history for reconnect replay.
type eventRing struct {
	mu        sync.Mutex
	maxEvents int
	maxBytes  int
	totalB    int
	headSeq   uint64
	items     []sizedEvent
}

func newEventRing(maxEvents, maxBytes int) *eventRing {
	if maxEvents <= 0 {
		maxEvents = defaultRingMaxEvents
	}
	if maxBytes <= 0 {
		maxBytes = defaultRingMaxBytes
	}
	return &eventRing{
		maxEvents: maxEvents,
		maxBytes:  maxBytes,
	}
}

func estimateEventBytes(ev protocol.Event) int {
	n := estimatedEventOverheadB + len(ev.Text) + len(ev.Diff) + len(ev.ToolName)
	if ev.Interaction != nil {
		n += len(ev.Interaction.Text) + len(ev.Interaction.Diff) + len(ev.Interaction.Question)
	}
	return n
}

func (r *eventRing) Append(ev protocol.Event) protocol.Event {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.headSeq++
	ev.Seq = r.headSeq
	sz := estimateEventBytes(ev)
	r.items = append(r.items, sizedEvent{ev: ev, size: sz})
	r.totalB += sz

	for len(r.items) > 1 && (len(r.items) > r.maxEvents || r.totalB > r.maxBytes) {
		r.totalB -= r.items[0].size
		r.items[0] = sizedEvent{}
		r.items = r.items[1:]
	}
	return ev
}

func (r *eventRing) LatestSeq() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.headSeq
}

// ReplayAfter returns buffered events strictly after afterSeq, or
// resyncRequired=true when afterSeq+1 has already been evicted from the ring.
func (r *eventRing) ReplayAfter(afterSeq uint64) (events []protocol.Event, latestSeq uint64, resyncRequired bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	latestSeq = r.headSeq
	if r.headSeq == 0 || afterSeq >= r.headSeq {
		return nil, latestSeq, false
	}
	if len(r.items) == 0 {
		return nil, latestSeq, true
	}
	oldestSeq := r.items[0].ev.Seq
	if afterSeq+1 < oldestSeq {
		return nil, latestSeq, true
	}
	out := make([]protocol.Event, 0, int(r.headSeq-afterSeq))
	for _, it := range r.items {
		if it.ev.Seq > afterSeq {
			out = append(out, it.ev)
		}
	}
	return out, latestSeq, false
}

func isCoalescableDelta(t string) bool {
	return t == protocol.EventText || t == protocol.EventReasoning
}

// subscriber owns an asynchronous, non-blocking outbound event queue for one
// attached JSON-RPC connection on one session, coalescing text/reasoning deltas
// below 4 KiB and emitting resync_required on sustained backpressure overflow.
type subscriber struct {
	id             uint64
	sessionID      string
	conn           *jsonrpc.Conn
	maxQueue       int
	coalesceWindow time.Duration
	onStalled      func(subID uint64)

	mu       sync.Mutex
	queue    []protocol.Event
	stalled  bool
	closed   bool
	draining bool
	wake     chan struct{}
	stopCh   chan struct{}
	doneCh   chan struct{}
}

func newSubscriber(id uint64, sessionID string, conn *jsonrpc.Conn, maxQueue int, coalesceWindow time.Duration, onStalled func(uint64)) *subscriber {
	if maxQueue <= 0 {
		maxQueue = defaultSubscriberQueue
	}
	if coalesceWindow < 0 {
		coalesceWindow = 0
	}
	s := &subscriber{
		id:             id,
		sessionID:      sessionID,
		conn:           conn,
		maxQueue:       maxQueue,
		coalesceWindow: coalesceWindow,
		onStalled:      onStalled,
		wake:           make(chan struct{}, 1),
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
	}
	go s.pump()
	return s
}

func (s *subscriber) Enqueue(ev protocol.Event) (stalledNow bool) {
	s.mu.Lock()
	if s.closed || s.stalled || s.draining {
		s.mu.Unlock()
		return false
	}

	// Coalesce consecutive text or reasoning deltas within the same turn up to
	// defaultCoalesceMaxBytes (< 8 KB JSON payload budget).
	if n := len(s.queue); n > 0 && isCoalescableDelta(ev.Type) {
		tail := &s.queue[n-1]
		if tail.Type == ev.Type && tail.TurnID == ev.TurnID && len(tail.Text)+len(ev.Text) <= defaultCoalesceMaxBytes {
			tail.Text += ev.Text
			tail.Seq = ev.Seq
			s.signalWakeLocked()
			s.mu.Unlock()
			return false
		}
	}

	if len(s.queue) >= s.maxQueue {
		s.stalled = true
		s.queue = []protocol.Event{{
			SessionID: s.sessionID,
			Seq:       ev.Seq,
			Type:      protocol.EventResyncRequired,
			Text:      "subscriber fell behind live stream; call session/snapshot to resynchronize",
		}}
		s.signalWakeLocked()
		s.mu.Unlock()
		if s.onStalled != nil {
			go s.onStalled(s.id)
		}
		return true
	}

	s.queue = append(s.queue, ev)
	s.signalWakeLocked()
	s.mu.Unlock()
	return false
}

func (s *subscriber) SeedReplay(events []protocol.Event) {
	if len(events) == 0 {
		return
	}
	s.mu.Lock()
	if !s.closed && !s.stalled {
		s.queue = append(s.queue, events...)
		s.signalWakeLocked()
	}
	s.mu.Unlock()
}

func (s *subscriber) signalWakeLocked() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *subscriber) Close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.stopCh)
	}
	s.mu.Unlock()
}

// Drain stops accepting events and waits up to timeout for the pump to deliver
// what is already queued before closing. Session teardown uses it so the final
// session_closed event reaches clients instead of racing subscriber shutdown.
func (s *subscriber) Drain(timeout time.Duration) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.draining = true
	s.signalWakeLocked()
	s.mu.Unlock()

	timer := time.NewTimer(timeout)
	select {
	case <-s.doneCh:
	case <-timer.C:
	}
	timer.Stop()
	s.Close()
}

func (s *subscriber) pump() {
	defer close(s.doneCh)
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.wake:
		}

		for {
			s.mu.Lock()
			if s.closed || len(s.queue) == 0 {
				exit := s.closed || s.draining
				s.mu.Unlock()
				if exit {
					return
				}
				break
			}
			head := s.queue[0]
			needDelay := s.coalesceWindow > 0 &&
				len(s.queue) == 1 &&
				isCoalescableDelta(head.Type) &&
				len(head.Text) < defaultCoalesceMaxBytes &&
				!s.stalled &&
				!s.draining
			s.mu.Unlock()

			if needDelay {
				timer := time.NewTimer(s.coalesceWindow)
				select {
				case <-s.stopCh:
					timer.Stop()
					return
				case <-timer.C:
				}
			}

			s.mu.Lock()
			if s.closed || len(s.queue) == 0 {
				exit := s.closed || s.draining
				s.mu.Unlock()
				if exit {
					return
				}
				break
			}
			ev := s.queue[0]
			s.queue[0] = protocol.Event{}
			s.queue = s.queue[1:]
			if len(s.queue) == 0 {
				s.queue = s.queue[:0]
			}
			isResync := ev.Type == protocol.EventResyncRequired
			s.mu.Unlock()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := s.conn.Notify(ctx, protocol.NotifyEvent, ev)
			cancel()
			if err != nil || isResync {
				return
			}
		}
	}
}
