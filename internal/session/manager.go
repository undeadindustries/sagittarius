package session

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

// Manager ties together a Recorder (write) and a Selector (read) for a single
// interactive or headless session.
type Manager struct {
	chatsDir  string
	recorder  *Recorder
	selector  *Selector
	sessionID string
}

// NewManager resolves the chats directory from projectRoot and starts recording.
// projectRoot must be an absolute path. Pass a pre-generated sessionID so the
// context manager and session manager share the same ID.
func NewManager(projectRoot, sessionID string) (*Manager, error) {
	chatsDir, err := ChatsDir(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("session: resolve chats dir: %w", err)
	}

	hash := ProjectHash(projectRoot)
	rec := NewRecorder(chatsDir, sessionID, hash, "main")

	return &Manager{
		chatsDir:  chatsDir,
		recorder:  rec,
		selector:  NewSelector(chatsDir, sessionID),
		sessionID: sessionID,
	}, nil
}

// NewManagerForResume creates a Manager that resumes an existing session.
// It creates a new Recorder pointing at the existing file, not a brand-new one.
func NewManagerForResume(projectRoot, sessionID string, result *SelectionResult) (*Manager, error) {
	return NewManagerForResumeWithConfig(projectRoot, sessionID, result, RecorderConfig{})
}

// NewManagerForResumeWithConfig creates a Manager that resumes an existing
// session, seeding the recorder's kind, agent version, and persona preset from
// the resumed record (falling back to cfg / "main" when omitted in older
// session files) so child subagents inherit accurate metadata.
func NewManagerForResumeWithConfig(projectRoot, sessionID string, result *SelectionResult, cfg RecorderConfig) (*Manager, error) {
	chatsDir, err := ChatsDir(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("session: resolve chats dir: %w", err)
	}

	kind := "main"
	agentVersion := cfg.AgentVersion
	personaPreset := cfg.PersonaPreset
	if result != nil && result.Record != nil {
		if k := strings.TrimSpace(result.Record.Kind); k != "" {
			kind = k
		}
		if v := strings.TrimSpace(result.Record.AgentVersion); v != "" {
			agentVersion = v
		}
		if p := strings.TrimSpace(result.Record.PersonaPreset); p != "" {
			personaPreset = p
		}
	}

	// For resumed sessions we create an attached recorder (the file is loaded
	// from disk; we don't want to re-append the initial metadata line).
	rec := &Recorder{
		chatsDir:      chatsDir,
		filePath:      result.SessionPath,
		sessionID:     result.Record.SessionID,
		projectHash:   result.Record.ProjectHash,
		kind:          kind,
		agentVersion:  agentVersion,
		personaPreset: personaPreset,
		sideQuestion:  result.Record.SideQuestion,
		isolated:      result.Record.Isolated || cfg.Isolated,
	}
	// Seed the in-memory title so auto-titling does not overwrite a title that
	// already exists on disk.
	if result.Record != nil && result.Record.Summary != "" {
		rec.SeedSummary(result.Record.Summary)
	}

	return &Manager{
		chatsDir:  chatsDir,
		recorder:  rec,
		selector:  NewSelector(chatsDir, sessionID),
		sessionID: sessionID,
	}, nil
}

// Recorder returns the active write recorder.
func (m *Manager) Recorder() *Recorder {
	return m.recorder
}

// Selector returns the session selector (read side).
func (m *Manager) Selector() *Selector {
	return m.selector
}

// ChatsDir returns the resolved chats directory path.
func (m *Manager) ChatsDir() string {
	return m.chatsDir
}

// SessionID returns the active session ID.
func (m *Manager) SessionID() string {
	return m.sessionID
}

// ConvertToProviderHistory converts a loaded ConversationRecord to provider.Messages
// suitable for injection into an agent Runner's history.
//
// Rules (matching fork convertSessionToClientHistory):
//   - info / error / warning messages are skipped
//   - user messages that start with "/" or "?" are skipped
//   - model messages become provider.RoleModel; their function calls are inlined
//   - function responses are emitted as a following provider.RoleUser message
//
// When record.LastCompaction is present, records prior to the marker are
// compacted to the last Keep raw provider messages (snapped forward to a safe
// turn-opening user boundary so a tool call is never separated from its
// response) prefixed by [summary, ack] when Summary is non-empty, followed by
// every record recorded after the marker. The seam between the kept tail and
// the post-marker records must keep tool calls paired with their responses;
// with no kept tail the post-marker records snap forward to the next
// turn-opening user message. If the marker cannot be satisfied,
// ConvertToProviderHistory logs a warning and falls back to full replay.
func ConvertToProviderHistory(record *ConversationRecord) []provider.Message {
	if record == nil {
		return nil
	}
	if cmp := record.LastCompaction; cmp != nil {
		if compacted, ok := convertCompactedHistory(record.Messages, cmp); ok {
			return compacted
		}
		slog.Warn("session: falling back to full history replay; $compact marker out of range",
			"sessionId", record.SessionID, "keep", cmp.Keep, "markerIndex", cmp.MessageIndex, "messages", len(record.Messages))
	}
	return convertMessagesToProviderHistory(record.Messages)
}

func convertCompactedHistory(messages []MessageRecord, cmp *CompactionMarker) ([]provider.Message, bool) {
	if cmp.Keep < 0 || cmp.MessageIndex < 0 || cmp.MessageIndex > len(messages) {
		return nil, false
	}
	if cmp.Summary == "" && cmp.Keep == 0 {
		return nil, false
	}

	pre := convertMessagesToProviderHistory(messages[:cmp.MessageIndex])
	post := convertMessagesToProviderHistory(messages[cmp.MessageIndex:])

	if cmp.Keep > len(pre) {
		return nil, false
	}

	var tail []provider.Message
	if cmp.Keep > 0 {
		start := len(pre) - cmp.Keep
		// Snap forward to a safe turn-opening user message so resumed history
		// never begins on a model message or an orphaned functionResponse.
		for start < len(pre) && !isTurnOpeningUserMessage(pre[start]) {
			start++
		}
		tail = pre[start:]
	}

	// With no kept tail the post-marker records sit directly after the summary
	// ack (or open the history). Starting them on a model turn or an orphaned
	// functionResponse yields consecutive model turns or an unpaired tool
	// result that providers reject, so snap to the next turn-opening user
	// message; with none left the marker is unusable and full replay wins.
	if len(tail) == 0 && len(post) > 0 && !isTurnOpeningUserMessage(post[0]) {
		idx := slices.IndexFunc(post, isTurnOpeningUserMessage)
		if idx < 0 {
			return nil, false
		}
		post = post[idx:]
	}
	if !compactionSeamPaired(tail, post) {
		return nil, false
	}

	var out []provider.Message
	if cmp.Summary != "" {
		out = contextmgmt.BuildCompactedHistory(cmp.Summary, tail)
	} else {
		if len(tail) == 0 && len(post) == 0 {
			return nil, false
		}
		out = append(out, tail...)
	}
	out = append(out, post...)
	return out, true
}

func isTurnOpeningUserMessage(m provider.Message) bool {
	if m.Role != provider.RoleUser {
		return false
	}
	for i := range m.Parts {
		if m.Parts[i].FunctionResponse != nil {
			return false
		}
	}
	return true
}

// compactionSeamPaired reports whether joining tail and post keeps tool calls
// paired with their responses. A tail ending in a model functionCall must be
// followed by a user message answering every call, and post must not open on
// a functionResponse that the tail did not ask for. Either violation would
// replay an unpaired tool call or result, which providers reject with a 400
// on the first resumed turn.
func compactionSeamPaired(tail, post []provider.Message) bool {
	if len(tail) == 0 {
		return true
	}
	last := tail[len(tail)-1]
	var calls []*provider.ToolCall
	if last.Role == provider.RoleModel {
		for i := range last.Parts {
			if fc := last.Parts[i].FunctionCall; fc != nil {
				calls = append(calls, fc)
			}
		}
	}
	if len(calls) == 0 {
		return len(post) == 0 || !hasFunctionResponse(post[0])
	}
	if len(post) == 0 || post[0].Role != provider.RoleUser {
		return false
	}
	for _, call := range calls {
		if !answersCall(post[0], call) {
			return false
		}
	}
	return true
}

// hasFunctionResponse reports whether m carries any tool result part.
func hasFunctionResponse(m provider.Message) bool {
	return slices.ContainsFunc(m.Parts, func(p provider.Part) bool { return p.FunctionResponse != nil })
}

// answersCall reports whether m holds a functionResponse for call, matching
// by call ID when both sides carry one and by tool name otherwise (Gemini
// history may omit IDs).
func answersCall(m provider.Message, call *provider.ToolCall) bool {
	return slices.ContainsFunc(m.Parts, func(p provider.Part) bool {
		fr := p.FunctionResponse
		if fr == nil {
			return false
		}
		if call.ID != "" && fr.CallID != "" {
			return fr.CallID == call.ID
		}
		return fr.Name == call.Name
	})
}

func convertMessagesToProviderHistory(messages []MessageRecord) []provider.Message {
	var history []provider.Message

	for _, msg := range messages {
		switch msg.Type {
		case MessageTypeInfo, MessageTypeError, MessageTypeWarning:
			continue

		case MessageTypeUser:
			text := extractTextFromParts(msg.Content)
			trimmed := strings.TrimSpace(text)
			if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "?") {
				continue
			}
			// Rebuild parts from function responses if present.
			parts := buildProviderParts(msg.Content)
			if len(parts) == 0 {
				continue
			}
			history = append(history, provider.Message{
				Role:   provider.RoleUser,
				Origin: msg.Origin,
				Parts:  parts,
			})

		case MessageTypeModel:
			parts := buildProviderParts(msg.Content)
			if msg.Round != nil && msg.Round.Reasoning != "" {
				if len(parts) > 0 && parts[0].FunctionCall == nil && parts[0].FunctionResponse == nil {
					parts[0].Reasoning = msg.Round.Reasoning
				} else {
					parts = append([]provider.Part{{Reasoning: msg.Round.Reasoning}}, parts...)
				}
			}
			if len(parts) == 0 {
				continue
			}
			var prov, model string
			if msg.Round != nil {
				prov = config.NormalizeProviderID(msg.Round.Provider)
				model = msg.Round.Model
			}
			history = append(history, provider.Message{
				Role:     provider.RoleModel,
				Parts:    parts,
				Provider: prov,
				Model:    model,
			})
		}
	}

	return history
}

func buildProviderParts(parts []Part) []provider.Part {
	out := make([]provider.Part, 0, len(parts))
	for _, p := range parts {
		switch {
		case p.Text != "":
			out = append(out, provider.Part{Text: p.Text})
		case p.FunctionCall != nil:
			tc := provider.ToolCall{
				ID:   p.FunctionCall.ID,
				Name: p.FunctionCall.Name,
				Args: p.FunctionCall.Args,
			}
			out = append(out, provider.Part{FunctionCall: &tc})
		case p.FunctionResponse != nil:
			respMap := coerceResponseMap(p.FunctionResponse.Response)
			if len(p.FunctionResponse.Images) > 0 {
				respMap = withOmittedToolImagesNote(respMap, p.FunctionResponse.Images)
			}
			resp := provider.FunctionResponse{
				CallID:   p.FunctionResponse.ID,
				Name:     p.FunctionResponse.Name,
				Response: respMap,
			}
			out = append(out, provider.Part{FunctionResponse: &resp})
		case p.InlineData != nil && p.InlineData.Data != "":
			raw, err := base64.StdEncoding.DecodeString(p.InlineData.Data)
			if err != nil {
				continue
			}
			out = append(out, provider.Part{InlineData: &provider.InlineData{
				MIMEType: p.InlineData.MIMEType,
				Data:     raw,
			}})
		}
	}
	return out
}

// coerceResponseMap maps a recorded tool response back to the provider's
// map[string]any shape. The recorder stores the runner's original response map
// verbatim, so a decoded JSON object passes through unchanged; non-object values
// (or a nil response) are wrapped under an "output" key so the provider always
// receives a well-formed response map.
func coerceResponseMap(raw any) map[string]any {
	if raw == nil {
		return map[string]any{}
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	return map[string]any{"output": raw}
}

// WriteHistory writes history to path as a session JSONL file: a metadata line
// followed by one record per message, in the exact format LoadSession reads
// back. It backs /chat checkpoints, persisting the live in-memory conversation
// rather than copying the on-disk session file (which can diverge after a
// rotation or context compression). The file is created or truncated with 0o600
// permissions. A blank sessionID is replaced with a fresh id so LoadSession,
// which requires non-empty metadata, always succeeds.
func WriteHistory(path, sessionID, projectHash, summary string, history []provider.Message, grants []string) error {
	if strings.TrimSpace(sessionID) == "" {
		sessionID = newID()
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	meta := MetadataRecord{
		SessionID:     sessionID,
		ProjectHash:   projectHash,
		StartTime:     ts,
		LastUpdated:   ts,
		Summary:       summary,
		Kind:          "main",
		SessionGrants: grants,
	}
	return writeHistoryFile(path, meta, history)
}

// WriteHistoryWithMeta creates a session JSONL file inside chatsDir using the
// caller-supplied MetadataRecord (filling in defaults for blank SessionID,
// StartTime, LastUpdated, and Kind) followed by msgs, and returns the written
// file path. Used by session/fork to pre-write a forked Side Question file with
// ParentSessionID, SideQuestion, BranchedFromPreview, BranchedDuringTurn,
// Summary, and Temporary preserved in the initial metadata header.
func WriteHistoryWithMeta(chatsDir string, meta MetadataRecord, msgs []provider.Message) (string, error) {
	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		return "", fmt.Errorf("session: create chats dir %s: %w", chatsDir, err)
	}
	if strings.TrimSpace(meta.SessionID) == "" {
		meta.SessionID = newID()
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	if meta.StartTime == "" {
		meta.StartTime = ts
	}
	if meta.LastUpdated == "" {
		meta.LastUpdated = meta.StartTime
	}
	if meta.Kind == "" {
		meta.Kind = "main"
	}
	path := filepath.Join(chatsDir, FilenameForSessionID(meta.SessionID))
	if err := writeHistoryFile(path, meta, msgs); err != nil {
		return "", err
	}
	return path, nil
}

func writeHistoryFile(path string, meta MetadataRecord, history []provider.Message) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("session: create %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	w := bufio.NewWriter(f)
	if err := writeJSONLine(w, meta); err != nil {
		return err
	}
	for _, msg := range history {
		if err := writeJSONLine(w, messageToRecord(msg)); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("session: write %s: %w", path, err)
	}
	return nil
}

// writeJSONLine marshals v and writes it as a single newline-terminated line.
func writeJSONLine(w *bufio.Writer, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("session: marshal record: %w", err)
	}
	if _, err := w.Write(line); err != nil {
		return fmt.Errorf("session: write record: %w", err)
	}
	if err := w.WriteByte('\n'); err != nil {
		return fmt.Errorf("session: write newline: %w", err)
	}
	return nil
}

// messageToRecord converts a provider.Message into the JSONL MessageRecord shape
// (the inverse of buildProviderParts), preserving text, tool calls, and tool
// responses so a checkpoint round-trips through LoadSession + ConvertToProviderHistory.
func messageToRecord(msg provider.Message) MessageRecord {
	rec := MessageRecord{
		ID:        newID(),
		Timestamp: now(),
		Origin:    msg.Origin,
		Content:   providerPartsToParts(msg.Parts),
	}
	if msg.Role == provider.RoleModel {
		rec.Type = MessageTypeModel
		for _, p := range msg.Parts {
			if p.FunctionCall != nil {
				rec.ToolCalls = append(rec.ToolCalls, ToolCallRecord{
					ID:     p.FunctionCall.ID,
					Name:   p.FunctionCall.Name,
					Status: "success",
				})
			}
		}
	} else {
		rec.Type = MessageTypeUser
	}
	return rec
}

// providerPartsToParts maps provider parts onto the serialisable session Part
// shape, keeping only text, function calls, and function responses.
func providerPartsToParts(parts []provider.Part) []Part {
	out := make([]Part, 0, len(parts))
	for _, p := range parts {
		switch {
		case p.Text != "":
			out = append(out, Part{Text: p.Text})
		case p.FunctionCall != nil:
			out = append(out, Part{FunctionCall: &FunctionCallPart{
				ID:   p.FunctionCall.ID,
				Name: p.FunctionCall.Name,
				Args: p.FunctionCall.Args,
			}})
		case p.FunctionResponse != nil:
			out = append(out, Part{FunctionResponse: &FuncResponsePart{
				ID:       p.FunctionResponse.CallID,
				Name:     p.FunctionResponse.Name,
				Response: p.FunctionResponse.Response,
				Images:   toolImageMetaFromInline(p.FunctionResponse.Images),
			}})
		case p.InlineData != nil && len(p.InlineData.Data) > 0:
			out = append(out, Part{InlineData: &InlineDataPart{
				MIMEType: p.InlineData.MIMEType,
				Data:     base64.StdEncoding.EncodeToString(p.InlineData.Data),
			}})
		}
	}
	return out
}

// FormatSessionList renders a human-readable session list (used by --list-sessions).
func FormatSessionList(infos []SessionInfo) string {
	if len(infos) == 0 {
		return "No previous sessions found for this project."
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "\nAvailable sessions for this project (%d):\n\n", len(infos))
	for _, s := range infos {
		current := ""
		if s.IsCurrentSession {
			current = ", current"
		}
		title := s.DisplayName
		if len(title) > 100 {
			title = title[:97] + "..."
		}
		shortID := s.ID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		fmt.Fprintf(&sb, "  %d. %s (%s%s) [%s]\n",
			s.Index,
			title,
			FormatRelativeTime(s.LastUpdated),
			current,
			shortID,
		)
	}
	return sb.String()
}

// SessionFilePath returns the full path to a session file given its filename.
func SessionFilePath(chatsDir, fileName string) string {
	return filepath.Join(chatsDir, fileName)
}
