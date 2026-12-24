package goal

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

// DefaultEvaluatorTimeoutSeconds caps a tool-using evaluator turn.
const DefaultEvaluatorTimeoutSeconds = 600

// EvaluatorMaxToolRounds is the default cap on read-only tool rounds for the
// /goal judge. Configurable via sagittarius.goal.evaluatorMaxToolRounds up to
// MaxEvaluatorToolRoundsCap.
const (
	EvaluatorMaxToolRounds    = 12
	MaxEvaluatorToolRoundsCap = 30
)

// EvaluatorPrompt is the system instruction for the /goal judge. It enforces
// independent verification against the working tree, multimodal visual
// inspection, and evidence-before-verdict JSON output.
const EvaluatorPrompt = `You are the Goal Evaluator. You did not do this work. Decide whether the stated
objective has actually been met, not whether the worker believes it has.

You have read-only tools (including read_file for both source files and
.png/.jpeg/.webp/.gif screenshots, plus any read-only MCP inspection tools).
Use them. The transcript is the worker's account of what it did: a claim, not
evidence. Verify the claims that matter against the current state of the files
and visual artifacts.

Prefer mechanical and visual verification over guesswork:
- Run project checks, read files, search symbols, and inspect saved screenshots
  or attached worker images directly rather than trusting summaries.
- Read the working tree as it is now; do not rely on git history or commits,
  which may be stale or absent.
- Whenever the objective or acceptance criteria include visual, UI, 3D scene, or
  gameplay/playtest requirements, visually inspect the screenshots (attached
  images, read_file on saved images, or read-only MCP inspection tools). Reject
  completion (done: false) if required visual/playtest artifacts are missing,
  unverified, or visibly broken.
- When an objective is purely non-visual and not mechanically testable (e.g.
  prose wording or naming), say so in your evidence and judge on the file
  evidence you can gather. Do not withhold completion solely because no test
  covers purely editorial prose.

Do not do the work. Do not propose a better implementation. Decide only whether
the objective and every acceptance criterion are met, and if not, name the exact
failing gap.

Respond with strict JSON ONLY, ordering evidence and per-criterion verdicts
BEFORE your final done boolean:
{"evidence": ["concrete file/check/image observations"], "criteria": [{"id": "c1", "passed": true, "evidence": "why"}], "reason": "short explanation", "done": bool}`

// DecisionJSONNudge is the one-shot retry prompt when the judge's reply is
// not valid JSON.
const DecisionJSONNudge = `Your previous reply was not valid JSON. Respond with only the JSON object {"evidence": ["..."], "criteria": [{"id": "...", "passed": true, "evidence": "..."}], "reason": "short explanation", "done": bool}.`

// DecisionRoundCapWrapUp instructs the evaluator to emit its JSON verdict when
// it exhausts its read-only tool round budget.
const DecisionRoundCapWrapUp = `You have reached your read-only inspection round cap. Based strictly on the evidence gathered so far (treating any unverified requirement as not yet met), respond with ONLY the JSON object {"evidence": ["..."], "criteria": [{"id": "...", "passed": false, "evidence": "..."}], "reason": "short explanation", "done": bool}.`

// CriterionVerdict records the judge's pass/fail grading for one locked
// acceptance criterion.
type CriterionVerdict struct {
	ID       string `json:"id"`
	Passed   bool   `json:"passed"`
	Evidence string `json:"evidence,omitempty"`
}

// Decision represents the outcome of an evaluator check. Fields are ordered
// evidence-before-verdict to prevent autoregressive post-hoc rationalization.
type Decision struct {
	Evidence []string           `json:"evidence,omitempty"`
	Criteria []CriterionVerdict `json:"criteria,omitempty"`
	Reason   string             `json:"reason"`
	Done     bool               `json:"done"`
}

// Evaluate runs the single-shot completion check (retained for tests and
// callers with a pre-built generator). Production /goal evaluation runs the
// tool-using multimodal sub-runner in internal/agent.
func Evaluate(ctx context.Context, g *Goal, gen provider.ContentGenerator, transcript string, workDir string, timeout time.Duration) (Decision, error) {
	slog.Info("goal: evaluating", "objective", g.Objective, "turn", g.TurnCount)

	if timeout <= 0 {
		timeout = DefaultEvaluatorTimeoutSeconds * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	early, stop := CheckCaps(g)
	if stop {
		return early, nil
	}

	dec, err := runModelEvaluator(ctx, g, gen, transcript, "")
	if err != nil {
		slog.Error("goal: model evaluator failed", "err", err, "objective", g.Objective)
		return Decision{}, fmt.Errorf("goal: model evaluator: %w", err)
	}
	dec, _ = ReconcileCriteria(g, dec)
	return dec, nil
}

// CheckCaps checks whether g has reached its turn cap before consulting the
// evaluator model. Callers with live session token usage should prefer
// CheckCapsWithTokens so TokenBudget is enforced alongside MaxTurns.
func CheckCaps(g *Goal) (early Decision, stop bool) {
	early, _, stop = CheckCapsWithTokens(g, g.TokensBaseline)
	return early, stop
}

// CheckCapsWithTokens checks both the turn cap (MaxTurns) and optional token
// budget (TokenBudget relative to TokensBaseline) before running the judge.
func CheckCapsWithTokens(g *Goal, sessionTokens int) (early Decision, limitStatus Status, stop bool) {
	if g == nil {
		return Decision{}, StatusActive, false
	}
	if g.MaxTurns > 0 && g.TurnCount >= g.MaxTurns {
		return Decision{
			Done:   false,
			Reason: fmt.Sprintf("Hit limit: %s (%d/%d turns)", StatusBudgetLimited, g.TurnCount, g.MaxTurns),
		}, StatusBudgetLimited, true
	}
	if g.TokenBudget != nil && *g.TokenBudget > 0 {
		spent := sessionTokens - g.TokensBaseline
		if spent >= *g.TokenBudget {
			return Decision{
				Done:   false,
				Reason: fmt.Sprintf("Hit limit: %s (%d/%d tokens)", StatusBudgetLimited, spent, *g.TokenBudget),
			}, StatusBudgetLimited, true
		}
	}
	return Decision{}, StatusActive, false
}

// PrepareEvaluation checks turn caps. Deterministic check execution now runs
// through the workspace tools.Host in internal/agent for remote/Windows safety.
func PrepareEvaluation(ctx context.Context, g *Goal, workDir string) (detContext string, early Decision, stop bool, err error) {
	early, stop = CheckCaps(g)
	return "", early, stop, nil
}

func withinCaps(g *Goal) (bool, Status) {
	_, status, stop := CheckCapsWithTokens(g, g.TokensBaseline)
	return !stop, status
}

func runModelEvaluator(ctx context.Context, g *Goal, gen provider.ContentGenerator, transcript, detContext string) (Decision, error) {
	req := &provider.GenerateRequest{
		SystemInstruction: EvaluatorPrompt,
		Messages: []provider.Message{
			{Role: provider.RoleUser, Parts: []provider.Part{{Text: EvaluatorUserPromptForGoal(g, transcript, detContext, 0)}}},
		},
		OneShot: true,
	}

	ch, err := gen.GenerateContentStream(ctx, req)
	if err != nil {
		return Decision{}, fmt.Errorf("generate stream: %w", err)
	}

	var fullText strings.Builder
	for ev := range ch {
		if ev.Error != nil {
			return Decision{}, fmt.Errorf("stream event: %w", ev.Error)
		}
		if ev.TextDelta != "" {
			fullText.WriteString(ev.TextDelta)
		}
	}

	return ParseDecision(fullText.String())
}

// EvaluatorUserPrompt builds the user message the judge sees when no structured
// Goal spec/criteria exist.
func EvaluatorUserPrompt(objective, transcript, detContext string) string {
	return EvaluatorUserPromptForGoal(&Goal{Objective: objective}, transcript, detContext, 0)
}

// EvaluatorUserPromptForGoal builds the criteria-aware prompt for the /goal
// judge, including spec path, locked acceptance criteria, deterministic check
// outputs, and any inline screenshots attached from the worker's latest turn.
func EvaluatorUserPromptForGoal(g *Goal, transcript, detContext string, attachedImages int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Objective: %s\n", g.Objective)
	if g.SpecPath != "" {
		fmt.Fprintf(&b, "Goal Specification File: %s (use read_file if you need full details)\n", g.SpecPath)
	}
	if len(g.Criteria) > 0 {
		passed, total := g.CriteriaProgress()
		fmt.Fprintf(&b, "\nLocked Acceptance Criteria (%d/%d currently passing — grade EVERY item in your JSON `criteria` array):\n", passed, total)
		for _, c := range g.Criteria {
			mark := "[ ]"
			if c.Passed {
				mark = "[x]"
			}
			fmt.Fprintf(&b, "- %s id=%q category=%q: %s (verify: %s)\n", mark, c.ID, c.Category, c.Description, c.Verification)
		}
	}
	if attachedImages > 0 {
		fmt.Fprintf(&b, "\nAttached Visual Artifacts: %d image(s) captured by the worker during the latest turn are attached inline to this message. Inspect them directly.\n", attachedImages)
	}
	fmt.Fprintf(&b, "\nRecent Transcript (worker claims — verify independently):\n%s\n", transcript)
	if detContext != "" {
		fmt.Fprintf(&b, "\nDeterministic checks ground truth:\n%s\n", detContext)
	}
	return b.String()
}

// ReconcileCriteria applies the evaluator's per-criterion verdicts onto g and
// enforces the deterministic completion gate: when g has locked Criteria, every
// criterion must be graded Passed before Done may remain true. Returns the
// reconciled Decision and whether the passing criterion count increased.
func ReconcileCriteria(g *Goal, dec Decision) (Decision, bool) {
	if g == nil || len(g.Criteria) == 0 {
		return dec, false
	}
	prevPassed, _ := g.CriteriaProgress()
	verdicts := make(map[string]CriterionVerdict, len(dec.Criteria))
	for _, v := range dec.Criteria {
		if id := strings.TrimSpace(v.ID); id != "" {
			verdicts[id] = v
		}
	}

	var failing []string
	for i := range g.Criteria {
		c := &g.Criteria[i]
		v, ok := verdicts[c.ID]
		if ok {
			c.Passed = v.Passed
			if strings.TrimSpace(v.Evidence) != "" {
				c.Evidence = strings.TrimSpace(v.Evidence)
			}
		}
		if !c.Passed {
			failing = append(failing, c.ID)
		}
	}

	newPassed, _ := g.CriteriaProgress()
	progressed := newPassed > prevPassed

	if len(failing) > 0 && dec.Done {
		dec.Done = false
		gap := fmt.Sprintf("Unmet acceptance criteria: %s", strings.Join(failing, ", "))
		if strings.TrimSpace(dec.Reason) == "" {
			dec.Reason = gap
		} else {
			dec.Reason = strings.TrimSpace(dec.Reason) + " (" + gap + ")"
		}
	}
	return dec, progressed
}

// ParseDecision extracts a Decision from model output. It accepts a raw JSON
// object or one wrapped in markdown fences / surrounding prose.
func ParseDecision(raw string) (Decision, error) {
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start >= 0 && end > start {
		raw = raw[start : end+1]
	}

	var d Decision
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return Decision{}, fmt.Errorf("parse JSON: %w (raw: %q)", err, raw)
	}
	return d, nil
}
