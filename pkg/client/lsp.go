package client

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// LSPStart starts (or reuses) the editor language server for in.LanguageID
// inside in.Ref. A result with Available false is a normal outcome (server
// not installed, language unsupported, or disabled), not an error.
func (c *Client) LSPStart(ctx context.Context, in protocol.LSPStartParams) (*protocol.LSPStartResult, error) {
	var out protocol.LSPStartResult
	if err := c.conn.Call(ctx, protocol.MethodLSPStart, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LSPSend relays one raw LSP JSON-RPC message to an editor language server.
// The call returns once the daemon has filtered and queued the message; LSP
// responses arrive later as lsp_message events. Callers must await each call
// before issuing the next one because the daemon handles requests
// concurrently and cannot otherwise preserve LSP message order.
func (c *Client) LSPSend(ctx context.Context, in protocol.LSPSendParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodLSPSend, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LSPStop stops an editor language server owned by this connection.
func (c *Client) LSPStop(ctx context.Context, in protocol.LSPStopParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodLSPStop, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
