package toolhost

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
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

// TestServerProcWrite_DoesNotBlockAckOrOtherNotifications verifies that
// flooding stdin of a PTY process that is not draining input never blocks
// jsonrpc.Conn's single FIFO notifyCh worker, so both host/proc.ack credit
// replenishment (>1 MiB output) and other host/proc.write notifications on the
// same Server continue flowing without deadlocking.
func TestServerProcWrite_DoesNotBlockAckOrOtherNotifications(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX PTY/sh deadlock regression test")
	}
	t.Parallel()

	wsRoot := t.TempDir()
	srv, err := NewServer(ServerOptions{
		Root:        wsRoot,
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	clientPipe, serverPipe := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ctx, serverPipe)
		_ = serverPipe.Close()
	}()

	rh, err := Connect(ctx, clientPipe, RemoteOptions{
		HostID: "pty-deadlock-test",
		Policy: protocol.HostPolicy{BoundaryEnforced: true},
	})
	if err != nil {
		cancel()
		_ = clientPipe.Close()
		<-serveDone
		_ = srv.Close()
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = rh.Close()
		cancel()
		_ = clientPipe.Close()
		<-serveDone
		_ = srv.Close()
	})

	// Proc 1: PTY process that never drains stdin (and disables echo so its
	// kernel PTY input buffer fills immediately on write).
	wedged, err := rh.StartPTY(ctx, tools.ProcessSpec{
		Path: "sh",
		Args: []string{"-c", "stty -echo 2>/dev/null || true; echo READY; exec sleep 30"},
		Dir:  wsRoot,
		Rows: 24,
		Cols: 80,
	})
	if err != nil {
		t.Fatalf("StartPTY wedged: %v", err)
	}
	defer func() {
		_ = wedged.KillGroup()
		_ = wedged.Close()
	}()
	readyBuf := make([]byte, 64)
	if _, rErr := wedged.Read(readyBuf); rErr != nil {
		t.Fatalf("read wedged READY: %v", rErr)
	}

	// Flood wedged's stdin well past the kernel PTY input buffer (~1-4 KiB).
	chunk := bytes.Repeat([]byte("A"), 4096)
	for range 32 {
		if _, wErr := wedged.Write(chunk); wErr != nil {
			t.Fatalf("wedged.Write: %v", wErr)
		}
	}

	// Proc 2: interactive PTY on the same Server that both emits >1.2 MiB
	// (exceeding the 1 MiB credit window, requiring host/proc.ack) and then
	// reads a line from stdin (delivered via Notify host/proc.write).
	const marker = "PING_AFTER_FLOOD_98765"
	burstScript := `dd if=/dev/zero bs=4096 count=320 2>/dev/null | tr '\000' 'X'; echo ""; read line; echo "GOT:$line"`
	active, err := rh.StartPTY(ctx, tools.ProcessSpec{
		Path: "sh",
		Args: []string{"-c", burstScript},
		Dir:  wsRoot,
		Rows: 24,
		Cols: 80,
	})
	if err != nil {
		t.Fatalf("StartPTY active: %v", err)
	}
	defer func() { _ = active.Close() }()

	if _, wErr := active.Write([]byte(marker + "\n")); wErr != nil {
		t.Fatalf("active.Write: %v", wErr)
	}

	done := make(chan struct{})
	var (
		out     bytes.Buffer
		waitErr error
	)
	go func() {
		defer close(done)
		_, _ = io.Copy(&out, active)
		waitErr = active.Wait()
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = active.KillGroup()
		t.Fatalf("deadlock: active PTY did not finish while wedged PTY stdin was full (read %d bytes)", out.Len())
	}
	if waitErr != nil {
		t.Fatalf("active.Wait: %v", waitErr)
	}
	if out.Len() < protocol.ToolHostStreamCreditBytes {
		t.Fatalf("active output len = %d, want >= %d (credit window replenishment)", out.Len(), protocol.ToolHostStreamCreditBytes)
	}
	if !strings.Contains(out.String(), "GOT:"+marker) {
		t.Fatalf("active PTY output missing echoed stdin marker %q (notifyCh was blocked)", marker)
	}
}
