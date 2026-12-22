package goal

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestParseDecision(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    Decision
		wantErr bool
	}{
		{
			name: "clean legacy JSON",
			raw:  `{"done": true, "reason": "all tests pass"}`,
			want: Decision{Done: true, Reason: "all tests pass"},
		},
		{
			name: "evidence-before-verdict JSON with criteria",
			raw:  `{"evidence":["read main.go","inspected shot.png"],"criteria":[{"id":"c1","passed":true,"evidence":"verified"}],"reason":"all criteria met","done":true}`,
			want: Decision{
				Evidence: []string{"read main.go", "inspected shot.png"},
				Criteria: []CriterionVerdict{{ID: "c1", Passed: true, Evidence: "verified"}},
				Reason:   "all criteria met",
				Done:     true,
			},
		},
		{
			name: "markdown wrapped",
			raw:  "```json\n{\"done\": false, \"reason\": \"still failing\"}\n```",
			want: Decision{Done: false, Reason: "still failing"},
		},
		{
			name:    "invalid",
			raw:     "not json",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseDecision(tt.raw)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseDecision() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && (got.Done != tt.want.Done || got.Reason != tt.want.Reason || len(got.Criteria) != len(tt.want.Criteria)) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestReconcileCriteriaDeterministicallyOverridesPrematureDone(t *testing.T) {
	t.Parallel()
	g := &Goal{
		Objective: "Build UI",
		Criteria: []Criterion{
			{ID: "c1", Category: CategoryCheck, Description: "tests pass", Verification: "go test"},
			{ID: "c2", Category: CategoryVisual, Description: "button visible", Verification: "inspect screenshot"},
		},
	}

	// Judge hallucinates done=true while c2 is false.
	dec, progressed := ReconcileCriteria(g, Decision{
		Criteria: []CriterionVerdict{
			{ID: "c1", Passed: true, Evidence: "go test passed"},
			{ID: "c2", Passed: false, Evidence: "button clipped"},
		},
		Reason: "mostly done",
		Done:   true,
	})
	if dec.Done {
		t.Fatal("ReconcileCriteria must override Done=false when any criterion fails")
	}
	if !progressed {
		t.Fatal("expected progressed=true after c1 flipped from false to true")
	}
	if !strings.Contains(dec.Reason, "c2") {
		t.Fatalf("expected failing criterion ID c2 in reason, got %q", dec.Reason)
	}
	if !g.Criteria[0].Passed || g.Criteria[1].Passed {
		t.Fatalf("unexpected criteria state: %+v", g.Criteria)
	}

	// Once c2 also passes, Done=true is preserved.
	dec2, progressed2 := ReconcileCriteria(g, Decision{
		Criteria: []CriterionVerdict{
			{ID: "c1", Passed: true, Evidence: "go test passed"},
			{ID: "c2", Passed: true, Evidence: "button clearly centered"},
		},
		Reason: "all verified",
		Done:   true,
	})
	if !dec2.Done || !progressed2 {
		t.Fatalf("expected Done=true and progressed=true, got done=%v progressed=%v", dec2.Done, progressed2)
	}
}

func TestWithinCaps(t *testing.T) {
	t.Parallel()
	g := &Goal{MaxTurns: 5, TurnCount: 5}
	ok, status := withinCaps(g)
	if ok {
		t.Error("expected false at max turns")
	}
	if status != StatusBudgetLimited {
		t.Errorf("expected StatusBudgetLimited, got %s", status)
	}

	g.TurnCount = 4
	ok, status = withinCaps(g)
	if !ok {
		t.Error("expected true below max turns")
	}
	if status != StatusActive {
		t.Errorf("expected StatusActive, got %s", status)
	}
}

type fakeGenerator struct {
	text    string
	err     error
	lastReq *provider.GenerateRequest
}

func (f *fakeGenerator) GenerateContentStream(ctx context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	f.lastReq = req
	if f.err != nil {
		return nil, f.err
	}
	ch := make(chan provider.StreamResponse, 1)
	ch <- provider.StreamResponse{TextDelta: f.text}
	close(ch)
	return ch, nil
}

func TestEvaluatorPromptStance(t *testing.T) {
	t.Parallel()
	needles := []string{
		"You did not do this work",
		"read-only tools",
		"working tree as it is now",
		"do not rely on git history",
		"visually inspect",
		"Do not do the work",
		`"evidence"`,
		`"criteria"`,
		`"done": bool`,
	}
	for _, n := range needles {
		if !strings.Contains(EvaluatorPrompt, n) {
			t.Errorf("EvaluatorPrompt missing %q", n)
		}
	}
}

func TestEvaluatorUserPromptIncludesSpecCriteriaAndImages(t *testing.T) {
	t.Parallel()
	g := &Goal{
		Objective: "build neon obby",
		SpecPath:  "docs/plans/build-neon-obby-goal.md",
		Criteria: []Criterion{
			{ID: "c1", Category: CategoryVisual, Description: "5 neon platforms", Verification: "viewport screenshot"},
		},
	}
	got := EvaluatorUserPromptForGoal(g, "Assistant:\nwrote file\n", "go test\nSuccess", 2)
	for _, want := range []string{
		"Objective: build neon obby",
		"docs/plans/build-neon-obby-goal.md",
		`id="c1"`,
		"2 image(s) captured by the worker",
		"wrote file",
		"Deterministic checks ground truth",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestRunModelEvaluator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gen := &fakeGenerator{text: `{"evidence":["checked"],"reason":"looks good","done":true}`}

	dec, err := runModelEvaluator(ctx, &Goal{Objective: "fix stuff"}, gen, "transcript", "checks")
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Done || dec.Reason != "looks good" {
		t.Errorf("unexpected decision: %+v", dec)
	}
	if gen.lastReq == nil || !gen.lastReq.OneShot {
		t.Errorf("expected evaluator request OneShot=true, got %+v", gen.lastReq)
	}
}
