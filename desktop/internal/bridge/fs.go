package bridge

import (
	"context"
	"sort"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// FsList lists one sorted page of workspace directory entries via the daemon.
func (s *Service) FsList(ctx context.Context, in protocol.FSListParams) (*protocol.FSListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSList(ctx, in)
}

// FsStat inspects one workspace path via the daemon.
func (s *Service) FsStat(ctx context.Context, in protocol.FSStatParams) (*protocol.FSStatResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSStat(ctx, in)
}

// FsStatBatch inspects a batch of workspace paths in one round-trip.
func (s *Service) FsStatBatch(ctx context.Context, in protocol.FSStatBatchParams) (*protocol.FSStatBatchResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSStatBatch(ctx, in)
}

// FsRead reads a bounded slice of a workspace file via the daemon.
func (s *Service) FsRead(ctx context.Context, in protocol.FSReadParams) (*protocol.FSReadResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSRead(ctx, in)
}

// FsIndex lists non-ignored workspace file paths for Quick Open.
func (s *Service) FsIndex(ctx context.Context, in protocol.FSIndexParams) (*protocol.FSIndexResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSIndex(ctx, in)
}

// FsGitStatus returns git branch, modified/untracked entries, and ignored paths.
func (s *Service) FsGitStatus(ctx context.Context, in protocol.FSGitStatusParams) (*protocol.FSGitStatusResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSGitStatus(ctx, in)
}

// FsGitDiff returns read-only structured worktree diffs for the workspace.
func (s *Service) FsGitDiff(ctx context.Context, in protocol.FSGitDiffParams) (*protocol.FSGitDiffResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSGitDiff(ctx, in)
}

// FsGitBranches returns the repository checkout state and available local and
// remote-tracking branches for the workspace.
func (s *Service) FsGitBranches(ctx context.Context, in protocol.FSGitBranchesParams) (*protocol.FSGitBranchesResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSGitBranches(ctx, in)
}

// FsGitCheckout switches or creates a Git branch in the workspace without force.
func (s *Service) FsGitCheckout(ctx context.Context, in protocol.FSGitCheckoutParams) (*protocol.FSGitCheckoutResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSGitCheckout(ctx, in)
}

// FsCreate creates an empty file or folder inside the workspace via the daemon.
func (s *Service) FsCreate(ctx context.Context, in protocol.FSCreateParams) (*protocol.FSCreateResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSCreate(ctx, in)
}

// FsWrite atomically saves UTF-8 text to a workspace file via the daemon.
func (s *Service) FsWrite(ctx context.Context, in protocol.FSWriteParams) (*protocol.FSWriteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSWrite(ctx, in)
}

// FsWriteBegin starts a staged chunked upload via the daemon.
func (s *Service) FsWriteBegin(ctx context.Context, in protocol.FSWriteBeginParams) (*protocol.FSWriteBeginResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSWriteBegin(ctx, in)
}

// FsWriteChunk appends a sequential chunk to a staged upload via the daemon.
func (s *Service) FsWriteChunk(ctx context.Context, in protocol.FSWriteChunkParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.FSWriteChunk(ctx, in)
}

// FsWriteCommit commits a staged upload via the daemon.
func (s *Service) FsWriteCommit(ctx context.Context, in protocol.FSWriteCommitParams) (*protocol.FSWriteCommitResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSWriteCommit(ctx, in)
}

// FsWriteAbort aborts a staged upload via the daemon.
func (s *Service) FsWriteAbort(ctx context.Context, in protocol.FSWriteAbortParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.FSWriteAbort(ctx, in)
}

// FsRename renames or moves an entry inside the workspace via the daemon.
func (s *Service) FsRename(ctx context.Context, in protocol.FSRenameParams) (*protocol.FSRenameResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSRename(ctx, in)
}

// FsCopy recursively duplicates an entry inside the workspace via the daemon.
func (s *Service) FsCopy(ctx context.Context, in protocol.FSCopyParams) (*protocol.FSCopyResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSCopy(ctx, in)
}

// FsTrash moves workspace entries into the project-scoped trash via the daemon.
func (s *Service) FsTrash(ctx context.Context, in protocol.FSTrashParams) (*protocol.FSTrashResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSTrash(ctx, in)
}

// FsRestore restores trashed entries back to their original paths via the daemon.
func (s *Service) FsRestore(ctx context.Context, in protocol.FSRestoreParams) (*protocol.FSRestoreResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSRestore(ctx, in)
}

// FsTrashList lists recoverable items in the project trash via the daemon.
func (s *Service) FsTrashList(ctx context.Context, in protocol.FSTrashListParams) (*protocol.FSTrashListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSTrashList(ctx, in)
}

// FsTrashPurge permanently deletes specific items from the project trash.
func (s *Service) FsTrashPurge(ctx context.Context, in protocol.FSTrashPurgeParams) (*protocol.FSTrashPurgeResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSTrashPurge(ctx, in)
}

// FsWatch subscribes the desktop client to live filesystem change events for in.Ref.
func (s *Service) FsWatch(ctx context.Context, in protocol.FSWatchParams) (*protocol.FSWatchResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.FSWatch(ctx, in)
}

// FsUnwatch removes the desktop client's live filesystem watch subscription for in.Ref.
func (s *Service) FsUnwatch(ctx context.Context, in protocol.FSUnwatchParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.FSUnwatch(ctx, in)
}

// SetUnsavedEditors updates the calling window's count of dirty editor buffers
// so ShouldQuit and WindowClosing hooks can block accidental data loss
// synchronously on the OS UI thread.
func (s *Service) SetUnsavedEditors(ctx context.Context, count int) {
	if count < 0 {
		count = 0
	}
	winName := s.windowName(ctx)
	s.mu.Lock()
	slot := s.slotLocked(winName)
	slot.unsavedEditors = count
	if count > 0 {
		slot.allowClose = false
	}
	total := 0
	for _, sl := range s.slots {
		total += sl.unsavedEditors
	}
	s.mu.Unlock()
	s.unsavedEditors.Store(int32(total))
}

// AllowForceQuit records that the calling window has resolved (saved,
// discarded, or Hot-Exit flushed) its unsaved editor buffers during an app quit.
// It only enables the global forceQuit flag once every open window is clean, so
// multi-window quits prompt each dirty window in turn without losing edits.
func (s *Service) AllowForceQuit(ctx context.Context) {
	winName := s.windowName(ctx)
	s.mu.Lock()
	if slot, ok := s.slots[winName]; ok {
		slot.unsavedEditors = 0
		slot.allowClose = true
	}
	total := 0
	for _, sl := range s.slots {
		total += sl.unsavedEditors
	}
	s.mu.Unlock()
	s.unsavedEditors.Store(int32(total))
	if total == 0 {
		s.forceQuit.Store(true)
	}
}

func (s *Service) checkCanCloseOrEmitPrompt() bool {
	if s.forceQuit.Load() || s.unsavedEditors.Load() <= 0 {
		return true
	}
	s.mu.Lock()
	h := s.host
	names := make([]string, 0, len(s.slots))
	for name := range s.slots {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if names[i] == DefaultWindowName {
			return true
		}
		if names[j] == DefaultWindowName {
			return false
		}
		return names[i] < names[j]
	})
	var dirtyWin string
	var dirtyCount int
	for _, name := range names {
		slot := s.slots[name]
		if slot.unsavedEditors > 0 {
			dirtyWin = name
			dirtyCount = slot.unsavedEditors
			break
		}
	}
	total := int(s.unsavedEditors.Load())
	s.mu.Unlock()
	if h != nil {
		if mw, ok := h.(MultiWindowHost); ok && dirtyWin != "" {
			mw.FocusWindow(dirtyWin)
			mw.EmitWindowEvent(dirtyWin, EventConfirmUnsavedQuit, map[string]int{
				"count": dirtyCount,
			})
			return false
		}
		h.ShowAndFocusWindow()
		h.EmitEvent(EventConfirmUnsavedQuit, map[string]int{
			"count": total,
		})
	}
	return false
}
