package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/diff"
)

// ViewMode selects whether FileDiff computes the pending session diff or one
// specific user turn's net diff.
type ViewMode string

const (
	// ViewSession diffs a file from its current review baseline to its latest
	// agent-written bytes.
	ViewSession ViewMode = "session"
	// ViewTurn diffs a file from its state before a specific turn to its state
	// after that turn.
	ViewTurn ViewMode = "turn"

	binaryProbeBytes = 8192
)

// View selects the diff scope passed to Manager.FileDiff.
type View struct {
	Mode ViewMode
	Turn int
}

// FileChange summarizes one file tracked in the session snapshot store.
type FileChange struct {
	Path      string   `json:"path"`
	Status    string   `json:"status"` // "added" | "modified" | "deleted"
	Additions int      `json:"additions"`
	Deletions int      `json:"deletions"`
	Turns     []int    `json:"turns,omitempty"`
	CallIDs   []string `json:"callIds,omitempty"`
	Pending   bool     `json:"pending"`
	Binary    bool     `json:"binary,omitempty"`
	TooLarge  bool     `json:"tooLarge,omitempty"`
}

// TurnSummary summarizes one user turn that modified at least one file.
type TurnSummary struct {
	Turn      int       `json:"turn"`
	Label     string    `json:"label"`
	Time      time.Time `json:"time,omitzero"`
	Files     []string  `json:"files"`
	CanReject bool      `json:"canReject"`
	Additions int       `json:"additions"`
	Deletions int       `json:"deletions"`
}

// FileDiffResult returns the structured hunks and optimistic concurrency hashes
// for one file in a session or turn view.
type FileDiffResult struct {
	Path     string      `json:"path"`
	Status   string      `json:"status"`
	OldHash  string      `json:"oldHash"`
	NewHash  string      `json:"newHash"`
	Binary   bool        `json:"binary,omitempty"`
	TooLarge bool        `json:"tooLarge,omitempty"`
	Pending  bool        `json:"pending"`
	Hunks    []diff.Hunk `json:"hunks,omitempty"`
}

// RejectResult describes the undoable reject entry (or batch) written by Reject
// or RejectTurn.
type RejectResult struct {
	Seq   int      `json:"seq"`
	Count int      `json:"count"`
	Paths []string `json:"paths"`
	Rev   int      `json:"rev"`
}

// HashFile returns a deterministic content hash for optimistic concurrency
// checks. A non-existent file hashes to "" so an empty existing file (SHA-256
// of "") is never confused with a missing file.
func HashFile(content string, existed bool) string {
	if !existed {
		return ""
	}
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func isBinaryContent(s string) bool {
	n := len(s)
	if n > binaryProbeBytes {
		n = binaryProbeBytes
	}
	return strings.IndexByte(s[:n], 0) >= 0
}

func changeStatus(beforeExisted, afterExisted bool) string {
	switch {
	case !beforeExisted && afterExisted:
		return "added"
	case beforeExisted && !afterExisted:
		return "deleted"
	default:
		return "modified"
	}
}

// Rev returns the monotonic revision counter incremented on every commit, undo,
// reject, or accept.
func (m *Manager) Rev() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rev
}

// CurrentTurn returns the active user turn ordinal (0 when none started).
func (m *Manager) CurrentTurn() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.currentTurn
}

// PendingCount returns the number of files with unreviewed pending changes.
func (m *Manager) PendingCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for rel := range m.firstBefore {
		if m.isFilePendingLocked(rel) {
			count++
		}
	}
	return count
}

// ListSummary returns all pending files, turn summaries, enabled flag, and the
// current revision in a single consistent snapshot.
func (m *Manager) ListSummary() (files []FileChange, turns []TurnSummary, rev int) {
	if m == nil {
		return nil, nil, 0
	}
	type fileWork struct {
		rel          string
		base         string
		baseExisted  bool
		after        string
		afterExisted bool
		skipped      bool
		pending      bool
		turns        []int
		callIDs      []string
	}
	type turnFilePair struct {
		rel         string
		before      string
		beforeExist bool
		after       string
		afterExist  bool
		skipped     bool
	}
	type turnWork struct {
		meta      turnMeta
		canReject bool
		files     []turnFilePair
	}

	m.mu.Lock()
	rev = m.rev
	rels := make([]string, 0, len(m.firstBefore))
	for rel := range m.firstBefore {
		rels = append(rels, rel)
	}
	sort.Strings(rels)

	fWork := make([]fileWork, 0, len(rels))
	for _, rel := range rels {
		base, baseExisted := m.reviewBaseLocked(rel)
		after, afterExisted := m.lastAfter[rel], m.lastExisted[rel]
		skipped := m.isFileSkippedLocked(rel)
		pending := m.isFilePendingLocked(rel)
		if !pending {
			continue
		}
		turnSet := make(map[int]struct{})
		var callIDs []string
		callSeen := make(map[string]struct{})
		for _, c := range m.stack {
			if c.Rel != rel {
				continue
			}
			if c.Turn > 0 {
				turnSet[c.Turn] = struct{}{}
			}
			if c.CallID != "" {
				if _, dup := callSeen[c.CallID]; !dup {
					callSeen[c.CallID] = struct{}{}
					callIDs = append(callIDs, c.CallID)
				}
			}
		}
		var tList []int
		for t := range turnSet {
			tList = append(tList, t)
		}
		sort.Ints(tList)
		fWork = append(fWork, fileWork{
			rel:          rel,
			base:         base,
			baseExisted:  baseExisted,
			after:        after,
			afterExisted: afterExisted,
			skipped:      skipped,
			pending:      pending,
			turns:        tList,
			callIDs:      callIDs,
		})
	}

	// Collect turns that have at least one write/reject record on the stack.
	turnOrderSet := make(map[int]struct{})
	for _, c := range m.stack {
		if c.Turn > 0 {
			turnOrderSet[c.Turn] = struct{}{}
		}
	}
	turnIDs := make([]int, 0, len(turnOrderSet))
	for t := range turnOrderSet {
		turnIDs = append(turnIDs, t)
	}
	sort.Ints(turnIDs)

	tWork := make([]turnWork, 0, len(turnIDs))
	for _, t := range turnIDs {
		tm := m.turns[t]
		tm.Turn = t
		tFiles := m.turnFileStatesLocked(t)
		if len(tFiles) == 0 {
			continue
		}
		pairs := make([]turnFilePair, 0, len(tFiles))
		hasUnreverted := false
		for _, tf := range tFiles {
			if tf.before == tf.after && tf.beforeExisted == tf.afterExisted && !tf.skipped {
				continue
			}
			if m.lastAfter[tf.rel] != tf.before || m.lastExisted[tf.rel] != tf.beforeExisted {
				hasUnreverted = true
			}
			pairs = append(pairs, turnFilePair{
				rel:         tf.rel,
				before:      tf.before,
				beforeExist: tf.beforeExisted,
				after:       tf.after,
				afterExist:  tf.afterExisted,
				skipped:     tf.skipped,
			})
		}
		if len(pairs) == 0 {
			continue
		}
		tWork = append(tWork, turnWork{
			meta:      tm,
			canReject: hasUnreverted && m.canRejectTurnLocked(t),
			files:     pairs,
		})
	}
	m.mu.Unlock()

	// Compute line counts off-lock so Myers never blocks concurrent commits.
	files = make([]FileChange, 0, len(fWork))
	for _, fw := range fWork {
		fc := FileChange{
			Path:     fw.rel,
			Status:   changeStatus(fw.baseExisted, fw.afterExisted),
			Turns:    fw.turns,
			CallIDs:  fw.callIDs,
			Pending:  fw.pending,
			TooLarge: fw.skipped,
		}
		if !fw.skipped {
			if isBinaryContent(fw.base) || isBinaryContent(fw.after) {
				fc.Binary = true
			} else {
				adds, dels, tooLarge := countDiffLines(fw.base, fw.after)
				fc.Additions = adds
				fc.Deletions = dels
				fc.TooLarge = tooLarge
			}
		}
		files = append(files, fc)
	}

	turns = make([]TurnSummary, 0, len(tWork))
	for _, tw := range tWork {
		ts := TurnSummary{
			Turn:      tw.meta.Turn,
			Label:     tw.meta.Label,
			Time:      tw.meta.Time,
			CanReject: tw.canReject,
			Files:     make([]string, 0, len(tw.files)),
		}
		for _, fp := range tw.files {
			ts.Files = append(ts.Files, fp.rel)
			if !fp.skipped && !isBinaryContent(fp.before) && !isBinaryContent(fp.after) {
				adds, dels, _ := countDiffLines(fp.before, fp.after)
				ts.Additions += adds
				ts.Deletions += dels
			}
		}
		turns = append(turns, ts)
	}
	return files, turns, rev
}

// Files returns the pending FileChange entries for this session.
func (m *Manager) Files() []FileChange {
	files, _, _ := m.ListSummary()
	return files
}

// FileDiff returns structured hunks for rel under the requested session or turn
// view, along with OldHash/NewHash for optimistic concurrency on Reject.
func (m *Manager) FileDiff(rel string, view View) (FileDiffResult, error) {
	if m == nil {
		return FileDiffResult{}, ErrDisabled
	}
	clean, err := cleanRel(rel)
	if err != nil {
		return FileDiffResult{}, err
	}
	if view.Mode == "" {
		view.Mode = ViewSession
	}

	var before, after string
	var beforeExisted, afterExisted, skipped, pending bool

	m.mu.Lock()
	switch view.Mode {
	case ViewSession:
		if _, ok := m.firstBefore[clean]; !ok {
			m.mu.Unlock()
			return FileDiffResult{}, fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		before, beforeExisted = m.reviewBaseLocked(clean)
		after, afterExisted = m.lastAfter[clean], m.lastExisted[clean]
		skipped = m.isFileSkippedLocked(clean)
		pending = m.isFilePendingLocked(clean)
	case ViewTurn:
		if view.Turn <= 0 {
			m.mu.Unlock()
			return FileDiffResult{}, fmt.Errorf("%w: invalid turn %d", ErrNotFound, view.Turn)
		}
		tf, ok := m.turnFileStateLocked(view.Turn, clean)
		if !ok {
			m.mu.Unlock()
			return FileDiffResult{}, fmt.Errorf("%w: %s in turn %d", ErrNotFound, clean, view.Turn)
		}
		before, beforeExisted = tf.before, tf.beforeExisted
		after, afterExisted = tf.after, tf.afterExisted
		skipped = tf.skipped
		pending = m.isFilePendingLocked(clean)
	default:
		m.mu.Unlock()
		return FileDiffResult{}, fmt.Errorf("unknown diff view mode %q", view.Mode)
	}
	m.mu.Unlock()

	res := FileDiffResult{
		Path:     clean,
		Status:   changeStatus(beforeExisted, afterExisted),
		OldHash:  HashFile(before, beforeExisted),
		NewHash:  HashFile(after, afterExisted),
		Pending:  pending,
		TooLarge: skipped,
	}
	if skipped {
		return res, nil
	}
	if isBinaryContent(before) || isBinaryContent(after) {
		res.Binary = true
		return res, nil
	}
	if before == after {
		return res, nil
	}
	hunks, err := diff.Hunks(before, after, diff.DefaultContext)
	if errors.Is(err, diff.ErrTooLarge) {
		res.TooLarge = true
		return res, nil
	}
	if err != nil {
		return FileDiffResult{}, err
	}
	for i := range hunks {
		hunks[i].ID = diff.ComputeHunkID(clean, hunks[i])
	}
	res.Hunks = hunks
	return res, nil
}

// Reject reverts either the selected hunkIDs or the entire pending change
// (when hunkIDs is empty) for rel, verifying that on-disk bytes still match
// the agent's latest snapshot (and ifHash when non-empty). A file with no
// pending change yields ErrStaleHunk before any disk I/O. The write is
// recorded as a kind="reject" entry on the undo stack so /undo or UndoSeq can
// revert the rejection.
func (m *Manager) Reject(rel string, hunkIDs []string, ifHash string) (RejectResult, error) {
	if m == nil {
		return RejectResult{}, ErrDisabled
	}
	clean, err := cleanRel(rel)
	if err != nil {
		return RejectResult{}, err
	}

	m.mu.Lock()
	if _, ok := m.firstBefore[clean]; !ok {
		m.mu.Unlock()
		return RejectResult{}, fmt.Errorf("%w: %s", ErrNotFound, clean)
	}
	if m.isFileSkippedLocked(clean) {
		m.mu.Unlock()
		return RejectResult{}, fmt.Errorf("%w: %s", ErrTooLarge, clean)
	}
	if !m.isFilePendingLocked(clean) {
		// Nothing left to review (accepted, or already reverted to the review
		// base). Rejecting now would write the base again and push a no-op
		// reject record onto the undo stack, so a stale UI must refresh first.
		m.mu.Unlock()
		return RejectResult{}, fmt.Errorf("%w: %s has no pending change", ErrStaleHunk, clean)
	}
	base, baseExisted := m.reviewBaseLocked(clean)
	after, afterExisted := m.lastAfter[clean], m.lastExisted[clean]
	latestSeq := m.latestSeqForLocked(clean)
	expectedHash := HashFile(after, afterExisted)
	m.mu.Unlock()

	if ifHash != "" && ifHash != expectedHash {
		return RejectResult{}, fmt.Errorf("%w: file hash changed", ErrStaleHunk)
	}

	var targetContent string
	var targetExisted bool
	if len(hunkIDs) == 0 {
		targetContent = base
		targetExisted = baseExisted
	} else {
		if isBinaryContent(base) || isBinaryContent(after) {
			return RejectResult{}, ErrBinaryUnsupported
		}
		hunks, err := diff.Hunks(base, after, diff.DefaultContext)
		if errors.Is(err, diff.ErrTooLarge) {
			return RejectResult{}, ErrTooLarge
		}
		if err != nil {
			return RejectResult{}, err
		}
		selected, allSelected, err := selectHunksByID(clean, hunks, hunkIDs)
		if err != nil {
			return RejectResult{}, err
		}
		if allSelected && !baseExisted {
			targetContent = ""
			targetExisted = false
		} else {
			revContent, err := diff.ReverseApply(after, selected)
			if errors.Is(err, diff.ErrHunkMismatch) {
				return RejectResult{}, ErrStaleHunk
			}
			if err != nil {
				return RejectResult{}, err
			}
			targetContent = revContent
			targetExisted = true
		}
	}

	// Off-lock disk verification and atomic write/remove.
	abs := joinRootRel(m.root, clean)
	curContent, curExisted, err := m.readExactForConflict(abs)
	if err != nil {
		return RejectResult{}, err
	}
	if HashFile(curContent, curExisted) != expectedHash {
		return RejectResult{}, fmt.Errorf("%w: %s changed on disk since agent wrote it", ErrExternalModification, clean)
	}

	if err := m.writeOrRemove(abs, targetContent, targetExisted); err != nil {
		return RejectResult{}, fmt.Errorf("reject %s: %w", clean, err)
	}

	// Re-lock and append record only after the write succeeded.
	m.mu.Lock()
	if m.latestSeqForLocked(clean) != latestSeq {
		// Another write landed concurrently despite external locking; still
		// record what we actually wrote so history remains truthful.
		latestSeq = m.latestSeqForLocked(clean)
		_ = latestSeq
	}
	rejectTurn := m.latestWriteTurnForLocked(clean)
	if rejectTurn == 0 {
		rejectTurn = m.currentTurn
	}
	m.seq++
	rec := change{
		Kind:         recordKindReject,
		Rel:          clean,
		Tool:         "reject",
		Turn:         rejectTurn,
		Before:       curContent,
		After:        targetContent,
		Existed:      curExisted,
		AfterExisted: &targetExisted,
		Seq:          m.seq,
		Time:         time.Now().UTC(),
	}
	m.stack = append(m.stack, rec)
	m.lastAfter[clean] = targetContent
	m.lastExisted[clean] = targetExisted
	m.rev++
	rev := m.rev
	m.appendRecordLocked(indexRecord{change: rec})
	cb := m.onChange
	m.mu.Unlock()

	m.notifyChange(cb)

	return RejectResult{
		Seq:   rec.Seq,
		Count: 1,
		Paths: []string{clean},
		Rev:   rev,
	}, nil
}

// TurnFiles returns the sorted relative paths modified in turn (used by the
// daemon to acquire per-path FileStateRegistry locks before calling RejectTurn).
func (m *Manager) TurnFiles(turn int) []string {
	if m == nil || turn <= 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	states := m.turnFileStatesLocked(turn)
	out := make([]string, 0, len(states))
	for _, st := range states {
		out = append(out, st.rel)
	}
	return out
}

// RejectTurn reverts every file changed in turn back to its pre-turn state as
// a pre-flighted, rollback-safe batch. Refuses with ErrTurnSuperseded if a
// later turn also modified any file in turn, or ErrExternalModification if any
// target file was edited outside Sagittarius.
func (m *Manager) RejectTurn(turn int) (RejectResult, error) {
	if m == nil {
		return RejectResult{}, ErrDisabled
	}
	if turn <= 0 {
		return RejectResult{}, fmt.Errorf("%w: invalid turn %d", ErrNotFound, turn)
	}

	type filePlan struct {
		rel           string
		abs           string
		expectContent string
		expectExisted bool
		targetContent string
		targetExisted bool
	}

	m.mu.Lock()
	states := m.turnFileStatesLocked(turn)
	if len(states) == 0 {
		m.mu.Unlock()
		return RejectResult{}, fmt.Errorf("%w: turn %d", ErrNotFound, turn)
	}
	if !m.canRejectTurnLocked(turn) {
		m.mu.Unlock()
		return RejectResult{}, ErrTurnSuperseded
	}

	plans := make([]filePlan, 0, len(states))
	for _, st := range states {
		if st.skipped || m.isFileSkippedLocked(st.rel) {
			m.mu.Unlock()
			return RejectResult{}, fmt.Errorf("%w: %s", ErrTooLarge, st.rel)
		}
		expContent := m.lastAfter[st.rel]
		expExisted := m.lastExisted[st.rel]
		if expContent == st.before && expExisted == st.beforeExisted {
			continue
		}
		plans = append(plans, filePlan{
			rel:           st.rel,
			abs:           joinRootRel(m.root, st.rel),
			expectContent: expContent,
			expectExisted: expExisted,
			targetContent: st.before,
			targetExisted: st.beforeExisted,
		})
	}
	m.mu.Unlock()

	if len(plans) == 0 {
		return RejectResult{}, fmt.Errorf("%w: turn %d already reverted", ErrNotFound, turn)
	}

	// Phase 1 (off-lock): pre-flight verify every file before mutating any.
	for _, p := range plans {
		curContent, curExisted, err := m.readExactForConflict(p.abs)
		if err != nil {
			return RejectResult{}, err
		}
		if HashFile(curContent, curExisted) != HashFile(p.expectContent, p.expectExisted) {
			return RejectResult{}, fmt.Errorf("%w: %s changed on disk since agent wrote it", ErrExternalModification, p.rel)
		}
	}

	// Phase 2 (off-lock): apply writes in deterministic order; roll back prior
	// writes if any step fails (e.g. dropped SSH connection mid-batch).
	var applied []filePlan
	for _, p := range plans {
		if err := m.writeOrRemove(p.abs, p.targetContent, p.targetExisted); err != nil {
			for i := len(applied) - 1; i >= 0; i-- {
				prev := applied[i]
				_ = m.writeOrRemove(prev.abs, prev.expectContent, prev.expectExisted)
			}
			return RejectResult{}, fmt.Errorf("reject turn %d (%s): %w", turn, p.rel, err)
		}
		applied = append(applied, p)
	}

	// Phase 3: commit records only after every file succeeded. Reconcile any
	// accept baselines for reverted files so they do not invert into fake
	// pending diffs.
	m.mu.Lock()
	paths := make([]string, 0, len(applied))
	now := time.Now().UTC()
	var lastSeq int
	acceptsModified := false
	for _, p := range applied {
		m.seq++
		targetExisted := p.targetExisted
		rec := change{
			Kind:         recordKindReject,
			Rel:          p.rel,
			Tool:         "reject",
			Turn:         turn,
			Before:       p.expectContent,
			After:        p.targetContent,
			Existed:      p.expectExisted,
			AfterExisted: &targetExisted,
			Seq:          m.seq,
			Time:         now,
		}
		m.stack = append(m.stack, rec)
		m.lastAfter[p.rel] = p.targetContent
		m.lastExisted[p.rel] = targetExisted
		if _, hadAccept := m.accepts[p.rel]; hadAccept {
			delete(m.accepts, p.rel)
			acceptsModified = true
		}
		m.appendRecordLocked(indexRecord{change: rec})
		paths = append(paths, p.rel)
		lastSeq = rec.Seq
	}
	if acceptsModified {
		m.rewriteIndexLocked()
	}
	m.rev++
	rev := m.rev
	cb := m.onChange
	m.mu.Unlock()

	m.notifyChange(cb)

	return RejectResult{
		Seq:   lastSeq,
		Count: len(applied),
		Paths: paths,
		Rev:   rev,
	}, nil
}

// Accept marks either selected hunks or the whole pending file (when hunkIDs is
// empty) as reviewed by advancing the file's review baseline in the snapshot
// index. Disk is never touched.
func (m *Manager) Accept(rel string, hunkIDs []string) (int, error) {
	if m == nil {
		return 0, ErrDisabled
	}
	clean, err := cleanRel(rel)
	if err != nil {
		return 0, err
	}

	m.mu.Lock()
	if _, ok := m.firstBefore[clean]; !ok {
		m.mu.Unlock()
		return 0, fmt.Errorf("%w: %s", ErrNotFound, clean)
	}
	base, _ := m.reviewBaseLocked(clean)
	after, afterExisted := m.lastAfter[clean], m.lastExisted[clean]
	latestSeq := m.latestSeqForLocked(clean)
	skipped := m.isFileSkippedLocked(clean)
	m.mu.Unlock()

	var newBase string
	var newExisted bool
	if len(hunkIDs) == 0 {
		newBase = after
		newExisted = afterExisted
	} else {
		if skipped {
			return 0, fmt.Errorf("%w: %s", ErrTooLarge, clean)
		}
		if isBinaryContent(base) || isBinaryContent(after) {
			return 0, ErrBinaryUnsupported
		}
		hunks, err := diff.Hunks(base, after, diff.DefaultContext)
		if errors.Is(err, diff.ErrTooLarge) {
			return 0, ErrTooLarge
		}
		if err != nil {
			return 0, err
		}
		selected, allSelected, err := selectHunksByID(clean, hunks, hunkIDs)
		if err != nil {
			return 0, err
		}
		if allSelected {
			newBase = after
			newExisted = afterExisted
		} else {
			fwd, err := diff.ForwardApply(base, selected)
			if errors.Is(err, diff.ErrHunkMismatch) {
				return 0, ErrStaleHunk
			}
			if err != nil {
				return 0, err
			}
			newBase = fwd
			newExisted = true
		}
	}

	now := time.Now().UTC()
	m.mu.Lock()
	if m.latestSeqForLocked(clean) != latestSeq {
		m.mu.Unlock()
		return 0, ErrStaleHunk
	}
	m.accepts[clean] = acceptState{
		base:    newBase,
		existed: newExisted,
		upto:    latestSeq,
		time:    now,
	}
	m.appendRecordLocked(indexRecord{
		change: change{
			Kind:    recordKindAccept,
			Rel:     clean,
			Existed: newExisted,
			Time:    now,
		},
		Base: newBase,
		Upto: latestSeq,
	})
	m.rev++
	rev := m.rev
	cb := m.onChange
	m.mu.Unlock()

	m.notifyChange(cb)
	return rev, nil
}

// AcceptAll marks every currently pending file in the session as reviewed
// without touching disk.
func (m *Manager) AcceptAll() (int, error) {
	if m == nil {
		return 0, ErrDisabled
	}
	now := time.Now().UTC()
	m.mu.Lock()
	rels := make([]string, 0, len(m.firstBefore))
	for rel := range m.firstBefore {
		if m.isFilePendingLocked(rel) {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	for _, rel := range rels {
		latestSeq := m.latestSeqForLocked(rel)
		after := m.lastAfter[rel]
		afterExisted := m.lastExisted[rel]
		m.accepts[rel] = acceptState{
			base:    after,
			existed: afterExisted,
			upto:    latestSeq,
			time:    now,
		}
		m.appendRecordLocked(indexRecord{
			change: change{
				Kind:    recordKindAccept,
				Rel:     rel,
				Existed: afterExisted,
				Time:    now,
			},
			Base: after,
			Upto: latestSeq,
		})
	}
	var cb func()
	if len(rels) > 0 {
		m.rev++
		cb = m.onChange
	}
	rev := m.rev
	m.mu.Unlock()

	m.notifyChange(cb)
	return rev, nil
}

// UndoSeq reverts the top count records only when the stack top's sequence
// number equals expectTopSeq. All files in the batch are pre-flighted against
// disk before any write, and partial write failures roll back already-written
// files without mutating or scrambling m.stack.
func (m *Manager) UndoSeq(expectTopSeq, count int) ([]string, error) {
	if m == nil {
		return nil, ErrDisabled
	}
	if count <= 0 {
		count = 1
	}

	// Phase 1: snapshot the expected batch without popping m.stack yet.
	m.mu.Lock()
	if len(m.stack) == 0 {
		m.mu.Unlock()
		return nil, ErrStaleHunk
	}
	top := m.stack[len(m.stack)-1]
	if top.Seq != expectTopSeq || count > len(m.stack) {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: stack top is seq %d, expected %d", ErrStaleHunk, top.Seq, expectTopSeq)
	}
	batch := make([]change, count)
	for i := 0; i < count; i++ {
		batch[i] = m.stack[len(m.stack)-1-i]
	}
	m.mu.Unlock()

	// Phase 2 (off-lock): pre-flight every file in the batch before mutating disk.
	seenVerify := make(map[string]struct{}, len(batch))
	for _, c := range batch {
		if c.Skipped {
			return nil, fmt.Errorf("%s (%w)", c.Rel, ErrTooLarge)
		}
		if _, dup := seenVerify[c.Rel]; dup {
			continue
		}
		seenVerify[c.Rel] = struct{}{}
		abs := joinRootRel(m.root, c.Rel)
		if err := m.verifyUnmodifiedSinceWrite(abs, c); err != nil {
			return nil, fmt.Errorf("%s (%w)", c.Rel, err)
		}
	}

	// Phase 3 (off-lock): restore files in LIFO order with rollback on failure.
	var applied []change
	for _, c := range batch {
		abs := joinRootRel(m.root, c.Rel)
		if err := m.writeOrRemove(abs, c.Before, c.Existed); err != nil {
			for i := len(applied) - 1; i >= 0; i-- {
				prev := applied[i]
				prevAbs := joinRootRel(m.root, prev.Rel)
				_ = m.writeOrRemove(prevAbs, prev.After, changeAfterExisted(prev))
			}
			return nil, fmt.Errorf("undo %s: %w", c.Rel, err)
		}
		applied = append(applied, c)
	}

	// Phase 4: re-lock and pop the exact verified seq batch (handling any
	// concurrent writes on unrelated files cleanly without scrambling order).
	m.mu.Lock()
	toRemove := make(map[int]struct{}, len(batch))
	for _, c := range batch {
		toRemove[c.Seq] = struct{}{}
	}
	kept := m.stack[:0]
	for _, c := range m.stack {
		if _, drop := toRemove[c.Seq]; !drop {
			kept = append(kept, c)
		}
	}
	m.stack = kept
	restored := make([]string, 0, len(batch))
	for _, c := range batch {
		if acc, ok := m.accepts[c.Rel]; ok && c.Seq <= acc.upto {
			delete(m.accepts, c.Rel)
		}
		m.recomputeTrackingLocked(c.Rel)
		restored = append(restored, c.Rel)
	}
	m.rev++
	m.rewriteIndexLocked()
	cb := m.onChange
	m.mu.Unlock()

	m.notifyChange(cb)
	return restored, nil
}

// TopSeqPaths returns the sorted relative paths of the top count entries if the
// stack top equals expectTopSeq (used by the daemon to acquire path locks
// before calling UndoSeq).
func (m *Manager) TopSeqPaths(expectTopSeq, count int) ([]string, bool) {
	if m == nil {
		return nil, false
	}
	if count <= 0 {
		count = 1
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.stack) == 0 || m.stack[len(m.stack)-1].Seq != expectTopSeq || count > len(m.stack) {
		return nil, false
	}
	seen := make(map[string]struct{}, count)
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		rel := m.stack[len(m.stack)-1-i].Rel
		if _, dup := seen[rel]; !dup {
			seen[rel] = struct{}{}
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out, true
}

func (m *Manager) reviewBaseLocked(rel string) (string, bool) {
	if acc, ok := m.accepts[rel]; ok {
		return acc.base, acc.existed
	}
	return m.firstBefore[rel], m.firstExisted[rel]
}

func (m *Manager) isFileSkippedLocked(rel string) bool {
	for _, c := range m.stack {
		if c.Rel == rel && c.Skipped {
			return true
		}
	}
	return false
}

func (m *Manager) latestSeqForLocked(rel string) int {
	for i := len(m.stack) - 1; i >= 0; i-- {
		if m.stack[i].Rel == rel {
			return m.stack[i].Seq
		}
	}
	return 0
}

func (m *Manager) latestWriteTurnForLocked(rel string) int {
	for i := len(m.stack) - 1; i >= 0; i-- {
		if m.stack[i].Rel == rel && m.stack[i].Kind == recordKindWrite && m.stack[i].Turn > 0 {
			return m.stack[i].Turn
		}
	}
	return 0
}

func (m *Manager) isFilePendingLocked(rel string) bool {
	if m.isFileSkippedLocked(rel) {
		if acc, ok := m.accepts[rel]; ok && acc.upto >= m.latestSeqForLocked(rel) {
			return false
		}
		return true
	}
	base, baseExisted := m.reviewBaseLocked(rel)
	return m.lastAfter[rel] != base || m.lastExisted[rel] != baseExisted
}

type turnFileState struct {
	rel           string
	before        string
	beforeExisted bool
	after         string
	afterExisted  bool
	skipped       bool
}

func (m *Manager) turnFileStatesLocked(turn int) []turnFileState {
	byRel := make(map[string]*turnFileState)
	for _, c := range m.stack {
		if c.Turn != turn {
			continue
		}
		st, ok := byRel[c.Rel]
		if !ok {
			st = &turnFileState{
				rel:           c.Rel,
				before:        c.Before,
				beforeExisted: c.Existed,
			}
			byRel[c.Rel] = st
		}
		st.after = c.After
		st.afterExisted = changeAfterExisted(c)
		if c.Skipped {
			st.skipped = true
		}
	}
	rels := make([]string, 0, len(byRel))
	for rel := range byRel {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	out := make([]turnFileState, 0, len(rels))
	for _, rel := range rels {
		out = append(out, *byRel[rel])
	}
	return out
}

func (m *Manager) turnFileStateLocked(turn int, rel string) (turnFileState, bool) {
	var st turnFileState
	found := false
	for _, c := range m.stack {
		if c.Turn != turn || c.Rel != rel {
			continue
		}
		if !found {
			st = turnFileState{
				rel:           rel,
				before:        c.Before,
				beforeExisted: c.Existed,
			}
			found = true
		}
		st.after = c.After
		st.afterExisted = changeAfterExisted(c)
		if c.Skipped {
			st.skipped = true
		}
	}
	return st, found
}

// canRejectTurnLocked reports whether turn can be safely reverted as a whole:
// no record from a later turn (Turn > turn) may have touched any of turn's files.
func (m *Manager) canRejectTurnLocked(turn int) bool {
	touched := make(map[string]struct{})
	for _, c := range m.stack {
		if c.Turn == turn {
			touched[c.Rel] = struct{}{}
		}
	}
	if len(touched) == 0 {
		return false
	}
	for _, c := range m.stack {
		if c.Turn > turn {
			if _, ok := touched[c.Rel]; ok {
				return false
			}
		}
	}
	return true
}

func (m *Manager) readExactForConflict(abs string) (content string, existed bool, err error) {
	info, err := m.fs.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	if info.IsDir() {
		return "", true, fmt.Errorf("%w: path is now a directory", ErrExternalModification)
	}
	if info.Size() > int64(m.maxFileBytes) {
		return "", true, fmt.Errorf("%w: file grew past snapshot limit", ErrExternalModification)
	}
	data, err := m.fs.ReadFile(abs)
	if err != nil {
		return "", false, err
	}
	return string(data), true, nil
}

func (m *Manager) writeOrRemove(abs, content string, existed bool) error {
	if !existed {
		if err := m.fs.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := m.fs.MkdirAll(dirForRoot(m.root, abs), 0o755); err != nil {
		return err
	}
	perm := fs.FileMode(0o644)
	if info, err := m.fs.Stat(abs); err == nil && !info.IsDir() {
		perm = info.Mode().Perm()
	}
	return m.fs.WriteFile(abs, []byte(content), perm)
}

// CleanRel normalizes a workspace-relative path (converting '\' to '/' and
// rejecting absolute paths, NUL bytes, and parent traversal) so daemon lock
// keys and protected-path checks match Manager methods identically.
func CleanRel(rel string) (string, error) {
	return cleanRel(rel)
}

func cleanRel(rel string) (string, error) {
	s := strings.TrimSpace(rel)
	if s == "" || strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("%w: empty path", ErrNotFound)
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, `\`) || filepath.IsAbs(s) {
		return "", fmt.Errorf("%w: path must be relative", ErrNotFound)
	}
	cleaned := path.Clean(strings.ReplaceAll(s, `\`, "/"))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: invalid relative path %q", ErrNotFound, rel)
	}
	return cleaned, nil
}

func selectHunksByID(rel string, hunks []diff.Hunk, ids []string) (selected []diff.Hunk, all bool, err error) {
	byID := make(map[string]diff.Hunk, len(hunks))
	for _, h := range hunks {
		id := diff.ComputeHunkID(rel, h)
		h.ID = id
		byID[id] = h
	}
	seen := make(map[string]struct{}, len(ids))
	selected = make([]diff.Hunk, 0, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		h, ok := byID[id]
		if !ok {
			return nil, false, fmt.Errorf("%w: unknown hunk %q", ErrStaleHunk, id)
		}
		seen[id] = struct{}{}
		selected = append(selected, h)
	}
	return selected, len(selected) == len(hunks), nil
}

func countDiffLines(before, after string) (adds, dels int, tooLarge bool) {
	if before == after {
		return 0, 0, false
	}
	hunks, err := diff.Hunks(before, after, 0)
	if errors.Is(err, diff.ErrTooLarge) {
		return 0, 0, true
	}
	if err != nil {
		return 0, 0, false
	}
	for _, h := range hunks {
		for _, l := range h.Lines {
			switch l.Op {
			case '+':
				adds++
			case '-':
				dels++
			}
		}
	}
	return adds, dels, false
}
