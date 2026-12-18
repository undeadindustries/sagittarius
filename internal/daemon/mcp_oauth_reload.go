package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// mcpOAuthReloadTimeout bounds background MCP reconnects (after OAuth sign-in
// or cross-session reload fan-out) so a hung server cannot hold opMu (and so
// block every turn start and dialog write for the session) indefinitely.
const mcpOAuthReloadTimeout = time.Minute

const (
	mcpReloadReasonOAuth        = "reload MCP servers after OAuth sign-in"
	mcpReloadReasonCrossSession = "reload MCP servers"
)

// mcpReloadFunc reloads the session's MCP servers and returns a summary.
type mcpReloadFunc func(context.Context) (string, error)

// scheduleMCPOAuthReload queues an MCP reload after an OAuth sign-in and
// returns immediately. It is the flow's onSuccess hook, which runs inside the
// flow's completion once; blocking there on opMu would deadlock against a
// dialog op that holds opMu while CancelServerFlows waits for that same once.
func (ms *managedSession) scheduleMCPOAuthReload(reload mcpReloadFunc) {
	ms.scheduleMCPReload(mcpReloadReasonOAuth, reload)
}

// scheduleMCPReload spawns an asynchronous, turn-safe MCP reload tracked by
// ms.mcpReloadWG so session teardown never races with an in-flight reconnect.
func (ms *managedSession) scheduleMCPReload(reason string, reload mcpReloadFunc) {
	if ms == nil || reload == nil {
		return
	}
	ms.mu.Lock()
	if ms.closed || ms.ctx.Err() != nil {
		ms.mu.Unlock()
		return
	}
	ms.mcpReloadWG.Add(1)
	ms.mu.Unlock()

	go func() {
		defer ms.mcpReloadWG.Done()
		ms.runMCPReload(reason, reload)
	}()
}

// runMCPOAuthReload applies a post-sign-in reload under opMu. Kept as a named
// wrapper for unit tests and OAuth sign-in semantics.
func (ms *managedSession) runMCPOAuthReload(reload mcpReloadFunc) {
	ms.runMCPReload(mcpReloadReasonOAuth, reload)
}

// runMCPReload applies reload under opMu after initial warmup finishes. A
// closed session is skipped; during an active turn the reload is staged for
// supervised-turn teardown, because swapping the tool registry mid-turn would
// change the tools the model is calling.
func (ms *managedSession) runMCPReload(reason string, reload mcpReloadFunc) {
	if err := ms.waitWarmup(ms.ctx); err != nil {
		return
	}
	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	ms.mu.Lock()
	if ms.closed || ms.ctx.Err() != nil {
		ms.mu.Unlock()
		return
	}
	if ms.activeTurnID != "" {
		ms.pendingMCPReload = reload
		ms.pendingMCPReloadReason = reason
		ms.mu.Unlock()
		return
	}
	ms.mu.Unlock()

	ms.reloadMCPLocked(reason, reload)
	ms.emitCurrentStatus()
}

// flushPendingMCPReloadLocked runs a reload staged during the turn that is
// ending. The caller must hold opMu and have verified the session is open;
// the teardown emits status afterwards.
func (ms *managedSession) flushPendingMCPReloadLocked() {
	ms.mu.Lock()
	reload := ms.pendingMCPReload
	reason := ms.pendingMCPReloadReason
	ms.pendingMCPReload = nil
	ms.pendingMCPReloadReason = ""
	ms.mu.Unlock()
	if reload != nil {
		ms.reloadMCPLocked(reason, reload)
	}
}

// reloadMCPLocked runs reload with a ctx derived from the session so closing
// the session aborts it. Failures surface as a session error event because no
// RPC caller is waiting on an asynchronous reload. The caller must hold opMu.
func (ms *managedSession) reloadMCPLocked(reason string, reload mcpReloadFunc) {
	if strings.TrimSpace(reason) == "" {
		reason = mcpReloadReasonCrossSession
	}
	ctx, cancel := context.WithTimeout(ms.ctx, mcpOAuthReloadTimeout)
	defer cancel()
	if _, err := reload(ctx); err != nil {
		if ms.logger != nil {
			ms.logger.Warn(reason+" failed", slog.Any("error", err))
		}
		ms.emit(protocol.Event{
			Type:    protocol.EventError,
			Text:    fmt.Sprintf("%s: %v", reason, err),
			IsError: true,
		})
	}
}

// scheduleMCPReloadForOtherSessions fans out an asynchronous, turn-safe MCP
// reload to every other open session in s.sessions matching scope/wsKey so
// reloading or editing an MCP server in one chat updates sibling chats as well.
// ScopeGlobal matches every other session; ScopeProject matches sessions in the
// same workspace.
func (s *Server) scheduleMCPReloadForOtherSessions(originID string, scope config.SettingScope, wsKey string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	targets := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		if ms == nil || ms.id == originID {
			continue
		}
		if scope == config.ScopeGlobal || ms.workspaceKey() == wsKey || (ms.eng != nil && ms.eng.Root == wsKey) {
			targets = append(targets, ms)
		}
	}
	s.mu.Unlock()

	for _, target := range targets {
		t := target
		t.scheduleMCPReload(mcpReloadReasonCrossSession, func(ctx context.Context) (string, error) {
			if t.eng != nil && t.eng.Docs != nil {
				t.eng.Docs.Refresh()
			}
			if t.app == nil {
				return "", nil
			}
			return t.app.MCPDialogDeps().Reload(ctx)
		})
	}
}

// isMCPReloadOpPath reports whether an ops/invoke slash path invokes /mcp reload.
func isMCPReloadOpPath(path []string) bool {
	return len(path) >= 2 &&
		strings.EqualFold(strings.TrimSpace(path[0]), "mcp") &&
		strings.EqualFold(strings.TrimSpace(path[1]), "reload")
}
