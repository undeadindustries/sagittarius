package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// LoadSession reads a single session JSONL file and returns a ConversationRecord.
// Returns an error if the file cannot be read or contains no valid metadata.
func LoadSession(filePath string) (*ConversationRecord, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("session: open %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	var meta MetadataRecord
	var messages []MessageRecord
	var events []EventRecord

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024) // 1 MB line buffer
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parseLineWithEvents(line, &meta, &messages, &events)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("session: scan %s: %w", filePath, err)
	}

	if meta.SessionID == "" {
		return nil, fmt.Errorf("session: file %s has no valid metadata", filePath)
	}

	return &ConversationRecord{
		SessionID:       meta.SessionID,
		ProjectHash:     meta.ProjectHash,
		StartTime:       coalesce(meta.StartTime, time.Now().UTC().Format(time.RFC3339)),
		LastUpdated:     coalesce(meta.LastUpdated, time.Now().UTC().Format(time.RFC3339)),
		Summary:         meta.Summary,
		Branch:          meta.Branch,
		Kind:            meta.Kind,
		ParentSessionID: meta.ParentSessionID,
		ParentCallID:    meta.ParentCallID,
		SubagentClass:   meta.SubagentClass,
		AgentVersion:    meta.AgentVersion,
		PersonaPreset:   meta.PersonaPreset,
		Outcome:         meta.Outcome,
		CleanExit:       meta.CleanExit,
		SessionGrants:   meta.SessionGrants,
		Goal:            meta.Goal,
		Grill:           meta.Grill,
		Constraints:     derefConstraints(meta.Constraints),
		ReadOnly:        meta.ReadOnly,
		Scratchpad:      derefString(meta.Scratchpad),
		Events:          events,
		Messages:        messages,
	}, nil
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

// parseLineWithEvents interprets one JSONL line, updating meta, messages, and events.
func parseLineWithEvents(line string, meta *MetadataRecord, messages *[]MessageRecord, events *[]EventRecord) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return // skip unparseable lines
	}

	// $event: lifecycle event.
	if evRaw, ok := raw["$event"]; ok {
		if events != nil {
			var ev EventRecord
			if err := json.Unmarshal(evRaw, &ev); err == nil && ev.Type != "" {
				*events = append(*events, ev)
			}
		}
		return
	}

	// $rewindTo: remove messages from rewind point onwards.
	if rwRaw, ok := raw["$rewindTo"]; ok {
		var id string
		if err := json.Unmarshal(rwRaw, &id); err == nil && id != "" {
			applyRewind(messages, id)
		}
		return
	}

	// $set: partial metadata update.
	if setRaw, ok := raw["$set"]; ok {
		var setMeta MetadataRecord
		if err := json.Unmarshal(setRaw, &setMeta); err == nil {
			applyMetaUpdate(meta, &setMeta)
		}
		return
	}

	// Metadata record (has sessionId but no id field).
	if _, hasID := raw["id"]; !hasID {
		if _, hasSID := raw["sessionId"]; hasSID {
			_ = json.Unmarshal([]byte(line), meta)
			return
		}
	}

	// Message record.
	var msg MessageRecord
	if err := json.Unmarshal([]byte(line), &msg); err == nil && msg.ID != "" {
		*messages = append(*messages, msg)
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
		fi, iErr := e.Info()
		var sl *sessionLoad
		if iErr == nil {
			sl, err = loadSessionInfoCached(fullPath, fi.ModTime().UnixNano(), fi.Size(), currentSessionID)
		} else {
			sl, err = loadSessionInfo(fullPath, currentSessionID)
		}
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
	sort.Slice(loads, func(i, j int) bool {
		return loads[i].info.StartTime < loads[j].info.StartTime
	})

	infos := make([]SessionInfo, len(loads))
	for i, sl := range loads {
		sl.info.Index = i + 1
		infos[i] = sl.info
	}
	return infos, nil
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

// loadSessionInfo performs a fast metadata-only scan of a JSONL file.
func loadSessionInfo(filePath, currentSessionID string) (*sessionLoad, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var meta MetadataRecord
	var entries []metaEntry

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			continue
		}

		if rwRaw, ok := raw["$rewindTo"]; ok {
			var id string
			if err := json.Unmarshal(rwRaw, &id); err == nil && id != "" {
				entries = trimEntriesAt(entries, id)
			}
			continue
		}
		if setRaw, ok := raw["$set"]; ok {
			var setMeta MetadataRecord
			if err := json.Unmarshal(setRaw, &setMeta); err == nil {
				applyMetaUpdate(&meta, &setMeta)
			}
			continue
		}
		if _, hasID := raw["id"]; !hasID {
			if _, hasSID := raw["sessionId"]; hasSID {
				_ = json.Unmarshal([]byte(line), &meta)
				continue
			}
		}

		var msg MessageRecord
		if err := json.Unmarshal([]byte(line), &msg); err == nil && msg.ID != "" {
			e := metaEntry{
				id:     msg.ID,
				isUser: msg.Type == MessageTypeUser,
				isUOrA: msg.Type == MessageTypeUser || msg.Type == MessageTypeModel,
			}
			if e.isUser {
				e.firstText = extractTextFromParts(msg.Content)
			}
			entries = append(entries, e)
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

	return &sessionLoad{
		info: SessionInfo{
			ID:               meta.SessionID,
			File:             baseName,
			FileName:         fileName,
			StartTime:        startTime,
			LastUpdated:      lastUpdated,
			MessageCount:     msgCount,
			DisplayName:      displayName,
			Branch:           meta.Branch,
			CleanExit:        meta.CleanExit,
			FirstUserMessage: cleanMessage(firstUserMsg),
			IsCurrentSession: isCurrentSession,
		},
		hasUOrA: hasUOrA,
	}, nil
}

// DeleteSession removes the session file from chatsDir.
func DeleteSession(chatsDir, fileName string) error {
	target := filepath.Join(chatsDir, fileName)
	sessionInfoCacheMu.Lock()
	delete(sessionInfoCache, target)
	sessionInfoCacheMu.Unlock()
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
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
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, SessionFilePrefix) {
			continue
		}
		if !strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".json") {
			continue
		}
		sl, lErr := loadSessionInfo(filepath.Join(chatsDir, name), "")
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
	if src.Scratchpad != nil {
		dst.Scratchpad = src.Scratchpad
	}
	if len(src.SessionGrants) > 0 {
		for _, g := range src.SessionGrants {
			found := false
			for _, existing := range dst.SessionGrants {
				if existing == g {
					found = true
					break
				}
			}
			if !found {
				dst.SessionGrants = append(dst.SessionGrants, g)
			}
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

func coalesce(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
