package slash_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestProceedCommand(t *testing.T) {
	t.Run("proceeds with latest plan and switches from plan to agent mode", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModePlan
		hooks.latestPlan = &planflow.Card{
			Path:    "docs/plans/add-flag.md",
			Title:   "Add Version Flag",
			Summary: "Adds --version.",
		}
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), "/proceed", deps)
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		if !res.Handled {
			t.Fatal("expected Handled=true")
		}
		if len(hooks.setModeCalls) != 1 || hooks.setModeCalls[0] != modes.ModeAgent {
			t.Fatalf("setModeCalls = %v, want [agent]", hooks.setModeCalls)
		}
		kind, card, count, ok := planflow.ParseResponse(res.SubmitPrompt)
		if !ok || kind != planflow.ActionProceed || count != 0 || card.Path != "docs/plans/add-flag.md" || card.Title != "Add Version Flag" {
			t.Fatalf("ParseResponse(%q) = (%q, %+v, %d, %v)", res.SubmitPrompt, kind, card, count, ok)
		}
	})

	t.Run("already in agent mode skips mode switch", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModeAgent
		hooks.latestPlan = &planflow.Card{Path: "docs/plans/x.md", Title: "Plan X"}
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), "/proceed", deps)
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		if len(hooks.setModeCalls) != 0 {
			t.Fatalf("expected no mode switch when already in agent mode, got %v", hooks.setModeCalls)
		}
	})

	t.Run("explicit quoted path delegates to ResolvePlanCard", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModePlan
		var gotPath string
		hooks.resolvePlanCard = func(p string) (planflow.Card, error) {
			gotPath = p
			return planflow.Card{Path: "docs/plans/my plan.md", Title: "My Plan"}, nil
		}
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), `/proceed "docs/plans/my plan.md"`, deps)
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		if gotPath != "docs/plans/my plan.md" {
			t.Errorf("gotPath = %q, want %q", gotPath, "docs/plans/my plan.md")
		}
		kind, card, _, ok := planflow.ParseResponse(res.SubmitPrompt)
		if !ok || kind != planflow.ActionProceed || card.Path != "docs/plans/my plan.md" {
			t.Fatalf("unexpected prompt: %q", res.SubmitPrompt)
		}
	})

	t.Run("appends leading @skill: tokens after planflow preamble without breaking path resolution", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModePlan
		hooks.latestPlan = &planflow.Card{
			Path:  "docs/plans/auth.md",
			Title: "Auth Plan",
		}
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), `/proceed @skill:golang @skill:my\ skill`, deps)
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		kind, card, _, ok := planflow.ParseResponse(res.SubmitPrompt)
		if !ok || kind != planflow.ActionProceed || card.Path != "docs/plans/auth.md" {
			t.Fatalf("ParseResponse failed on skill-annotated proceed prompt: %q", res.SubmitPrompt)
		}
		if !strings.HasSuffix(res.SubmitPrompt, `@skill:golang @skill:my\ skill`) {
			t.Fatalf("SubmitPrompt missing trailing skills: %q", res.SubmitPrompt)
		}
	})

	t.Run("errors cleanly when no plan presented and no path passed", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModePlan
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), "/proceed", deps)
		if res.Err == nil {
			t.Fatal("expected error when no plan is available")
		}
		if len(hooks.setModeCalls) != 0 {
			t.Errorf("mode must not change on error, got %v", hooks.setModeCalls)
		}
	})

	t.Run("propagates ResolvePlanCard error without switching mode", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModePlan
		hooks.resolvePlanCard = func(string) (planflow.Card, error) {
			return planflow.Card{}, errors.New("outside docs/plans")
		}
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), "/proceed ../secret.md", deps)
		if res.Err == nil {
			t.Fatal("expected error")
		}
		if len(hooks.setModeCalls) != 0 {
			t.Errorf("mode must not change on error, got %v", hooks.setModeCalls)
		}
	})

	t.Run("refuses while a turn is active without switching mode", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModePlan
		hooks.turnActive = true
		hooks.latestPlan = &planflow.Card{Path: "docs/plans/busy.md", Title: "Busy Plan"}
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), "/proceed", deps)
		if res.Err == nil {
			t.Fatal("expected error when turn is active")
		}
		if res.SubmitPrompt != "" {
			t.Errorf("SubmitPrompt = %q, want empty when busy", res.SubmitPrompt)
		}
		if len(hooks.setModeCalls) != 0 {
			t.Errorf("mode must not switch when busy, got %v", hooks.setModeCalls)
		}
	})

	t.Run("keeps team-lead mode intact and emits team-lead proceed prompt", func(t *testing.T) {
		deps, _, hooks := testDeps(t, nil)
		hooks.interactionMode = modes.ModeTeamLead
		hooks.latestPlan = &planflow.Card{Path: "docs/plans/lead-plan.md", Title: "Lead Master Plan"}
		proc := slash.NewProcessor()
		res := proc.Process(context.Background(), "/proceed", deps)
		if res.Err != nil {
			t.Fatalf("unexpected error: %v", res.Err)
		}
		if len(hooks.setModeCalls) != 0 {
			t.Errorf("Team Lead /proceed must not switch mode, got %v", hooks.setModeCalls)
		}
		kind, card, count, ok := planflow.ParseResponse(res.SubmitPrompt)
		if !ok || kind != planflow.ActionProceed || count != 0 || card.Path != "docs/plans/lead-plan.md" {
			t.Fatalf("ParseResponse = (%q, %+v, %d, %v), prompt=%q", kind, card, count, ok, res.SubmitPrompt)
		}
		if !strings.Contains(res.SubmitPrompt, "coordinate your Team Members") {
			t.Errorf("expected Team Lead coordination preamble, got %q", res.SubmitPrompt)
		}
	})
}
