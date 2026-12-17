package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	copyAcrossBufferBytes     = 256 * 1024
	copyAcrossRollbackTimeout = 10 * time.Second
	copyAcrossUniqueNameLimit = 10000
	copyAcrossTempPrefix      = ".sag-tmp-"
)

type copyAcrossOptions struct {
	maxEntries        int
	maxBytes          int64
	confirmBytes      int64
	failDstPath       map[string]error
	corruptCutDstHash map[string]bool
}

func defaultCopyAcrossOptions() copyAcrossOptions {
	return copyAcrossOptions{
		maxEntries:   protocol.MaxFSCopyEntries,
		maxBytes:     protocol.MaxFSCopyBytes,
		confirmBytes: protocol.LargeFSCopyConfirmBytes,
	}
}

type localCopyFile struct {
	srcRel string
	subRel string
	size   int64
	mode   fs.FileMode
}

type localCopyRoot struct {
	srcRel             string
	name               string
	isDir              bool
	dirMode            fs.FileMode
	subDirs            []localCopySubDir
	files              []localCopyFile
	hasSkippedSymlinks bool
}

type localCopySubDir struct {
	subRel string
	mode   fs.FileMode
}

type localCopyPlan struct {
	roots           []localCopyRoot
	totalEntries    int
	totalFiles      int
	totalBytes      int64
	skippedSymlinks []string
}

func (s *Server) handleFSCopyAcross(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.FSCopyAcrossParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	return s.execFSCopyAcross(ctx, in, raw, defaultCopyAcrossOptions())
}

func (s *Server) execFSCopyAcross(
	ctx context.Context,
	in protocol.FSCopyAcrossParams,
	raw json.RawMessage,
	opts copyAcrossOptions,
) (any, error) {
	srcWS, err := s.resolveWorkspaceArg(in.SrcRef.HostID, in.SrcRef.Root, "srcRef.root")
	if err != nil {
		return nil, err
	}
	dstWS, err := s.resolveWorkspaceArg(in.DstRef.HostID, in.DstRef.Root, "dstRef.root")
	if err != nil {
		return nil, err
	}

	if srcWS.IsRemote() || dstWS.IsRemote() {
		// Fail closed on any local workspace before routing or declining.
		if !srcWS.IsRemote() {
			if err := s.requireAuthorizedWorkspace(srcWS); err != nil {
				return nil, err
			}
		}
		if !dstWS.IsRemote() {
			if err := s.requireAuthorizedWorkspace(dstWS); err != nil {
				return nil, err
			}
		}

		// Same brain-remote host -> same brain-remote host: forward directly to
		// the remote daemon so file bytes never traverse the SSH/JSON-RPC client.
		if srcWS.IsRemote() && dstWS.IsRemote() {
			srcProf, srcResolvedID, err := s.lookupRemoteProfile(srcWS.HostID)
			if err != nil {
				return nil, err
			}
			_, dstResolvedID, err := s.lookupRemoteProfile(dstWS.HostID)
			if err != nil {
				return nil, err
			}
			if srcResolvedID == dstResolvedID && srcProf.BrainRemote.Enabled {
				peer, err := s.getBrainPeer(ctx, srcResolvedID, srcProf)
				if err != nil {
					return nil, err
				}
				var payload map[string]any
				if len(raw) > 0 {
					if err := json.Unmarshal(raw, &payload); err != nil {
						return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
					}
				} else {
					enc, err := json.Marshal(in)
					if err != nil {
						return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: err.Error()}
					}
					if err := json.Unmarshal(enc, &payload); err != nil {
						return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: err.Error()}
					}
				}
				payload["srcRef"] = map[string]any{"root": srcWS.Root}
				payload["dstRef"] = map[string]any{"root": dstWS.Root}

				resBytes, err := peer.cli.CallRaw(ctx, protocol.MethodFSCopyAcross, payload)
				if err != nil {
					if client.IsRPCErrorCode(err, jsonrpc.ErrMethodNotFound) {
						return nil, &jsonrpc.RPCError{
							Code:    jsonrpc.ErrMethodNotFound,
							Message: fmt.Sprintf("remote host %s does not support fs/copyAcross fast path", srcResolvedID),
						}
					}
					return nil, err
				}
				return resBytes, nil
			}
		}

		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrMethodNotFound,
			Message: "fs/copyAcross fast path requires two local workspaces or two workspaces on the same brain-remote host",
		}
	}

	if err := s.requireAuthorizedWorkspace(srcWS); err != nil {
		return nil, err
	}
	if err := s.requireAuthorizedWorkspace(dstWS); err != nil {
		return nil, err
	}
	if s.resolveRunAsUser(srcWS.Key()) != "" || s.resolveRunAsUser(dstWS.Key()) != "" {
		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrMethodNotFound,
			Message: "fs/copyAcross fast path does not run for elevated sudo -u workspaces",
		}
	}

	s.maybeScheduleTrashSweep(in.SrcRef, srcWS.Key(), srcWS.Root)
	s.maybeScheduleTrashSweep(in.DstRef, dstWS.Key(), dstWS.Root)

	srcProjDir := s.resolveProjectDirName(srcWS.Key())
	dstProjDir := s.resolveProjectDirName(dstWS.Key())

	srcBackendIface, err := fsservice.OpenLocalWithDir(srcWS.Root, srcProjDir, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Best-effort descriptor close on handler exit.
		_ = srcBackendIface.Close()
	}()
	srcBackend, ok := srcBackendIface.(*fsservice.LocalBackend)
	if !ok {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: "unexpected local source backend type"}
	}

	dstBackendIface, err := fsservice.OpenLocalWithDir(dstWS.Root, dstProjDir, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Best-effort descriptor close on handler exit.
		_ = dstBackendIface.Close()
	}()
	dstBackend, ok := dstBackendIface.(*fsservice.LocalBackend)
	if !ok {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: "unexpected local destination backend type"}
	}

	srcRoot, err := os.OpenRoot(srcBackend.Root())
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: fmt.Sprintf("open source root: %v", err)}
	}
	defer func() {
		// Best-effort os.Root close on handler exit.
		_ = srcRoot.Close()
	}()

	dstRoot, err := os.OpenRoot(dstBackend.Root())
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: fmt.Sprintf("open destination root: %v", err)}
	}
	defer func() {
		// Best-effort os.Root close on handler exit.
		_ = dstRoot.Close()
	}()

	return s.runLocalCopyAcross(ctx, in, srcBackend, dstBackend, srcRoot, dstRoot, srcProjDir, dstProjDir, opts)
}

func (s *Server) runLocalCopyAcross(
	ctx context.Context,
	in protocol.FSCopyAcrossParams,
	srcBackend, dstBackend *fsservice.LocalBackend,
	srcRoot, dstRoot *os.Root,
	srcProjDir, dstProjDir string,
	opts copyAcrossOptions,
) (*protocol.FSCopyAcrossResult, error) {
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode != "copy" && mode != "cut" {
		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("invalid copyAcross mode %q (want copy or cut)", in.Mode),
		}
	}
	policy, err := normalizeCopyAcrossConflictPolicy(in.ConflictPolicy)
	if err != nil {
		return nil, err
	}

	windowsHost := runtime.GOOS == "windows"
	srcPaths, err := cleanAndDedupeCopySrcPaths(in.SrcPaths, srcBackend.Root(), srcRoot, windowsHost, srcProjDir)
	if err != nil {
		return nil, err
	}
	if len(srcPaths) == 0 {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "at least one source path is required"}
	}

	dstDir, err := fsservice.CleanRelPathFor(in.DstDir, true, windowsHost, dstProjDir)
	if err != nil {
		return nil, err
	}
	if dstDir != "" {
		if err := rejectSymlinkAncestors(dstRoot, dstDir); err != nil {
			return nil, err
		}
		if err := checkProtectedCopyPath(dstBackend.Root(), dstDir, dstProjDir); err != nil {
			return nil, err
		}
		if fi, lErr := dstRoot.Lstat(filepath.FromSlash(dstDir)); lErr == nil {
			if fi.Mode()&fs.ModeSymlink != 0 {
				return nil, &jsonrpc.RPCError{Code: protocol.ErrCodePermissionDenied, Message: fmt.Sprintf("destination directory %q cannot be a symlink", dstDir)}
			}
			if !fi.IsDir() {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("destination %q is not a directory", dstDir)}
			}
		} else if !errors.Is(lErr, fs.ErrNotExist) {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: fmt.Sprintf("stat destination %q: %v", dstDir, lErr)}
		}
	}

	sameRoot := srcBackend.Root() == dstBackend.Root()
	if sameRoot {
		for _, sp := range srcPaths {
			if dstDir == sp || strings.HasPrefix(dstDir, sp+"/") {
				return nil, &jsonrpc.RPCError{
					Code:    jsonrpc.ErrInvalidParams,
					Message: fmt.Sprintf("cannot %s %q into itself or its subdirectory %q", mode, sp, dstDir),
				}
			}
		}
	}

	// Phase 1: Plan the transfer, skipping symlinks and enforcing entry/byte caps.
	plan, err := planLocalCopyAcross(ctx, srcRoot, srcPaths, srcProjDir, opts)
	if err != nil {
		return nil, err
	}

	if plan.totalBytes > opts.confirmBytes && !in.ConfirmedLarge {
		return &protocol.FSCopyAcrossResult{
			NeedsConfirm:    true,
			TotalBytes:      plan.totalBytes,
			TotalFiles:      plan.totalFiles,
			SkippedSymlinks: plan.skippedSymlinks,
		}, nil
	}

	if len(plan.roots) == 0 {
		return &protocol.FSCopyAcrossResult{
			TotalBytes:      plan.totalBytes,
			TotalFiles:      plan.totalFiles,
			SkippedSymlinks: plan.skippedSymlinks,
		}, nil
	}

	// Check top-level destination collisions (both against existing entries and
	// duplicate basenames within the same SrcPaths batch) and protected paths
	// before writing.
	topDests := make([]string, len(plan.roots))
	existing := make(map[string]bool, len(plan.roots))
	claimedDst := make(map[string]struct{}, len(plan.roots))
	batchCollision := make([]bool, len(plan.roots))
	var conflicts []string
	conflictSeen := make(map[string]bool, len(plan.roots))
	addConflict := func(dp string) {
		key := copyAcrossDestKey(dp)
		if !conflictSeen[key] {
			conflictSeen[key] = true
			conflicts = append(conflicts, dp)
		}
	}
	for i, r := range plan.roots {
		dp := joinCopyRel(dstDir, r.name)
		if err := checkProtectedCopyPath(dstBackend.Root(), dp, dstProjDir); err != nil {
			return nil, err
		}
		topDests[i] = dp
		dstKey := copyAcrossDestKey(dp)
		if _, dup := claimedDst[dstKey]; dup {
			batchCollision[i] = true
			if policy == "replace" {
				return nil, &jsonrpc.RPCError{
					Code:    jsonrpc.ErrInvalidParams,
					Message: fmt.Sprintf("duplicate destination name in source paths: %q", dp),
				}
			}
			addConflict(dp)
		} else {
			claimedDst[dstKey] = struct{}{}
		}
		if _, lErr := dstRoot.Lstat(filepath.FromSlash(dp)); lErr == nil {
			existing[dp] = true
			addConflict(dp)
		} else if !errors.Is(lErr, fs.ErrNotExist) {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: fmt.Sprintf("stat destination %q: %v", dp, lErr)}
		}
	}

	if len(conflicts) > 0 && policy == "ask" {
		return &protocol.FSCopyAcrossResult{
			TotalBytes:      plan.totalBytes,
			TotalFiles:      plan.totalFiles,
			Conflicts:       conflicts,
			SkippedSymlinks: plan.skippedSymlinks,
		}, nil
	}

	var siblingTaken map[string]bool
	loadSiblings := func() (map[string]bool, error) {
		if siblingTaken != nil {
			return siblingTaken, nil
		}
		siblingTaken = make(map[string]bool)
		dirOS := "."
		if dstDir != "" {
			dirOS = filepath.FromSlash(dstDir)
		}
		f, oErr := dstRoot.Open(dirOS)
		if oErr != nil {
			if !errors.Is(oErr, fs.ErrNotExist) {
				return nil, oErr
			}
		} else {
			entries, rErr := f.ReadDir(-1)
			// Read-only directory handle close.
			_ = f.Close()
			if rErr != nil {
				return nil, rErr
			}
			for _, de := range entries {
				siblingTaken[strings.ToLower(de.Name())] = true
			}
		}
		for _, dp := range topDests {
			siblingTaken[strings.ToLower(path.Base(dp))] = true
		}
		return siblingTaken, nil
	}

	type completedStep struct {
		dstRel   string
		trashIDs []string
	}
	var completedSteps []completedStep

	rollbackSteps := func(extraDest string, extraTrashIDs []string) {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), copyAcrossRollbackTimeout)
		defer rbCancel()
		if extraDest != "" {
			// Best-effort removal of partially created destination during cancel rollback.
			_, _ = dstBackend.Trash(rbCtx, protocol.FSTrashParams{
				Ref:       in.DstRef,
				Paths:     []string{extraDest},
				Permanent: true,
			})
		}
		if len(extraTrashIDs) > 0 {
			// Best-effort restore of replaced destination entries during cancel rollback.
			_, _ = dstBackend.Restore(rbCtx, protocol.FSRestoreParams{
				Ref:       in.DstRef,
				TrashIDs:  extraTrashIDs,
				Overwrite: true,
			})
		}
		for idx := len(completedSteps) - 1; idx >= 0; idx-- {
			step := completedSteps[idx]
			// Best-effort rollback of previously completed top-level entries.
			_, _ = dstBackend.Trash(rbCtx, protocol.FSTrashParams{
				Ref:       in.DstRef,
				Paths:     []string{step.dstRel},
				Permanent: true,
			})
			if len(step.trashIDs) > 0 {
				// Best-effort restore of replaced entries for this step.
				_, _ = dstBackend.Restore(rbCtx, protocol.FSRestoreParams{
					Ref:       in.DstRef,
					TrashIDs:  step.trashIDs,
					Overwrite: true,
				})
			}
		}
	}

	restoreReplacedBestEffort := func(trashIDs []string) {
		if len(trashIDs) == 0 {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.Background(), copyAcrossRollbackTimeout)
		defer rbCancel()
		// Best-effort restore of a replaced destination entry after a failed copy.
		_, _ = dstBackend.Restore(rbCtx, protocol.FSRestoreParams{
			Ref:       in.DstRef,
			TrashIDs:  trashIDs,
			Overwrite: true,
		})
	}

	removePartialDestBestEffort := func(dstRel string) {
		if dstRel == "" {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.Background(), copyAcrossRollbackTimeout)
		defer rbCancel()
		// Best-effort removal of a partially created destination directory before restoring replaced content.
		_, _ = dstBackend.Trash(rbCtx, protocol.FSTrashParams{
			Ref:       in.DstRef,
			Paths:     []string{dstRel},
			Permanent: true,
		})
	}

	res := &protocol.FSCopyAcrossResult{
		TotalBytes:      plan.totalBytes,
		TotalFiles:      plan.totalFiles,
		SkippedSymlinks: plan.skippedSymlinks,
	}

	copyBuf := make([]byte, copyAcrossBufferBytes)
	var trashableSources []string
	var changedDstPaths []string
	var writtenDstFiles []string

	// Phase 2: Stream files directly between *os.Root FDs.
	for i, root := range plan.roots {
		if err := ctx.Err(); err != nil {
			rollbackSteps("", nil)
			return nil, err
		}

		dstRel := topDests[i]
		var itemTrashIDs []string
		var itemReplaced []protocol.FSCopyAcrossTrashedItem

		if existing[dstRel] || batchCollision[i] {
			switch policy {
			case "skip":
				res.SkippedConflicts = append(res.SkippedConflicts, dstRel)
				continue
			case "keep_both":
				taken, tErr := loadSiblings()
				if tErr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: list destination: %v", root.srcRel, tErr))
					continue
				}
				newName := pickUniqueCopyAcrossName(root.name, root.isDir, taken)
				taken[strings.ToLower(newName)] = true
				dstRel = joinCopyRel(dstDir, newName)
				claimedDst[copyAcrossDestKey(dstRel)] = struct{}{}
				if pErr := checkProtectedCopyPath(dstBackend.Root(), dstRel, dstProjDir); pErr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", root.srcRel, pErr))
					continue
				}
			case "replace":
				if sameRoot && dstRel == root.srcRel {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: cannot replace a path with itself", root.srcRel))
					continue
				}
				tr, tErr := dstBackend.Trash(ctx, protocol.FSTrashParams{
					Ref:   in.DstRef,
					Paths: []string{dstRel},
				})
				if tErr != nil {
					if ctx.Err() != nil {
						rollbackSteps("", nil)
						return nil, ctx.Err()
					}
					res.Errors = append(res.Errors, fmt.Sprintf("%s: trash existing destination %q: %v", root.srcRel, dstRel, tErr))
					continue
				}
				for _, it := range tr.Items {
					if it.TrashID != "" {
						p := it.Path
						if p == "" {
							p = dstRel
						}
						itemTrashIDs = append(itemTrashIDs, it.TrashID)
						itemReplaced = append(itemReplaced, protocol.FSCopyAcrossTrashedItem{
							Path:    p,
							TrashID: it.TrashID,
						})
					}
				}
			}
		}

		rootFailed := false
		createdRootDir := false
		var rootWrittenFiles []string

		if root.isDir {
			if parent := path.Dir(dstRel); parent != "." && parent != "" {
				if mErr := dstRoot.MkdirAll(filepath.FromSlash(parent), 0o755); mErr != nil {
					restoreReplacedBestEffort(itemTrashIDs)
					res.Errors = append(res.Errors, fmt.Sprintf("%s: create parent dir %q: %v", root.srcRel, parent, mErr))
					continue
				}
			}
			perm := root.dirMode.Perm()
			if perm == 0 {
				perm = 0o755
			}
			if mErr := dstRoot.Mkdir(filepath.FromSlash(dstRel), perm); mErr != nil {
				restoreReplacedBestEffort(itemTrashIDs)
				res.Errors = append(res.Errors, fmt.Sprintf("%s: create dir %q: %v", root.srcRel, dstRel, mErr))
				continue
			}
			createdRootDir = true

			for _, sd := range root.subDirs {
				if err := ctx.Err(); err != nil {
					rollbackSteps(dstRel, itemTrashIDs)
					return nil, err
				}
				subDst := joinCopyRel(dstRel, sd.subRel)
				subPerm := sd.mode.Perm()
				if subPerm == 0 {
					subPerm = 0o755
				}
				if mErr := dstRoot.MkdirAll(filepath.FromSlash(subDst), subPerm); mErr != nil {
					rootFailed = true
					res.Errors = append(res.Errors, fmt.Sprintf("%s: create dir %q: %v", root.srcRel, subDst, mErr))
				}
			}
		}

		for _, f := range root.files {
			if err := ctx.Err(); err != nil {
				extraDest := ""
				if createdRootDir {
					extraDest = dstRel
				}
				rollbackSteps(extraDest, itemTrashIDs)
				return nil, err
			}
			fileDst := dstRel
			if root.isDir {
				fileDst = joinCopyRel(dstRel, f.subRel)
			}
			if pErr := checkProtectedCopyPath(dstBackend.Root(), fileDst, dstProjDir); pErr != nil {
				rootFailed = true
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", f.srcRel, pErr))
				if !root.isDir {
					restoreReplacedBestEffort(itemTrashIDs)
				}
				continue
			}

			n, fErr := copyFileAcrossRoots(ctx, srcRoot, dstRoot, f, fileDst, mode == "cut", copyBuf, opts)
			if fErr != nil {
				if ctx.Err() != nil {
					extraDest := ""
					if createdRootDir {
						extraDest = dstRel
					}
					rollbackSteps(extraDest, itemTrashIDs)
					return nil, ctx.Err()
				}
				rootFailed = true
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", f.srcRel, fErr))
				if !root.isDir {
					restoreReplacedBestEffort(itemTrashIDs)
				}
				continue
			}
			res.CopiedFiles++
			res.CopiedBytes += n
			rootWrittenFiles = append(rootWrittenFiles, fileDst)
		}

		if rootFailed {
			if root.isDir && len(itemTrashIDs) > 0 {
				if createdRootDir {
					removePartialDestBestEffort(dstRel)
				}
				restoreReplacedBestEffort(itemTrashIDs)
			}
			continue
		}

		res.CreatedPaths = append(res.CreatedPaths, dstRel)
		res.ReplacedItems = append(res.ReplacedItems, itemReplaced...)
		changedDstPaths = append(changedDstPaths, dstRel)
		writtenDstFiles = append(writtenDstFiles, rootWrittenFiles...)
		completedSteps = append(completedSteps, completedStep{
			dstRel:   dstRel,
			trashIDs: itemTrashIDs,
		})
		if mode == "cut" && !root.hasSkippedSymlinks {
			trashableSources = append(trashableSources, root.srcRel)
		}
	}

	// Phase 3: In cut mode, trash sources only when every single file succeeded
	// and verified without error, and the request was not cancelled in flight.
	if err := ctx.Err(); err != nil {
		rollbackSteps("", nil)
		return nil, err
	}
	var changedSrcPaths []string
	if mode == "cut" && len(res.Errors) == 0 && len(trashableSources) > 0 {
		tr, tErr := srcBackend.Trash(ctx, protocol.FSTrashParams{
			Ref:   in.SrcRef,
			Paths: trashableSources,
		})
		if tErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("trash cut sources: %v", tErr))
		} else {
			for idx, it := range tr.Items {
				if it.TrashID == "" {
					continue
				}
				p := it.Path
				if p == "" && idx < len(trashableSources) {
					p = trashableSources[idx]
				}
				res.TrashedSources = append(res.TrashedSources, protocol.FSCopyAcrossTrashedItem{
					Path:    p,
					TrashID: it.TrashID,
				})
				changedSrcPaths = append(changedSrcPaths, p)
			}
		}
	}

	// Coordinate with live sessions sharing dst or src workspaces.
	if len(writtenDstFiles) > 0 {
		regs, _ := s.workspaceFileStateRegistries(in.DstRef, "")
		for _, rel := range writtenDstFiles {
			absPath := filepath.Join(dstBackend.Root(), filepath.FromSlash(rel))
			for _, reg := range regs {
				reg.RecordWrite("user", absPath)
			}
		}
	}
	if len(changedDstPaths) > 0 {
		s.emitWorkspaceFilesChanged(in.DstRef, changedDstPaths)
	}
	if len(changedSrcPaths) > 0 {
		s.emitWorkspaceFilesChanged(in.SrcRef, changedSrcPaths)
	}

	return res, nil
}

func planLocalCopyAcross(
	ctx context.Context,
	srcRoot *os.Root,
	srcPaths []string,
	srcProjDir string,
	opts copyAcrossOptions,
) (*localCopyPlan, error) {
	plan := &localCopyPlan{}

	addEntry := func() error {
		plan.totalEntries++
		if plan.totalEntries > opts.maxEntries {
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodeFSTooLarge,
				Message: fmt.Sprintf("cross-workspace copy exceeds maximum of %d entries", opts.maxEntries),
			}
		}
		return nil
	}

	addBytes := func(sz int64) error {
		if sz > 0 {
			plan.totalBytes += sz
		}
		if plan.totalBytes > opts.maxBytes {
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodeFSTooLarge,
				Message: fmt.Sprintf("cross-workspace copy exceeds maximum size limit (%d bytes)", opts.maxBytes),
			}
		}
		return nil
	}

	var walkDir func(root *localCopyRoot, dirRel, relPrefix string) error
	walkDir = func(root *localCopyRoot, dirRel, relPrefix string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := srcRoot.Open(filepath.FromSlash(dirRel))
		if err != nil {
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("open source directory %q: %v", dirRel, err)}
		}
		entries, rErr := f.ReadDir(-1)
		// Read-only directory handle close.
		_ = f.Close()
		if rErr != nil {
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: fmt.Sprintf("read source directory %q: %v", dirRel, rErr)}
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})

		for _, de := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := de.Name()
			if fsservice.ShouldSkipListingEntryFor(dirRel, name, srcProjDir) {
				if !strings.HasPrefix(strings.ToLower(name), ".sag-tmp-") {
					root.hasSkippedSymlinks = true
				}
				continue
			}
			childRel := dirRel + "/" + name
			childSub := name
			if relPrefix != "" {
				childSub = relPrefix + "/" + name
			}
			lfi, lErr := srcRoot.Lstat(filepath.FromSlash(childRel))
			if lErr != nil {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: fmt.Sprintf("stat source %q: %v", childRel, lErr)}
			}
			switch {
			case lfi.Mode()&fs.ModeSymlink != 0:
				plan.skippedSymlinks = append(plan.skippedSymlinks, childRel)
				root.hasSkippedSymlinks = true
			case lfi.IsDir():
				if err := addEntry(); err != nil {
					return err
				}
				root.subDirs = append(root.subDirs, localCopySubDir{
					subRel: childSub,
					mode:   lfi.Mode(),
				})
				if err := walkDir(root, childRel, childSub); err != nil {
					return err
				}
			case lfi.Mode().IsRegular():
				if err := addEntry(); err != nil {
					return err
				}
				if err := addBytes(lfi.Size()); err != nil {
					return err
				}
				plan.totalFiles++
				root.files = append(root.files, localCopyFile{
					srcRel: childRel,
					subRel: childSub,
					size:   lfi.Size(),
					mode:   lfi.Mode(),
				})
			default:
				return &jsonrpc.RPCError{
					Code:    jsonrpc.ErrInvalidParams,
					Message: fmt.Sprintf("copyAcross %s: unsupported special file type", childRel),
				}
			}
		}
		return nil
	}

	for _, sp := range srcPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lfi, err := srcRoot.Lstat(filepath.FromSlash(sp))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("source path %q not found", sp)}
			}
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: fmt.Sprintf("stat source %q: %v", sp, err)}
		}
		switch {
		case lfi.Mode()&fs.ModeSymlink != 0:
			plan.skippedSymlinks = append(plan.skippedSymlinks, sp)
		case lfi.IsDir():
			if err := addEntry(); err != nil {
				return nil, err
			}
			root := localCopyRoot{
				srcRel:  sp,
				name:    path.Base(sp),
				isDir:   true,
				dirMode: lfi.Mode(),
			}
			if err := walkDir(&root, sp, ""); err != nil {
				return nil, err
			}
			plan.roots = append(plan.roots, root)
		case lfi.Mode().IsRegular():
			if err := addEntry(); err != nil {
				return nil, err
			}
			if err := addBytes(lfi.Size()); err != nil {
				return nil, err
			}
			plan.totalFiles++
			plan.roots = append(plan.roots, localCopyRoot{
				srcRel: sp,
				name:   path.Base(sp),
				isDir:  false,
				files: []localCopyFile{{
					srcRel: sp,
					size:   lfi.Size(),
					mode:   lfi.Mode(),
				}},
			})
		default:
			return nil, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("copyAcross %s: unsupported special file type", sp),
			}
		}
	}

	return plan, nil
}

func copyFileAcrossRoots(
	ctx context.Context,
	srcRoot, dstRoot *os.Root,
	f localCopyFile,
	dstRel string,
	verifyCutHash bool,
	copyBuf []byte,
	opts copyAcrossOptions,
) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if opts.failDstPath != nil {
		if injected, ok := opts.failDstPath[dstRel]; ok && injected != nil {
			return 0, injected
		}
	}

	srcOS := filepath.FromSlash(f.srcRel)
	lfi, err := srcRoot.Lstat(srcOS)
	if err != nil {
		return 0, fmt.Errorf("lstat source %q: %w", f.srcRel, err)
	}
	if lfi.Mode()&fs.ModeSymlink != 0 {
		return 0, fmt.Errorf("source %q is a symlink", f.srcRel)
	}
	if !lfi.Mode().IsRegular() {
		return 0, fmt.Errorf("source %q is not a regular file", f.srcRel)
	}

	srcFile, err := srcRoot.Open(srcOS)
	if err != nil {
		return 0, fmt.Errorf("open source %q: %w", f.srcRel, err)
	}
	defer func() {
		// Read-only source descriptor close.
		_ = srcFile.Close()
	}()

	srcInfo, err := srcFile.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat source %q: %w", f.srcRel, err)
	}
	if !srcInfo.Mode().IsRegular() {
		return 0, fmt.Errorf("source %q is not a regular file", f.srcRel)
	}

	parentRel := path.Dir(dstRel)
	if parentRel != "." && parentRel != "" {
		if mErr := dstRoot.MkdirAll(filepath.FromSlash(parentRel), 0o755); mErr != nil {
			return 0, fmt.Errorf("create parent dir %q: %w", parentRel, mErr)
		}
	}

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return 0, fmt.Errorf("generate temp filename: %w", err)
	}
	tmpName := copyAcrossTempPrefix + hex.EncodeToString(rnd[:])
	tmpRel := tmpName
	if parentRel != "." && parentRel != "" {
		tmpRel = parentRel + "/" + tmpName
	}
	tmpOS := filepath.FromSlash(tmpRel)
	dstOS := filepath.FromSlash(dstRel)

	perm := f.mode.Perm()
	if perm == 0 {
		perm = 0o644
	}
	tmpFile, err := dstRoot.OpenFile(tmpOS, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return 0, fmt.Errorf("create temp file for %q: %w", dstRel, err)
	}

	cleanupTmp := func() {
		// Best-effort temp file cleanup on copy/sync/rename failure.
		_ = dstRoot.Remove(tmpOS)
	}

	var srcHasher hash.Hash
	var reader io.Reader = srcFile
	if verifyCutHash {
		srcHasher = sha256.New()
		reader = io.TeeReader(srcFile, srcHasher)
	}

	written, copyErr := io.CopyBuffer(tmpFile, reader, copyBuf)
	syncErr := tmpFile.Sync()
	closeErr := tmpFile.Close()
	if copyErr != nil {
		cleanupTmp()
		return written, fmt.Errorf("copy %q -> %q: %w", f.srcRel, dstRel, copyErr)
	}
	if syncErr != nil {
		cleanupTmp()
		return written, fmt.Errorf("fsync %q: %w", dstRel, syncErr)
	}
	if closeErr != nil {
		cleanupTmp()
		return written, fmt.Errorf("close %q: %w", dstRel, closeErr)
	}

	if verifyCutHash {
		verifyFile, oErr := dstRoot.Open(tmpOS)
		if oErr != nil {
			cleanupTmp()
			return written, fmt.Errorf("reopen temp file for hash verification %q: %w", dstRel, oErr)
		}
		dstHasher := sha256.New()
		_, hErr := io.CopyBuffer(dstHasher, verifyFile, copyBuf)
		// Read-only descriptor used for disk readback verification.
		_ = verifyFile.Close()
		if hErr != nil {
			cleanupTmp()
			return written, fmt.Errorf("read back temp file for hash verification %q: %w", dstRel, hErr)
		}
		srcSum := srcHasher.Sum(nil)
		dstSum := dstHasher.Sum(nil)
		if opts.corruptCutDstHash != nil && opts.corruptCutDstHash[dstRel] {
			dstSum = []byte{0xde, 0xad, 0xbe, 0xef}
		}
		if !bytes.Equal(srcSum, dstSum) {
			cleanupTmp()
			return written, fmt.Errorf("cut hash mismatch for %q: src=%s dst=%s", dstRel, hex.EncodeToString(srcSum), hex.EncodeToString(dstSum))
		}
	}

	if rErr := dstRoot.Rename(tmpOS, dstOS); rErr != nil {
		cleanupTmp()
		return written, fmt.Errorf("rename temp file to %q: %w", dstRel, rErr)
	}

	return written, nil
}

// rejectSymlinkAncestors walks every component prefix of rel inside root using
// Lstat and rejects any symlink component so in-root symlinks (such as
// link -> .git) cannot bypass lexical protected-path guards.
func rejectSymlinkAncestors(root *os.Root, rel string) error {
	if rel == "" || rel == "." {
		return nil
	}
	parts := strings.Split(rel, "/")
	prefix := ""
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if prefix == "" {
			prefix = part
		} else {
			prefix += "/" + part
		}
		info, err := root.Lstat(filepath.FromSlash(prefix))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInternal,
				Message: fmt.Sprintf("stat path %q: %v", prefix, err),
			}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodePermissionDenied,
				Message: fmt.Sprintf("symlink path component not allowed: %q", prefix),
			}
		}
	}
	return nil
}

func copyAcrossDestKey(rel string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(rel)
	}
	return rel
}

func cleanAndDedupeCopySrcPaths(rawPaths []string, absRoot string, srcRoot *os.Root, windowsHost bool, projDir string) ([]string, error) {
	out := make([]string, 0, len(rawPaths))
	seen := make(map[string]bool, len(rawPaths))
	for _, raw := range rawPaths {
		rel, err := fsservice.CleanRelPathFor(raw, false, windowsHost, projDir)
		if err != nil {
			return nil, err
		}
		if parent := path.Dir(rel); parent != "." && parent != "" {
			if err := rejectSymlinkAncestors(srcRoot, parent); err != nil {
				return nil, err
			}
		}
		if err := checkProtectedCopyPath(absRoot, rel, projDir); err != nil {
			return nil, err
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		out = append(out, rel)
	}
	return out, nil
}

func checkProtectedCopyPath(absRoot, rel, projDir string) error {
	if fsservice.IsProtectedMutationRelFor(rel, projDir) {
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodeFSProtected,
			Message: fmt.Sprintf("%s is a protected path and cannot be modified", rel),
		}
	}
	abs := filepath.Join(absRoot, filepath.FromSlash(rel))
	if tools.IsProtectedEditPathFor(absRoot, abs, projDir, nil) {
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodeFSProtected,
			Message: fmt.Sprintf("%s is a protected path and cannot be modified", rel),
		}
	}
	return nil
}

func normalizeCopyAcrossConflictPolicy(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case "", "ask":
		return "ask", nil
	case "skip":
		return "skip", nil
	case "keep_both", "keepBoth":
		return "keep_both", nil
	case "replace":
		return "replace", nil
	default:
		return "", &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("invalid conflictPolicy %q", raw),
		}
	}
}

func joinCopyRel(dir, base string) string {
	if dir == "" {
		return base
	}
	if base == "" {
		return dir
	}
	return dir + "/" + base
}

func pickUniqueCopyAcrossName(origName string, isDir bool, takenLower map[string]bool) string {
	stem := origName
	ext := ""
	if !isDir {
		if dot := strings.LastIndexByte(origName, '.'); dot > 0 && dot < len(origName)-1 {
			stem = origName[:dot]
			ext = origName[dot:]
		}
	}
	cand1 := stem + " copy" + ext
	if !takenLower[strings.ToLower(cand1)] {
		return cand1
	}
	for n := 2; n < copyAcrossUniqueNameLimit; n++ {
		cand := fmt.Sprintf("%s copy %d%s", stem, n, ext)
		if !takenLower[strings.ToLower(cand)] {
			return cand
		}
	}
	return fmt.Sprintf("%s copy %d%s", stem, time.Now().UnixNano(), ext)
}
