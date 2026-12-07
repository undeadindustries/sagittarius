package bridge

import (
	"context"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// DialFuncForTest mirrors dialFunc for external tests.
type DialFuncForTest = func(ctx context.Context, opts client.DialOptions) (*client.Client, *protocol.InitializeResult, error)

// SetDialForTest replaces the daemon dialer and clock.
func (s *Service) SetDialForTest(dial DialFuncForTest, now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dial = dial
	if now != nil {
		s.now = now
	}
}

// EnsureClientForTest exposes ensureClient.
func (s *Service) EnsureClientForTest(ctx context.Context) (*client.Client, error) {
	cli, _, err := s.ensureClient(ctx)
	return cli, err
}

// AttachClientForTest injects a pre-connected Protocol v2 client for unit tests.
func (s *Service) AttachClientForTest(cli *client.Client, initRes protocol.InitializeResult) {
	s.mu.Lock()
	stale, staleUnsub := s.detachClientLocked()
	cp := initRes
	s.installClientLocked(cli, &cp)
	s.mu.Unlock()
	closeDetachedClient(stale, staleUnsub)
}
