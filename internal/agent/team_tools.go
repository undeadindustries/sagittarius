package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// ErrNoTeamController indicates Team Lead coordination requires the multi-session daemon.
var ErrNoTeamController = errors.New("team-lead mode requires the multi-session daemon (launch Desktop app or run 'sagittarius --attach')")

// TeamWorkspaceGrantInfo describes one project root granted to a Team Lead.
type TeamWorkspaceGrantInfo struct {
	HostID              string `json:"host_id,omitempty"`
	Root                string `json:"root"`
	LockedByTeam        bool   `json:"locked_by_team"`
	ActiveTurnSessionID string `json:"active_turn_session_id,omitempty"`
}

// TeamMemberInfo summarizes one created or adopted Team Member session.
type TeamMemberInfo struct {
	MemberID         string `json:"member_id"`
	Name             string `json:"name"`
	Description      string `json:"description,omitempty"`
	Title            string `json:"title,omitempty"`
	HostID           string `json:"host_id,omitempty"`
	Root             string `json:"root"`
	TeamScratchDir   string `json:"team_scratch_dir,omitempty"`
	Mode             string `json:"mode"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	Orchestrator     bool   `json:"orchestrator"`
	SystemPrompt     string `json:"system_prompt,omitempty"`
	State            string `json:"state"` // "idle", "working", "waiting_question", "waiting_approval", "error"
	PlanApproved     bool   `json:"plan_approved"`
	ApprovedPlanPath string `json:"approved_plan_path,omitempty"`
	PendingApprovals int    `json:"pending_approvals,omitempty"`
	Adopted          bool   `json:"adopted,omitempty"`
	UserConfigured   bool   `json:"user_configured,omitempty"`
	Note             string `json:"note,omitempty"`
}

// DaemonVerifiedTurnFacts records non-spoofable host facts gathered directly by
// the daemon after a Team Member turn completes, preventing self-report
// hallucinations.
type DaemonVerifiedTurnFacts struct {
	MemberID       string   `json:"member_id"`
	MemberName     string   `json:"member_name"`
	WorkspaceRoot  string   `json:"workspace_root"`
	Mode           string   `json:"mode"`
	Provider       string   `json:"provider,omitempty"`
	Model          string   `json:"model,omitempty"`
	ChangedFiles   []string `json:"changed_files"`
	PlanPath       string   `json:"plan_path,omitempty"`
	PlanSHA256     string   `json:"plan_sha256,omitempty"`
	TurnOutcome    string   `json:"turn_outcome"` // "done", "error", "canceled", "question", "waiting_approval", "running"
	TurnError      string   `json:"turn_error,omitempty"`
	ReplySpillPath string   `json:"reply_spill_path,omitempty"`
}

// TeamQuestionPrompt describes an ask_user question raised by a Team Member.
type TeamQuestionPrompt struct {
	InteractionID string   `json:"interaction_id"`
	Question      string   `json:"question"`
	Options       []string `json:"options,omitempty"`
	Recommended   string   `json:"recommended,omitempty"`
}

// TeamStatusResult is the structured payload returned by team_status.
type TeamStatusResult struct {
	TeamID                 string                   `json:"team_id"`
	RequirePlanBeforeEdits bool                     `json:"require_plan_before_edits"`
	AllowCreateMembers     bool                     `json:"allow_create_members"`
	MemberTurnsUsed        int                      `json:"member_turns_used"`
	MaxMemberTurns         int                      `json:"max_member_turns"`
	Grants                 []TeamWorkspaceGrantInfo `json:"grants"`
	Members                []TeamMemberInfo         `json:"members"`
}

// TeamCreateMemberReq configures creation or adoption of a Team Member session.
type TeamCreateMemberReq struct {
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	HostID         string            `json:"host_id,omitempty"`
	WorkspaceRoot  string            `json:"workspace_root,omitempty"`
	AdoptSessionID string            `json:"adopt_session_id,omitempty"`
	Mode           string            `json:"mode,omitempty"`
	Orchestrator   *bool             `json:"orchestrator,omitempty"`
	Provider       string            `json:"provider,omitempty"`
	Model          string            `json:"model,omitempty"`
	ModeRoutes     map[string]string `json:"mode_routes,omitempty"`
	SystemPrompt   string            `json:"system_prompt,omitempty"`
	RoleCharter    string            `json:"role_charter,omitempty"`
}

// TeamConfigureMemberReq updates a leased idle Team Member's mode, plan gate,
// description, system prompt, or model/Orchestrator configuration.
type TeamConfigureMemberReq struct {
	MemberID        string            `json:"member_id"`
	Description     *string           `json:"description,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	ApprovePlanPath string            `json:"approve_plan_path,omitempty"`
	NewTask         bool              `json:"new_task,omitempty"`
	Orchestrator    *bool             `json:"orchestrator,omitempty"`
	Provider        string            `json:"provider,omitempty"`
	Model           string            `json:"model,omitempty"`
	ModeRoutes      map[string]string `json:"mode_routes,omitempty"`
	SystemPrompt    string            `json:"system_prompt,omitempty"`
}

// TeamSendReq dispatches a prompt (or answers a pending ask_user question) on a
// leased Team Member session.
type TeamSendReq struct {
	MemberID      string   `json:"member_id"`
	Prompt        string   `json:"prompt,omitempty"`
	Images        []string `json:"images,omitempty"`
	Wait          bool     `json:"wait"`
	InteractionID string   `json:"interaction_id,omitempty"`
	Answer        string   `json:"answer,omitempty"`
}

// TeamSendResult reports the outcome of a synchronous or asynchronous team_send.
type TeamSendResult struct {
	Status         string                   `json:"status"` // "completed", "running", "question", "waiting_approval", "error", "canceled", "taken_over_by_user"
	TurnID         string                   `json:"turn_id,omitempty"`
	Response       string                   `json:"response,omitempty"`
	Question       *TeamQuestionPrompt      `json:"question,omitempty"`
	DaemonVerified *DaemonVerifiedTurnFacts `json:"daemon_verified,omitempty"`
}

// TeamWaitReq waits for one or more running Team Member turns to reach a
// reporting boundary.
type TeamWaitReq struct {
	MemberIDs      []string `json:"member_ids,omitempty"`
	WaitFor        string   `json:"wait_for,omitempty"` // "any" (default) or "all"
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// TeamWaitItem summarizes one member's state returned by team_wait.
type TeamWaitItem struct {
	MemberID       string                   `json:"member_id"`
	MemberName     string                   `json:"member_name"`
	Status         string                   `json:"status"`
	Response       string                   `json:"response,omitempty"`
	Question       *TeamQuestionPrompt      `json:"question,omitempty"`
	DaemonVerified *DaemonVerifiedTurnFacts `json:"daemon_verified,omitempty"`
	ElapsedSeconds int                      `json:"elapsed_seconds,omitempty"`
}

// TeamWaitResult aggregates outcomes returned by team_wait.
type TeamWaitResult struct {
	TimedOut bool           `json:"timed_out"`
	Items    []TeamWaitItem `json:"items"`
}

// TeamReleaseMemberReq releases a member lease or stops its active turn.
type TeamReleaseMemberReq struct {
	MemberID string `json:"member_id"` // specific session/name or "all"
	StopOnly bool   `json:"stop_only,omitempty"`
}

// TeamController coordinates daemon-managed Team Member sessions on behalf of a
// Team Lead runner without coupling internal/agent to internal/daemon.
type TeamController interface {
	EnsureInitialized(ctx context.Context) error
	DeactivateLead(ctx context.Context) error
	DetachForSessionSwitch()
	ReloadAfterSessionSwitch(ctx context.Context) error
	IsLeasedMember() bool
	IsLeadBusyForMember() bool
	LeasedByTitle() string
	TakeOver(ctx context.Context, cancelTurn bool) error
	GrantWorkspace(ctx context.Context, hostID, root string) error
	RevokeWorkspace(ctx context.Context, hostID, root string) error
	AttachExistingSession(ctx context.Context, memberSessionID, roleName, description string) (TeamMemberInfo, error)
	SetRequirePlanBeforeEdits(ctx context.Context, require bool) error
	SetAllowCreateMembers(ctx context.Context, allow bool) error
	TeamRosterPrompt() (roster string, allowCreate bool, ok bool)
	Status(ctx context.Context) (TeamStatusResult, error)
	CreateMember(ctx context.Context, req TeamCreateMemberReq) (TeamMemberInfo, error)
	ConfigureMember(ctx context.Context, req TeamConfigureMemberReq) (TeamMemberInfo, error)
	Send(ctx context.Context, req TeamSendReq) (TeamSendResult, error)
	Wait(ctx context.Context, req TeamWaitReq) (TeamWaitResult, error)
	ReleaseMember(ctx context.Context, req TeamReleaseMemberReq) error
	ReadGrantedFile(ctx context.Context, hostID, workspaceRoot, relPath string) (string, []provider.InlineData, error)
}

func registerTeamTools(r *Runner, registry *tools.Registry) {
	if r == nil || registry == nil || r.isSubagent() || r.TeamController() == nil {
		return
	}
	registry.Register(&teamStatusTool{runner: r})
	registry.Register(&teamCreateMemberTool{runner: r})
	registry.Register(&teamConfigureMemberTool{runner: r})
	registry.Register(&teamSendTool{runner: r})
	registry.Register(&teamWaitTool{runner: r})
	registry.Register(&teamReleaseMemberTool{runner: r})
}

func toMapViaJSON(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal team result: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("unmarshal team result: %w", err)
	}
	return out, nil
}

// containsVerifiedTeamMemberWrite inspects tool responses for non-empty
// daemon_verified.changed_files from team_send or team_wait so /goal resets its
// stall counter only when delegated members actually modify workspace files.
func containsVerifiedTeamMemberWrite(responses []provider.FunctionResponse) bool {
	for _, fr := range responses {
		if fr.Response == nil {
			continue
		}
		switch fr.Name {
		case tools.TeamSendToolName:
			if hasVerifiedChangedFiles(fr.Response["daemon_verified"]) {
				return true
			}
		case tools.TeamWaitToolName:
			items, ok := fr.Response["items"].([]any)
			if !ok {
				continue
			}
			for _, raw := range items {
				itemMap, ok := raw.(map[string]any)
				if ok && hasVerifiedChangedFiles(itemMap["daemon_verified"]) {
					return true
				}
			}
		}
	}
	return false
}

func hasVerifiedChangedFiles(raw any) bool {
	dv, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	switch files := dv["changed_files"].(type) {
	case []any:
		return len(files) > 0
	case []string:
		return len(files) > 0
	default:
		return false
	}
}

type teamStatusTool struct{ runner *Runner }

func (t *teamStatusTool) Name() string               { return tools.TeamStatusToolName }
func (t *teamStatusTool) ReadOnlyHint() bool         { return true }
func (t *teamStatusTool) RequiresConfirmation() bool { return false }
func (t *teamStatusTool) Description() string {
	return "Inspect the Team Lead's granted projects, active project locks, leased Team Members (with modes, models, Orchestrator routing, and plan-approval state), and remaining member-turn budget."
}
func (t *teamStatusTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}
}
func (t *teamStatusTool) Execute(ctx context.Context, _ map[string]any) (map[string]any, error) {
	tc := t.runner.TeamController()
	if tc == nil {
		return nil, ErrNoTeamController
	}
	res, err := tc.Status(ctx)
	if err != nil {
		return nil, err
	}
	return toMapViaJSON(res)
}

type teamCreateMemberTool struct{ runner *Runner }

func (t *teamCreateMemberTool) Name() string               { return tools.TeamCreateMemberToolName }
func (t *teamCreateMemberTool) RequiresConfirmation() bool { return false }
func (t *teamCreateMemberTool) Description() string {
	return "Create a new specialist Team Member chat session inside a user-granted project (or adopt an existing idle chat via adopt_session_id), configure its initial mode (ask, plan, or agent) and per-chat model/Orchestrator routing, initialize .sagittarius/team/<team-id>/<name>/, and acquire an exclusive Team Lead lease."
}
func (t *teamCreateMemberTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{
					"type":        "string",
					"description": "Short role slug for this specialist (e.g. 'creative-director', 'luau-coder', 'blender-artist', 'qa-verifier').",
				},
				"description": map[string]any{
					"type":        "string",
					"description": "Brief 1-2 sentence summary of what this Team Member owns and specializes in (shown in Active Team Roster).",
				},
				"workspace_root": map[string]any{
					"type":        "string",
					"description": "Granted workspace root path. Omit to use the Team Lead's own workspace when granted.",
				},
				"host_id": map[string]any{
					"type":        "string",
					"description": "Optional SSH host ID when targeting a granted remote workspace.",
				},
				"adopt_session_id": map[string]any{
					"type":        "string",
					"description": "Optional existing idle session ID in a granted workspace to adopt instead of creating a fresh chat.",
				},
				"mode": map[string]any{
					"type":        "string",
					"enum":        []string{"ask", "plan", "agent", "debug"},
					"description": "Initial interaction mode (defaults to 'plan' when require_plan_before_edits is enabled; use 'ask' for pure researchers/critics).",
				},
				"orchestrator": map[string]any{
					"type":        "boolean",
					"description": "Optional per-chat Orchestrator multi-model auto-routing toggle for this member.",
				},
				"provider": map[string]any{
					"type":        "string",
					"description": "Optional provider ID pin for this member chat.",
				},
				"model": map[string]any{
					"type":        "string",
					"description": "Optional model ID pin for this member chat.",
				},
				"mode_routes": map[string]any{
					"type":        "object",
					"description": "Optional per-mode model overrides for this member chat, mapping mode ('ask', 'plan', 'agent', 'debug') to '<provider>/<model>' or '<model>'.",
				},
				"system_prompt": map[string]any{
					"type":        "string",
					"description": "Optional per-chat system prompt preset ID ('programmer', 'sysadmin', 'creative-assistant', 'personal-assistant') or saved custom prompt name.",
				},
				"role_charter": map[string]any{
					"type":        "string",
					"description": "Optional role responsibilities and constraints written to .sagittarius/team/<team-id>/<name>/charter.md.",
				},
			},
			"required": []string{"name"},
		},
	}
}
func (t *teamCreateMemberTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	tc := t.runner.TeamController()
	if tc == nil {
		return nil, ErrNoTeamController
	}
	req := TeamCreateMemberReq{
		Name:           stringFromMap(args, "name"),
		Description:    stringFromMap(args, "description"),
		HostID:         stringFromMap(args, "host_id"),
		WorkspaceRoot:  stringFromMap(args, "workspace_root"),
		AdoptSessionID: stringFromMap(args, "adopt_session_id"),
		Mode:           stringFromMap(args, "mode"),
		Orchestrator:   boolPtrFromMap(args, "orchestrator"),
		Provider:       stringFromMap(args, "provider"),
		Model:          stringFromMap(args, "model"),
		ModeRoutes:     stringMapFromMap(args, "mode_routes"),
		SystemPrompt:   stringFromMap(args, "system_prompt"),
		RoleCharter:    stringFromMap(args, "role_charter"),
	}
	info, err := tc.CreateMember(ctx, req)
	if err != nil {
		return nil, err
	}
	return toMapViaJSON(info)
}

type teamConfigureMemberTool struct{ runner *Runner }

func (t *teamConfigureMemberTool) Name() string               { return tools.TeamConfigureMemberToolName }
func (t *teamConfigureMemberTool) RequiresConfirmation() bool { return false }
func (t *teamConfigureMemberTool) Description() string {
	return "Switch a leased Team Member's mode ('ask', 'plan', 'agent', 'debug'), approve its plan file to unlock 'agent' mode when require_plan_before_edits is enabled, reset plan approval for a new task, or update per-chat Orchestrator/model routing on Team-Lead-created members. On user-attached or user-configured members, model, orchestrator, mode_routes, and system_prompt are managed by the user and ignored."
}
func (t *teamConfigureMemberTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"member_id": map[string]any{
					"type":        "string",
					"description": "Team Member session ID or role name.",
				},
				"description": map[string]any{
					"type":        "string",
					"description": "Optional updated 1-2 sentence role description for this member.",
				},
				"mode": map[string]any{
					"type":        "string",
					"enum":        []string{"ask", "plan", "agent", "debug"},
					"description": "Target interaction mode for the member.",
				},
				"approve_plan_path": map[string]any{
					"type":        "string",
					"description": "Path to the reviewed plan file (in the member's active plans directory, <projectDir>/team/, or legacy docs/plans/) being approved when switching mode to 'agent' or 'debug'.",
				},
				"new_task": map[string]any{
					"type":        "boolean",
					"description": "When true, resets prior plan approval so the next coding milestone requires a fresh plan.",
				},
				"orchestrator": map[string]any{
					"type":        "boolean",
					"description": "Optional per-chat Orchestrator toggle.",
				},
				"provider": map[string]any{
					"type":        "string",
					"description": "Optional provider ID pin.",
				},
				"model": map[string]any{
					"type":        "string",
					"description": "Optional model ID pin.",
				},
				"mode_routes": map[string]any{
					"type":        "object",
					"description": "Optional map of mode ('ask', 'plan', 'agent', 'debug') to '<provider>/<model>' or '<model>'.",
				},
				"system_prompt": map[string]any{
					"type":        "string",
					"description": "Optional per-chat system prompt preset ID or saved custom prompt name.",
				},
			},
			"required": []string{"member_id"},
		},
	}
}
func (t *teamConfigureMemberTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	tc := t.runner.TeamController()
	if tc == nil {
		return nil, ErrNoTeamController
	}
	var descPtr *string
	if rawDesc, exists := args["description"]; exists {
		if s, ok := rawDesc.(string); ok {
			descPtr = &s
		}
	}
	req := TeamConfigureMemberReq{
		MemberID:        stringFromMap(args, "member_id"),
		Description:     descPtr,
		Mode:            stringFromMap(args, "mode"),
		ApprovePlanPath: stringFromMap(args, "approve_plan_path"),
		NewTask:         boolValFromMap(args, "new_task"),
		Orchestrator:    boolPtrFromMap(args, "orchestrator"),
		Provider:        stringFromMap(args, "provider"),
		Model:           stringFromMap(args, "model"),
		ModeRoutes:      stringMapFromMap(args, "mode_routes"),
		SystemPrompt:    stringFromMap(args, "system_prompt"),
	}
	info, err := tc.ConfigureMember(ctx, req)
	if err != nil {
		return nil, err
	}
	return toMapViaJSON(info)
}

type teamSendTool struct{ runner *Runner }

func (t *teamSendTool) Name() string               { return tools.TeamSendToolName }
func (t *teamSendTool) RequiresConfirmation() bool { return false }
func (t *teamSendTool) Description() string {
	return "Send instructions to a leased Team Member session (or answer a member's pending ask_user question via interaction_id + answer). Defaults to wait=true (blocks until the member finishes its turn or asks a question, returning its response plus daemon_verified changed_files). Set wait=false only when dispatching concurrent turns across distinct projects, then synchronize with team_wait."
}
func (t *teamSendTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"member_id": map[string]any{
					"type":        "string",
					"description": "Team Member session ID or role name.",
				},
				"prompt": map[string]any{
					"type":        "string",
					"description": "Self-contained instructions for this turn, referencing any active plans or <projectDir>/team/ handoff files.",
				},
				"images": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional workspace-relative image paths on the member's project to attach inline for visual inspection.",
				},
				"wait": map[string]any{
					"type":        "boolean",
					"description": "Wait for the member turn to finish (default true). Set false to run asynchronously and collect via team_wait.",
				},
				"interaction_id": map[string]any{
					"type":        "string",
					"description": "Interaction ID when answering a pending question returned with status='question'.",
				},
				"answer": map[string]any{
					"type":        "string",
					"description": "Answer text when replying to a member's ask_user question.",
				},
			},
			"required": []string{"member_id"},
		},
	}
}
func (t *teamSendTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	tc := t.runner.TeamController()
	if tc == nil {
		return nil, ErrNoTeamController
	}
	wait := true
	if wp := boolPtrFromMap(args, "wait"); wp != nil {
		wait = *wp
	}
	req := TeamSendReq{
		MemberID:      stringFromMap(args, "member_id"),
		Prompt:        stringFromMap(args, "prompt"),
		Images:        stringSliceFromMap(args, "images"),
		Wait:          wait,
		InteractionID: stringFromMap(args, "interaction_id"),
		Answer:        stringFromMap(args, "answer"),
	}
	res, err := tc.Send(ctx, req)
	if err != nil {
		return nil, err
	}
	return toMapViaJSON(res)
}

type teamWaitTool struct{ runner *Runner }

func (t *teamWaitTool) Name() string               { return tools.TeamWaitToolName }
func (t *teamWaitTool) RequiresConfirmation() bool { return false }
func (t *teamWaitTool) Description() string {
	return "Wait for running Team Member turns (started with wait=false or parked on human approval) to finish, ask a question, or reach timeout_seconds. Never kills healthy running members on timeout."
}
func (t *teamWaitTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"member_ids": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Optional list of member IDs or names to wait on (omit for all active members).",
				},
				"wait_for": map[string]any{
					"type":        "string",
					"enum":        []string{"any", "all"},
					"description": "Return when 'any' member completes/questions (default) or wait for 'all'.",
				},
				"timeout_seconds": map[string]any{
					"type":        "integer",
					"description": "Bounded wait window in seconds (default 600, max 1800).",
				},
			},
		},
	}
}
func (t *teamWaitTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	tc := t.runner.TeamController()
	if tc == nil {
		return nil, ErrNoTeamController
	}
	req := TeamWaitReq{
		MemberIDs:      stringSliceFromMap(args, "member_ids"),
		WaitFor:        stringFromMap(args, "wait_for"),
		TimeoutSeconds: intFromMap(args, "timeout_seconds"),
	}
	res, err := tc.Wait(ctx, req)
	if err != nil {
		return nil, err
	}
	return toMapViaJSON(res)
}

type teamReleaseMemberTool struct{ runner *Runner }

func (t *teamReleaseMemberTool) Name() string               { return tools.TeamReleaseMemberToolName }
func (t *teamReleaseMemberTool) RequiresConfirmation() bool { return false }
func (t *teamReleaseMemberTool) Description() string {
	return "Release the Team Lead lease on a Team Member chat (or 'all' members) so the user regains manual chat control and project write locks release, or set stop_only=true to cancel an in-flight member turn while keeping the lease."
}
func (t *teamReleaseMemberTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"member_id": map[string]any{
					"type":        "string",
					"description": "Team Member session ID, role name, or 'all'.",
				},
				"stop_only": map[string]any{
					"type":        "boolean",
					"description": "When true, stops the member's active turn without releasing the lease.",
				},
			},
			"required": []string{"member_id"},
		},
	}
}
func (t *teamReleaseMemberTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	tc := t.runner.TeamController()
	if tc == nil {
		return nil, ErrNoTeamController
	}
	req := TeamReleaseMemberReq{
		MemberID: stringFromMap(args, "member_id"),
		StopOnly: boolValFromMap(args, "stop_only"),
	}
	if err := tc.ReleaseMember(ctx, req); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "member_id": req.MemberID, "stop_only": req.StopOnly}, nil
}

// teamEvaluatorReadFileTool gives the ModeAsk /goal Evaluator read-only file
// and screenshot inspection across all projects granted to a Team Lead session.
type teamEvaluatorReadFileTool struct {
	tc TeamController
}

const teamReadGrantedFileToolName = "mcp_team_read_granted_file"

func (t *teamEvaluatorReadFileTool) Name() string               { return teamReadGrantedFileToolName }
func (t *teamEvaluatorReadFileTool) ReadOnlyHint() bool         { return true }
func (t *teamEvaluatorReadFileTool) RequiresConfirmation() bool { return false }
func (t *teamEvaluatorReadFileTool) Description() string {
	return "Read a text file or inspect an image (.png, .jpg, .webp, .gif) inside any project workspace granted to the Team Lead."
}
func (t *teamEvaluatorReadFileTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_root": map[string]any{
					"type":        "string",
					"description": "Granted workspace root path.",
				},
				"host_id": map[string]any{
					"type":        "string",
					"description": "Optional SSH host ID for remote workspaces.",
				},
				"file_path": map[string]any{
					"type":        "string",
					"description": "Workspace-relative file path to inspect.",
				},
			},
			"required": []string{"workspace_root", "file_path"},
		},
	}
}
func (t *teamEvaluatorReadFileTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	res, err := t.ExecuteMultimodal(ctx, args)
	if err != nil {
		return nil, err
	}
	return res.Data, nil
}
func (t *teamEvaluatorReadFileTool) ExecuteMultimodal(ctx context.Context, args map[string]any) (tools.ToolResult, error) {
	if t.tc == nil {
		return tools.ToolResult{}, ErrNoTeamController
	}
	text, imgs, err := t.tc.ReadGrantedFile(
		ctx,
		stringFromMap(args, "host_id"),
		stringFromMap(args, "workspace_root"),
		stringFromMap(args, "file_path"),
	)
	if err != nil {
		return tools.ToolResult{}, err
	}
	return tools.ToolResult{
		Data:   map[string]any{"content": text},
		Images: imgs,
	}, nil
}

type teamEvaluatorStatusTool struct {
	tc TeamController
}

const teamReadStatusToolName = "mcp_team_status"

func (t *teamEvaluatorStatusTool) Name() string               { return teamReadStatusToolName }
func (t *teamEvaluatorStatusTool) ReadOnlyHint() bool         { return true }
func (t *teamEvaluatorStatusTool) RequiresConfirmation() bool { return false }
func (t *teamEvaluatorStatusTool) Description() string {
	return "Read the Team Lead's current granted projects, member statuses, and approved plan paths."
}
func (t *teamEvaluatorStatusTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}
}
func (t *teamEvaluatorStatusTool) Execute(ctx context.Context, _ map[string]any) (map[string]any, error) {
	if t.tc == nil {
		return nil, ErrNoTeamController
	}
	res, err := t.tc.Status(ctx)
	if err != nil {
		return nil, err
	}
	return toMapViaJSON(res)
}

func stringFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func boolPtrFromMap(m map[string]any, key string) *bool {
	if m == nil {
		return nil
	}
	v, ok := m[key].(bool)
	if !ok {
		return nil
	}
	return &v
}

func boolValFromMap(m map[string]any, key string) bool {
	if b := boolPtrFromMap(m, key); b != nil {
		return *b
	}
	return false
}

func intFromMap(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return 0
	}
}

func stringSliceFromMap(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	switch raw := m[key].(type) {
	case []string:
		out := make([]string, 0, len(raw))
		for _, s := range raw {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(raw))
		for _, elem := range raw {
			if s, ok := elem.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func stringMapFromMap(m map[string]any, key string) map[string]string {
	if m == nil {
		return nil
	}
	raw, ok := m[key].(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok && strings.TrimSpace(k) != "" && strings.TrimSpace(s) != "" {
			out[strings.TrimSpace(k)] = strings.TrimSpace(s)
		}
	}
	return out
}
