package tools

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/modes"
)

func TestTeamLeadModeBlocksWaitUntilAndAllowsTeamStatusInGoalInterview(t *testing.T) {
	ws, err := NewWorkspace(t.TempDir(), LocalHost{})
	if err != nil {
		t.Fatal(err)
	}

	if ok, reason := InteractionModeAllowTool(modes.ModeTeamLead, nil, WaitUntilToolName, nil, ws); ok {
		t.Fatalf("expected wait_until to be blocked in ModeTeamLead, got allowed")
	} else if reason == "" {
		t.Fatal("expected non-empty denial reason for wait_until in ModeTeamLead")
	}

	if ok, reason := goalInterviewAllow(TeamStatusToolName, nil, nil); !ok {
		t.Fatalf("expected team_status to be allowed in PolicyGoalInterview, got denied: %s", reason)
	}

	if ok, reason := InteractionModeAllowTool(modes.ModePlan, nil, PresentPlanToolName, map[string]any{
		PresentPlanParamPath: ".sagittarius/team/team-1/coder/plan.md",
	}, ws); !ok {
		t.Fatalf("expected present_plan under .sagittarius/team/ to be allowed in ModePlan, got denied: %s", reason)
	}
}
