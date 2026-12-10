package jsonrpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestConnBidirectionalCallNotifyAndOversizedFrameRecovery(t *testing.T) {
	t.Parallel()

	c1, c2 := net.Pipe()
	server := jsonrpc.New(c1, jsonrpc.WithMaxFrameBytes(512), jsonrpc.WithMaxConcurrentHandlers(4))
	client := jsonrpc.New(c2, jsonrpc.WithMaxFrameBytes(4096))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	notified := make(chan string, 1)
	client.Handle("ping_client", func(_ context.Context, params json.RawMessage) (any, error) {
		return map[string]string{"pong": string(params)}, nil
	})
	server.Handle("note", func(_ context.Context, params json.RawMessage) (any, error) {
		var s string
		_ = json.Unmarshal(params, &s)
		notified <- s
		return nil, nil
	})
	server.Handle("echo", func(hctx context.Context, params json.RawMessage) (any, error) {
		var callback map[string]string
		if err := server.Call(hctx, "ping_client", "from-server", &callback); err != nil {
			return nil, err
		}
		var in map[string]string
		_ = json.Unmarshal(params, &in)
		return map[string]string{"msg": in["msg"], "cb": callback["pong"]}, nil
	})

	go func() { _ = server.Serve(ctx) }()
	go func() { _ = client.Serve(ctx) }()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})

	// 1. Oversized frame (>512B on server) must return ErrFrameTooLarge AND keep
	// the connection alive for subsequent valid calls.
	var ignored any
	err := client.Call(ctx, "echo", map[string]string{"msg": strings.Repeat("x", 900)}, &ignored)
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.ErrFrameTooLarge {
		t.Fatalf("oversized Call error = %v, want RPCError code %d", err, jsonrpc.ErrFrameTooLarge)
	}

	// 2. Subsequent normal Call and re-entrant server->client Call succeed.
	var got map[string]string
	if err := client.Call(ctx, "echo", map[string]string{"msg": "hello"}, &got); err != nil {
		t.Fatalf("Call(echo) after oversized frame failed: %v", err)
	}
	if got["msg"] != "hello" || !strings.Contains(got["cb"], "from-server") {
		t.Fatalf("echo reply = %+v", got)
	}

	// 3. Notifications deliver cleanly.
	if err := client.Notify(ctx, "note", "ping-note"); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	select {
	case v := <-notified:
		if v != "ping-note" {
			t.Fatalf("notification = %q, want ping-note", v)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for notification")
	}

	// 4. Marshal failure on unserializable params surfaces an error instead of
	// silently sending null.
	if err := client.Notify(ctx, "note", make(chan int)); err == nil {
		t.Fatal("Notify(chan int) succeeded, want marshal error")
	}

	_ = client.Close()
	if err := server.Close(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Close: %v", err)
	}
}

func TestConnOversizedOutboundResponseReturnsErrorInsteadOfHanging(t *testing.T) {
	t.Parallel()
	c1, c2 := net.Pipe()
	server := jsonrpc.New(c1, jsonrpc.WithMaxFrameBytes(512))
	client := jsonrpc.New(c2, jsonrpc.WithMaxFrameBytes(512))

	server.Handle("big", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]string{"payload": strings.Repeat("x", 1024)}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { _ = server.Serve(ctx) }()
	go func() { _ = client.Serve(ctx) }()

	var out map[string]string
	err := client.Call(ctx, "big", nil, &out)
	if err == nil {
		t.Fatal("expected ErrFrameTooLarge, got nil")
	}
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.ErrFrameTooLarge {
		t.Fatalf("expected RPCError ErrFrameTooLarge, got %T: %v", err, err)
	}
	_ = client.Close()
	_ = server.Close()
}

func TestConnCancelRequestPropagatesToHandler(t *testing.T) {
	t.Parallel()
	c1, c2 := net.Pipe()
	server := jsonrpc.New(c1)
	client := jsonrpc.New(c2)

	started := make(chan struct{})
	handlerCancelled := make(chan struct{})
	server.Handle("slow", func(ctx context.Context, _ json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		close(handlerCancelled)
		return nil, ctx.Err()
	})

	serveCtx, serveCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer serveCancel()
	go func() { _ = server.Serve(serveCtx) }()
	go func() { _ = client.Serve(serveCtx) }()

	callCtx, callCancel := context.WithCancel(serveCtx)
	callErrCh := make(chan error, 1)
	go func() {
		callErrCh <- client.Call(callCtx, "slow", nil, nil)
	}()

	select {
	case <-started:
	case <-serveCtx.Done():
		t.Fatal("timed out waiting for slow handler to start")
	}

	callCancel()

	select {
	case err := <-callErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Call err = %v, want context.Canceled", err)
		}
	case <-serveCtx.Done():
		t.Fatal("timed out waiting for Call to return")
	}

	select {
	case <-handlerCancelled:
	case <-serveCtx.Done():
		t.Fatal("timed out waiting for $/cancelRequest to cancel server handler")
	}

	_ = client.Close()
	_ = server.Close()
}
