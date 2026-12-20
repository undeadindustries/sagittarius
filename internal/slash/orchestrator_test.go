package slash_test

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestOrchestratorSlashCommand(t *testing.T) {
	p := slash.NewProcessor()
	active := true
	configured := true
	summary := "Plan: gemini-4-neon · Agent: gemini-4-carbon"

	hooks := &mockHooks{
		orchestratorStatusFn: func() (bool, bool, string, string) {
			return active, configured, summary, summary
		},
		setOrchestratorFn: func(enabled bool, _ config.SettingScope) (string, error) {
			active = enabled && configured
			if active {
				return "gemini-4-neon", nil
			}
			return "gemini-4-carbon", nil
		},
	}
	deps := slash.Deps{Hooks: hooks}

	res := p.Process(context.Background(), "/orchestrator", deps)
	if res.Err != nil {
		t.Fatalf("/orchestrator err: %v", res.Err)
	}
	if got := strings.Join(res.Messages, "\n"); !strings.Contains(got, "Orchestrator: active") || !strings.Contains(got, "Plan: gemini-4-neon") {
		t.Fatalf("/orchestrator output = %q", got)
	}

	res = p.Process(context.Background(), "/orchestrator off global", deps)
	if res.Err != nil {
		t.Fatalf("/orchestrator off err: %v", res.Err)
	}
	if active {
		t.Fatal("expected active=false after /orchestrator off")
	}
	if got := strings.Join(res.Messages, "\n"); !strings.Contains(got, "Orchestrator paused") {
		t.Fatalf("/orchestrator off output = %q", got)
	}

	res = p.Process(context.Background(), "/orchestrator on global", deps)
	if res.Err != nil {
		t.Fatalf("/orchestrator on err: %v", res.Err)
	}
	if !active {
		t.Fatal("expected active=true after /orchestrator on")
	}
	if got := strings.Join(res.Messages, "\n"); !strings.Contains(got, "Orchestrator active") {
		t.Fatalf("/orchestrator on output = %q", got)
	}
}
