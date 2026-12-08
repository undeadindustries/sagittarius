package bridge

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// ChangesList returns the pending agent file changes and turn summaries for a
// session via the daemon.
func (s *Service) ChangesList(ctx context.Context, in protocol.ChangesListParams) (*protocol.ChangesListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ChangesList(ctx, in)
}

// ChangesDiff returns structured hunks for one file in a session or turn view
// via the daemon.
func (s *Service) ChangesDiff(ctx context.Context, in protocol.ChangesDiffParams) (*protocol.ChangesDiffResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ChangesDiff(ctx, in)
}

// ChangesReject reverts selected hunks or a whole pending file via the daemon.
func (s *Service) ChangesReject(ctx context.Context, in protocol.ChangesRejectParams) (*protocol.ChangesRejectResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ChangesReject(ctx, in)
}

// ChangesRejectTurn reverts every file modified in a turn via the daemon.
func (s *Service) ChangesRejectTurn(ctx context.Context, in protocol.ChangesRejectTurnParams) (*protocol.ChangesRejectTurnResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ChangesRejectTurn(ctx, in)
}

// ChangesAccept marks selected hunks, one file, or all pending files as
// reviewed without touching disk via the daemon.
func (s *Service) ChangesAccept(ctx context.Context, in protocol.ChangesAcceptParams) (*protocol.ChangesAcceptResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ChangesAccept(ctx, in)
}

// ChangesUndo undoes a recent reject batch via the daemon when the snapshot
// stack top matches in.ExpectSeq.
func (s *Service) ChangesUndo(ctx context.Context, in protocol.ChangesUndoParams) (*protocol.ChangesUndoResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ChangesUndo(ctx, in)
}
