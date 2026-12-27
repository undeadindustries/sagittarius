package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// handleSessionArchive sets or clears the archived flag on a session by exact
// ID. Archiving a session that is live and idle in this daemon marks it
// archived and closes it immediately; archiving while a turn is running is
// refused with ErrCodeTurnInProgress. Sessions live in an external standalone
// TUI (liveness probe != ProbeFree) are refused with ErrCodeSessionLive.
func (s *Server) handleSessionArchive(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionArchiveParams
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
			peer, bErr := s.getBrainPeer(ctx, ws.HostID, prof)
			if bErr != nil {
				return nil, bErr
			}
			res, aErr := peer.cli.SessionArchive(ctx, protocol.SessionArchiveParams{
				Root:      ws.Root,
				SessionID: sid,
				Archived:  in.Archived,
			})
			if aErr != nil {
				return nil, aErr
			}
			return *res, nil
		}
	}

	key := ws.Key()
	if !projectRegistered(key) {
		return nil, unknownSessionError(sid)
	}

	// If the session is live in this daemon, mutate through its live runner and
	// close it on archive (refusing if a turn is active).
	if ms := s.findLiveSession(sid); ms != nil {
		ms.opMu.Lock()
		if ms.HasActiveTurn() {
			ms.opMu.Unlock()
			return nil, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeTurnInProgress,
				Message: fmt.Sprintf("session %s has a turn in progress; wait for it to finish before archiving", sid),
			}
		}
		if err := ms.eng.Runner.ArchiveCurrent(in.Archived); err != nil {
			ms.opMu.Unlock()
			return nil, fmt.Errorf("session/archive: %w", err)
		}
		if in.Archived {
			s.mu.Lock()
			delete(s.sessions, ms.id)
			s.mu.Unlock()
		}
		ms.opMu.Unlock()

		if in.Archived {
			s.team.OnSessionClosing(ms.id)
			if s.gchat != nil {
				s.gchat.OnSessionClosed(ms.id)
			}
			if closeErr := ms.Close("archived"); closeErr != nil {
				slog.Warn("daemon: close archived session failed", "session", sid, "err", closeErr)
			}
			return protocol.OKResult{OK: true, Info: fmt.Sprintf("archived session %s", sid)}, nil
		}
		return protocol.OKResult{OK: true, Info: fmt.Sprintf("unarchived session %s", sid)}, nil
	}

	if tmpDir, tErr := storage.ProjectTmpDir(key); tErr == nil {
		if st, _ := session.Probe(tmpDir, sid); st != session.ProbeFree {
			return nil, sessionLiveError(sid)
		}
	}
	chatsDir, err := session.ChatsDir(key)
	if err != nil {
		return nil, fmt.Errorf("session/archive: %w", err)
	}
	n, err := session.SetArchivedByID(chatsDir, sid, in.Archived)
	if err != nil {
		return nil, fmt.Errorf("session/archive: %w", err)
	}
	if n == 0 {
		return nil, unknownSessionError(sid)
	}
	verb := "unarchived"
	if in.Archived {
		verb = "archived"
	}
	return protocol.OKResult{OK: true, Info: fmt.Sprintf("%s session %s", verb, sid)}, nil
}

// findLiveSession returns the live daemon-owned managedSession matching sid by
// handle ID or active record ID, or nil when none matches.
func (s *Server) findLiveSession(sid string) *managedSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ms, ok := s.sessions[sid]; ok {
		return ms
	}
	for _, ms := range s.sessions {
		if ms.recordID() == sid {
			return ms
		}
	}
	return nil
}

// sweepTemporaryAll sweeps orphaned temporary session records and their
// snapshot indices across every registered project at daemon startup.
func (s *Server) sweepTemporaryAll() {
	projects, err := storage.ListProjects()
	if err != nil {
		s.logger.Debug("sweep temporary: list projects failed", "error", err)
		return
	}
	isLive := func(rootID string) bool {
		return s.sessionIsLive(rootID)
	}
	for key := range projects {
		if s.closed.Load() {
			return
		}
		if n, sErr := engine.SweepTemporaryForProject(key, isLive); sErr != nil {
			s.logger.Debug("sweep temporary project failed", "project", key, "error", sErr)
		} else if n > 0 {
			s.logger.Info("swept leftover temporary sessions", "project", key, "count", n)
		}
	}
}
