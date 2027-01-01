package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	// MaxCopyAcrossEntries caps total entries transferred in one FsCopyAcross call.
	MaxCopyAcrossEntries = protocol.MaxFSCopyEntries
	// MaxCopyAcrossBytes caps total bytes transferred in one FsCopyAcross call (4 GiB).
	MaxCopyAcrossBytes = protocol.MaxFSCopyBytes
	// LargeCopyConfirmBytes is the threshold above which FsCopyAcross returns
	// NeedsConfirm: true unless ConfirmedLarge is set (500 MiB).
	LargeCopyConfirmBytes = LargeDropConfirmBytes
	copyAcrossChunkBytes  = protocol.MaxFSWriteChunkBytes
)

// FsCopyAcrossParams configures a sequential cross-workspace copy or cut
// streamed through the daemon without holding file payloads in browser memory.
type FsCopyAcrossParams struct {
	JobID          string         `json:"jobId,omitempty"`
	SrcRef         protocol.FSRef `json:"srcRef"`
	SrcPaths       []string       `json:"srcPaths"`
	DstRef         protocol.FSRef `json:"dstRef"`
	DstDir         string         `json:"dstDir"`
	Mode           string         `json:"mode"`                     // "copy" | "cut"
	ConflictPolicy string         `json:"conflictPolicy,omitempty"` // "" | "ask" | "skip" | "keep_both" | "replace"
	ConfirmedLarge bool           `json:"confirmedLarge,omitempty"`
}

// FsCopyAcrossTrashedItem pairs a workspace-relative path with its project-trash ID
// so callers can record accurate undo/redo entries without index-zipping.
type FsCopyAcrossTrashedItem struct {
	Path    string `json:"path"`
	TrashID string `json:"trashId"`
}

// FsCopyAcrossResult summarizes a cross-workspace copy/cut operation, including
// confirmation gates, conflicts, created/trashed paths for undo stacks, and any
// skipped entries or non-fatal per-file errors.
type FsCopyAcrossResult struct {
	NeedsConfirm     bool                      `json:"needsConfirm,omitempty"`
	TotalBytes       int64                     `json:"totalBytes"`
	TotalFiles       int                       `json:"totalFiles"`
	Conflicts        []string                  `json:"conflicts,omitempty"`
	CreatedPaths     []string                  `json:"createdPaths,omitempty"`
	ReplacedItems    []FsCopyAcrossTrashedItem `json:"replacedItems,omitempty"`
	TrashedSources   []FsCopyAcrossTrashedItem `json:"trashedSources,omitempty"`
	SkippedSymlinks  []string                  `json:"skippedSymlinks,omitempty"`
	SkippedConflicts []string                  `json:"skippedConflicts,omitempty"`
	CopiedFiles      int                       `json:"copiedFiles"`
	CopiedBytes      int64                     `json:"copiedBytes"`
	Cancelled        bool                      `json:"cancelled,omitempty"`
	Errors           []string                  `json:"errors,omitempty"`
}

type copyAcrossLimits struct {
	maxEntries   int
	maxBytes     int64
	confirmBytes int64
	chunkBytes   int
}

func defaultCopyAcrossLimits() copyAcrossLimits {
	return copyAcrossLimits{
		maxEntries:   MaxCopyAcrossEntries,
		maxBytes:     MaxCopyAcrossBytes,
		confirmBytes: LargeCopyConfirmBytes,
		chunkBytes:   copyAcrossChunkBytes,
	}
}

type plannedCopyFile struct {
	srcRel string
	subRel string // relative to plannedCopyRoot.srcRel ("" for single-file root)
	size   int64
	mode   uint32
}

type plannedCopyRoot struct {
	srcRel             string
	name               string
	isDir              bool
	subDirs            []string // relative to srcRel, in parent-before-child order
	files              []plannedCopyFile
	hasSkippedSymlinks bool
}

// FsCopyAcross copies or moves files and folders between any two workspaces
// (local or remote) sequentially via chunked daemon RPCs, emitting
// EventUploadProgress and supporting cancellation via FsCancelUpload.
func (s *Service) FsCopyAcross(ctx context.Context, in FsCopyAcrossParams) (*FsCopyAcrossResult, error) {
	return s.fsCopyAcrossWithLimits(ctx, in, defaultCopyAcrossLimits())
}

func (s *Service) fsCopyAcrossWithLimits(ctx context.Context, in FsCopyAcrossParams, limits copyAcrossLimits) (*FsCopyAcrossResult, error) {
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode != "copy" && mode != "cut" {
		return nil, fmt.Errorf("invalid cross-workspace transfer mode %q (want copy or cut)", in.Mode)
	}
	policy, err := normalizeCopyConflictPolicy(in.ConflictPolicy)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.SrcRef.Root) == "" || strings.TrimSpace(in.DstRef.Root) == "" {
		return nil, errors.New("source and destination workspace roots are required")
	}

	srcPaths := dedupeNormalizedSlashPaths(in.SrcPaths)
	if len(srcPaths) == 0 {
		return nil, errors.New("at least one source path is required")
	}
	dstDir := normalizeSlashRel(in.DstDir)

	if sameWorkspaceRef(in.SrcRef, in.DstRef) {
		for _, sp := range srcPaths {
			if dstDir == sp || strings.HasPrefix(dstDir, sp+"/") {
				return nil, fmt.Errorf("cannot %s %q into itself or its subdirectory %q", mode, sp, dstDir)
			}
		}
	}

	cli, initRes, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}

	transferCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobID := strings.TrimSpace(in.JobID)
	if jobID != "" {
		s.transferMu.Lock()
		if s.uploadJobs == nil {
			s.uploadJobs = make(map[string]context.CancelFunc)
		}
		s.uploadJobs[jobID] = cancel
		s.transferMu.Unlock()
		defer func() {
			s.transferMu.Lock()
			delete(s.uploadJobs, jobID)
			s.transferMu.Unlock()
		}()
	}

	// Fast path: when the daemon supports fs/copyAcross and both workspaces live
	// on the same host (local->local or same brain-remote host), let the daemon
	// stream directly between roots without chunking file payloads through the
	// bridge. If the daemon declines (ErrMethodNotFound, e.g. same-host SSH),
	// transparently fall back to chunked streaming below.
	if initRes != nil && initRes.Capabilities.FSCopyAcross && isFastPathCopyAcrossEligible(in.SrcRef, in.DstRef) {
		fastProg := &uploadProgressTracker{
			svc:     s,
			winName: s.windowName(ctx),
			jobID:   jobID,
		}
		fastProg.emitForce("")
		fastRes, fastErr := cli.FSCopyAcross(transferCtx, protocol.FSCopyAcrossParams{
			SrcRef:         in.SrcRef,
			SrcPaths:       srcPaths,
			DstRef:         in.DstRef,
			DstDir:         dstDir,
			Mode:           mode,
			ConflictPolicy: policy,
			ConfirmedLarge: in.ConfirmedLarge,
		})
		if fastErr == nil {
			fastProg.totalFiles = fastRes.TotalFiles
			fastProg.filesDone = fastRes.CopiedFiles
			fastProg.totalBytes = fastRes.TotalBytes
			fastProg.bytesSent = fastRes.CopiedBytes
			fastProg.emitForce("")
			return mapProtocolCopyAcrossResult(fastRes), nil
		}
		if isTransferCancelled(transferCtx, fastErr) {
			return &FsCopyAcrossResult{Cancelled: true}, nil
		}
		if !client.IsRPCErrorCode(fastErr, jsonrpc.ErrMethodNotFound) {
			return nil, fastErr
		}
	}

	// Phase 1: Plan the transfer (stat/walk sources, skip symlinks, enforce caps).
	plan, err := planCopyAcross(transferCtx, cli, in.SrcRef, srcPaths, limits)
	if err != nil {
		if isTransferCancelled(transferCtx, err) {
			return &FsCopyAcrossResult{Cancelled: true}, nil
		}
		return nil, err
	}

	if plan.totalBytes > limits.confirmBytes && !in.ConfirmedLarge {
		return &FsCopyAcrossResult{
			NeedsConfirm:    true,
			TotalBytes:      plan.totalBytes,
			TotalFiles:      plan.totalFiles,
			SkippedSymlinks: plan.skippedSymlinks,
		}, nil
	}

	if len(plan.roots) == 0 {
		return &FsCopyAcrossResult{
			TotalBytes:      plan.totalBytes,
			TotalFiles:      plan.totalFiles,
			SkippedSymlinks: plan.skippedSymlinks,
		}, nil
	}

	// Check top-level destination collisions via batched stat.
	topDests := make([]string, len(plan.roots))
	for i, r := range plan.roots {
		topDests[i] = joinSlashRel(dstDir, r.name)
	}
	existing, err := statBatchAll(transferCtx, cli, in.DstRef, topDests)
	if err != nil {
		if isTransferCancelled(transferCtx, err) {
			return &FsCopyAcrossResult{Cancelled: true}, nil
		}
		return nil, err
	}

	var conflicts []string
	for _, dp := range topDests {
		if _, exists := existing[dp]; exists {
			conflicts = append(conflicts, dp)
		}
	}
	if len(conflicts) > 0 && (policy == "" || policy == "ask") {
		return &FsCopyAcrossResult{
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
		offset := 0
		for {
			listRes, lErr := cli.FSList(transferCtx, protocol.FSListParams{
				Ref:    in.DstRef,
				Path:   dstDir,
				Offset: offset,
				Limit:  protocol.MaxFSListEntries,
			})
			if lErr != nil {
				return nil, lErr
			}
			for _, e := range listRes.Entries {
				siblingTaken[strings.ToLower(e.Name)] = true
			}
			offset += len(listRes.Entries)
			if !listRes.Truncated || len(listRes.Entries) == 0 {
				break
			}
		}
		return siblingTaken, nil
	}

	type completedCopyStep struct {
		dstRel   string
		trashIDs []string
	}
	var completedSteps []completedCopyStep
	rollbackSteps := func(extraDest string, extraTrashIDs []string) {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer rbCancel()
		if extraDest != "" {
			// Best-effort removal of partially created destination during cancel rollback.
			_, _ = cli.FSTrash(rbCtx, protocol.FSTrashParams{
				Ref:       in.DstRef,
				Paths:     []string{extraDest},
				Permanent: true,
			})
		}
		if len(extraTrashIDs) > 0 {
			// Best-effort restore of replaced destination entries during cancel rollback.
			_, _ = cli.FSRestore(rbCtx, protocol.FSRestoreParams{
				Ref:       in.DstRef,
				TrashIDs:  extraTrashIDs,
				Overwrite: true,
			})
		}
		for idx := len(completedSteps) - 1; idx >= 0; idx-- {
			step := completedSteps[idx]
			// Best-effort rollback of previously completed top-level entries.
			_, _ = cli.FSTrash(rbCtx, protocol.FSTrashParams{
				Ref:       in.DstRef,
				Paths:     []string{step.dstRel},
				Permanent: true,
			})
			if len(step.trashIDs) > 0 {
				// Best-effort restore of replaced entries for this step.
				_, _ = cli.FSRestore(rbCtx, protocol.FSRestoreParams{
					Ref:       in.DstRef,
					TrashIDs:  step.trashIDs,
					Overwrite: true,
				})
			}
		}
	}

	prog := &uploadProgressTracker{
		svc:        s,
		winName:    s.windowName(ctx),
		jobID:      jobID,
		totalBytes: plan.totalBytes,
		totalFiles: plan.totalFiles,
	}

	res := &FsCopyAcrossResult{
		TotalBytes:      plan.totalBytes,
		TotalFiles:      plan.totalFiles,
		SkippedSymlinks: plan.skippedSymlinks,
	}

	var trashableSources []string
	sameWS := sameWorkspaceRef(in.SrcRef, in.DstRef)

	// Phase 2: Sequential file-by-file transfer.
	for i, root := range plan.roots {
		if transferCtx.Err() != nil {
			rollbackSteps("", nil)
			return cancelledCopyResult(plan), nil
		}

		dstRel := topDests[i]
		var itemTrashIDs []string
		var itemReplaced []FsCopyAcrossTrashedItem
		if _, hasConflict := existing[dstRel]; hasConflict {
			switch policy {
			case "skip":
				res.SkippedConflicts = append(res.SkippedConflicts, dstRel)
				continue
			case "keep_both":
				taken, tErr := loadSiblings()
				if tErr != nil {
					if isTransferCancelled(transferCtx, tErr) {
						rollbackSteps("", nil)
						return cancelledCopyResult(plan), nil
					}
					res.Errors = append(res.Errors, fmt.Sprintf("%s: list destination: %v", root.srcRel, tErr))
					continue
				}
				newName := pickUniqueCopyName(root.name, root.isDir, taken)
				taken[strings.ToLower(newName)] = true
				dstRel = joinSlashRel(dstDir, newName)
			case "replace":
				if sameWS && dstRel == root.srcRel {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: cannot replace a path with itself", root.srcRel))
					continue
				}
				tr, tErr := cli.FSTrash(transferCtx, protocol.FSTrashParams{
					Ref:   in.DstRef,
					Paths: []string{dstRel},
				})
				if tErr != nil {
					if isTransferCancelled(transferCtx, tErr) {
						rollbackSteps("", nil)
						return cancelledCopyResult(plan), nil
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
						itemReplaced = append(itemReplaced, FsCopyAcrossTrashedItem{
							Path:    p,
							TrashID: it.TrashID,
						})
					}
				}
			}
		}

		rootFailed := false
		createdRootDir := false

		if root.isDir {
			if _, cErr := cli.FSCreate(transferCtx, protocol.FSCreateParams{
				Ref:  in.DstRef,
				Path: dstRel,
				Kind: "dir",
			}); cErr != nil {
				if isTransferCancelled(transferCtx, cErr) {
					rollbackSteps("", itemTrashIDs)
					return cancelledCopyResult(plan), nil
				}
				restoreReplacedBestEffort(cli, in.DstRef, itemTrashIDs)
				res.Errors = append(res.Errors, fmt.Sprintf("%s: create dir %q: %v", root.srcRel, dstRel, cErr))
				continue
			}
			createdRootDir = true

			for _, subDir := range root.subDirs {
				if transferCtx.Err() != nil {
					rollbackSteps(dstRel, itemTrashIDs)
					return cancelledCopyResult(plan), nil
				}
				subDst := joinSlashRel(dstRel, subDir)
				if _, cErr := cli.FSCreate(transferCtx, protocol.FSCreateParams{
					Ref:  in.DstRef,
					Path: subDst,
					Kind: "dir",
				}); cErr != nil {
					if isTransferCancelled(transferCtx, cErr) {
						rollbackSteps(dstRel, itemTrashIDs)
						return cancelledCopyResult(plan), nil
					}
					rootFailed = true
					res.Errors = append(res.Errors, fmt.Sprintf("%s: create dir %q: %v", root.srcRel, subDst, cErr))
				}
			}
		}

		for _, f := range root.files {
			if transferCtx.Err() != nil {
				extraDest := ""
				if createdRootDir {
					extraDest = dstRel
				}
				rollbackSteps(extraDest, itemTrashIDs)
				return cancelledCopyResult(plan), nil
			}
			fileDst := dstRel
			if root.isDir {
				fileDst = joinSlashRel(dstRel, f.subRel)
			}
			copiedBytes, fErr := copySingleFileAcross(
				transferCtx, cli, in.SrcRef, f, in.DstRef, fileDst,
				mode == "cut", limits.chunkBytes, prog,
			)
			if fErr != nil {
				if isTransferCancelled(transferCtx, fErr) {
					extraDest := ""
					if createdRootDir {
						extraDest = dstRel
					}
					rollbackSteps(extraDest, itemTrashIDs)
					return cancelledCopyResult(plan), nil
				}
				rootFailed = true
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", f.srcRel, fErr))
				if !root.isDir {
					restoreReplacedBestEffort(cli, in.DstRef, itemTrashIDs)
				}
				continue
			}
			res.CopiedFiles++
			res.CopiedBytes += copiedBytes
		}

		if rootFailed {
			if root.isDir && len(itemTrashIDs) > 0 {
				if createdRootDir {
					removePartialDestBestEffort(cli, in.DstRef, dstRel)
				}
				restoreReplacedBestEffort(cli, in.DstRef, itemTrashIDs)
			}
			continue
		}

		res.CreatedPaths = append(res.CreatedPaths, dstRel)
		res.ReplacedItems = append(res.ReplacedItems, itemReplaced...)
		completedSteps = append(completedSteps, completedCopyStep{
			dstRel:   dstRel,
			trashIDs: itemTrashIDs,
		})
		if mode == "cut" && !root.hasSkippedSymlinks {
			trashableSources = append(trashableSources, root.srcRel)
		}
	}

	// Phase 3: In cut mode, trash sources only if every file succeeded and verified.
	// On partial failure nothing is trashed so all original sources remain intact.
	if mode == "cut" && len(res.Errors) == 0 && len(trashableSources) > 0 {
		tr, tErr := cli.FSTrash(transferCtx, protocol.FSTrashParams{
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
				res.TrashedSources = append(res.TrashedSources, FsCopyAcrossTrashedItem{
					Path:    p,
					TrashID: it.TrashID,
				})
			}
		}
	}

	prog.emitForce("")
	return res, nil
}

type copyAcrossPlan struct {
	roots           []plannedCopyRoot
	totalEntries    int
	totalFiles      int
	totalBytes      int64
	skippedSymlinks []string
}

func planCopyAcross(
	ctx context.Context,
	cli *client.Client,
	srcRef protocol.FSRef,
	srcPaths []string,
	limits copyAcrossLimits,
) (*copyAcrossPlan, error) {
	plan := &copyAcrossPlan{}

	addEntry := func() error {
		plan.totalEntries++
		if plan.totalEntries > limits.maxEntries {
			return fmt.Errorf("cross-workspace copy exceeds %d entry limit", limits.maxEntries)
		}
		return nil
	}

	addBytes := func(sz int64) error {
		if sz > 0 {
			plan.totalBytes += sz
		}
		if plan.totalBytes > limits.maxBytes {
			return fmt.Errorf("cross-workspace copy exceeds %d byte limit", limits.maxBytes)
		}
		return nil
	}

	var walkDir func(root *plannedCopyRoot, dirPath, relPrefix string) error
	walkDir = func(root *plannedCopyRoot, dirPath, relPrefix string) error {
		offset := 0
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			listRes, err := cli.FSList(ctx, protocol.FSListParams{
				Ref:    srcRef,
				Path:   dirPath,
				Offset: offset,
				Limit:  protocol.MaxFSListEntries,
			})
			if err != nil {
				return fmt.Errorf("list source directory %q: %w", dirPath, err)
			}
			for _, child := range listRes.Entries {
				childSub := child.Name
				if relPrefix != "" {
					childSub = relPrefix + "/" + child.Name
				}
				switch child.Kind {
				case "symlink":
					plan.skippedSymlinks = append(plan.skippedSymlinks, child.Path)
					root.hasSkippedSymlinks = true
				case "dir":
					if err := addEntry(); err != nil {
						return err
					}
					root.subDirs = append(root.subDirs, childSub)
					if err := walkDir(root, child.Path, childSub); err != nil {
						return err
					}
				case "file":
					if err := addEntry(); err != nil {
						return err
					}
					if err := addBytes(child.Size); err != nil {
						return err
					}
					plan.totalFiles++
					root.files = append(root.files, plannedCopyFile{
						srcRel: child.Path,
						subRel: childSub,
						size:   child.Size,
						mode:   child.Mode,
					})
				}
			}
			offset += len(listRes.Entries)
			if !listRes.Truncated || len(listRes.Entries) == 0 {
				break
			}
		}
		return nil
	}

	for _, sp := range srcPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		st, err := cli.FSStat(ctx, protocol.FSStatParams{
			Ref:  srcRef,
			Path: sp,
		})
		if err != nil {
			return nil, fmt.Errorf("stat source path %q: %w", sp, err)
		}
		switch st.Entry.Kind {
		case "symlink":
			plan.skippedSymlinks = append(plan.skippedSymlinks, sp)
			continue
		case "dir":
			if err := addEntry(); err != nil {
				return nil, err
			}
			name := st.Entry.Name
			if name == "" {
				name = path.Base(sp)
			}
			root := plannedCopyRoot{
				srcRel: sp,
				name:   name,
				isDir:  true,
			}
			if err := walkDir(&root, sp, ""); err != nil {
				return nil, err
			}
			plan.roots = append(plan.roots, root)
		case "file":
			if err := addEntry(); err != nil {
				return nil, err
			}
			if err := addBytes(st.Entry.Size); err != nil {
				return nil, err
			}
			plan.totalFiles++
			name := st.Entry.Name
			if name == "" {
				name = path.Base(sp)
			}
			plan.roots = append(plan.roots, plannedCopyRoot{
				srcRel: sp,
				name:   name,
				isDir:  false,
				files: []plannedCopyFile{{
					srcRel: sp,
					size:   st.Entry.Size,
					mode:   st.Entry.Mode,
				}},
			})
		}
	}
	return plan, nil
}

func copySingleFileAcross(
	ctx context.Context,
	cli *client.Client,
	srcRef protocol.FSRef,
	srcFile plannedCopyFile,
	dstRef protocol.FSRef,
	dstRel string,
	verifyHash bool,
	chunkBytes int,
	prog *uploadProgressTracker,
) (int64, error) {
	if chunkBytes <= 0 || chunkBytes > protocol.MaxFSWriteChunkBytes {
		chunkBytes = protocol.MaxFSWriteChunkBytes
	}

	beginRes, err := cli.FSWriteBegin(ctx, protocol.FSWriteBeginParams{
		Ref:       dstRef,
		Path:      dstRel,
		Mode:      srcFile.mode,
		Overwrite: false,
	})
	if err != nil {
		return 0, fmt.Errorf("begin staged write %q: %w", dstRel, err)
	}

	abortUpload := func() {
		abortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// Best-effort abort of uncommitted staged upload on error or cancel.
		_ = cli.FSWriteAbort(abortCtx, protocol.FSWriteAbortParams{
			Ref:      dstRef,
			UploadID: beginRes.UploadID,
		})
	}

	var srcHasher hash.Hash
	if verifyHash {
		srcHasher = sha256.New()
	}

	var offset int64
	prog.emitMaybe(dstRel)
	for {
		if err := ctx.Err(); err != nil {
			abortUpload()
			return offset, err
		}
		readRes, rErr := cli.FSRead(ctx, protocol.FSReadParams{
			Ref:    srcRef,
			Path:   srcFile.srcRel,
			Offset: offset,
			Length: chunkBytes,
			Raw:    true,
		})
		if rErr != nil {
			abortUpload()
			return offset, fmt.Errorf("read source chunk %q at offset %d: %w", srcFile.srcRel, offset, rErr)
		}

		chunk := extractReadChunk(readRes, offset)
		if len(chunk) > 0 {
			if srcHasher != nil {
				// hash.Hash.Write never returns an error.
				_, _ = srcHasher.Write(chunk)
			}
			if cErr := cli.FSWriteChunk(ctx, protocol.FSWriteChunkParams{
				Ref:      dstRef,
				UploadID: beginRes.UploadID,
				Offset:   offset,
				Data:     chunk,
			}); cErr != nil {
				abortUpload()
				return offset, fmt.Errorf("write destination chunk %q at offset %d: %w", dstRel, offset, cErr)
			}
			offset += int64(len(chunk))
			prog.bytesSent += int64(len(chunk))
			prog.emitMaybe(dstRel)
		}
		if !readRes.Truncated || len(chunk) == 0 {
			break
		}
	}

	if _, cErr := cli.FSWriteCommit(ctx, protocol.FSWriteCommitParams{
		Ref:      dstRef,
		UploadID: beginRes.UploadID,
	}); cErr != nil {
		abortUpload()
		return offset, fmt.Errorf("commit destination %q: %w", dstRel, cErr)
	}

	if verifyHash {
		srcHash := hex.EncodeToString(srcHasher.Sum(nil))
		dstStat, sErr := cli.FSStat(ctx, protocol.FSStatParams{
			Ref:         dstRef,
			Path:        dstRel,
			IncludeHash: true,
		})
		if sErr != nil {
			return offset, fmt.Errorf("stat destination %q for cut verification: %w", dstRel, sErr)
		}
		dstHash := dstStat.Hash
		if dstHash == "" {
			var hErr error
			dstHash, hErr = hashFileStreaming(ctx, cli, dstRef, dstRel, chunkBytes)
			if hErr != nil {
				return offset, fmt.Errorf("hash destination %q for cut verification: %w", dstRel, hErr)
			}
		}
		if dstHash != srcHash {
			return offset, fmt.Errorf("cut hash mismatch for %q: src=%s dst=%s", dstRel, srcHash, dstHash)
		}
	}

	prog.filesDone++
	prog.emitMaybe(dstRel)
	return offset, nil
}

func extractReadChunk(readRes *protocol.FSReadResult, offset int64) []byte {
	var chunk []byte
	switch {
	case readRes.Encoding == "raw" || readRes.Data != nil:
		chunk = readRes.Data
	case readRes.Text != "" || readRes.BOM:
		if offset == 0 && readRes.BOM {
			chunk = append(chunk, rawUTF8BOM...)
		}
		chunk = append(chunk, readRes.Text...)
	}
	return chunk
}

func hashFileStreaming(
	ctx context.Context,
	cli *client.Client,
	ref protocol.FSRef,
	relPath string,
	chunkBytes int,
) (string, error) {
	if chunkBytes <= 0 || chunkBytes > protocol.MaxFSReadChunkBytes {
		chunkBytes = protocol.MaxFSReadChunkBytes
	}
	h := sha256.New()
	var offset int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		readRes, err := cli.FSRead(ctx, protocol.FSReadParams{
			Ref:    ref,
			Path:   relPath,
			Offset: offset,
			Length: chunkBytes,
			Raw:    true,
		})
		if err != nil {
			return "", fmt.Errorf("read chunk at offset %d: %w", offset, err)
		}
		chunk := extractReadChunk(readRes, offset)
		if len(chunk) > 0 {
			// hash.Hash.Write never returns an error.
			_, _ = h.Write(chunk)
			offset += int64(len(chunk))
		}
		if !readRes.Truncated || len(chunk) == 0 {
			break
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func statBatchAll(ctx context.Context, cli *client.Client, ref protocol.FSRef, paths []string) (map[string]protocol.FSEntry, error) {
	existing := make(map[string]protocol.FSEntry)
	for start := 0; start < len(paths); start += protocol.MaxFSStatBatchPaths {
		end := min(start+protocol.MaxFSStatBatchPaths, len(paths))
		batchRes, err := cli.FSStatBatch(ctx, protocol.FSStatBatchParams{
			Ref:   ref,
			Paths: paths[start:end],
		})
		if err != nil {
			return nil, err
		}
		for k, v := range batchRes.Entries {
			existing[k] = v
		}
	}
	return existing, nil
}

func removePartialDestBestEffort(cli *client.Client, ref protocol.FSRef, dstRel string) {
	if dstRel == "" {
		return
	}
	rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Best-effort removal of a partially created destination directory before restoring replaced content.
	_, _ = cli.FSTrash(rbCtx, protocol.FSTrashParams{
		Ref:       ref,
		Paths:     []string{dstRel},
		Permanent: true,
	})
}

func restoreReplacedBestEffort(cli *client.Client, ref protocol.FSRef, trashIDs []string) {
	if len(trashIDs) == 0 {
		return
	}
	rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Best-effort restore of a replaced destination entry after a failed copy.
	_, _ = cli.FSRestore(rbCtx, protocol.FSRestoreParams{
		Ref:       ref,
		TrashIDs:  trashIDs,
		Overwrite: true,
	})
}

func cancelledCopyResult(plan *copyAcrossPlan) *FsCopyAcrossResult {
	return &FsCopyAcrossResult{
		TotalBytes:      plan.totalBytes,
		TotalFiles:      plan.totalFiles,
		SkippedSymlinks: plan.skippedSymlinks,
		Cancelled:       true,
	}
}

func isTransferCancelled(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func normalizeCopyConflictPolicy(raw string) (string, error) {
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
		return "", fmt.Errorf("invalid conflict policy %q", raw)
	}
}

func dedupeNormalizedSlashPaths(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, p := range raw {
		norm := normalizeSlashRel(p)
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

func sameWorkspaceRef(a, b protocol.FSRef) bool {
	if strings.TrimSpace(a.HostID) != strings.TrimSpace(b.HostID) {
		return false
	}
	return cleanWorkspaceRoot(a.Root) == cleanWorkspaceRoot(b.Root)
}

func cleanWorkspaceRoot(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return path.Clean(filepath.ToSlash(trimmed))
}

func isFastPathCopyAcrossEligible(srcRef, dstRef protocol.FSRef) bool {
	srcHost := strings.TrimSpace(srcRef.HostID)
	dstHost := strings.TrimSpace(dstRef.HostID)
	return (srcHost == "" && dstHost == "") || (srcHost != "" && srcHost == dstHost)
}

func mapProtocolCopyAcrossResult(in *protocol.FSCopyAcrossResult) *FsCopyAcrossResult {
	if in == nil {
		return &FsCopyAcrossResult{}
	}
	out := &FsCopyAcrossResult{
		NeedsConfirm:     in.NeedsConfirm,
		TotalBytes:       in.TotalBytes,
		TotalFiles:       in.TotalFiles,
		Conflicts:        in.Conflicts,
		CreatedPaths:     in.CreatedPaths,
		SkippedSymlinks:  in.SkippedSymlinks,
		SkippedConflicts: in.SkippedConflicts,
		CopiedFiles:      in.CopiedFiles,
		CopiedBytes:      in.CopiedBytes,
		Errors:           in.Errors,
	}
	if len(in.ReplacedItems) > 0 {
		out.ReplacedItems = make([]FsCopyAcrossTrashedItem, len(in.ReplacedItems))
		for i, it := range in.ReplacedItems {
			out.ReplacedItems[i] = FsCopyAcrossTrashedItem{
				Path:    it.Path,
				TrashID: it.TrashID,
			}
		}
	}
	if len(in.TrashedSources) > 0 {
		out.TrashedSources = make([]FsCopyAcrossTrashedItem, len(in.TrashedSources))
		for i, it := range in.TrashedSources {
			out.TrashedSources[i] = FsCopyAcrossTrashedItem{
				Path:    it.Path,
				TrashID: it.TrashID,
			}
		}
	}
	return out
}
