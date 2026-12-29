package session

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

// ErrRecordingDisabled reports that the session recorder can no longer persist
// to disk (for example after ENOSPC or an initialization failure), so a
// user-requested metadata update such as /chat keep, archive, or rename was not
// saved.
var ErrRecordingDisabled = errors.New("session recording is disabled; change not saved")

// Recorder streams conversation turns to a JSONL session file.
// It is safe for concurrent access from the agent loop and slash command handlers.
type Recorder struct {
	mu          sync.Mutex
	chatsDir    string
	filePath    string
	sessionID   string
	projectHash string
	kind        string
	// summary is the in-memory view of the session title, kept so auto-titling
	// can avoid overwriting a title that is already set (manual rename, fork, or
	// resume). It is updated by SetSummary and cleared by Rotate.
	summary       string
	agentVersion  string
	personaPreset string
	temporary     bool
	sideQuestion  bool
	isolated      bool
	writtenIDs    []string // record IDs created or marked temporary by this recorder
	tempIDs       []string // subset of writtenIDs still expected to be temporary on close
	disabled      bool     // set on ENOSPC or init failure
}

// RecorderConfig carries optional metadata for initial recorder construction.
type RecorderConfig struct {
	ParentSessionID     string
	ParentCallID        string
	SubagentClass       string
	AgentVersion        string
	PersonaPreset       string
	Temporary           bool
	SideQuestion        bool
	Isolated            bool
	BranchedFromPreview string
	BranchedDuringTurn  bool
	InitialChatSettings *config.Settings
}

// NewRecorderWithConfig creates a new session file under chatsDir and writes the initial
// metadata line including hierarchy and persona configuration.
func NewRecorderWithConfig(chatsDir, sessionID, projectHash, kind string, cfg RecorderConfig) *Recorder {
	r := &Recorder{
		chatsDir:      chatsDir,
		sessionID:     sessionID,
		projectHash:   projectHash,
		kind:          kind,
		agentVersion:  cfg.AgentVersion,
		personaPreset: cfg.PersonaPreset,
		temporary:     cfg.Temporary,
		sideQuestion:  cfg.SideQuestion,
		isolated:      cfg.Isolated,
	}
	if sessionID != "" {
		r.writtenIDs = []string{sessionID}
		if cfg.Temporary {
			r.tempIDs = []string{sessionID}
		}
	}

	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		slog.Warn("session: cannot create chats dir, recording disabled", "err", err)
		r.disabled = true
		return r
	}

	ts := time.Now().UTC().Format("2006-01-02T15-04")
	fileKey := deriveFileKey(sessionID)
	filename := fmt.Sprintf("%s%s-%s.jsonl", SessionFilePrefix, ts, fileKey)
	r.filePath = filepath.Join(chatsDir, filename)

	if kind == "" {
		kind = "main"
	}
	var tempPtr *bool
	if cfg.Temporary {
		t := true
		tempPtr = &t
	}
	var sideQuestionPtr *bool
	if cfg.SideQuestion {
		sq := true
		sideQuestionPtr = &sq
	}
	meta := MetadataRecord{
		SessionID:           sessionID,
		ProjectHash:         projectHash,
		StartTime:           time.Now().UTC().Format(time.RFC3339Nano),
		LastUpdated:         time.Now().UTC().Format(time.RFC3339Nano),
		Kind:                kind,
		ParentSessionID:     cfg.ParentSessionID,
		ParentCallID:        cfg.ParentCallID,
		SubagentClass:       cfg.SubagentClass,
		AgentVersion:        cfg.AgentVersion,
		PersonaPreset:       cfg.PersonaPreset,
		Temporary:           tempPtr,
		SideQuestion:        sideQuestionPtr,
		Isolated:            cfg.Isolated,
		BranchedFromPreview: cfg.BranchedFromPreview,
		BranchedDuringTurn:  cfg.BranchedDuringTurn,
		ChatSettings:        config.SanitizeChatSettings(cfg.InitialChatSettings),
	}
	if err := r.appendLine(meta); err != nil {
		slog.Warn("session: cannot write initial metadata, recording disabled", "err", err)
		r.disabled = true
	}
	return r
}

// NewRecorder creates a new session file under chatsDir and writes the initial
// metadata line. Returns a disabled (no-op) recorder on error so the caller
// can always call Record* methods without nil checks.
func NewRecorder(chatsDir, sessionID, projectHash, kind string) *Recorder {
	return NewRecorderWithConfig(chatsDir, sessionID, projectHash, kind, RecorderConfig{})
}

// SessionID returns the session identifier being recorded. Guarded by r.mu
// because Rotate() writes r.sessionID concurrently (e.g. /clear or /chat resume
// rotating the recorder while the agent loop reads the id).
func (r *Recorder) SessionID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionID
}

// AgentVersion returns the agent version configured on the recorder. Guarded by r.mu.
func (r *Recorder) AgentVersion() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.agentVersion
}

// PersonaPreset returns the persona preset configured on the recorder. Guarded by r.mu.
func (r *Recorder) PersonaPreset() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.personaPreset
}

// SetPersonaPreset updates the in-memory persona preset metadata (e.g. after
// switching sessions so spawned subagents inherit the target session's preset).
func (r *Recorder) SetPersonaPreset(preset string) {
	r.mu.Lock()
	r.personaPreset = strings.TrimSpace(preset)
	r.mu.Unlock()
}

// Kind returns the session kind ("main", "subagent", or "evaluator"). Guarded by r.mu.
func (r *Recorder) Kind() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.kind
}

// FilePath returns the JSONL file path, or "" if recording is disabled.
func (r *Recorder) FilePath() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.filePath
}

// LiveFilePath returns the session file only while recording is healthy. A
// recorder disabled by a write error stops appending, so readers that rebuild
// the transcript from disk must fall back to in-memory history instead of
// showing a stale file. Nil-safe.
func (r *Recorder) LiveFilePath() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return ""
	}
	return r.filePath
}

// ChatsDir returns the directory containing this recorder's session files.
func (r *Recorder) ChatsDir() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chatsDir
}

// Temporary reports whether the currently recorded session is temporary.
func (r *Recorder) Temporary() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.temporary
}

// SideQuestion reports whether the currently recorded session is a /btw side
// question fork.
func (r *Recorder) SideQuestion() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sideQuestion
}

// WrittenIDs returns a snapshot of the session record IDs created or marked
// temporary by this recorder (for cleaning up rotated/abandoned temp records on
// session close).
func (r *Recorder) WrittenIDs() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.writtenIDs))
	copy(out, r.writtenIDs)
	return out
}

// TempIDs returns the session record IDs created while temporary or explicitly
// marked temporary (and not subsequently promoted via SetTemporary(false)).
// Empty for ordinary permanent sessions so Close does no cleanup scan.
func (r *Recorder) TempIDs() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.tempIDs) == 0 {
		return nil
	}
	out := make([]string, len(r.tempIDs))
	copy(out, r.tempIDs)
	return out
}

func (r *Recorder) trackWrittenIDLocked(id string) {
	if id == "" {
		return
	}
	for _, existing := range r.writtenIDs {
		if existing == id {
			return
		}
	}
	r.writtenIDs = append(r.writtenIDs, id)
}

func (r *Recorder) trackTempIDLocked(id string) {
	if id == "" {
		return
	}
	for _, existing := range r.tempIDs {
		if existing == id {
			return
		}
	}
	r.tempIDs = append(r.tempIDs, id)
}

func (r *Recorder) untrackTempIDLocked(id string) {
	if id == "" || len(r.tempIDs) == 0 {
		return
	}
	out := r.tempIDs[:0]
	for _, existing := range r.tempIDs {
		if existing != id {
			out = append(out, existing)
		}
	}
	r.tempIDs = out
}

// Summary returns the in-memory session title ("" if untitled). Seeded on
// resume via SeedSummary and updated by SetSummary.
func (r *Recorder) Summary() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.summary
}

// SeedSummary sets the in-memory title without writing to the file. It is used
// when resuming an existing session so auto-titling does not overwrite a title
// that already exists on disk.
func (r *Recorder) SeedSummary(title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.summary = title
}

// Rotate abandons the current session file and begins a new one with a fresh
// session id in the same chats directory, writing a new metadata line. It backs
// the /clear command so subsequent turns are recorded to a new session rather
// than appended to the cleared conversation. On any filesystem error the
// recorder becomes disabled (a no-op) instead of writing to the old file.
func (r *Recorder) Rotate() {
	id := newID()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rotateLocked(id, FilenameForSessionID(id))
}

// RotateToFile abandons the current session file and begins a new one with the
// given session id and filename, writing a new metadata line. It backs /chat fork, where
// WriteHistory has already created the new file with the same id so the
// recorder and the forked history land in the same session. On any filesystem
// error the recorder becomes disabled (a no-op) instead of writing to the old
// file.
func (r *Recorder) RotateToFile(sessionID, filename string) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(filename) == "" {
		r.Rotate()
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rotateLocked(sessionID, filename)
}

// AttachToFile points the recorder at an existing session file so subsequent
// turns append to it. It is the in-process counterpart of resuming on launch
// (NewManagerForResume), and unlike rotateLocked it writes no metadata header:
// the file already has one, and a second header would make the loader report
// the switch time as the session's start. The title is seeded in memory only so
// auto-titling never overwrites a title already on disk.
func (r *Recorder) AttachToFile(path, sessionID, summary string) error {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("session: attach requires a file path and session id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.filePath = path
	r.sessionID = sessionID
	r.summary = summary
	r.temporary = false
	r.sideQuestion = false
	r.isolated = false
	r.disabled = false
	return nil
}

// rotateLocked performs the retarget shared by Rotate and RotateToFile; caller must
// hold r.mu.
func (r *Recorder) rotateLocked(newSessionID, filename string) {
	if r.chatsDir == "" {
		r.disabled = true
		return
	}

	r.filePath = filepath.Join(r.chatsDir, filename)
	r.sessionID = newSessionID
	r.summary = ""
	r.sideQuestion = false
	r.disabled = false
	r.trackWrittenIDLocked(newSessionID)
	if r.temporary {
		r.trackTempIDLocked(newSessionID)
	}

	var tempPtr *bool
	if r.temporary {
		t := true
		tempPtr = &t
	}
	meta := MetadataRecord{
		SessionID:     newSessionID,
		ProjectHash:   r.projectHash,
		StartTime:     time.Now().UTC().Format(time.RFC3339Nano),
		LastUpdated:   time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          r.kind,
		AgentVersion:  r.agentVersion,
		PersonaPreset: r.personaPreset,
		Temporary:     tempPtr,
		Isolated:      r.isolated,
	}
	if err := r.appendLineLocked(meta); err != nil {
		slog.Warn("session: cannot write metadata after rotate, recording disabled", "err", err)
		r.disabled = true
	}
}

// RecordUserMessage appends a user message to the session file.
func (r *Recorder) RecordUserMessage(text string) {
	r.RecordUserPartsWithOrigin([]provider.Part{{Text: text}}, OriginUser)
}

// RecordUserMessageWithOrigin appends a user message tagged with origin
// ("user" when empty, or "team_lead").
func (r *Recorder) RecordUserMessageWithOrigin(text, origin string) {
	r.RecordUserPartsWithOrigin([]provider.Part{{Text: text}}, origin)
}

// RecordUserParts appends a user turn containing text and/or inline images.
func (r *Recorder) RecordUserParts(parts []provider.Part) {
	r.RecordUserPartsWithOrigin(parts, OriginUser)
}

// RecordUserPartsWithOrigin appends a user turn containing text and/or inline
// images with an explicit origin ("user" when blank, or "team_lead").
func (r *Recorder) RecordUserPartsWithOrigin(parts []provider.Part, origin string) {
	if r == nil {
		return
	}
	orig := strings.TrimSpace(origin)
	if orig == "" {
		orig = OriginUser
	}
	r.record(MessageRecord{
		ID:        newID(),
		Timestamp: now(),
		Type:      MessageTypeUser,
		Origin:    orig,
		Content:   providerPartsToParts(parts),
	})
}

// RecordHarnessMessage appends a synthetic harness message (e.g. post-write check feedback,
// turn-guard reminder, sidebar resume) to the session file.
func (r *Recorder) RecordHarnessMessage(text string) {
	r.record(MessageRecord{
		ID:        newID(),
		Timestamp: now(),
		Type:      MessageTypeUser,
		Origin:    "harness",
		Content:   textParts(text),
	})
}

// RecordModelMessage appends a model (assistant) message with optional round telemetry.
func (r *Recorder) RecordModelMessage(text string, calls []provider.ToolCall, telemetry ...*RoundTelemetry) {
	parts := textParts(text)
	toolRecords := make([]ToolCallRecord, 0, len(calls))
	for _, c := range calls {
		parts = append(parts, Part{FunctionCall: &FunctionCallPart{
			ID:   c.ID,
			Name: c.Name,
			Args: c.Args,
		}})
		toolRecords = append(toolRecords, ToolCallRecord{
			ID:     c.ID,
			Name:   c.Name,
			Status: "success",
		})
	}
	var round *RoundTelemetry
	if len(telemetry) > 0 && telemetry[0] != nil {
		round = telemetry[0]
	}
	ts := now()
	msg := MessageRecord{
		ID:        newID(),
		Timestamp: ts,
		Type:      MessageTypeModel,
		Round:     round,
		Content:   parts,
		ToolCalls: toolRecords,
	}
	var update lastUpdatedSet
	update.Set.LastUpdated = ts

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return
	}
	if err := r.appendLinesLocked(msg, update); err != nil {
		r.handleWriteError(err)
	}
}

// RecordFunctionResponses appends tool responses as a user turn with optional tool result telemetry.
func (r *Recorder) RecordFunctionResponses(responses []provider.FunctionResponse, toolResults ...[]ToolResultTelemetry) {
	if len(responses) == 0 {
		return
	}
	parts := make([]Part, 0, len(responses))
	for _, resp := range responses {
		parts = append(parts, Part{FunctionResponse: &FuncResponsePart{
			ID:       resp.CallID,
			Name:     resp.Name,
			Response: resp.Response,
			Images:   toolImageMetaFromInline(resp.Images),
		}})
	}
	var results []ToolResultTelemetry
	if len(toolResults) > 0 && len(toolResults[0]) > 0 {
		results = toolResults[0]
	}
	r.record(MessageRecord{
		ID:          newID(),
		Timestamp:   now(),
		Type:        MessageTypeUser,
		ToolResults: results,
		Content:     parts,
	})
}

// RecordEvent appends an asynchronous lifecycle event record to the session file.
func (r *Recorder) RecordEvent(eventType string, data map[string]interface{}) {
	ev := map[string]interface{}{
		"$event": EventRecord{
			Type:      eventType,
			Timestamp: now(),
			Data:      data,
		},
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return
	}
	if err := r.appendLineLocked(ev); err != nil {
		r.handleWriteError(err)
	}
}

// RecordCompaction appends a $compact checkpoint marker to the session JSONL so
// resuming a compacted session rebuilds the summarized provider history instead
// of replaying every raw historical turn. summary is the raw snapshot text (or
// empty for pure truncation/overflow drops), keep is the number of raw provider
// messages retained before the marker, and reason classifies the trigger.
func (r *Recorder) RecordCompaction(summary string, keep int, reason string) {
	if r == nil || keep < 0 {
		return
	}
	rec := CompactRecord{
		Compact: CompactionMarker{
			Timestamp: now(),
			Summary:   summary,
			Keep:      keep,
			Reason:    reason,
		},
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return
	}
	if err := r.appendLineLocked(rec); err != nil {
		r.handleWriteError(err)
	}
}

// record appends a message record and updates lastUpdated in the file.
func (r *Recorder) record(msg MessageRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return
	}
	if err := r.appendLineLocked(msg); err != nil {
		r.handleWriteError(err)
	}
}

// lastUpdatedSet encodes the compact {"$set":{"lastUpdated":...}} control line
// without allocating intermediate maps.
type lastUpdatedSet struct {
	Set struct {
		LastUpdated string `json:"lastUpdated"`
	} `json:"$set"`
}

func (r *Recorder) appendLine(v interface{}) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.appendLineLocked(v)
}

func (r *Recorder) appendLineLocked(v interface{}) error {
	return r.appendLinesLocked(v)
}

// appendLinesLocked marshals one or more records as newline-delimited JSON and
// appends them in a single open/write/close cycle. Caller must hold r.mu.
func (r *Recorder) appendLinesLocked(records ...any) error {
	if len(records) == 0 {
		return nil
	}
	var payload []byte
	if len(records) == 1 {
		line, err := json.Marshal(records[0])
		if err != nil {
			return fmt.Errorf("session: marshal record: %w", err)
		}
		payload = append(line, '\n')
	} else {
		var buf bytes.Buffer
		for _, v := range records {
			line, err := json.Marshal(v)
			if err != nil {
				return fmt.Errorf("session: marshal record: %w", err)
			}
			buf.Write(line)
			buf.WriteByte('\n')
		}
		payload = buf.Bytes()
	}

	f, err := os.OpenFile(r.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("session: open file: %w", err)
	}
	_, wErr := f.Write(payload)
	cErr := f.Close()
	if wErr != nil {
		return wErr
	}
	return cErr
}

// RecordSessionGrant appends a $set record adding a tool to the session grants list.
func (r *Recorder) RecordSessionGrant(toolName string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	set := SetRecord{
		Set: &MetadataRecord{
			SessionGrants: []string{toolName},
		},
	}
	return r.appendLineLocked(set)
}

// SetGoal appends a goal metadata update to the session file. Passing nil
// writes GoalCleared=true so clearing a persisted goal survives cold reloads.
func (r *Recorder) SetGoal(g *goal.Snapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	meta := &MetadataRecord{
		Goal: g,
	}
	if g == nil {
		meta.GoalCleared = true
	}
	return r.appendLineLocked(SetRecord{Set: meta})
}

// SetGrill appends a grill-me session metadata update to the session file.
func (r *Recorder) SetGrill(g *grill.Snapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	set := SetRecord{
		Set: &MetadataRecord{
			Grill: g,
		},
	}
	return r.appendLineLocked(set)
}

// SetTeamState appends a Team Lead metadata snapshot ($set) to the session file
// so team identity, plan-gate setting, and project grants survive resumes and
// daemon restarts.
func (r *Recorder) SetTeamState(snap *TeamSnapshot) error {
	if r == nil || snap == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	cp := *snap
	if len(snap.Grants) > 0 {
		cp.Grants = make([]TeamGrantSnapshot, len(snap.Grants))
		copy(cp.Grants, snap.Grants)
	}
	if len(snap.MemberSessionIDs) > 0 {
		cp.MemberSessionIDs = make([]string, len(snap.MemberSessionIDs))
		copy(cp.MemberSessionIDs, snap.MemberSessionIDs)
	}
	if len(snap.Members) > 0 {
		cp.Members = make([]TeamMemberSnapshot, len(snap.Members))
		for i, m := range snap.Members {
			if m.PendingQuestion != nil {
				qCopy := *m.PendingQuestion
				if len(qCopy.Options) > 0 {
					qCopy.Options = append([]string(nil), qCopy.Options...)
				}
				m.PendingQuestion = &qCopy
			}
			cp.Members[i] = m
		}
	}
	if snap.Pause != nil {
		pCopy := *snap.Pause
		cp.Pause = &pCopy
	}
	if len(snap.PendingResults) > 0 {
		cp.PendingResults = make([]TeamPendingResultSnapshot, len(snap.PendingResults))
		for i, pr := range snap.PendingResults {
			if len(pr.ChangedFiles) > 0 {
				pr.ChangedFiles = append([]string(nil), pr.ChangedFiles...)
			}
			cp.PendingResults[i] = pr
		}
	}
	if snap.Active != nil {
		v := *snap.Active
		cp.Active = &v
	}
	if snap.AllowCreateMembers != nil {
		v := *snap.AllowCreateMembers
		cp.AllowCreateMembers = &v
	}
	set := SetRecord{
		Set: &MetadataRecord{
			TeamState: &cp,
		},
	}
	return r.appendLineLocked(set)
}

// SetConstraints appends a standing-constraints metadata update to the
// session file. constraints is copied into a freshly allocated, non-nil
// slice (even when empty) so an explicit clear marshals as "[]" rather than
// "null" — the loader's applyMetaUpdate treats a nil pointer as "untouched"
// and a non-nil pointer (however short) as "replace", so this is what makes
// /constraints clear actually stick across a reload.
func (r *Recorder) SetConstraints(constraints []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	snap := make([]string, len(constraints))
	copy(snap, constraints)
	set := SetRecord{
		Set: &MetadataRecord{
			Constraints: &snap,
		},
	}
	return r.appendLineLocked(set)
}

// SetScratchpad records a change to the model's working-memory note. The
// pointer is always non-nil, including for a clear, so applyMetaUpdate can tell
// "cleared" from "this line did not touch it".
func (r *Recorder) SetScratchpad(text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	set := SetRecord{
		Set: &MetadataRecord{
			Scratchpad: &text,
		},
	}
	return r.appendLineLocked(set)
}

// SetReadOnly records a change to the durable read-only posture.
func (r *Recorder) SetReadOnly(enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	set := SetRecord{
		Set: &MetadataRecord{
			ReadOnly: &enabled,
		},
	}
	return r.appendLineLocked(set)
}

// SetYolo records a change to the per-chat YOLO approval mode so it survives
// daemon restarts, disconnects, and session resumes.
func (r *Recorder) SetYolo(enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	set := SetRecord{
		Set: &MetadataRecord{
			Yolo: &enabled,
		},
	}
	return r.appendLineLocked(set)
}

// SetChatSettings persists the per-chat model and Orchestrator settings overlay
// to the session JSONL. Passing nil or an empty Settings writes an explicit
// empty object (`"chatSettings":{}`) so replay clears any earlier overrides.
func (r *Recorder) SetChatSettings(cs *config.Settings) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	sanitized := config.SanitizeChatSettings(cs)
	if sanitized == nil {
		sanitized = &config.Settings{}
	}
	set := SetRecord{
		Set: &MetadataRecord{
			ChatSettings: sanitized,
		},
	}
	return r.appendLineLocked(set)
}

// SetTemporary records whether the current session is temporary (/chat temp and
// /chat keep) and updates the in-memory flag so future rotations and child
// recorders follow it. Returns ErrRecordingDisabled if recording is disabled so
// callers never claim a temporary chat was kept when the update did not reach
// disk.
func (r *Recorder) SetTemporary(enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return ErrRecordingDisabled
	}
	set := SetRecord{
		Set: &MetadataRecord{
			Temporary: &enabled,
		},
	}
	if err := r.appendLineLocked(set); err != nil {
		return err
	}
	r.temporary = enabled
	if enabled {
		r.trackWrittenIDLocked(r.sessionID)
		r.trackTempIDLocked(r.sessionID)
	} else {
		r.untrackTempIDLocked(r.sessionID)
	}
	return nil
}

// SetArchived appends an archived metadata update to the current session file.
// Returns ErrRecordingDisabled when recording is disabled.
func (r *Recorder) SetArchived(archived bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return ErrRecordingDisabled
	}
	set := SetRecord{
		Set: &MetadataRecord{
			Archived: &archived,
		},
	}
	return r.appendLineLocked(set)
}

// SetSideQuestion appends a sideQuestion metadata update to the current session
// file and updates the in-memory flag (used when session/promote clears
// sideQuestion to promote a /btw fork into a standalone conversation). Returns
// ErrRecordingDisabled when recording is disabled.
func (r *Recorder) SetSideQuestion(sideQuestion bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return ErrRecordingDisabled
	}
	set := SetRecord{
		Set: &MetadataRecord{
			SideQuestion: &sideQuestion,
		},
	}
	if err := r.appendLineLocked(set); err != nil {
		return err
	}
	r.sideQuestion = sideQuestion
	return nil
}

// SetSummary appends a session-title metadata update to the session file. The
// loader already prefers MetadataRecord.Summary over the first user message
// when building a display name, so this is the single write path for both
// auto-titles and manual renames. Returns ErrRecordingDisabled when recording
// is disabled.
func (r *Recorder) SetSummary(title string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return ErrRecordingDisabled
	}
	set := SetRecord{
		Set: &MetadataRecord{
			Summary: title,
		},
	}
	if err := r.appendLineLocked(set); err != nil {
		return err
	}
	r.summary = title
	return nil
}

// SetBranch appends a git-branch metadata update to the session file. Callers
// should write only on change so a long session that crosses branches stays
// accurate without bloating the JSONL.
func (r *Recorder) SetBranch(branch string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	set := SetRecord{
		Set: &MetadataRecord{
			Branch: branch,
		},
	}
	return r.appendLineLocked(set)
}

// SetCleanExit appends a clean-exit metadata update to the session file. It is
// called from Runner.Close() on a normal shutdown; the absence of this marker
// is the unclean-exit signal used to offer a resume on the next launch.
func (r *Recorder) SetCleanExit() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	set := SetRecord{
		Set: &MetadataRecord{
			CleanExit: true,
		},
	}
	return r.appendLineLocked(set)
}

// RecordRewind appends a $rewindTo marker trimming targetMessageID and all
// subsequent messages on load. Returns ErrRecordingDisabled when recording is
// disabled.
func (r *Recorder) RecordRewind(targetMessageID string) error {
	targetMessageID = strings.TrimSpace(targetMessageID)
	if targetMessageID == "" {
		return fmt.Errorf("session: rewind requires a target message id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return ErrRecordingDisabled
	}
	return r.appendLineLocked(RewindRecord{RewindTo: targetMessageID})
}

func (r *Recorder) handleWriteError(err error) {
	if isENOSPC(err) {
		r.disabled = true
		slog.Warn("session recording disabled: no space left on device")
		return
	}
	slog.Error("session: write error", "err", err)
}

func isENOSPC(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no space left on device")
}

func textParts(text string) []Part {
	if text == "" {
		return []Part{}
	}
	return []Part{{Text: text}}
}

// deriveFileKey returns an 8-character string suitable for use in a session
// filename. For UUID-like session IDs (32+ hex chars, possibly with dashes)
// it returns the first 8 significant chars. Otherwise it generates 4 random
// bytes as a hex string to avoid collisions.
func deriveFileKey(sessionID string) string {
	stripped := strings.ReplaceAll(sessionID, "-", "")
	// Only use the sessionID directly if it looks like a UUID (hex chars).
	if len(stripped) >= 8 && isHexString(stripped) {
		return stripped[:8]
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}

func isHexString(s string) bool {
	for _, c := range s {
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

// NewSessionID generates a random UUID v4 session id, exported for callers
// that must mint an id before creating the recorder (e.g. /chat fork writes
// the history file first, then retargets the recorder onto that same id).
func NewSessionID() string {
	return newID()
}

// FilenameForSessionID returns the JSONL filename a recorder would use for
// sessionID right now, so a caller can pre-create the file at the exact path
// the recorder will adopt (see Runner.ForkSession).
func FilenameForSessionID(sessionID string) string {
	ts := time.Now().UTC().Format("2006-01-02T15-04")
	return fmt.Sprintf("%s%s-%s.jsonl", SessionFilePrefix, ts, deriveFileKey(sessionID))
}

// SetOutcome records the end-of-run outcome (OutcomeDone, OutcomeMaxRounds,
// "canceled", or "error"). A later call replaces the earlier value.
func (r *Recorder) SetOutcome(outcome string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled {
		return nil
	}
	update := map[string]interface{}{
		"$set": map[string]string{
			"outcome": outcome,
		},
	}
	return r.appendLineLocked(update)
}

// newID generates a random UUID v4 using the Go standard library uuid package.
func newID() string {
	return uuid.NewV4().String()
}

func now() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
