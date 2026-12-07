package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const maxRemoteFSConcurrency = 4

func (s *Server) registerFSHandlers(conn *jsonrpc.Conn) {
	s.registerGuarded(conn, protocol.MethodFSList, s.handleFSList)
	s.registerGuarded(conn, protocol.MethodFSStat, s.handleFSStat)
	s.registerGuarded(conn, protocol.MethodFSStatBatch, s.handleFSStatBatch)
	s.registerGuarded(conn, protocol.MethodFSRead, s.handleFSRead)
	s.registerGuarded(conn, protocol.MethodFSIndex, s.handleFSIndex)
	s.registerGuarded(conn, protocol.MethodFSGitStatus, s.handleFSGitStatus)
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
	return b.List(ctx, in)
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
	return b.Stat(ctx, in)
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
	return b.StatBatch(ctx, in)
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
	return b.Read(ctx, in)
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
	return b.Index(ctx)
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
	return b.GitStatus(ctx)
}

func (s *Server) openFSBackend(ctx context.Context, ref protocol.FSRef, needGitEnv bool) (fsservice.Backend, error) {
	ws, err := s.resolveWorkspaceArg(ref.HostID, ref.Root, "ref.root")
	if err != nil {
		return nil, err
	}
	if !ws.IsRemote() {
		var baseEnv []string
		if needGitEnv && !s.opts.SkipLoginShellEnv && s.envCache != nil {
			baseEnv, _ = s.envCache.Get(ctx, ws.Root)
		}
		return fsservice.OpenLocal(ws.Root, baseEnv)
	}

	prof, resolvedID, err := s.lookupRemoteProfile(ws.HostID)
	if err != nil {
		return nil, err
	}
	ws.HostID = resolvedID
	if err := s.ensureRemoteBinary(ctx, ws.HostID, prof); err != nil {
		return nil, err
	}

	releaseSem, err := s.acquireRemoteFSSlot(ctx, ws.Key())
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: err.Error()}
	}

	gSnap, _ := s.storeReg.Global().Snapshot()
	policy := protocol.HostPolicy{
		BoundaryEnforced: config.ProjectBoundaryEnforced(gSnap, nil),
	}
	lease, err := s.remotePool.Acquire(ctx, remote.AcquireRequest{
		HostID:  ws.HostID,
		Root:    ws.Root,
		Profile: prof,
		Policy:  policy,
	})
	if err != nil {
		releaseSem()
		return nil, err
	}
	return fsservice.OpenHost(ctx, ws.Root, lease, func() {
		lease.Release()
		releaseSem()
	})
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
		return nil, true, err
	}
	return resBytes, true, nil
}
