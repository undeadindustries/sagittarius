package client

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TerminalCreate starts a new workspace-scoped interactive PTY session.
func (c *Client) TerminalCreate(ctx context.Context, in protocol.TerminalCreateParams) (*protocol.TerminalCreateResult, error) {
	var out protocol.TerminalCreateResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalCreate, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalList lists active and recently exited terminals for a workspace.
func (c *Client) TerminalList(ctx context.Context, in protocol.TerminalListParams) (*protocol.TerminalListResult, error) {
	var out protocol.TerminalListResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalList, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalAttach subscribes the client to live PTY output and returns the
// terminal's buffered scrollback replay.
func (c *Client) TerminalAttach(ctx context.Context, in protocol.TerminalAttachParams) (*protocol.TerminalAttachResult, error) {
	var out protocol.TerminalAttachResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalAttach, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalDetach unsubscribes the client from a terminal's live stream.
func (c *Client) TerminalDetach(ctx context.Context, in protocol.TerminalIDParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalDetach, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalWrite writes raw input bytes to a live PTY.
func (c *Client) TerminalWrite(ctx context.Context, in protocol.TerminalWriteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalWrite, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalResize updates a live PTY's grid size.
func (c *Client) TerminalResize(ctx context.Context, in protocol.TerminalResizeParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalResize, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalRename updates a terminal's display label.
func (c *Client) TerminalRename(ctx context.Context, in protocol.TerminalRenameParams) (*protocol.TerminalInfo, error) {
	var out protocol.TerminalInfo
	if err := c.conn.Call(ctx, protocol.MethodTerminalRename, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalAck credits consumed bytes back to the daemon flow-control window.
func (c *Client) TerminalAck(ctx context.Context, in protocol.TerminalAckParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalAck, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalKill terminates a terminal's process group and removes it.
func (c *Client) TerminalKill(ctx context.Context, in protocol.TerminalIDParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalKill, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TerminalKillClient immediately terminates all terminals owned exclusively by
// the calling connection (called on graceful app quit).
func (c *Client) TerminalKillClient(ctx context.Context) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.conn.Call(ctx, protocol.MethodTerminalKillClient, struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
