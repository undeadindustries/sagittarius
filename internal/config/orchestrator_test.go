package config

import (
	"encoding/json"
	"testing"
)

func TestOrchestratorHelpers(t *testing.T) {
	t.Parallel()

	t.Run("nil and empty default enabled without overrides", func(t *testing.T) {
		t.Parallel()
		if !OrchestratorEnabled(nil) {
			t.Fatal("OrchestratorEnabled(nil) = false, want true")
		}
		if HasRoutingOverrides(nil) {
			t.Fatal("HasRoutingOverrides(nil) = true, want false")
		}
		if OrchestratorActive(nil) {
			t.Fatal("OrchestratorActive(nil) = true, want false")
		}
		if got := OrchestratorSummary(nil); got != "" {
			t.Fatalf("OrchestratorSummary(nil) = %q, want empty", got)
		}
	})

	t.Run("mode, subagent, and utility overrides activate orchestrator", func(t *testing.T) {
		t.Parallel()
		cfg := &SagittariusSettings{
			Modes: &SagittariusModes{
				Plan:  &SagittariusModeConfig{Provider: "gemini-apikey", Model: "gemini-4-neon"},
				Agent: &SagittariusModeConfig{Provider: "gemini-apikey", Model: "gemini-4-carbon"},
			},
			Subagents: &SagittariusSubagents{
				Coding:   &SagittariusSubagentClass{Provider: "gemini-apikey", Model: "gemini-4-helium"},
				Reviewer: &SagittariusSubagentClass{Provider: "gemini-apikey", Model: "gemini-4-helium"},
			},
			Goal: &SagittariusGoalConfig{
				EvaluatorProvider: "gemini-apikey",
				EvaluatorModel:    "gemini-4-helium",
			},
		}
		if !OrchestratorEnabled(cfg) {
			t.Fatal("OrchestratorEnabled = false, want true")
		}
		if !HasRoutingOverrides(cfg) {
			t.Fatal("HasRoutingOverrides = false, want true")
		}
		if !OrchestratorActive(cfg) {
			t.Fatal("OrchestratorActive = false, want true")
		}
		wantCompact := "Plan: gemini-4-neon · Agent: gemini-4-carbon · Coding: gemini-4-helium · +2 more"
		if got := OrchestratorSummary(cfg); got != wantCompact {
			t.Fatalf("OrchestratorSummary = %q, want %q", got, wantCompact)
		}
		wantFull := "Plan: gemini-4-neon · Agent: gemini-4-carbon · Coding: gemini-4-helium · Reviewer: gemini-4-helium · Utility: gemini-4-helium"
		if got := OrchestratorFullSummary(cfg); got != wantFull {
			t.Fatalf("OrchestratorFullSummary = %q, want %q", got, wantFull)
		}
	})

	t.Run("explicit false disables orchestrator and subagent target routing", func(t *testing.T) {
		t.Parallel()
		cfg := &SagittariusSettings{
			Orchestrator: &SagittariusOrchestratorConfig{Enabled: new(false)},
			Subagents: &SagittariusSubagents{
				Coding:  &SagittariusSubagentClass{Provider: "gemini-apikey", Model: "gemini-4-helium"},
				Default: SagittariusSubagentConfig{Provider: "openrouter", Model: "fallback-m"},
			},
		}
		if OrchestratorEnabled(cfg) {
			t.Fatal("OrchestratorEnabled = true, want false")
		}
		if !HasRoutingOverrides(cfg) {
			t.Fatal("HasRoutingOverrides = false, want true")
		}
		if OrchestratorActive(cfg) {
			t.Fatal("OrchestratorActive = true, want false")
		}
		got := ResolveSubagentTarget(SubagentCoding, cfg, "deepseek", "deepseek-v4")
		want := SubagentTarget{Provider: "deepseek", Model: "deepseek-v4", Source: SubagentTargetLive}
		if got != want {
			t.Fatalf("ResolveSubagentTarget = %+v, want %+v", got, want)
		}
	})
}

func TestOrchestratorSetClearAndMerge(t *testing.T) {
	t.Parallel()

	s := &Settings{}
	SetOrchestratorEnabled(s, false)
	if OrchestratorEnabled(s.Sagittarius) {
		t.Fatal("expected false after SetOrchestratorEnabled(false)")
	}
	ClearOrchestratorEnabled(s)
	if s.Sagittarius.Orchestrator != nil {
		t.Fatalf("expected Orchestrator block pruned when empty, got %+v", s.Sagittarius.Orchestrator)
	}

	// Unknown extra keys are preserved across ClearOrchestratorEnabled.
	s.Sagittarius.Orchestrator = &SagittariusOrchestratorConfig{
		Enabled: new(false),
		Extra:   map[string]json.RawMessage{"futureKey": json.RawMessage(`"keep"`)},
	}
	ClearOrchestratorEnabled(s)
	if s.Sagittarius.Orchestrator == nil || s.Sagittarius.Orchestrator.Enabled != nil {
		t.Fatalf("expected Enabled cleared and Extra kept, got %+v", s.Sagittarius.Orchestrator)
	}

	// Project override wins over global in mergeSagittarius.
	global := &SagittariusSettings{Orchestrator: &SagittariusOrchestratorConfig{Enabled: new(false)}}
	project := &SagittariusSettings{Orchestrator: &SagittariusOrchestratorConfig{Enabled: new(true)}}
	merged := mergeSagittarius(global, project)
	if !OrchestratorEnabled(merged) {
		t.Fatal("expected project true to override global false")
	}

	// Unset project inherits global false.
	mergedInherit := mergeSagittarius(global, &SagittariusSettings{})
	if OrchestratorEnabled(mergedInherit) {
		t.Fatal("expected unset project to inherit global false")
	}
}
