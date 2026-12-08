package bridge

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TerminalCreate starts a new interactive PTY inside in.Ref via the daemon.
func (s *Service) TerminalCreate(ctx context.Context, in protocol.TerminalCreateParams) (*protocol.TerminalCreateResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalCreate(ctx, in)
}

// TerminalList lists active and recently exited terminals for in.Ref via the daemon.
func (s *Service) TerminalList(ctx context.Context, in protocol.TerminalListParams) (*protocol.TerminalListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalList(ctx, in)
}

// TerminalAttach subscribes the bridge connection to live terminal output and
// returns buffered scrollback replay via the daemon.
func (s *Service) TerminalAttach(ctx context.Context, in protocol.TerminalAttachParams) (*protocol.TerminalAttachResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalAttach(ctx, in)
}

// TerminalDetach unsubscribes the bridge connection from a terminal's live stream.
func (s *Service) TerminalDetach(ctx context.Context, in protocol.TerminalIDParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalDetach(ctx, in)
}

// TerminalWrite forwards raw stdin bytes (base64 JSON) to a live PTY via the daemon.
func (s *Service) TerminalWrite(ctx context.Context, in protocol.TerminalWriteParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalWrite(ctx, in)
}

// TerminalResize updates a live PTY's grid dimensions via the daemon.
func (s *Service) TerminalResize(ctx context.Context, in protocol.TerminalResizeParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalResize(ctx, in)
}

// TerminalRename updates a terminal's display label via the daemon.
func (s *Service) TerminalRename(ctx context.Context, in protocol.TerminalRenameParams) (*protocol.TerminalInfo, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalRename(ctx, in)
}

// TerminalAck credits consumed output bytes back to the daemon flow-control window.
func (s *Service) TerminalAck(ctx context.Context, in protocol.TerminalAckParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalAck(ctx, in)
}

// TerminalKill terminates a terminal's process group and removes it via the daemon.
func (s *Service) TerminalKill(ctx context.Context, in protocol.TerminalIDParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.TerminalKill(ctx, in)
}
