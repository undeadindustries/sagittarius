package bridge

import (
	"context"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// LSPStart starts (or reuses) the editor language server for in.LanguageID
// inside in.Ref via the daemon. Server traffic arrives on the shared
// sagittarius:event stream as lsp_message and lsp_exit events.
func (s *Service) LSPStart(ctx context.Context, in protocol.LSPStartParams) (*protocol.LSPStartResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.LSPStart(ctx, in)
}

// LSPSend relays one raw LSP JSON-RPC message to an editor language server via
// the daemon. The frontend must await each call before sending the next so
// LSP message order is preserved.
func (s *Service) LSPSend(ctx context.Context, in protocol.LSPSendParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.LSPSend(ctx, in)
}

// LSPStop stops an editor language server owned by this window's connection.
func (s *Service) LSPStop(ctx context.Context, in protocol.LSPStopParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.LSPStop(ctx, in)
}
