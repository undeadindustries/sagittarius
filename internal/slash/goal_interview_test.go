package slash_test

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestGoalInterviewFlagParsing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		input         string
		wantInterview bool
		wantObj       string
		wantErr       bool
	}{
		{name: "shorthand interview", input: "/goal --interview build a Roblox obby", wantInterview: true, wantObj: "build a Roblox obby"},
		{name: "clarify alias", input: "/goal --clarify design dark theme", wantInterview: true, wantObj: "design dark theme"},
		{name: "short -i flag", input: "/goal -i build a CLI", wantInterview: true, wantObj: "build a CLI"},
		{name: "start subcommand with interview", input: "/goal start --interview refactor auth", wantInterview: true, wantObj: "refactor auth"},
		{name: "multiline interview flag", input: "/goal --interview\nbuild multi-line goal", wantInterview: true, wantObj: "build multi-line goal"},
		{name: "plain goal stays active", input: "/goal fix tests", wantInterview: false, wantObj: "fix tests"},
		{name: "missing objective errors", input: "/goal --interview", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hooks := &mockHooks{}
			proc := slash.NewProcessor()
			res := proc.Process(context.Background(), tc.input, slash.Deps{Hooks: hooks})
			if tc.wantErr {
				if res.Err == nil {
					t.Fatalf("expected error for %q, got nil", tc.input)
				}
				return
			}
			if res.Err != nil {
				t.Fatalf("unexpected error: %v", res.Err)
			}
			if hooks.goal == nil {
				t.Fatal("expected goal to be set")
			}
			wantStatus := goal.StatusActive
			if tc.wantInterview {
				wantStatus = goal.StatusInterviewing
			}
			if hooks.goal.Status != wantStatus {
				t.Fatalf("goal.Status = %q, want %q", hooks.goal.Status, wantStatus)
			}
			if hooks.goal.Objective != tc.wantObj {
				t.Fatalf("goal.Objective = %q, want %q", hooks.goal.Objective, tc.wantObj)
			}
			if tc.wantInterview && !strings.Contains(res.SubmitPrompt, tc.wantObj) {
				t.Fatalf("expected interview submit prompt to contain objective, got %q", res.SubmitPrompt)
			}
		})
	}
}
