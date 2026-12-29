package session

import (
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

const (
	// SessionFilePrefix is the filename prefix for session JSONL files.
	SessionFilePrefix = "session-"

	// ResumeLatest is the sentinel value passed to --resume when no argument is given.
	ResumeLatest = "latest"
)

// MessageType classifies a message record in the JSONL file.
type MessageType string

const (
	MessageTypeUser    MessageType = "user"
	MessageTypeModel   MessageType = "gemini" // fork uses "gemini" for model messages
	MessageTypeInfo    MessageType = "info"
	MessageTypeError   MessageType = "error"
	MessageTypeWarning MessageType = "warning"
)

// Part is a single content element within a message. Maps to provider.Part for
// serialisation: only Text, FunctionCall, and FunctionResponse are written.
type Part struct {
	Text             string            `json:"text,omitempty"`
	FunctionCall     *FunctionCallPart `json:"functionCall,omitempty"`
	FunctionResponse *FuncResponsePart `json:"functionResponse,omitempty"`
	InlineData       *InlineDataPart   `json:"inlineData,omitempty"`
}

// InlineDataPart is a base64-encoded inline image persisted in session JSONL.
type InlineDataPart struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}

// FunctionCallPart carries a tool invocation.
type FunctionCallPart struct {
	ID   string                 `json:"id,omitempty"`
	Name string                 `json:"name"`
	Args map[string]interface{} `json:"args,omitempty"`
}

// ToolImageMeta records compact metadata for a tool-returned image in session
// JSONL without persisting multi-megabyte raw base64 blobs on disk.
type ToolImageMeta struct {
	MIMEType string `json:"mimeType"`
	Bytes    int    `json:"bytes"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
}

// FuncResponsePart carries a tool result.
type FuncResponsePart struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	Response interface{}     `json:"response,omitempty"`
	Images   []ToolImageMeta `json:"images,omitempty"`
}

// ToolCallRecord records a single tool execution inside a model message.
type ToolCallRecord struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// RoundTelemetry carries per-model-generation operational telemetry.
type RoundTelemetry struct {
	Provider         string  `json:"provider,omitempty"`
	Model            string  `json:"model,omitempty"`
	Mode             string  `json:"mode,omitempty"`
	AgentKind        string  `json:"agentKind,omitempty"` // "main", "subagent", "evaluator"
	InputTokens      int     `json:"inputTokens,omitempty"`
	OutputTokens     int     `json:"outputTokens,omitempty"`
	CachedTokens     int     `json:"cachedTokens,omitempty"`
	ReasoningTokens  int     `json:"reasoningTokens,omitempty"`
	CostUSD          float64 `json:"costUSD,omitempty"`
	CostKnown        bool    `json:"costKnown,omitempty"`
	UsageEstimated   bool    `json:"usageEstimated,omitempty"`
	LatencyMs        int64   `json:"latencyMs,omitempty"`
	LLMCalls         int     `json:"llmCalls,omitempty"` // count of inferences for this round (retries/cuts)
	HadReasoning     bool    `json:"hadReasoning,omitempty"`
	Reasoning        string  `json:"reasoning,omitempty"`    // populated only when opted in
	FinishReason     string  `json:"finishReason,omitempty"` // provider's abnormal stop reason, empty for a normal finish
	SystemPromptHash string  `json:"systemPromptHash,omitempty"`
	ToolsHash        string  `json:"toolsHash,omitempty"`
	// PrefixBreak is the first differing message index (or 0 for system/tools)
	// when PrefixBreakReason is non-empty. Omitted when zero-value.
	PrefixBreak       int    `json:"prefixBreak,omitempty"`
	PrefixBreakReason string `json:"prefixBreakReason,omitempty"`
	// EstimateScale is the active chars/4 tokenizer calibration multiplier at
	// the end of the round, persisted so a resumed session using the same
	// provider and model seeds turn-one budget estimation immediately.
	EstimateScale float64 `json:"estimateScale,omitempty"`
}

// ToolResultTelemetry carries per-tool execution telemetry.
type ToolResultTelemetry struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DurationMs int64  `json:"durationMs,omitempty"`
	Status     string `json:"status,omitempty"` // "ok", "error", "denied"
	Code       string `json:"code,omitempty"`   // ErrorCode string (e.g. INVALID_ARGS, MODE_RESTRICTION)
	ExitCode   *int   `json:"exitCode,omitempty"`
}

// EventRecord captures asynchronous agent lifecycle events (compression, budget cut, etc.).
type EventRecord struct {
	Type      string                 `json:"type"`
	Timestamp string                 `json:"timestamp"`
	Data      map[string]interface{} `json:"data,omitempty"`
}

// Message origin values stored on MessageRecord.Origin.
const (
	OriginUser       = "user"
	OriginHarness    = "harness"
	OriginTeamLead   = "team_lead"
	OriginGoogleChat = "google_chat"
)

// MessageRecord is one line of JSONL (a single turn).
type MessageRecord struct {
	ID          string                `json:"id"`
	Timestamp   string                `json:"timestamp"`
	Type        MessageType           `json:"type"`
	Origin      string                `json:"origin,omitempty"`      // "user" (default), "harness", or "team_lead"
	Round       *RoundTelemetry       `json:"round,omitempty"`       // populated on model turns
	ToolResults []ToolResultTelemetry `json:"toolResults,omitempty"` // populated on functionResponse turns
	// Content is []Part (serialised as JSON array).
	Content   []Part           `json:"content"`
	ToolCalls []ToolCallRecord `json:"toolCalls,omitempty"`
}

// End-of-run outcome values stored on MetadataRecord.Outcome. A later $set
// replaces an earlier one, so a turn records exactly one of these.
const (
	// OutcomeDone is a turn that finished without hitting the tool-round cap.
	OutcomeDone = "done"
	// OutcomeMaxRounds is a turn stopped because it exhausted max tool rounds.
	OutcomeMaxRounds = "max_rounds"
	// OutcomeCanceled is a turn stopped by context cancellation.
	OutcomeCanceled = "canceled"
	// OutcomeError is a turn that ended in a runtime or empty-response failure.
	OutcomeError = "error"
	// OutcomePaused is a turn parked cleanly at a safe boundary by user Pause.
	OutcomePaused = "paused"
)

// MetadataRecord is the first line of each JSONL file and any $set update.
type MetadataRecord struct {
	SessionID       string `json:"sessionId"`
	ProjectHash     string `json:"projectHash"`
	StartTime       string `json:"startTime"`
	LastUpdated     string `json:"lastUpdated"`
	Summary         string `json:"summary,omitempty"`
	Branch          string `json:"branch,omitempty"` // display-only; never validated on read
	Kind            string `json:"kind,omitempty"`   // "main" | "subagent" | "evaluator"
	ParentSessionID string `json:"parentSessionId,omitempty"`
	ParentCallID    string `json:"parentCallId,omitempty"`
	SubagentClass   string `json:"subagentClass,omitempty"`
	AgentVersion    string `json:"agentVersion,omitempty"`
	PersonaPreset   string `json:"personaPreset,omitempty"`
	Outcome         string `json:"outcome,omitempty"` // OutcomeDone | OutcomeMaxRounds | "canceled" | "error"
	// CleanExit is set by a $set line when the session's Runner.Close() runs on
	// a normal shutdown. Its absence is the unclean-exit signal (SIGHUP from a
	// dropped connection, a crash, or kill -9 all skip deferred cleanup).
	CleanExit     bool           `json:"cleanExit,omitempty"`
	SessionGrants []string       `json:"sessionGrants,omitempty"`
	Goal          *goal.Snapshot `json:"goal,omitempty"`
	// GoalCleared distinguishes an explicit /goal clear ($set) from an untouched
	// Goal field so clearing a persisted goal survives cold restarts.
	GoalCleared bool            `json:"goalCleared,omitempty"`
	Grill       *grill.Snapshot `json:"grill,omitempty"`
	// Constraints is a pointer to distinguish "this $set line did not touch
	// constraints" (nil pointer, omitted from JSON) from "constraints were
	// explicitly cleared" (non-nil pointer to an empty slice, marshaled as
	// "[]"). A plain []string field cannot make that distinction: an empty
	// slice and an absent key both unmarshal to nil, so a clear would be
	// silently lost on the next $set-driven merge (see applyMetaUpdate).
	Constraints *[]string `json:"constraints,omitempty"`
	// ReadOnly follows the Constraints pointer pattern: nil = no change,
	// non-nil = explicitly set to on or off.
	ReadOnly *bool `json:"readOnly,omitempty"`
	// Yolo follows the ReadOnly pointer pattern: nil = no change on $set,
	// non-nil = explicitly toggled on or off for this chat.
	Yolo *bool `json:"yolo,omitempty"`
	// ChatSettings holds per-chat model, reasoning/tuning, Orchestrator, mode,
	// and subagent overrides layered above Project > Global settings. On $set
	// lines, nil means "unchanged" while a non-nil empty &config.Settings{}
	// clears all per-chat overrides back to Project > Global inheritance.
	ChatSettings *config.Settings `json:"chatSettings,omitempty"`
	// Scratchpad follows the same pointer pattern: nil = this $set line did not
	// touch the scratchpad, non-nil pointer to "" = the model or user cleared
	// it. A plain string cannot distinguish those, so a clear would be lost on
	// the next merge (see applyMetaUpdate).
	Scratchpad *string `json:"scratchpad,omitempty"`
	// Archived hides the chat from default session lists. Follows the ReadOnly
	// pointer pattern: nil = no change on $set, non-nil = explicitly archived
	// or unarchived.
	Archived *bool `json:"archived,omitempty"`
	// Temporary marks a session record that must be deleted when its session
	// closes. Pointer so /chat keep can write an explicit false.
	Temporary *bool `json:"temporary,omitempty"`
	// SideQuestion marks a /btw side-question fork. Pointer so session/promote
	// can write an explicit false to promote it into a standalone main chat.
	SideQuestion *bool `json:"sideQuestion,omitempty"`
	// Isolated marks a --isolated clean-room/benchmark session. Kept on disk
	// for trajectory export and explicit --resume <id>, but excluded from
	// default session lists and the GUI sidebar.
	Isolated bool `json:"isolated,omitempty"`
	// BranchedFromPreview holds a short excerpt of the parent conversation
	// message at the fork point for origin-banner display.
	BranchedFromPreview string `json:"branchedFromPreview,omitempty"`
	// BranchedDuringTurn records whether the fork was created while the parent
	// session had an active turn in progress.
	BranchedDuringTurn bool `json:"branchedDuringTurn,omitempty"`
	// TeamState persists Team Lead identity, plan-gate preference, granted
	// projects, and member session IDs across daemon restarts and resumes.
	TeamState *TeamSnapshot `json:"teamState,omitempty"`
}

// TeamGrantSnapshot persists one Team Lead workspace grant in session JSONL.
type TeamGrantSnapshot struct {
	HostID string `json:"hostId,omitempty"`
	Root   string `json:"root"`
}

// TeamQuestionSnapshot persists an unanswered ask_user question raised by a
// leased Team Member so answering it after a daemon/OS restart can transparently
// fall back to a follow-up prompt on the now-idle member session.
type TeamQuestionSnapshot struct {
	Question    string   `json:"question"`
	Options     []string `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
}

// TeamPendingResultSnapshot persists an unreported completed async (wait=false)
// Team Member turn across daemon/OS restarts so team_wait or resume never loses
// verified file changes or member replies.
type TeamPendingResultSnapshot struct {
	MemberSessionID string   `json:"memberSessionId"`
	MemberName      string   `json:"memberName,omitempty"`
	Outcome         string   `json:"outcome,omitempty"`
	Response        string   `json:"response,omitempty"`
	TurnError       string   `json:"turnError,omitempty"`
	SpillPath       string   `json:"spillPath,omitempty"`
	ChangedFiles    []string `json:"changedFiles,omitempty"`
	PlanPath        string   `json:"planPath,omitempty"`
	PlanSHA256      string   `json:"planSha256,omitempty"`
}

// TeamPauseSnapshot persists a graceful Team Lead pause boundary across app
// quits and OS reboots so Resume continues seamlessly without losing /goal
// stall-counter credit or host-restart awareness.
type TeamPauseSnapshot struct {
	PausedAt      string `json:"pausedAt"`
	DaemonBootID  string `json:"daemonBootId,omitempty"`
	OriginPrompt  string `json:"originPrompt,omitempty"`
	WroteInTurn   bool   `json:"wroteInTurn,omitempty"`
	WasGoalActive bool   `json:"wasGoalActive,omitempty"`
	WasMidTurn    bool   `json:"wasMidTurn,omitempty"`
	Note          string `json:"note,omitempty"`
}

// TeamMemberSnapshot persists one leased Team Member's role name, brief
// description, workspace location, and plan-approval state in session JSONL.
type TeamMemberSnapshot struct {
	SessionID        string                `json:"sessionId"`
	Name             string                `json:"name,omitempty"`
	Description      string                `json:"description,omitempty"`
	HostID           string                `json:"hostId,omitempty"`
	Root             string                `json:"root,omitempty"`
	PlanApproved     bool                  `json:"planApproved,omitempty"`
	ApprovedPlanPath string                `json:"approvedPlanPath,omitempty"`
	Adopted          bool                  `json:"adopted,omitempty"`
	UserConfigured   bool                  `json:"userConfigured,omitempty"`
	PendingQuestion  *TeamQuestionSnapshot `json:"pendingQuestion,omitempty"`
}

// TeamSnapshot persists Team Lead coordination metadata in session JSONL via $set.
type TeamSnapshot struct {
	TeamID                 string                      `json:"teamId"`
	Active                 *bool                       `json:"active,omitempty"`
	RequirePlanBeforeEdits bool                        `json:"requirePlanBeforeEdits"`
	AllowCreateMembers     *bool                       `json:"allowCreateMembers,omitempty"`
	MemberTurnsUsed        int                         `json:"memberTurnsUsed,omitempty"`
	Grants                 []TeamGrantSnapshot         `json:"grants,omitempty"`
	MemberSessionIDs       []string                    `json:"memberSessionIds,omitempty"`
	Members                []TeamMemberSnapshot        `json:"members,omitempty"`
	Pause                  *TeamPauseSnapshot          `json:"pause,omitempty"`
	PendingResults         []TeamPendingResultSnapshot `json:"pendingResults,omitempty"`
}

// IsActive reports whether snap represents an active Team Lead session (nil
// Active defaults to true for backward compatibility with earlier records).
func (ts *TeamSnapshot) IsActive() bool {
	if ts == nil || ts.TeamID == "" {
		return false
	}
	return ts.Active == nil || *ts.Active
}

// SetRecord carries a $set metadata update appended mid-session.
type SetRecord struct {
	Set *MetadataRecord `json:"$set"`
}

// RewindRecord marks a rewind-to-message operation.
type RewindRecord struct {
	RewindTo string `json:"$rewindTo"`
}

// CompactionMarker records an append-only context-compaction checkpoint inside
// the session JSONL (`{"$compact":{...}}`). Raw MessageRecords stay untouched
// on disk for UI transcripts, /chat search, and trajectory export; only
// ConvertToProviderHistory honors the latest surviving marker on resume.
type CompactionMarker struct {
	Timestamp string `json:"timestamp"`
	Summary   string `json:"summary,omitempty"`
	Keep      int    `json:"keep"`
	Reason    string `json:"reason,omitempty"` // "auto" | "manual" | "truncation" | "overflow"
	// MessageIndex is populated on load (not written to JSONL): the index into
	// ConversationRecord.Messages immediately after which this marker appeared.
	MessageIndex int `json:"-"`
}

// CompactRecord wraps CompactionMarker under the "$compact" JSONL routing key.
type CompactRecord struct {
	Compact CompactionMarker `json:"$compact"`
}

// ConversationRecord is the fully loaded in-memory view of a session.
type ConversationRecord struct {
	SessionID       string
	ProjectHash     string
	StartTime       string
	LastUpdated     string
	Summary         string
	Branch          string
	Kind            string
	ParentSessionID string
	ParentCallID    string
	SubagentClass   string
	AgentVersion    string
	PersonaPreset   string
	Outcome         string
	CleanExit       bool
	SessionGrants   []string
	Goal            *goal.Snapshot
	Grill           *grill.Snapshot
	// Constraints holds standing session constraints (see internal/agent's
	// Runner.Constraints), or nil when none were ever set. Unlike
	// MetadataRecord.Constraints this is a plain slice: the pointer indirection
	// exists only to make the $set merge correct, not for external consumers.
	Constraints []string
	// ReadOnly holds the durable read-only posture setting. Sessions written
	// before AD-107 may also carry a readOnlyConversational key; it is ignored
	// on load, so an inferred lock never survives a resume.
	ReadOnly *bool
	// Yolo holds the per-chat YOLO approval mode toggle, or nil when never set.
	Yolo *bool
	// ChatSettings holds sanitized per-chat model & Orchestrator overrides,
	// or nil when this chat inherits Project > Global defaults.
	ChatSettings *config.Settings
	// Scratchpad holds the model's working-memory note (see internal/agent's
	// Runner.Scratchpad), or "" when none was ever set. As with Constraints the
	// pointer indirection exists only for the $set merge, not for consumers.
	Scratchpad string
	// Archived is true when the chat is archived and hidden from default lists.
	Archived bool
	// Temporary is true when the chat is marked for deletion on close.
	Temporary bool
	// SideQuestion is true when the session is an isolated /btw side question.
	SideQuestion bool
	// Isolated is true when the session was started with --isolated.
	Isolated bool
	// BranchedFromPreview is the parent message excerpt captured at fork time.
	BranchedFromPreview string
	// BranchedDuringTurn is true when the fork happened during an active parent turn.
	BranchedDuringTurn bool
	// TeamState holds persisted Team Lead grants and settings when this session
	// has been initialized as a Team Lead.
	TeamState *TeamSnapshot
	// LastCompaction is the latest surviving $compact checkpoint, or nil when
	// the session has never been compacted (or was rewound past its marker).
	LastCompaction *CompactionMarker
	Events         []EventRecord
	Messages       []MessageRecord
}

// SessionInfo is the display/selection view of a session (used for listing).
type SessionInfo struct {
	// ID is the full session UUID.
	ID string
	// File is the basename without extension.
	File string
	// FileName is the full filename including extension.
	FileName string
	// StartTime is an ISO 8601 timestamp.
	StartTime string
	// LastUpdated is an ISO 8601 timestamp.
	LastUpdated string
	// MessageCount is the total number of messages.
	MessageCount int
	// DisplayName is the first user message (truncated) or summary.
	DisplayName string
	// Branch is the recorded git branch (display-only; empty when not a repo).
	Branch string
	// CleanExit is true when the session ended via a normal shutdown.
	CleanExit bool
	// FirstUserMessage is the raw first user message.
	FirstUserMessage string
	// IsCurrentSession is true when this is the session currently being written.
	IsCurrentSession bool
	// Archived is true when the session is hidden from default session lists.
	Archived bool
	// Temporary is true when the session is marked for deletion on close.
	Temporary bool
	// ParentSessionID links child records (subagents, evaluators, sidebars) to
	// their parent so temporary sweeps can resolve the root ancestor.
	ParentSessionID string
	// Kind is the session kind ("main", "subagent", "evaluator", or "" for legacy).
	Kind string
	// SideQuestion is true when the session is an isolated /btw side question.
	SideQuestion bool
	// Isolated is true when the session was started with --isolated.
	Isolated bool
	// BranchedFromPreview is the parent message excerpt captured at fork time.
	BranchedFromPreview string
	// BranchedDuringTurn is true when the fork happened during an active parent turn.
	BranchedDuringTurn bool
	// IsTeamLead is true when persisted TeamState marks the session as an active Team Lead.
	IsTeamLead bool
	// IsPaused is true when an active Team Lead session is parked in a saved Pause state.
	IsPaused bool
	// TeamMembers lists persisted active Team Member snapshots for an active Team Lead.
	TeamMembers []TeamMemberSnapshot
	// Index is the 1-based position in the sorted list.
	Index int
}

// CheckpointInfo summarizes a saved /chat checkpoint under chatsDir/checkpoints.
type CheckpointInfo struct {
	Tag          string
	UpdatedAt    string
	MessageCount int
	Model        string
}

// SelectionResult is returned by Selector.ResolveSession.
type SelectionResult struct {
	SessionPath string
	Record      *ConversationRecord
	DisplayInfo string
}

// HistoryEntry maps a loaded ConversationRecord back to provider.Messages for
// the agent runner.
type HistoryEntry = provider.Message
