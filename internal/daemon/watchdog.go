package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"time"
)

// defaultWatchInterval is how often the lifecycle watchdog checks the socket
// path and idle state. Two seconds costs one warm-dentry lstat per tick while
// rebinding a deleted socket well inside DialOrStartDaemon's 5s wait budget.
const defaultWatchInterval = 2 * time.Second

// socketState classifies what currently sits at the daemon's socket path.
type socketState int

const (
	// socketOurs means the path still names the inode this daemon bound.
	socketOurs socketState = iota
	// socketGone means the path no longer exists (stray unlink, temp reaper,
	// logout removing $XDG_RUNTIME_DIR, or a test deleting its socket dir).
	socketGone
	// socketReplaced means another inode now sits at the path.
	socketReplaced
	// socketUnknown means lstat failed for a reason other than absence, so
	// the watchdog must not act on it.
	socketUnknown
)

// boundSocket remembers the socket inode a daemon created so it can later tell
// whether the path still leads to it.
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
// so a shutting-down daemon never deletes the socket of a replacement daemon.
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

// watchLifecycle keeps the daemon's socket healthy and reaps unreachable or
// idle instances:
//   - If the socket file alone was unlinked while the secure parent directory
//     and <sock>.lock remain ours, it rebinds the socket in place so live
//     sessions and active turns continue uninterrupted.
//   - If the socket directory/lock is gone or another inode took over the path,
//     it marks the server evicted (closing listeners, releasing <sock>.lock,
//     and refusing new sessions/turns) and drains in-flight turns before exit.
//   - If IdleExitAfter elapses with zero connected clients, zero active turns,
//     and zero running background processes, it closes listeners and exits.
//   - On every tick it retries any pending idle drain so `daemon stop
//     --when-idle` exits promptly after active turns finish even without a
//     subsequent client RPC.
func (s *Server) watchLifecycle(ctx context.Context, dl *daemonListener) {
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
				reason, evict := s.checkLifecycle(dl, now, &idleSince)
				if reason != "" {
					exitRequested = true
					s.logger.Warn("daemon draining for exit", "reason", reason, "socket", dl.path)
					s.beginEvictionDrain(dl, evict)
				}
			}
			s.mu.Lock()
			pending := s.idleShutdown || s.restartPending
			s.mu.Unlock()
			if pending {
				s.maybeDrainIdle()
			}
		}
	}
}

// checkLifecycle inspects the socket and idle timer. When it returns a
// non-empty reason, the server should drain and exit; evict indicates whether
// listeners and <sock>.lock must be closed immediately before draining.
func (s *Server) checkLifecycle(dl *daemonListener, now time.Time, idleSince *time.Time) (reason string, evict bool) {
	sock := dl.boundSocket()
	if sock != nil {
		st, err := sock.state()
		switch st {
		case socketGone:
			if rbErr := dl.tryRebind(); rbErr == nil {
				s.logger.Warn("daemon recreated missing socket", "socket", dl.path)
			} else if !errors.Is(rbErr, net.ErrClosed) {
				return "socket path removed (" + rbErr.Error() + ")", true
			}
		case socketReplaced:
			return "socket path taken over by another daemon", true
		case socketUnknown:
			s.logger.Warn("daemon socket check failed", "socket", dl.path, "error", err)
		case socketOurs:
		}
	}

	if s.opts.IdleExitAfter <= 0 {
		return "", false
	}
	// An active TCP+mTLS listener exists specifically for remote clients that
	// cannot auto-spawn over the network, so implicit auto-spawn idle exit must
	// not tear it down; an explicit SAGITTARIUS_DAEMON_IDLE_EXIT still applies.
	if !s.opts.IdleExitExplicit && s.hasActiveTCPListener() {
		*idleSince = time.Time{}
		return "", false
	}
	s.mu.Lock()
	conns := len(s.conns)
	s.mu.Unlock()
	_, turns := s.activeCounts()
	bgProcs := s.runningBackgroundProcs()
	terms := 0
	if s.termMgr != nil {
		terms = s.termMgr.ActiveCount()
	}
	if conns > 0 || turns > 0 || bgProcs > 0 || terms > 0 || (s.team != nil && s.team.HasActiveLeases()) || (s.gchat != nil && s.gchat.HasBridgedSession()) {
		*idleSince = time.Time{}
		return "", false
	}
	if idleSince.IsZero() {
		*idleSince = now
		return "", false
	}
	if now.Sub(*idleSince) >= s.opts.IdleExitAfter {
		return "idle with no clients or background work for " + s.opts.IdleExitAfter.String(), true
	}
	return "", false
}

func (s *Server) beginEvictionDrain(dl *daemonListener, closeListeners bool) {
	s.mu.Lock()
	s.idleShutdown = true
	if closeListeners {
		s.evicted = true
	}
	tcpLn := s.tcpLn
	s.mu.Unlock()

	if closeListeners {
		_ = dl.Close()
		if tcpLn != nil {
			_ = tcpLn.Close()
		}
	}
}
