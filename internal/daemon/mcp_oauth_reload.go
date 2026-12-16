package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// mcpOAuthReloadTimeout bounds the MCP reconnect that follows a completed
// OAuth sign-in so a hung server cannot hold opMu (and so block every turn
// start and dialog write for the session) indefinitely.
const mcpOAuthReloadTimeout = time.Minute

// mcpReloadFunc reloads the session's MCP servers and returns a summary.
type mcpReloadFunc func(context.Context) (string, error)

// scheduleMCPOAuthReload queues an MCP reload after an OAuth sign-in and
// returns immediately. It is the flow's onSuccess hook, which runs inside the
// flow's completion once; blocking there on opMu would deadlock against a
// dialog op that holds opMu while CancelServerFlows waits for that same once.
func (ms *managedSession) scheduleMCPOAuthReload(reload mcpReloadFunc) {
	go ms.runMCPOAuthReload(reload)
}

// runMCPOAuthReload applies a post-sign-in reload under opMu. A closed
// session is skipped; during an active turn the reload is staged for the
// supervised-turn teardown, because swapping the tool registry mid-turn would
// change the tools the model is calling.
func (ms *managedSession) runMCPOAuthReload(reload mcpReloadFunc) {
	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	ms.mu.Lock()
	if ms.closed || ms.ctx.Err() != nil {
		ms.mu.Unlock()
		return
	}
	if ms.activeTurnID != "" {
		ms.pendingMCPReload = reload
		ms.mu.Unlock()
		return
	}
	ms.mu.Unlock()

	ms.reloadMCPLocked(reload)
	ms.emitCurrentStatus()
}

// flushPendingMCPReloadLocked runs a reload staged during the turn that is
// ending. The caller must hold opMu and have verified the session is open;
// the teardown emits status afterwards.
func (ms *managedSession) flushPendingMCPReloadLocked() {
	ms.mu.Lock()
	reload := ms.pendingMCPReload
	ms.pendingMCPReload = nil
	ms.mu.Unlock()
	if reload != nil {
		ms.reloadMCPLocked(reload)
	}
}

// reloadMCPLocked runs reload with a ctx derived from the session so closing
// the session aborts it. Failures surface as a session error event because
// the sign-in already succeeded and no RPC caller is waiting on the result.
// The caller must hold opMu.
func (ms *managedSession) reloadMCPLocked(reload mcpReloadFunc) {
	ctx, cancel := context.WithTimeout(ms.ctx, mcpOAuthReloadTimeout)
	defer cancel()
	if _, err := reload(ctx); err != nil {
		if ms.logger != nil {
			ms.logger.Warn("MCP reload after OAuth sign-in failed", slog.Any("error", err))
		}
		ms.emit(protocol.Event{
			Type:    protocol.EventError,
			Text:    fmt.Sprintf("reload MCP servers after OAuth sign-in: %v", err),
			IsError: true,
		})
	}
}
