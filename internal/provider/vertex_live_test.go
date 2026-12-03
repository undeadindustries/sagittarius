package provider

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	envVertexLive        = "SAGITTARIUS_E2E_VERTEX"
	envVertexLiveModel   = "SAGITTARIUS_E2E_VERTEX_MODEL"
	envVertexLiveSAFile  = "SAGITTARIUS_E2E_VERTEX_SA_FILE"
	defaultVertexLiveMdl = "gemini-3.5-flash"
)

// TestVertexLive runs a connection test, model discovery, and a two-step tool
// round against a real Vertex AI project. It is opt-in because it needs Google
// Cloud credentials and bills the project.
//
//	gcloud auth application-default login
//	SAGITTARIUS_E2E_VERTEX=1 GOOGLE_CLOUD_PROJECT=team-gemini-enterprise \
//	GOOGLE_CLOUD_LOCATION=global go test ./internal/provider -run TestVertexLive -v -count=1
//
// Set SAGITTARIUS_E2E_VERTEX_SA_FILE to also run the flow with a
// service-account key file.
func TestVertexLive(t *testing.T) {
	if os.Getenv(envVertexLive) != "1" {
		t.Skipf("set %s=1 (plus Google Cloud credentials and GOOGLE_CLOUD_PROJECT) to run", envVertexLive)
	}
	model := strings.TrimSpace(os.Getenv(envVertexLiveModel))
	if model == "" {
		model = defaultVertexLiveMdl
	}

	sources := map[string]*VertexEndpoint{"application default credentials": {}}
	if path := strings.TrimSpace(os.Getenv(envVertexLiveSAFile)); path != "" {
		sources["service account file"] = &VertexEndpoint{CredentialsFile: path}
	}

	// Ignore any key stored by the app so each case exercises its own source.
	prev := resolveStoredServiceAccount
	resolveStoredServiceAccount = func(context.Context) ([]byte, error) { return nil, nil }
	t.Cleanup(func() { resolveStoredServiceAccount = prev })

	for name, ep := range sources {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()

			res, err := TestVertexConnection(ctx, ep, model)
			if err != nil {
				t.Fatalf("TestVertexConnection: %v", err)
			}
			t.Log(res.Summary())

			if models, err := DiscoverVertexModels(ctx, ep); err != nil {
				t.Logf("model discovery failed (non-fatal; models can be added by hand): %v", err)
			} else {
				ids := make([]string, 0, len(models))
				for _, m := range models {
					ids = append(ids, m.ID)
				}
				t.Logf("discovered %d Gemini models: %s", len(models), strings.Join(ids, ", "))
			}

			gen, err := newGeminiVertexGenerator(ctx, EndpointConfig{
				ProviderID: "gemini-vertex",
				Model:      model,
				Vertex:     ep,
			})
			if err != nil {
				t.Fatalf("newGeminiVertexGenerator: %v", err)
			}
			tool := ToolDeclaration{
				Name:        "list_directory",
				Description: "List the entries of a directory.",
				Parameters: map[string]any{
					"type":       "object",
					"properties": map[string]any{"path": map[string]any{"type": "string"}},
					"required":   []any{"path"},
				},
			}
			history := []Message{{Role: RoleUser, Parts: []Part{{
				Text: "Call the list_directory tool for the path \".\", then summarize the result in one sentence.",
			}}}}
			parts := mustGenerateModelParts(t, ctx, gen, &GenerateRequest{Model: model, Messages: history, Tools: []ToolDeclaration{tool}})
			call, _ := firstFunctionCallPart(parts)
			if call == nil {
				t.Fatalf("expected a function call, got %#v", parts)
			}
			history = append(history,
				Message{Role: RoleModel, Parts: parts},
				Message{Role: RoleUser, Parts: []Part{{FunctionResponse: &FunctionResponse{
					CallID:   call.FunctionCall.ID,
					Name:     call.FunctionCall.Name,
					Response: map[string]any{"entries": []any{"main.go", "README.md"}},
				}}}},
			)
			if _, err := generateModelParts(ctx, gen, &GenerateRequest{Model: model, Messages: history, Tools: []ToolDeclaration{tool}}); err != nil {
				t.Fatalf("tool round follow-up failed: %v", err)
			}
		})
	}
}
