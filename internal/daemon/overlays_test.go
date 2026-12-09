package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func startOverlayMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "mock-alpha"},
					{"id": "mock-beta"},
				},
			})
			return
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			chunk, _ := json.Marshal(map[string]any{
				"id":     "c-ov",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{"role": "assistant", "content": "ok"},
					"finish_reason": "stop",
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOverlayRPCConformance(t *testing.T) {
	llm := startOverlayMockServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("OVERLAY_TEST_KEY", "test-key")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "desktop-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	root := t.TempDir()
	// Create project settings dir so project scope is available.
	if err := os.MkdirAll(filepath.Join(root, ".sagittarius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".sagittarius", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if !sess.NeedsOnboarding {
		t.Fatal("fresh home without credentials should report NeedsOnboarding=true")
	}

	t.Run("onboarding prepare, discover, and complete", func(t *testing.T) {
		prep, err := cli.OnboardingPrepare(ctx, protocol.OnboardingPrepareParams{
			SessionID: sess.SessionID,
			Kind:      "custom",
			BaseURL:   llm.URL + "/v1",
			APIKey:    "test-secret-key",
		})
		if err != nil {
			t.Fatalf("OnboardingPrepare: %v", err)
		}
		if prep.ProviderID == "" {
			t.Fatal("OnboardingPrepare returned empty providerId")
		}

		disc, err := cli.ProvidersDiscover(ctx, sess.SessionID, prep.ProviderID)
		if err != nil {
			t.Fatalf("ProvidersDiscover: %v", err)
		}
		if len(disc.Models) != 2 || disc.Models[0] != "mock-alpha" {
			t.Fatalf("ProvidersDiscover = %+v, want [mock-alpha mock-beta]", disc)
		}

		updated, err := cli.OnboardingComplete(ctx, protocol.OnboardingCompleteParams{
			SessionID:  sess.SessionID,
			ProviderID: prep.ProviderID,
			Model:      "mock-alpha",
		})
		if err != nil {
			t.Fatalf("OnboardingComplete: %v", err)
		}
		if updated.NeedsOnboarding || updated.Model != "mock-alpha" {
			t.Fatalf("OnboardingComplete handle = %+v, want NeedsOnboarding=false Model=mock-alpha", updated)
		}
	})

	t.Run("providers list, custom add/curate/test/switch/remove", func(t *testing.T) {
		saved, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
			SessionID:    sess.SessionID,
			ProviderID:   "local-vllm",
			DisplayName:  "Local vLLM",
			BaseURL:      llm.URL + "/v1",
			APIKeyEnvVar: stringPtr("OVERLAY_TEST_KEY"),
			WireFormat:   "openai-chat",
			DefaultModel: "mock-alpha",
			IsNew:        true,
		})
		if err != nil || saved.ProviderID != "local-vllm" {
			t.Fatalf("ProvidersSaveCustom = %+v, err=%v", saved, err)
		}
		if got := customProviderEnvVar(t, cli, sess.SessionID, "local-vllm"); got != "OVERLAY_TEST_KEY" {
			t.Fatalf("apiKeyEnvVar after add = %q, want OVERLAY_TEST_KEY", got)
		}

		// An update that omits apiKeyEnvVar (nil) must leave it unchanged.
		if _, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
			SessionID:   sess.SessionID,
			ProviderID:  "local-vllm",
			DisplayName: "Local vLLM (renamed)",
		}); err != nil {
			t.Fatalf("ProvidersSaveCustom(rename): %v", err)
		}
		if got := customProviderEnvVar(t, cli, sess.SessionID, "local-vllm"); got != "OVERLAY_TEST_KEY" {
			t.Fatalf("apiKeyEnvVar after nil update = %q, want unchanged OVERLAY_TEST_KEY", got)
		}

		// An explicit "" must clear it.
		if _, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
			SessionID:    sess.SessionID,
			ProviderID:   "local-vllm",
			APIKeyEnvVar: stringPtr(""),
		}); err != nil {
			t.Fatalf("ProvidersSaveCustom(clear env var): %v", err)
		}
		if got := customProviderEnvVar(t, cli, sess.SessionID, "local-vllm"); got != "" {
			t.Fatalf("apiKeyEnvVar after clear = %q, want empty", got)
		}
		// Restore it so the rest of the flow runs against the original definition.
		if _, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
			SessionID:    sess.SessionID,
			ProviderID:   "local-vllm",
			APIKeyEnvVar: stringPtr("OVERLAY_TEST_KEY"),
		}); err != nil {
			t.Fatalf("ProvidersSaveCustom(restore env var): %v", err)
		}

		if err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
			Models:     []string{"mock-alpha", "mock-beta"},
		}); err != nil {
			t.Fatalf("ProvidersCurate: %v", err)
		}

		disc, err := cli.ProvidersDiscover(ctx, sess.SessionID, "local-vllm")
		if err != nil || len(disc.Models) != 2 {
			t.Fatalf("ProvidersDiscover(local-vllm) = %+v, err=%v", disc, err)
		}

		if _, err := cli.ProvidersTest(ctx, sess.SessionID, "local-vllm"); err == nil || !strings.Contains(err.Error(), "Vertex AI") {
			t.Fatalf("ProvidersTest(non-vertex) err = %v, want Vertex AI guard", err)
		}

		if _, err := cli.ProvidersSwitch(ctx, protocol.ProvidersSwitchParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
		}); err != nil {
			t.Fatalf("ProvidersSwitch: %v", err)
		}

		list, err := cli.ProvidersList(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("ProvidersList: %v", err)
		}
		if list.ActiveProviderID != "local-vllm" || len(list.Presets) == 0 {
			t.Fatalf("ProvidersList = %+v", list)
		}
	})

	t.Run("models list, select, per-model setting, and reasoning cycle", func(t *testing.T) {
		mList, err := cli.ModelsList(ctx, sess.SessionID)
		if err != nil || len(mList.Models) < 2 {
			t.Fatalf("ModelsList = %+v, err=%v", mList, err)
		}

		sel, err := cli.ModelsSelect(ctx, protocol.ModelsSelectParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Model:      "mock-beta",
			Scope:      "project",
		})
		if err != nil || sel.Session.Model != "mock-beta" {
			t.Fatalf("ModelsSelect = %+v, err=%v", sel, err)
		}

		if err := cli.ModelsSetting(ctx, protocol.ModelsSettingParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Model:      "mock-beta",
			Scope:      "global",
			Key:        "temperature",
			Value:      "0.3",
		}); err != nil {
			t.Fatalf("ModelsSetting: %v", err)
		}

		cyc, err := cli.ReasoningCycle(ctx, sess.SessionID)
		if err != nil || cyc.Description == "" {
			t.Fatalf("ReasoningCycle = %+v, err=%v", cyc, err)
		}
		if cyc.Status.ReasoningEffort != cyc.Level || cyc.Status.Model == "" {
			t.Fatalf("ReasoningCycle status = %+v, want effort=%q and non-empty model", cyc.Status, cyc.Level)
		}
	})

	t.Run("modes and subagents routing", func(t *testing.T) {
		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID:  sess.SessionID,
			Target:     "modes",
			Slot:       "plan",
			ProviderID: "local-vllm",
			Model:      "mock-alpha",
			Scope:      "project",
		}); err != nil {
			t.Fatalf("ModesSet(modes): %v", err)
		}
		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID:  sess.SessionID,
			Target:     "subagents",
			Slot:       "coding",
			ProviderID: "local-vllm",
			Model:      "mock-alpha",
			Scope:      "project",
		}); err != nil {
			t.Fatalf("ModesSet(subagents): %v", err)
		}

		got, err := cli.ModesGet(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("ModesGet: %v", err)
		}
		foundPlan := false
		for _, m := range got.Modes {
			if m.Slot == "plan" && m.Model == "mock-alpha" && m.ProjectModel == "mock-alpha" {
				foundPlan = true
			}
		}
		if !foundPlan {
			t.Fatalf("ModesGet missing plan override: %+v", got.Modes)
		}

		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID: sess.SessionID,
			Target:    "subagents",
			Scope:     "project",
			ResetAll:  true,
		}); err != nil {
			t.Fatalf("ModesSet(resetAll subagents): %v", err)
		}
	})

	t.Run("mcp servers and tools inventory", func(t *testing.T) {
		if err := cli.MCPSave(ctx, protocol.MCPSaveParams{
			SessionID: sess.SessionID,
			Scope:     "project",
			Form: protocol.MCPServerForm{
				Name:      "demo-mcp",
				Transport: "stdio",
				Command:   "true",
				Disabled:  true,
			},
		}); err != nil {
			t.Fatalf("MCPSave: %v", err)
		}
		mcpList, err := cli.MCPList(ctx, sess.SessionID)
		if err != nil || len(mcpList.Servers) != 1 || mcpList.Servers[0].Name != "demo-mcp" {
			t.Fatalf("MCPList = %+v, err=%v", mcpList, err)
		}
		toolsList, err := cli.ToolsList(ctx, sess.SessionID)
		if err != nil || len(toolsList.Builtins) == 0 {
			t.Fatalf("ToolsList = %+v, err=%v", toolsList, err)
		}
		if err := cli.MCPRemove(ctx, sess.SessionID, "demo-mcp"); err != nil {
			t.Fatalf("MCPRemove: %v", err)
		}
	})

	t.Run("system prompts CRUD and selection", func(t *testing.T) {
		if _, err := cli.PromptsSave(ctx, protocol.PromptsSaveParams{
			SessionID: sess.SessionID,
			Name:      "reviewer-custom",
			Body:      "Review carefully and cite line numbers.",
			Create:    true,
		}); err != nil {
			t.Fatalf("PromptsSave: %v", err)
		}
		bodyRes, err := cli.PromptsGet(ctx, sess.SessionID, "reviewer-custom")
		if err != nil || !strings.Contains(bodyRes.Body, "cite line numbers") {
			t.Fatalf("PromptsGet = %+v, err=%v", bodyRes, err)
		}
		selRes, err := cli.PromptsSelect(ctx, protocol.PromptsSelectParams{
			SessionID: sess.SessionID,
			PresetID:  "reviewer-custom",
			Scope:     "project",
		})
		if err != nil {
			t.Fatalf("PromptsSelect: %v", err)
		}
		if selRes.Status.SystemPromptID != "reviewer-custom" {
			t.Fatalf("PromptsSelect status.SystemPromptID = %q, want reviewer-custom", selRes.Status.SystemPromptID)
		}
		pList, err := cli.PromptsList(ctx, sess.SessionID)
		if err != nil || pList.CurrentID != "reviewer-custom" {
			t.Fatalf("PromptsList = %+v, err=%v", pList, err)
		}
		if _, err := cli.PromptsDelete(ctx, sess.SessionID, "reviewer-custom"); err != nil {
			t.Fatalf("PromptsDelete: %v", err)
		}
	})

	t.Run("yolo toggle and background process list", func(t *testing.T) {
		y1, err := cli.SessionYolo(ctx, sess.SessionID)
		if err != nil || !y1.Yolo {
			t.Fatalf("SessionYolo(on) = %+v, err=%v", y1, err)
		}
		y2, err := cli.SessionYolo(ctx, sess.SessionID)
		if err != nil || y2.Yolo {
			t.Fatalf("SessionYolo(off) = %+v, err=%v", y2, err)
		}
		bg, err := cli.BgProcList(ctx, sess.SessionID)
		if err != nil || len(bg.Processes) != 0 {
			t.Fatalf("BgProcList = %+v, err=%v", bg, err)
		}
	})

	t.Run("showThinking status snapshot updates on settings change", func(t *testing.T) {
		if _, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
			Scope: "global",
			Key:   "ui.showThinking",
			Value: "true",
		}); err != nil {
			t.Fatalf("SettingsSet(ui.showThinking=true): %v", err)
		}
		snapTrue, err := cli.SessionSnapshot(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("SessionSnapshot(true): %v", err)
		}
		if !snapTrue.Session.Status.ShowThinking {
			t.Fatalf("Status.ShowThinking = false after SettingsSet true, want true")
		}

		if _, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
			Scope: "global",
			Key:   "ui.showThinking",
			Value: "false",
		}); err != nil {
			t.Fatalf("SettingsSet(ui.showThinking=false): %v", err)
		}
		snapFalse, err := cli.SessionSnapshot(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("SessionSnapshot(false): %v", err)
		}
		if snapFalse.Session.Status.ShowThinking {
			t.Fatalf("Status.ShowThinking = true after SettingsSet false, want false")
		}
	})

	t.Run("memory, constraints, readonly, hooks, and catalog overlays", func(t *testing.T) {
		if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
			SessionID: sess.SessionID,
			Action:    "add",
			Scope:     "project",
			Text:      "Always run gofmt before committing.",
		}); err != nil {
			t.Fatalf("MemoryMutate(add): %v", err)
		}
		if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
			SessionID: sess.SessionID,
			Action:    "constraintAdd",
			Text:      "Do not modify docs/",
		}); err != nil {
			t.Fatalf("MemoryMutate(constraintAdd): %v", err)
		}
		if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
			SessionID: sess.SessionID,
			Action:    "setReadOnly",
			ReadOnly:  true,
		}); err != nil {
			t.Fatalf("MemoryMutate(setReadOnly): %v", err)
		}
		mem, err := cli.MemoryGet(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("MemoryGet: %v", err)
		}
		if !mem.ReadOnly || len(mem.Entries) != 1 || len(mem.Constraints) != 1 {
			t.Fatalf("MemoryGet = %+v, want readOnly=true, 1 entry, 1 constraint", mem)
		}
		if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
			SessionID: sess.SessionID,
			Action:    "remove",
			Index:     1,
		}); err != nil {
			t.Fatalf("MemoryMutate(remove): %v", err)
		}
		if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
			SessionID: sess.SessionID,
			Action:    "constraintsClear",
		}); err != nil {
			t.Fatalf("MemoryMutate(constraintsClear): %v", err)
		}
		if _, err := cli.MemoryMutate(ctx, protocol.MemoryMutateParams{
			SessionID: sess.SessionID,
			Action:    "setReadOnly",
			ReadOnly:  false,
		}); err != nil {
			t.Fatalf("MemoryMutate(setReadOnly false): %v", err)
		}

		hk, err := cli.HooksList(ctx, sess.SessionID)
		if err != nil || !hk.GlobalEnabled {
			t.Fatalf("HooksList = %+v, err=%v", hk, err)
		}
		if _, err := cli.HooksMutate(ctx, protocol.HooksMutateParams{
			SessionID: sess.SessionID,
			Action:    "disableAll",
		}); err != nil {
			t.Fatalf("HooksMutate(disableAll): %v", err)
		}
		hk2, err := cli.HooksList(ctx, sess.SessionID)
		if err != nil || hk2.GlobalEnabled {
			t.Fatalf("HooksList after disableAll = %+v, err=%v", hk2, err)
		}
		if _, err := cli.HooksMutate(ctx, protocol.HooksMutateParams{
			SessionID: sess.SessionID,
			Action:    "enableAll",
		}); err != nil {
			t.Fatalf("HooksMutate(enableAll): %v", err)
		}

		cat, err := cli.CatalogGet(ctx, sess.SessionID)
		if err != nil || !cat.SkillsEnabled {
			t.Fatalf("CatalogGet = %+v, err=%v", cat, err)
		}
		if _, err := cli.CatalogReload(ctx, sess.SessionID, "all"); err != nil {
			t.Fatalf("CatalogReload: %v", err)
		}
	})
}

// stringPtr returns a pointer to v for the clearable *string protocol fields.
func stringPtr(v string) *string { return &v }

// customProviderEnvVar returns the apiKeyEnvVar the daemon reports for a custom
// provider, failing the test when the provider or its definition is missing.
func customProviderEnvVar(t *testing.T, cli *client.Client, sessionID, providerID string) string {
	t.Helper()
	list, err := cli.ProvidersList(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("ProvidersList: %v", err)
	}
	for _, p := range list.Providers {
		if p.ID == providerID {
			if p.CustomDef == nil {
				t.Fatalf("provider %q has no customDef", providerID)
			}
			return p.CustomDef.APIKeyEnvVar
		}
	}
	t.Fatalf("provider %q not in ProvidersList", providerID)
	return ""
}
