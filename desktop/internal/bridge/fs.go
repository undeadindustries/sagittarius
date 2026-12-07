package bridge

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// FsList lists one sorted page of workspace directory entries via the daemon.
func (s *Service) FsList(ctx context.Context, in protocol.FSListParams) (*protocol.FSListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSList(ctx, in)
}

// FsStat inspects one workspace path via the daemon.
func (s *Service) FsStat(ctx context.Context, in protocol.FSStatParams) (*protocol.FSStatResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSStat(ctx, in)
}

// FsStatBatch inspects a batch of workspace paths in one round-trip.
func (s *Service) FsStatBatch(ctx context.Context, in protocol.FSStatBatchParams) (*protocol.FSStatBatchResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSStatBatch(ctx, in)
}

// FsRead reads a bounded slice of a workspace file via the daemon.
func (s *Service) FsRead(ctx context.Context, in protocol.FSReadParams) (*protocol.FSReadResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSRead(ctx, in)
}

// FsIndex lists non-ignored workspace file paths for Quick Open.
func (s *Service) FsIndex(ctx context.Context, in protocol.FSIndexParams) (*protocol.FSIndexResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSIndex(ctx, in)
}

// FsGitStatus returns git branch, modified/untracked entries, and ignored paths.
func (s *Service) FsGitStatus(ctx context.Context, in protocol.FSGitStatusParams) (*protocol.FSGitStatusResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSGitStatus(ctx, in)
}
