package toolhost

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/fswatch"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const hostWatchQueueCap = 64

// hostWatchPump decouples fswatch event flushing from JSON-RPC notification
// writes so a slow or stalled SSH pipe never blocks the OS watcher loop.
type hostWatchPump struct {
	conn   *jsonrpc.Conn
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []fswatch.Batch
	closed bool
	done   chan struct{}
}

func newHostWatchPump(conn *jsonrpc.Conn) *hostWatchPump {
	ctx, cancel := context.WithCancel(context.Background())
	p := &hostWatchPump{
		conn:   conn,
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	p.cond = sync.NewCond(&p.mu)
	go p.run()
	return p
}

func (p *hostWatchPump) push(batch fswatch.Batch) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if len(p.queue) >= hostWatchQueueCap {
		last := &p.queue[len(p.queue)-1]
		last.Paths = nil
		last.Overflow = true
		last.GitChanged = last.GitChanged || batch.GitChanged
	} else {
		p.queue = append(p.queue, batch)
	}
	p.cond.Signal()
	p.mu.Unlock()
}

func (p *hostWatchPump) run() {
	defer close(p.done)
	for {
		p.mu.Lock()
		for len(p.queue) == 0 && !p.closed {
			p.cond.Wait()
		}
		if p.closed {
			p.mu.Unlock()
			return
		}
		batch := p.queue[0]
		p.queue = p.queue[1:]
		if len(p.queue) == 0 {
			p.queue = p.queue[:0]
		}
		p.mu.Unlock()

		// Best-effort notification: a broken SSH stream tears down the entire
		// proxy via Serve() -> cleanupAll().
		if err := p.conn.Notify(p.ctx, protocol.NotifyEvent, protocol.HostEvent{
			Type:       protocol.EventHostFSChanged,
			Paths:      batch.Paths,
			GitChanged: batch.GitChanged,
			Overflow:   batch.Overflow,
		}); err != nil {
			slog.Debug("toolhost: fs watch notify failed", "error", err)
		}
	}
}

func (p *hostWatchPump) close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.queue = nil
	p.cond.Broadcast()
	p.mu.Unlock()
	// Do not block on <-p.done: a stalled SSH stdout pipe inside conn.Notify
	// unblocks when the underlying stream closes, not when ctx cancels.
	p.cancel()
}

func (s *Server) handleFSWatch(_ context.Context, conn *jsonrpc.Conn, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostFSWatchParams](raw)
	if err != nil {
		return nil, err
	}

	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	if s.watcher == nil {
		pump := newHostWatchPump(conn)
		w, wErr := fswatch.New(fswatch.Config{
			Root:           s.sandbox.wsRoot,
			ProjectDirName: s.sandbox.projectDirName(),
			MaxDirs:        protocol.MaxFSWatchDirs,
			MaxFiles:       protocol.MaxFSWatchFiles,
		}, pump.push)
		if wErr != nil {
			pump.close()
			return nil, fmt.Errorf("start fs watcher: %w", wErr)
		}
		s.watchPump = pump
		s.watcher = w
	}

	st, err := s.watcher.SetTargets(in.Dirs, in.Files, in.WatchGit)
	if err != nil {
		return nil, fmt.Errorf("update fs watch targets: %w", err)
	}
	return protocol.HostFSWatchResult{
		WatchedDirs: st.WatchedDirs,
		Partial:     st.Partial,
	}, nil
}

func (s *Server) handleFSUnwatch(_ context.Context, _ json.RawMessage) (any, error) {
	s.stopFSWatch()
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) stopFSWatch() {
	s.watchMu.Lock()
	w := s.watcher
	pump := s.watchPump
	s.watcher = nil
	s.watchPump = nil
	s.watchMu.Unlock()

	if w != nil {
		// Close the watcher before stopping the pump so no callbacks fire after close.
		_ = w.Close()
	}
	if pump != nil {
		pump.close()
	}
}
