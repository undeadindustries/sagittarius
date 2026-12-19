package agent

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestProviderDialogDiscoverModelsSurfacesErrors(t *testing.T) {
	t.Run("surfaces HTTP 401 message", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`))
		}))
		t.Cleanup(srv.Close)

		app, _ := scopeTestApp(t)
		if err := app.persistGlobal(func(s *config.Settings) error {
			s.Providers.Custom[scopeTestProvider] = config.CustomProviderDefinition{
				DisplayName: "Compat",
				BaseURL:     srv.URL + "/v1/chat/completions",
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		d := &providerDialogDeps{app: app}
		_, err := d.DiscoverModels(t.Context(), scopeTestProvider)
		if err == nil {
			t.Fatal("expected error for HTTP 401")
		}
		if !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "invalid x-api-key") {
			t.Fatalf("err = %q, want HTTP 401 and invalid x-api-key", err.Error())
		}
	})

	t.Run("hints workspace id when key is not scoped to a workspace", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"This API key is not scoped to a workspace"}}`))
		}))
		t.Cleanup(srv.Close)

		app, _ := scopeTestApp(t)
		if err := app.persistGlobal(func(s *config.Settings) error {
			s.Providers.Custom[scopeTestProvider] = config.CustomProviderDefinition{
				DisplayName: "Compat",
				BaseURL:     srv.URL + "/v1/chat/completions",
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		d := &providerDialogDeps{app: app}
		_, err := d.DiscoverModels(t.Context(), scopeTestProvider)
		if err == nil {
			t.Fatal("expected error for HTTP 400")
		}
		if !strings.Contains(err.Error(), "wrkspc_") {
			t.Fatalf("err = %q, want workspace id hint", err.Error())
		}
	})
}

func TestProviderDialogSetModelRespectsLocalVLLMLimits(t *testing.T) {
	t.Run("prefers discovered max_model_len over 1M static entry", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"Qwen/Qwen4-35B-A3B","max_model_len":32768}]}`))
		}))
		t.Cleanup(srv.Close)

		app, _ := scopeTestApp(t)
		if err := app.persistGlobal(func(s *config.Settings) error {
			s.Providers.Custom["vllm"] = config.CustomProviderDefinition{
				DisplayName: "Local vLLM",
				BaseURL:     srv.URL + "/v1/chat/completions",
				WireFormat:  config.WireFormatOpenAIChat,
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		d := &providerDialogDeps{app: app}
		if err := d.SetModel(t.Context(), "vllm", "Qwen/Qwen4-35B-A3B", config.ScopeGlobal); err != nil {
			t.Fatalf("SetModel: %v", err)
		}
		inst := d.settings().ProviderInstance("vllm")
		mc, ok := config.LookupModelConfig(inst, "Qwen/Qwen4-35B-A3B")
		if !ok || mc.ContextLimit == nil || *mc.ContextLimit != 32_768 {
			t.Fatalf("persisted ContextLimit = %v, want 32768", mc.ContextLimit)
		}
		if err := d.app.persistGlobal(func(s *config.Settings) error {
			s.Providers.Active = "vllm"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if cm := provider.ResolveContextManagement(d.settings(), "Qwen/Qwen4-35B-A3B"); cm.ContextLimit != 32_768 {
			t.Fatalf("ResolveContextManagement ContextLimit = %d, want 32768", cm.ContextLimit)
		}
	})

	t.Run("does not persist 1M static limit when local server omits max_model_len", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"Qwen/Qwen4-35B-A3B"}]}`))
		}))
		t.Cleanup(srv.Close)

		app, _ := scopeTestApp(t)
		if err := app.persistGlobal(func(s *config.Settings) error {
			s.Providers.Custom["vllm"] = config.CustomProviderDefinition{
				DisplayName: "Local vLLM",
				BaseURL:     srv.URL + "/v1/chat/completions",
				WireFormat:  config.WireFormatOpenAIChat,
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		d := &providerDialogDeps{app: app}
		if err := d.SetModel(t.Context(), "vllm", "Qwen/Qwen4-35B-A3B", config.ScopeGlobal); err != nil {
			t.Fatalf("SetModel: %v", err)
		}
		inst := d.settings().ProviderInstance("vllm")
		if mc, ok := config.LookupModelConfig(inst, "Qwen/Qwen4-35B-A3B"); ok && mc.ContextLimit != nil {
			t.Fatalf("expected nil ContextLimit on local endpoint without discovered limit, got %d", *mc.ContextLimit)
		}
	})
}
