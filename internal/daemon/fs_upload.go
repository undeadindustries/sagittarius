package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	fsUploadIdleTTL    = time.Hour
	maxActiveFSUploads = 64
)

type daemonStagedUpload struct {
	id         string
	ws         storage.Workspace
	wsKey      string
	isRemote   bool
	ownerKey   string
	ref        protocol.FSRef
	relPath    string
	mu         sync.Mutex
	done       bool
	backend    fsservice.Backend
	session    fsservice.UploadSession
	lastActive atomic.Int64
}

func (u *daemonStagedUpload) touch(now time.Time) {
	u.lastActive.Store(now.UnixNano())
}

func (u *daemonStagedUpload) abortAndClose() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.done {
		return
	}
	u.done = true
	abortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if u.session != nil {
		_ = u.session.Abort(abortCtx)
	}
	if u.backend != nil {
		_ = u.backend.Close()
	}
}

func principalUploadOwner(ctx context.Context) string {
	p := principalFrom(ctx)
	if p.isLocal() {
		return "local"
	}
	return "tcp:" + p.fingerprint
}

func newFSUploadID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "u-" + hex.EncodeToString(b[:]), nil
}

func (s *Server) canonicalUploadWSKey(ref protocol.FSRef) (string, bool, error) {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return "", false, err
	}
	if ws.IsRemote() {
		_, resolvedID, lErr := s.lookupRemoteProfile(ws.HostID)
		if lErr != nil {
			return "", false, lErr
		}
		ws.HostID = resolvedID
		return ws.Key(), true, nil
	}
	return ws.Key(), false, nil
}

func (s *Server) openBackendForUploadBegin(ctx context.Context, ref protocol.FSRef) (fsservice.Backend, storage.Workspace, string, bool, error) {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return nil, storage.Workspace{}, "", false, err
	}
	if !ws.IsRemote() {
		if err := s.requireAuthorizedWorkspace(ws); err != nil {
			return nil, storage.Workspace{}, "", false, err
		}
		wsKey := ws.Key()
		s.maybeScheduleTrashSweep(ref, wsKey, ws.Root)
		if runAsUser := s.resolveRunAsUser(wsKey); runAsUser != "" {
			policy := s.hostPolicyFor(wsKey)
			lease, lErr := s.sudoPool.Acquire(ctx, ws.Root, runAsUser, policy)
			if lErr != nil {
				return nil, storage.Workspace{}, "", false, lErr
			}
			b, oErr := fsservice.OpenHostWithDir(ctx, ws.Root, policy.ProjectDirName, lease, lease.Release)
			if oErr != nil {
				return nil, storage.Workspace{}, "", false, enrichPermissionError(oErr, ws, "")
			}
			return b, ws, wsKey, true, nil
		}
		b, oErr := fsservice.OpenLocalWithDir(ws.Root, s.resolveProjectDirName(wsKey), nil)
		if oErr != nil {
			return nil, storage.Workspace{}, "", false, enrichPermissionError(oErr, ws, "")
		}
		return b, ws, wsKey, false, nil
	}

	prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
	if err != nil {
		return nil, storage.Workspace{}, "", false, err
	}
	ws.HostID = resolvedID
	if err := s.requireAuthorizedWorkspace(ws); err != nil {
		return nil, storage.Workspace{}, "", false, err
	}
	if err := s.ensureRemoteBinary(ctx, ws.HostID, prof); err != nil {
		return nil, storage.Workspace{}, "", false, err
	}
	wsKey := ws.Key()
	policy := s.hostPolicyFor(wsKey)
	lease, err := s.remotePool.Acquire(ctx, remote.AcquireRequest{
		HostID:    ws.HostID,
		Root:      ws.Root,
		RunAsUser: s.resolveRunAsUser(wsKey),
		Profile:   prof,
		Policy:    policy,
	})
	if err != nil {
		return nil, storage.Workspace{}, "", false, err
	}
	s.maybeScheduleTrashSweep(ref, wsKey, "")
	b, oErr := fsservice.OpenHostWithDir(ctx, ws.Root, policy.ProjectDirName, lease, func() {
		lease.Release()
	})
	if oErr != nil {
		return nil, storage.Workspace{}, "", false, enrichPermissionError(oErr, ws, "")
	}
	return b, ws, wsKey, true, nil
}

// abortFSUploadsForWorkspace closes and removes all staged uploads targeting
// wsKey so elevation changes or project/forget never leave stale handles open.
func (s *Server) abortFSUploadsForWorkspace(wsKey string) {
	if s == nil || strings.TrimSpace(wsKey) == "" {
		return
	}
	var matched []*daemonStagedUpload
	s.mu.Lock()
	for id, up := range s.fsUploads {
		if workspaceKeysMatch(up.wsKey, wsKey) {
			matched = append(matched, up)
			delete(s.fsUploads, id)
		}
	}
	s.mu.Unlock()
	for _, up := range matched {
		up.abortAndClose()
	}
}

// abortFSUploadsForHost closes and removes all staged uploads targeting remote
// hostID when that host profile is removed.
func (s *Server) abortFSUploadsForHost(hostID string) {
	id := strings.TrimSpace(hostID)
	if s == nil || id == "" {
		return
	}
	prefix := "ssh://" + id + "/"
	var matched []*daemonStagedUpload
	s.mu.Lock()
	for upID, up := range s.fsUploads {
		if strings.HasPrefix(up.wsKey, prefix) {
			matched = append(matched, up)
			delete(s.fsUploads, upID)
		}
	}
	s.mu.Unlock()
	for _, up := range matched {
		up.abortAndClose()
	}
}

func (s *Server) sweepExpiredFSUploads(now time.Time) {
	cutoff := now.Add(-fsUploadIdleTTL).UnixNano()
	var expired []*daemonStagedUpload
	s.mu.Lock()
	for id, up := range s.fsUploads {
		if up.lastActive.Load() < cutoff {
			expired = append(expired, up)
			delete(s.fsUploads, id)
		}
	}
	s.mu.Unlock()
	for _, up := range expired {
		up.abortAndClose()
	}
}

func (s *Server) handleFSWriteBegin(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSWriteBeginParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSWriteBegin, in.Ref, raw); handled {
		return fwd, err
	}

	s.sweepExpiredFSUploads(time.Now())

	s.mu.Lock()
	activeCount := len(s.fsUploads)
	s.mu.Unlock()
	if activeCount >= maxActiveFSUploads {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeFSTooLarge,
			Message: "too many concurrent staged uploads; abort or finish active uploads first",
		}
	}

	b, ws, wsKey, isRemote, err := s.openBackendForUploadBegin(ctx, in.Ref)
	if err != nil {
		return nil, err
	}
	if isRemote {
		releaseSem, sErr := s.acquireRemoteFSSlot(ctx, wsKey)
		if sErr != nil {
			_ = b.Close()
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: sErr.Error()}
		}
		defer releaseSem()
	}

	upSess, err := b.BeginUpload(ctx, in)
	if err != nil {
		_ = b.Close()
		return nil, enrichPermissionError(err, ws, in.Path)
	}

	id, err := newFSUploadID()
	if err != nil {
		_ = upSess.Abort(context.Background())
		_ = b.Close()
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: err.Error()}
	}

	entry := &daemonStagedUpload{
		id:       id,
		ws:       ws,
		wsKey:    wsKey,
		isRemote: isRemote,
		ownerKey: principalUploadOwner(ctx),
		ref:      in.Ref,
		relPath:  in.Path,
		backend:  b,
		session:  upSess,
	}
	entry.touch(time.Now())

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		entry.abortAndClose()
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeDaemonDraining, Message: "daemon is shutting down"}
	}
	if s.fsUploads == nil {
		s.fsUploads = make(map[string]*daemonStagedUpload)
	}
	s.fsUploads[id] = entry
	s.mu.Unlock()

	return &protocol.FSWriteBeginResult{UploadID: id}, nil
}

func (s *Server) lookupVerifiedUpload(ctx context.Context, ref protocol.FSRef, uploadID string, remove bool) (*daemonStagedUpload, error) {
	if uploadID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "uploadId is required"}
	}
	wsKey, _, err := s.canonicalUploadWSKey(ref)
	if err != nil {
		return nil, err
	}
	callerOwner := principalUploadOwner(ctx)

	s.mu.Lock()
	up, ok := s.fsUploads[uploadID]
	if !ok {
		s.mu.Unlock()
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "unknown or expired uploadId"}
	}
	if up.ownerKey != callerOwner || up.wsKey != wsKey {
		s.mu.Unlock()
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodePermissionDenied, Message: "uploadId does not belong to this workspace or caller"}
	}
	if remove {
		delete(s.fsUploads, uploadID)
	}
	s.mu.Unlock()
	return up, nil
}

func (s *Server) handleFSWriteChunk(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSWriteChunkParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSWriteChunk, in.Ref, raw); handled {
		return fwd, err
	}

	up, err := s.lookupVerifiedUpload(ctx, in.Ref, in.UploadID, false)
	if err != nil {
		return nil, err
	}
	if up.isRemote {
		releaseSem, sErr := s.acquireRemoteFSSlot(ctx, up.wsKey)
		if sErr != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: sErr.Error()}
		}
		defer releaseSem()
	}

	up.mu.Lock()
	defer up.mu.Unlock()
	if up.done {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "upload is already finalized"}
	}
	if err := up.session.WriteChunk(ctx, in.Offset, in.Data); err != nil {
		return nil, enrichPermissionError(err, up.ws, up.relPath)
	}
	up.touch(time.Now())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleFSWriteCommit(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSWriteCommitParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSWriteCommit, in.Ref, raw); handled {
		return fwd, err
	}

	up, err := s.lookupVerifiedUpload(ctx, in.Ref, in.UploadID, true)
	if err != nil {
		return nil, err
	}
	if up.isRemote {
		releaseSem, sErr := s.acquireRemoteFSSlot(ctx, up.wsKey)
		if sErr != nil {
			up.abortAndClose()
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: sErr.Error()}
		}
		defer releaseSem()
	}

	regs, targetGuessAbs := s.workspaceFileStateRegistries(up.ref, up.relPath)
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

	up.mu.Lock()
	if up.done {
		up.mu.Unlock()
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "upload is already finalized"}
	}
	up.done = true
	res, cErr := up.session.Commit(ctx)
	_ = up.backend.Close()
	up.mu.Unlock()
	if cErr != nil {
		return nil, enrichPermissionError(cErr, up.ws, up.relPath)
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
	s.emitWorkspaceFilesChanged(up.ref, []string{res.Entry.Path})
	return res, nil
}

func (s *Server) handleFSWriteAbort(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSWriteAbortParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if fwd, handled, err := s.maybeForwardBrainRemoteFS(ctx, protocol.MethodFSWriteAbort, in.Ref, raw); handled {
		return fwd, err
	}

	if in.UploadID == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "uploadId is required"}
	}
	wsKey, _, err := s.canonicalUploadWSKey(in.Ref)
	if err != nil {
		return nil, err
	}
	callerOwner := principalUploadOwner(ctx)

	s.mu.Lock()
	up, ok := s.fsUploads[in.UploadID]
	if !ok {
		s.mu.Unlock()
		return protocol.OKResult{OK: true}, nil
	}
	if up.ownerKey != callerOwner || up.wsKey != wsKey {
		s.mu.Unlock()
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodePermissionDenied, Message: "uploadId does not belong to this workspace or caller"}
	}
	delete(s.fsUploads, in.UploadID)
	s.mu.Unlock()

	up.abortAndClose()
	return protocol.OKResult{OK: true}, nil
}
