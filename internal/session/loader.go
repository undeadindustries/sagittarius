package session

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// LoadSession reads a single session JSONL file and returns a ConversationRecord.
// Returns an error if the file cannot be read, contains a record exceeding
// sessionMaxLineBytes, or contains no valid metadata.
func LoadSession(filePath string) (*ConversationRecord, error) {
	return loadSessionWithLimit(filePath, sessionMaxLineBytes)
}

func loadSessionWithLimit(filePath string, maxLineBytes int) (*ConversationRecord, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("session: open %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	var meta MetadataRecord
	var messages []MessageRecord
	var events []EventRecord
	var compaction *CompactionMarker

	reader := bufio.NewReaderSize(f, sessionReadBufferBytes)
	var scratch []byte
	for {
		line, readErr := readBoundedLineSlice(reader, &scratch, maxLineBytes)
		if errors.Is(readErr, errLineTooLong) {
			return nil, fmt.Errorf("session: %s: record exceeds %d bytes: %w", filePath, maxLineBytes, errLineTooLong)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("session: read %s: %w", filePath, readErr)
		}
		if len(line) > 0 {
			parseLineWithEvents(line, &meta, &messages, &events, &compaction)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	if meta.SessionID == "" {
		return nil, fmt.Errorf("session: file %s has no valid metadata", filePath)
	}

	return &ConversationRecord{
		SessionID:           meta.SessionID,
		ProjectHash:         meta.ProjectHash,
		StartTime:           coalesce(meta.StartTime, time.Now().UTC().Format(time.RFC3339)),
		LastUpdated:         coalesce(meta.LastUpdated, time.Now().UTC().Format(time.RFC3339)),
		Summary:             meta.Summary,
		Branch:              meta.Branch,
		Kind:                meta.Kind,
		ParentSessionID:     meta.ParentSessionID,
		ParentCallID:        meta.ParentCallID,
		SubagentClass:       meta.SubagentClass,
		AgentVersion:        meta.AgentVersion,
		PersonaPreset:       meta.PersonaPreset,
		Outcome:             meta.Outcome,
		CleanExit:           meta.CleanExit,
		SessionGrants:       meta.SessionGrants,
		Goal:                meta.Goal,
		Grill:               meta.Grill,
		Constraints:         derefConstraints(meta.Constraints),
		ReadOnly:            meta.ReadOnly,
		Yolo:                meta.Yolo,
		ChatSettings:        config.SanitizeChatSettings(meta.ChatSettings),
		Scratchpad:          derefString(meta.Scratchpad),
		Archived:            derefBool(meta.Archived),
		Temporary:           derefBool(meta.Temporary),
		SideQuestion:        derefBool(meta.SideQuestion),
		Isolated:            meta.Isolated,
		BranchedFromPreview: meta.BranchedFromPreview,
		BranchedDuringTurn:  meta.BranchedDuringTurn,
		TeamState:           meta.TeamState,
		LastCompaction:      compaction,
		Events:              events,
		Messages:            messages,
	}, nil
}

// derefBool flattens a pointer-indirected metadata bool for consumers.
func derefBool(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}

// derefString flattens a pointer-indirected metadata string for consumers.
func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// derefConstraints converts the pointer-indirected wire representation back
// into a plain slice for consumers: nil pointer (never set) and a pointer to
// an empty slice (explicitly cleared) both surface as a nil/empty result,
// since ConversationRecord has no further use for the distinction.
func derefConstraints(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

// controlLineRecord decodes $-prefixed JSONL control records in a single pass
// without intermediate map[string]json.RawMessage allocations.
type controlLineRecord struct {
	Event    *EventRecord      `json:"$event"`
	Compact  *CompactionMarker `json:"$compact"`
	RewindTo *string           `json:"$rewindTo"`
	Set      *MetadataRecord   `json:"$set"`
}

var (
	sessionIDKeyMarker = []byte(`"sessionId"`)
	controlKeyMarker   = []byte(`"$`)
)

// looksLikeControlLine reports whether line begins with a $-prefixed JSON key
// (e.g. {"$set":...}, {"$event":...}, {"$compact":...}, {"$rewindTo":...}).
func looksLikeControlLine(line []byte) bool {
	if len(line) < 4 || line[0] != '{' {
		return false
	}
	i := 1
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i+1 < len(line) && line[i] == '"' && line[i+1] == '$'
}

// applyControlLine decodes and applies one $-prefixed control record. Returns
// true when line was a valid JSON object handled as a control record (or
// failed JSON decoding so callers should skip it).
func applyControlLine(line []byte, meta *MetadataRecord, messages *[]MessageRecord, events *[]EventRecord, compaction **CompactionMarker) bool {
	var ctrl controlLineRecord
	if err := json.Unmarshal(line, &ctrl); err != nil {
		return true // skip unparseable lines
	}
	switch {
	case ctrl.Event != nil:
		if events != nil && ctrl.Event.Type != "" {
			*events = append(*events, *ctrl.Event)
		}
		return true
	case ctrl.Compact != nil:
		if compaction != nil {
			cm := *ctrl.Compact
			if cm.Keep < 0 || (cm.Summary == "" && cm.Keep == 0) {
				slog.Warn("session: ignoring malformed $compact marker", "keep", cm.Keep, "reason", cm.Reason)
				return true
			}
			cm.MessageIndex = len(*messages)
			*compaction = &cm
		}
		return true
	case ctrl.RewindTo != nil:
		if *ctrl.RewindTo != "" {
			applyRewind(messages, *ctrl.RewindTo)
			if compaction != nil && *compaction != nil && len(*messages) < (*compaction).MessageIndex {
				*compaction = nil
			}
		}
		return true
	case ctrl.Set != nil:
		applyMetaUpdate(meta, ctrl.Set)
		return true
	default:
		return false
	}
}

// parseLineWithEvents interprets one JSONL line in a single pass for regular
// message and control records, updating meta, messages, events, and compaction.
func parseLineWithEvents(line []byte, meta *MetadataRecord, messages *[]MessageRecord, events *[]EventRecord, compaction **CompactionMarker) {
	if looksLikeControlLine(line) {
		if applyControlLine(line, meta, messages, events, compaction) {
			return
		}
	}

	// Regular message record fast path: single json.Unmarshal pass.
	var msg MessageRecord
	if err := json.Unmarshal(line, &msg); err != nil {
		return // skip unparseable lines
	}
	if msg.ID != "" {
		*messages = append(*messages, msg)
		return
	}

	// Fallback for non-message lines: rare hand-edited control lines whose
	// $-key was not first, or the initial MetadataRecord header (no id field).
	if bytes.Contains(line, controlKeyMarker) {
		if applyControlLine(line, meta, messages, events, compaction) {
			return
		}
	}
	if bytes.Contains(line, sessionIDKeyMarker) {
		var header MetadataRecord
		if err := json.Unmarshal(line, &header); err == nil && header.SessionID != "" {
			if meta.SessionID == "" {
				*meta = header
			} else {
				_ = json.Unmarshal(line, meta)
			}
		}
	}
}

// applyRewind removes messages from rewindID onwards (inclusive).
func applyRewind(messages *[]MessageRecord, rewindID string) {
	for i, m := range *messages {
		if m.ID == rewindID {
			*messages = (*messages)[:i]
			return
		}
	}
	// If not found, clear everything (matches fork behaviour).
	*messages = (*messages)[:0]
}

// metaEntry is a lightweight per-message view collected during the metadata-only
// scan so $rewindTo records can trim the list before counts/preview are computed,
// keeping --list-sessions consistent with LoadSession for rewound sessions.
type metaEntry struct {
	id        string
	isUser    bool
	isUOrA    bool
	firstText string
}

// trimEntriesAt removes entries from rewindID onwards (inclusive), mirroring
// applyRewind: an unknown id clears everything (matches fork behaviour).
func trimEntriesAt(entries []metaEntry, rewindID string) []metaEntry {
	for i, e := range entries {
		if e.id == rewindID {
			return entries[:i]
		}
	}
	return entries[:0]
}

// sessionLoad holds a SessionInfo plus a transient hasUOrA flag used during listing.
type sessionLoad struct {
	info    SessionInfo
	hasUOrA bool
}

type cachedSessionInfo struct {
	modTimeNano int64
	size        int64
	load        sessionLoad // IsCurrentSession is computed per caller
}

var (
	sessionInfoCacheMu sync.RWMutex
	sessionInfoCache   = make(map[string]cachedSessionInfo)
)

// ListSessions returns all valid sessions in chatsDir sorted by StartTime (oldest first).
// Corrupted files and files with no user/assistant messages are silently skipped.
// Parsed metadata is cached in memory keyed by (path, mtime, size) so repeated
// daemon project/list and session/list scans skip re-parsing unchanged files.
func ListSessions(chatsDir, currentSessionID string) ([]SessionInfo, error) {
	entries, err := os.ReadDir(chatsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("session: read dir %s: %w", chatsDir, err)
	}

	var loads []sessionLoad
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, SessionFilePrefix) {
			continue
		}
		if !strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".json") {
			continue
		}

		fullPath := filepath.Join(chatsDir, name)
		sl, err := loadDirEntryInfoCached(e, fullPath, currentSessionID)
		if err != nil {
			slog.Debug("session: skipping corrupted file", "file", name, "err", err)
			continue
		}
		if !sl.hasUOrA {
			continue
		}
		loads = append(loads, *sl)
	}

	// Deduplicate by session ID, keeping the most recently updated.
	loads = deduplicateLoads(loads)

	// Sort oldest-first for stable numbering.
	slices.SortFunc(loads, func(a, b sessionLoad) int {
		return cmp.Compare(a.info.StartTime, b.info.StartTime)
	})

	infos := make([]SessionInfo, len(loads))
	for i, sl := range loads {
		sl.info.Index = i + 1
		infos[i] = sl.info
	}
	return infos, nil
}

// loadDirEntryInfoCached serves session metadata from sessionInfoCache keyed by
// (path, mtime, size), falling back to an uncached scan if stat fails.
func loadDirEntryInfoCached(e os.DirEntry, fullPath, currentSessionID string) (*sessionLoad, error) {
	if fi, err := e.Info(); err == nil {
		return loadSessionInfoCached(fullPath, fi.ModTime().UnixNano(), fi.Size(), currentSessionID)
	}
	return loadSessionInfo(fullPath, currentSessionID)
}

func loadSessionInfoCached(filePath string, modTimeNano, size int64, currentSessionID string) (*sessionLoad, error) {
	sessionInfoCacheMu.RLock()
	cached, ok := sessionInfoCache[filePath]
	sessionInfoCacheMu.RUnlock()
	if ok && cached.modTimeNano == modTimeNano && cached.size == size {
		sl := cached.load
		sl.info.IsCurrentSession = isCurrentSessionMatch(sl.info.ID, sl.info.FileName, currentSessionID)
		return &sl, nil
	}

	sl, err := loadSessionInfo(filePath, "")
	if err != nil {
		return nil, err
	}

	sessionInfoCacheMu.Lock()
	sessionInfoCache[filePath] = cachedSessionInfo{
		modTimeNano: modTimeNano,
		size:        size,
		load:        *sl,
	}
	sessionInfoCacheMu.Unlock()

	out := *sl
	out.info.IsCurrentSession = isCurrentSessionMatch(out.info.ID, out.info.FileName, currentSessionID)
	return &out, nil
}

// isCurrentSessionMatch checks whether metadata ID or filename matches currentSessionID.
// Prefer an exact match on the parsed metadata session id. The legacy filename
// substring check was unsound because deriveFileKey substitutes a random hex key
// for non-UUID ids, so keep the filename fallback only for legacy files.
func isCurrentSessionMatch(metaID, fileName, currentSessionID string) bool {
	if currentSessionID == "" {
		return false
	}
	if metaID == currentSessionID {
		return true
	}
	if len(currentSessionID) >= 8 {
		return strings.Contains(fileName, currentSessionID[:8])
	}
	return false
}

// metaScanRecord is the narrow projection the listing scan decodes per line.
// It names only the routing keys, so encoding/json skips message content,
// tool results, and reasoning without allocating them; on week-long chats
// that content is almost the entire file.
type metaScanRecord struct {
	ID        string          `json:"id"`
	Type      MessageType     `json:"type"`
	SessionID string          `json:"sessionId"`
	RewindTo  json.RawMessage `json:"$rewindTo"`
	Set       json.RawMessage `json:"$set"`
}

// userContentRecord decodes only a user message's parts, used when the scan
// still needs a first-user-message title.
type userContentRecord struct {
	Content []Part `json:"content"`
}

// scanMetaLine folds one JSONL line into meta/entries. Malformed lines are
// ignored, matching LoadSession's tolerance for torn appends.
func scanMetaLine(line []byte, meta *MetadataRecord, entries []metaEntry) []metaEntry {
	var rec metaScanRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return entries
	}
	switch {
	case rec.RewindTo != nil:
		var id string
		if err := json.Unmarshal(rec.RewindTo, &id); err == nil && id != "" {
			entries = trimEntriesAt(entries, id)
		}
	case rec.Set != nil:
		var setMeta MetadataRecord
		if err := json.Unmarshal(rec.Set, &setMeta); err == nil {
			applyMetaUpdate(meta, &setMeta)
		}
	case rec.ID == "" && rec.SessionID != "":
		// Header line; small, so the full decode is cheap. A malformed
		// header leaves meta empty and the caller reports "no metadata".
		if err := json.Unmarshal(line, meta); err != nil {
			slog.Debug("session: malformed metadata header", "err", err)
		}
	case rec.ID != "":
		e := metaEntry{
			id:     rec.ID,
			isUser: rec.Type == MessageTypeUser,
			isUOrA: rec.Type == MessageTypeUser || rec.Type == MessageTypeModel,
		}
		// Only the earliest surviving user message titles the session, so
		// decode content only while no user entry is retained (a $rewindTo
		// can drop the first one, promoting a later message).
		if e.isUser && !hasUserEntry(entries) {
			var uc userContentRecord
			if err := json.Unmarshal(line, &uc); err == nil {
				e.firstText = extractTextFromParts(uc.Content)
			}
		}
		entries = append(entries, e)
	}
	return entries
}

// hasUserEntry reports whether any retained entry is a user message. The
// earliest user is normally entries[0] or [1], so this returns almost
// immediately once a title exists.
func hasUserEntry(entries []metaEntry) bool {
	for i := range entries {
		if entries[i].isUser {
			return true
		}
	}
	return false
}

// loadSessionInfo performs a fast metadata-only scan of a JSONL file.
func loadSessionInfo(filePath, currentSessionID string) (*sessionLoad, error) {
	return loadSessionInfoWithLimit(filePath, currentSessionID, sessionMaxLineBytes)
}

func loadSessionInfoWithLimit(filePath, currentSessionID string, maxLineBytes int) (*sessionLoad, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var meta MetadataRecord
	var entries []metaEntry

	reader := bufio.NewReaderSize(f, sessionReadBufferBytes)
	var scratch []byte
	for {
		line, readErr := readBoundedLineSlice(reader, &scratch, maxLineBytes)
		if errors.Is(readErr, errLineTooLong) {
			slog.Warn("session: skipping oversized record during metadata scan",
				"file", filepath.Base(filePath), "maxBytes", maxLineBytes)
			continue
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("session: read %s: %w", filePath, readErr)
		}
		if len(line) > 0 {
			entries = scanMetaLine(line, &meta, entries)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	if meta.SessionID == "" {
		return nil, fmt.Errorf("no metadata")
	}

	var msgCount int
	var firstUserMsg string
	var hasUOrA bool
	for _, e := range entries {
		msgCount++
		if e.isUOrA {
			hasUOrA = true
		}
		if firstUserMsg == "" && e.isUser {
			firstUserMsg = e.firstText
		}
	}

	baseName := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	fileName := filepath.Base(filePath)

	isCurrentSession := isCurrentSessionMatch(meta.SessionID, fileName, currentSessionID)

	displayName := cleanMessage(firstUserMsg)
	if meta.Summary != "" {
		displayName = meta.Summary
	}
	if displayName == "" {
		displayName = "Empty conversation"
	}

	startTime := coalesce(meta.StartTime, time.Now().UTC().Format(time.RFC3339))
	lastUpdated := coalesce(meta.LastUpdated, startTime)

	var activeTeamMembers []TeamMemberSnapshot
	if meta.TeamState.IsActive() && len(meta.TeamState.MemberSessionIDs) > 0 {
		byID := make(map[string]TeamMemberSnapshot, len(meta.TeamState.Members))
		for _, m := range meta.TeamState.Members {
			if sid := strings.TrimSpace(m.SessionID); sid != "" {
				byID[sid] = m
			}
		}
		activeTeamMembers = make([]TeamMemberSnapshot, 0, len(meta.TeamState.MemberSessionIDs))
		for _, rawID := range meta.TeamState.MemberSessionIDs {
			mid := strings.TrimSpace(rawID)
			if mid == "" {
				continue
			}
			if snap, ok := byID[mid]; ok {
				snap.SessionID = mid
				activeTeamMembers = append(activeTeamMembers, snap)
			} else {
				activeTeamMembers = append(activeTeamMembers, TeamMemberSnapshot{SessionID: mid})
			}
		}
	}

	return &sessionLoad{
		info: SessionInfo{
			ID:                  meta.SessionID,
			File:                baseName,
			FileName:            fileName,
			StartTime:           startTime,
			LastUpdated:         lastUpdated,
			MessageCount:        msgCount,
			DisplayName:         displayName,
			Branch:              meta.Branch,
			CleanExit:           meta.CleanExit,
			FirstUserMessage:    cleanMessage(firstUserMsg),
			IsCurrentSession:    isCurrentSession,
			Archived:            derefBool(meta.Archived),
			Temporary:           derefBool(meta.Temporary),
			ParentSessionID:     meta.ParentSessionID,
			Kind:                meta.Kind,
			SideQuestion:        derefBool(meta.SideQuestion),
			Isolated:            meta.Isolated,
			BranchedFromPreview: meta.BranchedFromPreview,
			BranchedDuringTurn:  meta.BranchedDuringTurn,
			IsTeamLead:          meta.TeamState.IsActive(),
			IsPaused:            meta.TeamState.IsActive() && meta.TeamState.Pause != nil,
			TeamMembers:         activeTeamMembers,
		},
		hasUOrA: hasUOrA,
	}, nil
}

// DeleteSession removes the session file from chatsDir using os.OpenRoot so
// symlinks or traversal segments in fileName cannot escape chatsDir.
func DeleteSession(chatsDir, fileName string) error {
	if fileName == "" || strings.ContainsAny(fileName, `/\`) || fileName == "." || fileName == ".." {
		return fmt.Errorf("session: delete: invalid session file name %q", fileName)
	}
	target := filepath.Join(chatsDir, fileName)
	sessionInfoCacheMu.Lock()
	delete(sessionInfoCache, target)
	sessionInfoCacheMu.Unlock()

	root, err := os.OpenRoot(chatsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("session: open chats dir %s: %w", chatsDir, err)
	}
	defer func() { _ = root.Close() }()
	if err := root.Remove(fileName); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("session: delete %s: %w", fileName, err)
	}
	return nil
}

// DeleteSessionByID removes every session file in chatsDir whose metadata
// session ID equals sessionID exactly, and returns how many were removed.
// ListSessions collapses files sharing one ID into the newest, so deleting
// only the listed file would resurface an older copy under the same ID.
// Matching is exact on purpose: unlike Selector.Find this never accepts a
// list index or prefix, so a stale UI row cannot delete the wrong chat.
func DeleteSessionByID(chatsDir, sessionID string) (int, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0, errors.New("session: delete: session id is required")
	}
	entries, err := os.ReadDir(chatsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("session: read dir %s: %w", chatsDir, err)
	}
	removed := 0
	for _, e := range entries {
		if !isSessionFile(e) {
			continue
		}
		name := e.Name()
		sl, lErr := loadDirEntryInfoCached(e, filepath.Join(chatsDir, name), "")
		if lErr != nil || sl.info.ID != sessionID {
			continue
		}
		if dErr := DeleteSession(chatsDir, name); dErr != nil {
			return removed, dErr
		}
		removed++
	}
	return removed, nil
}

// ListFilter selects which saved chats a list shows.
type ListFilter struct {
	// IncludeArchived keeps archived sessions in the result when true.
	IncludeArchived bool
	// OnlyArchived returns only archived sessions when true.
	OnlyArchived bool
	// IsLive reports whether a session ID is currently live. Temporary sessions
	// are included only when IsLive != nil && IsLive(id); non-live temporary
	// records are always hidden so crashed or orphaned temp chats never appear.
	IsLive func(id string) bool
}

// FilterSessions returns the subset of infos matching f, re-indexing Index
// (1-based) on the returned copy without mutating the input slice. Side
// Questions and non-main child transcripts (subagents, evaluators) are always
// excluded so they never pollute default chat listings.
func FilterSessions(infos []SessionInfo, f ListFilter) []SessionInfo {
	out := make([]SessionInfo, 0, len(infos))
	for _, info := range infos {
		if info.SideQuestion || info.Isolated || (info.Kind != "" && info.Kind != "main") {
			continue
		}
		if info.Temporary {
			if f.IsLive == nil || !f.IsLive(info.ID) {
				continue
			}
		}
		if f.OnlyArchived {
			if !info.Archived {
				continue
			}
		} else if !f.IncludeArchived && info.Archived {
			continue
		}
		info.Index = len(out) + 1
		out = append(out, info)
	}
	return out
}

// ListSideQuestions returns all saved Side Question sessions in chatsDir whose
// ParentSessionID matches parentSessionID, sorted oldest-first by StartTime
// with 1-based Index values. Returns nil when parentSessionID is blank.
func ListSideQuestions(chatsDir, parentSessionID string) ([]SessionInfo, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil, nil
	}
	all, err := ListSessions(chatsDir, "")
	if err != nil {
		return nil, err
	}
	out := make([]SessionInfo, 0)
	for _, info := range all {
		if !info.SideQuestion || info.ParentSessionID != parentSessionID {
			continue
		}
		info.Index = len(out) + 1
		out = append(out, info)
	}
	return out, nil
}

// SetArchivedByID appends a $set {archived: archived} line to every session
// file in chatsDir whose metadata session ID equals sessionID exactly, and
// invalidates the info cache for each modified file. Matching is exact,
// mirroring DeleteSessionByID so stale UI rows cannot archive the wrong chat.
func SetArchivedByID(chatsDir, sessionID string, archived bool) (int, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0, errors.New("session: archive: session id is required")
	}
	entries, err := os.ReadDir(chatsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("session: read dir %s: %w", chatsDir, err)
	}
	setLine, err := json.Marshal(SetRecord{
		Set: &MetadataRecord{
			Archived: &archived,
		},
	})
	if err != nil {
		return 0, fmt.Errorf("session: marshal archive update: %w", err)
	}
	setLine = append(setLine, '\n')

	updated := 0
	for _, e := range entries {
		name := e.Name()
		if !isSessionFile(e) {
			continue
		}
		fullPath := filepath.Join(chatsDir, name)
		sl, lErr := loadDirEntryInfoCached(e, fullPath, "")
		if lErr != nil || sl.info.ID != sessionID {
			continue
		}
		if err := appendRawLineAndInvalidate(fullPath, setLine); err != nil {
			return updated, fmt.Errorf("session: update %s: %w", name, err)
		}
		updated++
	}
	return updated, nil
}

// SetTemporaryForChildren appends a $set {temporary: temporary} line to every
// child record in chatsDir whose root ancestor (via parentSessionId) equals
// rootID (excluding rootID itself, which the active Recorder updates directly).
// Used when promoting (/chat keep) or demoting (/chat temp) a live session so
// already-written subagent, evaluator, and sidebar transcripts match.
func SetTemporaryForChildren(chatsDir, rootID string, temporary bool) (int, error) {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return 0, nil
	}
	tree, err := scanSessionTree(chatsDir)
	if err != nil {
		return 0, err
	}
	setLine, err := json.Marshal(SetRecord{
		Set: &MetadataRecord{
			Temporary: &temporary,
		},
	})
	if err != nil {
		return 0, fmt.Errorf("session: marshal temporary update: %w", err)
	}
	setLine = append(setLine, '\n')

	updated := 0
	for _, sf := range tree.files {
		if sf.info.ID == rootID || sf.info.ParentSessionID == "" {
			continue
		}
		if resolveRootAncestor(sf.info.ID, tree.parentByID) != rootID {
			continue
		}
		if err := appendRawLineAndInvalidate(sf.fullPath, setLine); err != nil {
			return updated, fmt.Errorf("session: update child %s: %w", sf.fileName, err)
		}
		updated++
	}
	return updated, nil
}

// DeleteTemporaryTree removes every session file in chatsDir marked Temporary
// whose root ancestor (via parentSessionId) is in rootIDs. It refuses to delete
// any record that does not have Temporary == true (or whose root record on disk
// is non-temporary or unreadable), so a caller bug or I/O error can never
// delete a permanent chat.
func DeleteTemporaryTree(chatsDir string, rootIDs []string) (int, error) {
	roots := make(map[string]struct{}, len(rootIDs))
	for _, id := range rootIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			roots[trimmed] = struct{}{}
		}
	}
	if len(roots) == 0 {
		return 0, nil
	}

	tree, err := scanSessionTree(chatsDir)
	if err != nil {
		return 0, err
	}

	removed := 0
	for _, sf := range tree.files {
		root := resolveRootAncestor(sf.info.ID, tree.parentByID)
		if _, match := roots[root]; !match {
			continue
		}
		// Safety gate: never delete any non-temporary record, and never delete
		// a child whose surviving root record on disk was promoted to permanent
		// or could not be read.
		if !sf.info.Temporary {
			slog.Warn("session: refusing to delete non-temporary record in temporary cleanup",
				"session", sf.info.ID, "file", sf.fileName)
			continue
		}
		rootInfo, ok := tree.infoByID[root]
		if ok && !rootInfo.Temporary {
			slog.Warn("session: refusing to delete child of non-temporary root",
				"session", sf.info.ID, "root", root, "file", sf.fileName)
			continue
		}
		if !ok && tree.unreadable > 0 {
			slog.Warn("session: skipping temp cleanup; root record unreadable",
				"session", sf.info.ID, "root", root, "file", sf.fileName)
			continue
		}
		if err := DeleteSession(chatsDir, sf.fileName); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// SweepTemporary removes orphaned temporary session files in chatsDir whose
// root ancestor is not live according to isLive. When isLive is nil, nothing is
// deleted (fail-closed so a missing liveness check cannot wipe live chats).
// Returns the unique session IDs that were removed so callers can also clean up
// associated snapshot indices.
func SweepTemporary(chatsDir string, isLive func(id string) bool) ([]string, error) {
	if isLive == nil {
		return nil, nil
	}
	tree, err := scanSessionTree(chatsDir)
	if err != nil {
		return nil, err
	}

	liveCache := make(map[string]bool)
	checkLive := func(root string) bool {
		if v, ok := liveCache[root]; ok {
			return v
		}
		v := isLive(root)
		liveCache[root] = v
		return v
	}

	var deletedIDs []string
	seenDeleted := make(map[string]struct{})
	for _, sf := range tree.files {
		if !sf.info.Temporary {
			continue
		}
		root := resolveRootAncestor(sf.info.ID, tree.parentByID)
		rootInfo, ok := tree.infoByID[root]
		if ok && !rootInfo.Temporary {
			continue
		}
		if !ok && tree.unreadable > 0 {
			slog.Warn("session: skipping temp sweep; root record unreadable",
				"session", sf.info.ID, "root", root, "file", sf.fileName)
			continue
		}
		if checkLive(root) {
			continue
		}
		if err := DeleteSession(chatsDir, sf.fileName); err != nil {
			return deletedIDs, err
		}
		if _, seen := seenDeleted[sf.info.ID]; !seen {
			seenDeleted[sf.info.ID] = struct{}{}
			deletedIDs = append(deletedIDs, sf.info.ID)
		}
	}
	return deletedIDs, nil
}

type scannedSessionFile struct {
	fileName string
	fullPath string
	info     SessionInfo
}

type sessionTree struct {
	files      []scannedSessionFile
	parentByID map[string]string
	infoByID   map[string]SessionInfo
	unreadable int
}

func isSessionFile(e os.DirEntry) bool {
	if e.IsDir() {
		return false
	}
	name := e.Name()
	if !strings.HasPrefix(name, SessionFilePrefix) {
		return false
	}
	return strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".json")
}

// scanSessionTree reads metadata for every session file in chatsDir (including
// zero-message files and child transcripts that ListSessions omits) so
// temporary cleanup and sweep operate on the full parent-child graph.
// Unreadable files are counted so callers can fail closed when an ancestor
// cannot be verified.
func scanSessionTree(chatsDir string) (sessionTree, error) {
	entries, err := os.ReadDir(chatsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return sessionTree{}, nil
		}
		return sessionTree{}, fmt.Errorf("session: read dir %s: %w", chatsDir, err)
	}
	tree := sessionTree{
		parentByID: make(map[string]string, len(entries)),
		infoByID:   make(map[string]SessionInfo, len(entries)),
	}
	for _, e := range entries {
		if !isSessionFile(e) {
			continue
		}
		name := e.Name()
		fullPath := filepath.Join(chatsDir, name)
		sl, lErr := loadDirEntryInfoCached(e, fullPath, "")
		if lErr != nil {
			tree.unreadable++
			slog.Warn("session: unreadable session file during tree scan", "file", name, "err", lErr)
			continue
		}
		tree.files = append(tree.files, scannedSessionFile{
			fileName: name,
			fullPath: fullPath,
			info:     sl.info,
		})
		if sl.info.ParentSessionID != "" {
			tree.parentByID[sl.info.ID] = sl.info.ParentSessionID
		}
		if prev, exists := tree.infoByID[sl.info.ID]; !exists || sl.info.LastUpdated >= prev.LastUpdated {
			tree.infoByID[sl.info.ID] = sl.info
		}
	}
	return tree, nil
}

// resolveRootAncestor walks parentByID from id until reaching an ancestor with
// no parent, guarding against cycles.
func resolveRootAncestor(id string, parentByID map[string]string) string {
	cur := id
	visited := make(map[string]struct{}, 4)
	for {
		visited[cur] = struct{}{}
		parent := parentByID[cur]
		if parent == "" {
			return cur
		}
		if _, seen := visited[parent]; seen {
			return cur
		}
		cur = parent
	}
}

func appendRawLineAndInvalidate(fullPath string, line []byte) error {
	f, err := os.OpenFile(fullPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, wErr := f.Write(line)
	cErr := f.Close()
	sessionInfoCacheMu.Lock()
	delete(sessionInfoCache, fullPath)
	sessionInfoCacheMu.Unlock()
	if wErr != nil {
		return wErr
	}
	return cErr
}

func applyMetaUpdate(dst, src *MetadataRecord) {
	if src.SessionID != "" {
		dst.SessionID = src.SessionID
	}
	if src.ProjectHash != "" {
		dst.ProjectHash = src.ProjectHash
	}
	if src.StartTime != "" {
		dst.StartTime = src.StartTime
	}
	if src.LastUpdated != "" {
		dst.LastUpdated = src.LastUpdated
	}
	if src.Summary != "" {
		dst.Summary = src.Summary
	}
	if src.Branch != "" {
		dst.Branch = src.Branch
	}
	if src.CleanExit {
		dst.CleanExit = true
	}
	if src.Kind != "" {
		dst.Kind = src.Kind
	}
	if src.ParentSessionID != "" {
		dst.ParentSessionID = src.ParentSessionID
	}
	if src.ParentCallID != "" {
		dst.ParentCallID = src.ParentCallID
	}
	if src.SubagentClass != "" {
		dst.SubagentClass = src.SubagentClass
	}
	if src.AgentVersion != "" {
		dst.AgentVersion = src.AgentVersion
	}
	if src.PersonaPreset != "" {
		dst.PersonaPreset = src.PersonaPreset
	}
	if src.Outcome != "" {
		dst.Outcome = src.Outcome
	}
	if src.GoalCleared {
		dst.Goal = nil
	}
	if src.Goal != nil {
		dst.Goal = src.Goal
	}
	if src.Grill != nil {
		dst.Grill = src.Grill
	}
	if src.Constraints != nil {
		dst.Constraints = src.Constraints
	}
	if src.ReadOnly != nil {
		dst.ReadOnly = src.ReadOnly
	}
	if src.Yolo != nil {
		dst.Yolo = src.Yolo
	}
	if src.ChatSettings != nil {
		dst.ChatSettings = src.ChatSettings
	}
	if src.Scratchpad != nil {
		dst.Scratchpad = src.Scratchpad
	}
	if src.Archived != nil {
		dst.Archived = src.Archived
	}
	if src.Temporary != nil {
		dst.Temporary = src.Temporary
	}
	if src.SideQuestion != nil {
		dst.SideQuestion = src.SideQuestion
	}
	if src.Isolated {
		dst.Isolated = true
	}
	if src.BranchedFromPreview != "" {
		dst.BranchedFromPreview = src.BranchedFromPreview
	}
	if src.BranchedDuringTurn {
		dst.BranchedDuringTurn = true
	}
	if src.TeamState != nil {
		dst.TeamState = src.TeamState
	}
	for _, g := range src.SessionGrants {
		if !slices.Contains(dst.SessionGrants, g) {
			dst.SessionGrants = append(dst.SessionGrants, g)
		}
	}
}

func extractTextFromParts(parts []Part) string {
	var sb strings.Builder
	for _, p := range parts {
		if p.Text != "" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// cleanMessage sanitizes a message string for single-line display.
func cleanMessage(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.Join(strings.Fields(s), " ")
}

func deduplicateLoads(loads []sessionLoad) []sessionLoad {
	seen := make(map[string]int, len(loads))
	out := loads[:0]
	for _, sl := range loads {
		id := sl.info.ID
		if idx, ok := seen[id]; ok {
			if sl.info.LastUpdated > out[idx].info.LastUpdated {
				out[idx] = sl
			}
		} else {
			seen[id] = len(out)
			out = append(out, sl)
		}
	}
	return out
}

const (
	checkpointsSubdir    = "checkpoints"
	checkpointFilePrefix = "checkpoint-"
	checkpointFileSuffix = ".jsonl"
	checkpointMetaSuffix = ".meta.json"
)

type checkpointSidecar struct {
	Model   string `json:"model"`
	SavedAt string `json:"savedAt"`
}

// ListCheckpoints returns saved /chat checkpoints in chatsDir/checkpoints,
// sorted by Tag ascending. Missing directories return nil, nil; corrupted
// checkpoint files are skipped so a bad file never breaks session/list.
func ListCheckpoints(chatsDir string) ([]CheckpointInfo, error) {
	if strings.TrimSpace(chatsDir) == "" {
		return nil, nil
	}
	dir := filepath.Join(chatsDir, checkpointsSubdir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("session: read checkpoints dir %s: %w", dir, err)
	}

	var out []CheckpointInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, checkpointFilePrefix) || !strings.HasSuffix(name, checkpointFileSuffix) {
			continue
		}
		tag := strings.TrimSuffix(strings.TrimPrefix(name, checkpointFilePrefix), checkpointFileSuffix)
		if tag == "" {
			continue
		}

		fullPath := filepath.Join(dir, name)
		fi, iErr := e.Info()
		var sl *sessionLoad
		if iErr == nil {
			sl, err = loadSessionInfoCached(fullPath, fi.ModTime().UnixNano(), fi.Size(), "")
		} else {
			sl, err = loadSessionInfo(fullPath, "")
		}
		if err != nil {
			slog.Debug("session: skipping corrupted checkpoint file", "file", name, "err", err)
			continue
		}

		var sidecar checkpointSidecar
		if rawMeta, mErr := os.ReadFile(filepath.Join(dir, checkpointFilePrefix+tag+checkpointMetaSuffix)); mErr == nil {
			_ = json.Unmarshal(rawMeta, &sidecar) // sidecar is optional metadata; malformed sidecar falls back cleanly
		}

		updatedAt := strings.TrimSpace(sidecar.SavedAt)
		if updatedAt == "" {
			updatedAt = sl.info.LastUpdated
		}
		if updatedAt == "" && iErr == nil {
			updatedAt = fi.ModTime().UTC().Format(time.RFC3339)
		}
		out = append(out, CheckpointInfo{
			Tag:          tag,
			UpdatedAt:    updatedAt,
			MessageCount: sl.info.MessageCount,
			Model:        strings.TrimSpace(sidecar.Model),
		})
	}

	slices.SortFunc(out, func(a, b CheckpointInfo) int {
		return cmp.Compare(a.Tag, b.Tag)
	})
	return out, nil
}

func coalesce(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
