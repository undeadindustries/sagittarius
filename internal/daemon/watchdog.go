package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"time"
)

// defaultWatchInterval is how often the lifecycle watchdog re-checks the
// socket path and idle state. Ten seconds keeps the cost to one lstat per tick
// while still reaping an orphaned daemon well within a minute.
const defaultWatchInterval = 10 * time.Second

// socketState classifies what currently sits at the daemon's socket path.
type socketState int

const (
	// socketOurs means the path still names the inode this daemon bound.
	socketOurs socketState = iota
	// socketGone means the path no longer exists (temp reaper, logout
	// removing $XDG_RUNTIME_DIR, a test deleting its socket directory).
	socketGone
	// socketReplaced means another inode now sits at the path, normally a
	// newer daemon that found the path free and bound it.
	socketReplaced
	// socketUnknown means lstat failed for a reason other than absence, so
	// the watchdog must not act on it.
	socketUnknown
)

// boundSocket remembers the socket inode a daemon created so it can later tell
// whether the path still leads to it. Clients find the daemon only through
// that path, so once it is gone or replaced this process is unreachable over
// the local socket and would otherwise run forever holding LSP servers, MCP
// children, and memory.
type boundSocket struct {
	path string
	info os.FileInfo
	// checkIdentity is false when the platform cannot identify the socket
	// file (os.SameFile fails even on itself); the watchdog then only notices
	// removal, never replacement, rather than mistaking every tick for one.
	checkIdentity bool
}

func newBoundSocket(path string) (*boundSocket, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	// On Windows os.SameFile loads the file ID lazily from the path, so it
	// must be pinned now, while the path still names our socket.
	return &boundSocket{path: path, info: info, checkIdentity: os.SameFile(info, info)}, nil
}

func (b *boundSocket) state() (socketState, error) {
	info, err := os.Lstat(b.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return socketGone, nil
	case err != nil:
		return socketUnknown, err
	case !b.checkIdentity || os.SameFile(info, b.info):
		return socketOurs, nil
	default:
		return socketReplaced, nil
	}
}

// removeIfOurs unlinks the socket path only while it still names our inode,
// so a draining daemon never deletes the socket of the daemon that replaced
// it. The stat-then-unlink window is tiny and the worst case is a replacement
// daemon losing its path, which its own watchdog then detects.
func (b *boundSocket) removeIfOurs() error {
	st, err := b.state()
	if st != socketOurs {
		return err
	}
	if err := os.Remove(b.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// disableUnlinkOnClose stops net.UnixListener.Close from unlinking the socket
// by path. Go unlinks whatever inode sits at the path, which would delete a
// replacement daemon's socket; removeIfOurs does the guarded unlink instead.
func disableUnlinkOnClose(ln net.Listener) {
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
}

// watchLifecycle stops the daemon when its socket path is gone or replaced,
// or when IdleExitAfter elapses with no connected clients and no running
// turn. Both paths go through the existing drain logic, so an in-flight turn
// always finishes (and is recorded) before the process exits. It also retries
// any pending drain on every tick: maybeDrainIdle declines while a turn runs,
// and without a retry a `daemon stop --when-idle` (or an orphaned daemon)
// would only drain if some client happened to call daemon/info later.
func (s *Server) watchLifecycle(ctx context.Context, sock *boundSocket) {
	interval := s.opts.WatchInterval
	if interval <= 0 {
		interval = defaultWatchInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var idleSince time.Time
	exitRequested := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.doneCh:
			return
		case now := <-ticker.C:
			if !exitRequested {
				if reason := s.lifecycleExitReason(sock, now, &idleSince); reason != "" {
					exitRequested = true
					s.logger.Warn("daemon draining for exit", "reason", reason, "socket", sock.path)
					s.mu.Lock()
					s.idleShutdown = true
					s.mu.Unlock()
				}
			}
			s.mu.Lock()
			pending := s.idleShutdown
			s.mu.Unlock()
			if pending {
				s.maybeDrainIdle()
			}
		}
	}
}

// lifecycleExitReason returns a non-empty reason when the daemon should drain
// and exit. idleSince carries the start of the current idle stretch between
// ticks.
func (s *Server) lifecycleExitReason(sock *boundSocket, now time.Time, idleSince *time.Time) string {
	st, err := sock.state()
	switch st {
	case socketGone:
		return "socket path removed"
	case socketReplaced:
		return "socket path taken over by another daemon"
	case socketUnknown:
		s.logger.Warn("daemon socket check failed", "socket", sock.path, "error", err)
	case socketOurs:
	}

	if s.opts.IdleExitAfter <= 0 {
		return ""
	}
	s.mu.Lock()
	conns := len(s.conns)
	s.mu.Unlock()
	_, turns := s.activeCounts()
	if conns > 0 || turns > 0 {
		*idleSince = time.Time{}
		return ""
	}
	if idleSince.IsZero() {
		*idleSince = now
		return ""
	}
	if now.Sub(*idleSince) >= s.opts.IdleExitAfter {
		return "idle with no clients for " + s.opts.IdleExitAfter.String()
	}
	return ""
}
