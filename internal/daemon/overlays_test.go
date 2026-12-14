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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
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
		CheckUpdateFunc: func(context.Context) (protocol.AppCheckUpdateResult, error) {
			return protocol.AppCheckUpdateResult{
				CurrentVersion:  "v0.29.7",
				LatestVersion:   "v0.30.0",
				UpdateAvailable: true,
				ReleaseURL:      "https://github.com/undeadindustries/sagittarius/releases/tag/v0.30.0",
			}, nil
		},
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

		if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
			Models:     []string{"mock-alpha", "mock-beta"},
		}); err != nil {
			t.Fatalf("ProvidersCurate: %v", err)
		}

		// Global curation with zero models must be rejected with ErrInvalidParams.
		if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
			Models:     []string{},
		}); !client.IsRPCErrorCode(err, jsonrpc.ErrInvalidParams) {
			t.Fatalf("ProvidersCurate(empty global) err = %v, want ErrInvalidParams", err)
		}

		// Project-scoped curation populates ProjectActiveModels independently of
		// GlobalActiveModels, and an empty project curation clears the override.
		if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "project",
			Models:     []string{"mock-beta"},
		}); err != nil {
			t.Fatalf("ProvidersCurate(project): %v", err)
		}
		scopedItem := findProviderItem(t, cli, sess.SessionID, "local-vllm")
		if !reflect.DeepEqual(scopedItem.GlobalActiveModels, []string{"mock-alpha", "mock-beta"}) {
			t.Fatalf("GlobalActiveModels = %v, want [mock-alpha mock-beta]", scopedItem.GlobalActiveModels)
		}
		if !reflect.DeepEqual(scopedItem.ProjectActiveModels, []string{"mock-beta"}) {
			t.Fatalf("ProjectActiveModels = %v, want [mock-beta]", scopedItem.ProjectActiveModels)
		}
		if !reflect.DeepEqual(scopedItem.ActiveModels, []string{"mock-beta"}) {
			t.Fatalf("ActiveModels (merged) = %v, want [mock-beta]", scopedItem.ActiveModels)
		}
		if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "project",
			Models:     []string{},
		}); err != nil {
			t.Fatalf("ProvidersCurate(clear project): %v", err)
		}
		clearedItem := findProviderItem(t, cli, sess.SessionID, "local-vllm")
		if len(clearedItem.ProjectActiveModels) != 0 {
			t.Fatalf("ProjectActiveModels after clear = %v, want empty", clearedItem.ProjectActiveModels)
		}
		if !reflect.DeepEqual(clearedItem.ActiveModels, []string{"mock-alpha", "mock-beta"}) {
			t.Fatalf("ActiveModels after project clear = %v, want [mock-alpha mock-beta]", clearedItem.ActiveModels)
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

		// Live-model coercion: select mock-beta on active provider, then curate
		// activeModels to [mock-alpha] only; live model must coerce to mock-alpha.
		if _, err := cli.ModelsSelect(ctx, protocol.ModelsSelectParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Model:      "mock-beta",
			Scope:      "global",
		}); err != nil {
			t.Fatalf("ModelsSelect(mock-beta before coercion): %v", err)
		}
		coercedRes, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
			Models:     []string{"mock-alpha"},
		})
		if err != nil {
			t.Fatalf("ProvidersCurate(coercion): %v", err)
		}
		if coercedRes.CoercedModel != "mock-alpha" || coercedRes.Status == nil || coercedRes.Status.Model != "mock-alpha" {
			t.Fatalf("ProvidersCurate coercion = %+v, status=%+v; want coercedModel=mock-alpha", coercedRes, coercedRes.Status)
		}
		// Restore full curated list for subsequent subtests.
		if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
			Models:     []string{"mock-alpha", "mock-beta"},
		}); err != nil {
			t.Fatalf("ProvidersCurate(restore): %v", err)
		}

		// Adding a custom provider with Activate=true switches the active provider.
		activated, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
			SessionID:    sess.SessionID,
			ProviderID:   "local-vllm-2",
			DisplayName:  "Local vLLM 2",
			BaseURL:      llm.URL + "/v1",
			APIKeyEnvVar: stringPtr("OVERLAY_TEST_KEY"),
			WireFormat:   "openai-chat",
			DefaultModel: "mock-beta",
			IsNew:        true,
			Activate:     true,
		})
		if err != nil || activated.ProviderID != "local-vllm-2" || activated.Status == nil {
			t.Fatalf("ProvidersSaveCustom(activate) = %+v, err=%v", activated, err)
		}
		listAfterActivate, err := cli.ProvidersList(ctx, sess.SessionID)
		if err != nil || listAfterActivate.ActiveProviderID != "local-vllm-2" {
			t.Fatalf("ActiveProviderID after Activate = %q, err=%v; want local-vllm-2", listAfterActivate.ActiveProviderID, err)
		}
		// Switch back to local-vllm and clean up local-vllm-2.
		if _, err := cli.ProvidersSwitch(ctx, protocol.ProvidersSwitchParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
		}); err != nil {
			t.Fatalf("ProvidersSwitch back: %v", err)
		}
		if err := cli.ProvidersRemoveCustom(ctx, sess.SessionID, "local-vllm-2"); err != nil {
			t.Fatalf("ProvidersRemoveCustom(local-vllm-2): %v", err)
		}

		// Adding a preset/custom provider requiring an API key without supplying
		// one upfront (Activate=true, APIKey="") must save the definition cleanly
		// while keeping the previously active working provider active on disk and
		// in session state.
		t.Setenv("OPENROUTER_TEST_UNSET_API_KEY", "")
		deferred, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
			SessionID:    sess.SessionID,
			ProviderID:   "openrouter",
			DisplayName:  "OpenRouter",
			BaseURL:      "https://openrouter.ai/api/v1",
			APIKeyEnvVar: stringPtr("OPENROUTER_TEST_UNSET_API_KEY"),
			WireFormat:   "openai-chat",
			DefaultModel: "openai/gpt-4o",
			APIKey:       "",
			IsNew:        true,
			Activate:     true,
		})
		if err != nil {
			t.Fatalf("ProvidersSaveCustom(openrouter without key) unexpected err: %v", err)
		}
		if deferred.ProviderID != "openrouter" || deferred.Status != nil {
			t.Fatalf("ProvidersSaveCustom(openrouter without key) = %+v, want ProviderID=openrouter Status=nil", deferred)
		}
		listAfterNoKey, err := cli.ProvidersList(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("ProvidersList after openrouter add: %v", err)
		}
		if listAfterNoKey.ActiveProviderID != "local-vllm" {
			t.Fatalf("ActiveProviderID after unkeyed save_custom = %q, want local-vllm", listAfterNoKey.ActiveProviderID)
		}
		orItem := findProviderItem(t, cli, sess.SessionID, "openrouter")
		if orItem.CustomDef == nil || orItem.CustomDef.APIKeyEnvVar != "OPENROUTER_TEST_UNSET_API_KEY" {
			t.Fatalf("openrouter CustomDef = %+v, want APIKeyEnvVar=OPENROUTER_TEST_UNSET_API_KEY", orItem.CustomDef)
		}
		rawGlobalSettings, err := os.ReadFile(filepath.Join(home, ".sagittarius", "settings.json"))
		if err != nil {
			t.Fatalf("read global settings.json: %v", err)
		}
		var diskSettings struct {
			Providers struct {
				Active string `json:"active"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(rawGlobalSettings, &diskSettings); err != nil {
			t.Fatalf("decode global settings.json: %v", err)
		}
		if diskSettings.Providers.Active != "local-vllm" {
			t.Fatalf("on-disk providers.active = %q, want local-vllm", diskSettings.Providers.Active)
		}
		if err := cli.ProvidersRemoveCustom(ctx, sess.SessionID, "openrouter"); err != nil {
			t.Fatalf("ProvidersRemoveCustom(openrouter): %v", err)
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

		// Removing the live model ("mock-beta") from the curated set must coerce
		// the active model to "mock-alpha" and report CoercedModel.
		curRes, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
			Models:     []string{"mock-alpha"},
		})
		if err != nil {
			t.Fatalf("ProvidersCurate(coerce): %v", err)
		}
		if curRes.CoercedModel != "mock-alpha" || curRes.Status == nil || curRes.Status.Model != "mock-alpha" {
			t.Fatalf("ProvidersCurate(coerce) = %+v, want CoercedModel=mock-alpha", curRes)
		}
		// Restore both models for subsequent subtests.
		if _, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
			SessionID:  sess.SessionID,
			ProviderID: "local-vllm",
			Scope:      "global",
			Models:     []string{"mock-alpha", "mock-beta"},
		}); err != nil {
			t.Fatalf("ProvidersCurate(restore): %v", err)
		}
	})

	t.Run("modes and subagents routing", func(t *testing.T) {
		// Set utility subagent routes in BOTH global and project scopes while
		// Subagents remains nil (no coding/research/reviewer overrides yet).
		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID:  sess.SessionID,
			Target:     "subagents",
			Slot:       "utility",
			ProviderID: "local-vllm",
			Model:      "mock-alpha",
			Scope:      "global",
		}); err != nil {
			t.Fatalf("ModesSet(utility global): %v", err)
		}
		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID:  sess.SessionID,
			Target:     "subagents",
			Slot:       "utility",
			ProviderID: "local-vllm",
			Model:      "mock-beta",
			Scope:      "project",
		}); err != nil {
			t.Fatalf("ModesSet(utility project): %v", err)
		}
		gotUtil, err := cli.ModesGet(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("ModesGet(utility): %v", err)
		}
		foundUtility := false
		for _, sub := range gotUtil.Subagents {
			if sub.Slot == "utility" {
				foundUtility = true
				if sub.GlobalProvider != "local-vllm" || sub.GlobalModel != "mock-alpha" {
					t.Fatalf("utility global route = (%q, %q), want (local-vllm, mock-alpha)", sub.GlobalProvider, sub.GlobalModel)
				}
				if sub.ProjectProvider != "local-vllm" || sub.ProjectModel != "mock-beta" {
					t.Fatalf("utility project route = (%q, %q), want (local-vllm, mock-beta)", sub.ProjectProvider, sub.ProjectModel)
				}
			}
		}
		if !foundUtility {
			t.Fatalf("ModesGet missing utility slot: %+v", gotUtil.Subagents)
		}
		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID: sess.SessionID,
			Target:    "subagents",
			Scope:     "global",
			ResetAll:  true,
		}); err != nil {
			t.Fatalf("ModesSet(resetAll subagents global): %v", err)
		}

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
				Transport: "http",
				URL:       "http://127.0.0.1:9999/mcp",
				Bearer:    "super-secret-bearer",
				Disabled:  true,
			},
		}); err != nil {
			t.Fatalf("MCPSave: %v", err)
		}
		mcpList, err := cli.MCPList(ctx, sess.SessionID)
		if err != nil || len(mcpList.Servers) != 1 || mcpList.Servers[0].Name != "demo-mcp" {
			t.Fatalf("MCPList = %+v, err=%v", mcpList, err)
		}
		if !mcpList.Servers[0].HasBearerToken {
			t.Fatalf("MCPList HasBearerToken = false, want true")
		}
		if mcpList.Servers[0].Form != nil && mcpList.Servers[0].Form.Bearer != "" {
			t.Fatalf("MCPList leaked secret bearer in Form: %q", mcpList.Servers[0].Form.Bearer)
		}

		// Clear stored bearer token via ClearBearerToken without sending a new secret.
		if err := cli.MCPSave(ctx, protocol.MCPSaveParams{
			SessionID:        sess.SessionID,
			OriginalName:     "demo-mcp",
			Scope:            "project",
			ClearBearerToken: true,
			Form: protocol.MCPServerForm{
				Name:      "demo-mcp",
				Transport: "http",
				URL:       "http://127.0.0.1:9999/mcp",
				Disabled:  true,
			},
		}); err != nil {
			t.Fatalf("MCPSave(clearBearerToken): %v", err)
		}
		mcpListAfterClear, err := cli.MCPList(ctx, sess.SessionID)
		if err != nil || len(mcpListAfterClear.Servers) != 1 {
			t.Fatalf("MCPList after clear = %+v, err=%v", mcpListAfterClear, err)
		}
		if mcpListAfterClear.Servers[0].HasBearerToken {
			t.Fatalf("MCPList HasBearerToken after clear = true, want false")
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

	t.Run("session list message count, checkpoints save/resume/delete, and app/checkUpdate", func(t *testing.T) {
		upd, err := cli.AppCheckUpdate(ctx)
		if err != nil {
			t.Fatalf("AppCheckUpdate: %v", err)
		}
		if !upd.UpdateAvailable || upd.CurrentVersion != "v0.29.7" || upd.LatestVersion != "v0.30.0" || upd.ReleaseURL == "" {
			t.Fatalf("AppCheckUpdate = %+v", upd)
		}

		// Run one prompt turn so the session has recorded messages.
		doneCh := make(chan struct{}, 1)
		unsub := cli.SubscribeSession(sess.SessionID, func(ev protocol.Event) {
			if ev.Type == protocol.EventTurnDone {
				select {
				case doneCh <- struct{}{}:
				default:
				}
			}
		})
		defer unsub()
		if _, err := cli.SessionAttach(ctx, sess.SessionID, 0); err != nil {
			t.Fatalf("SessionAttach: %v", err)
		}
		if _, err := cli.Prompt(ctx, sess.SessionID, []protocol.ContentBlock{{
			Type: protocol.ContentText,
			Text: "hello checkpoint test",
		}}); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		select {
		case <-doneCh:
		case <-ctx.Done():
			t.Fatal("timed out waiting for turn_done")
		}

		// Save checkpoint via ops/invoke (/chat save alpha).
		if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
			SessionID: sess.SessionID,
			Path:      []string{"chat", "save"},
			Args:      "alpha",
		}); err != nil {
			t.Fatalf("OpsInvoke(chat save alpha): %v", err)
		}

		listed, err := cli.SessionList(ctx, root, "")
		if err != nil {
			t.Fatalf("SessionList: %v", err)
		}
		foundSess := false
		for _, s := range listed.Sessions {
			if s.SessionID == sess.SessionID {
				foundSess = true
				if s.MessageCount < 2 {
					t.Fatalf("SessionSummary.MessageCount = %d, want >= 2", s.MessageCount)
				}
			}
		}
		if !foundSess {
			t.Fatalf("SessionList missing active session %q: %+v", sess.SessionID, listed.Sessions)
		}
		if len(listed.Checkpoints) != 1 || listed.Checkpoints[0].Tag != "alpha" {
			t.Fatalf("SessionList.Checkpoints = %+v, want [alpha]", listed.Checkpoints)
		}
		if listed.Checkpoints[0].MessageCount < 2 || listed.Checkpoints[0].UpdatedAt == "" || listed.Checkpoints[0].Model == "" {
			t.Fatalf("CheckpointSummary missing metadata: %+v", listed.Checkpoints[0])
		}

		// Clear history, then restore checkpoint via ops/invoke (/chat resume alpha)
		// and verify SessionSnapshot returns the restored transcript!
		if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
			SessionID: sess.SessionID,
			Path:      []string{"clear"},
		}); err != nil {
			t.Fatalf("OpsInvoke(clear): %v", err)
		}
		if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
			SessionID: sess.SessionID,
			Path:      []string{"chat", "resume"},
			Args:      "alpha",
		}); err != nil {
			t.Fatalf("OpsInvoke(chat resume alpha): %v", err)
		}
		snapAfterResume, err := cli.SessionSnapshot(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("SessionSnapshot after checkpoint resume: %v", err)
		}
		if len(snapAfterResume.Transcript) < 2 {
			t.Fatalf("Transcript after checkpoint resume = %+v, want >= 2 entries", snapAfterResume.Transcript)
		}

		// Delete checkpoint via ops/invoke (/chat delete alpha).
		if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
			SessionID: sess.SessionID,
			Path:      []string{"chat", "delete"},
			Args:      "alpha",
		}); err != nil {
			t.Fatalf("OpsInvoke(chat delete alpha): %v", err)
		}
		listedAfterDelete, err := cli.SessionList(ctx, root, "")
		if err != nil {
			t.Fatalf("SessionList after checkpoint delete: %v", err)
		}
		if len(listedAfterDelete.Checkpoints) != 0 {
			t.Fatalf("Checkpoints after delete = %+v, want empty", listedAfterDelete.Checkpoints)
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

func findProviderItem(t *testing.T, cli *client.Client, sessionID, providerID string) protocol.ProviderItem {
	t.Helper()
	list, err := cli.ProvidersList(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("ProvidersList: %v", err)
	}
	for _, p := range list.Providers {
		if p.ID == providerID {
			return p
		}
	}
	t.Fatalf("provider %q not in ProvidersList", providerID)
	return protocol.ProviderItem{}
}

func TestOnboardingPrepareGeminiEnterpriseRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CONFIG", "")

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

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "enterprise-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	prep, err := cli.OnboardingPrepare(ctx, protocol.OnboardingPrepareParams{
		SessionID: sess.SessionID,
		Kind:      "enterprise",
		Project:   "corp-proj-1",
		Location:  "",
		Engine:    "corp-engine-1",
	})
	if err != nil {
		t.Fatalf("OnboardingPrepare(enterprise): %v", err)
	}
	if prep.ProviderID != "gemini-enterprise" {
		t.Fatalf("ProviderID = %q, want gemini-enterprise", prep.ProviderID)
	}

	disc, err := cli.ProvidersDiscover(ctx, sess.SessionID, prep.ProviderID)
	if err != nil {
		t.Fatalf("ProvidersDiscover(gemini-enterprise): %v", err)
	}
	if !reflect.DeepEqual(disc.Models, []string{"default", "gemini-2.5-flash", "gemini-2.5-pro"}) {
		t.Fatalf("ProvidersDiscover(gemini-enterprise) = %v", disc.Models)
	}

	item := findProviderItem(t, cli, sess.SessionID, "gemini-enterprise")
	if item.IsActive {
		t.Fatal("OnboardingPrepare(enterprise) marked gemini-enterprise active before OnboardingComplete")
	}
	if item.GlobalSettings["project"] != "corp-proj-1" ||
		item.GlobalSettings["location"] != "global" ||
		item.GlobalSettings["engine"] != "corp-engine-1" {
		t.Fatalf("GlobalSettings = %v", item.GlobalSettings)
	}
	if item.CredentialStatus != "missing" {
		t.Fatalf("CredentialStatus = %q, want missing", item.CredentialStatus)
	}
}

func TestPhase0SettingsOverhaulProtocolAdditions(t *testing.T) {
	llm := startOverlayMockServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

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

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "phase0-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	root := t.TempDir()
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
	prep, err := cli.OnboardingPrepare(ctx, protocol.OnboardingPrepareParams{
		SessionID: sess.SessionID,
		Kind:      "custom",
		BaseURL:   llm.URL + "/v1",
		APIKey:    "test-secret-key",
	})
	if err != nil {
		t.Fatalf("OnboardingPrepare: %v", err)
	}
	if _, err := cli.OnboardingComplete(ctx, protocol.OnboardingCompleteParams{
		SessionID:  sess.SessionID,
		ProviderID: prep.ProviderID,
		Model:      "mock-alpha",
	}); err != nil {
		t.Fatalf("OnboardingComplete: %v", err)
	}

	t.Run("settings/get exposes GlobalOnly", func(t *testing.T) {
		for _, scope := range []string{"global", "project"} {
			t.Run(scope, func(t *testing.T) {
				got, err := cli.SettingsGet(ctx, scope, root)
				if err != nil {
					t.Fatalf("SettingsGet(%s): %v", scope, err)
				}
				rowsByKey := make(map[string]protocol.SettingValueRow, len(got.Rows))
				for _, r := range got.Rows {
					if r.Key != "" {
						rowsByKey[r.Key] = r
					}
				}
				if !rowsByKey["daemon.tcp.enabled"].GlobalOnly {
					t.Fatalf("daemon.tcp.enabled GlobalOnly = false in %s scope, want true", scope)
				}
				if !rowsByKey["files.hotExit"].GlobalOnly {
					t.Fatalf("files.hotExit GlobalOnly = false in %s scope, want true", scope)
				}
				if rowsByKey["ui.theme"].GlobalOnly {
					t.Fatalf("ui.theme GlobalOnly = true in %s scope, want false", scope)
				}
			})
		}
	})

	t.Run("prompts/list exposes GlobalID and ProjectID and prompts/save validates body before rename", func(t *testing.T) {
		if _, err := cli.PromptsSelect(ctx, protocol.PromptsSelectParams{
			SessionID: sess.SessionID,
			PresetID:  "programmer-lite",
			Scope:     "global",
		}); err != nil {
			t.Fatalf("PromptsSelect(global): %v", err)
		}
		if _, err := cli.PromptsSelect(ctx, protocol.PromptsSelectParams{
			SessionID: sess.SessionID,
			PresetID:  "sysadmin",
			Scope:     "project",
		}); err != nil {
			t.Fatalf("PromptsSelect(project): %v", err)
		}

		listed, err := cli.PromptsList(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("PromptsList: %v", err)
		}
		if listed.GlobalID != "programmer-lite" {
			t.Fatalf("GlobalID = %q, want programmer-lite", listed.GlobalID)
		}
		if listed.ProjectID != "sysadmin" {
			t.Fatalf("ProjectID = %q, want sysadmin", listed.ProjectID)
		}
		if listed.CurrentID != "sysadmin" {
			t.Fatalf("CurrentID = %q, want sysadmin", listed.CurrentID)
		}

		// Create a custom prompt, then attempt rename + invalid body.
		if _, err := cli.PromptsSave(ctx, protocol.PromptsSaveParams{
			SessionID: sess.SessionID,
			Name:      "alpha",
			Body:      "original body",
			Create:    true,
		}); err != nil {
			t.Fatalf("PromptsSave(create): %v", err)
		}

		if _, err := cli.PromptsSave(ctx, protocol.PromptsSaveParams{
			SessionID:  sess.SessionID,
			Name:       "beta",
			RenameFrom: "alpha",
			Body:       "   \t\n  ",
		}); err == nil {
			t.Fatal("PromptsSave(rename+invalid body) succeeded, want error")
		}

		// Original prompt must still exist untouched and target must not exist.
		gotAlpha, err := cli.PromptsGet(ctx, sess.SessionID, "alpha")
		if err != nil {
			t.Fatalf("PromptsGet(alpha) after failed rename+body: %v", err)
		}
		if gotAlpha.Body != "original body" {
			t.Fatalf("alpha body = %q, want %q", gotAlpha.Body, "original body")
		}
		if _, err := cli.PromptsGet(ctx, sess.SessionID, "beta"); err == nil {
			t.Fatal("beta exists after failed rename+body; rename was not prevented")
		}

		// Now rename + update body atomically in one RPC.
		if _, err := cli.PromptsSave(ctx, protocol.PromptsSaveParams{
			SessionID:  sess.SessionID,
			Name:       "beta",
			RenameFrom: "alpha",
			Body:       "updated body",
		}); err != nil {
			t.Fatalf("PromptsSave(rename+valid body): %v", err)
		}
		gotBeta, err := cli.PromptsGet(ctx, sess.SessionID, "beta")
		if err != nil {
			t.Fatalf("PromptsGet(beta): %v", err)
		}
		if gotBeta.Body != "updated body" {
			t.Fatalf("beta body = %q, want %q", gotBeta.Body, "updated body")
		}
		if _, err := cli.PromptsGet(ctx, sess.SessionID, "alpha"); err == nil {
			t.Fatal("alpha still exists after successful rename+body")
		}
	})

	t.Run("modes/set resetAll clears all mode slots in target scope", func(t *testing.T) {
		for _, slot := range []string{"agent", "ask", "debug", "plan"} {
			if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
				SessionID:  sess.SessionID,
				Target:     "modes",
				Slot:       slot,
				ProviderID: prep.ProviderID,
				Model:      "mock-alpha",
				Scope:      "global",
			}); err != nil {
				t.Fatalf("ModesSet(global, %s): %v", slot, err)
			}
		}
		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID:  sess.SessionID,
			Target:     "modes",
			Slot:       "plan",
			ProviderID: prep.ProviderID,
			Model:      "mock-alpha",
			Scope:      "project",
		}); err != nil {
			t.Fatalf("ModesSet(project, plan): %v", err)
		}

		if _, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID: sess.SessionID,
			Target:    "modes",
			Scope:     "global",
			ResetAll:  true,
		}); err != nil {
			t.Fatalf("ModesSet(resetAll global): %v", err)
		}

		got, err := cli.ModesGet(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("ModesGet: %v", err)
		}
		for _, m := range got.Modes {
			if m.GlobalProvider != "" || m.GlobalModel != "" {
				t.Fatalf("mode %q still has global pin (%q, %q) after resetAll", m.Slot, m.GlobalProvider, m.GlobalModel)
			}
			if m.Slot == "plan" && m.ProjectModel != "mock-alpha" {
				t.Fatalf("project pin for plan was unexpectedly cleared: %+v", m)
			}
		}

		// Idempotent second reset when no pins exist.
		res, err := cli.ModesSet(ctx, protocol.ModesSetParams{
			SessionID: sess.SessionID,
			Target:    "modes",
			Scope:     "global",
			ResetAll:  true,
		})
		if err != nil {
			t.Fatalf("second ModesSet(resetAll global): %v", err)
		}
		if !strings.Contains(res.Info, "No mode routing pins") {
			t.Fatalf("Info = %q, want no-pins message", res.Info)
		}
	})

	t.Run("mcp/list surfaces LastError and tools/list surfaces Trust", func(t *testing.T) {
		if err := cli.MCPSave(ctx, protocol.MCPSaveParams{
			SessionID: sess.SessionID,
			Scope:     "global",
			Form: protocol.MCPServerForm{
				Name:      "broken-trusted",
				Transport: "stdio",
				Command:   "/nonexistent-sagittarius-mcp-binary-for-test",
				Trust:     true,
			},
		}); err != nil {
			t.Fatalf("MCPSave: %v", err)
		}

		mcpList, err := cli.MCPList(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("MCPList: %v", err)
		}
		var foundServer *protocol.MCPServerItem
		for i := range mcpList.Servers {
			if mcpList.Servers[i].Name == "broken-trusted" {
				foundServer = &mcpList.Servers[i]
				break
			}
		}
		if foundServer == nil {
			t.Fatalf("broken-trusted not in MCPList: %+v", mcpList.Servers)
		}
		if strings.TrimSpace(foundServer.LastError) == "" {
			t.Fatalf("broken-trusted LastError is empty, want connection error")
		}

		toolsList, err := cli.ToolsList(ctx, sess.SessionID)
		if err != nil {
			t.Fatalf("ToolsList: %v", err)
		}
		var foundGroup *protocol.MCPToolGroup
		for i := range toolsList.Servers {
			if toolsList.Servers[i].Server == "broken-trusted" {
				foundGroup = &toolsList.Servers[i]
				break
			}
		}
		if foundGroup == nil {
			t.Fatalf("broken-trusted not in ToolsList: %+v", toolsList.Servers)
		}
		if !foundGroup.Trust {
			t.Fatalf("broken-trusted Trust = false, want true")
		}
	})
}

func TestProvidersCurateActivatesFirstProvider(t *testing.T) {
	llm := startOverlayMockServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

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

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "curate-first-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	root := t.TempDir()
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	if !sess.NeedsOnboarding {
		t.Fatalf("fresh session expected NeedsOnboarding=true, got %+v", sess)
	}

	// Save a keyless custom provider with no DefaultModel so providers.active
	// remains empty until the user curates models.
	saved, err := cli.ProvidersSaveCustom(ctx, protocol.ProvidersSaveCustomParams{
		SessionID:   sess.SessionID,
		DisplayName: "Local vLLM",
		BaseURL:     llm.URL + "/v1",
		WireFormat:  "openai-chat",
		IsNew:       true,
	})
	if err != nil {
		t.Fatalf("ProvidersSaveCustom: %v", err)
	}
	beforeList, err := cli.ProvidersList(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("ProvidersList(before): %v", err)
	}
	if beforeList.ActiveProviderID != "" {
		t.Fatalf("expected empty ActiveProviderID before curate, got %q", beforeList.ActiveProviderID)
	}

	res, err := cli.ProvidersCurate(ctx, protocol.ProvidersCurateParams{
		SessionID:  sess.SessionID,
		ProviderID: saved.ProviderID,
		Scope:      "global",
		Models:     []string{"mock-alpha", "mock-beta"},
	})
	if err != nil {
		t.Fatalf("ProvidersCurate: %v", err)
	}
	if !res.OK || res.CoercedModel != "mock-alpha" {
		t.Fatalf("ProvidersCurate = %+v, want OK=true CoercedModel=mock-alpha", res)
	}
	if res.Status == nil || res.Status.Provider != saved.ProviderID || res.Status.Model != "mock-alpha" {
		t.Fatalf("ProvidersCurate Status = %+v, want provider=%q model=mock-alpha", res.Status, saved.ProviderID)
	}

	afterList, err := cli.ProvidersList(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("ProvidersList(after): %v", err)
	}
	if afterList.ActiveProviderID != saved.ProviderID {
		t.Fatalf("ActiveProviderID after curate = %q, want %q", afterList.ActiveProviderID, saved.ProviderID)
	}
}
