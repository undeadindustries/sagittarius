package toolhost

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestLookupOwnerUsername(t *testing.T) {
	t.Parallel()

	if got := LookupOwnerUsername(""); got != "" {
		t.Fatalf("LookupOwnerUsername(empty) = %q, want empty", got)
	}

	ownDir := t.TempDir()
	if got := LookupOwnerUsername(ownDir); got != "" {
		t.Fatalf("LookupOwnerUsername(ownDir) = %q, want empty for current user", got)
	}
	nonExistent := filepath.Join(ownDir, "a", "b", "c")
	if got := LookupOwnerUsername(nonExistent); got != "" {
		t.Fatalf("LookupOwnerUsername(nonExistent under ownDir) = %q, want empty", got)
	}

	if runtime.GOOS == "windows" {
		return
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root; cannot assert non-self owner on /")
	}
	if got := LookupOwnerUsername("/"); got != "root" {
		t.Fatalf("LookupOwnerUsername(/) = %q, want root", got)
	}
}

func TestLocalSudoPoolValidationAndLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	p := NewLocalSudoPool()

	// Validation checks before dialing.
	if _, err := p.Acquire(ctx, "/tmp", "", protocol.HostPolicy{}); err == nil {
		t.Fatal("expected error for empty runAsUser")
	}
	if _, err := p.Acquire(ctx, "/tmp", "-evil;id", protocol.HostPolicy{}); err == nil {
		t.Fatal("expected error for invalid runAsUser")
	}
	if _, err := p.Acquire(ctx, "relative/path", "appuser", protocol.HostPolicy{}); err == nil {
		t.Fatal("expected error for relative workspace root")
	}

	// Deterministic in-process dialer backed by real toolhost.Server over net.Pipe.
	var dialCount atomic.Int32
	p.dialFn = func(ctx context.Context, root, runAsUser string, policy protocol.HostPolicy) (*RemoteHost, io.Closer, error) {
		dialCount.Add(1)
		srv, err := NewServer(ServerOptions{
			Root:        root,
			BaseEnv:     []string{"PATH=/usr/bin:/bin"},
			HostVersion: "test",
		})
		if err != nil {
			return nil, nil, err
		}
		clientConn, serverConn := net.Pipe()
		serveCtx, cancelServe := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Serve(serveCtx, serverConn)
		}()
		rh, err := Connect(ctx, clientConn, RemoteOptions{
			HostID:    "local-sudo:" + runAsUser,
			LocalSudo: true,
			Policy:    policy,
		})
		if err != nil {
			cancelServe()
			_ = clientConn.Close()
			_ = serverConn.Close()
			<-done
			_ = srv.Close()
			return nil, nil, err
		}
		closer := closerFunc(func() error {
			cancelServe()
			_ = serverConn.Close()
			<-done
			return srv.Close()
		})
		return rh, closer, nil
	}

	rootA := t.TempDir()
	rootB := t.TempDir()
	if err := os.WriteFile(filepath.Join(rootA, "hello.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Two acquires for (rootA, "appuser") share one proxy dial.
	l1, err := p.Acquire(ctx, rootA, "appuser", protocol.HostPolicy{BoundaryEnforced: true})
	if err != nil {
		t.Fatalf("Acquire l1: %v", err)
	}
	l2, err := p.Acquire(ctx, rootA, "appuser", protocol.HostPolicy{BoundaryEnforced: true})
	if err != nil {
		t.Fatalf("Acquire l2: %v", err)
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("dialCount = %d, want 1 (shared pool entry)", got)
	}

	data, err := l1.ReadFile(filepath.Join(rootA, "hello.txt"))
	if err != nil || string(data) != "hi" {
		t.Fatalf("ReadFile via LocalSudoLease = (%q, %v), want (hi, nil)", string(data), err)
	}
	info, err := l1.Info(ctx)
	if err != nil {
		t.Fatalf("Info via LocalSudoLease: %v", err)
	}
	if info.IsRemote || info.HostID != "" {
		t.Fatalf("LocalSudoLease.Info() = (IsRemote=%v, HostID=%q), want (false, empty)", info.IsRemote, info.HostID)
	}

	// Different user on same root gets a distinct proxy.
	lOtherUser, err := p.Acquire(ctx, rootA, "www-data", protocol.HostPolicy{BoundaryEnforced: true})
	if err != nil {
		t.Fatalf("Acquire lOtherUser: %v", err)
	}
	// Different root gets a distinct proxy.
	lRootB, err := p.Acquire(ctx, rootB, "appuser", protocol.HostPolicy{BoundaryEnforced: true})
	if err != nil {
		t.Fatalf("Acquire lRootB: %v", err)
	}
	if got := dialCount.Load(); got != 3 {
		t.Fatalf("dialCount = %d, want 3", got)
	}

	// EvictRoot(rootA) closes both rootA entries while leaving rootB live.
	p.EvictRoot(rootA)
	select {
	case <-l1.HostDone():
	default:
		t.Fatal("expected l1 HostDone to close after EvictRoot(rootA)")
	}
	select {
	case <-lOtherUser.HostDone():
	default:
		t.Fatal("expected lOtherUser HostDone to close after EvictRoot(rootA)")
	}
	select {
	case <-lRootB.HostDone():
		t.Fatal("EvictRoot(rootA) must not close unrelated rootB lease")
	default:
	}

	l1.Release()
	l2.Release()
	lOtherUser.Release()
	lRootB.Release()

	// Pool.Close rejects subsequent acquires.
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := p.Acquire(ctx, rootB, "appuser", protocol.HostPolicy{}); err == nil {
		t.Fatal("expected Acquire after Close to fail")
	}
}

func TestLocalSudoPool_CanonicalizesReadableAncestorPrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink canonicalization test")
	}
	t.Parallel()

	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	realParent := filepath.Join(realBase, "real")
	if err := os.MkdirAll(realParent, 0o755); err != nil {
		t.Fatal(err)
	}
	linkParent := filepath.Join(realBase, "link")
	if err := os.Symlink(realParent, linkParent); err != nil {
		t.Fatal(err)
	}

	// Non-existent / unreadable child beneath the symlinked ancestor must still
	// normalize to the same canonical key.
	viaLink := filepath.Join(linkParent, "locked", "repo")
	viaReal := filepath.Join(realParent, "locked", "repo")

	if got := canonicalLocalSudoRoot(viaLink); got != viaReal {
		t.Fatalf("canonicalLocalSudoRoot(%q) = %q, want %q", viaLink, got, viaReal)
	}

	// Pool deduplicates Acquire across symlinked vs real ancestor paths and
	// EvictRoot matches across both forms.
	var dialCount atomic.Int32
	p := NewLocalSudoPool()
	p.dialFn = func(ctx context.Context, root, runAsUser string, policy protocol.HostPolicy) (*RemoteHost, io.Closer, error) {
		dialCount.Add(1)
		srv, err := NewServer(ServerOptions{
			Root:        realParent,
			BaseEnv:     []string{"PATH=/usr/bin:/bin"},
			HostVersion: "test",
		})
		if err != nil {
			return nil, nil, err
		}
		clientConn, serverConn := net.Pipe()
		serveCtx, cancelServe := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Serve(serveCtx, serverConn)
		}()
		rh, err := Connect(ctx, clientConn, RemoteOptions{
			HostID:    "local-sudo:" + runAsUser,
			LocalSudo: true,
			Policy:    policy,
		})
		if err != nil {
			cancelServe()
			_ = clientConn.Close()
			_ = serverConn.Close()
			<-done
			_ = srv.Close()
			return nil, nil, err
		}
		closer := closerFunc(func() error {
			cancelServe()
			_ = serverConn.Close()
			<-done
			return srv.Close()
		})
		return rh, closer, nil
	}
	defer func() { _ = p.Close() }()

	ctx := context.Background()
	l1, err := p.Acquire(ctx, viaLink, "appuser", protocol.HostPolicy{BoundaryEnforced: true})
	if err != nil {
		t.Fatalf("Acquire viaLink: %v", err)
	}
	l2, err := p.Acquire(ctx, viaReal, "appuser", protocol.HostPolicy{BoundaryEnforced: true})
	if err != nil {
		t.Fatalf("Acquire viaReal: %v", err)
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("dialCount = %d, want 1 (symlink alias must share pool entry)", got)
	}

	p.EvictRoot(viaLink)
	select {
	case <-l1.HostDone():
	default:
		t.Fatal("expected EvictRoot(viaLink) to close lease")
	}
	l1.Release()
	l2.Release()
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }
