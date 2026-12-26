package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// handleSessionFork forks an existing live session into an isolated child
// session (such as a /btw Side Question) with a deep-cloned, tool-pair-sanitized
// history snapshot. It never acquires parentMS.opMu so forking succeeds even
// while the parent session is actively streaming or executing tools.
func (s *Server) handleSessionFork(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := s.checkCanOpenSession(); err != nil {
		return nil, err
	}
	var in protocol.SessionForkParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	parentID := strings.TrimSpace(in.ParentSessionID)
	if parentID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "parentSessionId is required"}
	}

	if ps := s.lookupProxiedSession(parentID); ps != nil {
		peer, err := s.ensureProxiedPeerConnected(ctx, ps)
		if err != nil {
			return nil, err
		}
		fwd := in
		fwd.ParentSessionID = ps.id
		res, err := peer.cli.SessionFork(ctx, fwd)
		if err != nil {
			return nil, err
		}
		ws := ps.ws
		if res.Session.Root != "" {
			if resolvedWs, wErr := storage.NewRemoteWorkspace(ws.HostID, res.Session.Root); wErr == nil {
				ws = resolvedWs
			}
		}
		_, _ = storage.ProjectSlug(ws.Key())
		childPS, err := s.ensureProxiedSession(ctx, peer, res.Session, ws)
		if err != nil {
			return nil, fmt.Errorf("session/fork: attach proxied child: %w", err)
		}
		return protocol.SessionForkResult{Session: childPS.Handle()}, nil
	}

	s.mu.Lock()
	parentMS := s.sessions[parentID]
	s.mu.Unlock()
	if parentMS == nil {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeUnknownSession,
			Message: fmt.Sprintf("unknown parent session %q", parentID),
		}
	}

	var snap agent.ForkSnapshot
	if in.UpToTurn > 0 || strings.TrimSpace(in.UpToMessageID) != "" {
		var fullRec *session.ConversationRecord
		if recPath := parentMS.eng.SessionFilePath(); recPath != "" {
			if loaded, lErr := session.LoadSession(recPath); lErr == nil {
				fullRec = loaded
			}
		}
		var fErr error
		snap, fErr = parentMS.eng.Runner.SnapshotForForkUpTo(fullRec, in.UpToTurn, in.UpToMessageID)
		if fErr != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fErr.Error()}
		}
	} else {
		snap = parentMS.eng.Runner.SnapshotForFork()
	}
	root := parentMS.eng.Root
	hostID := parentMS.eng.Workspace.HostID
	wsKey := parentMS.workspaceKey()
	temporary := parentMS.isTemporary()
	parentRecordID := parentMS.recordID()

	preview := strings.TrimSpace(in.BranchedFromPreview)
	if preview == "" {
		preview = snap.BranchedFromPreview
	}
	title := strings.TrimSpace(in.Title)
	if title == "" && !in.SideQuestion {
		baseTitle := strings.TrimSpace(parentMS.liveTitle())
		if baseTitle != "" && !strings.HasSuffix(baseTitle, " (fork)") {
			title = baseTitle + " (fork)"
		} else if baseTitle != "" {
			title = baseTitle
		}
	}

	parentChatSettings := parentMS.eng.Runner.ChatSettings()
	modelOverride := ""
	if parentMS.eng.Runner.ModelPinned() {
		if m := strings.TrimSpace(parentMS.eng.Runner.Model()); m != "" && m != agent.PlaceholderModel() {
			activeProv := config.NormalizeProviderID(parentMS.eng.Runner.ActiveProviderID())
			baseProv := config.NormalizeProviderID(parentMS.eng.BaseProviderID)
			if activeProv != "" && activeProv != baseProv {
				modelOverride = activeProv + "/" + m
			} else {
				modelOverride = m
			}
		}
	}

	approvalMode := parentMS.eng.Runner.ApprovalMode()
	newID := engine.NewSessionID()

	childMode := parentMS.eng.Runner.InteractionMode().String()
	childReadOnly := parentMS.eng.Runner.ReadOnlyActive()
	if in.SideQuestion {
		parentInTeamLead := parentMS.eng.Runner.InteractionMode() == modes.ModeTeamLead
		projectLocked := s.team != nil && s.team.CheckProjectWriteAllowed(parentMS) != nil
		if parentInTeamLead || projectLocked {
			childMode = modes.ModeAsk.String()
			childReadOnly = true
		}
	}

	openParams := openManagedParams{
		sessionID:             newID,
		root:                  root,
		hostID:                hostID,
		mode:                  childMode,
		model:                 modelOverride,
		approval:              string(approvalMode),
		yolo:                  approvalMode == agent.ApprovalYolo,
		readOnly:              childReadOnly,
		temporary:             temporary,
		sideQuestion:          in.SideQuestion,
		parentSessionID:       parentRecordID,
		branchedFromPreview:   preview,
		branchedDuringTurn:    snap.BranchedDuringTurn,
		initialHistory:        snap.Messages,
		initialSummary:        title,
		initialChatSettings:   parentChatSettings,
		autoDenyConfirmations: in.AutoDenyConfirmations,
	}

	// Pre-write the forked JSONL file with full metadata when there are
	// messages to persist on a non-temporary parent so closing or restarting
	// the daemon preserves the forked conversation prefix on disk. Temporary
	// and 0-message forks open directly via NewRecorderWithConfig (because
	// session.Selector skips 0-message and temporary files, and temporary
	// cleanup requires Recorder.tempIDs to be registered).
	var writtenPath string
	if len(snap.Messages) > 0 && !temporary {
		chatsDir, err := session.ChatsDir(wsKey)
		if err != nil {
			return nil, fmt.Errorf("session/fork: resolve chats dir: %w", err)
		}
		var sideQPtr *bool
		if in.SideQuestion {
			sq := true
			sideQPtr = &sq
		}
		meta := session.MetadataRecord{
			SessionID:           newID,
			ProjectHash:         session.ProjectHash(wsKey),
			Summary:             title,
			Kind:                "main",
			ParentSessionID:     parentRecordID,
			SideQuestion:        sideQPtr,
			BranchedFromPreview: preview,
			BranchedDuringTurn:  snap.BranchedDuringTurn,
			SessionGrants:       parentMS.eng.Runner.SessionGrants(),
			ChatSettings:        parentChatSettings,
		}
		path, err := session.WriteHistoryWithMeta(chatsDir, meta, snap.Messages)
		if err != nil {
			return nil, fmt.Errorf("session/fork: write forked history: %w", err)
		}
		writtenPath = path
		openParams.resume = newID
		openParams.temporary = false
	}

	childMS, _, err := s.openManagedSession(ctx, openParams)
	if err != nil {
		if writtenPath != "" {
			if rmErr := os.Remove(writtenPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				slog.Warn("session/fork: remove orphaned forked history failed", "path", writtenPath, "err", rmErr)
			}
		}
		return nil, err
	}
	return protocol.SessionForkResult{Session: childMS.Handle()}, nil
}

// handleSessionRewind rewinds an idle session back to before TargetTurn
// (within protocol.MaxRewindTurnsBack) and optionally performs best-effort
// snapshot file undo.
func (s *Server) handleSessionRewind(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionRewindParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
		return nil, err
	}
	return ms.RewindSession(ctx, in)
}

// handleSessionPromote promotes an idle Side Question into a standalone main
// conversation: it persists sideQuestion=false to the JSONL metadata stream,
// removes the read-only side-question system prompt suffix, and updates the
// live handle so default session/list includes it.
func (s *Server) handleSessionPromote(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionPromoteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		if rec := ms.eng.Recorder(); rec != nil {
			if err := rec.SetSideQuestion(false); err != nil {
				return fmt.Errorf("session/promote: persist metadata: %w", err)
			}
		}
		ms.eng.Runner.SetSideQuestion(false)
		ms.mu.Lock()
		ms.sideQuestion = false
		ms.mu.Unlock()
		return nil
	}); err != nil {
		return nil, err
	}
	return protocol.SessionPromoteResult{Session: ms.Handle()}, nil
}
