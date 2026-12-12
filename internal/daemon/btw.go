package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/session"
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

	s.mu.Lock()
	parentMS := s.sessions[parentID]
	s.mu.Unlock()
	if parentMS == nil {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeUnknownSession,
			Message: fmt.Sprintf("unknown parent session %q", parentID),
		}
	}

	snap := parentMS.eng.Runner.SnapshotForFork()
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

	modelOverride := ""
	if m := strings.TrimSpace(parentMS.eng.Runner.Model()); m != "" && m != agent.PlaceholderModel() {
		activeProv := config.NormalizeProviderID(parentMS.eng.Runner.ActiveProviderID())
		baseProv := config.NormalizeProviderID(parentMS.eng.BaseProviderID)
		if activeProv != "" && activeProv != baseProv {
			modelOverride = activeProv + "/" + m
		} else {
			modelOverride = m
		}
	}

	approvalMode := parentMS.eng.Runner.ApprovalMode()
	newID := engine.NewSessionID()

	openParams := openManagedParams{
		sessionID:           newID,
		root:                root,
		hostID:              hostID,
		mode:                parentMS.eng.Runner.InteractionMode().String(),
		model:               modelOverride,
		approval:            string(approvalMode),
		yolo:                approvalMode == agent.ApprovalYolo,
		readOnly:            parentMS.eng.Runner.ReadOnlyActive(),
		temporary:           temporary,
		sideQuestion:        in.SideQuestion,
		parentSessionID:     parentRecordID,
		branchedFromPreview: preview,
		branchedDuringTurn:  snap.BranchedDuringTurn,
		initialHistory:      snap.Messages,
		initialSummary:      title,
	}

	// Pre-write the forked JSONL file with full metadata when there are
	// messages to persist on a non-temporary parent so closing or restarting
	// the daemon preserves the forked conversation prefix on disk. Temporary
	// and 0-message forks open directly via NewRecorderWithConfig (because
	// session.Selector skips 0-message and temporary files, and temporary
	// cleanup requires Recorder.tempIDs to be registered).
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
		}
		if _, err := session.WriteHistoryWithMeta(chatsDir, meta, snap.Messages); err != nil {
			return nil, fmt.Errorf("session/fork: write forked history: %w", err)
		}
		openParams.resume = newID
		openParams.temporary = false
	}

	childMS, _, err := s.openManagedSession(ctx, openParams)
	if err != nil {
		return nil, err
	}
	return protocol.SessionForkResult{Session: childMS.Handle()}, nil
}

// handleSessionPromote promotes an idle Side Question into a standalone main
// conversation: it removes the read-only side-question system prompt suffix,
// persists sideQuestion=false to the JSONL metadata stream, and updates the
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
		ms.eng.Runner.SetSideQuestion(false)
		if rec := ms.eng.Recorder(); rec != nil {
			if err := rec.SetSideQuestion(false); err != nil {
				return fmt.Errorf("session/promote: persist metadata: %w", err)
			}
		}
		ms.mu.Lock()
		ms.sideQuestion = false
		ms.mu.Unlock()
		return nil
	}); err != nil {
		return nil, err
	}
	return protocol.SessionPromoteResult{Session: ms.Handle()}, nil
}
