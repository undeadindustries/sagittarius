package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/storage"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// Prompt markers understood by the cooperative-control fake LLM.
const (
	coopSlowHuman   = "[SLOW_HUMAN_TURN]"
	coopSlowTeam    = "[TEAM_SLOW]"
	coopQuickTeam   = "[TEAM_QUICK]"
	coopNoWaitSend  = "[LEAD_NOWAIT_SEND]"
	coopWaitSend    = "[LEAD_WAIT_SEND]"
	coopConfigure   = "[LEAD_CONFIGURE]"
	coopCreate      = "[LEAD_CREATE]"
	coopCreatedName = "fresh"
	// coopTitleSystem identifies the one-shot auto-title request, which
	// echoes the first user prompt and so would otherwise match a blocking
	// marker and stall the turn that triggered it.
	coopTitleSystem = "You title a coding-assistant"
	coopTarget      = "TARGET:"
	coopSignalWait  = 5 * time.Second
	coopSettleDelay = 150 * time.Millisecond
)

// coopFixture is a daemon with one Team Lead and one attached plan-mode
// member, backed by a fake LLM whose turns block on test-controlled channels.
type coopFixture struct {
	ctx  context.Context
	cli  *pkgclient.Client
	lead protocol.SessionHandle
	mem  protocol.SessionHandle

	humanStarted  chan struct{}
	releaseHuman  chan struct{}
	humanFinished atomic.Bool
	teamStarted   chan struct{}
	releaseTeam   chan struct{}
	quickTeamRuns atomic.Int32
	humanReleased atomic.Bool
	// leadToolResult holds the last tool result the Team Lead saw.
	leadToolResult atomic.Value
	// toolResultBeforeHumanRelease records a Team Lead tool result that
	// arrived while the human member turn was still blocked.
	toolResultBeforeHumanRelease atomic.Bool
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func isCoopTitleRequest(req openAIToolCallReq) bool {
	for _, m := range req.Messages {
		if m.Role != "system" {
			continue
		}
		if text, ok := m.Content.(string); ok && strings.Contains(text, coopTitleSystem) {
			return true
		}
	}
	return false
}

func coopTargetID(prompt string) string {
	idx := strings.Index(prompt, coopTarget)
	if idx < 0 {
		return ""
	}
	fields := strings.Fields(prompt[idx+len(coopTarget):])
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func (f *coopFixture) handle(w http.ResponseWriter, r *http.Request) {
	var req openAIToolCallReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	latestUser := latestUserPromptText(req)
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	if isCoopTitleRequest(req) {
		writeSSETextDone(w, flusher, "Coop Test")
		return
	}

	block := func(started, release chan struct{}, onDone func()) {
		writeSSEChunk(w, flusher, "working...", "")
		signal(started)
		select {
		case <-release:
			if onDone != nil {
				onDone()
			}
			writeSSETextDone(w, flusher, "finished.")
		case <-r.Context().Done():
		}
	}

	switch {
	case strings.Contains(latestUser, coopSlowHuman):
		block(f.humanStarted, f.releaseHuman, func() { f.humanFinished.Store(true) })
		return
	case strings.Contains(latestUser, coopSlowTeam):
		block(f.teamStarted, f.releaseTeam, nil)
		return
	case strings.Contains(latestUser, coopQuickTeam):
		f.quickTeamRuns.Add(1)
		writeSSETextDone(w, flusher, "quick team work done.")
		return
	}

	var toolName string
	args := map[string]any{"member_id": coopTargetID(latestUser)}
	switch {
	case strings.Contains(latestUser, coopNoWaitSend):
		toolName = "team_send"
		args["prompt"] = coopSlowTeam + " team work"
		args["wait"] = false
	case strings.Contains(latestUser, coopWaitSend):
		toolName = "team_send"
		args["prompt"] = coopQuickTeam + " team work"
		args["wait"] = true
	case strings.Contains(latestUser, coopConfigure):
		toolName = "team_configure_member"
		args["mode"] = "ask"
	case strings.Contains(latestUser, coopCreate):
		toolName = "team_create_member"
		args = map[string]any{"name": coopCreatedName, "mode": "plan"}
	default:
		writeSSETextDone(w, flusher, "Team Lead turn completed cleanly.")
		return
	}
	if last := req.Messages[len(req.Messages)-1]; last.Role == "tool" {
		if !f.humanReleased.Load() {
			f.toolResultBeforeHumanRelease.Store(true)
		}
		f.leadToolResult.Store(fmt.Sprint(last.Content))
		writeSSETextDone(w, flusher, "Team Lead done.")
		return
	}
	raw, _ := json.Marshal(args)
	writeSSEToolCall(w, flusher, "coop-1", toolName, string(raw))
}

func newCoopFixture(t *testing.T) *coopFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	f := &coopFixture{
		humanStarted: make(chan struct{}, 1),
		releaseHuman: make(chan struct{}),
		teamStarted:  make(chan struct{}, 1),
		releaseTeam:  make(chan struct{}),
	}
	llm := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(llm.Close)
	seedDaemonSettingsWithURL(t, home, llm.URL+"/v1")

	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	f.ctx = ctx
	f.cli = newTestDaemonClient(t, ctx, srv)
	if _, err := f.cli.ProjectOpen(ctx, repo); err != nil {
		t.Fatal(err)
	}
	lead, err := f.cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "team-lead", Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	mem, err := f.cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	f.lead, f.mem = *lead, *mem
	if _, err := f.cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       lead.SessionID,
		AttachSessionID: mem.SessionID,
		AttachRoleName:  "coder",
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *coopFixture) prompt(t *testing.T, sessionID, text string) string {
	t.Helper()
	turnID, err := f.cli.Prompt(f.ctx, sessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: text}})
	if err != nil {
		t.Fatalf("Prompt(%s, %q): %v", sessionID, text, err)
	}
	return turnID
}

func (f *coopFixture) startHumanTurn(t *testing.T) string {
	t.Helper()
	turnID := f.prompt(t, f.mem.SessionID, coopSlowHuman+" explain this file")
	awaitSignal(t, f.humanStarted, "human member turn to start")
	return turnID
}

func (f *coopFixture) memberLease(t *testing.T) (*protocol.TeamLeaseInfo, string) {
	t.Helper()
	snap, err := f.cli.SessionSnapshot(f.ctx, f.mem.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot(member): %v", err)
	}
	return snap.Session.Status.LeasedBy, snap.ActiveTurn
}

func awaitSignal(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(coopSignalWait):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// waitForLease polls until the member lease satisfies ok, so tests observe
// state transitions without fixed sleeps on the assertion side.
func (f *coopFixture) waitForLease(t *testing.T, what string, ok func(*protocol.TeamLeaseInfo, string) bool) {
	t.Helper()
	deadline := time.Now().Add(coopSignalWait)
	for time.Now().Before(deadline) {
		if lease, active := f.memberLease(t); ok(lease, active) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	lease, active := f.memberLease(t)
	t.Fatalf("timed out waiting for %s (lease=%+v activeTurn=%q)", what, lease, active)
}

// TestTeamSendNoWaitQueuedBehindHumanTurnKeepsHumanControl covers the queued
// vs dispatched split: a wait=false send queued behind a human member turn must
// not claim the turn, so the human can still Stop it; once the queued send
// dispatches, the Team Lead owns the turn and human Stops (empty or stale turn
// IDs) are refused or ignored rather than cancelling Team work.
func TestTeamSendNoWaitQueuedBehindHumanTurnKeepsHumanControl(t *testing.T) {
	f := newCoopFixture(t)
	humanTurnID := f.startHumanTurn(t)

	f.prompt(t, f.lead.SessionID, fmt.Sprintf("%s %s%s", coopNoWaitSend, coopTarget, f.mem.SessionID))
	waitForTurnIdle(t, f.ctx, f.cli, f.lead.SessionID)

	f.waitForLease(t, "queued Team send to mark the Team Lead busy", func(l *protocol.TeamLeaseInfo, _ string) bool {
		return l != nil && l.LeadBusy
	})
	if lease, _ := f.memberLease(t); lease.TeamTurnActive {
		t.Fatalf("queued Team send must not claim the human's running turn: %+v", lease)
	}

	// The human still owns the running turn and can stop it.
	if err := f.cli.Cancel(f.ctx, f.mem.SessionID, ""); err != nil {
		t.Fatalf("human Stop while a Team send is queued must succeed, got: %v", err)
	}
	awaitSignal(t, f.teamStarted, "queued Team send to dispatch after the human turn ended")
	f.waitForLease(t, "dispatched Team turn to be claimed", func(l *protocol.TeamLeaseInfo, active string) bool {
		return l != nil && l.TeamTurnActive && active != ""
	})

	// A stale human turn ID is ignored and an empty one is refused.
	if err := f.cli.Cancel(f.ctx, f.mem.SessionID, humanTurnID); err != nil {
		t.Fatalf("stale-turn Cancel should be a no-op, got: %v", err)
	}
	if err := f.cli.Cancel(f.ctx, f.mem.SessionID, ""); err == nil {
		t.Fatal("expected human Stop on a Team Lead turn to be refused")
	}
	time.Sleep(coopSettleDelay)
	if lease, active := f.memberLease(t); !lease.TeamTurnActive || active == "" {
		t.Fatalf("Team turn must survive human Stop attempts (lease=%+v activeTurn=%q)", lease, active)
	}

	close(f.releaseTeam)
	waitForTurnIdle(t, f.ctx, f.cli, f.mem.SessionID)
	f.waitForLease(t, "Team Lead to go idle after the Team turn", func(l *protocol.TeamLeaseInfo, _ string) bool {
		return l != nil && !l.LeadBusy && !l.TeamTurnActive
	})
}

// TestTeamLeadStopWhileWaitingKeepsHumanMemberTurn verifies that stopping a
// Team Lead blocked on a member's human turn aborts only the Team Lead's wait:
// the human turn keeps running to completion and the queued Team work never
// dispatches.
func TestTeamLeadStopWhileWaitingKeepsHumanMemberTurn(t *testing.T) {
	f := newCoopFixture(t)
	f.startHumanTurn(t)

	leadTurnID := f.prompt(t, f.lead.SessionID, fmt.Sprintf("%s %s%s", coopWaitSend, coopTarget, f.mem.SessionID))
	time.Sleep(coopSettleDelay)
	if err := f.cli.Cancel(f.ctx, f.lead.SessionID, leadTurnID); err != nil {
		t.Fatalf("Cancel(lead): %v", err)
	}
	waitForTurnIdle(t, f.ctx, f.cli, f.lead.SessionID)

	if _, active := f.memberLease(t); active == "" {
		t.Fatal("stopping Team Lead cancelled the human's own member turn")
	}
	f.humanReleased.Store(true)
	close(f.releaseHuman)
	waitForTurnIdle(t, f.ctx, f.cli, f.mem.SessionID)
	if !f.humanFinished.Load() {
		t.Fatal("human member turn did not run to completion")
	}
	time.Sleep(coopSettleDelay)
	if n := f.quickTeamRuns.Load(); n != 0 {
		t.Fatalf("Team send dispatched %d time(s) after Team Lead was stopped", n)
	}
}

// TestTeamConfigureMemberWaitsForHumanTurn verifies team_configure_member
// waits for a member's in-flight human turn instead of failing or mutating the
// session mid-turn, then applies once the human turn ends.
func TestTeamConfigureMemberWaitsForHumanTurn(t *testing.T) {
	f := newCoopFixture(t)
	f.startHumanTurn(t)

	f.prompt(t, f.lead.SessionID, fmt.Sprintf("%s %s%s", coopConfigure, coopTarget, f.mem.SessionID))
	time.Sleep(coopSettleDelay)
	f.humanReleased.Store(true)
	close(f.releaseHuman)
	waitForTurnIdle(t, f.ctx, f.cli, f.lead.SessionID)
	snap := waitForTurnIdle(t, f.ctx, f.cli, f.mem.SessionID)

	if f.toolResultBeforeHumanRelease.Load() {
		t.Fatalf("team_configure_member returned before the human turn ended: %v", f.leadToolResult.Load())
	}
	if snap.Session.Mode != "ask" {
		t.Fatalf("expected member mode ask after configure, got %q (tool result: %v)", snap.Session.Mode, f.leadToolResult.Load())
	}
}

// TestTeamMemberUserConfiguredOnlyAfterSuccessfulChange verifies rejected
// per-chat changes never freeze an attached member against Team Lead
// configuration, while a successful one does.
func TestTeamMemberUserConfiguredOnlyAfterSuccessfulChange(t *testing.T) {
	f := newCoopFixture(t)
	// Adopted members start user-configured, so exercise a member the Team
	// Lead created itself.
	f.prompt(t, f.lead.SessionID, coopCreate)
	waitForTurnIdle(t, f.ctx, f.cli, f.lead.SessionID)

	createdMember := func() protocol.TeamMemberSummary {
		t.Helper()
		snap, err := f.cli.SessionSnapshot(f.ctx, f.lead.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if team := snap.Session.Status.Team; team != nil {
			for _, m := range team.Members {
				if m.Name == coopCreatedName {
					return m
				}
			}
		}
		t.Fatalf("Team Lead did not create member %q (tool result: %v)", coopCreatedName, f.leadToolResult.Load())
		return protocol.TeamMemberSummary{}
	}
	created := createdMember()
	if created.Adopted || created.UserConfigured {
		t.Fatalf("fresh member must start unconfigured: %+v", created)
	}
	memberID := created.SessionID

	if _, err := f.cli.PromptsSelect(f.ctx, protocol.PromptsSelectParams{
		SessionID: memberID, PresetID: "no-such-prompt", Scope: "chat",
	}); err == nil {
		t.Fatal("expected unknown prompt preset to be rejected")
	}
	if _, err := f.cli.ModelsSelect(f.ctx, protocol.ModelsSelectParams{
		SessionID: memberID, ProviderID: "no-such-provider", Model: "no-such-model", Scope: "chat",
	}); err == nil {
		t.Fatal("expected unknown provider/model to be rejected")
	}
	if createdMember().UserConfigured {
		t.Fatal("rejected per-chat changes must not mark the member as user-configured")
	}

	if _, err := f.cli.PromptsSave(f.ctx, protocol.PromptsSaveParams{
		SessionID: memberID, Name: "specialist", Body: "You are a specialist.", Create: true,
	}); err != nil {
		t.Fatalf("PromptsSave: %v", err)
	}
	if _, err := f.cli.PromptsSelect(f.ctx, protocol.PromptsSelectParams{
		SessionID: memberID, PresetID: "specialist", Scope: "chat",
	}); err != nil {
		t.Fatalf("PromptsSelect(specialist): %v", err)
	}
	if !createdMember().UserConfigured {
		t.Fatal("successful per-chat change must mark the member as user-configured")
	}
}
