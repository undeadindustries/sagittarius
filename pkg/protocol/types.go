package protocol

// PeerInfo identifies a client or daemon implementation.
type PeerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// TCPListenerInfo summarizes the status of the opt-in TCP + mTLS listener.
type TCPListenerInfo struct {
	Listen            string `json:"listen,omitempty"`
	Active            bool   `json:"active"`
	Error             string `json:"error,omitempty"`
	WarnAllInterfaces bool   `json:"warnAllInterfaces,omitempty"`
}

// PrincipalInfo describes the authenticated identity and granted capabilities
// of the current client connection.
type PrincipalInfo struct {
	Transport    string   `json:"transport"`
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
}

// DaemonDescriptor describes the running daemon instance.
type DaemonDescriptor struct {
	Version        string           `json:"version"`
	Commit         string           `json:"commit,omitempty"`
	PID            int              `json:"pid"`
	StartedAt      string           `json:"startedAt"`
	Home           string           `json:"home"`
	SocketPath     string           `json:"socketPath,omitempty"`
	ActiveSessions int              `json:"activeSessions"`
	ActiveTurns    int              `json:"activeTurns"`
	RestartPending bool             `json:"restartPending,omitempty"`
	TCP            *TCPListenerInfo `json:"tcp,omitempty"`
}

// Capabilities advertises optional protocol features supported by a peer.
type Capabilities struct {
	Images       bool `json:"images,omitempty"`
	Operations   bool `json:"operations,omitempty"`
	Settings     bool `json:"settings,omitempty"`
	ToolHost     bool `json:"toolHost,omitempty"`
	Overlays     bool `json:"overlays,omitempty"`
	FS           bool `json:"fs,omitempty"`
	FSCopyAcross bool `json:"fsCopyAcross,omitempty"`
	FSWatch      bool `json:"fsWatch,omitempty"`
	Changes      bool `json:"changes,omitempty"`
	Terminal     bool `json:"terminal,omitempty"`
	EditorLSP    bool `json:"editorLsp,omitempty"`
}

// InitializeParams is sent by the client as the first request on a connection.
type InitializeParams struct {
	ProtocolVersions []int        `json:"protocolVersions"`
	Client           PeerInfo     `json:"client"`
	Capabilities     Capabilities `json:"capabilities"`
}

// InitializeResult is returned by the daemon from initialize.
type InitializeResult struct {
	ProtocolVersion   int              `json:"protocolVersion"`
	Daemon            DaemonDescriptor `json:"daemon"`
	Capabilities      Capabilities     `json:"capabilities"`
	CredentialBackend string           `json:"credentialBackend,omitempty"`
	HostOS            string           `json:"hostOS"`
	HostArch          string           `json:"hostArch"`
	Principal         *PrincipalInfo   `json:"principal,omitempty"`
}

// DaemonTLSReloadResult summarizes the effect of daemon/tls.reload.
type DaemonTLSReloadResult struct {
	Reloaded          bool `json:"reloaded"`
	ClosedConnections int  `json:"closedConnections"`
}

// DaemonShutdownParams configures daemon/shutdown.
type DaemonShutdownParams struct {
	WhenIdle bool `json:"whenIdle,omitempty"`
}

// DaemonShutdownResult reports whether the daemon shut down immediately or
// scheduled an idle shutdown/re-exec.
type DaemonShutdownResult struct {
	ShuttingDown   bool `json:"shuttingDown"`
	RestartPending bool `json:"restartPending,omitempty"`
}

// AppCheckUpdateResult reports the current build version and latest published
// release for app/checkUpdate.
type AppCheckUpdateResult struct {
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion"`
	UpdateAvailable bool   `json:"updateAvailable"`
	ReleaseURL      string `json:"releaseUrl"`
}

// ProjectRef describes one registered workspace project.
type ProjectRef struct {
	Root      string `json:"root"`
	HostID    string `json:"hostId,omitempty"`
	Slug      string `json:"slug,omitempty"`
	Sessions  int    `json:"sessions"`
	RunAsUser string `json:"runAsUser,omitempty"`
	General   bool   `json:"general,omitempty"`
}

// ProjectListResult is the reply to project/list.
type ProjectListResult struct {
	Projects []ProjectRef `json:"projects"`
}

// ProjectOpenParams validates and registers a workspace directory.
type ProjectOpenParams struct {
	Root   string `json:"root"`
	HostID string `json:"hostId,omitempty"`
}

// ProjectForgetParams is the payload for project/forget. It removes the
// project from the registry only; chats and snapshots stay on disk and come
// back when the folder is opened again.
type ProjectForgetParams struct {
	Root   string `json:"root"`
	HostID string `json:"hostId,omitempty"`
}

// ProjectSetRunAsParams configures or clears per-workspace `sudo -u <user>`
// elevation in global settings. An empty User clears elevation.
type ProjectSetRunAsParams struct {
	Root   string `json:"root"`
	HostID string `json:"hostId,omitempty"`
	User   string `json:"user"`
}

// ProjectSetRunAsResult confirms the effective per-workspace elevation user.
type ProjectSetRunAsResult struct {
	Root        string `json:"root"`
	HostID      string `json:"hostId,omitempty"`
	User        string `json:"user,omitempty"`
	Reconnected int    `json:"reconnected,omitempty"`
}

// PermissionErrorData is attached to ErrCodePermissionDenied RPC errors so UIs
// can offer a one-click `sudo -u <suggestedUser>` recovery option.
type PermissionErrorData struct {
	Kind          string `json:"kind"`
	Path          string `json:"path,omitempty"`
	SuggestedUser string `json:"suggestedUser,omitempty"`
	Root          string `json:"root,omitempty"`
	HostID        string `json:"hostId,omitempty"`
}

// SessionDeleteParams is the payload for session/delete. SessionID must
// match a saved session exactly (no index or prefix), and the session must
// not be live.
type SessionDeleteParams struct {
	Root      string `json:"root"`
	HostID    string `json:"hostId,omitempty"`
	SessionID string `json:"sessionId"`
}

// SessionArchiveParams is the payload for session/archive. SessionID must
// match a session exactly; archiving a live idle session closes it.
type SessionArchiveParams struct {
	Root      string `json:"root"`
	HostID    string `json:"hostId,omitempty"`
	SessionID string `json:"sessionId"`
	Archived  bool   `json:"archived"`
}

// ProjectCreateParams creates a workspace directory (with optional git init).
type ProjectCreateParams struct {
	Path    string `json:"path"`
	HostID  string `json:"hostId,omitempty"`
	GitInit bool   `json:"gitInit,omitempty"`
}

// SessionSummary describes a persisted or live session in session/list.
type SessionSummary struct {
	SessionID string `json:"sessionId"`
	Slug      string `json:"slug,omitempty"`
	Root      string `json:"root,omitempty"`
	HostID    string `json:"hostId,omitempty"`
	Title     string `json:"title,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Model     string `json:"model,omitempty"`
	Live      bool   `json:"live"`
	Updated   string `json:"updated,omitempty"`
	// RecordID is the saved chat a live session is writing when it differs
	// from SessionID (after /clear, /chat fork, or /chat resume inside the
	// session). session/delete needs the record, not the handle.
	RecordID            string `json:"recordId,omitempty"`
	MessageCount        int    `json:"messageCount,omitempty"`
	Archived            bool   `json:"archived,omitempty"`
	Temporary           bool   `json:"temporary,omitempty"`
	SideQuestion        bool   `json:"sideQuestion,omitempty"`
	ParentSessionID     string `json:"parentSessionId,omitempty"`
	BranchedFromPreview string `json:"branchedFromPreview,omitempty"`
	BranchedDuringTurn  bool   `json:"branchedDuringTurn,omitempty"`
	RunAsUser           string `json:"runAsUser,omitempty"`
	General             bool   `json:"general,omitempty"`
	IsTeamLead          bool   `json:"isTeamLead,omitempty"`
	IsPaused            bool   `json:"isPaused,omitempty"`
	LeasedBySessionID   string `json:"leasedBySessionId,omitempty"`
	TeamMemberName      string `json:"teamMemberName,omitempty"`
	GoogleChatBridged   bool   `json:"googleChatBridged,omitempty"`
}

// CheckpointSummary describes a saved /chat checkpoint in session/list.
type CheckpointSummary struct {
	Tag          string `json:"tag"`
	UpdatedAt    string `json:"updatedAt,omitempty"`
	MessageCount int    `json:"messageCount,omitempty"`
	Model        string `json:"model,omitempty"`
}

// SessionListParams filters session/list.
type SessionListParams struct {
	Root            string `json:"root,omitempty"`
	HostID          string `json:"hostId,omitempty"`
	Scope           string `json:"scope,omitempty"`
	IncludeArchived bool   `json:"includeArchived,omitempty"`
	ParentSessionID string `json:"parentSessionId,omitempty"`
}

// SessionListResult is the reply to session/list.
type SessionListResult struct {
	Sessions    []SessionSummary    `json:"sessions"`
	Checkpoints []CheckpointSummary `json:"checkpoints,omitempty"`
}

// SessionNewParams opens a fresh managed session in the daemon.
type SessionNewParams struct {
	Root      string `json:"root"`
	HostID    string `json:"hostId,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Model     string `json:"model,omitempty"`
	Approval  string `json:"approval,omitempty"`
	Yolo      bool   `json:"yolo,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
	Temporary bool   `json:"temporary,omitempty"`
	General   bool   `json:"general,omitempty"`
}

// SessionResumeParams opens or attaches to a prior session in Root.
type SessionResumeParams struct {
	Root     string `json:"root"`
	HostID   string `json:"hostId,omitempty"`
	Ref      string `json:"ref"`
	Mode     string `json:"mode,omitempty"`
	Model    string `json:"model,omitempty"`
	Approval string `json:"approval,omitempty"`
	Yolo     bool   `json:"yolo,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// MaxRewindTurnsBack caps in-place session/rewind to the most recent 2 user
// prompts to limit workspace/shell drift. Older points remain forkable via
// session/fork.
const MaxRewindTurnsBack = 2

// SessionForkParams forks an existing session into an isolated child session
// (for example a /btw Side Question, or a main conversation branched at a
// specific historical turn).
type SessionForkParams struct {
	ParentSessionID       string `json:"parentSessionId"`
	SideQuestion          bool   `json:"sideQuestion,omitempty"`
	Title                 string `json:"title,omitempty"`
	BranchedFromPreview   string `json:"branchedFromPreview,omitempty"`
	AutoDenyConfirmations bool   `json:"autoDenyConfirmations,omitempty"`
	UpToTurn              int    `json:"upToTurn,omitempty"`
	UpToMessageID         string `json:"upToMessageId,omitempty"`
}

// SessionForkResult returns the handle for the newly forked session.
type SessionForkResult struct {
	Session SessionHandle `json:"session"`
}

// SessionRewindParams rewinds a live idle session back to before TargetTurn
// (within the last MaxRewindTurnsBack user prompts) and optionally performs a
// best-effort snapshot undo of agent file edits made in the rewound turn(s).
type SessionRewindParams struct {
	SessionID       string `json:"sessionId"`
	TargetTurn      int    `json:"targetTurn"`
	TargetMessageID string `json:"targetMessageId,omitempty"`
	UndoFiles       bool   `json:"undoFiles,omitempty"`
}

// SessionRewindResult returns the updated session handle, the rewound prompt
// text for composer restoration, and any best-effort file undo outcomes.
type SessionRewindResult struct {
	Session       SessionHandle `json:"session"`
	PromptText    string        `json:"promptText"`
	TurnsRemoved  int           `json:"turnsRemoved"`
	RevertedFiles []string      `json:"revertedFiles,omitempty"`
	UndoWarnings  []string      `json:"undoWarnings,omitempty"`
}

// SessionPromoteParams promotes a Side Question into a standalone main
// conversation.
type SessionPromoteParams struct {
	SessionID string `json:"sessionId"`
}

// SessionPromoteResult returns the updated handle for the promoted session.
type SessionPromoteResult struct {
	Session SessionHandle `json:"session"`
}

// SessionMetricsSnapshot carries live token, context, decode-rate, and cost
// telemetry for a session so UI clients can render the same footer stats as
// the in-process TUI.
type SessionMetricsSnapshot struct {
	LastInputTokens   int     `json:"lastInputTokens,omitempty"`
	LastOutputTokens  int     `json:"lastOutputTokens,omitempty"`
	LastCachedTokens  int     `json:"lastCachedTokens,omitempty"`
	LastCacheHitPct   int     `json:"lastCacheHitPct,omitempty"`
	LastCacheReported bool    `json:"lastCacheReported,omitempty"`
	LastCostUSD       float64 `json:"lastCostUsd,omitempty"`
	LastCostKnown     bool    `json:"lastCostKnown,omitempty"`
	InputTokens       int     `json:"inputTokens,omitempty"`
	OutputTokens      int     `json:"outputTokens,omitempty"`
	CachedTokens      int     `json:"cachedTokens,omitempty"`
	SessionCostUSD    float64 `json:"sessionCostUsd,omitempty"`
	SessionCostKnown  bool    `json:"sessionCostKnown,omitempty"`
	ContextTokens     int     `json:"contextTokens,omitempty"`
	ContextLimit      int     `json:"contextLimit,omitempty"`
	ContextPct        int     `json:"contextPct,omitempty"`
	TokensPerSec      float64 `json:"tokensPerSec,omitempty"`
}

// UndoTarget identifies the topmost unreviewed file edit that /undo would
// revert, allowing UIs to scope and label undo affordances to the exact file
// and turn instead of presenting an ambiguous session-wide Undo button.
type UndoTarget struct {
	Path      string `json:"path"`
	Turn      int    `json:"turn,omitempty"`
	TurnLabel string `json:"turnLabel,omitempty"`
}

// StatusSnapshot mirrors ui.StatusBar plus structured live session state over
// the wire so GUI and remote clients never need to scrape display strings.
type StatusSnapshot struct {
	Mode                   string                  `json:"mode"`
	Left                   string                  `json:"left,omitempty"`
	Right                  string                  `json:"right,omitempty"`
	Detail                 string                  `json:"detail,omitempty"`
	Provider               string                  `json:"provider,omitempty"`
	Model                  string                  `json:"model,omitempty"`
	OrchestratorEnabled    bool                    `json:"orchestratorEnabled,omitempty"`
	OrchestratorConfigured bool                    `json:"orchestratorConfigured,omitempty"`
	OrchestratorSummary    string                  `json:"orchestratorSummary,omitempty"`
	ReasoningEffort        string                  `json:"reasoningEffort,omitempty"`
	DefaultReasoningEffort string                  `json:"defaultReasoningEffort,omitempty"`
	SystemPromptID         string                  `json:"systemPromptId,omitempty"`
	ShowThinking           bool                    `json:"showThinking,omitempty"`
	SkillCount             int                     `json:"skillCount,omitempty"`
	SkillsDisabled         bool                    `json:"skillsDisabled,omitempty"`
	ReadOnly               bool                    `json:"readOnly,omitempty"`
	Temporary              bool                    `json:"temporary,omitempty"`
	WarmingUp              bool                    `json:"warmingUp,omitempty"`
	GoalStatus             string                  `json:"goalStatus,omitempty"`
	GoalSpecPath           string                  `json:"goalSpecPath,omitempty"`
	GoalReason             string                  `json:"goalReason,omitempty"`
	GrillStatus            string                  `json:"grillStatus,omitempty"`
	TitleNotice            string                  `json:"titleNotice,omitempty"`
	HostID                 string                  `json:"hostId,omitempty"`
	HostState              string                  `json:"hostState,omitempty"`
	BrainRemote            bool                    `json:"brainRemote,omitempty"`
	RunAsUser              string                  `json:"runAsUser,omitempty"`
	Metrics                *SessionMetricsSnapshot `json:"metrics,omitempty"`
	// Branch is the git branch (or short SHA when detached) of a local
	// workspace, read from .git/HEAD. Empty for remote hosts and non-repos.
	Branch string `json:"branch,omitempty"`
	// RunningBgProcs counts background processes still running, so clients
	// can show an indicator only when there is something to manage.
	RunningBgProcs int `json:"runningBgProcs,omitempty"`
	// LoadedMemoryFiles mirrors SessionHandle.LoadedMemoryFiles so clients
	// see /memory reload and runner rebuilds without re-fetching the handle.
	LoadedMemoryFiles []string `json:"loadedMemoryFiles,omitempty"`
	// HasPendingChanges reports whether the session's snapshot store holds a
	// net file change. Nil when snapshots are disabled, so clients fall back
	// to their own transcript heuristics.
	HasPendingChanges *bool `json:"hasPendingChanges,omitempty"`
	// PendingChangesCount reports how many files currently have unreviewed
	// pending changes in the session's snapshot store, driving the right-panel
	// Changes badge without issuing extra RPCs while collapsed.
	PendingChangesCount *int `json:"pendingChangesCount,omitempty"`
	// LatestUndo identifies the topmost pending file edit on the undo stack
	// (path, 1-based turn ordinal, and prompt label) so clients can scope and
	// label quick-undo affordances accurately.
	LatestUndo *UndoTarget `json:"latestUndo,omitempty"`
	// Pending holds configuration changes staged during an active turn to be
	// applied atomically at the turn boundary before the next turn starts,
	// keeping live StatusSnapshot fields truthful to the currently running turn.
	Pending *PendingConfig `json:"pending,omitempty"`
	// Team carries live Team Lead grants, members, and bubbled human approvals
	// when this session is operating in Team Lead mode.
	Team *TeamLeadStatus `json:"team,omitempty"`
	// LeasedBy identifies the owning Team Lead when this session is currently
	// leased as a Team Member (activating spectator read-only lock in UIs).
	LeasedBy *TeamLeaseInfo `json:"leasedBy,omitempty"`
	// ProjectLockedBy identifies an active Team Lead holding the project mutex
	// on this workspace when viewing an unleased sibling session.
	ProjectLockedBy *ProjectLockInfo `json:"projectLockedBy,omitempty"`
	// GoogleChatBridged is true when this session currently owns the daemon's
	// 1:1 Google Chat DM bridge.
	GoogleChatBridged bool `json:"googleChatBridged,omitempty"`
	// GoogleChatConfigured is true when global Google Chat bridge settings
	// (spaceId, projectId, subscriptionId, authorizedUsers) are present.
	GoogleChatConfigured bool `json:"googleChatConfigured,omitempty"`
	// GoogleChatState reports live bridge connectivity ("off", "connecting",
	// "connected", "reconnecting", "error") for this session.
	GoogleChatState string `json:"googleChatState,omitempty"`
	// GoogleChatError holds the latest non-empty bridge error when degraded.
	GoogleChatError string `json:"googleChatError,omitempty"`
}

// GoogleChatSetParams enables or disables the daemon's 1:1 Google Chat DM
// bridge on SessionID. Enabling on a new session automatically hands over
// the DM from any previously bridged session.
type GoogleChatSetParams struct {
	SessionID string `json:"sessionId"`
	Enabled   bool   `json:"enabled"`
}

// GoogleChatStatusResult reports daemon-wide Google Chat bridge health and
// which session (if any) currently owns the 1:1 DM.
type GoogleChatStatusResult struct {
	Configured       bool     `json:"configured"`
	MissingFields    []string `json:"missingFields,omitempty"`
	State            string   `json:"state"`
	SpaceID          string   `json:"spaceId,omitempty"`
	BridgedSessionID string   `json:"bridgedSessionId,omitempty"`
	BridgedTitle     string   `json:"bridgedTitle,omitempty"`
	LastError        string   `json:"lastError,omitempty"`
}

// TeamWorkspaceGrant describes one workspace root granted to a Team Lead.
type TeamWorkspaceGrant struct {
	HostID              string `json:"hostId,omitempty"`
	Root                string `json:"root"`
	LockedByID          string `json:"lockedById,omitempty"`
	ActiveTurnSessionID string `json:"activeTurnSessionId,omitempty"`
}

// TeamMemberSummary describes one created or adopted Team Member session.
type TeamMemberSummary struct {
	SessionID        string `json:"sessionId"`
	Name             string `json:"name"`
	Description      string `json:"description,omitempty"`
	Title            string `json:"title,omitempty"`
	HostID           string `json:"hostId,omitempty"`
	Root             string `json:"root"`
	Mode             string `json:"mode"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	Orchestrator     bool   `json:"orchestrator,omitempty"`
	SystemPrompt     string `json:"systemPrompt,omitempty"`
	State            string `json:"state"`
	PlanApproved     bool   `json:"planApproved,omitempty"`
	ApprovedPlanPath string `json:"approvedPlanPath,omitempty"`
	PendingApprovals int    `json:"pendingApprovals,omitempty"`
	Adopted          bool   `json:"adopted,omitempty"`
	UserConfigured   bool   `json:"userConfigured,omitempty"`
}

// TeamPendingConfirm carries a member tool confirmation bubbled to Team Lead UIs
// so the human operator can approve or deny without leaving the Team Lead view.
type TeamPendingConfirm struct {
	MemberSessionID string             `json:"memberSessionId"`
	MemberName      string             `json:"memberName"`
	HostID          string             `json:"hostId,omitempty"`
	Root            string             `json:"root"`
	Interaction     InteractionPayload `json:"interaction"`
}

// TeamLeadStatus reports a Team Lead session's grants, members, and guardrails.
type TeamLeadStatus struct {
	TeamID                 string               `json:"teamId"`
	RequirePlanBeforeEdits bool                 `json:"requirePlanBeforeEdits"`
	AllowCreateMembers     bool                 `json:"allowCreateMembers"`
	MemberTurnsUsed        int                  `json:"memberTurnsUsed"`
	MaxMemberTurns         int                  `json:"maxMemberTurns"`
	Grants                 []TeamWorkspaceGrant `json:"grants,omitempty"`
	Members                []TeamMemberSummary  `json:"members,omitempty"`
	PendingConfirms        []TeamPendingConfirm `json:"pendingConfirms,omitempty"`
	// PauseState is "", "pausing" (draining active step/members), or "paused".
	PauseState     string `json:"pauseState,omitempty"`
	PauseWaitingOn string `json:"pauseWaitingOn,omitempty"`
	PausedAt       string `json:"pausedAt,omitempty"`
	PauseNote      string `json:"pauseNote,omitempty"`
}

// TeamLeaseInfo reports the owning Team Lead of a leased Team Member session.
type TeamLeaseInfo struct {
	TeamID                 string `json:"teamId"`
	LeadSessionID          string `json:"leadSessionId"`
	LeadTitle              string `json:"leadTitle,omitempty"`
	MemberName             string `json:"memberName,omitempty"`
	RequirePlanBeforeEdits bool   `json:"requirePlanBeforeEdits"`
	PlanApproved           bool   `json:"planApproved,omitempty"`
	LeadBusy               bool   `json:"leadBusy,omitempty"`
	TeamTurnActive         bool   `json:"teamTurnActive,omitempty"`
	Adopted                bool   `json:"adopted,omitempty"`
}

// ProjectLockInfo reports the Team Lead currently locking a project workspace.
type ProjectLockInfo struct {
	LeadSessionID string `json:"leadSessionId"`
	LeadTitle     string `json:"leadTitle,omitempty"`
	TeamID        string `json:"teamId"`
}

// TeamConfigureParams mutates a Team Lead session's project grants, attached
// existing sessions, released members, or plan-before-edits guardrail.
type TeamConfigureParams struct {
	SessionID               string  `json:"sessionId"`
	GrantHostID             string  `json:"grantHostId,omitempty"`
	GrantRoot               string  `json:"grantRoot,omitempty"`
	RevokeHostID            string  `json:"revokeHostId,omitempty"`
	RevokeRoot              string  `json:"revokeRoot,omitempty"`
	AttachSessionID         string  `json:"attachSessionId,omitempty"`
	AttachRoleName          string  `json:"attachRoleName,omitempty"`
	AttachRoleDescription   string  `json:"attachRoleDescription,omitempty"`
	UpdateMemberID          string  `json:"updateMemberId,omitempty"`
	UpdateMemberName        string  `json:"updateMemberName,omitempty"`
	UpdateMemberDescription *string `json:"updateMemberDescription,omitempty"`
	ReleaseMember           string  `json:"releaseMember,omitempty"`
	RequirePlanBeforeEdits  *bool   `json:"requirePlanBeforeEdits,omitempty"`
	AllowCreateMembers      *bool   `json:"allowCreateMembers,omitempty"`
}

// TeamConfigureResult returns the updated Team Lead status snapshot.
type TeamConfigureResult struct {
	Status StatusSnapshot `json:"status"`
}

// TeamTakeOverParams revokes a Team Lead lease on a member session (or releases
// a project lock on UnlockRoot) so the human regains direct control.
type TeamTakeOverParams struct {
	SessionID  string `json:"sessionId,omitempty"`
	HostID     string `json:"hostId,omitempty"`
	UnlockRoot string `json:"unlockRoot,omitempty"`
	CancelTurn bool   `json:"cancelTurn,omitempty"`
}

// TeamTakeOverResult confirms manual takeover and optionally returns the
// target session's refreshed status snapshot.
type TeamTakeOverResult struct {
	OK     bool            `json:"ok"`
	Status *StatusSnapshot `json:"status,omitempty"`
}

// PendingConfig describes staged next-turn configuration overrides waiting for
// the active turn to finish.
type PendingConfig struct {
	Mode               string `json:"mode,omitempty"`
	Provider           string `json:"provider,omitempty"`
	Model              string `json:"model,omitempty"`
	Orchestrator       *bool  `json:"orchestrator,omitempty"`
	ReasoningEffort    string `json:"reasoningEffort,omitempty"`
	SystemPromptID     string `json:"systemPromptId,omitempty"`
	SystemPromptDetail string `json:"systemPromptDetail,omitempty"`
}

// SessionHandle describes an opened or resumed managed session.
type SessionHandle struct {
	SessionID         string         `json:"sessionId"`
	Root              string         `json:"root"`
	HostID            string         `json:"hostId,omitempty"`
	Mode              string         `json:"mode"`
	Model             string         `json:"model,omitempty"`
	Provider          string         `json:"provider,omitempty"`
	Yolo              bool           `json:"yolo,omitempty"`
	NeedsOnboarding   bool           `json:"needsOnboarding,omitempty"`
	Notice            string         `json:"notice,omitempty"`
	LoadedMemoryFiles []string       `json:"loadedMemoryFiles,omitempty"`
	Status            StatusSnapshot `json:"status"`
	LatestSeq         uint64         `json:"latestSeq"`
	// Created is true when this session/new or session/resume call opened the
	// session in the daemon, and false when it returned a session that was
	// already live. A caller that fails after opening uses it to close only
	// sessions it owns, never one another client is using.
	Created             bool   `json:"created,omitempty"`
	SideQuestion        bool   `json:"sideQuestion,omitempty"`
	ParentSessionID     string `json:"parentSessionId,omitempty"`
	BranchedFromPreview string `json:"branchedFromPreview,omitempty"`
	BranchedDuringTurn  bool   `json:"branchedDuringTurn,omitempty"`
	RunAsUser           string `json:"runAsUser,omitempty"`
	General             bool   `json:"general,omitempty"`
	IsTeamLead          bool   `json:"isTeamLead,omitempty"`
	IsPaused            bool   `json:"isPaused,omitempty"`
	LeasedBySessionID   string `json:"leasedBySessionId,omitempty"`
	TeamMemberName      string `json:"teamMemberName,omitempty"`
	GoogleChatBridged   bool   `json:"googleChatBridged,omitempty"`
}

// SessionAttachParams subscribes the connection to a live session's event
// stream, replaying events strictly after AfterSeq.
type SessionAttachParams struct {
	SessionID string `json:"sessionId"`
	AfterSeq  uint64 `json:"afterSeq,omitempty"`
}

// SessionAttachResult confirms attachment and reports the replay/live cursor.
type SessionAttachResult struct {
	Session        SessionHandle        `json:"session"`
	ReplayedEvents int                  `json:"replayedEvents"`
	ResyncRequired bool                 `json:"resyncRequired,omitempty"`
	Pending        []InteractionPayload `json:"pending,omitempty"`
}

// SessionIDParams identifies a single session for detach, close, snapshot, or
// ops/list.
type SessionIDParams struct {
	SessionID string `json:"sessionId"`
}

// PlanCard carries presentation metadata for a finished plan (EventPlanReady,
// TranscriptEntry role "plan") or a plan review chip (roles "plan_proceed",
// "plan_feedback").
type PlanCard struct {
	Path     string `json:"path"`
	Title    string `json:"title"`
	Summary  string `json:"summary,omitempty"`
	Comments int    `json:"comments,omitempty"`
}

// PlanGetParams requests the Markdown contents of a plan file from the
// session's active plans directory (or legacy/team plan paths).
type PlanGetParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
}

// PlanGetResult returns the rendered plan file content, capped at the daemon's
// read limit (512 KiB).
type PlanGetResult struct {
	Path      string `json:"path"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

// PlanSaveParams overwrites an allowed plan file from the Desktop Plan Viewer
// without opening it through workspace-confined fs/write.
type PlanSaveParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}

// PlanSaveResult confirms a saved plan file and returns its normalized path,
// derived title, and written byte count.
type PlanSaveResult struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Bytes int    `json:"bytes"`
}

// PlanComment is one inline review note attached to a plan/respond call.
type PlanComment struct {
	HeadingTrail string `json:"headingTrail,omitempty"`
	Quote        string `json:"quote,omitempty"`
	Body         string `json:"body"`
	Outdated     bool   `json:"outdated,omitempty"`
}

// PlanRespondParams submits either a "proceed" approval (auto-switching to
// agent mode) or a "feedback" revision request (staying in plan mode).
// When Action is "proceed", optional ProviderID and Model select a
// session-ephemeral execution model for agent mode without mutating settings.
type PlanRespondParams struct {
	SessionID  string        `json:"sessionId"`
	Path       string        `json:"path"`
	Action     string        `json:"action"` // "proceed" | "feedback"
	Comments   []PlanComment `json:"comments,omitempty"`
	ProviderID string        `json:"providerId,omitempty"`
	Model      string        `json:"model,omitempty"`
}

// PlanRespondResult reports the accepted turn and resulting interaction mode.
type PlanRespondResult struct {
	TurnID string `json:"turnId"`
	Mode   string `json:"mode"`
}

// TranscriptTool summarizes a historical tool call in session/snapshot and
// session/history. ResultPreview is bounded so multi-megabyte tool dumps never
// bloat wire frames or client memory; the full output stays in the session file.
type TranscriptTool struct {
	ID            string `json:"id,omitempty"`
	Name          string `json:"name"`
	Summary       string `json:"summary,omitempty"`
	Status        string `json:"status,omitempty"` // "running" | "done" | "error"
	ExitCode      *int   `json:"exitCode,omitempty"`
	ResultPreview string `json:"resultPreview,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
}

// TurnAnchor summarizes one user turn across the entire conversation (even
// when earlier transcript pages have not been fetched yet) to drive the
// Desktop turn-navigation dot rail and sticky prompt bar.
type TurnAnchor struct {
	Turn            int    `json:"turn"`
	MessageID       string `json:"messageId,omitempty"`
	Preview         string `json:"preview"`
	PromptText      string `json:"promptText,omitempty"`
	ImageCount      int    `json:"imageCount,omitempty"`
	TranscriptIndex int    `json:"transcriptIndex"`
	TrackedFiles    int    `json:"trackedFiles,omitempty"`
}

// TranscriptEntry represents one historical message block in session/snapshot
// and session/history. Role is one of "user", "assistant", "tool", "info",
// "plan", "plan_proceed", or "plan_feedback". Plan is populated for the three
// plan roles and Tool for "tool". ImageCount reports attached images without
// shipping their bytes.
type TranscriptEntry struct {
	Role       string          `json:"role"`
	Origin     string          `json:"origin,omitempty"`
	Text       string          `json:"text"`
	Reasoning  string          `json:"reasoning,omitempty"`
	ImageCount int             `json:"imageCount,omitempty"`
	Plan       *PlanCard       `json:"plan,omitempty"`
	Tool       *TranscriptTool `json:"tool,omitempty"`
	Turn       int             `json:"turn,omitempty"`
	MessageID  string          `json:"messageId,omitempty"`
}

// SessionSnapshotParams configures session/snapshot. It is wire-compatible
// with SessionIDParams: omitting Limit returns the default tail page, and
// OmitTranscript skips transcript work for handle/pending refreshes.
type SessionSnapshotParams struct {
	SessionID      string `json:"sessionId"`
	Limit          int    `json:"limit,omitempty"`
	OmitTranscript bool   `json:"omitTranscript,omitempty"`
}

// SessionSnapshotResult returns resynchronization state for a session when a
// client connects fresh or receives resync_required. Transcript holds the
// newest page, covering absolute entries [TranscriptStart, TotalTranscript);
// clients page older entries with session/history. Daemons that predate
// paging leave both counters zero and send the whole transcript.
type SessionSnapshotResult struct {
	Session             SessionHandle        `json:"session"`
	LatestSeq           uint64               `json:"latestSeq"`
	ActiveTurn          string               `json:"activeTurn,omitempty"`
	ActiveTurnStartedAt string               `json:"activeTurnStartedAt,omitempty"`
	Transcript          []TranscriptEntry    `json:"transcript"`
	TranscriptStart     int                  `json:"transcriptStart,omitempty"`
	TotalTranscript     int                  `json:"totalTranscript,omitempty"`
	Turns               []TurnAnchor         `json:"turns,omitempty"`
	Pending             []InteractionPayload `json:"pending,omitempty"`
}

// SessionHistoryParams requests transcript entries strictly before the
// absolute index Before (typically the client's current TranscriptStart).
type SessionHistoryParams struct {
	SessionID string `json:"sessionId"`
	Before    int    `json:"before"`
	Limit     int    `json:"limit,omitempty"`
}

// SessionHistoryResult returns the contiguous slice [Start, End) of Total
// transcript entries. Start == 0 means the client holds the full history.
type SessionHistoryResult struct {
	Entries []TranscriptEntry `json:"entries"`
	Start   int               `json:"start"`
	End     int               `json:"end"`
	Total   int               `json:"total"`
}

// ContentBlock is one multimodal prompt item (text, image, or resource).
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
}

// PromptParams starts a non-blocking turn on SessionID.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Content   []ContentBlock `json:"content"`
	// ClientID optionally identifies the submitting client so peer-echoed
	// scrollback events are not double-rendered by the originator.
	ClientID string `json:"clientId,omitempty"`
	// Origin optionally labels the submitting surface (e.g. "google_chat").
	Origin string `json:"origin,omitempty"`
}

// PromptResult returns immediately once the turn is accepted.
type PromptResult struct {
	TurnID string `json:"turnId"`
}

// CancelParams cancels the active turn (or specific TurnID) on SessionID.
type CancelParams struct {
	SessionID string `json:"sessionId"`
	TurnID    string `json:"turnId,omitempty"`
}

// PauseParams requests a graceful drain-and-park on a Team Lead session.
type PauseParams struct {
	SessionID string `json:"sessionId"`
	TurnID    string `json:"turnId,omitempty"`
	Note      string `json:"note,omitempty"`
}

// PauseResult reports whether the session is draining ("pausing") or already
// parked ("paused").
type PauseResult struct {
	State string `json:"state"`
}

// ResumePausedParams resumes a parked Team Lead session with an optional
// steering note from the user.
type ResumePausedParams struct {
	SessionID string `json:"sessionId"`
	Note      string `json:"note,omitempty"`
	ClientID  string `json:"clientId,omitempty"`
	Origin    string `json:"origin,omitempty"`
}

// AskOption describes one structured choice in an ask_user interaction.
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// InteractionPayload carries a pending confirmation or ask_user prompt.
type InteractionPayload struct {
	InteractionID string      `json:"interactionId"`
	SessionID     string      `json:"sessionId,omitempty"`
	MemberName    string      `json:"memberName,omitempty"`
	Kind          string      `json:"kind"`
	ToolName      string      `json:"toolName,omitempty"`
	ToolCallID    string      `json:"toolCallId,omitempty"`
	Text          string      `json:"text,omitempty"`
	Diff          string      `json:"diff,omitempty"`
	Question      string      `json:"question,omitempty"`
	Options       []AskOption `json:"options,omitempty"`
	Recommended   int         `json:"recommended,omitempty"`
	Deadline      string      `json:"deadline,omitempty"`
	// OneShotOnly hides session-wide approval in clients so escalated
	// unverified shell commands in read-only modes stay single-invocation.
	OneShotOnly bool `json:"oneShotOnly,omitempty"`
}

// AskAnswerPayload carries a user's answer to an ask_user interaction.
type AskAnswerPayload struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// InteractionRespondParams submits a client's answer to a pending interaction.
type InteractionRespondParams struct {
	SessionID     string            `json:"sessionId,omitempty"`
	InteractionID string            `json:"interactionId"`
	Decision      string            `json:"decision,omitempty"`
	Answer        *AskAnswerPayload `json:"answer,omitempty"`
	ClientID      string            `json:"clientId,omitempty"`
}

// InteractionRespondResult acknowledges the winning response.
type InteractionRespondResult struct {
	OK bool `json:"ok"`
}

// OperationDescriptor describes one callable slash operation returned by
// ops/list.
type OperationDescriptor struct {
	Op          string   `json:"op"`
	Path        []string `json:"path"`
	Description string   `json:"description"`
	Args        string   `json:"args,omitempty"`
	Interactive bool     `json:"interactive,omitempty"`
	MidTurn     bool     `json:"midTurn,omitempty"`
	Hidden      bool     `json:"hidden,omitempty"`
}

// OpsListResult is the reply to ops/list.
type OpsListResult struct {
	Operations []OperationDescriptor `json:"operations"`
}

// OpsInvokeParams invokes a slash operation by canonical space/slash path.
type OpsInvokeParams struct {
	SessionID string   `json:"sessionId"`
	Op        string   `json:"op,omitempty"`
	Path      []string `json:"path,omitempty"`
	Args      string   `json:"args,omitempty"`
}

// UpdateSudoInfo describes a `/update install` permission failure on a host
// where interactive `sudo` elevation can retry the update.
type UpdateSudoInfo struct {
	Dir        string `json:"dir"`
	TargetPath string `json:"targetPath"`
	Version    string `json:"version,omitempty"`
	// Remote is true when the operation ran on a remote daemon (brain-remote),
	// so TargetPath refers to the remote host rather than the local machine.
	Remote bool `json:"remote,omitempty"`
}

// OpsInvokeResult returns the synchronous outcome of an operation invocation.
type OpsInvokeResult struct {
	Handled         bool            `json:"handled"`
	Messages        string          `json:"messages,omitempty"`
	OpenDialog      string          `json:"openDialog,omitempty"`
	Quit            bool            `json:"quit,omitempty"`
	TurnID          string          `json:"turnId,omitempty"`
	ThemeName       string          `json:"themeName,omitempty"`
	Clipboard       string          `json:"clipboard,omitempty"`
	Deferred        bool            `json:"deferred,omitempty"`
	UpdateNeedsSudo *UpdateSudoInfo `json:"updateNeedsSudo,omitempty"`
}

// CompleteParams requests slash or @mention completions for Input at Cursor.
type CompleteParams struct {
	SessionID string `json:"sessionId"`
	Input     string `json:"input"`
	Cursor    int    `json:"cursor,omitempty"`
}

// CompleteItem is one completion suggestion.
type CompleteItem struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Insert      string `json:"insert"`
	AppendSpace bool   `json:"appendSpace,omitempty"`
}

// CompleteResult is the reply to complete.
type CompleteResult struct {
	Items       []CompleteItem `json:"items"`
	ReplaceFrom int            `json:"replaceFrom"`
}

// SettingSchemaRow describes one curated setting from settings/schema.
type SettingSchemaRow struct {
	Key          string   `json:"key,omitempty"`
	Label        string   `json:"label"`
	Description  string   `json:"description,omitempty"`
	DefaultValue string   `json:"defaultValue,omitempty"`
	Kind         string   `json:"kind"`
	Choices      []string `json:"choices,omitempty"`
	ReadOnly     bool     `json:"readOnly,omitempty"`
	Surface      string   `json:"surface,omitempty"`
}

// SettingsSchemaResult is the reply to settings/schema.
type SettingsSchemaResult struct {
	Rows []SettingSchemaRow `json:"rows"`
}

// SettingsGetParams requests scoped setting values for Scope ("global" or
// "project").
type SettingsGetParams struct {
	Scope  string `json:"scope"`
	Root   string `json:"root,omitempty"`
	HostID string `json:"hostId,omitempty"`
}

// SettingValueRow pairs schema metadata with current scope values.
type SettingValueRow struct {
	Key          string   `json:"key,omitempty"`
	Label        string   `json:"label"`
	Description  string   `json:"description,omitempty"`
	Kind         string   `json:"kind"`
	Value        string   `json:"value,omitempty"`
	DefaultValue string   `json:"defaultValue,omitempty"`
	MergedValue  string   `json:"mergedValue,omitempty"`
	Inherited    bool     `json:"inherited,omitempty"`
	DefinedHere  bool     `json:"definedHere,omitempty"`
	Choices      []string `json:"choices,omitempty"`
	ReadOnly     bool     `json:"readOnly,omitempty"`
	GlobalOnly   bool     `json:"globalOnly,omitempty"`
	Surface      string   `json:"surface,omitempty"`
	StatusText   string   `json:"statusText,omitempty"`
}

// SettingsGetResult returns the current version and rows for the requested
// scope.
type SettingsGetResult struct {
	Scope            string            `json:"scope"`
	Root             string            `json:"root,omitempty"`
	HostID           string            `json:"hostId,omitempty"`
	Version          uint64            `json:"version"`
	ProjectAvailable bool              `json:"projectAvailable"`
	GlobalDirDisplay string            `json:"globalDirDisplay,omitempty"`
	ProjectDirName   string            `json:"projectDirName,omitempty"`
	Rows             []SettingValueRow `json:"rows"`
}

// SettingsSetParams writes a single setting (or write-only secret) with
// optional optimistic version guard IfVersion.
type SettingsSetParams struct {
	Scope     string `json:"scope"`
	Root      string `json:"root,omitempty"`
	HostID    string `json:"hostId,omitempty"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	IfVersion uint64 `json:"ifVersion,omitempty"`
}

// SettingsClearParams removes a single setting from Scope with optional
// optimistic version guard IfVersion.
type SettingsClearParams struct {
	Scope     string `json:"scope"`
	Root      string `json:"root,omitempty"`
	HostID    string `json:"hostId,omitempty"`
	Key       string `json:"key"`
	IfVersion uint64 `json:"ifVersion,omitempty"`
}

// SettingsWriteResult returns the new version after settings/set or
// settings/clear, plus optional migration notices and restart guidance when a
// global directory override requires re-binding daemon resources.
type SettingsWriteResult struct {
	Version         uint64 `json:"version"`
	Notice          string `json:"notice,omitempty"`
	RestartRequired bool   `json:"restartRequired,omitempty"`
}

// ToolImagePreview describes one image attached to an EventToolResult for live
// Desktop and TUI tool-card rendering.
type ToolImagePreview struct {
	MIMEType string `json:"mimeType"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Bytes    int    `json:"bytes"`
	Path     string `json:"path,omitempty"`
	Data     string `json:"data,omitempty"`
}

// Event is the single sequenced notification payload emitted on NotifyEvent.
type Event struct {
	SessionID string `json:"sessionId,omitempty"`
	Seq       uint64 `json:"seq,omitempty"`
	TurnID    string `json:"turnId,omitempty"`
	Type      string `json:"type"`

	Text           string              `json:"text,omitempty"`
	ToolName       string              `json:"toolName,omitempty"`
	ToolCallID     string              `json:"toolCallId,omitempty"`
	Badge          string              `json:"badge,omitempty"`
	ExitCode       *int                `json:"exitCode,omitempty"`
	IsError        bool                `json:"isError,omitempty"`
	Paused         bool                `json:"paused,omitempty"`
	Diff           string              `json:"diff,omitempty"`
	ScrollbackRole string              `json:"scrollbackRole,omitempty"`
	Origin         string              `json:"origin,omitempty"`
	ClientID       string              `json:"clientId,omitempty"`
	ImageCount     int                 `json:"imageCount,omitempty"`
	Dialog         string              `json:"dialog,omitempty"`
	Status         *StatusSnapshot     `json:"status,omitempty"`
	Interaction    *InteractionPayload `json:"interaction,omitempty"`
	InteractionID  string              `json:"interactionId,omitempty"`
	Decision       string              `json:"decision,omitempty"`
	AnsweredBy     string              `json:"by,omitempty"`
	Scope          string              `json:"scope,omitempty"`
	Root           string              `json:"root,omitempty"`
	SettingsVer    uint64              `json:"settingsVersion,omitempty"`
	ProcID         string              `json:"procId,omitempty"`
	HostID         string              `json:"hostId,omitempty"`
	HostState      string              `json:"hostState,omitempty"`
	Plan           *PlanCard           `json:"plan,omitempty"`
	Paths          []string            `json:"paths,omitempty"`
	GitChanged     bool                `json:"gitChanged,omitempty"`
	Overflow       bool                `json:"overflow,omitempty"`
	ChangesRev     int                 `json:"changesRev,omitempty"`
	PendingFiles   *int                `json:"pendingFiles,omitempty"`
	TermID         string              `json:"termId,omitempty"`
	TermData       []byte              `json:"termData,omitempty"`
	// ToolImagePreview carries metadata and optional bounded base64 preview
	// bytes for an image returned by a multimodal tool invocation.
	ToolImages []ToolImagePreview `json:"images,omitempty"`
	// LSPSessionID, LSPMessage, and LSPReason carry editor language-server
	// relay traffic (EventLSPMessage) and termination (EventLSPExit; Text holds
	// a short human-readable detail).
	LSPSessionID string `json:"lspSessionId,omitempty"`
	LSPMessage   string `json:"lspMessage,omitempty"`
	LSPReason    string `json:"lspReason,omitempty"`
}
