package tools

import (
	"fmt"
	"strings"
)

const (
	teamSummaryMaxLen  = 72
	teamPreviewMaxLen  = 64
	teamAnswerMaxLen   = 56
	teamResponseCapGap = 1
)

// formatTeamToolSummary builds a concise, human-readable one-line summary for
// Team Lead orchestration tool calls so UI cards show who is being directed or
// configured instead of bare wire names.
func formatTeamToolSummary(toolName string, args map[string]any) string {
	switch canonicalToolName(toolName) {
	case TeamSendToolName:
		return formatTeamSendSummary(args)
	case TeamConfigureMemberToolName:
		return formatTeamConfigureSummary(args)
	case TeamCreateMemberToolName:
		return formatTeamCreateSummary(args)
	case TeamWaitToolName:
		return formatTeamWaitSummary(args)
	case TeamReleaseMemberToolName:
		return formatTeamReleaseSummary(args)
	case TeamStatusToolName:
		return ""
	default:
		return ""
	}
}

func formatTeamSendSummary(args map[string]any) string {
	member := optionalStringArg(args, "member_id")
	interactionID := optionalStringArg(args, "interaction_id")
	if interactionID != "" {
		answer := optionalStringArg(args, "answer")
		switch {
		case member != "" && answer != "":
			return fmt.Sprintf("answer %s — %s", member, truncateOneLine(answer, teamAnswerMaxLen))
		case member != "":
			return "answer " + member
		case answer != "":
			return "answer — " + truncateOneLine(answer, teamAnswerMaxLen)
		default:
			return "answer question"
		}
	}
	prompt := optionalStringArg(args, "prompt")
	switch {
	case member != "" && prompt != "":
		return fmt.Sprintf("%s — %s", member, truncateOneLine(prompt, teamPreviewMaxLen))
	case member != "":
		return member
	case prompt != "":
		return truncateOneLine(prompt, teamSummaryMaxLen)
	default:
		return ""
	}
}

func formatTeamConfigureSummary(args map[string]any) string {
	member := optionalStringArg(args, "member_id")
	mode := optionalStringArg(args, "mode")
	approvePath := optionalStringArg(args, "approve_plan_path")
	newTask, _ := args["new_task"].(bool)
	provider := optionalStringArg(args, "provider")
	model := optionalStringArg(args, "model")
	sysPrompt := optionalStringArg(args, "system_prompt")
	orch, hasOrch := args["orchestrator"].(bool)

	var extras []string
	if approvePath != "" {
		extras = append(extras, "plan approved")
	}
	if newTask {
		extras = append(extras, "new task")
	}
	switch {
	case provider != "" && model != "":
		extras = append(extras, provider+"/"+model)
	case model != "":
		extras = append(extras, model)
	case provider != "":
		extras = append(extras, provider)
	}
	if hasOrch {
		if orch {
			extras = append(extras, "orchestrator on")
		} else {
			extras = append(extras, "orchestrator off")
		}
	}
	if sysPrompt != "" {
		extras = append(extras, "prompt="+sysPrompt)
	}

	var b strings.Builder
	b.WriteString(member)
	if mode != "" {
		if b.Len() > 0 {
			b.WriteString(" → ")
		}
		b.WriteString(mode)
	}
	if len(extras) > 0 {
		if b.Len() > 0 {
			b.WriteString(" (")
			b.WriteString(strings.Join(extras, ", "))
			b.WriteString(")")
		} else {
			b.WriteString(strings.Join(extras, ", "))
		}
	}
	return truncateOneLine(b.String(), teamSummaryMaxLen)
}

func formatTeamCreateSummary(args map[string]any) string {
	name := optionalStringArg(args, "name")
	mode := optionalStringArg(args, "mode")
	adopt := optionalStringArg(args, "adopt_session_id")

	var b strings.Builder
	if adopt != "" {
		b.WriteString("adopt ")
	}
	b.WriteString(name)
	if mode != "" {
		if b.Len() > 0 {
			b.WriteString(" (")
			b.WriteString(mode)
			b.WriteString(")")
		} else {
			b.WriteString(mode)
		}
	}
	return truncateOneLine(b.String(), teamSummaryMaxLen)
}

func formatTeamWaitSummary(args map[string]any) string {
	ids := teamStringSlice(args["member_ids"])
	waitFor := optionalStringArg(args, "wait_for")
	if len(ids) > 0 {
		out := strings.Join(ids, ", ")
		if waitFor != "" && len(ids) > 1 {
			out = fmt.Sprintf("%s (%s)", out, waitFor)
		}
		return truncateOneLine(out, teamSummaryMaxLen)
	}
	if waitFor != "" {
		return fmt.Sprintf("all active members (%s)", waitFor)
	}
	return "all active members"
}

func formatTeamReleaseSummary(args map[string]any) string {
	member := optionalStringArg(args, "member_id")
	stopOnly, _ := args["stop_only"].(bool)
	if stopOnly {
		if member != "" {
			return "stop " + member
		}
		return "stop turn"
	}
	return member
}

// formatTeamToolResult renders human-readable tool output for Team Lead tools
// instead of falling through to the generic "ok" fallback.
func formatTeamToolResult(toolName string, result map[string]any) (text string, isErr bool, handled bool) {
	switch canonicalToolName(toolName) {
	case TeamCreateMemberToolName, TeamConfigureMemberToolName:
		return formatTeamMemberInfoResult(result), false, true
	case TeamSendToolName:
		out, errFlag := formatTeamSendResult(result)
		return out, errFlag, true
	case TeamWaitToolName:
		return formatTeamWaitResult(result), false, true
	case TeamStatusToolName:
		return formatTeamStatusResult(result), false, true
	case TeamReleaseMemberToolName:
		return formatTeamReleaseResult(result), false, true
	default:
		return "", false, false
	}
}

func formatTeamMemberInfoResult(result map[string]any) string {
	name := strings.TrimSpace(asString(result["name"]))
	if name == "" {
		name = strings.TrimSpace(asString(result["member_id"]))
	}
	var parts []string
	if name != "" {
		parts = append(parts, name)
	}
	if mode := strings.TrimSpace(asString(result["mode"])); mode != "" {
		parts = append(parts, mode)
	}
	if planApproved, _ := result["plan_approved"].(bool); planApproved {
		if planPath := strings.TrimSpace(asString(result["approved_plan_path"])); planPath != "" {
			parts = append(parts, fmt.Sprintf("plan approved (%s)", planPath))
		} else {
			parts = append(parts, "plan approved")
		}
	}
	if model := strings.TrimSpace(asString(result["model"])); model != "" {
		if prov := strings.TrimSpace(asString(result["provider"])); prov != "" {
			parts = append(parts, prov+"/"+model)
		} else {
			parts = append(parts, model)
		}
	}
	if orch, _ := result["orchestrator"].(bool); orch {
		parts = append(parts, "orchestrator")
	}
	if len(parts) == 0 {
		return "ok"
	}
	return strings.Join(parts, " · ")
}

func formatTeamSendResult(result map[string]any) (string, bool) {
	status := strings.TrimSpace(asString(result["status"]))
	dv, _ := result["daemon_verified"].(map[string]any)
	member := strings.TrimSpace(asString(dv["member_name"]))
	if member == "" {
		member = strings.TrimSpace(asString(dv["member_id"]))
	}
	changed := len(teamStringSlice(dv["changed_files"]))

	header := humanTeamStatus(status)
	if member != "" {
		header = fmt.Sprintf("%s: %s", member, header)
	}
	if changed > 0 {
		header = fmt.Sprintf("%s (%d %s changed)", header, changed, pluralize(changed, "file", "files"))
	}

	var lines []string
	if header != "" {
		lines = append(lines, header)
	}
	if status == "question" {
		if q, ok := result["question"].(map[string]any); ok {
			if qText := strings.TrimSpace(asString(q["question"])); qText != "" {
				lines = append(lines, qText)
			}
		}
	} else if turnErr := strings.TrimSpace(asString(dv["turn_error"])); turnErr != "" {
		lines = append(lines, turnErr)
	} else if resp := strings.TrimSpace(asString(result["response"])); resp != "" {
		lines = append(lines, capLines(resp, toolResultMaxLines-teamResponseCapGap))
	}

	if len(lines) == 0 {
		return "ok", status == "error"
	}
	return strings.Join(lines, "\n"), status == "error"
}

func formatTeamWaitResult(result map[string]any) string {
	timedOut, _ := result["timed_out"].(bool)
	rawItems, _ := result["items"].([]any)
	if len(rawItems) == 0 {
		if timedOut {
			return "Timed out waiting on team members"
		}
		return "No active team members"
	}
	var lines []string
	for _, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(asString(item["member_name"]))
		if name == "" {
			name = strings.TrimSpace(asString(item["member_id"]))
		}
		status := humanTeamStatus(strings.TrimSpace(asString(item["status"])))
		dv, _ := item["daemon_verified"].(map[string]any)
		changed := len(teamStringSlice(dv["changed_files"]))
		line := status
		if name != "" {
			line = fmt.Sprintf("%s: %s", name, status)
		}
		if changed > 0 {
			line = fmt.Sprintf("%s (%d %s changed)", line, changed, pluralize(changed, "file", "files"))
		}
		lines = append(lines, line)
	}
	if timedOut {
		lines = append(lines, "Timed out waiting for remaining members")
	}
	if len(lines) == 0 {
		return "ok"
	}
	return strings.Join(lines, "\n")
}

func formatTeamStatusResult(result map[string]any) string {
	used, hasUsed := intValue(result["member_turns_used"])
	maxTurns, hasMax := intValue(result["max_member_turns"])
	rawMembers, _ := result["members"].([]any)

	var headerParts []string
	headerParts = append(headerParts, fmt.Sprintf("%d %s", len(rawMembers), pluralize(len(rawMembers), "member", "members")))
	if hasUsed && hasMax && maxTurns > 0 {
		headerParts = append(headerParts, fmt.Sprintf("%d/%d turns", used, maxTurns))
	}
	lines := []string{strings.Join(headerParts, " · ")}
	for _, raw := range rawMembers {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(asString(m["name"]))
		if name == "" {
			name = strings.TrimSpace(asString(m["member_id"]))
		}
		mode := strings.TrimSpace(asString(m["mode"]))
		state := strings.TrimSpace(asString(m["state"]))
		var detail []string
		if mode != "" {
			detail = append(detail, mode)
		}
		if state != "" {
			detail = append(detail, humanTeamStatus(state))
		}
		if len(detail) > 0 {
			lines = append(lines, fmt.Sprintf("- %s (%s)", name, strings.Join(detail, ", ")))
		} else if name != "" {
			lines = append(lines, "- "+name)
		}
	}
	return strings.Join(lines, "\n")
}

func formatTeamReleaseResult(result map[string]any) string {
	member := strings.TrimSpace(asString(result["member_id"]))
	stopOnly, _ := result["stop_only"].(bool)
	if stopOnly {
		if member != "" {
			return "Stopped " + member
		}
		return "Stopped team member"
	}
	if member != "" {
		return "Released " + member
	}
	return "Released team member"
}

func humanTeamStatus(status string) string {
	switch status {
	case "waiting_approval":
		return "waiting for approval"
	case "waiting_question":
		return "waiting for answer"
	case "taken_over_by_user":
		return "taken over by user"
	case "":
		return "done"
	default:
		return status
	}
}

func teamStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
