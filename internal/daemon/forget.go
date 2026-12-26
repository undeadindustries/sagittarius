package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// handleSessionDelete permanently removes a saved chat. It exists so GUI
// clients can prune their sidebar without shelling out to
// `sagittarius --delete-session`. The rules are deliberately stricter than the
// CLI flag: the ID must match exactly (no list index, which shifts as chats
// are added), the project must already be registered (so a typo cannot
// register a new root as a side effect), and any sign of life refuses the
// delete, because removing a JSONL another writer is appending to loses the
// conversation silently.
func (s *Server) handleSessionDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionDeleteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	sid := strings.TrimSpace(in.SessionID)
	if sid == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "sessionId is required"}
	}
	ws, err := s.resolveWorkspaceArg(in.HostID, in.Root, "root")
	if err != nil {
		return nil, err
	}
	if ws.IsRemote() {
		prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return nil, pErr
		}
		ws.HostID = resolvedID
		if prof.BrainRemote.Enabled {
			if s.lookupProxiedSession(sid) != nil {
				return nil, sessionLiveError(sid)
			}
			peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
			if bErr != nil {
				return nil, bErr
			}
			res, dErr := peer.cli.SessionDelete(ctx, protocol.SessionDeleteParams{Root: ws.Root, SessionID: sid})
			if dErr != nil {
				return nil, dErr
			}
			return *res, nil
		}
	}

	key := ws.Key()
	if !projectRegistered(key) {
		return nil, unknownSessionError(sid)
	}
	if s.sessionIsLive(sid) {
		return nil, sessionLiveError(sid)
	}
	if tmpDir, tErr := storage.ProjectTmpDir(key); tErr == nil {
		// Probe catches a standalone TUI (no daemon) writing this chat.
		// ProbeUnknown counts as live: liveness callers must assume-live on
		// any probe failure, and a refused delete is cheap to retry.
		if st, _ := session.Probe(tmpDir, sid); st != session.ProbeFree {
			return nil, sessionLiveError(sid)
		}
	}
	chatsDir, err := session.ChatsDir(key)
	if err != nil {
		return nil, fmt.Errorf("session/delete: %w", err)
	}
	n, err := session.DeleteSessionByID(chatsDir, sid)
	if err != nil {
		return nil, fmt.Errorf("session/delete: %w", err)
	}
	if n == 0 {
		return nil, unknownSessionError(sid)
	}
	return protocol.OKResult{OK: true, Info: fmt.Sprintf("deleted session %s", sid)}, nil
}

// handleProjectForget removes a project from the registry so it leaves the
// project and session lists. It never deletes chats or snapshots (see
// storage.ForgetProject), and it refuses while a session in that project is
// live so the sidebar cannot hide a running conversation. Forgetting is
// local even for brain-remote hosts: the remote daemon's own list belongs to
// whoever uses that host directly.
func (s *Server) handleProjectForget(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProjectForgetParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ws, err := s.resolveWorkspaceArg(in.HostID, in.Root, "root")
	if err != nil {
		return nil, err
	}
	if ws.IsRemote() {
		// A deleted host profile must not strand its projects in the list,
		// so an unresolvable alias falls back to the ID as given.
		if _, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID); pErr == nil {
			ws.HostID = resolvedID
		}
	}
	key := ws.Key()
	if s.workspaceHasLiveSession(key) {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeSessionLive,
			Message: fmt.Sprintf("project %s has a live session; close it first", ws.Root),
		}
	}
	removed, err := storage.ForgetProject(key)
	if err != nil {
		return nil, fmt.Errorf("project/forget: %w", err)
	}
	if s.termMgr != nil {
		s.termMgr.KillWorkspace(key)
	}
	s.team.OnWorkspaceForgotten(key)
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.CloseWorkspace(key)
	}
	s.editorLSP.StopWorkspace(key)
	s.abortFSUploadsForWorkspace(key)
	if ws.IsRemote() {
		if s.remotePool != nil {
			s.remotePool.EvictWorkspace(ws.HostID, ws.Root)
		}
	} else if s.sudoPool != nil {
		s.sudoPool.EvictRoot(ws.Root)
	}
	if s.storeReg != nil {
		s.storeReg.EvictProject(key)
		if s.storeReg.Global() != nil && s.resolveRunAsUser(key) != "" {
			if _, _, cErr := s.storeReg.Global().Mutate(0, func(gs *config.Settings) error {
				return gs.ClearRunAsUserForWorkspace(key)
			}); cErr != nil {
				s.logger.Warn("clear runAsUser on project/forget failed", "workspace", key, "error", cErr)
			}
		}
	}
	if !removed {
		return protocol.OKResult{OK: true, Info: "project was not in the list"}, nil
	}
	return protocol.OKResult{OK: true, Info: fmt.Sprintf("removed %s from the project list", ws.Root)}, nil
}

// sessionIsLive reports whether sid is a live handle, the record a live
// handle is currently writing, or a proxied brain-remote session.
func (s *Server) sessionIsLive(sid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sid]; ok {
		return true
	}
	if _, ok := s.proxiedSessions[sid]; ok {
		return true
	}
	for _, ms := range s.sessions {
		if ms.recordID() == sid {
			return true
		}
	}
	return false
}

// workspaceHasLiveSession reports whether any live or proxied session runs
// in the workspace identified by key.
func (s *Server) workspaceHasLiveSession(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ms := range s.sessions {
		if ms.workspaceKey() == key {
			return true
		}
	}
	for _, ps := range s.proxiedSessions {
		if ps.ws.Key() == key {
			return true
		}
	}
	return false
}

// projectRegistered reports whether key is in the project registry without
// registering it (ProjectSlug and ChatsDir both register on first use).
// Windows registry keys are lower-cased, so the match is case-insensitive
// there.
func projectRegistered(key string) bool {
	projects, err := storage.ListProjects()
	if err != nil {
		return false
	}
	if _, ok := projects[key]; ok {
		return true
	}
	if runtime.GOOS != "windows" {
		return false
	}
	for k := range projects {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

func sessionLiveError(sid string) error {
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodeSessionLive,
		Message: fmt.Sprintf("session %s is live; close it first", sid),
	}
}

func unknownSessionError(sid string) error {
	return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: fmt.Sprintf("unknown session %q", sid)}
}
