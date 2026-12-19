package trajectory

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Analysis holds the comprehensive diagnostics and ranked findings for an ATIF trajectory.
type Analysis struct {
	SessionID   string          `json:"session_id"`
	AgentName   string          `json:"agent_name"`
	ModelName   string          `json:"model_name"`
	TotalSteps  int             `json:"total_steps"`
	TotalTokens int             `json:"total_tokens"`
	TotalCost   float64         `json:"total_cost"`
	Efficiency  EfficiencyStats `json:"efficiency"`
	ToolHealth  ToolHealthStats `json:"tool_health"`
	Subagents   *SubagentStats  `json:"subagents,omitempty"`
	Findings    []Finding       `json:"findings"`
}

// SubagentClassStats summarizes execution and spend for one subagent class
// (research, coding, reviewer, evaluator, etc.).
type SubagentClassStats struct {
	Runs            int     `json:"runs"`
	Steps           int     `json:"steps"`
	LLMCalls        int     `json:"llm_calls"`
	TotalTokens     int     `json:"total_tokens"`
	PromptTokens    int     `json:"prompt_tokens"`
	CompTokens      int     `json:"completion_tokens"`
	CachedTokens    int     `json:"cached_tokens"`
	ReasoningTokens int     `json:"reasoning_tokens"`
	CostUSD         float64 `json:"cost_usd"`
	LeaseDenials    int     `json:"lease_denials,omitempty"`
}

// SubagentStats breaks down parent vs. subagent token/cost spend, delegation
// adoption counts, batch review / fix activity, and pre-launch or lease denials.
type SubagentStats struct {
	ChildTrajectories   int                           `json:"child_trajectories"`
	ParentTokens        int                           `json:"parent_tokens"`
	ParentCostUSD       float64                       `json:"parent_cost_usd"`
	ParentLLMCalls      int                           `json:"parent_llm_calls"`
	SubagentTokens      int                           `json:"subagent_tokens"`
	SubagentCostUSD     float64                       `json:"subagent_cost_usd"`
	SubagentLLMCalls    int                           `json:"subagent_llm_calls"`
	TaskCalls           int                           `json:"task_calls"`
	CodeTaskCalls       int                           `json:"code_task_calls"`
	ParallelCodeBatches int                           `json:"parallel_code_batches"`
	BatchReviews        int                           `json:"batch_reviews"`
	FixRuns             int                           `json:"fix_runs"`
	Denials             map[string]int                `json:"denials,omitempty"`
	ByClass             map[string]SubagentClassStats `json:"by_class,omitempty"`
}

type EfficiencyStats struct {
	UserTurns       int            `json:"user_turns"`
	AgentSteps      int            `json:"agent_steps"`
	LLMCalls        int            `json:"llm_calls"`
	StepsPerTurn    float64        `json:"steps_per_turn"`
	TotalTokens     int            `json:"total_tokens"`
	PromptTokens    int            `json:"prompt_tokens"`
	CompTokens      int            `json:"completion_tokens"`
	CachedTokens    int            `json:"cached_tokens"`
	CacheHitRatio   float64        `json:"cache_hit_ratio"`
	ReasoningTokens int            `json:"reasoning_tokens"`
	TotalCostUSD    float64        `json:"total_cost_usd"`
	PrefixBreaks    map[string]int `json:"prefix_breaks,omitempty"`
}

type ToolHealthStats struct {
	TotalCalls   int            `json:"total_calls"`
	SuccessCalls int            `json:"success_calls"`
	FailedCalls  int            `json:"failed_calls"`
	FailureRate  float64        `json:"failure_rate"`
	ToolCounts   map[string]int `json:"tool_counts"`
	CodeCounts   map[string]int `json:"code_counts"`
}

type FindingSeverity string

const (
	SeverityInfo     FindingSeverity = "info"
	SeverityWarning  FindingSeverity = "warning"
	SeverityCritical FindingSeverity = "critical"
)

type Finding struct {
	Category string          `json:"category"`
	Severity FindingSeverity `json:"severity"`
	Title    string          `json:"title"`
	Detail   string          `json:"detail"`
	Remedy   string          `json:"remedy"`
}

func observationFor(step Step, callID string) (ObservationResult, bool) {
	if step.Observation == nil || callID == "" {
		return ObservationResult{}, false
	}
	for _, res := range step.Observation.Results {
		if res.SourceCallID == callID {
			return res, true
		}
	}
	return ObservationResult{}, false
}

func extraInt(extra map[string]any, key string) int {
	if extra == nil {
		return 0
	}
	switch v := extra[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

// Analyze evaluates any ATIF trajectory against efficiency, tool health, loop, coding hygiene,
// terminal, context, and subagent heuristics.
func Analyze(traj *Trajectory) *Analysis {
	if traj == nil {
		return &Analysis{}
	}

	an := &Analysis{
		SessionID:  traj.SessionID,
		AgentName:  traj.Agent.Name,
		ModelName:  traj.Agent.ModelName,
		TotalSteps: len(traj.Steps),
		ToolHealth: ToolHealthStats{
			ToolCounts: make(map[string]int),
			CodeCounts: make(map[string]int),
		},
	}

	userTurns := 0
	agentSteps := 0
	llmCalls := 0
	promptTokens := 0
	compTokens := 0
	cachedTokens := 0
	reasoningTokens := 0
	totalCost := 0.0

	// Loop detection trackers
	type toolSig struct {
		name     string
		argsHash string
	}
	var lastReads = make(map[string]int)  // path -> last step read
	var lastWrites = make(map[string]int) // path -> last step written
	var consecutiveShellFails = make([]string, 0)
	var editFailuresPerPath = make(map[string]int)

	// Coding hygiene trackers
	var totalEdits int
	var totalWrites int
	var postWriteChecksCount int
	var lastWriteStep int

	// Terminal trackers
	var nonZeroExits int
	var totalShellCommands int

	// Context trackers
	var compEvents int
	var truncEvents int
	var prefixBreaks map[string]int

	// Subagent adoption & denial trackers
	var taskCalls int
	var codeTaskCalls int
	var parallelCodeBatches int
	denials := make(map[string]int)

	for _, step := range traj.Steps {
		switch step.Source {
		case StepSourceUser:
			userTurns++
		case StepSourceSystem:
			if strings.Contains(step.Message, "truncation") {
				truncEvents++
			}
			if strings.Contains(step.Message, "compaction") || strings.Contains(step.Message, "compression") {
				compEvents++
			}
			if step.Extra != nil {
				if evType, _ := step.Extra["event_type"].(string); evType == "subagent_denial" {
					code := "unknown"
					if evData, ok := step.Extra["event_data"].(map[string]any); ok {
						if rc, _ := evData["reason_code"].(string); rc != "" {
							code = rc
						}
					}
					denials[code]++
				}
			}
		case StepSourceAgent:
			agentSteps++
			calls := 1
			if step.LLMCallCount != nil && *step.LLMCallCount > 0 {
				calls = *step.LLMCallCount
			}
			llmCalls += calls

			if step.Extra != nil {
				if reason, ok := step.Extra["prefix_break_reason"].(string); ok && reason != "" {
					if prefixBreaks == nil {
						prefixBreaks = make(map[string]int)
					}
					prefixBreaks[reason]++
				}
			}

			if step.Metrics != nil {
				if step.Metrics.PromptTokens != nil {
					promptTokens += *step.Metrics.PromptTokens
				}
				if step.Metrics.CompletionTokens != nil {
					compTokens += *step.Metrics.CompletionTokens
				}
				if step.Metrics.CachedTokens != nil {
					cachedTokens += *step.Metrics.CachedTokens
				}
				reasoningTokens += extraInt(step.Metrics.Extra, "reasoning_tokens")
				if step.Metrics.CostUSD != nil {
					totalCost += *step.Metrics.CostUSD
				}
			}

			// Tool loop detector within single step
			seenInStep := make(map[toolSig]int)
			codeTasksInStep := 0

			for _, tc := range step.ToolCalls {
				an.ToolHealth.TotalCalls++
				an.ToolHealth.ToolCounts[tc.FunctionName]++

				switch tc.FunctionName {
				case "task":
					taskCalls++
				case "code_task":
					codeTaskCalls++
					codeTasksInStep++
				}

				argsJSON, err := json.Marshal(tc.Arguments)
				if err != nil {
					argsJSON = []byte("{}")
				}
				sig := toolSig{name: tc.FunctionName, argsHash: string(argsJSON)}
				seenInStep[sig]++

				switch tc.FunctionName {
				case "read_file":
					p, _ := tc.Arguments["file_path"].(string)
					if p == "" {
						p, _ = tc.Arguments["path"].(string)
					}
					if p != "" {
						if lastR, ok := lastReads[p]; ok {
							lastW := lastWrites[p]
							if lastW < lastR {
								an.Findings = append(an.Findings, Finding{
									Category: "loop",
									Severity: SeverityWarning,
									Title:    "Redundant file read without intervening modification",
									Detail:   fmt.Sprintf("File %q read in step %d and re-read in step %d with no writes in between.", p, lastR, step.StepID),
									Remedy:   "Rely on earlier read results or use working memory scratchpad rather than re-reading files.",
								})
							}
						}
						lastReads[p] = step.StepID
					}

				case "write_file":
					totalWrites++
					lastWriteStep = step.StepID
					p, _ := tc.Arguments["file_path"].(string)
					if p != "" {
						lastWrites[p] = step.StepID
					}

				case "edit":
					totalEdits++
					lastWriteStep = step.StepID
					p, _ := tc.Arguments["file_path"].(string)
					if p != "" {
						lastWrites[p] = step.StepID
					}

				case "run_project_checks":
					if lastWriteStep > 0 {
						postWriteChecksCount++
					}

				case "run_shell_command":
					totalShellCommands++
				}

				// Check observation results for this call
				if res, ok := observationFor(step, tc.ToolCallID); ok {
					status, _ := res.Extra["status"].(string)
					code, _ := res.Extra["code"].(string)
					if code != "" {
						an.ToolHealth.CodeCounts[code]++
					}

					if status == "error" || status == "denied" {
						an.ToolHealth.FailedCalls++
						if tc.FunctionName == "edit" {
							p, _ := tc.Arguments["file_path"].(string)
							editFailuresPerPath[p]++
						}
						if tc.FunctionName == "run_shell_command" {
							cmd, _ := tc.Arguments["command"].(string)
							if len(consecutiveShellFails) > 0 && consecutiveShellFails[len(consecutiveShellFails)-1] == cmd {
								an.Findings = append(an.Findings, Finding{
									Category: "loop",
									Severity: SeverityCritical,
									Title:    "Failed shell command retried unchanged",
									Detail:   fmt.Sprintf("Command %q failed repeatedly without modification.", cmd),
									Remedy:   "Fix command syntax, environment, or parameters before retrying.",
								})
							}
							consecutiveShellFails = append(consecutiveShellFails, cmd)
						}
					} else {
						an.ToolHealth.SuccessCalls++
					}

					if exitCode := extraInt(res.Extra, "exit_code"); exitCode != 0 {
						nonZeroExits++
					}
				}
			}

			if codeTasksInStep >= 2 {
				parallelCodeBatches++
			}

			for sig, count := range seenInStep {
				if count > 1 {
					an.Findings = append(an.Findings, Finding{
						Category: "loop",
						Severity: SeverityCritical,
						Title:    "Identical tool call repeated in same step",
						Detail:   fmt.Sprintf("Tool %q called %d times in step %d with identical arguments.", sig.name, count, step.StepID),
						Remedy:   "Deduplicate tool calls or check tool parameter generation in prompt.",
					})
				}
			}
		}
	}

	// Repeated edit failure analysis
	for p, count := range editFailuresPerPath {
		if count >= 2 {
			an.Findings = append(an.Findings, Finding{
				Category: "loop",
				Severity: SeverityCritical,
				Title:    "Repeated edit failures on single file",
				Detail:   fmt.Sprintf("Tool 'edit' failed %d times on %q.", count, p),
				Remedy:   "Ensure model re-reads fresh file content before edit or falls back to targeted write.",
			})
		}
	}

	// Coding hygiene check
	if (totalWrites > 0 || totalEdits > 0) && postWriteChecksCount == 0 {
		an.Findings = append(an.Findings, Finding{
			Category: "hygiene",
			Severity: SeverityWarning,
			Title:    "File modifications concluded without project checks",
			Detail:   fmt.Sprintf("%d file mutation(s) occurred, but run_project_checks was never executed.", totalWrites+totalEdits),
			Remedy:   "Verify changes after edits by running run_project_checks or unit tests.",
		})
	}

	// Ratio of edit vs write_file
	if totalWrites > 0 && totalEdits == 0 && (totalWrites > 3) {
		an.Findings = append(an.Findings, Finding{
			Category: "hygiene",
			Severity: SeverityInfo,
			Title:    "Heavy use of full file rewrites instead of edits",
			Detail:   fmt.Sprintf("%d write_file calls and 0 edit calls observed.", totalWrites),
			Remedy:   "Prefer 'edit' for targeted changes to preserve file context and conserve tokens.",
		})
	}

	// Terminal exit codes
	if totalShellCommands > 0 {
		exitFailureRate := float64(nonZeroExits) / float64(totalShellCommands)
		if exitFailureRate > 0.3 {
			an.Findings = append(an.Findings, Finding{
				Category: "terminal",
				Severity: SeverityWarning,
				Title:    "High rate of non-zero shell command exits",
				Detail:   fmt.Sprintf("%d of %d shell commands (%.1f%%) exited with non-zero status.", nonZeroExits, totalShellCommands, exitFailureRate*100),
				Remedy:   "Inspect command arguments, environment prerequisites, and flags.",
			})
		}
	}

	// Context and Compaction
	if truncEvents > 0 || compEvents > 0 {
		an.Findings = append(an.Findings, Finding{
			Category: "context",
			Severity: SeverityInfo,
			Title:    "Context compaction or truncation triggered",
			Detail:   fmt.Sprintf("%d compaction(s) and %d truncation(s) recorded during session.", compEvents, truncEvents),
			Remedy:   "Use subagent delegations to isolate research or optimize token overhead.",
		})
	}

	// Roll up subagent trajectories (including batch_review and batch_fix) so
	// total tokens, cost, and LLM calls never make delegated runs look
	// artificially cheap, while preserving parent vs. subagent breakdown.
	parentTokens := promptTokens + compTokens
	parentCost := totalCost
	parentLLMCalls := llmCalls

	var subPrompt, subComp, subCached, subReasoning, subLLMCalls int
	var subCost float64
	var childCount, batchReviews, fixRuns int
	byClass := make(map[string]SubagentClassStats)

	var walkSubagents func(children []Trajectory)
	walkSubagents = func(children []Trajectory) {
		for i := range children {
			child := &children[i]
			childCount++

			class := subagentClassLabel(child)
			parentCallID, _ := child.Agent.Extra["parent_call_id"].(string)
			if strings.Contains(parentCallID, "#review-") {
				batchReviews++
			} else if strings.Contains(parentCallID, "#fix-") {
				fixRuns++
			}

			cs := byClass[class]
			cs.Runs++
			cs.Steps += len(child.Steps)

			for _, step := range child.Steps {
				if step.Source != StepSourceAgent {
					continue
				}
				calls := 1
				if step.LLMCallCount != nil && *step.LLMCallCount > 0 {
					calls = *step.LLMCallCount
				}
				cs.LLMCalls += calls
				subLLMCalls += calls

				if step.Metrics != nil {
					if step.Metrics.PromptTokens != nil {
						cs.PromptTokens += *step.Metrics.PromptTokens
						subPrompt += *step.Metrics.PromptTokens
					}
					if step.Metrics.CompletionTokens != nil {
						cs.CompTokens += *step.Metrics.CompletionTokens
						subComp += *step.Metrics.CompletionTokens
					}
					if step.Metrics.CachedTokens != nil {
						cs.CachedTokens += *step.Metrics.CachedTokens
						subCached += *step.Metrics.CachedTokens
					}
					rt := extraInt(step.Metrics.Extra, "reasoning_tokens")
					cs.ReasoningTokens += rt
					subReasoning += rt
					if step.Metrics.CostUSD != nil {
						cs.CostUSD += *step.Metrics.CostUSD
						subCost += *step.Metrics.CostUSD
					}
				}
				if step.Observation != nil {
					for _, res := range step.Observation.Results {
						if code, _ := res.Extra["code"].(string); code == "LEASE_DENIED" {
							cs.LeaseDenials++
							denials["lease_denied"]++
						}
					}
				}
			}
			cs.TotalTokens = cs.PromptTokens + cs.CompTokens
			byClass[class] = cs

			if len(child.SubagentTrajectories) > 0 {
				walkSubagents(child.SubagentTrajectories)
			}
		}
	}
	walkSubagents(traj.SubagentTrajectories)

	allPrompt := promptTokens + subPrompt
	allComp := compTokens + subComp
	allCached := cachedTokens + subCached
	allReasoning := reasoningTokens + subReasoning
	allCost := totalCost + subCost
	allLLMCalls := parentLLMCalls + subLLMCalls
	allTokens := allPrompt + allComp
	subTokens := subPrompt + subComp

	if childCount > 0 || taskCalls > 0 || codeTaskCalls > 0 || len(denials) > 0 {
		stats := &SubagentStats{
			ChildTrajectories:   childCount,
			ParentTokens:        parentTokens,
			ParentCostUSD:       parentCost,
			ParentLLMCalls:      parentLLMCalls,
			SubagentTokens:      subTokens,
			SubagentCostUSD:     subCost,
			SubagentLLMCalls:    subLLMCalls,
			TaskCalls:           taskCalls,
			CodeTaskCalls:       codeTaskCalls,
			ParallelCodeBatches: parallelCodeBatches,
			BatchReviews:        batchReviews,
			FixRuns:             fixRuns,
		}
		if len(denials) > 0 {
			stats.Denials = denials
		}
		if len(byClass) > 0 {
			stats.ByClass = byClass
		}
		an.Subagents = stats
	}

	if childCount > 0 {
		sharePct := 0.0
		if allTokens > 0 {
			sharePct = float64(subTokens) * 100 / float64(allTokens)
		}
		an.Findings = append(an.Findings, Finding{
			Category: "subagents",
			Severity: SeverityInfo,
			Title:    "Subagent delegations utilized",
			Detail: fmt.Sprintf("%d child subagent trajectories recorded (%d subagent tokens, %.1f%% of %d total tokens; $%.4f subagent cost).",
				childCount, subTokens, sharePct, allTokens, subCost),
			Remedy: "Compare parent vs. subagent token share, batch reviews, and gate denials across benchmark arms.",
		})
	}
	if len(denials) > 0 {
		an.Findings = append(an.Findings, Finding{
			Category: "subagents",
			Severity: SeverityWarning,
			Title:    "Subagent delegation or lease denials observed",
			Detail:   fmt.Sprintf("Subagent gate denials recorded: %s.", formatCountMap(denials)),
			Remedy:   "Inspect lease boundaries, shared contracts on parallel code_task batches, and delegation prompts.",
		})
	}

	// Calculate final efficiency stats (parent + subagents combined).
	an.Efficiency = EfficiencyStats{
		UserTurns:       userTurns,
		AgentSteps:      agentSteps,
		LLMCalls:        allLLMCalls,
		TotalTokens:     allTokens,
		PromptTokens:    allPrompt,
		CompTokens:      allComp,
		CachedTokens:    allCached,
		ReasoningTokens: allReasoning,
		TotalCostUSD:    allCost,
		PrefixBreaks:    prefixBreaks,
	}
	if userTurns > 0 {
		an.Efficiency.StepsPerTurn = float64(agentSteps) / float64(userTurns)
	}
	if (allPrompt + allCached) > 0 {
		an.Efficiency.CacheHitRatio = float64(allCached) / float64(allPrompt+allCached)
	}
	if an.ToolHealth.TotalCalls > 0 {
		an.ToolHealth.FailureRate = float64(an.ToolHealth.FailedCalls) / float64(an.ToolHealth.TotalCalls)
	}

	an.TotalTokens = an.Efficiency.TotalTokens
	an.TotalCost = allCost

	// Sort findings by severity
	sort.SliceStable(an.Findings, func(i, j int) bool {
		order := map[FindingSeverity]int{
			SeverityCritical: 0,
			SeverityWarning:  1,
			SeverityInfo:     2,
		}
		return order[an.Findings[i].Severity] < order[an.Findings[j].Severity]
	})

	return an
}

// Compare produces a structured comparison delta between two analyses.
func Compare(a, b *Analysis) string {
	if a == nil || b == nil {
		return "Cannot compare: one or both analyses are nil."
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "=== Trajectory Comparison: %s vs %s ===\n\n", a.SessionID, b.SessionID)
	fmt.Fprintf(&sb, "%-25s | %-15s | %-15s | %-15s\n", "Metric", a.SessionID, b.SessionID, "Delta")
	fmt.Fprintf(&sb, "%s\n", strings.Repeat("-", 75))

	printRow := func(label string, valA, valB float64, format string, higherIsBetter bool) {
		delta := valB - valA
		deltaStr := fmt.Sprintf(format, delta)
		if delta > 0 {
			deltaStr = "+" + deltaStr
		}
		fmt.Fprintf(&sb, "%-25s | %-15s | %-15s | %-15s\n",
			label,
			fmt.Sprintf(format, valA),
			fmt.Sprintf(format, valB),
			deltaStr,
		)
	}

	printRow("Total Steps", float64(a.TotalSteps), float64(b.TotalSteps), "%.0f", false)
	printRow("LLM Calls", float64(a.Efficiency.LLMCalls), float64(b.Efficiency.LLMCalls), "%.0f", false)
	printRow("Total Tokens", float64(a.TotalTokens), float64(b.TotalTokens), "%.0f", false)
	printRow("Prompt Tokens", float64(a.Efficiency.PromptTokens), float64(b.Efficiency.PromptTokens), "%.0f", false)
	printRow("Completion Tokens", float64(a.Efficiency.CompTokens), float64(b.Efficiency.CompTokens), "%.0f", false)
	printRow("Cached Tokens", float64(a.Efficiency.CachedTokens), float64(b.Efficiency.CachedTokens), "%.0f", true)
	printRow("Cache Hit Ratio", a.Efficiency.CacheHitRatio*100, b.Efficiency.CacheHitRatio*100, "%.1f%%", true)
	printRow("Total Cost ($)", a.TotalCost, b.TotalCost, "$%.4f", false)
	printRow("Tool Calls", float64(a.ToolHealth.TotalCalls), float64(b.ToolHealth.TotalCalls), "%.0f", false)
	printRow("Tool Failures", float64(a.ToolHealth.FailedCalls), float64(b.ToolHealth.FailedCalls), "%.0f", false)
	printRow("Tool Failure Rate", a.ToolHealth.FailureRate*100, b.ToolHealth.FailureRate*100, "%.1f%%", false)
	if a.Subagents != nil || b.Subagents != nil {
		subCount := func(an *Analysis) float64 {
			if an.Subagents == nil {
				return 0
			}
			return float64(an.Subagents.ChildTrajectories)
		}
		subTok := func(an *Analysis) float64 {
			if an.Subagents == nil {
				return 0
			}
			return float64(an.Subagents.SubagentTokens)
		}
		subCost := func(an *Analysis) float64 {
			if an.Subagents == nil {
				return 0
			}
			return an.Subagents.SubagentCostUSD
		}
		printRow("Subagent Runs", subCount(a), subCount(b), "%.0f", false)
		printRow("Subagent Tokens", subTok(a), subTok(b), "%.0f", false)
		printRow("Subagent Cost ($)", subCost(a), subCost(b), "$%.4f", false)
	}

	fmt.Fprintf(&sb, "\nFindings count: %s has %d findings, %s has %d findings.\n",
		a.SessionID, len(a.Findings), b.SessionID, len(b.Findings))

	return sb.String()
}

// RenderText formats an analysis as a human-readable text report.
func RenderText(an *Analysis) string {
	if an == nil {
		return "No analysis."
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "=== ATIF Trajectory Analysis: %s ===\n", an.SessionID)
	if an.AgentName != "" {
		fmt.Fprintf(&sb, "Agent: %s", an.AgentName)
		if an.ModelName != "" {
			fmt.Fprintf(&sb, " (Model: %s)", an.ModelName)
		}
		sb.WriteString("\n")
	}
	fmt.Fprintf(&sb, "Total Steps: %d | User Turns: %d | LLM Calls: %d\n", an.TotalSteps, an.Efficiency.UserTurns, an.Efficiency.LLMCalls)
	fmt.Fprintf(&sb, "Tokens: %d (Prompt: %d, Comp: %d, Cached: %d, Reasoning: %d)\n",
		an.TotalTokens, an.Efficiency.PromptTokens, an.Efficiency.CompTokens, an.Efficiency.CachedTokens, an.Efficiency.ReasoningTokens)
	if an.Efficiency.CacheHitRatio > 0 {
		fmt.Fprintf(&sb, "Cache Hit Ratio: %.1f%%\n", an.Efficiency.CacheHitRatio*100)
	}
	if an.TotalCost > 0 {
		fmt.Fprintf(&sb, "Total Cost: $%.4f\n", an.TotalCost)
	}
	fmt.Fprintf(&sb, "Tool Calls: %d (Success: %d, Failed: %d, Failure Rate: %.1f%%)\n",
		an.ToolHealth.TotalCalls, an.ToolHealth.SuccessCalls, an.ToolHealth.FailedCalls, an.ToolHealth.FailureRate*100)
	if sa := an.Subagents; sa != nil {
		fmt.Fprintf(&sb, "Subagents: %d runs (task: %d, code_task: %d, parallel batches: %d, reviews: %d, fixes: %d)\n",
			sa.ChildTrajectories, sa.TaskCalls, sa.CodeTaskCalls, sa.ParallelCodeBatches, sa.BatchReviews, sa.FixRuns)
		fmt.Fprintf(&sb, "  Spend Split: Parent %d tokens ($%.4f, %d LLM calls) | Subagents %d tokens ($%.4f, %d LLM calls)\n",
			sa.ParentTokens, sa.ParentCostUSD, sa.ParentLLMCalls, sa.SubagentTokens, sa.SubagentCostUSD, sa.SubagentLLMCalls)
		if len(sa.ByClass) > 0 {
			classes := make([]string, 0, len(sa.ByClass))
			for cls := range sa.ByClass {
				classes = append(classes, cls)
			}
			sort.Strings(classes)
			for _, cls := range classes {
				cs := sa.ByClass[cls]
				fmt.Fprintf(&sb, "  - %s: %d runs, %d LLM calls, %d tokens ($%.4f)\n",
					cls, cs.Runs, cs.LLMCalls, cs.TotalTokens, cs.CostUSD)
			}
		}
		if len(sa.Denials) > 0 {
			fmt.Fprintf(&sb, "  Denials: %s\n", formatCountMap(sa.Denials))
		}
	}

	if len(an.Findings) > 0 {
		fmt.Fprintf(&sb, "\nFindings (%d):\n", len(an.Findings))
		for i, f := range an.Findings {
			fmt.Fprintf(&sb, " %d. [%s] [%s] %s\n    Detail: %s\n    Remedy: %s\n",
				i+1, strings.ToUpper(string(f.Severity)), f.Category, f.Title, f.Detail, f.Remedy)
		}
	} else {
		sb.WriteString("\nNo problematic findings detected. Execution was clean.\n")
	}

	return sb.String()
}

func subagentClassLabel(child *Trajectory) string {
	if child == nil || child.Agent.Extra == nil {
		return "subagent"
	}
	if cls, _ := child.Agent.Extra["subagent_class"].(string); cls != "" {
		return cls
	}
	if kind, _ := child.Agent.Extra["kind"].(string); kind != "" {
		return kind
	}
	return "subagent"
}

func formatCountMap(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}
