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

// FSGitDiff returns read-only structured worktree diffs (plus untracked files
// when Staged is false) for the target workspace.
func (c *Client) FSGitDiff(ctx context.Context, in protocol.FSGitDiffParams) (*protocol.FSGitDiffResult, error) {
	var out protocol.FSGitDiffResult
	if err := c.conn.Call(ctx, protocol.MethodFSGitDiff, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSGitBranches returns the repository's current checkout state and available
// local and remote-tracking branches for in.Ref.
func (c *Client) FSGitBranches(ctx context.Context, in protocol.FSGitBranchesParams) (*protocol.FSGitBranchesResult, error) {
	var out protocol.FSGitBranchesResult
	if err := c.conn.Call(ctx, protocol.MethodFSGitBranches, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSGitCheckout switches or creates a Git branch in in.Ref without force.
func (c *Client) FSGitCheckout(ctx context.Context, in protocol.FSGitCheckoutParams) (*protocol.FSGitCheckoutResult, error) {
	var out protocol.FSGitCheckoutResult
	if err := c.conn.Call(ctx, protocol.MethodFSGitCheckout, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSCreate creates a new empty file or directory at in.Path.
func (c *Client) FSCreate(ctx context.Context, in protocol.FSCreateParams) (*protocol.FSCreateResult, error) {
	var out protocol.FSCreateResult
	if err := c.conn.Call(ctx, protocol.MethodFSCreate, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSWrite atomically writes UTF-8 text to in.Path with optional IfHash concurrency check.
func (c *Client) FSWrite(ctx context.Context, in protocol.FSWriteParams) (*protocol.FSWriteResult, error) {
	var out protocol.FSWriteResult
	if err := c.conn.Call(ctx, protocol.MethodFSWrite, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSWriteBegin starts a staged chunked upload to in.Path inside in.Ref.
func (c *Client) FSWriteBegin(ctx context.Context, in protocol.FSWriteBeginParams) (*protocol.FSWriteBeginResult, error) {
	var out protocol.FSWriteBeginResult
	if err := c.conn.Call(ctx, protocol.MethodFSWriteBegin, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSWriteChunk appends one sequential byte chunk to an open staged upload.
func (c *Client) FSWriteChunk(ctx context.Context, in protocol.FSWriteChunkParams) error {
	var out protocol.OKResult
	return c.conn.Call(ctx, protocol.MethodFSWriteChunk, in, &out)
}

// FSWriteCommit fsyncs and atomically renames a staged upload into place.
func (c *Client) FSWriteCommit(ctx context.Context, in protocol.FSWriteCommitParams) (*protocol.FSWriteCommitResult, error) {
	var out protocol.FSWriteCommitResult
	if err := c.conn.Call(ctx, protocol.MethodFSWriteCommit, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSWriteAbort cancels an uncommitted staged upload and deletes its temp file.
func (c *Client) FSWriteAbort(ctx context.Context, in protocol.FSWriteAbortParams) error {
	var out protocol.OKResult
	return c.conn.Call(ctx, protocol.MethodFSWriteAbort, in, &out)
}

// FSRename renames or moves in.From to in.To within the workspace.
func (c *Client) FSRename(ctx context.Context, in protocol.FSRenameParams) (*protocol.FSRenameResult, error) {
	var out protocol.FSRenameResult
	if err := c.conn.Call(ctx, protocol.MethodFSRename, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSCopy recursively duplicates in.From to in.To within the workspace.
func (c *Client) FSCopy(ctx context.Context, in protocol.FSCopyParams) (*protocol.FSCopyResult, error) {
	var out protocol.FSCopyResult
	if err := c.conn.Call(ctx, protocol.MethodFSCopy, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSCopyAcross copies or moves paths between two workspaces on the same host
// without streaming payloads through the client.
func (c *Client) FSCopyAcross(ctx context.Context, in protocol.FSCopyAcrossParams) (*protocol.FSCopyAcrossResult, error) {
	var out protocol.FSCopyAcrossResult
	if err := c.conn.Call(ctx, protocol.MethodFSCopyAcross, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSTrash moves workspace paths into <root>/.sagittarius/trash.
func (c *Client) FSTrash(ctx context.Context, in protocol.FSTrashParams) (*protocol.FSTrashResult, error) {
	var out protocol.FSTrashResult
	if err := c.conn.Call(ctx, protocol.MethodFSTrash, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSRestore restores trashed items back to their original workspace paths.
func (c *Client) FSRestore(ctx context.Context, in protocol.FSRestoreParams) (*protocol.FSRestoreResult, error) {
	var out protocol.FSRestoreResult
	if err := c.conn.Call(ctx, protocol.MethodFSRestore, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSTrashList lists recoverable items in <root>/.sagittarius/trash.
func (c *Client) FSTrashList(ctx context.Context, in protocol.FSTrashListParams) (*protocol.FSTrashListResult, error) {
	var out protocol.FSTrashListResult
	if err := c.conn.Call(ctx, protocol.MethodFSTrashList, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSTrashPurge permanently deletes specific entries from <root>/.sagittarius/trash.
func (c *Client) FSTrashPurge(ctx context.Context, in protocol.FSTrashPurgeParams) (*protocol.FSTrashPurgeResult, error) {
	var out protocol.FSTrashPurgeResult
	if err := c.conn.Call(ctx, protocol.MethodFSTrashPurge, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSWatch registers or updates live filesystem watch targets for in.Ref.
func (c *Client) FSWatch(ctx context.Context, in protocol.FSWatchParams) (*protocol.FSWatchResult, error) {
	var out protocol.FSWatchResult
	if err := c.conn.Call(ctx, protocol.MethodFSWatch, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSUnwatch removes the client's filesystem watch subscription for in.Ref.
func (c *Client) FSUnwatch(ctx context.Context, in protocol.FSUnwatchParams) error {
	var out protocol.OKResult
	return c.conn.Call(ctx, protocol.MethodFSUnwatch, in, &out)
}
