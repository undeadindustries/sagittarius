package contextmgmt

import (
	"context"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestAdaptiveTrackerIgnoresNoOpCompressions(t *testing.T) {
	t.Parallel()
	m := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         32_768,
		AdaptiveEnabled:      true,
		CompressionThreshold: 0.45,
		SessionID:            "s1",
		Summarize: func(context.Context, []Message, string) (string, error) {
			return "summary", nil
		},
	})
	// Short history triggers CompressionNoOp on every round; threshold must not tighten.
	history := []Message{{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hello"}}}}
	for turn := range 10 {
		_, _ = m.PrepareTurn(context.Background(), history, turn)
	}
	if got := m.effectiveThreshold(10); got != 0.45 {
		t.Fatalf("effectiveThreshold after no-op turns = %v, want 0.45", got)
	}
}

func TestManagerObserveReportedContextLimit(t *testing.T) {
	t.Parallel()
	m := NewManager(ManagerConfig{
		Enabled:      true,
		ContextLimit: 1_000_000,
	})
	m.ObserveReportedContextLimit(200_000)
	if got := m.ContextLimit(); got != 200_000 {
		t.Fatalf("downward ContextLimit = %d, want 200000", got)
	}
	m.ResetCalibration()
	if got := m.ContextLimit(); got != 1_000_000 {
		t.Fatalf("ContextLimit after ResetCalibration = %d, want 1000000", got)
	}

	pinned32k := NewManager(ManagerConfig{
		Enabled:                true,
		ContextLimit:           32_768,
		ContextLimitIsFallback: false,
	})
	pinned32k.ObserveReportedContextLimit(131_072)
	if got := pinned32k.ContextLimit(); got != 32_768 {
		t.Fatalf("upward over explicit 32k pin = %d, want 32768", got)
	}

	fallback := NewManager(ManagerConfig{
		Enabled:                true,
		ContextLimit:           32_768,
		ContextLimitIsFallback: true,
	})
	fallback.ObserveReportedContextLimit(131_072)
	if got := fallback.ContextLimit(); got != 131_072 {
		t.Fatalf("upward from fallback ContextLimit = %d, want 131072", got)
	}

	isFallback := false
	dynamic := NewManager(ManagerConfig{
		Enabled:                  true,
		ContextLimit:             32_768,
		ContextLimitIsFallbackFn: func() bool { return isFallback },
	})
	dynamic.ObserveReportedContextLimit(131_072)
	if got := dynamic.ContextLimit(); got != 32_768 {
		t.Fatalf("dynamic non-fallback ContextLimit = %d, want 32768", got)
	}
	isFallback = true
	if got := dynamic.ContextLimit(); got != 131_072 {
		t.Fatalf("dynamic fallback ContextLimit = %d, want 131072", got)
	}
}

func TestManagerSeedEstimateScaleAndDynamicFns(t *testing.T) {
	t.Parallel()
	threshold := 0.45
	adaptive := true
	m := NewManager(ManagerConfig{
		Enabled:                true,
		ContextLimit:           100_000,
		CompressionThresholdFn: func() float64 { return threshold },
		AdaptiveEnabledFn:      func() bool { return adaptive },
	})
	m.SeedCalibration(1.4)
	if got := m.EstimateScale(); got != 1.4 {
		t.Fatalf("EstimateScale = %v, want 1.4", got)
	}
	threshold = 0.65
	adaptive = false
	if got := m.effectiveThreshold(1); got != 0.65 {
		t.Fatalf("dynamic effectiveThreshold = %v, want 0.65", got)
	}
}
