package daemon

import (
	"bufio"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type notifyWireEnvelope struct {
	Method string         `json:"method"`
	Params protocol.Event `json:"params"`
}

func collectSubscriberEvents(t *testing.T, clientSide net.Conn, count int) []protocol.Event {
	t.Helper()
	ch := make(chan protocol.Event, count)
	errCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(clientSide)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for range count {
			if !sc.Scan() {
				if err := sc.Err(); err != nil {
					errCh <- err
				}
				return
			}
			var env notifyWireEnvelope
			if err := json.Unmarshal(sc.Bytes(), &env); err != nil {
				errCh <- err
				return
			}
			ch <- env.Params
		}
	}()

	got := make([]protocol.Event, 0, count)
	deadline := time.After(5 * time.Second)
	for len(got) < count {
		select {
		case err := <-errCh:
			t.Fatalf("read subscriber wire event: %v", err)
		case ev := <-ch:
			got = append(got, ev)
		case <-deadline:
			t.Fatalf("timed out after receiving %d of %d events", len(got), count)
		}
	}
	return got
}

func TestManagedSessionConcurrentEmitDeliversStrictlyIncreasingSeq(t *testing.T) {
	t.Parallel()
	const (
		goroutines      = 16
		eventsPerWorker = 64
		totalEvents     = goroutines * eventsPerWorker
	)

	serverSide, clientSide := net.Pipe()
	t.Cleanup(func() {
		_ = serverSide.Close()
		_ = clientSide.Close()
	})

	ms := &managedSession{
		id:             "sess-order",
		ring:           newEventRing(totalEvents+64, defaultRingMaxBytes),
		subs:           make(map[uint64]*subscriber),
		connSubs:       make(map[*jsonrpc.Conn]uint64),
		subQueueCap:    totalEvents + 64,
		coalesceWindow: 0,
		orphanGrace:    time.Minute,
	}

	conn := jsonrpc.New(serverSide)
	sub := newSubscriber(1, ms.id, conn, ms.subQueueCap, 0, nil)
	t.Cleanup(sub.Close)
	ms.subs[1] = sub
	ms.connSubs[conn] = 1

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range eventsPerWorker {
				ms.emit(protocol.Event{
					Type: protocol.EventInfo,
					Text: "tick",
				})
			}
		}()
	}
	close(start)

	events := collectSubscriberEvents(t, clientSide, totalEvents)
	wg.Wait()

	var prev uint64
	for i, ev := range events {
		if ev.Seq != prev+1 {
			t.Fatalf("event[%d] seq = %d, want %d (out-of-order or dropped delivery)", i, ev.Seq, prev+1)
		}
		prev = ev.Seq
	}
}

func TestProxiedRemoteSessionConcurrentEmitLocalDeliversStrictlyIncreasingSeq(t *testing.T) {
	t.Parallel()
	const (
		goroutines      = 16
		eventsPerWorker = 64
		totalEvents     = goroutines * eventsPerWorker
	)

	serverSide, clientSide := net.Pipe()
	t.Cleanup(func() {
		_ = serverSide.Close()
		_ = clientSide.Close()
	})

	ps := &proxiedRemoteSession{
		id:             "remote-sess-order",
		ring:           newEventRing(totalEvents+64, defaultRingMaxBytes),
		subs:           make(map[uint64]*subscriber),
		connSubs:       make(map[*jsonrpc.Conn]uint64),
		pending:        make(map[string]protocol.InteractionPayload),
		subQueueCap:    totalEvents + 64,
		coalesceWindow: 0,
		orphanGrace:    time.Minute,
	}

	conn := jsonrpc.New(serverSide)
	attachRes := ps.Attach(conn, 0)
	if attachRes.ResyncRequired {
		t.Fatal("unexpected ResyncRequired on fresh remote ring")
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := range goroutines {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := range eventsPerWorker {
				if (worker+i)%2 == 0 {
					ps.onRemoteEvent(protocol.Event{
						Seq:  uint64(worker*eventsPerWorker + i + 1),
						Type: protocol.EventInfo,
						Text: "remote-tick",
					})
				} else {
					ps.emitLocal(protocol.Event{
						Type: protocol.EventInfo,
						Text: "local-tick",
					})
				}
			}
		}(w)
	}
	close(start)

	events := collectSubscriberEvents(t, clientSide, totalEvents)
	wg.Wait()

	var prev uint64
	for i, ev := range events {
		if ev.Seq != prev+1 {
			t.Fatalf("event[%d] seq = %d, want %d (out-of-order or dropped delivery)", i, ev.Seq, prev+1)
		}
		prev = ev.Seq
	}
}
