package toolhost

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestRemotePTYWrite_PipelinesAsNotification(t *testing.T) {
	t.Parallel()

	clientPipe, serverPipe := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientConn := jsonrpc.New(clientPipe)
	serverConn := jsonrpc.New(serverPipe)

	gate := make(chan struct{})
	firstArrived := make(chan struct{}, 1)
	var mu sync.Mutex
	var got []string

	serverConn.Handle(protocol.MethodHostProcWrite, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.HostProcWriteParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		mu.Lock()
		isFirst := len(got) == 0
		mu.Unlock()
		if isFirst {
			select {
			case firstArrived <- struct{}{}:
			default:
			}
			<-gate
		}
		mu.Lock()
		got = append(got, string(in.Data))
		mu.Unlock()
		return protocol.OKResult{OK: true}, nil
	})

	clientDone := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		_ = clientConn.Serve(ctx)
	}()
	go func() {
		defer close(serverDone)
		_ = serverConn.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		_ = clientPipe.Close()
		_ = serverPipe.Close()
		<-clientDone
		<-serverDone
	})

	p := &remotePTYProcess{
		host:   &RemoteHost{conn: clientConn},
		procID: "proc-1",
	}

	// First write triggers the server handler, which blocks on gate.
	inputs := []string{"a", "b", "c", "d", "e"}
	if _, err := p.Write([]byte(inputs[0])); err != nil {
		t.Fatalf("Write(%q): %v", inputs[0], err)
	}
	select {
	case <-firstArrived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first write notification")
	}

	// Subsequent writes must return immediately without blocking behind the
	// first write's handler (no per-keystroke RPC round-trip stall).
	doneCh := make(chan error, 1)
	go func() {
		for _, ch := range inputs[1:] {
			if _, err := p.Write([]byte(ch)); err != nil {
				doneCh <- err
				return
			}
		}
		doneCh <- nil
	}()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("pipelined Write failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(gate)
		t.Fatal("subsequent PTY writes blocked on first write reply")
	}

	// Unblock the server and confirm FIFO order was preserved.
	close(gate)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == len(inputs) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, inputs) {
		t.Fatalf("received writes = %v, want %v", got, inputs)
	}
}

func TestRemoteStreamPipe_BatchesAckThreshold(t *testing.T) {
	t.Parallel()

	clientPipe, serverPipe := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientConn := jsonrpc.New(clientPipe)
	serverConn := jsonrpc.New(serverPipe)

	acks := make(chan protocol.HostProcAckParams, 8)
	serverConn.Handle(protocol.MethodHostProcAck, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.HostProcAckParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		acks <- in
		return protocol.OKResult{OK: true}, nil
	})

	clientDone := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		_ = clientConn.Serve(ctx)
	}()
	go func() {
		defer close(serverDone)
		_ = serverConn.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		_ = clientPipe.Close()
		_ = serverPipe.Close()
		<-clientDone
		<-serverDone
	})

	host := &RemoteHost{conn: clientConn}
	pipe := newRemoteStreamPipe(host, "proc-1", "pty")

	// Interactive typing echoes small chunks (1 byte at a time). Reading them
	// to empty must not trigger per-keystroke ACK traffic below ackBatchThreshold.
	const smallChunks = 100
	buf := make([]byte, 16)
	for range smallChunks {
		pipe.push([]byte("x"))
		n, err := pipe.Read(buf)
		if err != nil || n != 1 {
			t.Fatalf("small Read = (%d, %v), want (1, nil)", n, err)
		}
	}
	select {
	case ack := <-acks:
		t.Fatalf("unexpected ACK below threshold: %+v", ack)
	case <-time.After(100 * time.Millisecond):
	}

	// Crossing ackBatchThreshold must emit a single batched ACK covering all
	// accumulated bytes.
	big := make([]byte, ackBatchThreshold)
	pipe.push(big)
	readBuf := make([]byte, ackBatchThreshold)
	readTotal := 0
	for readTotal < ackBatchThreshold {
		n, err := pipe.Read(readBuf[readTotal:])
		if err != nil {
			t.Fatalf("big Read: %v", err)
		}
		readTotal += n
	}

	select {
	case ack := <-acks:
		want := smallChunks + ackBatchThreshold
		if ack.ProcID != "proc-1" || ack.Stream != "pty" || ack.Bytes != want {
			t.Fatalf("got ACK %+v, want proc-1/pty/%d", ack, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for batched ACK at threshold")
	}
}
