package client

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// FSList lists one page of workspace directory entries at in.Path.
func (c *Client) FSList(ctx context.Context, in protocol.FSListParams) (*protocol.FSListResult, error) {
	var out protocol.FSListResult
	if err := c.conn.Call(ctx, protocol.MethodFSList, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSStat inspects one workspace path and returns its resolved host absolute path.
func (c *Client) FSStat(ctx context.Context, in protocol.FSStatParams) (*protocol.FSStatResult, error) {
	var out protocol.FSStatResult
	if err := c.conn.Call(ctx, protocol.MethodFSStat, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSStatBatch inspects up to protocol.MaxFSStatBatchPaths paths in one round-trip.
func (c *Client) FSStatBatch(ctx context.Context, in protocol.FSStatBatchParams) (*protocol.FSStatBatchResult, error) {
	var out protocol.FSStatBatchResult
	if err := c.conn.Call(ctx, protocol.MethodFSStatBatch, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSRead reads a bounded chunk of a workspace file.
func (c *Client) FSRead(ctx context.Context, in protocol.FSReadParams) (*protocol.FSReadResult, error) {
	var out protocol.FSReadResult
	if err := c.conn.Call(ctx, protocol.MethodFSRead, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSIndex lists non-ignored workspace file paths for Quick Open.
func (c *Client) FSIndex(ctx context.Context, in protocol.FSIndexParams) (*protocol.FSIndexResult, error) {
	var out protocol.FSIndexResult
	if err := c.conn.Call(ctx, protocol.MethodFSIndex, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSGitStatus returns git branch, modified/untracked statuses, and ignored paths.
func (c *Client) FSGitStatus(ctx context.Context, in protocol.FSGitStatusParams) (*protocol.FSGitStatusResult, error) {
	var out protocol.FSGitStatusResult
	if err := c.conn.Call(ctx, protocol.MethodFSGitStatus, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
