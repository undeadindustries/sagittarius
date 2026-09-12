package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"

	"github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
)

// Run exercises a scripted server and client over net.Pipe.
func Run() error {
	c, s := net.Pipe()
	defer func() { _ = c.Close(); _ = s.Close() }()

	srv := jsonrpc.New(s)
	srv.Handle(protocol.MethodInitialize, func(_ context.Context, _ json.RawMessage) (any, error) {
		return protocol.InitializeResult{
			ProtocolVersion: protocol.ProtocolVersion,
			ServerInfo:      protocol.ImplementationInfo{Name: "conformance", Version: "1"},
			Capabilities: protocol.Capabilities{
				Prompt:  protocol.PromptCapabilities{Image: true},
				Session: protocol.SessionCapabilities{Resume: true, List: true},
			},
		}, nil
	})
	srv.Handle(protocol.MethodSessionNew, func(_ context.Context, _ json.RawMessage) (any, error) {
		return protocol.SessionHandle{SessionID: "conformance", Root: "/tmp", Mode: "agent"}, nil
	})
	srv.Handle(protocol.MethodSessionPrompt, func(_ context.Context, _ json.RawMessage) (any, error) {
		_ = srv.Notify(context.Background(), protocol.NotifySessionUpdate, protocol.Update{
			Type: protocol.UpdateText, Text: "hello", SessionID: "conformance",
		})
		_ = srv.Notify(context.Background(), protocol.NotifySessionUpdate, protocol.Update{
			Type: protocol.UpdateDone, SessionID: "conformance",
		})
		return map[string]string{"stopReason": "end_turn"}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = srv.Serve(ctx) }()

	cli := client.New(c)
	go func() { _ = cli.Serve(ctx) }()

	got, err := cli.Initialize(ctx, protocol.ImplementationInfo{Name: "conformance-client", Version: "1"})
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if got.ProtocolVersion != protocol.ProtocolVersion {
		return fmt.Errorf("protocolVersion = %d, want %d", got.ProtocolVersion, protocol.ProtocolVersion)
	}
	h, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: "/tmp"})
	if err != nil {
		return fmt.Errorf("session/new: %w", err)
	}
	if h.SessionID != "conformance" {
		return fmt.Errorf("session id = %q", h.SessionID)
	}
	if err := cli.Prompt(ctx, h.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hi"}}); err != nil {
		return fmt.Errorf("prompt: %w", err)
	}
	return nil
}
