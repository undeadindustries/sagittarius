package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	defaultTeamWaitTimeoutSeconds = 600
	maxTeamWaitTimeoutSeconds     = 1800
	maxTeamReplyInlineBytes       = 32 * 1024
	minApprovedPlanBytes          = 32
	maxTeamEvalReadBytes          = 512 * 1024
	maxMemberDescriptionRunes     = 240
)

var memberSlugCleanupRe = regexp.MustCompile(`[^a-z0-9_-]+`)

func sanitizeMemberSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "-")
	s = memberSlugCleanupRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if len(s) > 32 {
		s = strings.Trim(s[:32], "-_")
	}
	if s == "" {
		return "member"
	}
	return s
}

func sanitizeMemberDescription(raw, fallbackCharter string) string {
	s := strings.TrimSpace(raw)
	if s == "" && fallbackCharter != "" {
		for line := range strings.SplitSeq(fallbackCharter, "\n") {
			trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#-* "))
			if trimmed != "" {
				s = trimmed
				break
			}
		}
	}
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxMemberDescriptionRunes {
		runes := []rune(s)
		s = strings.TrimSpace(string(runes[:maxMemberDescriptionRunes]))
	}
	return s
}

type teamGrant struct {
	hostID string
	root   string
	wsKey  string
}

type memberTurnRecord struct {
	turnID        string
	gen           uint64
	startedAt     time.Time
	startHistLen  int
	startSnapTurn int
	running       bool
	// dispatched is set (under tc.mu) once a Team Lead turn holds the project
	// gate and is about to claim the member session via StartTeamPrompt. A
	// wait=false send that is still queued behind a human-initiated turn is
	// running but not dispatched, so the human keeps Stop/ask_user control of
	// their own turn and lead cancellation never touches it.
	dispatched   bool
	reported     bool
	outcome      string
	response     string
	turnErr      string
	spillPath    string
	changedFiles []string
	mode         string
	provider     string
	model        string
	planPath     string
	planSHA256   string
	question     *agent.TeamQuestionPrompt
	activeAskID  string
}

type memberLease struct {
	leadID              string
	memberID            string // live handle ID (keys ts.members and tc.leasedBy)
	recordID            string // durable on-disk JSONL session ID (persisted in TeamSnapshot)
	name                string
	description         string
	wsKey               string
	hostID              string
	root                string
	teamScratchRel      string
	leaseGen            uint64
	planApproved        bool
	approvedPlanPath    string
	approvedPlanSHA256  string
	adopted             bool
	userConfigured      bool
	pendingConfirmCount int
	mirroredConfirms    map[string]struct{}
	activeTurn          *memberTurnRecord
	queuedCancel        context.CancelFunc
	savedQuestion       *session.TeamQuestionSnapshot
}

const teamMemberRestoreTimeout = 15 * time.Second

func memberRecordID(ms *managedSession, fallback string) string {
	if ms != nil {
		if rid := strings.TrimSpace(ms.recordID()); rid != "" {
			return rid
		}
		if id := strings.TrimSpace(ms.id); id != "" {
			return id
		}
	}
	return strings.TrimSpace(fallback)
}

func (m *memberLease) drainMirroredConfirmsLocked() []string {
	if m == nil || len(m.mirroredConfirms) == 0 {
		if m != nil {
			m.pendingConfirmCount = 0
		}
		return nil
	}
	out := make([]string, 0, len(m.mirroredConfirms))
	for id := range m.mirroredConfirms {
		out = append(out, id)
	}
	m.mirroredConfirms = nil
	m.pendingConfirmCount = 0
	sort.Strings(out)
	return out
}

func (m *memberLease) cancelQueuedLocked() {
	if m.queuedCancel != nil {
		m.queuedCancel()
		m.queuedCancel = nil
	}
}

// claimedTeamTurn reports whether r is a running Team Lead turn that has been
// dispatched to its member session, as opposed to a queued wait=false send or
// a finished record. Only claimed turns may be cancelled on the lead's behalf
// or gate the human's Stop / ask_user controls.
func (r *memberTurnRecord) claimedTeamTurn() bool {
	return r != nil && r.running && r.dispatched
}

// teamTurnCancel identifies a dispatched Team Lead turn to cancel on a member.
// turnID is empty only in the short window between dispatch and
// StartTeamPrompt returning; the held project gate keeps human turns out of
// that window, so an empty-ID cancel can only hit the Team turn.
type teamTurnCancel struct {
	memberID string
	turnID   string
}

// claimedTeamTurnCancelLocked returns the cancel target for m's dispatched
// Team Lead turn, if any. Callers must hold tc.mu.
func claimedTeamTurnCancelLocked(memberID string, m *memberLease) (teamTurnCancel, bool) {
	if m == nil || !m.activeTurn.claimedTeamTurn() {
		return teamTurnCancel{}, false
	}
	return teamTurnCancel{memberID: memberID, turnID: m.activeTurn.turnID}, true
}

// cancelClaimedTeamTurns cancels each dispatched Team Lead turn by ID so a
// human-initiated turn that started later on the same member is never hit.
func (tc *teamCoordinator) cancelClaimedTeamTurns(targets []teamTurnCancel) {
	for _, t := range targets {
		if ms, err := tc.srv.lookupSession(t.memberID); err == nil {
			ms.CancelTurn(t.turnID)
		}
	}
}

type teamState struct {
	teamID                 string
	leadID                 string
	active                 bool
	requirePlanBeforeEdits bool
	allowCreateMembers     bool
	memberTurnsUsed        int
	maxMemberTurns         int
	grants                 map[string]teamGrant
	members                map[string]*memberLease // keyed by memberSessionID
	savedMemberMeta        map[string]session.TeamMemberSnapshot
	pendingRestoreIDs      []string
	pausing                bool
	pauseNote              string
	pauseSnap              *session.TeamPauseSnapshot
	pendingResults         []session.TeamPendingResultSnapshot
	drainCancel            context.CancelFunc
	notifyCh               chan struct{}
}

func (ts *teamState) broadcastLocked() {
	if ts.notifyCh != nil {
		close(ts.notifyCh)
	}
	ts.notifyCh = make(chan struct{})
}

// teamCoordinator supervises Team Lead grants, member session leases, project
// write locks, and serialized per-workspace turn gates across daemon sessions.
//
// Lock ordering invariant: mu is a pure leaf mutex. Never acquire managedSession.opMu,
// Server.mu, or perform disk/network I/O while holding mu.
type teamCoordinator struct {
	srv    *Server
	bootID string

	mu               sync.Mutex
	genSeq           uint64
	teams            map[string]*teamState   // leadSessionID -> *teamState
	leasedBy         map[string]*memberLease // memberSessionID -> *memberLease
	projectLocks     map[string]string       // wsKey -> leadSessionID
	projectTurnGates map[string]chan struct{}
	projectActiveSID map[string]string // wsKey -> active turn memberSessionID
}

func newTeamCoordinator(srv *Server) *teamCoordinator {
	return &teamCoordinator{
		srv:              srv,
		bootID:           newDaemonBootID(),
		teams:            make(map[string]*teamState),
		leasedBy:         make(map[string]*memberLease),
		projectLocks:     make(map[string]string),
		projectTurnGates: make(map[string]chan struct{}),
		projectActiveSID: make(map[string]string),
	}
}

type sessionTeamController struct {
	srv *Server
	mu  sync.RWMutex
	ms  *managedSession
}

func (c *sessionTeamController) bind(ms *managedSession) {
	c.mu.Lock()
	c.ms = ms
	c.mu.Unlock()
}

func (c *sessionTeamController) session() *managedSession {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ms
}

func (c *sessionTeamController) EnsureInitialized(ctx context.Context) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	return c.srv.team.EnsureLeadInitialized(ctx, ms)
}

func (c *sessionTeamController) DeactivateLead(ctx context.Context) error {
	ms := c.session()
	if ms == nil {
		return nil
	}
	return c.srv.team.DeactivateLead(ctx, ms)
}

func (c *sessionTeamController) DetachForSessionSwitch() {
	ms := c.session()
	if ms == nil {
		return
	}
	c.srv.team.OnSessionClosing(ms.id)
}

func (c *sessionTeamController) ReloadAfterSessionSwitch(ctx context.Context) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	if err := c.srv.team.EnsureLeadInitialized(ctx, ms); err != nil {
		return err
	}
	c.srv.team.RestorePersistedMembers(ctx, ms)
	return nil
}

func (c *sessionTeamController) IsLeasedMember() bool {
	ms := c.session()
	return ms != nil && c.srv.team.IsLeased(ms.id)
}

func (c *sessionTeamController) IsLeadBusyForMember() bool {
	ms := c.session()
	return ms != nil && c.srv.team.IsLeadBusyForMember(ms.id)
}

func (c *sessionTeamController) LeasedByTitle() string {
	ms := c.session()
	if ms == nil {
		return ""
	}
	return c.srv.team.LeasedByTitle(ms.id)
}

func (c *sessionTeamController) TakeOver(ctx context.Context, cancelTurn bool) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	_, err := c.srv.team.TakeOver(ctx, protocol.TeamTakeOverParams{
		SessionID:  ms.id,
		CancelTurn: cancelTurn,
	})
	return err
}

func (c *sessionTeamController) GrantWorkspace(ctx context.Context, hostID, root string) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	return c.srv.team.GrantWorkspace(ctx, ms, hostID, root)
}

func (c *sessionTeamController) RevokeWorkspace(_ context.Context, hostID, root string) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	return c.srv.team.RevokeWorkspace(ms, hostID, root)
}

func (c *sessionTeamController) AttachExistingSession(ctx context.Context, memberSessionID, roleName, description string) (agent.TeamMemberInfo, error) {
	ms := c.session()
	if ms == nil {
		return agent.TeamMemberInfo{}, agent.ErrNoTeamController
	}
	return c.srv.team.createOrAttachMember(ctx, ms, agent.TeamCreateMemberReq{
		Name:           roleName,
		Description:    description,
		AdoptSessionID: memberSessionID,
	}, true)
}

func (c *sessionTeamController) SetRequirePlanBeforeEdits(_ context.Context, require bool) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	return c.srv.team.SetRequirePlanBeforeEdits(ms, require)
}

func (c *sessionTeamController) SetAllowCreateMembers(_ context.Context, allow bool) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	return c.srv.team.SetAllowCreateMembers(ms, allow)
}

func (c *sessionTeamController) TeamRosterPrompt() (string, bool, bool) {
	ms := c.session()
	if ms == nil {
		return "", false, false
	}
	return c.srv.team.TeamRosterPrompt(ms.id)
}

func (c *sessionTeamController) Status(_ context.Context) (agent.TeamStatusResult, error) {
	ms := c.session()
	if ms == nil {
		return agent.TeamStatusResult{}, agent.ErrNoTeamController
	}
	return c.srv.team.ToolStatus(ms)
}

func (c *sessionTeamController) CreateMember(ctx context.Context, req agent.TeamCreateMemberReq) (agent.TeamMemberInfo, error) {
	ms := c.session()
	if ms == nil {
		return agent.TeamMemberInfo{}, agent.ErrNoTeamController
	}
	return c.srv.team.CreateMember(ctx, ms, req)
}

func (c *sessionTeamController) ConfigureMember(ctx context.Context, req agent.TeamConfigureMemberReq) (agent.TeamMemberInfo, error) {
	ms := c.session()
	if ms == nil {
		return agent.TeamMemberInfo{}, agent.ErrNoTeamController
	}
	return c.srv.team.ConfigureMember(ctx, ms, req)
}

func (c *sessionTeamController) Send(ctx context.Context, req agent.TeamSendReq) (agent.TeamSendResult, error) {
	ms := c.session()
	if ms == nil {
		return agent.TeamSendResult{}, agent.ErrNoTeamController
	}
	return c.srv.team.Send(ctx, ms, req)
}

func (c *sessionTeamController) Wait(ctx context.Context, req agent.TeamWaitReq) (agent.TeamWaitResult, error) {
	ms := c.session()
	if ms == nil {
		return agent.TeamWaitResult{}, agent.ErrNoTeamController
	}
	return c.srv.team.Wait(ctx, ms, req)
}

func (c *sessionTeamController) ReleaseMember(ctx context.Context, req agent.TeamReleaseMemberReq) error {
	ms := c.session()
	if ms == nil {
		return agent.ErrNoTeamController
	}
	return c.srv.team.ReleaseMember(ctx, ms, req)
}

func (c *sessionTeamController) ReadGrantedFile(ctx context.Context, hostID, workspaceRoot, relPath string) (string, []provider.InlineData, error) {
	ms := c.session()
	if ms == nil {
		return "", nil, agent.ErrNoTeamController
	}
	return c.srv.team.ReadGrantedFile(ctx, ms, hostID, workspaceRoot, relPath)
}

// HasActiveLeases reports whether any Team Member lease is currently active.
// Used by the daemon idle-exit watchdog so an active Team Lead session is not
// torn down while coordinating members.
func (tc *teamCoordinator) HasActiveLeases() bool {
	if tc == nil {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return len(tc.leasedBy) > 0
}

// IsPinned reports whether sessionID is either leased by a Team Lead or is a
// Team Lead with active leased members, preventing temporary-orphan reaping.
func (tc *teamCoordinator) IsPinned(sessionID string) bool {
	if tc == nil || sessionID == "" {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if _, leased := tc.leasedBy[sessionID]; leased {
		return true
	}
	if team, ok := tc.teams[sessionID]; ok && len(team.members) > 0 {
		return true
	}
	return false
}

// IsLeased reports whether sessionID is currently leased as a Team Member.
func (tc *teamCoordinator) IsLeased(sessionID string) bool {
	if tc == nil || sessionID == "" {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	_, ok := tc.leasedBy[sessionID]
	return ok
}

// IsLeadBusy reports whether leadID is actively working: either the Team Lead
// itself has an active turn, it is draining toward a Pause boundary, or any of
// its leased Team Members has a Team-Lead-dispatched turn running or queued.
// Never holds tc.mu while inspecting managedSession state.
func (tc *teamCoordinator) IsLeadBusy(leadID string) bool {
	if tc == nil || leadID == "" {
		return false
	}
	tc.mu.Lock()
	ts := tc.teams[leadID]
	if ts == nil || !ts.active {
		tc.mu.Unlock()
		return false
	}
	if ts.pausing || hasInFlightMembersLocked(ts) {
		tc.mu.Unlock()
		return true
	}
	// Also treat a member waiting on an ask_user question during a Team Lead
	// turn as Team Lead busy (activeTurn.running is true).
	for _, m := range ts.members {
		if m.activeTurn != nil && m.activeTurn.running {
			tc.mu.Unlock()
			return true
		}
	}
	tc.mu.Unlock()

	if leadMS, err := tc.srv.lookupSession(leadID); err == nil && leadMS != nil {
		return leadMS.HasActiveTurn()
	}
	return false
}

// IsLeadBusyForMember reports whether memberID is leased by a Team Lead that is
// currently busy. Returns false for unleased chats or when Team Lead is idle/paused.
func (tc *teamCoordinator) IsLeadBusyForMember(memberID string) bool {
	if tc == nil || memberID == "" {
		return false
	}
	tc.mu.Lock()
	lease := tc.leasedBy[memberID]
	leadID := ""
	if lease != nil {
		leadID = lease.leadID
	}
	tc.mu.Unlock()
	if leadID == "" {
		return false
	}
	return tc.IsLeadBusy(leadID)
}

// IsTeamTurnActive reports whether memberID currently runs a turn dispatched
// by its owning Team Lead. A wait=false send still queued behind a
// human-initiated turn does not count: the human keeps Stop and ask_user
// control of their own turn until the Team turn actually claims the session.
func (tc *teamCoordinator) IsTeamTurnActive(memberID string) bool {
	if tc == nil || memberID == "" {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	lease := tc.leasedBy[memberID]
	return lease != nil && lease.activeTurn.claimedTeamTurn()
}

// OwnsTeamTurn reports whether turnID on memberID belongs to a dispatched Team
// Lead turn. An empty turnID, or a dispatched turn whose ID is not recorded
// yet, is treated as owned so callers fail closed. A human turn that ended
// right before a Team turn started has a different ID and is not owned.
func (tc *teamCoordinator) OwnsTeamTurn(memberID, turnID string) bool {
	if tc == nil || memberID == "" {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	lease := tc.leasedBy[memberID]
	if lease == nil || !lease.activeTurn.claimedTeamTurn() {
		return false
	}
	recID := lease.activeTurn.turnID
	return turnID == "" || recID == "" || recID == turnID
}

// MarkMemberUserConfigured records that the human explicitly customized a
// leased Team Member's per-chat model, Orchestrator, mode routes, or system
// prompt so future team_configure_member calls leave those fields untouched.
func (tc *teamCoordinator) MarkMemberUserConfigured(memberID string) {
	if tc == nil || memberID == "" {
		return
	}
	var leadID string
	tc.mu.Lock()
	if lease := tc.leasedBy[memberID]; lease != nil && !lease.userConfigured {
		lease.userConfigured = true
		leadID = lease.leadID
		if ts := tc.teams[leadID]; ts != nil {
			key := lease.recordID
			if key == "" {
				key = lease.memberID
			}
			ts.savedMemberMeta[key] = memberSnapshotFromLease(lease)
		}
	}
	tc.mu.Unlock()
	if leadID != "" {
		if leadMS, err := tc.srv.lookupSession(leadID); err == nil {
			tc.persistTeamState(leadMS)
		}
	}
}

// TryAcquireHumanWorkspaceGate non-blockingly claims the per-workspace turn
// gate for a human-initiated mutating turn inside a workspace that has an
// active Team Lead roster so a waking Team Lead waits cleanly until the human
// turn finishes. ModeAsk, ModeTeamLead, and /btw side questions never need the
// write gate.
func (tc *teamCoordinator) TryAcquireHumanWorkspaceGate(ms *managedSession) (func(), error) {
	if tc == nil || ms == nil || ms.isSideQuestion() || ms.eng == nil || ms.eng.Runner == nil {
		return nil, nil
	}
	mode := ms.eng.Runner.InteractionMode()
	if mode == modes.ModeAsk || mode == modes.ModeTeamLead {
		return nil, nil
	}
	wsKey := ms.workspaceKey()
	if wsKey == "" {
		return nil, nil
	}

	tc.mu.Lock()
	lockLeadID := tc.projectLocks[wsKey]
	if lockLeadID == "" {
		tc.mu.Unlock()
		return nil, nil
	}
	gate := tc.projectTurnGates[wsKey]
	if gate == nil {
		gate = make(chan struct{}, 1)
		tc.projectTurnGates[wsKey] = gate
	}
	tc.mu.Unlock()

	if tc.IsLeadBusy(lockLeadID) {
		return nil, tc.CheckHumanPromptAllowed(ms)
	}

	select {
	case gate <- struct{}{}:
	default:
		if tc.IsLeadBusy(lockLeadID) {
			return nil, tc.CheckHumanPromptAllowed(ms)
		}
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeTurnInProgress,
			Message: "another chat in this team project currently has an active turn; wait for it to finish",
		}
	}

	tc.mu.Lock()
	tc.projectActiveSID[wsKey] = ms.id
	tc.mu.Unlock()

	return func() {
		tc.mu.Lock()
		if tc.projectActiveSID[wsKey] == ms.id {
			delete(tc.projectActiveSID, wsKey)
		}
		tc.mu.Unlock()
		select {
		case <-gate:
		default:
		}
	}, nil
}

// OnSessionTurnStateChanged fans out deduplicated EventStatus updates to all
// leased Team Members and granted workspaces whenever a Team Lead's active
// state transitions so LeadBusy and ProjectLockedBy stay live across clients.
func (tc *teamCoordinator) OnSessionTurnStateChanged(sessionID string) {
	if tc == nil || sessionID == "" {
		return
	}
	var memberIDs []string
	var wsKeys []string
	wsSeen := make(map[string]bool)

	tc.mu.Lock()
	if ts := tc.teams[sessionID]; ts != nil && ts.active {
		for mid, m := range ts.members {
			memberIDs = append(memberIDs, mid)
			if m.wsKey != "" && !wsSeen[m.wsKey] {
				wsSeen[m.wsKey] = true
				wsKeys = append(wsKeys, m.wsKey)
			}
		}
		for wsKey, holder := range tc.projectLocks {
			if holder == sessionID && !wsSeen[wsKey] {
				wsSeen[wsKey] = true
				wsKeys = append(wsKeys, wsKey)
			}
		}
	}
	tc.mu.Unlock()

	if len(memberIDs) == 0 && len(wsKeys) == 0 {
		return
	}

	emitted := make(map[string]bool, len(memberIDs)+4)
	emitted[sessionID] = true
	for _, id := range memberIDs {
		if id == "" || emitted[id] {
			continue
		}
		emitted[id] = true
		if ms, err := tc.srv.lookupSession(id); err == nil {
			ms.emitCurrentStatus()
		}
	}
	if len(wsKeys) == 0 {
		return
	}
	wsSet := make(map[string]bool, len(wsKeys))
	for _, k := range wsKeys {
		wsSet[k] = true
	}
	tc.srv.mu.Lock()
	var list []*managedSession
	for _, ms := range tc.srv.sessions {
		if ms != nil && !emitted[ms.id] && wsSet[ms.workspaceKey()] {
			emitted[ms.id] = true
			list = append(list, ms)
		}
	}
	tc.srv.mu.Unlock()
	for _, ms := range list {
		ms.emitCurrentStatus()
	}
}

// LeasedByTitle returns the owning Team Lead's live title (or session ID) when
// memberID is leased.
func (tc *teamCoordinator) LeasedByTitle(memberID string) string {
	if tc == nil {
		return ""
	}
	tc.mu.Lock()
	lease := tc.leasedBy[memberID]
	leadID := ""
	if lease != nil {
		leadID = lease.leadID
	}
	tc.mu.Unlock()
	if leadID == "" {
		return ""
	}
	if leadMS, err := tc.srv.lookupSession(leadID); err == nil {
		if t := strings.TrimSpace(leadMS.liveTitle()); t != "" {
			return t
		}
	}
	return leadID
}

// SummaryBadges returns lightweight sidebar flags for session/list.
func (tc *teamCoordinator) SummaryBadges(sessionID string) (isLead bool, leasedByID, memberName string) {
	if tc == nil || sessionID == "" {
		return false, "", ""
	}
	var isActiveLead, hasMembers bool
	tc.mu.Lock()
	if ts, ok := tc.teams[sessionID]; ok {
		isActiveLead = ts.active
		hasMembers = len(ts.members) > 0
	}
	if lease := tc.leasedBy[sessionID]; lease != nil {
		leasedByID = lease.leadID
		memberName = lease.name
	}
	tc.mu.Unlock()

	if hasMembers {
		isLead = true
	} else if isActiveLead {
		if ms, err := tc.srv.lookupSession(sessionID); err == nil && ms.eng != nil && ms.eng.Runner != nil && ms.eng.Runner.InteractionMode() == modes.ModeTeamLead {
			isLead = true
		}
	}
	return isLead, leasedByID, memberName
}

// CheckHumanPromptAllowed enforces cooperative Team Lead locking on leased Team
// Members and unleased sibling sessions: while Team Lead is actively working
// (LeadBusy == true), mutating human prompts are blocked (Ask mode on siblings
// and /btw everywhere remain open); when Team Lead is idle or paused, humans
// can prompt directly without detaching.
func (tc *teamCoordinator) CheckHumanPromptAllowed(ms *managedSession) error {
	if tc == nil || ms == nil {
		return nil
	}
	if ms.isSideQuestion() {
		return nil
	}
	wsKey := ms.workspaceKey()
	tc.mu.Lock()
	lease := tc.leasedBy[ms.id]
	leaseLeadID := ""
	if lease != nil {
		leaseLeadID = lease.leadID
	}
	lockLeadID := tc.projectLocks[wsKey]
	tc.mu.Unlock()

	if leaseLeadID != "" {
		if !tc.IsLeadBusy(leaseLeadID) {
			return nil
		}
		title := tc.leadTitle(leaseLeadID)
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("Team Lead %q is actively working — wait for it to pause/finish, use /btw, or click Detach from Team", title),
		}
	}
	if lockLeadID != "" && lockLeadID != ms.id {
		if !tc.IsLeadBusy(lockLeadID) {
			return nil
		}
		if ms.eng != nil && ms.eng.Runner != nil && ms.eng.Runner.InteractionMode() == modes.ModeAsk {
			return nil
		}
		title := tc.leadTitle(lockLeadID)
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("project is write-locked while Team Lead %q is actively working (Ask mode and /btw remain available; wait for pause/finish or click Unlock Project)", title),
		}
	}
	return nil
}

// CheckProjectWriteAllowed blocks mutating operations (plan/respond, rewind,
// changes/reject, changes/undo, !bang, mutating slash ops) on both leased
// members and unleased sibling chats while the owning Team Lead is actively
// working, with no ModeAsk exemption. When Team Lead is idle or paused, writes
// are allowed.
func (tc *teamCoordinator) CheckProjectWriteAllowed(ms *managedSession) error {
	if tc == nil || ms == nil {
		return nil
	}
	wsKey := ms.workspaceKey()
	tc.mu.Lock()
	lease := tc.leasedBy[ms.id]
	leaseLeadID := ""
	if lease != nil {
		leaseLeadID = lease.leadID
	}
	lockLeadID := tc.projectLocks[wsKey]
	tc.mu.Unlock()

	if leaseLeadID != "" {
		if !tc.IsLeadBusy(leaseLeadID) {
			return nil
		}
		title := tc.leadTitle(leaseLeadID)
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("Team Lead %q is actively working — wait for it to pause/finish or click Detach from Team first", title),
		}
	}
	if lockLeadID != "" && lockLeadID != ms.id {
		if !tc.IsLeadBusy(lockLeadID) {
			return nil
		}
		title := tc.leadTitle(lockLeadID)
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("project is write-locked while Team Lead %q is actively working (wait for pause/finish or click Unlock Project)", title),
		}
	}
	return nil
}

// CheckHumanMutationAllowed blocks Team-Lead-only lifecycle actions (such as
// session/pause and session/resume_paused) on a leased Team Member session.
func (tc *teamCoordinator) CheckHumanMutationAllowed(ms *managedSession) error {
	if tc == nil || ms == nil {
		return nil
	}
	tc.mu.Lock()
	lease := tc.leasedBy[ms.id]
	tc.mu.Unlock()
	if lease == nil {
		return nil
	}
	title := tc.leadTitle(lease.leadID)
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodePermissionDenied,
		Message: fmt.Sprintf("this chat is attached to Team Lead %q — pause/resume applies to the Team Lead chat, or click Detach from Team first", title),
	}
}

func (tc *teamCoordinator) leadTitle(leadID string) string {
	if leadMS, err := tc.srv.lookupSession(leadID); err == nil {
		if t := strings.TrimSpace(leadMS.liveTitle()); t != "" {
			return t
		}
	}
	return leadID
}

// EnsureLeadInitialized creates the Team Lead state for leadMS if absent,
// restoring any persisted TeamState from the session JSONL on resume and
// auto-granting leadMS's own project workspace (skipping General home sessions).
func (tc *teamCoordinator) EnsureLeadInitialized(_ context.Context, leadMS *managedSession) error {
	if leadMS == nil || leadMS.eng == nil || leadMS.eng.Runner == nil {
		return fmt.Errorf("session not initialized")
	}
	if leadMS.isSideQuestion() {
		return fmt.Errorf("team-lead mode is not available in /btw side-question sessions")
	}
	var sag *config.SagittariusSettings
	if leadMS.eng.Docs != nil {
		if m := leadMS.eng.Docs.Merged(); m != nil {
			sag = m.Sagittarius
		}
	}
	reqPlan := config.ResolveTeamRequirePlanBeforeEdits(sag)
	allowCreate := config.ResolveTeamAllowCreateMembers(sag)
	maxTurns := config.ResolveTeamMaxMemberTurns(sag)

	isGeneral := leadMS.eng.Workspace.HostID == "" && storage.IsGeneralWorkspace(leadMS.eng.Root)
	ownWS := leadMS.eng.Workspace

	// Fast path: already initialized.
	tc.mu.Lock()
	if lease := tc.leasedBy[leadMS.id]; lease != nil {
		tc.mu.Unlock()
		return fmt.Errorf("session is leased as a Team Member and cannot become a Team Lead")
	}
	if !isGeneral && strings.TrimSpace(ownWS.Root) != "" {
		if holder := tc.projectLocks[ownWS.Key()]; holder != "" && holder != leadMS.id {
			tc.mu.Unlock()
			return fmt.Errorf("cannot enter Team Lead mode: project %s is currently locked by another Team Lead (%s)", ownWS.Root, tc.leadTitle(holder))
		}
	}
	if existing, exists := tc.teams[leadMS.id]; exists {
		if existing.active {
			tc.mu.Unlock()
			return nil
		}
		existing.active = true
		if !isGeneral && strings.TrimSpace(ownWS.Root) != "" {
			key := ownWS.Key()
			if _, ok := existing.grants[key]; !ok {
				existing.grants[key] = teamGrant{hostID: ownWS.HostID, root: ownWS.Root, wsKey: key}
			}
		}
		tc.mu.Unlock()
		tc.persistTeamState(leadMS)
		tc.refreshLeadRosterPrompt(leadMS)
		return nil
	}
	tc.mu.Unlock()

	// Restore persisted TeamState from the session JSONL outside tc.mu.
	var persisted *session.TeamSnapshot
	if rec := leadMS.eng.Recorder(); rec != nil {
		if fp := rec.LiveFilePath(); fp != "" {
			if conv, err := session.LoadSession(fp); err == nil && conv != nil && conv.TeamState != nil {
				persisted = conv.TeamState
			}
		}
	}

	created := false
	skipPersist := false
	tc.mu.Lock()
	if lease := tc.leasedBy[leadMS.id]; lease != nil {
		tc.mu.Unlock()
		return fmt.Errorf("session is leased as a Team Member and cannot become a Team Lead")
	}
	if !isGeneral && strings.TrimSpace(ownWS.Root) != "" {
		if holder := tc.projectLocks[ownWS.Key()]; holder != "" && holder != leadMS.id {
			tc.mu.Unlock()
			return fmt.Errorf("cannot enter Team Lead mode: project %s is currently locked by another Team Lead (%s)", ownWS.Root, tc.leadTitle(holder))
		}
	}
	if existing, exists := tc.teams[leadMS.id]; !exists {
		teamID := ""
		if persisted != nil && strings.TrimSpace(persisted.TeamID) != "" {
			teamID = strings.TrimSpace(persisted.TeamID)
			reqPlan = persisted.RequirePlanBeforeEdits
			if persisted.AllowCreateMembers != nil {
				allowCreate = *persisted.AllowCreateMembers
			}
		} else {
			shortID := uuid.New().String()
			if idx := strings.IndexByte(shortID, '-'); idx > 0 {
				shortID = shortID[:idx]
			}
			teamID = "team-" + shortID
		}
		ts := &teamState{
			teamID:                 teamID,
			leadID:                 leadMS.id,
			active:                 true,
			requirePlanBeforeEdits: reqPlan,
			allowCreateMembers:     allowCreate,
			maxMemberTurns:         maxTurns,
			memberTurnsUsed:        0,
			grants:                 make(map[string]teamGrant),
			members:                make(map[string]*memberLease),
			savedMemberMeta:        make(map[string]session.TeamMemberSnapshot),
			notifyCh:               make(chan struct{}),
		}
		if persisted != nil {
			ts.memberTurnsUsed = persisted.MemberTurnsUsed
			if persisted.Pause != nil {
				pCopy := *persisted.Pause
				ts.pauseSnap = &pCopy
			}
			if len(persisted.PendingResults) > 0 {
				ts.pendingResults = append([]session.TeamPendingResultSnapshot(nil), persisted.PendingResults...)
			}
			for _, g := range persisted.Grants {
				ws, err := tc.srv.resolveWorkspaceArg(g.HostID, g.Root, "grantRoot")
				if err != nil {
					continue
				}
				key := ws.Key()
				ts.grants[key] = teamGrant{hostID: ws.HostID, root: ws.Root, wsKey: key}
			}
			for _, mm := range persisted.Members {
				if strings.TrimSpace(mm.SessionID) != "" {
					ts.savedMemberMeta[strings.TrimSpace(mm.SessionID)] = mm
				}
			}
		}
		ownGrantAdded := false
		if !isGeneral && strings.TrimSpace(ownWS.Root) != "" {
			key := ownWS.Key()
			if _, ok := ts.grants[key]; !ok {
				ts.grants[key] = teamGrant{
					hostID: ownWS.HostID,
					root:   ownWS.Root,
					wsKey:  key,
				}
				ownGrantAdded = true
			}
		}
		if persisted != nil && persisted.IsActive() {
			skipPersist = !ownGrantAdded
			if len(persisted.MemberSessionIDs) > 0 {
				ts.pendingRestoreIDs = append([]string(nil), persisted.MemberSessionIDs...)
			}
		}
		tc.teams[leadMS.id] = ts
		created = true
	} else if !existing.active {
		existing.active = true
		created = true
	}
	tc.mu.Unlock()

	if created {
		if !skipPersist {
			tc.persistTeamState(leadMS)
		}
		tc.refreshLeadRosterPrompt(leadMS)
	}
	if leadMS.eng != nil && leadMS.eng.Runner != nil {
		leadMS.eng.Runner.SetPauseDrainHook(func(dCtx context.Context, emit func(ui.StreamEvent)) error {
			return tc.DrainForPause(dCtx, leadMS, emit)
		})
	}
	return nil
}

// RestorePersistedMembers resumes and re-attaches persisted Team Members recorded
// in leadMS's TeamState snapshot. Must be called after leadMS is registered in
// Server.sessions so leadTitle and emitted status updates resolve properly.
// Safe to call multiple times; pending IDs are drained once under tc.mu.
func (tc *teamCoordinator) RestorePersistedMembers(ctx context.Context, leadMS *managedSession) {
	if tc == nil || tc.srv == nil || leadMS == nil || tc.srv.closed.Load() {
		return
	}
	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil || !ts.active || len(ts.pendingRestoreIDs) == 0 {
		tc.mu.Unlock()
		return
	}
	teamID := ts.teamID
	memberIDs := ts.pendingRestoreIDs
	ts.pendingRestoreIDs = nil
	grants := make([]teamGrant, 0, len(ts.grants))
	for _, g := range ts.grants {
		grants = append(grants, g)
	}
	savedMeta := make(map[string]session.TeamMemberSnapshot, len(ts.savedMemberMeta))
	for k, v := range ts.savedMemberMeta {
		savedMeta[k] = v
	}
	tc.mu.Unlock()

	tc.restorePersistedMembers(ctx, leadMS, teamID, memberIDs, grants, savedMeta)
	tc.refreshLeadRosterPrompt(leadMS)
	leadMS.emitCurrentStatus()
}

func (tc *teamCoordinator) restorePersistedMembers(
	ctx context.Context,
	leadMS *managedSession,
	teamID string,
	memberIDs []string,
	grants []teamGrant,
	savedMeta map[string]session.TeamMemberSnapshot,
) {
	if tc == nil || tc.srv == nil || leadMS == nil || tc.srv.closed.Load() {
		return
	}
	if ctx == nil {
		ctx = tc.srv.bgCtx
	}
	seen := make(map[string]bool, len(memberIDs))
	sortedIDs := make([]string, 0, len(memberIDs))
	for _, raw := range memberIDs {
		mid := strings.TrimSpace(raw)
		if mid == "" || mid == leadMS.id || seen[mid] {
			continue
		}
		seen[mid] = true
		sortedIDs = append(sortedIDs, mid)
	}
	sort.Strings(sortedIDs)

	// Prefer the Lead's own workspace first when probing legacy snapshots that
	// did not record per-member hostId/root.
	sort.Slice(grants, func(i, j int) bool {
		iOwn := grants[i].wsKey == leadMS.workspaceKey()
		jOwn := grants[j].wsKey == leadMS.workspaceKey()
		if iOwn != jOwn {
			return iOwn
		}
		return grants[i].wsKey < grants[j].wsKey
	})

	grantSet := make(map[string]teamGrant, len(grants))
	for _, g := range grants {
		grantSet[g.wsKey] = g
	}

	var restoredWS []string
	var restoredIDs []string
	wsSeen := make(map[string]bool)

	for _, mid := range sortedIDs {
		if tc.srv.closed.Load() || ctx.Err() != nil {
			break
		}
		saved := savedMeta[mid]
		var memberMS *managedSession
		var ws storage.Workspace

		if live := tc.srv.liveSessionForRecord(mid); live != nil {
			memberMS = live
			ws = live.eng.Workspace
		} else {
			var candidates []teamGrant
			if strings.TrimSpace(saved.Root) != "" {
				if resolved, err := tc.srv.resolveWorkspaceArg(saved.HostID, saved.Root, "root"); err == nil {
					if g, ok := grantSet[resolved.Key()]; ok {
						candidates = append(candidates, g)
					}
				}
			}
			if len(candidates) == 0 {
				candidates = grants
			}
			for _, g := range candidates {
				if tc.srv.closed.Load() || ctx.Err() != nil {
					break
				}
				if g.hostID == "" {
					chatsDir, cErr := session.ChatsDir(g.root)
					if cErr != nil {
						continue
					}
					sel := session.NewSelector(chatsDir, "")
					if _, err := sel.ResolveSession(mid); err != nil {
						continue
					}
				}
				memberCtx, cancelMember := context.WithTimeout(ctx, teamMemberRestoreTimeout)
				opened, _, err := tc.srv.openManagedSession(memberCtx, openManagedParams{
					root:                   g.root,
					hostID:                 g.hostID,
					resume:                 mid,
					skipTeamLeadAutoResume: true,
				})
				cancelMember()
				if err != nil {
					tc.srv.logger.Warn("team: could not resume persisted member",
						slog.String("lead_id", leadMS.id),
						slog.String("member_id", mid),
						slog.String("root", g.root),
						slog.String("error", err.Error()),
					)
					continue
				}
				memberMS = opened
				ws = opened.eng.Workspace
				break
			}
		}
		if memberMS == nil || memberMS.eng == nil || memberMS.eng.Runner == nil {
			tc.srv.logger.Warn("team: persisted member session unavailable on restart",
				slog.String("lead_id", leadMS.id),
				slog.String("member_id", mid),
			)
			continue
		}
		handleID := memberMS.id
		recID := memberRecordID(memberMS, mid)
		if handleID == leadMS.id || memberMS.isSideQuestion() || memberMS.HasActiveTurn() || memberMS.eng.Runner.InteractionMode() == modes.ModeTeamLead {
			continue
		}
		wsKey := ws.Key()
		if _, granted := grantSet[wsKey]; !granted {
			continue
		}

		tc.mu.Lock()
		ts := tc.teams[leadMS.id]
		if ts == nil || !ts.active {
			tc.mu.Unlock()
			return
		}
		if existingLease := tc.leasedBy[handleID]; existingLease != nil {
			tc.mu.Unlock()
			continue
		}
		if holder := tc.projectLocks[wsKey]; holder != "" && holder != leadMS.id {
			tc.mu.Unlock()
			tc.srv.logger.Warn("team: cannot re-attach persisted member because project is locked by another Team Lead",
				slog.String("lead_id", leadMS.id),
				slog.String("member_id", handleID),
				slog.String("root", ws.Root),
			)
			continue
		}
		if inactiveTS := tc.teams[handleID]; inactiveTS != nil && !inactiveTS.active && len(inactiveTS.members) == 0 {
			delete(tc.teams, handleID)
		}
		roleSlug := uniqueMemberNameLocked(ts, sanitizeMemberSlug(saved.Name), handleID)
		desc := sanitizeMemberDescription(saved.Description, "")
		tc.genSeq++
		scratchRel := ""
		if wsObj := memberMS.eng.Runner.Workspace(); wsObj != nil && (ws.HostID != "" || !storage.IsGeneralWorkspace(ws.Root)) {
			scratchRel = path.Join(wsObj.ProjectDirName(), tools.TeamSubdirName, teamID, roleSlug)
		}
		lease := &memberLease{
			leadID:           leadMS.id,
			memberID:         handleID,
			recordID:         recID,
			name:             roleSlug,
			description:      desc,
			wsKey:            wsKey,
			hostID:           ws.HostID,
			root:             ws.Root,
			teamScratchRel:   scratchRel,
			planApproved:     saved.PlanApproved,
			approvedPlanPath: saved.ApprovedPlanPath,
			adopted:          saved.Adopted,
			userConfigured:   saved.UserConfigured || saved.Adopted,
			leaseGen:         tc.genSeq,
		}
		if saved.PendingQuestion != nil {
			qCopy := *saved.PendingQuestion
			if len(qCopy.Options) > 0 {
				qCopy.Options = append([]string(nil), qCopy.Options...)
			}
			lease.savedQuestion = &qCopy
		}
		ts.members[handleID] = lease
		ts.savedMemberMeta[recID] = memberSnapshotFromLease(lease)
		tc.leasedBy[handleID] = lease
		tc.projectLocks[wsKey] = leadMS.id
		if _, ok := tc.projectTurnGates[wsKey]; !ok {
			tc.projectTurnGates[wsKey] = make(chan struct{}, 1)
		}
		ts.broadcastLocked()
		tc.mu.Unlock()

		memberMS.mu.Lock()
		memberMS.cancelOrphanTimerLocked()
		memberMS.mu.Unlock()

		restoredIDs = append(restoredIDs, handleID)
		if !wsSeen[wsKey] {
			wsSeen[wsKey] = true
			restoredWS = append(restoredWS, wsKey)
		}
	}

	if len(restoredIDs) > 0 {
		tc.emitStatusForSessions(restoredIDs)
		for _, wsKey := range restoredWS {
			tc.emitStatusForWorkspace(wsKey)
		}
	}
}

func memberSnapshotFromLease(m *memberLease) session.TeamMemberSnapshot {
	sid := m.recordID
	if sid == "" {
		sid = m.memberID
	}
	snap := session.TeamMemberSnapshot{
		SessionID:        sid,
		Name:             m.name,
		Description:      m.description,
		HostID:           m.hostID,
		Root:             m.root,
		PlanApproved:     m.planApproved,
		ApprovedPlanPath: m.approvedPlanPath,
		Adopted:          m.adopted,
		UserConfigured:   m.userConfigured,
	}
	if m.activeTurn != nil && m.activeTurn.question != nil {
		q := m.activeTurn.question
		snap.PendingQuestion = &session.TeamQuestionSnapshot{
			Question:    q.Question,
			Options:     append([]string(nil), q.Options...),
			Recommended: q.Recommended,
		}
	} else if m.savedQuestion != nil {
		qCopy := *m.savedQuestion
		if len(qCopy.Options) > 0 {
			qCopy.Options = append([]string(nil), qCopy.Options...)
		}
		snap.PendingQuestion = &qCopy
	}
	return snap
}

// DeactivateLead releases all leased members, marks teamState inactive in
// memory and JSONL (preserving grants and savedMemberMeta if the user later
// switches back to team-lead mode), and allows other Team Leads to adopt this
// session while it is in normal mode.
func (tc *teamCoordinator) DeactivateLead(ctx context.Context, leadMS *managedSession) error {
	if tc == nil || leadMS == nil {
		return nil
	}
	if err := tc.ReleaseMember(ctx, leadMS, agent.TeamReleaseMemberReq{MemberID: "all"}); err != nil {
		return err
	}
	changed := false
	tc.mu.Lock()
	if ts := tc.teams[leadMS.id]; ts != nil && (ts.active || ts.pausing || ts.pauseSnap != nil || len(ts.pendingResults) > 0 || ts.drainCancel != nil) {
		cancelTeamDrainLocked(ts)
		ts.active = false
		ts.pausing = false
		ts.pauseNote = ""
		ts.pauseSnap = nil
		ts.pendingResults = nil
		ts.broadcastLocked()
		changed = true
	}
	tc.mu.Unlock()
	if changed {
		tc.persistTeamState(leadMS)
		leadMS.emitCurrentStatus()
	}
	return nil
}

func (tc *teamCoordinator) persistTeamState(leadMS *managedSession) {
	if tc == nil || leadMS == nil || leadMS.eng == nil {
		return
	}
	rec := leadMS.eng.Recorder()
	if rec == nil {
		return
	}
	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return
	}
	allowCreate := ts.allowCreateMembers
	active := ts.active
	snap := &session.TeamSnapshot{
		TeamID:                 ts.teamID,
		Active:                 &active,
		RequirePlanBeforeEdits: ts.requirePlanBeforeEdits,
		AllowCreateMembers:     &allowCreate,
		MemberTurnsUsed:        ts.memberTurnsUsed,
		Grants:                 make([]session.TeamGrantSnapshot, 0, len(ts.grants)),
		MemberSessionIDs:       make([]string, 0, len(ts.members)),
		Members:                make([]session.TeamMemberSnapshot, 0, len(ts.members)+len(ts.savedMemberMeta)),
	}
	if ts.pauseSnap != nil {
		pCopy := *ts.pauseSnap
		snap.Pause = &pCopy
	}
	if len(ts.pendingResults) > 0 {
		snap.PendingResults = append([]session.TeamPendingResultSnapshot(nil), ts.pendingResults...)
	}
	for _, m := range ts.members {
		if m.activeTurn != nil && !m.activeTurn.running && !m.activeTurn.reported {
			recID := m.recordID
			if recID == "" {
				recID = m.memberID
			}
			snap.PendingResults = append(snap.PendingResults, session.TeamPendingResultSnapshot{
				MemberSessionID: recID,
				MemberName:      m.name,
				Outcome:         m.activeTurn.outcome,
				Response:        m.activeTurn.response,
				TurnError:       m.activeTurn.turnErr,
				SpillPath:       m.activeTurn.spillPath,
				ChangedFiles:    append([]string(nil), m.activeTurn.changedFiles...),
				PlanPath:        m.activeTurn.planPath,
				PlanSHA256:      m.activeTurn.planSHA256,
			})
		}
	}
	for _, g := range ts.grants {
		snap.Grants = append(snap.Grants, session.TeamGrantSnapshot{
			HostID: g.hostID,
			Root:   g.root,
		})
	}
	attached := make(map[string]bool, len(ts.members)+len(ts.pendingRestoreIDs))
	for _, m := range ts.members {
		recID := m.recordID
		if recID == "" {
			recID = m.memberID
		}
		attached[recID] = true
		snap.MemberSessionIDs = append(snap.MemberSessionIDs, recID)
		snap.Members = append(snap.Members, memberSnapshotFromLease(m))
	}
	for _, rawPending := range ts.pendingRestoreIDs {
		pid := strings.TrimSpace(rawPending)
		if pid == "" || attached[pid] {
			continue
		}
		attached[pid] = true
		snap.MemberSessionIDs = append(snap.MemberSessionIDs, pid)
	}
	for mid, saved := range ts.savedMemberMeta {
		if attached[mid] || strings.TrimSpace(mid) == "" {
			continue
		}
		snap.Members = append(snap.Members, saved)
	}
	tc.mu.Unlock()

	sort.Slice(snap.Grants, func(i, j int) bool {
		if snap.Grants[i].HostID != snap.Grants[j].HostID {
			return snap.Grants[i].HostID < snap.Grants[j].HostID
		}
		return snap.Grants[i].Root < snap.Grants[j].Root
	})
	sort.Strings(snap.MemberSessionIDs)
	sort.Slice(snap.Members, func(i, j int) bool {
		return snap.Members[i].SessionID < snap.Members[j].SessionID
	})
	_ = rec.SetTeamState(snap)
}

func requireLeadMode(leadMS *managedSession) error {
	if leadMS == nil || leadMS.eng == nil || leadMS.eng.Runner == nil {
		return fmt.Errorf("session not initialized")
	}
	if leadMS.eng.Runner.InteractionMode() != modes.ModeTeamLead {
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: "session must be in team-lead mode before configuring a Team",
		}
	}
	return nil
}

// GrantWorkspace adds a validated workspace root to leadMS's granted set.
func (tc *teamCoordinator) GrantWorkspace(ctx context.Context, leadMS *managedSession, hostID, root string) error {
	if err := requireLeadMode(leadMS); err != nil {
		return err
	}
	if err := tc.EnsureLeadInitialized(ctx, leadMS); err != nil {
		return err
	}
	ws, err := tc.srv.resolveWorkspaceArg(hostID, root, "grantRoot")
	if err != nil {
		return err
	}
	if ws.IsRemote() {
		prof, resolvedID, pErr := tc.srv.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return pErr
		}
		if prof.BrainRemote.Enabled {
			return &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("host %q uses brainRemote; Team Lead requires local-brain sessions", resolvedID),
			}
		}
		ws.HostID = resolvedID
	} else {
		info, sErr := os.Stat(ws.Root)
		if sErr != nil {
			return fmt.Errorf("grant workspace: %w", sErr)
		}
		if !info.IsDir() {
			return fmt.Errorf("grant workspace: %q is not a directory", ws.Root)
		}
	}

	key := ws.Key()
	if err := tc.srv.requireAuthorizedWorkspace(ws); err != nil {
		return err
	}
	tc.mu.Lock()
	if otherLead := tc.projectLocks[key]; otherLead != "" && otherLead != leadMS.id {
		tc.mu.Unlock()
		return fmt.Errorf("project %s is currently locked by another Team Lead (%s)", ws.Root, tc.leadTitle(otherLead))
	}
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return fmt.Errorf("team lead state not initialized")
	}
	ts.grants[key] = teamGrant{
		hostID: ws.HostID,
		root:   ws.Root,
		wsKey:  key,
	}
	tc.mu.Unlock()

	tc.persistTeamState(leadMS)
	leadMS.emitCurrentStatus()
	return nil
}

// RevokeWorkspace removes a workspace grant from leadMS after releasing any
// idle members in that workspace (rejecting if a member turn is currently active).
func (tc *teamCoordinator) RevokeWorkspace(leadMS *managedSession, hostID, root string) error {
	if err := requireLeadMode(leadMS); err != nil {
		return err
	}
	ws, err := tc.srv.resolveWorkspaceArg(hostID, root, "revokeRoot")
	if err != nil {
		return err
	}
	if ws.IsRemote() {
		if _, resolvedID, pErr := tc.srv.lookupRemoteProfile(ws.HostID); pErr == nil {
			ws.HostID = resolvedID
		}
	}
	key := ws.Key()

	var releasedIDs []string
	var detachedConfirmIDs []string
	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return nil
	}
	for _, m := range ts.members {
		if m.wsKey == key && m.activeTurn != nil && m.activeTurn.running {
			tc.mu.Unlock()
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodeTurnInProgress,
				Message: fmt.Sprintf("member %q has an active turn in %s; stop it before revoking the project grant", m.name, ws.Root),
			}
		}
	}
	for mid, m := range ts.members {
		if m.wsKey == key {
			tc.genSeq++
			m.leaseGen = tc.genSeq
			detachedConfirmIDs = append(detachedConfirmIDs, m.drainMirroredConfirmsLocked()...)
			delete(ts.members, mid)
			delete(tc.leasedBy, mid)
			releasedIDs = append(releasedIDs, mid)
		}
	}
	delete(ts.grants, key)
	if tc.projectLocks[key] == leadMS.id {
		delete(tc.projectLocks, key)
	}
	ts.broadcastLocked()
	tc.mu.Unlock()

	tc.emitDetachedConfirms(leadMS.id, detachedConfirmIDs, "revoked")

	for _, mid := range releasedIDs {
		if ms, lErr := tc.srv.lookupSession(mid); lErr == nil {
			ms.mu.Lock()
			ms.maybeArmOrphanTimerLocked()
			ms.mu.Unlock()
		}
	}
	tc.persistTeamState(leadMS)
	tc.refreshLeadRosterPrompt(leadMS)
	tc.emitStatusForSessions(append(releasedIDs, leadMS.id))
	tc.emitStatusForWorkspace(key)
	return nil
}

func (tc *teamCoordinator) SetRequirePlanBeforeEdits(leadMS *managedSession, require bool) error {
	if err := requireLeadMode(leadMS); err != nil {
		return err
	}
	if err := tc.EnsureLeadInitialized(context.Background(), leadMS); err != nil {
		return err
	}
	var memberIDs []string
	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts != nil {
		ts.requirePlanBeforeEdits = require
		for id := range ts.members {
			memberIDs = append(memberIDs, id)
		}
	}
	tc.mu.Unlock()

	tc.persistTeamState(leadMS)
	tc.emitStatusForSessions(append(memberIDs, leadMS.id))
	return nil
}

func (tc *teamCoordinator) SetAllowCreateMembers(leadMS *managedSession, allow bool) error {
	if err := requireLeadMode(leadMS); err != nil {
		return err
	}
	if err := tc.EnsureLeadInitialized(context.Background(), leadMS); err != nil {
		return err
	}
	tc.mu.Lock()
	if ts := tc.teams[leadMS.id]; ts != nil {
		ts.allowCreateMembers = allow
	}
	tc.mu.Unlock()

	tc.persistTeamState(leadMS)
	tc.refreshLeadRosterPrompt(leadMS)
	leadMS.emitCurrentStatus()
	return nil
}

func (tc *teamCoordinator) refreshLeadRosterPrompt(leadMS *managedSession) {
	if leadMS == nil || leadMS.eng == nil || leadMS.eng.Runner == nil {
		return
	}
	leadMS.eng.Runner.RefreshTeamSystemPrompt()
}

// TeamRosterPrompt renders a prompt-cache-stable Active Team Roster block
// containing only invariant member identity and descriptions (omitting volatile
// turn/mode/approval state so member turns do not invalidate KV caches).
// It also returns the live allowCreateMembers policy and ok=true when the lead
// teamState is initialized.
func (tc *teamCoordinator) TeamRosterPrompt(leadID string) (string, bool, bool) {
	if tc == nil || leadID == "" {
		return "", false, false
	}
	type entry struct {
		name        string
		memberID    string
		hostID      string
		root        string
		description string
	}
	tc.mu.Lock()
	ts := tc.teams[leadID]
	if ts == nil {
		tc.mu.Unlock()
		return "", false, false
	}
	allowCreate := ts.allowCreateMembers
	entries := make([]entry, 0, len(ts.members))
	for _, m := range ts.members {
		entries = append(entries, entry{
			name:        m.name,
			memberID:    m.memberID,
			hostID:      m.hostID,
			root:        m.root,
			description: m.description,
		})
	}
	tc.mu.Unlock()

	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })

	var b strings.Builder
	b.WriteString("## Active Team Roster\n")
	if allowCreate {
		b.WriteString("- Member creation by Team Lead (`team_create_member`): allowed.\n")
	} else {
		b.WriteString("- Member creation by Team Lead (`team_create_member`): DISABLED. Coordinate ONLY the user-attached Team Members listed below; do NOT call `team_create_member`.\n")
	}
	if len(entries) == 0 {
		if allowCreate {
			b.WriteString("- Current Team Members: none attached yet (call `team_create_member` when you need a specialist).\n")
		} else {
			b.WriteString("- Current Team Members: none attached yet. Ask the user to attach their specialist chat(s) via '+ Attach Chat' or `/team attach` before delegating.\n")
		}
		return strings.TrimRight(b.String(), "\n"), allowCreate, true
	}
	for _, e := range entries {
		wsLabel := e.root
		if e.hostID != "" {
			wsLabel = e.hostID + ":" + e.root
		}
		if e.description != "" {
			fmt.Fprintf(&b, "- `%s` (id: `%s`, workspace: `%s`): %s\n", e.name, e.memberID, wsLabel, e.description)
		} else {
			fmt.Fprintf(&b, "- `%s` (id: `%s`, workspace: `%s`)\n", e.name, e.memberID, wsLabel)
		}
	}
	return strings.TrimRight(b.String(), "\n"), allowCreate, true
}

// CreateMember creates a new specialist chat session in a granted workspace or
// adopts an existing idle session on behalf of the Team Lead model.
func (tc *teamCoordinator) CreateMember(ctx context.Context, leadMS *managedSession, req agent.TeamCreateMemberReq) (agent.TeamMemberInfo, error) {
	return tc.createOrAttachMember(ctx, leadMS, req, false)
}

func (tc *teamCoordinator) createOrAttachMember(ctx context.Context, leadMS *managedSession, req agent.TeamCreateMemberReq, humanInitiated bool) (agent.TeamMemberInfo, error) {
	if err := requireLeadMode(leadMS); err != nil {
		return agent.TeamMemberInfo{}, err
	}
	if err := tc.EnsureLeadInitialized(ctx, leadMS); err != nil {
		return agent.TeamMemberInfo{}, err
	}
	adoptID := strings.TrimSpace(req.AdoptSessionID)
	rawName := strings.TrimSpace(req.Name)
	rawDesc := strings.TrimSpace(req.Description)

	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return agent.TeamMemberInfo{}, fmt.Errorf("team lead session is not initialized")
	}
	if !humanInitiated && !ts.allowCreateMembers {
		tc.mu.Unlock()
		return agent.TeamMemberInfo{}, fmt.Errorf("creating or adopting Team Members is disabled for this Team Lead (allowCreateMembers=false); coordinate only the user-attached Team Members shown in team_status, or ask the user to attach another chat via '+ Attach Chat' / '/team attach'")
	}
	if adoptID != "" {
		if saved, ok := ts.savedMemberMeta[adoptID]; ok {
			if rawName == "" && saved.Name != "" {
				rawName = saved.Name
			}
			if rawDesc == "" && saved.Description != "" {
				rawDesc = saved.Description
			}
		}
	}
	roleSlug := sanitizeMemberSlug(rawName)
	reqPlan := ts.requirePlanBeforeEdits
	teamID := ts.teamID
	// Ensure unique role name within this team.
	roleSlug = uniqueMemberNameLocked(ts, roleSlug, adoptID)
	tc.mu.Unlock()

	var memberMS *managedSession
	var ws storage.Workspace

	if adoptID != "" {
		if adoptID == leadMS.id {
			return agent.TeamMemberInfo{}, fmt.Errorf("team lead cannot adopt itself as a Team Member")
		}
		tc.mu.Lock()
		adoptTS := tc.teams[adoptID]
		adoptIsActiveLead := adoptTS != nil && (adoptTS.active || len(adoptTS.members) > 0)
		existingAdoptLease := tc.leasedBy[adoptID]
		tc.mu.Unlock()
		if adoptIsActiveLead {
			return agent.TeamMemberInfo{}, fmt.Errorf("cannot adopt another Team Lead session")
		}
		if existingAdoptLease != nil {
			if existingAdoptLease.leadID == leadMS.id {
				return agent.TeamMemberInfo{}, fmt.Errorf("session %q is already attached to this Team Lead as %q", adoptID, existingAdoptLease.name)
			}
			return agent.TeamMemberInfo{}, fmt.Errorf("session %q is already leased by another Team Lead", adoptID)
		}
		adopted, err := tc.srv.lookupSession(adoptID)
		if err != nil {
			return agent.TeamMemberInfo{}, fmt.Errorf("adopt session %q: %w", adoptID, err)
		}
		if adopted.isSideQuestion() {
			return agent.TeamMemberInfo{}, fmt.Errorf("cannot adopt a /btw side-question session")
		}
		if adopted.HasActiveTurn() {
			return agent.TeamMemberInfo{}, fmt.Errorf("session %q has a turn in progress; wait for it to finish before attaching", adoptID)
		}
		if adopted.eng.Runner.InteractionMode() == modes.ModeTeamLead {
			return agent.TeamMemberInfo{}, fmt.Errorf("cannot adopt another Team Lead session")
		}
		ws = adopted.eng.Workspace
		if !tc.isWorkspaceGranted(leadMS.id, ws.Key()) {
			return agent.TeamMemberInfo{}, fmt.Errorf("workspace %q is not granted to this Team Lead; grant the project first", ws.Root)
		}
		tc.mu.Lock()
		if inactiveTS := tc.teams[adoptID]; inactiveTS != nil && !inactiveTS.active && len(inactiveTS.members) == 0 {
			delete(tc.teams, adoptID)
		}
		tc.mu.Unlock()
		memberMS = adopted
	} else {
		targetRoot := strings.TrimSpace(req.WorkspaceRoot)
		targetHost := strings.TrimSpace(req.HostID)
		if targetRoot == "" {
			targetRoot = leadMS.eng.Root
			targetHost = leadMS.eng.Workspace.HostID
		}
		resolvedWS, err := tc.srv.resolveWorkspaceArg(targetHost, targetRoot, "workspace_root")
		if err != nil {
			return agent.TeamMemberInfo{}, err
		}
		if resolvedWS.IsRemote() {
			prof, resolvedID, pErr := tc.srv.lookupRemoteProfile(resolvedWS.HostID)
			if pErr != nil {
				return agent.TeamMemberInfo{}, pErr
			}
			if prof.BrainRemote.Enabled {
				return agent.TeamMemberInfo{}, fmt.Errorf("remote host %q uses brainRemote; disable brainRemote to manage sessions with Team Lead", resolvedID)
			}
			resolvedWS.HostID = resolvedID
		}
		ws = resolvedWS
		if !tc.isWorkspaceGranted(leadMS.id, ws.Key()) {
			return agent.TeamMemberInfo{}, fmt.Errorf("workspace %q is not granted to this Team Lead; ask the user to grant %q via '+ Grant Project' or '/team grant %s'", ws.Root, ws.Root, ws.Root)
		}
	}

	// Check project lock conflict before opening any new session.
	wsKey := ws.Key()
	tc.mu.Lock()
	if holder := tc.projectLocks[wsKey]; holder != "" && holder != leadMS.id {
		tc.mu.Unlock()
		return agent.TeamMemberInfo{}, fmt.Errorf("project %s is currently locked by another Team Lead (%s)", ws.Root, tc.leadTitle(holder))
	}
	tc.mu.Unlock()

	targetMode := strings.ToLower(strings.TrimSpace(req.Mode))
	if targetMode == "" {
		if memberMS != nil {
			cur := memberMS.eng.Runner.InteractionMode()
			if reqPlan && (cur == modes.ModeAgent || cur == modes.ModeDebug) {
				targetMode = modes.ModePlan.String()
			} else if cur != modes.ModeTeamLead {
				targetMode = cur.String()
			}
		}
		if targetMode == "" {
			if reqPlan {
				targetMode = modes.ModePlan.String()
			} else {
				targetMode = modes.ModeAgent.String()
			}
		}
	}
	parsedMode, err := modes.ParseMode(targetMode)
	if err != nil || parsedMode == modes.ModeTeamLead {
		return agent.TeamMemberInfo{}, fmt.Errorf("invalid member mode %q (want ask, plan, agent, or debug)", req.Mode)
	}
	if reqPlan && (parsedMode == modes.ModeAgent || parsedMode == modes.ModeDebug) {
		return agent.TeamMemberInfo{}, fmt.Errorf("require_plan_before_edits is enabled: start member %q in 'plan' or 'ask' mode first, then approve its plan via team_configure_member before switching to %s", roleSlug, parsedMode.String())
	}

	createdNew := false
	var leadMerged *config.Settings
	if leadMS.eng != nil && leadMS.eng.Docs != nil {
		leadMerged = leadMS.eng.Docs.Merged()
	}
	if memberMS == nil {
		// Inherit approval mode ONLY when creating inside Team Lead's own
		// workspace (never escalate privileges onto a separate project).
		inheritYolo := wsKey == leadMS.workspaceKey() && leadMS.eng.Runner.ApprovalMode() == agent.ApprovalYolo
		targetMerged := leadMerged
		if wsDocs, _, relDocs, dErr := tc.srv.openSettingsDocs(ctx, config.ScopeGlobal, ws.HostID, ws.Root); dErr == nil && wsDocs != nil {
			targetMerged = wsDocs.Merged()
			relDocs()
		}
		chatCfg, cfgErr := buildMemberChatSettings(leadMS, targetMerged, req.Orchestrator, req.Provider, req.Model, req.ModeRoutes, req.SystemPrompt)
		if cfgErr != nil {
			return agent.TeamMemberInfo{}, fmt.Errorf("configure Team Member model/prompt: %w", cfgErr)
		}
		title := fmt.Sprintf("[Team] %s", roleSlug)
		opened, _, oErr := tc.srv.openManagedSession(ctx, openManagedParams{
			root:                ws.Root,
			hostID:              ws.HostID,
			mode:                parsedMode.String(),
			yolo:                inheritYolo,
			initialSummary:      title,
			initialChatSettings: chatCfg,
		})
		if oErr != nil {
			return agent.TeamMemberInfo{}, fmt.Errorf("open Team Member session: %w", oErr)
		}
		memberMS = opened
		createdNew = true
	} else {
		// Adopted session: preserve the user's model, Orchestrator routing, and
		// system prompt; adjust only interaction mode when needed for plan gate.
		if err := applyMemberConfiguration(ctx, memberMS, parsedMode, nil, "", "", nil, ""); err != nil {
			return agent.TeamMemberInfo{}, err
		}
	}

	cleanupAbortedMember := func() {
		if !createdNew || memberMS == nil {
			return
		}
		tc.srv.mu.Lock()
		delete(tc.srv.sessions, memberMS.id)
		tc.srv.mu.Unlock()
		_ = memberMS.Close("team member creation aborted")
	}

	scratchRel := ensureTeamWorkspaceDirs(memberMS, teamID, roleSlug, req.RoleCharter)

	tc.mu.Lock()
	ts = tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		cleanupAbortedMember()
		return agent.TeamMemberInfo{}, fmt.Errorf("team lead closed while creating member")
	}
	if existingLease := tc.leasedBy[memberMS.id]; existingLease != nil && existingLease.leadID != leadMS.id {
		tc.mu.Unlock()
		cleanupAbortedMember()
		return agent.TeamMemberInfo{}, fmt.Errorf("session %q is already leased by another Team Lead", memberMS.id)
	}
	if holder := tc.projectLocks[wsKey]; holder != "" && holder != leadMS.id {
		tc.mu.Unlock()
		cleanupAbortedMember()
		return agent.TeamMemberInfo{}, fmt.Errorf("project %s was locked concurrently by another Team Lead", ws.Root)
	}
	desc := sanitizeMemberDescription(rawDesc, req.RoleCharter)
	tc.genSeq++
	recID := memberRecordID(memberMS, memberMS.id)
	lease := &memberLease{
		leadID:         leadMS.id,
		memberID:       memberMS.id,
		recordID:       recID,
		name:           roleSlug,
		description:    desc,
		wsKey:          wsKey,
		hostID:         ws.HostID,
		root:           ws.Root,
		teamScratchRel: scratchRel,
		adopted:        adoptID != "",
		userConfigured: adoptID != "",
		leaseGen:       tc.genSeq,
	}
	ts.members[memberMS.id] = lease
	ts.savedMemberMeta[recID] = memberSnapshotFromLease(lease)
	tc.leasedBy[memberMS.id] = lease
	tc.projectLocks[wsKey] = leadMS.id
	if _, ok := tc.projectTurnGates[wsKey]; !ok {
		tc.projectTurnGates[wsKey] = make(chan struct{}, 1)
	}
	ts.broadcastLocked()
	tc.mu.Unlock()

	// Cancel any temporary-orphan timer now that the session is leased.
	memberMS.mu.Lock()
	memberMS.cancelOrphanTimerLocked()
	memberMS.mu.Unlock()

	tc.persistTeamState(leadMS)
	tc.refreshLeadRosterPrompt(leadMS)
	info := tc.memberInfoSnapshot(memberMS, lease)
	leadMS.emitCurrentStatus()
	memberMS.emitCurrentStatus()
	tc.emitStatusForWorkspace(wsKey)
	return info, nil
}

// ConfigureMember updates a leased member's mode, plan approval, or (for
// Team-Lead-created, non-user-configured members) per-chat Orchestrator/model
// routing. If a human-initiated turn is currently finishing on memberMS, it
// waits cleanly (cancellable via ctx) before reconfiguring.
func (tc *teamCoordinator) ConfigureMember(ctx context.Context, leadMS *managedSession, req agent.TeamConfigureMemberReq) (agent.TeamMemberInfo, error) {
	lease, memberMS, reqPlan, err := tc.lookupOwnedMember(leadMS.id, req.MemberID)
	if err != nil {
		return agent.TeamMemberInfo{}, err
	}
	tc.mu.Lock()
	teamTurnRunning := lease.activeTurn != nil && lease.activeTurn.running
	gen := lease.leaseGen
	tc.mu.Unlock()
	if teamTurnRunning {
		return agent.TeamMemberInfo{}, fmt.Errorf("member %q has a Team Lead turn in progress or queued; call team_wait or stop it before reconfiguring", lease.name)
	}
	if memberMS.HasActiveTurn() {
		if err := memberMS.WaitForTurnIdle(ctx); err != nil {
			return agent.TeamMemberInfo{}, err
		}
	}

	tc.mu.Lock()
	if tc.leasedBy[memberMS.id] != lease || lease.leaseGen != gen {
		tc.mu.Unlock()
		return agent.TeamMemberInfo{}, fmt.Errorf("member %q was detached from the team while waiting for its turn to finish", lease.name)
	}
	userManagedConfig := lease.adopted || lease.userConfigured
	alreadyApproved := lease.planApproved && !req.NewTask
	tc.mu.Unlock()

	targetMode := memberMS.eng.Runner.InteractionMode()
	if rawMode := strings.TrimSpace(req.Mode); rawMode != "" {
		parsed, pErr := modes.ParseMode(rawMode)
		if pErr != nil || parsed == modes.ModeTeamLead {
			return agent.TeamMemberInfo{}, fmt.Errorf("invalid member mode %q (want ask, plan, agent, or debug)", req.Mode)
		}
		targetMode = parsed
	}

	var approvedRel, approvedSHA string
	approveRequested := strings.TrimSpace(req.ApprovePlanPath) != ""
	if approveRequested {
		ws := memberMS.eng.Runner.Workspace()
		if ws == nil {
			return agent.TeamMemberInfo{}, fmt.Errorf("member has no workspace")
		}
		rp, rErr := ws.ResolvePlanTarget(req.ApprovePlanPath, tools.PlanResolveOptions{
			AllowBareName:      true,
			AllowTeam:          true,
			AllowLegacyDocs:    true,
			AllowMigratedRemap: true,
		})
		if rErr != nil {
			return agent.TeamMemberInfo{}, fmt.Errorf("approve_plan_path: %w", rErr)
		}
		data, readErr := rp.Host.ReadFile(rp.AbsPath)
		if readErr != nil {
			return agent.TeamMemberInfo{}, fmt.Errorf("approve_plan_path %q could not be read: %w", rp.DisplayPath, readErr)
		}
		if len(strings.TrimSpace(string(data))) < minApprovedPlanBytes {
			return agent.TeamMemberInfo{}, fmt.Errorf("approve_plan_path %q is empty or too short (< %d bytes) to be a valid plan", rp.DisplayPath, minApprovedPlanBytes)
		}
		sum := sha256.Sum256(data)
		approvedRel = rp.DisplayPath
		approvedSHA = hex.EncodeToString(sum[:])
	}

	if (targetMode == modes.ModeAgent || targetMode == modes.ModeDebug) && reqPlan && !alreadyApproved && !approveRequested {
		plansHint := "~/.sagittarius/plans/<project-slug>/"
		teamHint := ".sagittarius/team/"
		if ws := memberMS.eng.Runner.Workspace(); ws != nil {
			plansHint = ws.PlansDisplayDir() + "/"
			teamHint = ws.ProjectDirName() + "/" + tools.TeamSubdirName + "/"
		}
		return agent.TeamMemberInfo{}, fmt.Errorf("plan approval required before switching member %q to %s: keep member in 'plan' mode to write a plan under %s or %s, inspect the file, and call team_configure_member with approve_plan_path", lease.name, targetMode.String(), plansHint, teamHint)
	}

	reqOrch := req.Orchestrator
	reqProv := req.Provider
	reqModel := req.Model
	reqRoutes := req.ModeRoutes
	reqSysPrompt := req.SystemPrompt
	ignoredUserConfig := false
	if userManagedConfig {
		if reqOrch != nil || strings.TrimSpace(reqProv) != "" || strings.TrimSpace(reqModel) != "" || len(reqRoutes) > 0 || strings.TrimSpace(reqSysPrompt) != "" {
			ignoredUserConfig = true
			reqOrch = nil
			reqProv = ""
			reqModel = ""
			reqRoutes = nil
			reqSysPrompt = ""
		}
	}

	if err := applyMemberConfiguration(ctx, memberMS, targetMode, reqOrch, reqProv, reqModel, reqRoutes, reqSysPrompt); err != nil {
		return agent.TeamMemberInfo{}, err
	}

	rosterChanged := false
	stateChanged := false
	tc.mu.Lock()
	if req.Description != nil {
		nextDesc := sanitizeMemberDescription(*req.Description, "")
		if lease.description != nextDesc {
			lease.description = nextDesc
			rosterChanged = true
			stateChanged = true
		}
	}
	if req.NewTask {
		lease.planApproved = false
		lease.approvedPlanPath = ""
		lease.approvedPlanSHA256 = ""
		stateChanged = true
	}
	if approveRequested {
		lease.planApproved = true
		lease.approvedPlanPath = approvedRel
		lease.approvedPlanSHA256 = approvedSHA
		stateChanged = true
	}
	if stateChanged {
		if ts := tc.teams[leadMS.id]; ts != nil {
			key := lease.recordID
			if key == "" {
				key = lease.memberID
			}
			ts.savedMemberMeta[key] = memberSnapshotFromLease(lease)
		}
	}
	tc.mu.Unlock()

	if stateChanged {
		tc.persistTeamState(leadMS)
	}
	if rosterChanged {
		tc.refreshLeadRosterPrompt(leadMS)
	}
	leadMS.emitCurrentStatus()
	memberMS.emitCurrentStatus()
	info := tc.memberInfoSnapshot(memberMS, lease)
	if ignoredUserConfig {
		info.Note = "model, orchestrator, and system_prompt are managed by the user on this member and were left unchanged"
	}
	return info, nil
}

func (tc *teamCoordinator) UpdateMemberMeta(leadMS *managedSession, memberID, rawName string, rawDesc *string) error {
	if err := requireLeadMode(leadMS); err != nil {
		return err
	}
	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return fmt.Errorf("team lead session is not initialized")
	}
	lease := ts.members[strings.TrimSpace(memberID)]
	if lease == nil {
		tc.mu.Unlock()
		return fmt.Errorf("unknown Team Member %q", memberID)
	}
	if strings.TrimSpace(rawName) != "" {
		slug := sanitizeMemberSlug(rawName)
		lease.name = uniqueMemberNameLocked(ts, slug, lease.memberID)
	}
	if rawDesc != nil {
		lease.description = sanitizeMemberDescription(*rawDesc, "")
	}
	metaKey := lease.recordID
	if metaKey == "" {
		metaKey = lease.memberID
	}
	ts.savedMemberMeta[metaKey] = memberSnapshotFromLease(lease)
	memberSessID := lease.memberID
	tc.mu.Unlock()

	tc.persistTeamState(leadMS)
	tc.refreshLeadRosterPrompt(leadMS)
	tc.emitStatusForSessions([]string{memberSessID, leadMS.id})
	return nil
}

// Send dispatches a prompt (or answers a pending ask_user interaction) on a
// leased Team Member session, enforcing the per-project turn mutex and
// Plan-Before-Edits guardrail.
func (tc *teamCoordinator) Send(ctx context.Context, leadMS *managedSession, req agent.TeamSendReq) (agent.TeamSendResult, error) {
	lease, memberMS, reqPlan, err := tc.lookupOwnedMember(leadMS.id, req.MemberID)
	if err != nil {
		return agent.TeamSendResult{}, err
	}

	// Answering a pending ask_user question on an already-running member turn.
	if strings.TrimSpace(req.InteractionID) != "" {
		return tc.answerMemberAsk(ctx, leadMS, memberMS, lease, req)
	}

	promptText := strings.TrimSpace(req.Prompt)
	if promptText == "" && len(req.Images) == 0 {
		return agent.TeamSendResult{}, fmt.Errorf("team_send requires non-empty prompt (or interaction_id + answer)")
	}

	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return agent.TeamSendResult{}, fmt.Errorf("team lead session is not active")
	}
	if ts.maxMemberTurns > 0 && ts.memberTurnsUsed >= ts.maxMemberTurns {
		used, capTurns := ts.memberTurnsUsed, ts.maxMemberTurns
		tc.mu.Unlock()
		return agent.TeamSendResult{}, fmt.Errorf("team member turn cap reached (%d/%d turns used); summarize progress and check in with the user", used, capTurns)
	}
	teamTurnRunning := lease.activeTurn != nil && lease.activeTurn.running
	gen := lease.leaseGen
	wsKey := lease.wsKey
	gate := tc.projectTurnGates[wsKey]
	if gate == nil {
		gate = make(chan struct{}, 1)
		tc.projectTurnGates[wsKey] = gate
	}
	tc.mu.Unlock()

	if teamTurnRunning {
		return agent.TeamSendResult{}, fmt.Errorf("member %q already has an active or queued Team Lead turn; call team_wait first", lease.name)
	}

	inlineImgs, err := loadMemberPromptImages(memberMS, req.Images)
	if err != nil {
		return agent.TeamSendResult{}, err
	}

	releaseGateFn := func() {
		tc.mu.Lock()
		if tc.projectActiveSID[wsKey] == memberMS.id {
			delete(tc.projectActiveSID, wsKey)
		}
		tc.mu.Unlock()
		select {
		case <-gate:
		default:
		}
	}

	if !req.Wait {
		qCtx, qCancel := context.WithCancel(memberMS.ctx)
		turnRec := &memberTurnRecord{
			gen:       gen,
			startedAt: time.Now(),
			running:   true,
			mode:      memberMS.eng.Runner.InteractionMode().String(),
			provider:  memberMS.eng.Runner.ActiveProviderID(),
			model:     memberMS.eng.Runner.Model(),
		}
		tc.mu.Lock()
		if tc.leasedBy[memberMS.id] != lease || lease.leaseGen != gen {
			tc.mu.Unlock()
			qCancel()
			return agent.TeamSendResult{Status: "taken_over_by_user"}, nil
		}
		if ts := tc.teams[leadMS.id]; ts != nil {
			ts.memberTurnsUsed++
		}
		lease.cancelQueuedLocked()
		lease.queuedCancel = qCancel
		lease.activeTurn = turnRec
		tc.mu.Unlock()
		leadMS.emitCurrentStatus()
		tc.OnSessionTurnStateChanged(leadMS.id)

		go func() {
			defer qCancel()
			if err := memberMS.WaitForTurnIdle(qCtx); err != nil {
				tc.mu.Lock()
				if tc.leasedBy[memberMS.id] == lease && lease.leaseGen == gen && lease.activeTurn == turnRec {
					turnRec.running = false
					turnRec.outcome = "canceled"
					lease.queuedCancel = nil
					if ts := tc.teams[leadMS.id]; ts != nil {
						ts.broadcastLocked()
					}
				}
				tc.mu.Unlock()
				leadMS.emitCurrentStatus()
				tc.OnSessionTurnStateChanged(leadMS.id)
				return
			}
			select {
			case gate <- struct{}{}:
			case <-qCtx.Done():
				tc.mu.Lock()
				if tc.leasedBy[memberMS.id] == lease && lease.leaseGen == gen && lease.activeTurn == turnRec {
					turnRec.running = false
					turnRec.outcome = "canceled"
					lease.queuedCancel = nil
					if ts := tc.teams[leadMS.id]; ts != nil {
						ts.broadcastLocked()
					}
				}
				tc.mu.Unlock()
				leadMS.emitCurrentStatus()
				tc.OnSessionTurnStateChanged(leadMS.id)
				return
			}

			releaseOnce := sync.OnceFunc(releaseGateFn)
			if err := memberMS.WaitForTurnIdle(qCtx); err != nil {
				tc.mu.Lock()
				if tc.leasedBy[memberMS.id] == lease && lease.leaseGen == gen && lease.activeTurn == turnRec {
					turnRec.running = false
					turnRec.outcome = "canceled"
					lease.queuedCancel = nil
					if ts := tc.teams[leadMS.id]; ts != nil {
						ts.broadcastLocked()
					}
				}
				tc.mu.Unlock()
				releaseOnce()
				leadMS.emitCurrentStatus()
				tc.OnSessionTurnStateChanged(leadMS.id)
				return
			}

			// Re-read live mode and plan-gate state after waiting so any human
			// mode switch during the prior turn cannot bypass RequirePlanBeforeEdits.
			liveMode := memberMS.eng.Runner.InteractionMode()
			liveProv := memberMS.eng.Runner.ActiveProviderID()
			liveModel := memberMS.eng.Runner.Model()
			startHistLen := len(memberMS.eng.Runner.History())
			startSnapTurn := 0
			if sm := memberMS.eng.Runner.Snapshots(); sm != nil {
				startSnapTurn = sm.CurrentTurn()
			}

			tc.mu.Lock()
			if tc.leasedBy[memberMS.id] != lease || lease.leaseGen != gen || qCtx.Err() != nil {
				if lease.activeTurn == turnRec {
					turnRec.running = false
					turnRec.outcome = "canceled"
				}
				lease.queuedCancel = nil
				if ts := tc.teams[leadMS.id]; ts != nil {
					ts.broadcastLocked()
				}
				tc.mu.Unlock()
				releaseOnce()
				leadMS.emitCurrentStatus()
				tc.OnSessionTurnStateChanged(leadMS.id)
				return
			}
			planOK := !reqPlan || lease.planApproved || (liveMode != modes.ModeAgent && liveMode != modes.ModeDebug)
			if !planOK {
				if lease.activeTurn == turnRec {
					turnRec.running = false
					turnRec.outcome = "error"
					turnRec.turnErr = fmt.Sprintf("member %q is in %s mode without an approved plan; switch it to 'plan' or 'ask' mode via team_configure_member first", lease.name, liveMode.String())
				}
				lease.queuedCancel = nil
				if ts := tc.teams[leadMS.id]; ts != nil {
					ts.broadcastLocked()
				}
				tc.mu.Unlock()
				releaseOnce()
				leadMS.emitCurrentStatus()
				tc.OnSessionTurnStateChanged(leadMS.id)
				return
			}
			lease.queuedCancel = nil
			turnRec.dispatched = true
			turnRec.mode = liveMode.String()
			turnRec.provider = liveProv
			turnRec.model = liveModel
			turnRec.startHistLen = startHistLen
			turnRec.startSnapTurn = startSnapTurn
			tc.projectActiveSID[wsKey] = memberMS.id
			tc.mu.Unlock()

			turnID, startErr := memberMS.StartTeamPrompt(
				promptText,
				inlineImgs,
				func(finishedTurnID string, streamErr error, userCanceled bool) {
					tc.onMemberTurnFinished(leadMS, memberMS, lease, gen, finishedTurnID, streamErr, userCanceled, releaseOnce)
				},
			)
			if startErr != nil {
				tc.mu.Lock()
				if lease.activeTurn == turnRec {
					turnRec.running = false
					turnRec.outcome = "error"
					turnRec.turnErr = startErr.Error()
					if ts := tc.teams[leadMS.id]; ts != nil {
						ts.broadcastLocked()
					}
				}
				tc.mu.Unlock()
				releaseOnce()
				leadMS.emitCurrentStatus()
				tc.OnSessionTurnStateChanged(leadMS.id)
				return
			}
			tc.mu.Lock()
			if lease.activeTurn == turnRec {
				turnRec.turnID = turnID
			}
			tc.mu.Unlock()
			leadMS.emitCurrentStatus()
		}()

		return agent.TeamSendResult{Status: "running"}, nil
	}

	// Synchronous wait=true path: wait for any in-flight human turn on memberMS
	// and acquire the per-project turn gate (cancellable by Team Lead Pause/Stop).
	if memberMS.HasActiveTurn() {
		if err := memberMS.WaitForTurnIdle(ctx); err != nil {
			return agent.TeamSendResult{}, err
		}
	}
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return agent.TeamSendResult{}, ctx.Err()
	}

	gateReleased := false
	releaseGateOnce := sync.OnceFunc(releaseGateFn)
	defer func() {
		if !gateReleased {
			releaseGateOnce()
		}
	}()

	if memberMS.HasActiveTurn() {
		if err := memberMS.WaitForTurnIdle(ctx); err != nil {
			return agent.TeamSendResult{}, err
		}
	}

	// Re-read live mode and history snapshot after waiting on human turns / gate.
	liveMode := memberMS.eng.Runner.InteractionMode()
	liveProv := memberMS.eng.Runner.ActiveProviderID()
	liveModel := memberMS.eng.Runner.Model()
	startHistLen := len(memberMS.eng.Runner.History())
	startSnapTurn := 0
	if sm := memberMS.eng.Runner.Snapshots(); sm != nil {
		startSnapTurn = sm.CurrentTurn()
	}

	// Re-verify lease fencing token, turn cap, and plan-gate after waiting.
	tc.mu.Lock()
	if tc.leasedBy[memberMS.id] != lease || lease.leaseGen != gen {
		tc.mu.Unlock()
		return agent.TeamSendResult{Status: "taken_over_by_user"}, nil
	}
	ts = tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return agent.TeamSendResult{}, fmt.Errorf("team lead session is not active")
	}
	if ts.maxMemberTurns > 0 && ts.memberTurnsUsed >= ts.maxMemberTurns {
		used, capTurns := ts.memberTurnsUsed, ts.maxMemberTurns
		tc.mu.Unlock()
		return agent.TeamSendResult{}, fmt.Errorf("team member turn cap reached (%d/%d turns used); summarize progress and check in with the user", used, capTurns)
	}
	planOK := !reqPlan || lease.planApproved || (liveMode != modes.ModeAgent && liveMode != modes.ModeDebug)
	if !planOK {
		tc.mu.Unlock()
		return agent.TeamSendResult{}, fmt.Errorf("member %q is in %s mode without an approved plan; switch it to 'plan' or 'ask' mode via team_configure_member first", lease.name, liveMode.String())
	}
	ts.memberTurnsUsed++
	turnRec := &memberTurnRecord{
		gen:           gen,
		startedAt:     time.Now(),
		startHistLen:  startHistLen,
		startSnapTurn: startSnapTurn,
		running:       true,
		dispatched:    true,
		mode:          liveMode.String(),
		provider:      liveProv,
		model:         liveModel,
	}
	lease.activeTurn = turnRec
	tc.projectActiveSID[wsKey] = memberMS.id
	tc.mu.Unlock()

	turnID, startErr := memberMS.StartTeamPrompt(
		promptText,
		inlineImgs,
		func(finishedTurnID string, streamErr error, userCanceled bool) {
			tc.onMemberTurnFinished(leadMS, memberMS, lease, gen, finishedTurnID, streamErr, userCanceled, releaseGateOnce)
		},
	)
	if startErr != nil {
		tc.mu.Lock()
		if lease.activeTurn == turnRec {
			lease.activeTurn = nil
		}
		tc.mu.Unlock()
		return agent.TeamSendResult{}, startErr
	}
	gateReleased = true // ownership transferred to runSupervisedTurn's completion callback

	tc.mu.Lock()
	if lease.activeTurn == turnRec {
		turnRec.turnID = turnID
	}
	tc.mu.Unlock()
	leadMS.emitCurrentStatus()

	return tc.awaitSingleMember(ctx, leadMS, memberMS, lease, gen)
}

func (tc *teamCoordinator) answerMemberAsk(
	ctx context.Context,
	leadMS, memberMS *managedSession,
	lease *memberLease,
	req agent.TeamSendReq,
) (agent.TeamSendResult, error) {
	askID := strings.TrimSpace(req.InteractionID)
	ansText := strings.TrimSpace(req.Answer)
	if ansText == "" {
		ansText = strings.TrimSpace(req.Prompt)
	}
	kind, ok := memberMS.PendingInteractionKind(askID)
	if !ok || kind != protocol.InteractionAsk {
		var savedQ *session.TeamQuestionSnapshot
		tc.mu.Lock()
		if lease.activeTurn != nil && lease.activeTurn.activeAskID == askID {
			lease.activeTurn.question = nil
			lease.activeTurn.activeAskID = ""
		}
		if lease.savedQuestion != nil {
			qCopy := *lease.savedQuestion
			savedQ = &qCopy
			lease.savedQuestion = nil
		}
		tc.mu.Unlock()
		// Reboot-safe fallback: if the daemon restarted while paused on a member
		// ask_user question, the ephemeral interaction_id is gone and the member
		// is now idle. Dispatch the Team Lead's answer as a normal follow-up turn.
		if savedQ != nil && !memberMS.HasActiveTurn() && ansText != "" {
			tc.persistTeamState(leadMS)
			followUp := req
			followUp.InteractionID = ""
			followUp.Answer = ""
			followUp.Prompt = fmt.Sprintf("Answer to your previous question (%s):\n%s\n\nContinue your task.", savedQ.Question, ansText)
			return tc.Send(ctx, leadMS, followUp)
		}
		return agent.TeamSendResult{}, fmt.Errorf("unknown or already-resolved member question %q", askID)
	}
	tc.mu.Lock()
	gen := lease.leaseGen
	if lease.activeTurn != nil && lease.activeTurn.activeAskID == askID {
		lease.activeTurn.question = nil
		lease.activeTurn.activeAskID = ""
	}
	lease.savedQuestion = nil
	tc.mu.Unlock()

	if err := memberMS.resolveAsk(askID, protocol.AskAnswerPayload{Index: -1, Text: ansText}, "team_lead", false); err != nil {
		return agent.TeamSendResult{}, err
	}
	if !req.Wait {
		return agent.TeamSendResult{Status: "running"}, nil
	}
	return tc.awaitSingleMember(ctx, leadMS, memberMS, lease, gen)
}

func (tc *teamCoordinator) awaitSingleMember(
	ctx context.Context,
	leadMS, memberMS *managedSession,
	lease *memberLease,
	gen uint64,
) (agent.TeamSendResult, error) {
	for {
		tc.mu.Lock()
		ts := tc.teams[leadMS.id]
		if ts == nil || tc.leasedBy[memberMS.id] != lease || lease.leaseGen != gen {
			tc.mu.Unlock()
			return agent.TeamSendResult{Status: "taken_over_by_user"}, nil
		}
		waitCh := ts.notifyCh
		tr := lease.activeTurn
		if tr == nil {
			tc.mu.Unlock()
			return agent.TeamSendResult{Status: "completed"}, nil
		}
		if tr.question != nil {
			qCopy := *tr.question
			tc.mu.Unlock()
			return agent.TeamSendResult{
				Status:   "question",
				TurnID:   tr.turnID,
				Question: &qCopy,
			}, nil
		}
		if !tr.running {
			tr.reported = true
			res := buildSendResultFromRecord(lease, tr)
			tc.mu.Unlock()
			return res, nil
		}
		tc.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			tc.mu.Lock()
			t, ok := teamTurnCancel{}, false
			if tc.leasedBy[memberMS.id] == lease && lease.leaseGen == gen {
				t, ok = claimedTeamTurnCancelLocked(memberMS.id, lease)
			}
			tc.mu.Unlock()
			if ok {
				memberMS.CancelTurn(t.turnID)
			}
			return agent.TeamSendResult{}, ctx.Err()
		}
	}
}

// Wait blocks until one ("any") or all ("all") targeted Team Members finish
// their active turn, ask a question, or hit the bounded wait window.
func (tc *teamCoordinator) Wait(ctx context.Context, leadMS *managedSession, req agent.TeamWaitReq) (agent.TeamWaitResult, error) {
	waitAll := strings.EqualFold(strings.TrimSpace(req.WaitFor), "all")
	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = defaultTeamWaitTimeoutSeconds
	}
	if timeoutSec > maxTeamWaitTimeoutSeconds {
		timeoutSec = maxTeamWaitTimeoutSeconds
	}
	timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer timer.Stop()

	filterSet := make(map[string]bool, len(req.MemberIDs))
	for _, id := range req.MemberIDs {
		filterSet[strings.ToLower(strings.TrimSpace(id))] = true
	}

	type watchedMember struct {
		id   string
		name string
		gen  uint64
	}
	tc.mu.Lock()
	initTS := tc.teams[leadMS.id]
	if initTS == nil {
		tc.mu.Unlock()
		return agent.TeamWaitResult{}, fmt.Errorf("team lead session is not active")
	}
	watched := make([]watchedMember, 0, len(initTS.members))
	for _, m := range initTS.members {
		if len(filterSet) > 0 && !filterSet[strings.ToLower(m.memberID)] && !filterSet[strings.ToLower(m.name)] {
			continue
		}
		watched = append(watched, watchedMember{id: m.memberID, name: m.name, gen: m.leaseGen})
	}
	sort.Slice(watched, func(i, j int) bool { return watched[i].name < watched[j].name })
	tc.mu.Unlock()

	for {
		tc.mu.Lock()
		ts := tc.teams[leadMS.id]
		if ts == nil {
			tc.mu.Unlock()
			return agent.TeamWaitResult{}, fmt.Errorf("team lead session is not active")
		}
		waitCh := ts.notifyCh
		var items []agent.TeamWaitItem
		runningCount := 0
		readyCount := 0
		var activeLeases []*memberLease

		for _, w := range watched {
			m := ts.members[w.id]
			if m == nil || m.leaseGen != w.gen {
				readyCount++
				items = append(items, agent.TeamWaitItem{
					MemberID:   w.id,
					MemberName: w.name,
					Status:     "taken_over_by_user",
				})
				continue
			}
			activeLeases = append(activeLeases, m)
			item := snapshotWaitItemLocked(m)
			if item.Status == "running" || item.Status == "waiting_approval" {
				runningCount++
			} else if m.activeTurn != nil && (!m.activeTurn.reported || m.activeTurn.question != nil) {
				readyCount++
			}
			items = append(items, item)
		}
		doneWaiting := len(watched) == 0 || runningCount == 0 || (!waitAll && readyCount > 0)
		persistConsumed := false
		if doneWaiting {
			for _, m := range activeLeases {
				if m.activeTurn != nil && !m.activeTurn.running && m.activeTurn.question == nil {
					if !m.activeTurn.reported {
						persistConsumed = true
					}
					m.activeTurn.reported = true
				}
			}
			if len(ts.pendingResults) > 0 {
				var remaining []session.TeamPendingResultSnapshot
				for _, pr := range ts.pendingResults {
					if len(filterSet) > 0 && !filterSet[strings.ToLower(pr.MemberSessionID)] && !filterSet[strings.ToLower(pr.MemberName)] {
						remaining = append(remaining, pr)
						continue
					}
					persistConsumed = true
					items = append(items, agent.TeamWaitItem{
						MemberID:   pr.MemberSessionID,
						MemberName: pr.MemberName,
						Status:     "completed",
						Response:   pr.Response,
						DaemonVerified: &agent.DaemonVerifiedTurnFacts{
							MemberID:       pr.MemberSessionID,
							MemberName:     pr.MemberName,
							ChangedFiles:   append([]string(nil), pr.ChangedFiles...),
							PlanPath:       pr.PlanPath,
							PlanSHA256:     pr.PlanSHA256,
							TurnOutcome:    pr.Outcome,
							TurnError:      pr.TurnError,
							ReplySpillPath: pr.SpillPath,
						},
					})
				}
				ts.pendingResults = remaining
			}
		}
		tc.mu.Unlock()

		if doneWaiting {
			if persistConsumed {
				tc.persistTeamState(leadMS)
			}
			return agent.TeamWaitResult{TimedOut: false, Items: items}, nil
		}

		select {
		case <-waitCh:
		case <-timer.C:
			return tc.snapshotTimedOutWait(leadMS.id, filterSet), nil
		case <-ctx.Done():
			tc.OnLeadCancel(leadMS.id)
			return agent.TeamWaitResult{}, ctx.Err()
		}
	}
}

func (tc *teamCoordinator) snapshotTimedOutWait(leadID string, filterSet map[string]bool) agent.TeamWaitResult {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	ts := tc.teams[leadID]
	if ts == nil {
		return agent.TeamWaitResult{TimedOut: true}
	}
	var items []agent.TeamWaitItem
	for _, m := range ts.members {
		if len(filterSet) > 0 && !filterSet[strings.ToLower(m.memberID)] && !filterSet[strings.ToLower(m.name)] {
			continue
		}
		items = append(items, snapshotWaitItemLocked(m))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].MemberName < items[j].MemberName })
	return agent.TeamWaitResult{TimedOut: true, Items: items}
}

// ReleaseMember stops an active member turn (stop_only=true) or releases the
// lease on one or all Team Members so the user regains manual control.
func (tc *teamCoordinator) ReleaseMember(_ context.Context, leadMS *managedSession, req agent.TeamReleaseMemberReq) error {
	ref := strings.TrimSpace(req.MemberID)
	if ref == "" {
		return fmt.Errorf("member_id is required")
	}
	releaseAll := strings.EqualFold(ref, "all")

	var targetIDs []string
	var cancelTargets []teamTurnCancel
	var affectedWS []string
	var detachedConfirmIDs []string
	wsSeen := make(map[string]bool)

	tc.mu.Lock()
	ts := tc.teams[leadMS.id]
	if ts == nil {
		tc.mu.Unlock()
		return nil
	}
	for mid, m := range ts.members {
		if releaseAll || mid == ref || strings.EqualFold(m.name, ref) {
			targetIDs = append(targetIDs, mid)
			m.cancelQueuedLocked()
			if t, ok := claimedTeamTurnCancelLocked(mid, m); ok {
				cancelTargets = append(cancelTargets, t)
			}
			if !req.StopOnly {
				tc.genSeq++
				m.leaseGen = tc.genSeq
				detachedConfirmIDs = append(detachedConfirmIDs, m.drainMirroredConfirmsLocked()...)
				delete(ts.members, mid)
				delete(tc.leasedBy, mid)
				if !wsSeen[m.wsKey] {
					wsSeen[m.wsKey] = true
					affectedWS = append(affectedWS, m.wsKey)
				}
			}
		}
	}
	if !req.StopOnly {
		tc.recomputeProjectLocksLocked(leadMS.id)
		ts.broadcastLocked()
	}
	tc.mu.Unlock()

	if len(targetIDs) == 0 && !releaseAll {
		return fmt.Errorf("unknown Team Member %q", ref)
	}
	if !req.StopOnly {
		tc.emitDetachedConfirms(leadMS.id, detachedConfirmIDs, "released")
	}
	// Only the Team Lead's own dispatched turns are stopped; a human turn on a
	// cooperatively controlled member keeps running.
	tc.cancelClaimedTeamTurns(cancelTargets)
	for _, mid := range targetIDs {
		if ms, err := tc.srv.lookupSession(mid); err == nil {
			ms.mu.Lock()
			ms.maybeArmOrphanTimerLocked()
			ms.mu.Unlock()
		}
	}
	if !req.StopOnly {
		tc.persistTeamState(leadMS)
		tc.refreshLeadRosterPrompt(leadMS)
	}
	tc.emitStatusForSessions(append(targetIDs, leadMS.id))
	for _, wsKey := range affectedWS {
		tc.emitStatusForWorkspace(wsKey)
	}
	return nil
}

// TakeOver handles human manual takeover of a leased member session or forced
// project-lock release from GUI / TUI.
func (tc *teamCoordinator) TakeOver(_ context.Context, in protocol.TeamTakeOverParams) (protocol.TeamTakeOverResult, error) {
	if strings.TrimSpace(in.UnlockRoot) != "" {
		ws, err := tc.srv.resolveWorkspaceArg(in.HostID, in.UnlockRoot, "unlockRoot")
		if err != nil {
			return protocol.TeamTakeOverResult{}, err
		}
		if ws.IsRemote() {
			if _, resolvedID, pErr := tc.srv.lookupRemoteProfile(ws.HostID); pErr == nil {
				ws.HostID = resolvedID
			}
		}
		wsKey := ws.Key()
		var notifyIDs []string
		var detachedConfirmIDs []string
		var cancelTargets []teamTurnCancel
		tc.mu.Lock()
		leadID := tc.projectLocks[wsKey]
		if leadID != "" {
			delete(tc.projectLocks, wsKey)
			notifyIDs = append(notifyIDs, leadID)
			if ts := tc.teams[leadID]; ts != nil {
				for mid, m := range ts.members {
					if m.wsKey == wsKey {
						m.cancelQueuedLocked()
						if t, ok := claimedTeamTurnCancelLocked(mid, m); ok && in.CancelTurn {
							cancelTargets = append(cancelTargets, t)
						}
						tc.genSeq++
						m.leaseGen = tc.genSeq
						detachedConfirmIDs = append(detachedConfirmIDs, m.drainMirroredConfirmsLocked()...)
						delete(ts.members, mid)
						delete(tc.leasedBy, mid)
						notifyIDs = append(notifyIDs, mid)
					}
				}
				ts.broadcastLocked()
			}
		}
		tc.mu.Unlock()
		tc.emitDetachedConfirms(leadID, detachedConfirmIDs, "takeover")
		tc.cancelClaimedTeamTurns(cancelTargets)
		for _, id := range notifyIDs {
			if id == leadID {
				continue
			}
			if ms, err := tc.srv.lookupSession(id); err == nil {
				ms.mu.Lock()
				ms.maybeArmOrphanTimerLocked()
				ms.mu.Unlock()
			}
		}
		if leadID != "" {
			if leadMS, err := tc.srv.lookupSession(leadID); err == nil {
				tc.persistTeamState(leadMS)
				tc.refreshLeadRosterPrompt(leadMS)
			}
		}
		tc.emitStatusForSessions(notifyIDs)
		tc.emitStatusForWorkspace(wsKey)
		return protocol.TeamTakeOverResult{OK: true}, nil
	}

	sid := strings.TrimSpace(in.SessionID)
	ms, err := tc.srv.lookupSession(sid)
	if err != nil {
		return protocol.TeamTakeOverResult{}, err
	}

	var leadID, wsKey string
	var detachedConfirmIDs []string
	var cancelTarget teamTurnCancel
	hasCancelTarget := false
	tc.mu.Lock()
	lease := tc.leasedBy[sid]
	if lease != nil {
		lease.cancelQueuedLocked()
		cancelTarget, hasCancelTarget = claimedTeamTurnCancelLocked(sid, lease)
		leadID = lease.leadID
		wsKey = lease.wsKey
		tc.genSeq++
		lease.leaseGen = tc.genSeq
		detachedConfirmIDs = lease.drainMirroredConfirmsLocked()
		delete(tc.leasedBy, sid)
		if ts := tc.teams[leadID]; ts != nil {
			delete(ts.members, sid)
			tc.recomputeProjectLocksLocked(leadID)
			ts.broadcastLocked()
		}
	}
	tc.mu.Unlock()

	tc.emitDetachedConfirms(leadID, detachedConfirmIDs, "takeover")

	// CancelTurn on takeover stops only the Team Lead's dispatched turn; a
	// human turn already running on the member is the user's own work.
	if in.CancelTurn && hasCancelTarget {
		ms.CancelTurn(cancelTarget.turnID)
	}
	ms.mu.Lock()
	ms.maybeArmOrphanTimerLocked()
	ms.mu.Unlock()

	if leadID != "" {
		if leadMS, err := tc.srv.lookupSession(leadID); err == nil {
			tc.persistTeamState(leadMS)
			tc.refreshLeadRosterPrompt(leadMS)
		}
		tc.emitStatusForSessions([]string{leadID})
	}
	if wsKey != "" {
		tc.emitStatusForWorkspace(wsKey)
	}
	snap := ms.statusSnapshot()
	ms.emit(protocol.Event{Type: protocol.EventStatus, Status: &snap})
	return protocol.TeamTakeOverResult{OK: true, Status: &snap}, nil
}

// ReadGrantedFile allows the ModeAsk /goal Evaluator on a Team Lead session to
// inspect text files and screenshots inside any workspace granted to that Team Lead.
func (tc *teamCoordinator) ReadGrantedFile(ctx context.Context, leadMS *managedSession, hostID, workspaceRoot, relPath string) (string, []provider.InlineData, error) {
	ws, err := tc.srv.resolveWorkspaceArg(hostID, workspaceRoot, "workspace_root")
	if err != nil {
		return "", nil, err
	}
	if ws.IsRemote() {
		if _, resolvedID, pErr := tc.srv.lookupRemoteProfile(ws.HostID); pErr == nil {
			ws.HostID = resolvedID
		}
	}
	if !tc.isWorkspaceGranted(leadMS.id, ws.Key()) {
		return "", nil, fmt.Errorf("workspace %q is not granted to this Team Lead", ws.Root)
	}
	host, releaseHost, hErr := tc.hostForGrantedWorkspace(ctx, leadMS, ws)
	if hErr != nil {
		return "", nil, hErr
	}
	defer releaseHost()

	toolWS, err := tools.NewWorkspace(ws.Root, host)
	if err != nil {
		return "", nil, err
	}
	if absPlansDir, slug, pErr := storage.EnsureProjectPlansDir(ws.Key()); pErr == nil {
		toolWS.ConfigurePlansDir(absPlansDir, config.FormatGlobalDirDisplay(absPlansDir), slug, tools.LocalHost{}, false)
	}
	absPath, readHost, _, _, _, err := toolWS.ResolveFileIO(relPath, false)
	if err != nil {
		return "", nil, err
	}
	if promptimg.IsImageExtension(absPath) {
		fi, sErr := readHost.Stat(absPath)
		if sErr != nil {
			return "", nil, sErr
		}
		if fi.Size() > promptimg.DefaultMaxBytes {
			return "", nil, fmt.Errorf("image %q is %d bytes (max %d)", relPath, fi.Size(), promptimg.DefaultMaxBytes)
		}
		raw, rErr := readHost.ReadFile(absPath)
		if rErr != nil {
			return "", nil, rErr
		}
		mimeType, w, h, vErr := promptimg.SniffAndValidate("", raw)
		if vErr != nil {
			return "", nil, vErr
		}
		return fmt.Sprintf("[Loaded image %s (%s, %dx%d, %d bytes)]", relPath, mimeType, w, h, len(raw)), []provider.InlineData{{
			MIMEType: mimeType,
			Data:     raw,
			Width:    w,
			Height:   h,
		}}, nil
	}
	content, truncated, rErr := tools.ReadFileCapped(readHost, absPath, maxTeamEvalReadBytes)
	if rErr != nil {
		return "", nil, rErr
	}
	if truncated {
		content += "\n\n[Truncated at 512 KiB]"
	}
	return content, nil, nil
}

func (tc *teamCoordinator) hostForGrantedWorkspace(ctx context.Context, leadMS *managedSession, ws storage.Workspace) (tools.Host, func(), error) {
	wsKey := ws.Key()
	if leadMS != nil && leadMS.workspaceKey() == wsKey && leadMS.eng != nil && leadMS.eng.Runner != nil {
		return leadMS.eng.Runner.Host(), func() {}, nil
	}
	tc.srv.mu.Lock()
	for _, ms := range tc.srv.sessions {
		if ms.workspaceKey() == wsKey && ms.eng != nil && ms.eng.Runner != nil {
			h := ms.eng.Runner.Host()
			tc.srv.mu.Unlock()
			return h, func() {}, nil
		}
	}
	tc.srv.mu.Unlock()

	if ws.IsRemote() {
		if tc.srv.remotePool == nil {
			return nil, nil, fmt.Errorf("remote host pool unavailable for granted workspace %s", ws.Root)
		}
		prof, resolvedID, pErr := tc.srv.lookupRemoteProfile(ws.HostID)
		if pErr != nil {
			return nil, nil, pErr
		}
		ws.HostID = resolvedID
		lease, lErr := tc.srv.remotePool.Acquire(ctx, remote.AcquireRequest{
			HostID:    ws.HostID,
			Root:      ws.Root,
			RunAsUser: tc.srv.resolveRunAsUser(ws.Key()),
			Profile:   prof,
			Policy:    tc.srv.hostPolicyFor(ws.Key()),
		})
		if lErr != nil {
			return nil, nil, fmt.Errorf("connect remote workspace %s:%s: %w", ws.HostID, ws.Root, lErr)
		}
		return lease, lease.Release, nil
	}
	if runAsUser := tc.srv.resolveRunAsUser(wsKey); runAsUser != "" {
		if tc.srv.sudoPool == nil {
			return nil, nil, fmt.Errorf("sudo host pool unavailable for granted workspace %s", ws.Root)
		}
		lease, lErr := tc.srv.sudoPool.Acquire(ctx, ws.Root, runAsUser, tc.srv.hostPolicyFor(wsKey))
		if lErr != nil {
			return nil, nil, fmt.Errorf("acquire sudo host for %s: %w", ws.Root, lErr)
		}
		return lease, lease.Release, nil
	}
	return tools.LocalHost{}, func() {}, nil
}

// OnLeadCancel cascades user Stop / CancelTurn from a Team Lead session down to
// its leased Team Members: queued wait=false sends are dropped and dispatched
// Team turns are cancelled by ID. Human-initiated turns on cooperatively
// controlled members are left running (AD-309).
func (tc *teamCoordinator) OnLeadCancel(leadSessionID string) {
	if tc == nil || leadSessionID == "" {
		return
	}
	var targets []teamTurnCancel
	tc.mu.Lock()
	if ts := tc.teams[leadSessionID]; ts != nil {
		for mid, m := range ts.members {
			m.cancelQueuedLocked()
			if t, ok := claimedTeamTurnCancelLocked(mid, m); ok {
				targets = append(targets, t)
			}
		}
		ts.broadcastLocked()
	}
	tc.mu.Unlock()

	tc.cancelClaimedTeamTurns(targets)
}

// OnMemberAskRequested routes an ask_user prompt on a leased member to its
// Team Lead by waking any waiting team_send / team_wait call immediately.
func (tc *teamCoordinator) OnMemberAskRequested(memberID string, payload protocol.InteractionPayload) {
	if tc == nil {
		return
	}
	var leadID string
	tc.mu.Lock()
	lease := tc.leasedBy[memberID]
	if lease != nil {
		leadID = lease.leadID
		// Only mirror questions raised by a dispatched Team turn; a human turn
		// on a cooperatively controlled member is answered by the human.
		if lease.activeTurn.claimedTeamTurn() {
			opts := make([]string, 0, len(payload.Options))
			for _, o := range payload.Options {
				if o.Description != "" {
					opts = append(opts, fmt.Sprintf("%s — %s", o.Label, o.Description))
				} else {
					opts = append(opts, o.Label)
				}
			}
			recLabel := ""
			if payload.Recommended >= 0 && payload.Recommended < len(payload.Options) {
				recLabel = payload.Options[payload.Recommended].Label
			}
			lease.activeTurn.activeAskID = payload.InteractionID
			lease.activeTurn.question = &agent.TeamQuestionPrompt{
				InteractionID: payload.InteractionID,
				Question:      payload.Question,
				Options:       opts,
				Recommended:   recLabel,
			}
		}
		if ts := tc.teams[leadID]; ts != nil {
			ts.broadcastLocked()
		}
	}
	tc.mu.Unlock()

	if leadID != "" {
		tc.emitStatusForSessions([]string{leadID})
	}
}

// OnMemberAskResolved clears a pending member ask_user prompt when it resolves,
// times out, or cancels so team_wait / team_send never report an expired question.
func (tc *teamCoordinator) OnMemberAskResolved(memberID, interactionID string) {
	if tc == nil || memberID == "" {
		return
	}
	var leadID string
	tc.mu.Lock()
	if lease := tc.leasedBy[memberID]; lease != nil && lease.activeTurn != nil {
		if interactionID == "" || lease.activeTurn.activeAskID == interactionID {
			lease.activeTurn.question = nil
			lease.activeTurn.activeAskID = ""
			leadID = lease.leadID
			if ts := tc.teams[leadID]; ts != nil {
				ts.broadcastLocked()
			}
		}
	}
	tc.mu.Unlock()
	if leadID != "" {
		tc.emitStatusForSessions([]string{leadID})
	}
}

// OnMemberConfirmRequested bubbles a human-only ConfirmTool interaction from a
// leased member onto the Team Lead's status snapshot and live event stream.
func (tc *teamCoordinator) OnMemberConfirmRequested(memberID, _ string, payload protocol.InteractionPayload) {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	lease := tc.leasedBy[memberID]
	var leadID, memberName string
	if lease != nil {
		leadID = lease.leadID
		memberName = lease.name
		if lease.mirroredConfirms == nil {
			lease.mirroredConfirms = make(map[string]struct{})
		}
		lease.mirroredConfirms[payload.InteractionID] = struct{}{}
		lease.pendingConfirmCount = len(lease.mirroredConfirms)
		if ts := tc.teams[leadID]; ts != nil {
			ts.broadcastLocked()
		}
	}
	tc.mu.Unlock()
	if leadID == "" {
		return
	}
	leadMS, err := tc.srv.lookupSession(leadID)
	if err != nil {
		return
	}
	mirrored := payload
	mirrored.SessionID = memberID
	mirrored.MemberName = memberName
	// Omit member's TurnID so clients attached to leadMS do not latch the
	// member's turn ID as the Lead's own activeTurnId.
	leadMS.emit(protocol.Event{
		Type:        protocol.EventInteractionRequest,
		Interaction: &mirrored,
	})
	leadMS.emitCurrentStatus()
}

// OnMemberConfirmResolved clears a mirrored ConfirmTool interaction on the Team
// Lead stream once resolved by the human operator (or timeout/cancel).
func (tc *teamCoordinator) OnMemberConfirmResolved(memberID, interactionID, decision, by string) {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	lease := tc.leasedBy[memberID]
	var leadID string
	var wasMirrored bool
	if lease != nil {
		if _, ok := lease.mirroredConfirms[interactionID]; ok {
			delete(lease.mirroredConfirms, interactionID)
			wasMirrored = true
		}
		lease.pendingConfirmCount = len(lease.mirroredConfirms)
		if wasMirrored {
			leadID = lease.leadID
			if ts := tc.teams[leadID]; ts != nil {
				ts.broadcastLocked()
			}
		}
	}
	tc.mu.Unlock()
	if leadID == "" {
		return
	}
	if leadMS, err := tc.srv.lookupSession(leadID); err == nil {
		leadMS.emit(protocol.Event{
			Type:          protocol.EventInteractionResolved,
			InteractionID: interactionID,
			Decision:      decision,
			AnsweredBy:    by,
		})
		leadMS.emitCurrentStatus()
	}
}

func (tc *teamCoordinator) emitDetachedConfirms(leadID string, ids []string, by string) {
	if tc == nil || leadID == "" || len(ids) == 0 {
		return
	}
	leadMS, err := tc.srv.lookupSession(leadID)
	if err != nil {
		return
	}
	for _, id := range ids {
		leadMS.emit(protocol.Event{
			Type:          protocol.EventInteractionResolved,
			InteractionID: id,
			Decision:      protocol.DecisionDeny,
			AnsweredBy:    by,
		})
	}
	leadMS.emitCurrentStatus()
}

// OnSessionClosing cleans up all Team Lead state, member leases, and project
// locks when a session closes, archives, deletes, or runs /clear.
func (tc *teamCoordinator) OnSessionClosing(sessionID string) {
	if tc == nil || sessionID == "" {
		return
	}
	var releasedMembers []string
	var cancelTargets []teamTurnCancel
	var affectedWS []string
	var notifySessions []string
	wsSeen := make(map[string]bool)

	tc.mu.Lock()
	// Case 1: closing session was a Team Lead.
	if ts, ok := tc.teams[sessionID]; ok {
		for mid, m := range ts.members {
			m.cancelQueuedLocked()
			if t, ok := claimedTeamTurnCancelLocked(mid, m); ok {
				cancelTargets = append(cancelTargets, t)
			}
			tc.genSeq++
			m.leaseGen = tc.genSeq
			delete(tc.leasedBy, mid)
			releasedMembers = append(releasedMembers, mid)
			notifySessions = append(notifySessions, mid)
			if !wsSeen[m.wsKey] {
				wsSeen[m.wsKey] = true
				affectedWS = append(affectedWS, m.wsKey)
			}
		}
		for wsKey, holder := range tc.projectLocks {
			if holder == sessionID {
				delete(tc.projectLocks, wsKey)
				if !wsSeen[wsKey] {
					wsSeen[wsKey] = true
					affectedWS = append(affectedWS, wsKey)
				}
			}
		}
		cancelTeamDrainLocked(ts)
		ts.broadcastLocked()
		delete(tc.teams, sessionID)
	}
	// Case 2: closing session was a leased Team Member.
	var closedMemberLeadID string
	var closedConfirmIDs []string
	if lease, ok := tc.leasedBy[sessionID]; ok {
		lease.cancelQueuedLocked()
		tc.genSeq++
		lease.leaseGen = tc.genSeq
		closedConfirmIDs = lease.drainMirroredConfirmsLocked()
		delete(tc.leasedBy, sessionID)
		closedMemberLeadID = lease.leadID
		notifySessions = append(notifySessions, lease.leadID)
		if !wsSeen[lease.wsKey] {
			wsSeen[lease.wsKey] = true
			affectedWS = append(affectedWS, lease.wsKey)
		}
		if ts := tc.teams[lease.leadID]; ts != nil {
			delete(ts.members, sessionID)
			tc.recomputeProjectLocksLocked(lease.leadID)
			ts.broadcastLocked()
		}
	}
	tc.mu.Unlock()

	if closedMemberLeadID != "" && (tc.srv == nil || !tc.srv.closed.Load()) {
		tc.emitDetachedConfirms(closedMemberLeadID, closedConfirmIDs, "closed")
		if leadMS, err := tc.srv.lookupSession(closedMemberLeadID); err == nil {
			tc.persistTeamState(leadMS)
			tc.refreshLeadRosterPrompt(leadMS)
		}
	}

	// Closing a Team Lead stops only its dispatched Team turns; human turns on
	// released members keep running.
	tc.cancelClaimedTeamTurns(cancelTargets)
	for _, mid := range releasedMembers {
		if ms, err := tc.srv.lookupSession(mid); err == nil {
			ms.mu.Lock()
			ms.maybeArmOrphanTimerLocked()
			ms.mu.Unlock()
		}
	}
	tc.emitStatusForSessions(notifySessions)
	for _, wsKey := range affectedWS {
		tc.emitStatusForWorkspace(wsKey)
	}
}

// OnWorkspaceForgotten purges workspace grants and locks for a forgotten project.
func (tc *teamCoordinator) OnWorkspaceForgotten(wsKey string) {
	if tc == nil || wsKey == "" {
		return
	}
	var notifyIDs []string
	tc.mu.Lock()
	delete(tc.projectLocks, wsKey)
	delete(tc.projectTurnGates, wsKey)
	delete(tc.projectActiveSID, wsKey)
	for leadID, ts := range tc.teams {
		if _, had := ts.grants[wsKey]; had {
			delete(ts.grants, wsKey)
			notifyIDs = append(notifyIDs, leadID)
		}
	}
	tc.mu.Unlock()
	tc.emitStatusForSessions(notifyIDs)
}

// EnrichStatus populates Team, LeasedBy, and ProjectLockedBy on snap.
func (tc *teamCoordinator) EnrichStatus(ms *managedSession, snap *protocol.StatusSnapshot) {
	if tc == nil || ms == nil || snap == nil {
		return
	}
	wsKey := ms.workspaceKey()

	type memberRef struct {
		lease memberLease
	}
	var (
		isLead          bool
		teamID          string
		reqPlan         bool
		allowCreate     bool
		turnsUsed       int
		maxTurns        int
		pauseState      string
		pauseWaitingOn  string
		pausedAt        string
		pauseNote       string
		grants          []teamGrant
		memberRefs      []memberRef
		leasedCopy      *memberLease
		projectLockLead string
		// leasedTeamTurnActive is snapshotted under tc.mu because
		// activeTurn is a shared pointer mutated by Send/await paths.
		leasedTeamTurnActive bool
		activeTurnMap        map[string]string
	)

	tc.mu.Lock()
	if ts := tc.teams[ms.id]; ts != nil && (ms.eng.Runner.InteractionMode() == modes.ModeTeamLead || len(ts.members) > 0) {
		isLead = true
		teamID = ts.teamID
		reqPlan = ts.requirePlanBeforeEdits
		allowCreate = ts.allowCreateMembers
		turnsUsed = ts.memberTurnsUsed
		maxTurns = ts.maxMemberTurns
		if ts.pausing {
			pauseState = teamPauseStatePausing
			pauseWaitingOn = pauseWaitingSummaryLocked(ts)
			pauseNote = ts.pauseNote
		} else if ts.pauseSnap != nil {
			pauseState = teamPauseStatePaused
			pausedAt = ts.pauseSnap.PausedAt
			pauseNote = ts.pauseSnap.Note
		}
		grants = make([]teamGrant, 0, len(ts.grants))
		for _, g := range ts.grants {
			grants = append(grants, g)
		}
		memberRefs = make([]memberRef, 0, len(ts.members))
		for _, m := range ts.members {
			memberRefs = append(memberRefs, memberRef{lease: *m})
		}
		activeTurnMap = make(map[string]string, len(tc.projectActiveSID))
		for k, v := range tc.projectActiveSID {
			activeTurnMap[k] = v
		}
	}
	if l := tc.leasedBy[ms.id]; l != nil {
		cp := *l
		leasedCopy = &cp
		leasedTeamTurnActive = l.activeTurn.claimedTeamTurn()
		if ts := tc.teams[l.leadID]; ts != nil {
			reqPlan = ts.requirePlanBeforeEdits
			teamID = ts.teamID
		}
	} else if holder := tc.projectLocks[wsKey]; holder != "" && holder != ms.id {
		projectLockLead = holder
		if ts := tc.teams[holder]; ts != nil {
			teamID = ts.teamID
		}
	}
	tc.mu.Unlock()

	if leasedCopy != nil {
		snap.LeasedBy = &protocol.TeamLeaseInfo{
			TeamID:                 teamID,
			LeadSessionID:          leasedCopy.leadID,
			LeadTitle:              tc.leadTitle(leasedCopy.leadID),
			MemberName:             leasedCopy.name,
			RequirePlanBeforeEdits: reqPlan,
			PlanApproved:           leasedCopy.planApproved,
			LeadBusy:               tc.IsLeadBusy(leasedCopy.leadID),
			TeamTurnActive:         leasedTeamTurnActive,
			Adopted:                leasedCopy.adopted,
		}
	} else if projectLockLead != "" && tc.IsLeadBusy(projectLockLead) {
		snap.ProjectLockedBy = &protocol.ProjectLockInfo{
			LeadSessionID: projectLockLead,
			LeadTitle:     tc.leadTitle(projectLockLead),
			TeamID:        teamID,
		}
	}

	if !isLead {
		return
	}

	sort.Slice(grants, func(i, j int) bool { return grants[i].wsKey < grants[j].wsKey })
	protoGrants := make([]protocol.TeamWorkspaceGrant, 0, len(grants))
	for _, g := range grants {
		tc.mu.Lock()
		lockedBy := tc.projectLocks[g.wsKey]
		tc.mu.Unlock()
		protoGrants = append(protoGrants, protocol.TeamWorkspaceGrant{
			HostID:              g.hostID,
			Root:                g.root,
			LockedByID:          lockedBy,
			ActiveTurnSessionID: activeTurnMap[g.wsKey],
		})
	}

	sort.Slice(memberRefs, func(i, j int) bool { return memberRefs[i].lease.name < memberRefs[j].lease.name })
	protoMembers := make([]protocol.TeamMemberSummary, 0, len(memberRefs))
	var pendingConfirms []protocol.TeamPendingConfirm

	for _, ref := range memberRefs {
		memMS, err := tc.srv.lookupSession(ref.lease.memberID)
		if err != nil {
			continue
		}
		confirms := memMS.pendingConfirmPayloads()
		for _, c := range confirms {
			c.SessionID = memMS.id
			c.MemberName = ref.lease.name
			pendingConfirms = append(pendingConfirms, protocol.TeamPendingConfirm{
				MemberSessionID: memMS.id,
				MemberName:      ref.lease.name,
				HostID:          ref.lease.hostID,
				Root:            ref.lease.root,
				Interaction:     c,
			})
		}
		info := tc.memberInfoSnapshot(memMS, &ref.lease)
		protoMembers = append(protoMembers, protocol.TeamMemberSummary{
			SessionID:        info.MemberID,
			Name:             info.Name,
			Description:      info.Description,
			Title:            info.Title,
			HostID:           info.HostID,
			Root:             info.Root,
			Mode:             info.Mode,
			Provider:         info.Provider,
			Model:            info.Model,
			Orchestrator:     info.Orchestrator,
			SystemPrompt:     info.SystemPrompt,
			State:            info.State,
			PlanApproved:     info.PlanApproved,
			ApprovedPlanPath: info.ApprovedPlanPath,
			PendingApprovals: len(confirms),
			Adopted:          info.Adopted,
			UserConfigured:   info.UserConfigured,
		})
	}

	snap.Team = &protocol.TeamLeadStatus{
		TeamID:                 teamID,
		RequirePlanBeforeEdits: reqPlan,
		AllowCreateMembers:     allowCreate,
		MemberTurnsUsed:        turnsUsed,
		MaxMemberTurns:         maxTurns,
		Grants:                 protoGrants,
		Members:                protoMembers,
		PendingConfirms:        pendingConfirms,
		PauseState:             pauseState,
		PauseWaitingOn:         pauseWaitingOn,
		PausedAt:               pausedAt,
		PauseNote:              pauseNote,
	}
}

func (tc *teamCoordinator) ToolStatus(leadMS *managedSession) (agent.TeamStatusResult, error) {
	if err := tc.EnsureLeadInitialized(context.Background(), leadMS); err != nil {
		return agent.TeamStatusResult{}, err
	}
	snap := leadMS.statusSnapshot()
	if snap.Team == nil {
		return agent.TeamStatusResult{}, nil
	}
	grants := make([]agent.TeamWorkspaceGrantInfo, 0, len(snap.Team.Grants))
	for _, g := range snap.Team.Grants {
		grants = append(grants, agent.TeamWorkspaceGrantInfo{
			HostID:              g.HostID,
			Root:                g.Root,
			LockedByTeam:        g.LockedByID == leadMS.id,
			ActiveTurnSessionID: g.ActiveTurnSessionID,
		})
	}
	members := make([]agent.TeamMemberInfo, 0, len(snap.Team.Members))
	for _, m := range snap.Team.Members {
		members = append(members, agent.TeamMemberInfo{
			MemberID:         m.SessionID,
			Name:             m.Name,
			Description:      m.Description,
			Title:            m.Title,
			HostID:           m.HostID,
			Root:             m.Root,
			Mode:             m.Mode,
			Provider:         m.Provider,
			Model:            m.Model,
			Orchestrator:     m.Orchestrator,
			SystemPrompt:     m.SystemPrompt,
			State:            m.State,
			PlanApproved:     m.PlanApproved,
			ApprovedPlanPath: m.ApprovedPlanPath,
			PendingApprovals: m.PendingApprovals,
		})
	}
	return agent.TeamStatusResult{
		TeamID:                 snap.Team.TeamID,
		RequirePlanBeforeEdits: snap.Team.RequirePlanBeforeEdits,
		AllowCreateMembers:     snap.Team.AllowCreateMembers,
		MemberTurnsUsed:        snap.Team.MemberTurnsUsed,
		MaxMemberTurns:         snap.Team.MaxMemberTurns,
		Grants:                 grants,
		Members:                members,
	}, nil
}

func (tc *teamCoordinator) onMemberTurnFinished(
	leadMS, memberMS *managedSession,
	lease *memberLease,
	gen uint64,
	turnID string,
	streamErr error,
	userCanceled bool,
	releaseGate func(),
) {
	defer releaseGate()

	hist := memberMS.eng.Runner.History()
	tc.mu.Lock()
	tr := lease.activeTurn
	startIdx := 0
	startSnapTurn := 0
	if tr != nil {
		startIdx = tr.startHistLen
		startSnapTurn = tr.startSnapTurn
	}
	scratchRel := lease.teamScratchRel
	approvedPlanPath := lease.approvedPlanPath
	tc.mu.Unlock()

	replyText := extractLastAssistantReply(hist, startIdx)
	spillPath := ""
	if len(replyText) > maxTeamReplyInlineBytes {
		if sp := writeSpilledReply(memberMS, scratchRel, turnID, replyText); sp != "" {
			spillPath = sp
			replyText = replyText[:maxTeamReplyInlineBytes] + fmt.Sprintf("\n\n[Truncated at 32 KiB — full reply written to %s]", sp)
		} else {
			replyText = replyText[:maxTeamReplyInlineBytes] + "\n\n[Truncated at 32 KiB]"
		}
	}

	var changedFiles []string
	if sm := memberMS.eng.Runner.Snapshots(); sm != nil {
		curTurn := sm.CurrentTurn()
		if curTurn > startSnapTurn {
			changedFiles = sm.TurnFiles(curTurn)
		}
	}
	if changedFiles == nil {
		changedFiles = []string{}
	}

	turnHist := hist
	if startIdx >= 0 && startIdx <= len(hist) {
		turnHist = hist[startIdx:]
	}
	planPath, planSHA := detectLatestPlanArtifact(memberMS, changedFiles, turnHist, approvedPlanPath)

	outcome := "done"
	errStr := ""
	if userCanceled || errors.Is(streamErr, context.Canceled) {
		outcome = "canceled"
	} else if streamErr != nil {
		outcome = "error"
		errStr = streamErr.Error()
	}

	curMode := memberMS.eng.Runner.InteractionMode().String()
	curProv := memberMS.eng.Runner.ActiveProviderID()
	curModel := memberMS.eng.Runner.Model()

	tc.mu.Lock()
	stillOwned := tc.leasedBy[memberMS.id] == lease && lease.leaseGen == gen
	if stillOwned && lease.activeTurn != nil {
		lease.activeTurn.running = false
		lease.activeTurn.outcome = outcome
		lease.activeTurn.response = replyText
		lease.activeTurn.turnErr = errStr
		lease.activeTurn.spillPath = spillPath
		lease.activeTurn.changedFiles = changedFiles
		lease.activeTurn.mode = curMode
		lease.activeTurn.provider = curProv
		lease.activeTurn.model = curModel
		lease.activeTurn.planPath = planPath
		lease.activeTurn.planSHA256 = planSHA
		lease.activeTurn.question = nil
		lease.activeTurn.activeAskID = ""
		if ts := tc.teams[leadMS.id]; ts != nil {
			ts.broadcastLocked()
		}
	}
	tc.mu.Unlock()

	leadMS.emitCurrentStatus()
	memberMS.emitCurrentStatus()
	tc.OnSessionTurnStateChanged(leadMS.id)
}

func (tc *teamCoordinator) isWorkspaceGranted(leadID, wsKey string) bool {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	ts := tc.teams[leadID]
	if ts == nil {
		return false
	}
	_, ok := ts.grants[wsKey]
	return ok
}

func (tc *teamCoordinator) lookupOwnedMember(leadID, ref string) (*memberLease, *managedSession, bool, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, nil, false, fmt.Errorf("member_id is required")
	}
	tc.mu.Lock()
	ts := tc.teams[leadID]
	if ts == nil {
		tc.mu.Unlock()
		return nil, nil, false, fmt.Errorf("team lead session is not initialized")
	}
	reqPlan := ts.requirePlanBeforeEdits
	var found *memberLease
	if m, ok := ts.members[ref]; ok {
		found = m
	} else {
		for _, m := range ts.members {
			if strings.EqualFold(m.name, ref) {
				found = m
				break
			}
		}
	}
	tc.mu.Unlock()
	if found == nil {
		return nil, nil, false, fmt.Errorf("unknown or unleased Team Member %q (call team_status to list members)", ref)
	}
	ms, err := tc.srv.lookupSession(found.memberID)
	if err != nil {
		return nil, nil, false, fmt.Errorf("team member %q session closed", found.name)
	}
	return found, ms, reqPlan, nil
}

func (tc *teamCoordinator) recomputeProjectLocksLocked(leadID string) {
	ts := tc.teams[leadID]
	activeWS := make(map[string]bool)
	if ts != nil {
		for _, m := range ts.members {
			activeWS[m.wsKey] = true
		}
	}
	for wsKey, holder := range tc.projectLocks {
		if holder == leadID && !activeWS[wsKey] {
			delete(tc.projectLocks, wsKey)
		}
	}
}

func (tc *teamCoordinator) memberInfoSnapshot(memberMS *managedSession, lease *memberLease) agent.TeamMemberInfo {
	confirms := len(memberMS.pendingConfirmPayloads())
	asks := memberMS.hasPendingAsk()
	active := memberMS.HasActiveTurn()

	state := "idle"
	switch {
	case confirms > 0:
		state = "waiting_approval"
	case asks:
		state = "waiting_question"
	case active:
		state = "working"
	}

	orchActive, _, _, _ := memberMS.app.OrchestratorStatus()
	tc.mu.Lock()
	memberName := lease.name
	memberDesc := lease.description
	planApproved := lease.planApproved
	approvedPath := lease.approvedPlanPath
	scratchRel := lease.teamScratchRel
	adopted := lease.adopted
	userConfigured := lease.userConfigured
	if l := tc.leasedBy[memberMS.id]; l != nil {
		memberName = l.name
		memberDesc = l.description
		planApproved = l.planApproved
		approvedPath = l.approvedPlanPath
		scratchRel = l.teamScratchRel
		adopted = l.adopted
		userConfigured = l.userConfigured
		if !active && l.activeTurn != nil && l.activeTurn.outcome == "error" {
			state = "error"
		}
	}
	tc.mu.Unlock()

	return agent.TeamMemberInfo{
		MemberID:         memberMS.id,
		Name:             memberName,
		Description:      memberDesc,
		Title:            memberMS.liveTitle(),
		HostID:           lease.hostID,
		Root:             lease.root,
		TeamScratchDir:   scratchRel,
		Mode:             memberMS.eng.Runner.InteractionMode().String(),
		Provider:         config.ProviderDisplayID(memberMS.eng.Runner.ActiveProviderID()),
		Model:            memberMS.eng.Runner.Model(),
		Orchestrator:     orchActive,
		SystemPrompt:     memberMS.eng.Runner.EffectivePersonaPreset(),
		State:            state,
		PlanApproved:     planApproved,
		ApprovedPlanPath: approvedPath,
		PendingApprovals: confirms,
		Adopted:          adopted,
		UserConfigured:   userConfigured,
	}
}

func (tc *teamCoordinator) emitStatusForSessions(ids []string) {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if ms, err := tc.srv.lookupSession(id); err == nil {
			ms.emitCurrentStatus()
		}
	}
}

func (tc *teamCoordinator) emitStatusForWorkspace(wsKey string) {
	if wsKey == "" {
		return
	}
	tc.srv.mu.Lock()
	var list []*managedSession
	for _, ms := range tc.srv.sessions {
		if ms.workspaceKey() == wsKey {
			list = append(list, ms)
		}
	}
	tc.srv.mu.Unlock()
	for _, ms := range list {
		ms.emitCurrentStatus()
	}
}

// RPC Handlers for team/configure and team/takeOver.

func (s *Server) handleTeamConfigure(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.TeamConfigureParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := requireLeadMode(ms); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.GrantRoot) != "" {
		if err := s.team.GrantWorkspace(ctx, ms, in.GrantHostID, in.GrantRoot); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.RevokeRoot) != "" {
		if err := s.team.RevokeWorkspace(ms, in.RevokeHostID, in.RevokeRoot); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.AttachSessionID) != "" {
		if _, err := s.team.createOrAttachMember(ctx, ms, agent.TeamCreateMemberReq{
			Name:           in.AttachRoleName,
			Description:    in.AttachRoleDescription,
			AdoptSessionID: in.AttachSessionID,
		}, true); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.UpdateMemberID) != "" {
		if err := s.team.UpdateMemberMeta(ms, in.UpdateMemberID, in.UpdateMemberName, in.UpdateMemberDescription); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.ReleaseMember) != "" {
		if err := s.team.ReleaseMember(ctx, ms, agent.TeamReleaseMemberReq{
			MemberID: in.ReleaseMember,
		}); err != nil {
			return nil, err
		}
	}
	if in.RequirePlanBeforeEdits != nil {
		if err := s.team.SetRequirePlanBeforeEdits(ms, *in.RequirePlanBeforeEdits); err != nil {
			return nil, err
		}
	}
	if in.AllowCreateMembers != nil {
		if err := s.team.SetAllowCreateMembers(ms, *in.AllowCreateMembers); err != nil {
			return nil, err
		}
	}
	snap := ms.statusSnapshot()
	ms.emit(protocol.Event{Type: protocol.EventStatus, Status: &snap})
	return protocol.TeamConfigureResult{Status: snap}, nil
}

func (s *Server) handleTeamTakeOver(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.TeamTakeOverParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if strings.TrimSpace(in.UnlockRoot) != "" && isRemoteWorkspaceRef(in.HostID, in.UnlockRoot) {
		ws, err := s.resolveWorkspaceArg(in.HostID, in.UnlockRoot, "unlockRoot")
		if err != nil {
			return nil, err
		}
		if ws.IsRemote() {
			prof, resolvedID, pErr := s.lookupRemoteProfile(ws.HostID)
			if pErr != nil {
				return nil, pErr
			}
			if prof.BrainRemote.Enabled {
				peer, bErr := s.getBrainPeer(ctx, resolvedID, prof)
				if bErr != nil {
					return nil, bErr
				}
				return peer.cli.TeamTakeOver(ctx, protocol.TeamTakeOverParams{
					UnlockRoot: ws.Root,
					CancelTurn: in.CancelTurn,
				})
			}
		}
	}
	return s.team.TakeOver(ctx, in)
}

// Helpers for workspace team folder, .git/info/exclude, member config, and turn facts.

func isBusyMemberAllowedSlashOp(path []string) bool {
	if len(path) == 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(path[0])) {
	case "takeover", "btw", "team", "stats", "diff", "copy", "help", "about", "theme", "mouse", "screen", "quit", "exit",
		"model", "models", "orchestrator", "modes", "subagents", "reasoning", "thinking", "system-prompt", "yolo", "tools", "providers", "settings":
		return true
	default:
		return false
	}
}

// isProjectWriteSlashOp reports whether a slash command mutates workspace files
// or starts a mutating workflow, so it must be blocked on unleased sibling
// chats in a project write-locked by a Team Lead even when the sibling chat is
// in ModeAsk.
func isProjectWriteSlashOp(path []string) bool {
	if len(path) == 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(path[0])) {
	case "undo", "proceed", "goal", "init", "run", "export":
		return true
	case "grill":
		return len(path) > 1 && (strings.EqualFold(strings.TrimSpace(path[1]), "done") || strings.EqualFold(strings.TrimSpace(path[1]), "finish"))
	case "chat":
		return len(path) > 1 && (strings.EqualFold(strings.TrimSpace(path[1]), "share") || strings.EqualFold(strings.TrimSpace(path[1]), "debug"))
	default:
		return false
	}
}

func uniqueMemberNameLocked(ts *teamState, base, excludeMemberID string) string {
	taken := make(map[string]bool, len(ts.members))
	for mid, m := range ts.members {
		if excludeMemberID != "" && mid == excludeMemberID {
			continue
		}
		taken[m.name] = true
	}
	if !taken[base] {
		return base
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !taken[cand] {
			return cand
		}
	}
	return base + "-" + uuid.New().String()[:4]
}

func resolveMemberSystemPromptConfig(leadMS *managedSession, rawPrompt string) (*config.SagittariusSystemPromptConfig, error) {
	sp := strings.TrimSpace(rawPrompt)
	switch strings.ToLower(sp) {
	case "", "clear", "reset", "default":
		return nil, nil
	}
	if preset, ok := config.LookupPreset(sp); ok {
		return &config.SagittariusSystemPromptConfig{
			Personality: config.CanonicalPersonalityID(preset.Personality),
			Variant:     config.CanonicalVariant(preset.Variant),
		}, nil
	}
	name, err := customprompt.NormalizeName(sp)
	if err != nil {
		return nil, fmt.Errorf("unknown system_prompt %q", sp)
	}
	if leadMS != nil && leadMS.app != nil {
		if _, lErr := leadMS.app.LoadCustomPrompt(name); lErr != nil {
			return nil, fmt.Errorf("unknown custom system_prompt %q: %w", name, lErr)
		}
	}
	return &config.SagittariusSystemPromptConfig{Custom: name}, nil
}

func buildMemberChatSettings(leadMS *managedSession, effective *config.Settings, orch *bool, prov, model string, modeRoutes map[string]string, sysPrompt string) (*config.Settings, error) {
	s := &config.Settings{}
	hasAny := false
	if spCfg, err := resolveMemberSystemPromptConfig(leadMS, sysPrompt); err != nil {
		return nil, err
	} else if spCfg != nil {
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.SystemPrompt = spCfg
		hasAny = true
	}
	p := config.NormalizeProviderID(prov)
	m := strings.TrimSpace(model)
	if p == "" && m != "" {
		spProv, spMod := splitProviderModelSpec(m, effective)
		if spProv != "" {
			p = spProv
			m = spMod
		}
	}
	if m != "" {
		if effective != nil {
			vp, vm, vErr := provider.ValidateModelSelection(effective, p, m)
			if vErr != nil {
				return nil, vErr
			}
			p = vp
			m = vm
		} else if p == "" {
			return nil, fmt.Errorf("provider is required when configuring model %q", m)
		}
		if err := provider.WriteActiveModel(s, p, m); err != nil {
			return nil, err
		}
		if orch == nil && len(modeRoutes) == 0 {
			config.SetOrchestratorEnabled(s, false)
		}
		hasAny = true
	} else if p != "" {
		if effective != nil {
			if _, epErr := provider.ResolveEndpointForProvider(effective, p); epErr != nil {
				return nil, epErr
			}
		}
		if err := provider.SetActiveProvider(s, p); err != nil {
			return nil, err
		}
		hasAny = true
	}
	for modeKey, spec := range modeRoutes {
		mk := strings.ToLower(strings.TrimSpace(modeKey))
		parsedMk, mErr := modes.ParseMode(mk)
		if mErr != nil || parsedMk == modes.ModeTeamLead {
			return nil, fmt.Errorf("invalid mode_routes key %q (want ask, plan, agent, or debug)", modeKey)
		}
		rp, rm := splitProviderModelSpec(spec, effective)
		if rm != "" {
			if effective != nil {
				vp, vm, vErr := provider.ValidateModelSelection(effective, rp, rm)
				if vErr != nil {
					return nil, fmt.Errorf("mode_routes[%s]: %w", mk, vErr)
				}
				rp, rm = vp, vm
			}
			if err := config.SetModeOverride(s, parsedMk.String(), rp, rm); err != nil {
				return nil, err
			}
			hasAny = true
		}
	}
	if orch != nil {
		config.SetOrchestratorEnabled(s, *orch)
		hasAny = true
	}
	if !hasAny {
		return nil, nil
	}
	return config.SanitizeChatSettings(s), nil
}

func splitProviderModelSpec(spec string, effective *config.Settings) (prov, model string) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return "", ""
	}
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) == 2 {
		cand := config.NormalizeProviderID(parts[0])
		if isKnownProviderID(cand, effective) {
			return cand, strings.TrimSpace(parts[1])
		}
	}
	return "", trimmed
}

func isKnownProviderID(id string, effective *config.Settings) bool {
	if id == "" {
		return false
	}
	switch id {
	case string(config.BuiltInGeminiAPIKey),
		string(config.BuiltInGeminiVertex),
		string(config.BuiltInGeminiEnterprise),
		string(config.BuiltInOpenAI),
		string(config.BuiltInOpenAIResponses),
		"anthropic", "openrouter":
		return true
	}
	if effective != nil && effective.Providers != nil {
		for cpID := range effective.Providers.Custom {
			if strings.EqualFold(config.NormalizeProviderID(cpID), id) {
				return true
			}
		}
	}
	return false
}

func applyMemberConfiguration(
	ctx context.Context,
	memberMS *managedSession,
	targetMode modes.Mode,
	orch *bool,
	prov, model string,
	modeRoutes map[string]string,
	sysPrompt string,
) error {
	if err := memberMS.waitWarmup(ctx); err != nil {
		return err
	}
	memberMS.opMu.Lock()
	defer memberMS.opMu.Unlock()

	var effective *config.Settings
	if memberMS.eng != nil && memberMS.eng.Docs != nil {
		effective = memberMS.eng.Docs.Merged()
	}

	if sp := strings.TrimSpace(sysPrompt); sp != "" {
		if err := memberMS.app.ApplySystemPromptPresetByLead(ctx, sp); err != nil {
			return err
		}
	}
	p := config.NormalizeProviderID(prov)
	m := strings.TrimSpace(model)
	if p == "" && m != "" {
		spProv, spMod := splitProviderModelSpec(m, effective)
		if spProv != "" {
			p = spProv
			m = spMod
		}
	}
	if m != "" || p != "" {
		if p == "" {
			p = memberMS.app.ModelPickDialogDeps().CurrentProviderID()
		}
		pauseOrch := orch == nil && len(modeRoutes) == 0 && m != ""
		if err := memberMS.app.SelectModelByLead(ctx, p, m, pauseOrch); err != nil {
			return err
		}
	}
	curModeName := memberMS.eng.Runner.InteractionMode().String()
	touchedCurrentModeRoute := false
	if len(modeRoutes) > 0 {
		memberMS.eng.Runner.UnpinModel()
		mDeps := memberMS.app.ModesDialogDeps()
		for modeKey, spec := range modeRoutes {
			mk := strings.ToLower(strings.TrimSpace(modeKey))
			rp, rm := splitProviderModelSpec(spec, effective)
			if rm != "" {
				if err := mDeps.SetModeOverride(ctx, mk, rp, rm, config.ScopeChat); err != nil {
					return err
				}
				if strings.EqualFold(mk, curModeName) {
					touchedCurrentModeRoute = true
				}
			}
		}
	}
	if orch != nil {
		if *orch {
			memberMS.eng.Runner.UnpinModel()
		}
		if _, err := memberMS.app.SetOrchestratorEnabled(ctx, *orch, config.ScopeChat); err != nil {
			return err
		}
	}
	if memberMS.eng.Runner.InteractionMode() != targetMode || touchedCurrentModeRoute {
		if _, err := memberMS.app.SetInteractionModeByLead(ctx, targetMode); err != nil {
			return err
		}
	}
	return nil
}

func ensureTeamWorkspaceDirs(memberMS *managedSession, teamID, roleSlug, charter string) string {
	if memberMS == nil || memberMS.eng == nil || memberMS.eng.Runner == nil {
		return ""
	}
	ws := memberMS.eng.Runner.Workspace()
	if ws == nil || (memberMS.eng.Workspace.HostID == "" && storage.IsGeneralWorkspace(memberMS.eng.Root)) {
		return ""
	}
	host := ws.Host()
	projDir := ws.ProjectDirName()
	relDir := path.Join(projDir, tools.TeamSubdirName, teamID, roleSlug)
	absDir := filepath.Join(memberMS.eng.Root, filepath.FromSlash(relDir))
	_ = host.MkdirAll(absDir, 0o755)
	if trimmed := strings.TrimSpace(charter); trimmed != "" {
		_ = host.WriteFile(filepath.Join(absDir, "charter.md"), []byte(trimmed+"\n"), 0o644)
	}
	ensureTeamGitExclude(host, memberMS.eng.Root, projDir)
	return relDir
}

func ensureTeamGitExclude(host tools.Host, wsRoot, projDir string) {
	if host == nil || strings.TrimSpace(wsRoot) == "" {
		return
	}
	gitDir := filepath.Join(wsRoot, ".git")
	fi, err := host.Stat(gitDir)
	// Skip non-git directories and git worktrees/submodules where .git is a file.
	if err != nil || !fi.IsDir() {
		return
	}
	infoDir := filepath.Join(gitDir, "info")
	if mkErr := host.MkdirAll(infoDir, 0o755); mkErr != nil {
		return
	}
	excludePath := filepath.Join(infoDir, "exclude")
	existing, readErr := host.ReadFile(excludePath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return
	}
	lines := strings.Split(string(existing), "\n")
	want := []string{"/.sagittarius/team/"}
	if projDir != "" && projDir != ".sagittarius" {
		want = append(want, "/"+strings.Trim(projDir, "/")+"/team/")
	}
	changed := false
	for _, entry := range want {
		if !slices.Contains(lines, entry) {
			if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") && !changed {
				existing = append(existing, '\n')
			}
			existing = append(existing, []byte(entry+"\n")...)
			lines = append(lines, entry)
			changed = true
		}
	}
	if changed {
		_ = host.WriteFile(excludePath, existing, 0o644)
	}
}

func loadMemberPromptImages(memberMS *managedSession, relPaths []string) ([]ui.Image, error) {
	if len(relPaths) == 0 {
		return nil, nil
	}
	ws := memberMS.eng.Runner.Workspace()
	if ws == nil {
		return nil, fmt.Errorf("member has no workspace for image attachments")
	}
	imgs := make([]ui.Image, 0, len(relPaths))
	for _, rp := range relPaths {
		abs, err := ws.ResolvePath(rp)
		if err != nil {
			return nil, fmt.Errorf("image %q: %w", rp, err)
		}
		if !promptimg.IsImageExtension(abs) {
			return nil, fmt.Errorf("image %q: unsupported image extension", rp)
		}
		fi, sErr := ws.Host().Stat(abs)
		if sErr != nil {
			return nil, fmt.Errorf("image %q: %w", rp, sErr)
		}
		if fi.Size() > promptimg.DefaultMaxBytes {
			return nil, fmt.Errorf("image %q is %d bytes (max %d)", rp, fi.Size(), promptimg.DefaultMaxBytes)
		}
		raw, rErr := ws.Host().ReadFile(abs)
		if rErr != nil {
			return nil, fmt.Errorf("image %q: %w", rp, rErr)
		}
		mime, w, h, vErr := promptimg.SniffAndValidate("", raw)
		if vErr != nil {
			return nil, fmt.Errorf("image %q: %w", rp, vErr)
		}
		imgs = append(imgs, ui.Image{MIMEType: mime, Data: raw, Width: w, Height: h})
	}
	return imgs, nil
}

func extractLastAssistantReply(hist []provider.Message, startIdx int) string {
	if startIdx < 0 || startIdx > len(hist) {
		startIdx = 0
	}
	var last string
	for i := len(hist) - 1; i >= startIdx; i-- {
		m := hist[i]
		if m.Role != provider.RoleModel {
			continue
		}
		var sb strings.Builder
		for _, p := range m.Parts {
			if p.Text != "" {
				sb.WriteString(p.Text)
			}
		}
		if txt := strings.TrimSpace(sb.String()); txt != "" {
			last = txt
			break
		}
	}
	return last
}

func writeSpilledReply(memberMS *managedSession, scratchRel, turnID, fullText string) string {
	if scratchRel == "" || memberMS == nil || memberMS.eng == nil || memberMS.eng.Runner == nil {
		return ""
	}
	ws := memberMS.eng.Runner.Workspace()
	if ws == nil {
		return ""
	}
	name := "last-reply.md"
	if turnID != "" {
		name = turnID + "-reply.md"
	}
	relPath := path.Join(scratchRel, name)
	absPath := filepath.Join(memberMS.eng.Root, filepath.FromSlash(relPath))
	if err := ws.Host().WriteFile(absPath, []byte(fullText), 0o644); err != nil {
		return ""
	}
	return relPath
}

func detectLatestPlanArtifact(memberMS *managedSession, changedFiles []string, turnHist []provider.Message, fallbackPath string) (string, string) {
	ws := memberMS.eng.Runner.Workspace()
	if ws == nil {
		return "", ""
	}
	var candidate string
	resolveOpts := tools.PlanResolveOptions{
		AllowBareName:      true,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	}
	// First scan turn tool calls (write_file, edit, present_plan) so plans
	// written to <globalDir>/plans/<slug>/ — which Snapshotter intentionally
	// skips because they live outside wsRoot — are still detected and hashed.
	for _, msg := range turnHist {
		for _, part := range msg.Parts {
			fc := part.FunctionCall
			if fc == nil {
				continue
			}
			switch fc.Name {
			case tools.WriteFileToolName, tools.EditToolName:
				if p, ok := fc.Args[tools.ParamFilePath].(string); ok && strings.HasSuffix(strings.ToLower(strings.TrimSpace(p)), ".md") {
					if _, err := ws.ResolvePlanTarget(p, resolveOpts); err == nil {
						candidate = p
					}
				}
			case tools.PresentPlanToolName:
				if p, ok := fc.Args[tools.PresentPlanParamPath].(string); ok && strings.TrimSpace(p) != "" {
					if _, err := ws.ResolvePlanTarget(p, resolveOpts); err == nil {
						candidate = p
					}
				}
			}
		}
	}
	if candidate == "" {
		for _, rel := range changedFiles {
			slashRel := filepath.ToSlash(rel)
			if strings.HasSuffix(strings.ToLower(slashRel), ".md") {
				if _, err := ws.ResolvePlanTarget(slashRel, resolveOpts); err == nil {
					candidate = slashRel
				}
			}
		}
	}
	if candidate == "" {
		candidate = fallbackPath
	}
	if candidate == "" {
		return "", ""
	}
	rp, err := ws.ResolvePlanTarget(candidate, resolveOpts)
	if err != nil {
		return "", ""
	}
	data, rErr := rp.Host.ReadFile(rp.AbsPath)
	if rErr != nil {
		return rp.DisplayPath, ""
	}
	sum := sha256.Sum256(data)
	return rp.DisplayPath, hex.EncodeToString(sum[:])
}

func buildSendResultFromRecord(lease *memberLease, tr *memberTurnRecord) agent.TeamSendResult {
	status := "completed"
	switch tr.outcome {
	case "error":
		status = "error"
	case "canceled":
		status = "canceled"
	}
	return agent.TeamSendResult{
		Status:   status,
		TurnID:   tr.turnID,
		Response: tr.response,
		DaemonVerified: &agent.DaemonVerifiedTurnFacts{
			MemberID:       lease.memberID,
			MemberName:     lease.name,
			WorkspaceRoot:  lease.root,
			Mode:           tr.mode,
			Provider:       tr.provider,
			Model:          tr.model,
			ChangedFiles:   slices.Clone(tr.changedFiles),
			PlanPath:       tr.planPath,
			PlanSHA256:     tr.planSHA256,
			TurnOutcome:    tr.outcome,
			TurnError:      tr.turnErr,
			ReplySpillPath: tr.spillPath,
		},
	}
}

func snapshotWaitItemLocked(m *memberLease) agent.TeamWaitItem {
	tr := m.activeTurn
	if tr == nil {
		return agent.TeamWaitItem{
			MemberID:   m.memberID,
			MemberName: m.name,
			Status:     "idle",
		}
	}
	elapsed := int(time.Since(tr.startedAt).Seconds())
	if tr.question != nil {
		qCopy := *tr.question
		return agent.TeamWaitItem{
			MemberID:       m.memberID,
			MemberName:     m.name,
			Status:         "question",
			Question:       &qCopy,
			ElapsedSeconds: elapsed,
		}
	}
	if tr.running {
		st := "running"
		if m.pendingConfirmCount > 0 {
			st = "waiting_approval"
		}
		return agent.TeamWaitItem{
			MemberID:       m.memberID,
			MemberName:     m.name,
			Status:         st,
			ElapsedSeconds: elapsed,
		}
	}
	if tr.reported {
		return agent.TeamWaitItem{
			MemberID:   m.memberID,
			MemberName: m.name,
			Status:     "idle",
		}
	}
	sendRes := buildSendResultFromRecord(m, tr)
	return agent.TeamWaitItem{
		MemberID:       m.memberID,
		MemberName:     m.name,
		Status:         sendRes.Status,
		Response:       sendRes.Response,
		DaemonVerified: sendRes.DaemonVerified,
		ElapsedSeconds: elapsed,
	}
}
