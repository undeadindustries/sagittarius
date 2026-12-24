package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/lsp"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/prompt"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// Review verdicts a reviewer child can return. "unknown" means the child never
// wrote a parseable verdict line; the hand-off still carries its findings.
const (
	reviewVerdictPass    = "pass"
	reviewVerdictFail    = "fail"
	reviewVerdictUnknown = "unknown"
	reviewVerdictError   = "error"
)

// reviewFindingsRunes caps the reviewer text carried to the parent. A review
// is advisory — it must never cost more context than the change it covers.
const reviewFindingsRunes = 4000

// reviewDiffRunes caps the per-file diff handed to the reviewer.
const reviewDiffRunes = 12000

// batchReviewTotalDiffRunes caps the combined diff text for one review. Past
// it the reviewer gets a file list to read itself rather than a truncated
// wall of diffs that hides the seams it exists to check.
const batchReviewTotalDiffRunes = 64000

// batchReviewRequestRunes caps the user's request text handed to the reviewer
// and fix children. The request is what the contract is checked against, so
// it must be present, but a pasted epic must not dominate the review prompt.
const batchReviewRequestRunes = 4000

// batchOutcome is one successful code_task child's contribution to the batch
// review: what it was asked to do, what it reported, and what it touched.
type batchOutcome struct {
	itemIndex int
	desc      string
	summary   string
	files     []string
	lease     []string
}

// runBatchReview is the scheduler's subagent batch finalizer (AD-153). It
// reviews all of a turn's successful code_task children at once — against the
// shared contract and, crucially, against each other, since the cross-file
// seams are exactly what no per-child review can see. On a FAIL it runs one
// bounded fix-and-re-review loop; a batch that still fails is handed to the
// parent as needs_changes with the findings attached.
func (r *Runner) runBatchReview(ctx context.Context, batch []tools.SubagentBatchItem, emit func(ui.StreamEvent)) error {
	r.notifyLSPBatchFiles(batch)

	if !config.ReviewSubagentsEnabled(r.settingsSnapshot(), nil) {
		return nil
	}

	contract := ""
	var outcomes []batchOutcome
	for i, item := range batch {
		if contract == "" {
			contract, _ = item.Call.Args[tools.CodeTaskParamContract].(string)
		}
		resp := item.Response.Response
		if resp == nil {
			continue
		}
		if errText, _ := resp["error"].(string); errText != "" {
			continue
		}
		// Only completed children are reviewed: a failed child changed nothing
		// the parent trusts, and an incomplete (round-capped) one is reported
		// as partial work already.
		if status, _ := resp["status"].(string); status != subagentStatusCompleted {
			continue
		}
		files := stringList(resp["files_changed"])
		if len(files) == 0 {
			continue
		}
		desc, _ := item.Call.Args[tools.TaskParamDescription].(string)
		summary, _ := resp["summary"].(string)
		outcomes = append(outcomes, batchOutcome{
			itemIndex: i,
			desc:      desc,
			summary:   summary,
			files:     files,
			lease:     stringList(resp["lease"]),
		})
	}
	if len(outcomes) == 0 {
		return nil
	}

	var files, leasePatterns []string
	seenFile, seenLease := map[string]bool{}, map[string]bool{}
	for _, o := range outcomes {
		for _, f := range o.files {
			if !seenFile[f] {
				seenFile[f] = true
				files = append(files, f)
			}
		}
		for _, p := range o.lease {
			if !seenLease[p] {
				seenLease[p] = true
				leasePatterns = append(leasePatterns, p)
			}
		}
	}

	baseID := batch[outcomes[0].itemIndex].Call.ID
	review := r.reviewAndFix(ctx, baseID, contract, outcomes, files, leasePatterns, emit)
	if err := ctx.Err(); err != nil {
		return err
	}

	for k, o := range outcomes {
		resp := batch[o.itemIndex].Response.Response
		if k == 0 {
			resp["batch_review"] = review
			continue
		}
		resp["batch_review"] = fmt.Sprintf("verdict %s; the full batch review is on the first code_task result", review["verdict"])
	}
	return nil
}

// notifyLSPBatchFiles informs any already-running workspace LSP servers in the
// shared pool about files created or updated across a code_task batch (and any
// subsequent batch_fix round) so cross-file symbol resolution sees new sibling
// modules immediately when the batch settles.
func (r *Runner) notifyLSPBatchFiles(batch []tools.SubagentBatchItem) {
	if r == nil || r.runtime == nil || r.runtime.LSPPool == nil {
		return
	}
	seen := make(map[string]bool)
	var absPaths []string
	for _, item := range batch {
		resp := item.Response.Response
		if resp == nil {
			continue
		}
		for _, rel := range stringList(resp["files_changed"]) {
			if rel == "" || seen[rel] {
				continue
			}
			seen[rel] = true
			if abs := r.resolveBatchFileAbs(rel); abs != "" {
				absPaths = append(absPaths, abs)
			}
		}
	}
	if len(absPaths) > 0 {
		r.runtime.LSPPool.NotifyFilesChanged(absPaths, lsp.FileChangeCreated)
	}
}

func (r *Runner) resolveBatchFileAbs(rel string) string {
	if r.workspace != nil {
		if abs, err := r.workspace.ResolvePath(rel); err == nil {
			return abs
		}
	}
	if r.workDir == "" {
		return ""
	}
	if strings.HasPrefix(r.workDir, "/") && !strings.ContainsRune(r.workDir, '\\') {
		return path.Join(r.workDir, strings.ReplaceAll(rel, "\\", "/"))
	}
	return filepath.Join(r.workDir, rel)
}

// reviewAndFix runs the reviewer, then the bounded fix-and-re-review loop
// while the verdict is FAIL. The returned map is the batch_review block
// attached to the hand-off.
func (r *Runner) reviewAndFix(ctx context.Context, baseID, contract string, outcomes []batchOutcome, files, leasePatterns []string, emit func(ui.StreamEvent)) map[string]any {
	maxFix := config.ResolveSubagentMaxFixRounds(r.sagittariusSettings(), config.DefaultSubagentMaxFixRounds)

	review, err := r.reviewBatch(ctx, baseID, 1, contract, outcomes, files, emit)
	if err != nil {
		return map[string]any{"verdict": reviewVerdictError, "findings": err.Error()}
	}

	fixRounds := 0
	var fixFiles []string
	for review["verdict"] == reviewVerdictFail && fixRounds < maxFix {
		fixRounds++
		findings, _ := review["findings"].(string)
		fixed, fixErr := r.runBatchFix(ctx, baseID, fixRounds, contract, leasePatterns, findings, files, emit)
		if fixErr != nil {
			if ctx.Err() != nil {
				return map[string]any{"verdict": reviewVerdictError, "findings": fixErr.Error()}
			}
			// A fix child that cannot run leaves the failing review in place;
			// the parent gets needs_changes below.
			fixRounds--
			break
		}
		fixFiles = unionStrings(fixFiles, fixed)
		files = unionStrings(files, fixed)
		if r.runtime != nil && r.runtime.LSPPool != nil && len(fixed) > 0 {
			absFixed := make([]string, 0, len(fixed))
			for _, f := range fixed {
				if abs := r.resolveBatchFileAbs(f); abs != "" {
					absFixed = append(absFixed, abs)
				}
			}
			if len(absFixed) > 0 {
				r.runtime.LSPPool.NotifyFilesChanged(absFixed, lsp.FileChangeChanged)
			}
		}
		review, err = r.reviewBatchWithDelta(ctx, baseID, fixRounds+1, contract, outcomes, files, findings, fixed, emit)
		if err != nil {
			return map[string]any{"verdict": reviewVerdictError, "findings": err.Error()}
		}
	}

	out := map[string]any{
		"verdict":    review["verdict"],
		"findings":   review["findings"],
		"fix_rounds": fixRounds,
	}
	if len(fixFiles) > 0 {
		out["fix_files_changed"] = fixFiles
	}
	if review["verdict"] == reviewVerdictFail {
		out["status"] = "needs_changes"
		out["next_step"] = "The automatic fix round did not resolve the review findings. " +
			"Fix the listed findings yourself before finishing — do not re-delegate the same task."
	}
	return out
}

// reviewBatch launches one reviewer child over the whole batch and parses its
// verdict. Only cancellation is returned as an error; a reviewer that cannot
// start or fails mid-run is reported as verdict "error", never fatal to the
// hand-off.
func (r *Runner) reviewBatch(ctx context.Context, baseID string, round int, contract string, outcomes []batchOutcome, files []string, emit func(ui.StreamEvent)) (map[string]any, error) {
	return r.reviewBatchWithDelta(ctx, baseID, round, contract, outcomes, files, "", nil, emit)
}

func (r *Runner) reviewBatchWithDelta(ctx context.Context, baseID string, round int, contract string, outcomes []batchOutcome, files []string, priorFindings string, fixFiles []string, emit func(ui.StreamEvent)) (map[string]any, error) {
	cardID := fmt.Sprintf("%s#review-%d", baseID, round)
	reviewFileCount := len(files)
	if round > 1 && len(fixFiles) > 0 {
		reviewFileCount = len(fixFiles)
	}
	emit(ui.StreamEvent{
		Type: ui.StreamToolStart, ToolName: "batch_review", ToolCallID: cardID,
		Text:  fmt.Sprintf("Batch review, round %d (%d files)", round, reviewFileCount),
		Badge: subagentBadge(r, config.SubagentReviewer),
	})
	finish := func(text string, isErr bool) {
		emit(ui.StreamEvent{Type: ui.StreamToolResult, ToolName: "batch_review", ToolCallID: cardID, Text: text, IsError: isErr})
	}

	// The reviewer runs under its own cancel scope, registered under the
	// card's derived ID, so the user can stop a stalled review without
	// canceling the turn (AD-154).
	reviewCtx, cancel := context.WithCancelCause(ctx)
	unregister := r.registerSubagentCancel(cardID, cancel)
	defer cancel(nil)
	defer unregister()

	var reviewPrompt string
	if round > 1 && len(fixFiles) > 0 && strings.TrimSpace(priorFindings) != "" {
		reviewPrompt = r.batchReReviewPrompt(round, contract, priorFindings, fixFiles, files)
	} else {
		reviewPrompt = r.batchReviewPrompt(contract, outcomes, files)
	}
	// A reviewer that returns no verdict gives the batch nothing: an empty
	// deliverable (a reasoning-only reply ends a child turn cleanly) or a
	// missing verdict line both land here. Retry once with an explicit nudge
	// before accepting "unknown" — the retry is cheap next to the batch it
	// guards, and a silent no-op review is the worst outcome.
	var text string
	for attempt := 1; attempt <= 2; attempt++ {
		reviewer, err := r.newSubagent(reviewCtx, subagentSpec{
			description: fmt.Sprintf("Batch review (round %d)", round),
			mode:        modes.ModeAsk,
			class:       config.SubagentReviewer,
			charter:     prompt.ReviewSubagentCharter(),
			approval:    r.ApprovalMode(),
			callID:      cardID,
		})
		if err != nil {
			if ctx.Err() != nil {
				finish("canceled", true)
				return nil, ctx.Err()
			}
			finish("reviewer could not start: "+err.Error(), true)
			return map[string]any{"verdict": reviewVerdictError, "findings": "reviewer could not start: " + err.Error()}, nil
		}

		var runErr error
		text, runErr = reviewer.run(reviewCtx, reviewPrompt, cardSink(emit, cardID))
		if runErr != nil {
			if errors.Is(context.Cause(reviewCtx), tools.ErrSubagentCanceledByUser) {
				finish("canceled by user", true)
				return map[string]any{"verdict": reviewVerdictError, "findings": "review canceled by user"}, nil
			}
			if ctx.Err() != nil {
				finish("canceled", true)
				return nil, runErr
			}
			if !reviewer.roundCapped {
				finish(runErr.Error(), true)
				return map[string]any{"verdict": reviewVerdictError, "findings": runErr.Error()}, nil
			}
			raw := strings.TrimSpace(reviewer.runner.LastAssistantText())
			if raw == "" {
				finish(runErr.Error(), true)
				return map[string]any{"verdict": reviewVerdictError, "findings": runErr.Error()}, nil
			}
			text = raw
			break
		}
		if parseReviewVerdict(text) != reviewVerdictUnknown {
			break
		}
		if err := reviewCtx.Err(); err != nil {
			finish("canceled", true)
			return nil, err
		}
		if attempt == 1 {
			reviewPrompt += "\n\nYour previous reply had no usable verdict. Report your findings and end with exactly one line: VERDICT: PASS or VERDICT: FAIL."
		}
	}
	verdict := parseReviewVerdict(text)
	finish(capRunes(text, 400), verdict == reviewVerdictFail)
	return map[string]any{"verdict": verdict, "findings": capReviewFindings(text)}, nil
}

// runBatchFix launches one coding child to resolve review findings across the
// whole batch's lease union. It returns the files the fix child changed.
func (r *Runner) runBatchFix(ctx context.Context, baseID string, round int, contract string, leasePatterns []string, findings string, files []string, emit func(ui.StreamEvent)) ([]string, error) {
	lease, err := tools.ParseWriteLease(leasePatterns)
	if err != nil {
		return nil, fmt.Errorf("batch fix lease: %w", err)
	}

	cardID := fmt.Sprintf("%s#fix-%d", baseID, round)
	emit(ui.StreamEvent{
		Type: ui.StreamToolStart, ToolName: "batch_fix", ToolCallID: cardID,
		Text:  fmt.Sprintf("Fix review findings, round %d", round),
		Badge: subagentBadge(r, config.SubagentCoding),
	})
	finish := func(text string, isErr bool) {
		emit(ui.StreamEvent{Type: ui.StreamToolResult, ToolName: "batch_fix", ToolCallID: cardID, Text: text, IsError: isErr})
	}

	// The fix child gets the same per-card cancel scope as the reviewer
	// (AD-154); a cancel ends the loop and leaves the batch needs_changes.
	fixCtx, cancel := context.WithCancelCause(ctx)
	unregister := r.registerSubagentCancel(cardID, cancel)
	defer cancel(nil)
	defer unregister()

	child, err := r.newSubagent(fixCtx, subagentSpec{
		description: fmt.Sprintf("Fix review findings (round %d)", round),
		mode:        modes.ModeAgent,
		class:       config.SubagentCoding,
		lease:       &lease,
		charter:     prompt.FixSubagentCharter(lease.Patterns, contract),
		snapshotter: r.snap,
		approval:    ApprovalYolo,
		callID:      cardID,
	})
	if err != nil {
		if ctx.Err() != nil {
			finish("canceled", true)
			return nil, ctx.Err()
		}
		finish("fix subagent could not start: "+err.Error(), true)
		return nil, fmt.Errorf("fix subagent could not start: %w", err)
	}

	_, runErr := child.run(fixCtx, batchFixPrompt(contract, findings, files, r.turnRequest), cardSink(emit, cardID))
	if runErr != nil {
		if errors.Is(context.Cause(fixCtx), tools.ErrSubagentCanceledByUser) {
			finish("canceled by user", true)
			return nil, fmt.Errorf("fix subagent canceled by user")
		}
		if ctx.Err() != nil {
			finish("canceled", true)
			return nil, runErr
		}
		if child.roundCapped {
			if changed := child.runner.writtenPaths(); len(changed) > 0 {
				finish(fmt.Sprintf("round-capped after changing %d file(s)", len(changed)), false)
				return changed, nil
			}
		}
		finish(runErr.Error(), true)
		return nil, runErr
	}
	changed := child.runner.writtenPaths()
	finish(fmt.Sprintf("changed %d file(s)", len(changed)), false)
	return changed, nil
}

// batchReviewPrompt assembles what the reviewer sees: the user's request, the
// binding contract, each sibling's own summary, the files the batch touched,
// and per-file diffs when snapshots are available. When snapshotting is off
// the reviewer still has the file list and reads current contents itself.
func (r *Runner) batchReviewPrompt(contract string, outcomes []batchOutcome, files []string) string {
	var b strings.Builder
	b.WriteString("Review this finished batch of changes. Sibling coding subagents made them in parallel, each seeing only its own files.\n\n")
	if req := strings.TrimSpace(r.turnRequest); req != "" {
		fmt.Fprintf(&b, "The user asked for:\n%s\n\n", capRunes(req, batchReviewRequestRunes))
	}
	if strings.TrimSpace(contract) != "" {
		fmt.Fprintf(&b, "Shared design contract (binding on every sibling):\n%s\n\n", contract)
	}
	for _, o := range outcomes {
		if o.desc == "" && strings.TrimSpace(o.summary) == "" {
			continue
		}
		fmt.Fprintf(&b, "Subagent %q reports:\n%s\n\n", o.desc, o.summary)
	}
	b.WriteString("Files changed:\n")
	for _, f := range files {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	if diffs := r.batchReviewDiffs(files); diffs != "" {
		fmt.Fprintf(&b, "\nDiffs:\n%s\n", diffs)
	} else {
		b.WriteString("\nNo diffs are attached (snapshotting is off). Read the listed files yourself.\n")
	}
	return b.String()
}

// batchReReviewPrompt scopes round 2+ re-reviews strictly to the prior
// findings and the files modified by batch_fix so verification finishes in
// 1–2 turns instead of re-auditing the entire unchanged batch.
func (r *Runner) batchReReviewPrompt(round int, contract, priorFindings string, fixFiles, allFiles []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review this finished batch (verification round %d after automatic fix). Verify ONLY whether the prior findings below were resolved in the fixed files without introducing regressions — do not re-audit untouched files.\n\n", round)
	if req := strings.TrimSpace(r.turnRequest); req != "" {
		fmt.Fprintf(&b, "The user asked for:\n%s\n\n", capRunes(req, batchReviewRequestRunes))
	}
	if strings.TrimSpace(contract) != "" {
		fmt.Fprintf(&b, "Shared design contract (binding on every sibling):\n%s\n\n", contract)
	}
	fmt.Fprintf(&b, "Prior findings to verify:\n%s\n\n", priorFindings)
	b.WriteString("Files modified by the fix:\n")
	for _, f := range fixFiles {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	if len(allFiles) > len(fixFiles) {
		fixedSet := make(map[string]bool, len(fixFiles))
		for _, f := range fixFiles {
			fixedSet[f] = true
		}
		var untouched []string
		for _, f := range allFiles {
			if !fixedSet[f] {
				untouched = append(untouched, f)
			}
		}
		if len(untouched) > 0 {
			fmt.Fprintf(&b, "\nOther files in batch (untouched by fix; inspect only if needed to check a seam): %s\n", strings.Join(untouched, ", "))
		}
	}
	if diffs := r.batchReviewDiffs(fixFiles); diffs != "" {
		fmt.Fprintf(&b, "\nDiffs for fixed files:\n%s\n", diffs)
	} else {
		b.WriteString("\nNo diffs are attached (snapshotting is off). Read the modified files yourself.\n")
	}
	return b.String()
}

// batchFixPrompt tells the fix child exactly what to repair and nothing more.
func batchFixPrompt(contract, findings string, files []string, request string) string {
	var b strings.Builder
	b.WriteString("A review of the batch found defects. Fix exactly these findings and nothing else.\n\n")
	if req := strings.TrimSpace(request); req != "" {
		fmt.Fprintf(&b, "The user asked for:\n%s\n\n", capRunes(req, batchReviewRequestRunes))
	}
	fmt.Fprintf(&b, "Review findings:\n%s\n\n", findings)
	b.WriteString("Files in scope:\n")
	for _, f := range files {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	if strings.TrimSpace(contract) != "" {
		fmt.Fprintf(&b, "\nThe batch's shared design contract still applies:\n%s\n", contract)
	}
	return b.String()
}

// batchReviewDiffs renders per-file unified diffs from the session snapshot
// index, capped per file and in total. Code files are prioritized ahead of
// static assets/stylesheets/docs so cross-file logic seams fit inline first.
// Past the total cap the reviewer gets the remaining file names to read itself.
func (r *Runner) batchReviewDiffs(files []string) string {
	if r.snap == nil {
		return ""
	}
	ordered := prioritizeReviewFiles(files)
	var b strings.Builder
	total := 0
	for i, f := range ordered {
		d, err := r.snap.Diff(f)
		if err != nil || strings.TrimSpace(d) == "" {
			continue
		}
		d = capRunes(d, reviewDiffRunes)
		n := utf8.RuneCountInString(d)
		if total+n > batchReviewTotalDiffRunes {
			fmt.Fprintf(&b, "(diffs omitted for size; read these files yourself: %s)\n",
				strings.Join(ordered[i:], ", "))
			break
		}
		b.WriteString(d + "\n")
		total += n
	}
	return strings.TrimRight(b.String(), "\n")
}

// prioritizeReviewFiles returns a copy of files with logic/source files ahead
// of bulky stylesheets, markup, data fixtures, and documentation while
// preserving relative order within each group.
func prioritizeReviewFiles(files []string) []string {
	if len(files) <= 1 {
		return files
	}
	primary := make([]string, 0, len(files))
	secondary := make([]string, 0, len(files))
	for _, f := range files {
		if isLowPriorityReviewAsset(f) {
			secondary = append(secondary, f)
		} else {
			primary = append(primary, f)
		}
	}
	return append(primary, secondary...)
}

func isLowPriorityReviewAsset(p string) bool {
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(p, "\\", "/")))
	switch ext {
	case ".css", ".scss", ".sass", ".less", ".html", ".htm", ".svg",
		".md", ".markdown", ".txt", ".json", ".lock", ".yaml", ".yml", ".toml", ".xml":
		return true
	default:
		return false
	}
}

// cardSink adapts a UI emit function to the ToolOutputSink a child reports
// progress through, so the synthetic card shows live activity while running.
func cardSink(emit func(ui.StreamEvent), cardID string) tools.ToolOutputSink {
	return func(text string) {
		emit(ui.StreamEvent{Type: ui.StreamToolOutput, ToolCallID: cardID, Text: text})
	}
}

// stringList reads a []string out of a hand-off map value.
func stringList(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// unionStrings appends the items of b that a lacks, preserving order.
func unionStrings(a, b []string) []string {
	seen := make(map[string]bool, len(a))
	for _, s := range a {
		seen[s] = true
	}
	out := a
	for _, s := range b {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// parseReviewVerdict reads the reviewer's closing verdict line. Matching is
// case-insensitive and accepts PASS/FAIL with common synonyms; anything else
// (including a missing line) is "unknown" rather than an error.
func parseReviewVerdict(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		upper := strings.ToUpper(line)
		if !strings.HasPrefix(upper, "VERDICT:") {
			// Only the trailing verdict line counts; findings above it may
			// quote the word verdict without meaning it.
			return reviewVerdictUnknown
		}
		rest := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(upper, "VERDICT:")))
		switch {
		case strings.HasPrefix(rest, "PASS") || strings.HasPrefix(rest, "APPROVE") || strings.HasPrefix(rest, "LGTM"):
			return reviewVerdictPass
		case strings.HasPrefix(rest, "FAIL") || strings.HasPrefix(rest, "REJECT") || strings.HasPrefix(rest, "REQUEST CHANGES"):
			return reviewVerdictFail
		default:
			return reviewVerdictUnknown
		}
	}
	return reviewVerdictUnknown
}

// capReviewFindings bounds the reviewer text with the shared rune cutter.
func capReviewFindings(text string) string {
	return capRunes(text, reviewFindingsRunes)
}
