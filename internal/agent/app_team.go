package agent

import (
	"context"
	"fmt"
	"strings"
)

func (h *appHooks) HasTeamController() bool {
	return h != nil && h.app != nil && h.app.runner != nil && h.app.runner.TeamController() != nil
}

func (h *appHooks) IsLeasedMember() bool {
	return h != nil && h.app != nil && h.app.runner != nil && h.app.runner.IsLeasedMember()
}

func (h *appHooks) IsLeadBusyForMember() bool {
	return h != nil && h.app != nil && h.app.runner != nil && h.app.runner.IsLeadBusyForMember()
}

func (h *appHooks) LeasedByTitle() string {
	if !h.HasTeamController() {
		return ""
	}
	return h.app.runner.TeamController().LeasedByTitle()
}

func (h *appHooks) TeamStatusText(ctx context.Context) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	tc := h.app.runner.TeamController()
	if tc.IsLeasedMember() {
		title := tc.LeasedByTitle()
		if title == "" {
			title = "Team Lead"
		}
		if tc.IsLeadBusyForMember() {
			return fmt.Sprintf("Attached to Team Lead: %s (actively working)\nModel/Orchestrator tuning and /btw remain available; run /team detach or /takeover to detach.", title), nil
		}
		return fmt.Sprintf("Attached to Team Lead: %s (idle — direct prompting and tuning are available)\nRun /team detach or /takeover to remove this chat from the team.", title), nil
	}
	st, err := tc.Status(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	planGate := "on"
	if !st.RequirePlanBeforeEdits {
		planGate = "off"
	}
	createGate := "on"
	if !st.AllowCreateMembers {
		createGate = "off"
	}
	fmt.Fprintf(&b, "Team ID: %s  (plan-gate: %s · create-members: %s · member turns: %d/%d)\n", st.TeamID, planGate, createGate, st.MemberTurnsUsed, st.MaxMemberTurns)
	if len(st.Grants) == 0 {
		b.WriteString("Granted projects: (none — run /team grant <path>)\n")
	} else {
		b.WriteString("Granted projects:\n")
		for _, g := range st.Grants {
			hostPrefix := ""
			if g.HostID != "" {
				hostPrefix = g.HostID + ":"
			}
			lockTag := ""
			if g.LockedByTeam {
				lockTag = " [locked]"
			}
			fmt.Fprintf(&b, "  - %s%s%s\n", hostPrefix, g.Root, lockTag)
		}
	}
	if len(st.Members) == 0 {
		b.WriteString("Team members: (none)")
	} else {
		b.WriteString("Team members:\n")
		for _, m := range st.Members {
			planTag := ""
			if m.PlanApproved {
				planTag = " · plan approved"
			}
			descTag := ""
			if m.Description != "" {
				descTag = " — " + m.Description
			}
			fmt.Fprintf(&b, "  - %s (%s) · mode=%s · state=%s%s%s\n", m.Name, m.MemberID, m.Mode, m.State, planTag, descTag)
		}
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func (h *appHooks) TeamGrantProject(ctx context.Context, hostID, root string) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	if err := h.app.runner.TeamController().GrantWorkspace(ctx, hostID, root); err != nil {
		return "", err
	}
	if hostID != "" {
		return fmt.Sprintf("Granted project access: %s:%s", hostID, root), nil
	}
	return fmt.Sprintf("Granted project access: %s", root), nil
}

func (h *appHooks) TeamRevokeProject(ctx context.Context, hostID, root string) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	if err := h.app.runner.TeamController().RevokeWorkspace(ctx, hostID, root); err != nil {
		return "", err
	}
	if hostID != "" {
		return fmt.Sprintf("Revoked project access: %s:%s", hostID, root), nil
	}
	return fmt.Sprintf("Revoked project access: %s", root), nil
}

func (h *appHooks) TeamAttachSession(ctx context.Context, sessionID, roleName, description string) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	info, err := h.app.runner.TeamController().AttachExistingSession(ctx, sessionID, roleName, description)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Attached session %s as Team Member %q (%s).", info.MemberID, info.Name, info.Root), nil
}

func (h *appHooks) TeamReleaseMember(ctx context.Context, ref string) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	if err := h.app.runner.TeamController().ReleaseMember(ctx, TeamReleaseMemberReq{MemberID: ref}); err != nil {
		return "", err
	}
	return fmt.Sprintf("Released Team Member %q.", ref), nil
}

func (h *appHooks) TeamSetPlanGate(ctx context.Context, require bool) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	if err := h.app.runner.TeamController().SetRequirePlanBeforeEdits(ctx, require); err != nil {
		return "", err
	}
	if require {
		return "Plan-before-edits gate enabled for Team Members.", nil
	}
	return "Plan-before-edits gate disabled for Team Members.", nil
}

func (h *appHooks) TeamSetCreateMembers(ctx context.Context, allow bool) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	if err := h.app.runner.TeamController().SetAllowCreateMembers(ctx, allow); err != nil {
		return "", err
	}
	if allow {
		return "Team Lead member creation enabled.", nil
	}
	return "Team Lead member creation disabled (only user-attached chats may be used).", nil
}

func (h *appHooks) TeamTakeOver(ctx context.Context) (string, error) {
	if !h.HasTeamController() {
		return "", ErrNoTeamController
	}
	if err := h.app.runner.TeamController().TakeOver(ctx, true); err != nil {
		return "", err
	}
	return "Detached from Team Lead; manual chat control restored.", nil
}
