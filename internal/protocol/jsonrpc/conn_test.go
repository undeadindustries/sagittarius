package jsonrpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestCallAndNotify(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	server := New(a)
	client := New(b)

	server.Handle("echo", func(_ context.Context, params json.RawMessage) (any, error) {
		var in map[string]string
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, err
		}
		return in, nil
	})
	sawNotify := make(chan string, 1)
	server.Handle("ping", func(_ context.Context, params json.RawMessage) (any, error) {
		var in map[string]string
		_ = json.Unmarshal(params, &in)
		sawNotify <- in["n"]
		return nil, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { _ = server.Serve(ctx) }()
	go func() { _ = client.Serve(ctx) }()

	var out map[string]string
	if err := client.Call(ctx, "echo", map[string]string{"n": "hi"}, &out); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if out["n"] != "hi" {
		t.Fatalf("echo = %#v", out)
	}
	if err := client.Notify(ctx, "ping", map[string]string{"n": "x"}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	select {
	case got := <-sawNotify:
		if got != "x" {
			t.Fatalf("notify payload = %q", got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for notify")
	}
}

func TestUnknownMethod(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	server := New(a)
	client := New(b)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { _ = server.Serve(ctx) }()
	go func() { _ = client.Serve(ctx) }()

	err := client.Call(ctx, "nope", nil, nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("err = %v, want RPCError", err)
	}
	if rpcErr.Code != ErrMethodNotFound {
		t.Fatalf("code = %d, want %d", rpcErr.Code, ErrMethodNotFound)
	}
}

func TestCallCancel(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	server := New(a)
	client := New(b)
	server.Handle("block", func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	serveCtx, serveCancel := context.WithCancel(context.Background())
	defer serveCancel()
	go func() { _ = server.Serve(serveCtx) }()
	go func() { _ = client.Serve(serveCtx) }()

	callCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := client.Call(callCtx, "block", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline", err)
	}
}

func TestCallFromHandler(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	server := New(a)
	client := New(b)
	client.Handle("tool/confirm", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]string{"decision": "deny"}, nil
	})
	server.Handle("session/prompt", func(ctx context.Context, _ json.RawMessage) (any, error) {
		var out map[string]string
		if err := server.Call(ctx, "tool/confirm", map[string]string{"id": "1"}, &out); err != nil {
			return nil, err
		}
		return out, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { _ = server.Serve(ctx) }()
	go func() { _ = client.Serve(ctx) }()

	var got map[string]string
	if err := client.Call(ctx, "session/prompt", nil, &got); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if got["decision"] != "deny" {
		t.Fatalf("got %#v", got)
	}
}

func TestServeEOF(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	server := New(a)
	_ = b.Close()
	err := server.Serve(context.Background())
	if !errors.Is(err, io.EOF) {
		t.Fatalf("Serve = %v, want EOF", err)
	}
}
