package trajectory

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestFromSession_BasicAndValidation(t *testing.T) {
	inTok := 100
	outTok := 50
	cachedTok := 20
	reasoningTok := 10
	cost := 0.002
	dur := int64(15)

	rec := &session.ConversationRecord{
		SessionID:    "sess-123",
		Kind:         "main",
		AgentVersion: "0.20.1",
		Messages: []session.MessageRecord{
			{
				ID:        "msg-1",
				Timestamp: "2026-10-02T05:00:00Z",
				Type:      session.MessageTypeUser,
				Origin:    "user",
				Content:   []session.Part{{Text: "Hello assistant"}},
			},
			{
				ID:        "msg-2",
				Timestamp: "2026-10-02T05:00:01Z",
				Type:      session.MessageTypeModel,
				Content: []session.Part{
					{Text: "I will read the file."},
					{FunctionCall: &session.FunctionCallPart{
						ID:   "call-1",
						Name: "read_file",
						Args: map[string]interface{}{"file_path": "hello.txt"},
					}},
				},
				Round: &session.RoundTelemetry{
					Provider:         "openai",
					Model:            "gpt-4o",
					Mode:             "agent",
					InputTokens:      inTok,
					OutputTokens:     outTok,
					CachedTokens:     cachedTok,
					ReasoningTokens:  reasoningTok,
					CostUSD:          cost,
					CostKnown:        true,
					LatencyMs:        450,
					LLMCalls:         1,
					SystemPromptHash: "abc123hash",
				},
			},
			{
				ID:        "msg-3",
				Timestamp: "2026-10-02T05:00:02Z",
				Type:      session.MessageTypeUser,
				Content: []session.Part{
					{FunctionResponse: &session.FuncResponsePart{
						ID:       "call-1",
						Name:     "read_file",
						Response: map[string]interface{}{"content": "file contents"},
					}},
				},
				ToolResults: []session.ToolResultTelemetry{
					{
						ID:         "call-1",
						Name:       "read_file",
						DurationMs: dur,
						Status:     "ok",
					},
				},
			},
		},
		Events: []session.EventRecord{
			{
				Type:      "truncation",
				Timestamp: "2026-10-02T05:00:03Z",
				Data:      map[string]any{"dropped_count": 1},
			},
		},
	}

	traj, err := FromSession(rec, nil, Options{RedactSecrets: true})
	if err != nil {
		t.Fatalf("FromSession failed: %v", err)
	}

	if traj.SchemaVersion != SchemaATIFV17 {
		t.Errorf("schema version = %q, want %q", traj.SchemaVersion, SchemaATIFV17)
	}
	if traj.Agent.Version != "0.20.1" {
		t.Errorf("agent.version = %q, want 0.20.1", traj.Agent.Version)
	}
	if len(traj.Steps) != 3 { // user, agent (folded func), system ($event)
		t.Fatalf("expected 3 steps, got %d", len(traj.Steps))
	}
	if traj.Steps[1].ToolCalls[0].ToolCallID != "call-1" || traj.Steps[1].ToolCalls[0].FunctionName != "read_file" {
		t.Fatalf("tool call = %+v", traj.Steps[1].ToolCalls)
	}
	if traj.Steps[1].ToolCalls[0].Arguments == nil {
		t.Fatal("tool call arguments must be present")
	}
	if len(traj.Steps[1].Observation.Results) != 1 || traj.Steps[1].Observation.Results[0].SourceCallID != "call-1" {
		t.Fatalf("observation = %+v", traj.Steps[1].Observation)
	}
	raw, err := json.Marshal(traj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(raw)
	for _, forbidden := range []string{`"call_id"`, `"tool_name"`, `"schema_version":"1.7"`, `"total_reasoning_tokens"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("marshaled trajectory contains forbidden token %s", forbidden)
		}
	}
	for _, required := range []string{`"schema_version":"ATIF-v1.7"`, `"tool_call_id"`, `"function_name"`, `"arguments"`} {
		if !strings.Contains(body, required) {
			t.Errorf("marshaled trajectory missing %s", required)
		}
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	golden, err := os.ReadFile("testdata/atif_v17.json")
	if err != nil {
		t.Fatalf("read golden fixture: %v", err)
	}
	if pretty.String() != string(golden) {
		t.Fatalf("trajectory JSON drifted from testdata/atif_v17.json")
	}

	valErrs := Validate(traj)
	if len(valErrs) > 0 {
		t.Fatalf("validation failed: %v", valErrs)
	}

	analysis := Analyze(traj)
	if analysis.TotalSteps != 3 {
		t.Errorf("expected 3 total steps in analysis, got %d", analysis.TotalSteps)
	}
	if analysis.ToolHealth.TotalCalls != 1 {
		t.Errorf("expected 1 tool call, got %d", analysis.ToolHealth.TotalCalls)
	}
}

func TestValidate_NegativeCases(t *testing.T) {
	traj := &Trajectory{
		SchemaVersion: "1.7",
		SessionID:     "test-sess",
		Agent:         Agent{Name: "test-agent"},
		Steps: []Step{
			{
				StepID: 2, // invalid sequence
				Source: StepSourceUser,
				ToolCalls: []ToolCall{ // user cannot have tool calls
					{ToolCallID: "c1", FunctionName: "test", Arguments: map[string]any{}},
				},
			},
		},
	}

	errs := Validate(traj)
	if len(errs) < 2 {
		t.Errorf("expected at least 2 validation errors, got %d: %v", len(errs), errs)
	}
}

func TestFromSession_Redaction(t *testing.T) {
	rec := &session.ConversationRecord{
		SessionID: "sess-redact",
		Messages: []session.MessageRecord{
			{
				ID:        "msg-1",
				Timestamp: "2026-10-02T05:00:00Z",
				Type:      session.MessageTypeUser,
				Content:   []session.Part{{Text: "Here is my secret: sk-1234567890abcdefghijklmnop"}},
			},
		},
	}

	traj, err := FromSession(rec, nil, Options{RedactSecrets: true})
	if err != nil {
		t.Fatalf("FromSession failed: %v", err)
	}

	if len(traj.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(traj.Steps))
	}
	if traj.Steps[0].Message != "Here is my secret: [REDACTED API KEY]" {
		t.Errorf("expected redacted secret, got %q", traj.Steps[0].Message)
	}
}

func TestFromSessionAndAnalyze_SubagentRollupAndRefs(t *testing.T) {
	parent := &session.ConversationRecord{
		SessionID:    "parent-1",
		Kind:         "main",
		AgentVersion: "0.30.8",
		StartTime:    "2026-12-19T10:00:00Z",
		Messages: []session.MessageRecord{
			{
				ID:        "p-1",
				Timestamp: "2026-12-19T10:00:00Z",
				Type:      session.MessageTypeUser,
				Content:   []session.Part{{Text: "Build two modules in parallel"}},
			},
			{
				ID:        "p-2",
				Timestamp: "2026-12-19T10:00:01Z",
				Type:      session.MessageTypeModel,
				Content: []session.Part{
					{FunctionCall: &session.FunctionCallPart{ID: "call-c1", Name: "code_task", Args: map[string]any{"description": "mod a"}}},
					{FunctionCall: &session.FunctionCallPart{ID: "call-c2", Name: "code_task", Args: map[string]any{"description": "mod b"}}},
				},
				Round: &session.RoundTelemetry{
					Provider:        "anthropic",
					Model:           "claude-sonnet-4-6",
					Mode:            "agent",
					InputTokens:     1000,
					OutputTokens:    200,
					CachedTokens:    300,
					ReasoningTokens: 50,
					CostUSD:         0.010,
					CostKnown:       true,
					LLMCalls:        1,
				},
			},
			{
				ID:        "p-3",
				Timestamp: "2026-12-19T10:00:10Z",
				Type:      session.MessageTypeUser,
				Content: []session.Part{
					{FunctionResponse: &session.FuncResponsePart{ID: "call-c1", Name: "code_task", Response: map[string]any{"status": "completed"}}},
					{FunctionResponse: &session.FuncResponsePart{ID: "call-c2", Name: "code_task", Response: map[string]any{"status": "completed"}}},
				},
				ToolResults: []session.ToolResultTelemetry{
					{ID: "call-c1", Name: "code_task", Status: "ok", DurationMs: 5000},
					{ID: "call-c2", Name: "code_task", Status: "ok", DurationMs: 4500},
				},
			},
		},
		Events: []session.EventRecord{
			{
				Type:      "subagent_denial",
				Timestamp: "2026-12-19T10:00:00.500Z",
				Data: map[string]any{
					"tool":        "code_task",
					"reason_code": "contract_conflict",
					"reason":      "missing shared contract",
				},
			},
		},
	}

	children := map[string]*session.ConversationRecord{
		"sub-c1": {
			SessionID:       "sub-c1",
			Kind:            "subagent",
			ParentSessionID: "parent-1",
			ParentCallID:    "call-c1",
			SubagentClass:   "coding",
			StartTime:       "2026-12-19T10:00:02Z",
			Messages: []session.MessageRecord{
				{ID: "c1-1", Timestamp: "2026-12-19T10:00:02Z", Type: session.MessageTypeUser, Content: []session.Part{{Text: "do mod a"}}},
				{
					ID:        "c1-2",
					Timestamp: "2026-12-19T10:00:03Z",
					Type:      session.MessageTypeModel,
					Content: []session.Part{
						{FunctionCall: &session.FunctionCallPart{ID: "w-1", Name: "write_file", Args: map[string]any{"file_path": "outside.go"}}},
					},
					Round: &session.RoundTelemetry{
						Model:        "claude-sonnet-4-6",
						InputTokens:  500,
						OutputTokens: 100,
						CachedTokens: 100,
						CostUSD:      0.005,
						CostKnown:    true,
						LLMCalls:     1,
					},
				},
				{
					ID:        "c1-3",
					Timestamp: "2026-12-19T10:00:04Z",
					Type:      session.MessageTypeUser,
					Content: []session.Part{
						{FunctionResponse: &session.FuncResponsePart{ID: "w-1", Name: "write_file", Response: map[string]any{"error": "outside lease", "code": "LEASE_DENIED"}}},
					},
					ToolResults: []session.ToolResultTelemetry{
						{ID: "w-1", Name: "write_file", Status: "denied", Code: "LEASE_DENIED"},
					},
				},
			},
		},
		"sub-rev1": {
			SessionID:       "sub-rev1",
			Kind:            "subagent",
			ParentSessionID: "parent-1",
			ParentCallID:    "call-c1#review-1",
			SubagentClass:   "reviewer",
			StartTime:       "2026-12-19T10:00:06Z",
			Messages: []session.MessageRecord{
				{ID: "r1-1", Timestamp: "2026-12-19T10:00:06Z", Type: session.MessageTypeUser, Content: []session.Part{{Text: "review batch"}}},
				{
					ID:        "r1-2",
					Timestamp: "2026-12-19T10:00:07Z",
					Type:      session.MessageTypeModel,
					Content:   []session.Part{{Text: "VERDICT: FAIL"}},
					Round: &session.RoundTelemetry{
						Model:           "claude-sonnet-4-6",
						InputTokens:     400,
						OutputTokens:    80,
						ReasoningTokens: 20,
						CostUSD:         0.004,
						CostKnown:       true,
						LLMCalls:        1,
					},
				},
			},
		},
		"sub-fix1": {
			SessionID:       "sub-fix1",
			Kind:            "subagent",
			ParentSessionID: "parent-1",
			ParentCallID:    "call-c1#fix-1",
			SubagentClass:   "coding",
			StartTime:       "2026-12-19T10:00:08Z",
			Messages: []session.MessageRecord{
				{ID: "f1-1", Timestamp: "2026-12-19T10:00:08Z", Type: session.MessageTypeUser, Content: []session.Part{{Text: "fix batch"}}},
				{
					ID:        "f1-2",
					Timestamp: "2026-12-19T10:00:09Z",
					Type:      session.MessageTypeModel,
					Content:   []session.Part{{Text: "OUTCOME: completed"}},
					Round: &session.RoundTelemetry{
						Model:        "claude-sonnet-4-6",
						InputTokens:  300,
						OutputTokens: 70,
						CostUSD:      0.003,
						CostKnown:    true,
						LLMCalls:     1,
					},
				},
			},
		},
	}

	traj, err := FromSession(parent, children, Options{RedactSecrets: true})
	if err != nil {
		t.Fatalf("FromSession: %v", err)
	}
	if valErrs := Validate(traj); len(valErrs) > 0 {
		t.Fatalf("Validate(traj) failed: %v", valErrs)
	}

	// Root FinalMetrics must roll up parent + all 3 children.
	fm := traj.FinalMetrics
	if fm == nil || fm.TotalPromptTokens == nil || *fm.TotalPromptTokens != 2200 {
		t.Fatalf("TotalPromptTokens = %v, want 2200 (1000+500+400+300)", fm)
	}
	if *fm.TotalCompletionTokens != 450 {
		t.Fatalf("TotalCompletionTokens = %d, want 450 (200+100+80+70)", *fm.TotalCompletionTokens)
	}
	if fm.TotalCachedTokens == nil || *fm.TotalCachedTokens != 400 {
		t.Fatalf("TotalCachedTokens = %v, want 400 (300+100)", fm.TotalCachedTokens)
	}
	if fm.TotalCostUSD == nil || (*fm.TotalCostUSD < 0.0219 || *fm.TotalCostUSD > 0.0221) {
		t.Fatalf("TotalCostUSD = %v, want 0.022", fm.TotalCostUSD)
	}
	if extraInt(fm.Extra, "parent_total_tokens") != 1200 || extraInt(fm.Extra, "subagent_total_tokens") != 1450 {
		t.Fatalf("unexpected FinalMetrics.Extra breakdown: %+v", fm.Extra)
	}
	if extraInt(fm.Extra, "subagent_count") != 3 {
		t.Fatalf("subagent_count = %v, want 3", fm.Extra["subagent_count"])
	}

	// call-c1 observation must deterministically link sub-c1, sub-rev1, and sub-fix1.
	var c1Obs *ObservationResult
	for i := range traj.Steps {
		if traj.Steps[i].Observation == nil {
			continue
		}
		for j := range traj.Steps[i].Observation.Results {
			if traj.Steps[i].Observation.Results[j].SourceCallID == "call-c1" {
				c1Obs = &traj.Steps[i].Observation.Results[j]
			}
		}
	}
	if c1Obs == nil {
		t.Fatal("missing call-c1 observation")
	}
	if len(c1Obs.SubagentTrajectoryRef) != 3 {
		t.Fatalf("call-c1 refs = %+v, want 3 (coding + review-1 + fix-1)", c1Obs.SubagentTrajectoryRef)
	}
	gotIDs := []string{
		c1Obs.SubagentTrajectoryRef[0].TrajectoryID,
		c1Obs.SubagentTrajectoryRef[1].TrajectoryID,
		c1Obs.SubagentTrajectoryRef[2].TrajectoryID,
	}
	wantIDs := []string{"sub-c1", "sub-rev1", "sub-fix1"}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("call-c1 ref[%d] = %q, want %q (all=%v)", i, gotIDs[i], wantIDs[i], gotIDs)
		}
	}

	// Analyze must aggregate parent + subagents and report per-class + denials.
	an := Analyze(traj)
	if an.TotalTokens != 2650 {
		t.Fatalf("Analyze TotalTokens = %d, want 2650", an.TotalTokens)
	}
	if an.Efficiency.LLMCalls != 4 {
		t.Fatalf("Analyze LLMCalls = %d, want 4 (1 parent + 3 children)", an.Efficiency.LLMCalls)
	}
	if an.TotalCost < 0.0219 || an.TotalCost > 0.0221 {
		t.Fatalf("Analyze TotalCost = %.6f, want 0.022", an.TotalCost)
	}
	if an.Subagents == nil {
		t.Fatal("Analyze Subagents is nil")
	}
	if an.Subagents.ParentTokens != 1200 || an.Subagents.SubagentTokens != 1450 {
		t.Fatalf("Subagents token split = (parent=%d, sub=%d), want (1200, 1450)", an.Subagents.ParentTokens, an.Subagents.SubagentTokens)
	}
	if an.Subagents.CodeTaskCalls != 2 || an.Subagents.ParallelCodeBatches != 1 || an.Subagents.BatchReviews != 1 || an.Subagents.FixRuns != 1 {
		t.Fatalf("unexpected subagent counters: %+v", an.Subagents)
	}
	if an.Subagents.Denials["contract_conflict"] != 1 || an.Subagents.Denials["lease_denied"] != 1 {
		t.Fatalf("unexpected denials: %+v", an.Subagents.Denials)
	}
	if an.Subagents.ByClass["coding"].Runs != 2 || an.Subagents.ByClass["reviewer"].Runs != 1 {
		t.Fatalf("unexpected ByClass: %+v", an.Subagents.ByClass)
	}
	rendered := RenderText(an)
	for _, want := range []string{"Subagents: 3 runs", "Spend Split:", "contract_conflict=1", "lease_denied=1"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("RenderText missing %q:\n%s", want, rendered)
		}
	}
}
