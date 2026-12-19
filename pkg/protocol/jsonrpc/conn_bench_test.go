package jsonrpc_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type discardRWC struct{}

func (discardRWC) Read([]byte) (int, error)    { return 0, io.EOF }
func (discardRWC) Write(p []byte) (int, error) { return len(p), nil }
func (discardRWC) Close() error                { return nil }

func BenchmarkConnNotifyFraming(b *testing.B) {
	conn := jsonrpc.New(discardRWC{})
	ctx := b.Context()
	params := struct {
		SessionID string `json:"sessionId"`
		Kind      string `json:"kind"`
		Text      string `json:"text"`
	}{
		SessionID: "sess-1234567890",
		Kind:      "stream_delta",
		Text:      "The quick brown fox jumps over the lazy dog.",
	}

	b.ReportAllocs()
	for b.Loop() {
		if err := conn.Notify(ctx, "session/event", params); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkConnCallRoundTrip(b *testing.B) {
	c1, c2 := net.Pipe()
	server := jsonrpc.New(c1)
	client := jsonrpc.New(c2)

	type echoReq struct {
		SessionID string `json:"sessionId"`
		Text      string `json:"text"`
	}
	type echoResp struct {
		OK   bool   `json:"ok"`
		Text string `json:"text"`
	}

	server.Handle("echo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var req echoReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return echoResp{OK: true, Text: req.Text}, nil
	})

	ctx := b.Context()
	go func() { _ = server.Serve(ctx) }()
	go func() { _ = client.Serve(ctx) }()
	b.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})

	req := echoReq{SessionID: "sess-1234567890", Text: "hello world"}
	var resp echoResp

	b.ReportAllocs()
	for b.Loop() {
		if err := client.Call(ctx, "echo", req, &resp); err != nil {
			b.Fatal(err)
		}
	}
}
