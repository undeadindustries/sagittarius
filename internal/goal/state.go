package goal

import (
	"slices"
	"time"
)

// Status represents the lifecycle state of a goal.
type Status string

const (
	StatusInterviewing  Status = "interviewing"
	StatusActive        Status = "active"
	StatusPaused        Status = "paused"
	StatusBlocked       Status = "blocked"
	StatusBudgetLimited Status = "budget_limited"
	StatusComplete      Status = "complete"
)

// CriterionCategory classifies an acceptance criterion so the evaluator knows
// whether mechanical checks, functional behavior, or visual/playtest inspection
// is required.
type CriterionCategory string

const (
	CategoryFunctional CriterionCategory = "functional"
	CategoryVisual     CriterionCategory = "visual"
	CategoryCheck      CriterionCategory = "check"
)

// Criterion is one atomic, immutable acceptance requirement for a goal.
// Once a goal enters StatusActive, the worker may not delete or rewrite
// criteria; only the evaluator (or user) marks them Passed with evidence.
type Criterion struct {
	ID           string            `json:"id"`
	Category     CriterionCategory `json:"category"`
	Description  string            `json:"description"`
	Verification string            `json:"verification"`
	Passed       bool              `json:"passed"`
	Evidence     string            `json:"evidence,omitempty"`
}

// InterviewQA records one resolved discovery question/answer pair from
// `/goal --interview`.
type InterviewQA struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// Goal represents the runtime state of a session objective.
type Goal struct {
	Objective        string
	Status           Status
	StartedAt        time.Time
	TurnCount        int
	MaxTurns         int
	TokenBudget      *int
	TokensBaseline   int
	LastReason       string
	Note             string
	SpecPath         string
	SpecSHA256       string
	Criteria         []Criterion
	Decisions        []InterviewQA
	QuestionCount    int
	StallCount       int
	InterviewPending bool
}

// Clone returns a deep copy of Goal so readers cannot race concurrent updates
// under goalMu. Returns nil for a nil Goal.
func (g *Goal) Clone() *Goal {
	if g == nil {
		return nil
	}
	cp := *g
	if g.TokenBudget != nil {
		b := *g.TokenBudget
		cp.TokenBudget = &b
	}
	cp.Criteria = slices.Clone(g.Criteria)
	cp.Decisions = slices.Clone(g.Decisions)
	return &cp
}

// CriteriaProgress returns (passed, total) counts across g.Criteria.
func (g *Goal) CriteriaProgress() (passed, total int) {
	if g == nil {
		return 0, 0
	}
	total = len(g.Criteria)
	for _, c := range g.Criteria {
		if c.Passed {
			passed++
		}
	}
	return passed, total
}

// UncheckedCriteria returns copies of every criterion not yet marked Passed.
func (g *Goal) UncheckedCriteria() []Criterion {
	if g == nil || len(g.Criteria) == 0 {
		return nil
	}
	var out []Criterion
	for _, c := range g.Criteria {
		if !c.Passed {
			out = append(out, c)
		}
	}
	return out
}

// Snapshot is the JSON-serializable subset of Goal for session persistence.
type Snapshot struct {
	Objective        string        `json:"objective"`
	Status           string        `json:"status"`
	StartedAt        string        `json:"startedAt"`
	TurnCount        int           `json:"turnCount"`
	MaxTurns         int           `json:"maxTurns"`
	TokenBudget      *int          `json:"tokenBudget,omitempty"`
	TokensBaseline   int           `json:"tokensBaseline"`
	LastReason       string        `json:"lastReason,omitempty"`
	Note             string        `json:"note,omitempty"`
	SpecPath         string        `json:"specPath,omitempty"`
	SpecSHA256       string        `json:"specSha256,omitempty"`
	Criteria         []Criterion   `json:"criteria,omitempty"`
	Decisions        []InterviewQA `json:"decisions,omitempty"`
	QuestionCount    int           `json:"questionCount,omitempty"`
	StallCount       int           `json:"stallCount,omitempty"`
	InterviewPending bool          `json:"interviewPending,omitempty"`
}

// ToSnapshot converts a Goal to a Snapshot.
func (g *Goal) ToSnapshot() *Snapshot {
	if g == nil {
		return nil
	}
	var budget *int
	if g.TokenBudget != nil {
		b := *g.TokenBudget
		budget = &b
	}
	return &Snapshot{
		Objective:        g.Objective,
		Status:           string(g.Status),
		StartedAt:        g.StartedAt.UTC().Format(time.RFC3339Nano),
		TurnCount:        g.TurnCount,
		MaxTurns:         g.MaxTurns,
		TokenBudget:      budget,
		TokensBaseline:   g.TokensBaseline,
		LastReason:       g.LastReason,
		Note:             g.Note,
		SpecPath:         g.SpecPath,
		SpecSHA256:       g.SpecSHA256,
		Criteria:         slices.Clone(g.Criteria),
		Decisions:        slices.Clone(g.Decisions),
		QuestionCount:    g.QuestionCount,
		StallCount:       g.StallCount,
		InterviewPending: g.InterviewPending,
	}
}

// FromSnapshot creates a Goal from a Snapshot.
func FromSnapshot(s *Snapshot) *Goal {
	if s == nil {
		return nil
	}
	startedAt, err := time.Parse(time.RFC3339Nano, s.StartedAt)
	if err != nil {
		startedAt = time.Now()
	}
	var budget *int
	if s.TokenBudget != nil {
		b := *s.TokenBudget
		budget = &b
	}
	st := Status(s.Status)
	return &Goal{
		Objective:        s.Objective,
		Status:           st,
		StartedAt:        startedAt,
		TurnCount:        s.TurnCount,
		MaxTurns:         s.MaxTurns,
		TokenBudget:      budget,
		TokensBaseline:   s.TokensBaseline,
		LastReason:       s.LastReason,
		Note:             s.Note,
		SpecPath:         s.SpecPath,
		SpecSHA256:       s.SpecSHA256,
		Criteria:         slices.Clone(s.Criteria),
		Decisions:        slices.Clone(s.Decisions),
		QuestionCount:    s.QuestionCount,
		StallCount:       s.StallCount,
		InterviewPending: s.InterviewPending || st == StatusInterviewing,
	}
}
