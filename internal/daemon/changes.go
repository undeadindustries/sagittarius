package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/diff"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const changesUpdatedDebounce = 150 * time.Millisecond

func (s *Server) registerChangesHandlers(conn *jsonrpc.Conn) {
	s.registerSessionAware(conn, protocol.MethodChangesList, s.handleChangesList)
	s.registerSessionAware(conn, protocol.MethodChangesDiff, s.handleChangesDiff)
	s.registerSessionAware(conn, protocol.MethodChangesReject, s.handleChangesReject)
	s.registerSessionAware(conn, protocol.MethodChangesRejectTurn, s.handleChangesRejectTurn)
	s.registerSessionAware(conn, protocol.MethodChangesAccept, s.handleChangesAccept)
	s.registerSessionAware(conn, protocol.MethodChangesUndo, s.handleChangesUndo)
}

func (ms *managedSession) scheduleChangesUpdated() {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return
	}
	if ms.changesTimer != nil {
		ms.mu.Unlock()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(changesUpdatedDebounce, func() {
		ms.mu.Lock()
		if ms.closed || ms.changesTimer != timer {
			ms.mu.Unlock()
			return
		}
		ms.changesTimer = nil
		ms.mu.Unlock()

		snap := ms.snapshotManager()
		if snap == nil {
			return
		}
		pending := snap.PendingCount()
		rev := snap.Rev()
		ms.emit(protocol.Event{
			Type:         protocol.EventChangesUpdated,
			ChangesRev:   rev,
			PendingFiles: &pending,
		})
	})
	ms.changesTimer = timer
	ms.mu.Unlock()
}

func (ms *managedSession) cancelChangesTimerLocked() {
	if ms.changesTimer != nil {
		ms.changesTimer.Stop()
		ms.changesTimer = nil
	}
}

func (ms *managedSession) snapshotManager() *snapshot.Manager {
	if ms == nil || ms.eng == nil || ms.eng.Runner == nil {
		return nil
	}
	return ms.eng.Runner.Snapshots()
}

func (s *Server) handleChangesList(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ChangesListParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	snap := ms.snapshotManager()
	if snap == nil {
		return protocol.ChangesListResult{
			Files:   []protocol.ChangeFile{},
			Turns:   []protocol.ChangeTurn{},
			Enabled: false,
		}, nil
	}
	rawFiles, rawTurns, rev := snap.ListSummary()
	truncated := false
	if len(rawFiles) > protocol.MaxChangesFiles {
		rawFiles = rawFiles[:protocol.MaxChangesFiles]
		truncated = true
	}
	files := make([]protocol.ChangeFile, 0, len(rawFiles))
	for _, f := range rawFiles {
		files = append(files, protocol.ChangeFile{
			Path:      f.Path,
			Status:    f.Status,
			Additions: f.Additions,
			Deletions: f.Deletions,
			Turns:     f.Turns,
			CallIDs:   f.CallIDs,
			Pending:   f.Pending,
			Binary:    f.Binary,
			TooLarge:  f.TooLarge,
		})
	}
	turns := make([]protocol.ChangeTurn, 0, len(rawTurns))
	for _, t := range rawTurns {
		turns = append(turns, protocol.ChangeTurn{
			Turn:      t.Turn,
			Label:     t.Label,
			Time:      formatWireTime(t.Time),
			Files:     t.Files,
			CanReject: t.CanReject,
			Additions: t.Additions,
			Deletions: t.Deletions,
		})
	}
	return protocol.ChangesListResult{
		Files:     files,
		Turns:     turns,
		Enabled:   true,
		Rev:       rev,
		Truncated: truncated,
	}, nil
}

func (s *Server) handleChangesDiff(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ChangesDiffParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "path is required"}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	snap := ms.snapshotManager()
	if snap == nil {
		return nil, mapChangesError(snapshot.ErrDisabled)
	}
	mode := snapshot.ViewMode(strings.TrimSpace(in.Mode))
	if mode == "" {
		mode = snapshot.ViewSession
	}
	res, err := snap.FileDiff(in.Path, snapshot.View{Mode: mode, Turn: in.Turn})
	if err != nil {
		return nil, mapChangesError(err)
	}
	hunks, tooLarge := diffHunksToProtocolBounded(res.Hunks, protocol.MaxChangesDiffBytes)
	out := protocol.ChangesDiffResult{
		Path:     res.Path,
		Status:   res.Status,
		OldHash:  res.OldHash,
		NewHash:  res.NewHash,
		Binary:   res.Binary,
		TooLarge: res.TooLarge || tooLarge,
		Pending:  res.Pending,
	}
	if !out.TooLarge {
		out.Hunks = hunks
	}
	return out, nil
}

func (s *Server) handleChangesReject(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ChangesRejectParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "path is required"}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
		return nil, err
	}
	snap := ms.snapshotManager()
	if snap == nil {
		return nil, mapChangesError(snapshot.ErrDisabled)
	}
	cleanPath, err := snapshot.CleanRel(in.Path)
	if err != nil {
		return nil, mapChangesError(err)
	}
	abs := filepath.Join(snap.Root(), filepath.FromSlash(cleanPath))
	if tools.IsProtectedEditPath(snap.Root(), abs, nil) {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeFSProtected, Message: "protected path cannot be modified"}
	}
	unlock, err := acquireChangesPathLocks(ms, []string{abs})
	if err != nil {
		return nil, err
	}
	defer unlock()

	res, err := snap.Reject(cleanPath, in.HunkIDs, in.IfHash)
	if err != nil {
		return nil, mapChangesError(err)
	}
	s.notifyChangesDiskMutation(ms, snap.Root(), res.Paths)
	return protocol.ChangesRejectResult{
		Seq:   res.Seq,
		Count: res.Count,
		Paths: res.Paths,
		Rev:   res.Rev,
	}, nil
}

func (s *Server) handleChangesRejectTurn(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ChangesRejectTurnParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if in.Turn <= 0 {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "turn must be positive"}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
		return nil, err
	}
	snap := ms.snapshotManager()
	if snap == nil {
		return nil, mapChangesError(snapshot.ErrDisabled)
	}
	if ms.HasActiveTurn() && in.Turn == snap.CurrentTurn() {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeTurnActive,
			Message: "cannot reject the currently running turn; wait for it to finish or reject individual hunks",
		}
	}
	rels := snap.TurnFiles(in.Turn)
	if len(rels) == 0 {
		return nil, mapChangesError(snapshot.ErrNotFound)
	}
	absPaths := make([]string, 0, len(rels))
	for _, rel := range rels {
		abs := filepath.Join(snap.Root(), filepath.FromSlash(rel))
		if tools.IsProtectedEditPath(snap.Root(), abs, nil) {
			return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeFSProtected, Message: "protected path cannot be modified"}
		}
		absPaths = append(absPaths, abs)
	}
	unlock, err := acquireChangesPathLocks(ms, absPaths)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if !slices.Equal(snap.TurnFiles(in.Turn), rels) {
		return nil, mapChangesError(snapshot.ErrStaleHunk)
	}

	res, err := snap.RejectTurn(in.Turn)
	if err != nil {
		return nil, mapChangesError(err)
	}
	s.notifyChangesDiskMutation(ms, snap.Root(), res.Paths)
	return protocol.ChangesRejectTurnResult{
		Seq:   res.Seq,
		Count: res.Count,
		Paths: res.Paths,
		Rev:   res.Rev,
	}, nil
}

func (s *Server) handleChangesAccept(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ChangesAcceptParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	snap := ms.snapshotManager()
	if snap == nil {
		return nil, mapChangesError(snapshot.ErrDisabled)
	}
	var rev int
	if strings.TrimSpace(in.Path) == "" {
		rev, err = snap.AcceptAll()
	} else {
		rev, err = snap.Accept(in.Path, in.HunkIDs)
	}
	if err != nil {
		return nil, mapChangesError(err)
	}
	return protocol.ChangesAcceptResult{Rev: rev}, nil
}

func (s *Server) handleChangesUndo(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ChangesUndoParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if in.ExpectSeq <= 0 {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "expectSeq must be positive"}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
		return nil, err
	}
	snap := ms.snapshotManager()
	if snap == nil {
		return nil, mapChangesError(snapshot.ErrDisabled)
	}
	rels, ok := snap.TopSeqPaths(in.ExpectSeq, in.Count)
	if !ok {
		return nil, mapChangesError(snapshot.ErrStaleHunk)
	}
	absPaths := make([]string, 0, len(rels))
	for _, rel := range rels {
		abs := filepath.Join(snap.Root(), filepath.FromSlash(rel))
		if tools.IsProtectedEditPath(snap.Root(), abs, nil) {
			return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeFSProtected, Message: "protected path cannot be modified"}
		}
		absPaths = append(absPaths, abs)
	}
	unlock, err := acquireChangesPathLocks(ms, absPaths)
	if err != nil {
		return nil, err
	}
	defer unlock()

	paths, err := snap.UndoSeq(in.ExpectSeq, in.Count)
	if len(paths) > 0 {
		s.notifyChangesDiskMutation(ms, snap.Root(), paths)
	}
	if err != nil {
		return nil, mapChangesError(err)
	}
	return protocol.ChangesUndoResult{
		Paths: paths,
		Rev:   snap.Rev(),
	}, nil
}

// acquireChangesPathLocks serializes disk mutations against active tool calls
// via the session's FileStateRegistry. When a turn is active, non-blocking
// TryLockPaths is used so an in-flight tool write on the same path fails fast
// with ErrCodeTurnActive while unrelated paths remain reviewable mid-turn.
func acquireChangesPathLocks(ms *managedSession, absPaths []string) (func(), error) {
	if ms == nil || ms.eng == nil || ms.eng.Runtime == nil || ms.eng.Runtime.FileState() == nil || len(absPaths) == 0 {
		return func() {}, nil
	}
	reg := ms.eng.Runtime.FileState()
	if ms.HasActiveTurn() {
		unlock, ok := reg.TryLockPaths(absPaths)
		if !ok {
			return nil, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeTurnActive,
				Message: "file is currently being edited by an active turn; try again when the edit finishes",
			}
		}
		return unlock, nil
	}
	return reg.LockPaths(absPaths), nil
}

// lockAndCheckUndoPaths enforces protected-path boundaries and acquires
// per-path FileStateRegistry locks for /undo and session/rewind file reverts,
// matching the sibling changes/* mutation handlers.
func lockAndCheckUndoPaths(ms *managedSession, snap *snapshot.Manager, rels []string) (func(), error) {
	if snap == nil || len(rels) == 0 {
		return func() {}, nil
	}
	absPaths := make([]string, 0, len(rels))
	for _, rel := range rels {
		cleanPath, err := snapshot.CleanRel(rel)
		if err != nil {
			continue
		}
		abs := filepath.Join(snap.Root(), filepath.FromSlash(cleanPath))
		if tools.IsProtectedEditPath(snap.Root(), abs, nil) {
			return nil, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeFSProtected,
				Message: "protected path cannot be modified",
			}
		}
		absPaths = append(absPaths, abs)
	}
	return acquireChangesPathLocks(ms, absPaths)
}

func parseUndoCountArg(args string) int {
	for tok := range strings.FieldsSeq(args) {
		if tok == "--force" || tok == "-f" {
			continue
		}
		if n, err := strconv.Atoi(tok); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// notifyDiskMutation records user writes on all workspace FileStateRegistry
// instances and broadcasts files_changed across workspace sessions when a
// server callback is wired, falling back to session-local emission in tests.
func (ms *managedSession) notifyDiskMutation(relPaths []string) {
	if len(relPaths) == 0 {
		return
	}
	if ms.onDiskMutation != nil {
		snapRoot := ""
		if snap := ms.snapshotManager(); snap != nil {
			snapRoot = snap.Root()
		}
		ms.onDiskMutation(ms, snapRoot, relPaths)
		return
	}
	ms.emit(protocol.Event{
		Type:  protocol.EventFilesChanged,
		Paths: relPaths,
	})
}

// notifyChangesDiskMutation records user writes on all live sessions sharing
// this workspace and emits files_changed so explorer trees and editors reload.
func (s *Server) notifyChangesDiskMutation(ms *managedSession, snapRoot string, relPaths []string) {
	if len(relPaths) == 0 {
		return
	}
	ref := protocol.FSRef{
		HostID: ms.eng.Workspace.HostID,
		Root:   ms.eng.Root,
	}
	for _, rel := range relPaths {
		regs, guessAbs := s.workspaceFileStateRegistries(ref, rel)
		recordAbs := guessAbs
		if snapRoot != "" {
			recordAbs = filepath.Join(snapRoot, filepath.FromSlash(rel))
		}
		for _, reg := range regs {
			reg.RecordWrite("user", recordAbs)
		}
	}
	s.emitWorkspaceFilesChanged(ref, relPaths)
}

func diffHunksToProtocolBounded(in []diff.Hunk, maxBytes int) ([]protocol.DiffHunk, bool) {
	if len(in) == 0 {
		return nil, false
	}
	out := make([]protocol.DiffHunk, 0, len(in))
	used := 0
	for _, h := range in {
		lines := make([]protocol.DiffLine, 0, len(h.Lines))
		for _, l := range h.Lines {
			used += len(l.Text) + 16
			if maxBytes > 0 && used > maxBytes {
				return nil, true
			}
			lines = append(lines, protocol.DiffLine{
				Op:        string(l.Op),
				Text:      l.Text,
				NoNewline: l.NoNewline,
			})
		}
		out = append(out, protocol.DiffHunk{
			ID:       h.ID,
			OldStart: h.OldStart,
			OldLines: h.OldLines,
			NewStart: h.NewStart,
			NewLines: h.NewLines,
			Lines:    lines,
		})
	}
	return out, false
}

func mapChangesError(err error) error {
	if err == nil {
		return nil
	}
	if rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err); ok {
		return rpcErr
	}
	switch {
	case errors.Is(err, snapshot.ErrExternalModification):
		return &jsonrpc.RPCError{Code: protocol.ErrCodeFSConflict, Message: err.Error()}
	case errors.Is(err, snapshot.ErrStaleHunk), errors.Is(err, snapshot.ErrTurnSuperseded):
		return &jsonrpc.RPCError{Code: protocol.ErrCodeChangesStale, Message: err.Error()}
	case errors.Is(err, snapshot.ErrTooLarge), errors.Is(err, diff.ErrTooLarge):
		return &jsonrpc.RPCError{Code: protocol.ErrCodeFSTooLarge, Message: err.Error()}
	case errors.Is(err, snapshot.ErrDisabled), errors.Is(err, snapshot.ErrNotFound), errors.Is(err, snapshot.ErrBinaryUnsupported):
		return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	default:
		return &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: err.Error()}
	}
}
