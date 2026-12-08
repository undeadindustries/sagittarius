package client

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// ChangesList returns the pending agent file changes and turn summaries for a
// session.
func (c *Client) ChangesList(ctx context.Context, in protocol.ChangesListParams) (*protocol.ChangesListResult, error) {
	var out protocol.ChangesListResult
	if err := c.conn.Call(ctx, protocol.MethodChangesList, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChangesDiff returns structured hunks and content hashes for one file in a
// session or turn view.
func (c *Client) ChangesDiff(ctx context.Context, in protocol.ChangesDiffParams) (*protocol.ChangesDiffResult, error) {
	var out protocol.ChangesDiffResult
	if err := c.conn.Call(ctx, protocol.MethodChangesDiff, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChangesReject reverts selected hunks (or the full pending file when HunkIDs
// is empty) for in.Path.
func (c *Client) ChangesReject(ctx context.Context, in protocol.ChangesRejectParams) (*protocol.ChangesRejectResult, error) {
	var out protocol.ChangesRejectResult
	if err := c.conn.Call(ctx, protocol.MethodChangesReject, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChangesRejectTurn reverts all files modified in in.Turn back to their
// pre-turn state.
func (c *Client) ChangesRejectTurn(ctx context.Context, in protocol.ChangesRejectTurnParams) (*protocol.ChangesRejectTurnResult, error) {
	var out protocol.ChangesRejectTurnResult
	if err := c.conn.Call(ctx, protocol.MethodChangesRejectTurn, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChangesAccept marks selected hunks, one file, or all pending files as
// reviewed without touching disk.
func (c *Client) ChangesAccept(ctx context.Context, in protocol.ChangesAcceptParams) (*protocol.ChangesAcceptResult, error) {
	var out protocol.ChangesAcceptResult
	if err := c.conn.Call(ctx, protocol.MethodChangesAccept, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChangesUndo undoes a recent reject batch when the snapshot stack top matches
// in.ExpectSeq.
func (c *Client) ChangesUndo(ctx context.Context, in protocol.ChangesUndoParams) (*protocol.ChangesUndoResult, error) {
	var out protocol.ChangesUndoResult
	if err := c.conn.Call(ctx, protocol.MethodChangesUndo, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
