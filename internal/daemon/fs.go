package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	maxRemoteFSConcurrency = 4
	trashSweepInterval     = time.Hour
	trashSweepTimeout      = 15 * time.Second
)

func (s *Server) registerFSHandlers(conn *jsonrpc.Conn) {
	s.registerGuarded(conn, protocol.MethodFSList, s.handleFSList)
	s.registerGuarded(conn, protocol.MethodFSStat, s.handleFSStat)
	s.registerGuarded(conn, protocol.MethodFSStatBatch, s.handleFSStatBatch)
	s.registerGuarded(conn, protocol.MethodFSRead, s.handleFSRead)
	s.registerGuarded(conn, protocol.MethodFSIndex, s.handleFSIndex)
	s.registerGuarded(conn, protocol.MethodFSGitStatus, s.handleFSGitStatus)
	s.registerGuarded(conn, protocol.MethodFSGitDiff, s.handleFSGitDiff)
	s.registerGuarded(conn, protocol.MethodFSGitBranches, s.handleFSGitBranches)
	s.registerGuarded(conn, protocol.MethodFSGitCheckout, s.handleFSGitCheckout)
	s.registerGuarded(conn, protocol.MethodFSCreate, s.handleFSCreate)
	s.registerGuarded(conn, protocol.MethodFSWrite, s.handleFSWrite)
	s.registerGuarded(conn, protocol.MethodFSWriteBegin, s.handleFSWriteBegin)
	s.registerGuarded(conn, protocol.MethodFSWriteChunk, s.handleFSWriteChunk)
	s.registerGuarded(conn, protocol.MethodFSWriteCommit, s.handleFSWriteCommit)
	s.registerGuarded(conn, protocol.MethodFSWriteAbort, s.handleFSWriteAbort)
	s.registerGuarded(conn, protocol.MethodFSRename, s.handleFSRename)
	s.registerGuarded(conn, protocol.MethodFSCopy, s.handleFSCopy)
	s.registerGuarded(conn, protocol.MethodFSCopyAcross, s.handleFSCopyAcross)
	s.registerGuarded(conn, protocol.MethodFSTrash, s.handleFSTrash)
	s.registerGuarded(conn, protocol.MethodFSRestore, s.handleFSRestore)
	s.registerGuarded(conn, protocol.MethodFSTrashList, s.handleFSTrashList)
	s.registerGuarded(conn, protocol.MethodFSTrashPurge, s.handleFSTrashPurge)
	s.registerGuarded(conn, protocol.MethodFSWatch, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleFSWatch(ctx, conn, raw)
	})
	s.registerGuarded(conn, protocol.MethodFSUnwatch, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleFSUnwatch(ctx, conn, raw)
	})
}

func (s *Server) handleFSList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSListParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSList, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.List(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.Path, err)
	}
	return res, nil
}

func (s *Server) handleFSStat(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSStatParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSStat, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Stat(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.Path, err)
	}
	return res, nil
}

func (s *Server) handleFSStatBatch(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSStatBatchParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSStatBatch, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.StatBatch(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	return res, nil
}

func (s *Server) handleFSRead(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSReadParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSRead, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Read(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.Path, err)
	}
	return res, nil
}

func (s *Server) handleFSIndex(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSIndexParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSIndex, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Index(ctx)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	return res, nil
}

func (s *Server) handleFSGitStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSGitStatusParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSGitStatus, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.GitStatus(ctx)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	return res, nil
}

func (s *Server) handleFSGitDiff(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSGitDiffParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSGitDiff, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.GitDiff(ctx, in.Path, in.Staged)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.Path, err)
	}
	return res, nil
}

func (s *Server) handleFSGitBranches(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSGitBranchesParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSGitBranches, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.GitBranches(ctx)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	return res, nil
}

func (s *Server) handleFSGitCheckout(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSGitCheckoutParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSGitCheckout, in.Ref, raw); handled {
		return fwd, err
	}
	if s.workspaceHasActiveTurn(in.Ref) {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeTurnInProgress,
			Message: "cannot switch branches while an agent turn is running in this project",
		}
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.GitCheckout(ctx, in)
	// Always notify subscribers after a checkout attempt ran: a hook failure or
	// timeout can still have updated HEAD or working-tree files.
	if rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err); err == nil || !ok || rpcErr.Code != jsonrpc.ErrInvalidParams {
		s.emitWorkspaceGitChanged(in.Ref)
	}
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	return res, nil
}

func (s *Server) handleFSCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSCreateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSCreate, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Create(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.Path, err)
	}
	s.emitWorkspaceFilesChanged(in.Ref, []string{res.Entry.Path})
	return res, nil
}

func (s *Server) handleFSWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSWriteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSWrite, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()

	// Acquire FileStateRegistry path locks on live sessions sharing this
	// workspace so concurrent agent write_file/edit_file calls serialize cleanly
	// and mark prior agent reads stale ("user").
	regs, targetGuessAbs := s.workspaceFileStateRegistries(in.Ref, in.Path)
	unlocks := make([]func(), 0, len(regs))
	if targetGuessAbs != "" {
		for _, reg := range regs {
			unlocks = append(unlocks, reg.LockPath(targetGuessAbs))
		}
	}
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()

	res, err := b.Write(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.Path, err)
	}
	recordAbs := res.AbsPath
	if recordAbs == "" {
		recordAbs = targetGuessAbs
	}
	if recordAbs != "" {
		for _, reg := range regs {
			reg.RecordWrite("user", recordAbs)
		}
	}
	s.emitWorkspaceFilesChanged(in.Ref, []string{res.Entry.Path})
	return res, nil
}

func (s *Server) workspaceFileStateRegistries(ref protocol.FSRef, relPath string) ([]*tools.FileStateRegistry, string) {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return nil, ""
	}
	if ws.HostID != "" {
		if _, resolvedID, lErr := s.lookupRemoteProfile(ws.HostID); lErr == nil {
			ws.HostID = resolvedID
		}
	}
	targetKey := ws.Key()
	cleanRel, cErr := fsservice.CleanRelPath(relPath, false, false)
	var guessAbs string
	if cErr == nil && cleanRel != "" {
		if ws.IsRemote() {
			guessAbs = strings.TrimRight(ws.Root, "/") + "/" + cleanRel
		} else {
			guessAbs = filepath.Join(ws.Root, filepath.FromSlash(cleanRel))
		}
	}

	type sessionReg struct {
		id  string
		reg *tools.FileStateRegistry
	}
	s.mu.Lock()
	var pairs []sessionReg
	for sid, ms := range s.sessions {
		if ms == nil || ms.eng == nil || ms.eng.Workspace.Key() != targetKey {
			continue
		}
		if ms.eng.Runtime != nil && ms.eng.Runtime.FileState() != nil {
			pairs = append(pairs, sessionReg{id: sid, reg: ms.eng.Runtime.FileState()})
		}
	}
	s.mu.Unlock()

	slices.SortFunc(pairs, func(a, b sessionReg) int {
		return strings.Compare(a.id, b.id)
	})
	regs := make([]*tools.FileStateRegistry, 0, len(pairs))
	seen := make(map[*tools.FileStateRegistry]bool, len(pairs))
	for _, p := range pairs {
		if !seen[p.reg] {
			seen[p.reg] = true
			regs = append(regs, p.reg)
		}
	}
	return regs, guessAbs
}

func (s *Server) handleFSRename(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSRenameParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSRename, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Rename(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.To, err)
	}
	s.emitWorkspaceFilesChanged(in.Ref, []string{in.From, res.Entry.Path})
	return res, nil
}

func (s *Server) handleFSCopy(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSCopyParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSCopy, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Copy(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, in.To, err)
	}
	s.emitWorkspaceFilesChanged(in.Ref, []string{res.Entry.Path})
	return res, nil
}

func (s *Server) handleFSTrash(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSTrashParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSTrash, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Trash(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	paths := make([]string, 0, len(res.Items))
	for _, it := range res.Items {
		paths = append(paths, it.Path)
	}
	s.emitWorkspaceFilesChanged(in.Ref, paths)
	return res, nil
}

func (s *Server) handleFSRestore(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSRestoreParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSRestore, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.Restore(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	if len(res.Restored) > 0 {
		paths := make([]string, 0, len(res.Restored))
		for _, it := range res.Restored {
			paths = append(paths, it.Path)
		}
		s.emitWorkspaceFilesChanged(in.Ref, paths)
	}
	return res, nil
}

func (s *Server) handleFSTrashList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSTrashListParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSTrashList, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.TrashList(ctx)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	return res, nil
}

func (s *Server) handleFSTrashPurge(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSTrashPurgeParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSTrashPurge, in.Ref, raw); handled {
		return fwd, err
	}
	b, err := s.openFSBackend(ctx, in.Ref, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	res, err := b.TrashPurge(ctx, in)
	if err != nil {
		return nil, s.enrichFSError(in.Ref, "", err)
	}
	return res, nil
}

func (s *Server) enrichFSError(ref protocol.FSRef, targetPath string, err error) error {
	if err == nil {
		return nil
	}
	ws, wErr := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if wErr != nil {
		ws = storage.Workspace{HostID: strings.TrimSpace(ref.HostID), Root: strings.TrimSpace(ref.Root)}
	} else if ws.HostID != "" {
		if _, resolvedID, lErr := s.lookupRemoteProfile(ws.HostID); lErr == nil {
			ws.HostID = resolvedID
		}
	}
	return enrichPermissionError(err, ws, targetPath)
}

func (s *Server) openFSBackend(ctx context.Context, ref protocol.FSRef, needGitEnv bool) (fsservice.Backend, error) {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return nil, err
	}
	if !ws.IsRemote() {
		if err := s.requireAuthorizedWorkspace(ws); err != nil {
			return nil, err
		}
		wsKey := ws.Key()
		s.maybeScheduleTrashSweep(ref, wsKey, ws.Root)
		if runAsUser := s.resolveRunAsUser(wsKey); runAsUser != "" {
			policy := s.hostPolicyFor(wsKey)
			lease, lErr := s.sudoPool.Acquire(ctx, ws.Root, runAsUser, policy)
			if lErr != nil {
				return nil, lErr
			}
			b, bErr := fsservice.OpenHostWithDir(ctx, ws.Root, policy.ProjectDirName, lease, lease.Release)
			if bErr != nil {
				return nil, enrichPermissionError(bErr, ws, "")
			}
			return b, nil
		}
		var baseEnv []string
		if needGitEnv && !s.opts.SkipLoginShellEnv && s.envCache != nil {
			baseEnv, _ = s.envCache.Get(ctx, ws.Root)
		}
		b, bErr := fsservice.OpenLocalWithDir(ws.Root, s.resolveProjectDirName(wsKey), baseEnv)
		if bErr != nil {
			return nil, enrichPermissionError(bErr, ws, "")
		}
		return b, nil
	}

	prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
	if err != nil {
		return nil, err
	}
	ws.HostID = resolvedID
	if err := s.requireAuthorizedWorkspace(ws); err != nil {
		return nil, err
	}
	if err := s.ensureRemoteBinary(ctx, ws.HostID, prof); err != nil {
		return nil, err
	}

	wsKey := ws.Key()
	releaseSem, err := s.acquireRemoteFSSlot(ctx, wsKey)
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: err.Error()}
	}

	policy := s.hostPolicyFor(wsKey)
	lease, err := s.remotePool.Acquire(ctx, remote.AcquireRequest{
		HostID:    ws.HostID,
		Root:      ws.Root,
		RunAsUser: s.resolveRunAsUser(wsKey),
		Profile:   prof,
		Policy:    policy,
	})
	if err != nil {
		releaseSem()
		return nil, err
	}
	s.maybeScheduleTrashSweep(ref, wsKey, "")
	b, bErr := fsservice.OpenHostWithDir(ctx, ws.Root, policy.ProjectDirName, lease, func() {
		lease.Release()
		releaseSem()
	})
	if bErr != nil {
		return nil, enrichPermissionError(bErr, ws, "")
	}
	return b, nil
}

func (s *Server) maybeScheduleTrashSweep(ref protocol.FSRef, wsKey, localRoot string) {
	if s.closed.Load() || s.bgCtx == nil || s.bgCtx.Err() != nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	if s.lastTrashSweep == nil {
		s.lastTrashSweep = make(map[string]time.Time)
	}
	if prev, ok := s.lastTrashSweep[wsKey]; ok && now.Sub(prev) < trashSweepInterval {
		s.mu.Unlock()
		return
	}
	s.lastTrashSweep[wsKey] = now
	s.bgWg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.bgWg.Done()
		tctx, cancel := context.WithTimeout(s.bgCtx, trashSweepTimeout)
		defer cancel()

		var gSnap, pSnap *config.Settings
		if s.storeReg != nil {
			gSnap, _ = s.storeReg.Global().Snapshot()
			if localRoot != "" && s.resolveRunAsUser(wsKey) == "" {
				if ps, pErr := s.storeReg.Project(localRoot); pErr == nil && ps != nil {
					pSnap, _ = ps.Snapshot()
				}
			}
		}
		days := gSnap.EffectiveFilesTrashRetentionDays()
		maxMB := gSnap.EffectiveFilesTrashMaxMB()
		if pSnap != nil {
			if pf := pSnap.Files(); pf.TrashRetentionDays != nil {
				days = pSnap.EffectiveFilesTrashRetentionDays()
			}
			if pf := pSnap.Files(); pf.TrashMaxMB != nil {
				maxMB = pSnap.EffectiveFilesTrashMaxMB()
			}
		}
		retention := time.Duration(days) * 24 * time.Hour
		maxBytes := int64(maxMB) * 1024 * 1024

		b, err := s.openFSBackendNoSweep(tctx, ref)
		if err != nil {
			return
		}
		defer func() { _ = b.Close() }()
		_ = b.SweepTrash(tctx, retention, maxBytes)
		s.sweepExpiredFSUploads(time.Now())
	}()
}

func (s *Server) openFSBackendNoSweep(ctx context.Context, ref protocol.FSRef) (fsservice.Backend, error) {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return nil, err
	}
	if !ws.IsRemote() {
		if err := s.requireAuthorizedWorkspace(ws); err != nil {
			return nil, err
		}
		wsKey := ws.Key()
		if runAsUser := s.resolveRunAsUser(wsKey); runAsUser != "" {
			policy := s.hostPolicyFor(wsKey)
			lease, lErr := s.sudoPool.Acquire(ctx, ws.Root, runAsUser, policy)
			if lErr != nil {
				return nil, lErr
			}
			b, bErr := fsservice.OpenHostWithDir(ctx, ws.Root, policy.ProjectDirName, lease, lease.Release)
			if bErr != nil {
				return nil, bErr
			}
			return b, nil
		}
		return fsservice.OpenLocalWithDir(ws.Root, s.resolveProjectDirName(wsKey), nil)
	}
	prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
	if err != nil {
		return nil, err
	}
	ws.HostID = resolvedID
	if err := s.requireAuthorizedWorkspace(ws); err != nil {
		return nil, err
	}
	if err := s.ensureRemoteBinary(ctx, ws.HostID, prof); err != nil {
		return nil, err
	}
	wsKey := ws.Key()
	releaseSem, err := s.acquireRemoteFSSlot(ctx, wsKey)
	if err != nil {
		return nil, err
	}
	policy := s.hostPolicyFor(wsKey)
	lease, err := s.remotePool.Acquire(ctx, remote.AcquireRequest{
		HostID:    ws.HostID,
		Root:      ws.Root,
		RunAsUser: s.resolveRunAsUser(wsKey),
		Profile:   prof,
		Policy:    policy,
	})
	if err != nil {
		releaseSem()
		return nil, err
	}
	return fsservice.OpenHostWithDir(ctx, ws.Root, policy.ProjectDirName, lease, func() {
		lease.Release()
		releaseSem()
	})
}

func (s *Server) workspaceSessions(ref protocol.FSRef) []*managedSession {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return nil
	}
	if ws.HostID != "" {
		if _, resolvedID, lErr := s.lookupRemoteProfile(ws.HostID); lErr == nil {
			ws.HostID = resolvedID
		}
	}
	targetKey := ws.Key()

	s.mu.Lock()
	targets := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		if ms != nil && ms.eng != nil && ms.eng.Workspace.Key() == targetKey {
			targets = append(targets, ms)
		}
	}
	s.mu.Unlock()
	return targets
}

func (s *Server) workspaceHasActiveTurn(ref protocol.FSRef) bool {
	for _, ms := range s.workspaceSessions(ref) {
		ms.mu.Lock()
		busy := ms.activeTurnID != ""
		ms.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}

func (s *Server) emitWorkspaceGitChanged(ref protocol.FSRef) {
	for _, ms := range s.workspaceSessions(ref) {
		ms.emitCurrentStatus()
		ms.emit(protocol.Event{
			Type:       protocol.EventFilesChanged,
			GitChanged: true,
			Overflow:   true,
		})
	}
}

func (s *Server) emitWorkspaceFilesChanged(ref protocol.FSRef, relPaths []string) {
	if len(relPaths) == 0 {
		return
	}
	for _, ms := range s.workspaceSessions(ref) {
		ms.emit(protocol.Event{
			Type:  protocol.EventFilesChanged,
			Paths: relPaths,
		})
	}
}

func (s *Server) acquireRemoteFSSlot(ctx context.Context, key string) (func(), error) {
	s.mu.Lock()
	if s.fsSems == nil {
		s.fsSems = make(map[string]chan struct{})
	}
	sem, ok := s.fsSems[key]
	if !ok {
		sem = make(chan struct{}, maxRemoteFSConcurrency)
		s.fsSems[key] = sem
	}
	s.mu.Unlock()

	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) maybeForwardBrainRemoteFS(ctx context.Context, method string, ref protocol.FSRef, raw json.RawMessage) (any, bool, error) {
	if strings.TrimSpace(ref.HostID) == "" && !storage.IsRemoteWorkspaceKey(ref.Root) {
		return nil, false, nil
	}
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return nil, true, err
	}
	if !ws.IsRemote() {
		return nil, false, nil
	}
	prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
	if err != nil {
		return nil, true, err
	}
	if !prof.BrainRemote.Enabled {
		return nil, false, nil
	}
	ws.HostID = resolvedID
	peer, err := s.getBrainPeer(ctx, ws.HostID, prof)
	if err != nil {
		return nil, true, err
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, true, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	payload["ref"] = map[string]any{"root": ws.Root}

	resBytes, err := peer.cli.CallRaw(ctx, method, payload)
	if err != nil {
		if client.IsRPCErrorCode(err, jsonrpc.ErrMethodNotFound) {
			return nil, true, &jsonrpc.RPCError{
				Code:    protocol.ErrCodeHostVersionSkew,
				Message: fmt.Sprintf("update Sagittarius on %s to browse files", ws.HostID),
			}
		}
		return nil, true, enrichPermissionError(err, ws, "")
	}
	return resBytes, true, nil
}

// lookupProjectSlug finds key in a storage.ListProjects map, matching
// case-insensitively on Windows where projectRegistry lowercases stored keys.
func lookupProjectSlug(projects map[string]string, key string) (string, bool) {
	if slug, ok := projects[key]; ok {
		return slug, true
	}
	if runtime.GOOS == "windows" {
		slug, ok := projects[strings.ToLower(key)]
		return slug, ok
	}
	return "", false
}

// requireAuthorizedWorkspace rejects fs/* requests targeting arbitrary
// directories that have neither an active session nor a registration in
// projects.json (via project/open). This prevents CapRead clients or untrusted
// callers from reading arbitrary host paths outside known workspaces.
func (s *Server) requireAuthorizedWorkspace(ws storage.Workspace) error {
	wantKey := ws.Key()
	s.mu.Lock()
	for _, ms := range s.sessions {
		if ms.workspaceKey() == wantKey {
			s.mu.Unlock()
			return nil
		}
	}
	s.mu.Unlock()

	projects, err := storage.ListProjects()
	if err == nil {
		if _, ok := lookupProjectSlug(projects, wantKey); ok {
			return nil
		}
	}
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodeWorkspaceReq,
		Message: fmt.Sprintf("workspace %q is not an open or registered project; call project/open first", wantKey),
	}
}
