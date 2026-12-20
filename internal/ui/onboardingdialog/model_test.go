package onboardingdialog

import (
	"context"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
)

type fakeDeps struct {
	preparedID         string
	presetID           string
	vertexKey          string
	vertexProject      string
	enterpriseProject  string
	enterpriseLocation string
	enterpriseEngine   string
	models             []string
	complete           struct {
		providerID string
		model      string
	}
}

func (f *fakeDeps) PrepareGemini(_ context.Context, _ string) (string, error) {
	f.preparedID = "gemini-apikey"
	return f.preparedID, nil
}

func (f *fakeDeps) PrepareVertex(_ context.Context, key, project string) (string, error) {
	f.vertexKey, f.vertexProject = key, project
	f.preparedID = string(config.BuiltInGeminiVertex)
	return f.preparedID, nil
}

func (f *fakeDeps) PrepareGeminiEnterprise(_ context.Context, project, location, engine string) (string, error) {
	f.enterpriseProject = project
	f.enterpriseLocation = location
	f.enterpriseEngine = engine
	f.preparedID = string(config.BuiltInGeminiEnterprise)
	return f.preparedID, nil
}

func (f *fakeDeps) PreparePreset(_ context.Context, presetID, _ string) (string, error) {
	f.presetID = presetID
	f.preparedID = presetID
	return f.preparedID, nil
}

func (f *fakeDeps) PrepareCustom(_ context.Context, _, _ string) (string, error) {
	f.preparedID = "local-vllm"
	return f.preparedID, nil
}

func (f *fakeDeps) DiscoverModels(_ context.Context, _ string) ([]string, error) {
	return f.models, nil
}

func (f *fakeDeps) CompleteSetup(_ context.Context, providerID, model string) error {
	f.complete.providerID = providerID
	f.complete.model = model
	return nil
}

func TestChooseGeminiOpensAPIKeyScreen(t *testing.T) {
	t.Parallel()
	m := New(context.Background(), &fakeDeps{})
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if next.screen != screenAPIKey {
		t.Fatalf("screen = %v, want screenAPIKey", next.screen)
	}
}

func TestSubmitAPIKeyDiscoversModels(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{models: []string{"gemini-2.5-flash", "gemini-2.5-pro"}}
	m := New(context.Background(), deps)
	m.screen = screenAPIKey
	m.choice = onboardChoice{kind: choiceKindGemini}
	m.input.SetValue("secret-key")

	next, prepCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if prepCmd == nil {
		t.Fatal("expected async prepare command")
	}
	next, cmd := next.Update(prepCmd())
	if cmd == nil {
		t.Fatal("expected discover command")
	}
	if next.screen != screenModels || !next.loading {
		t.Fatalf("screen=%v loading=%v, want models+loading", next.screen, next.loading)
	}

	msg := cmd()
	loaded, ok := msg.(modelsLoadedMsg)
	if !ok {
		t.Fatalf("cmd returned %T, want modelsLoadedMsg", msg)
	}
	done := next.handleModelsLoaded(loaded)
	if done.loading || len(done.models) != 2 {
		t.Fatalf("after load: loading=%v models=%v", done.loading, done.models)
	}
}

// TestChooseListIncludesPresets verifies the connect-method list offers Gemini,
// Vertex AI (pay-as-you-go), Gemini Enterprise (Standard / Plus license),
// every preset, and the custom flow.
func TestChooseListIncludesPresets(t *testing.T) {
	t.Parallel()
	m := New(context.Background(), &fakeDeps{})
	if len(m.choices) != len(config.ProviderPresets)+4 {
		t.Fatalf("choices = %d, want %d (gemini + vertex + enterprise + presets + custom)", len(m.choices), len(config.ProviderPresets)+4)
	}
	if m.choices[0].kind != choiceKindGemini {
		t.Fatal("first choice should be Gemini")
	}
	if m.choices[1].kind != choiceKindVertex || m.choices[1].label != "Google Cloud Vertex AI (pay-as-you-go)" {
		t.Fatalf("second choice = %+v, want Vertex AI pay-as-you-go", m.choices[1])
	}
	if m.choices[2].kind != choiceKindEnterprise || m.choices[2].label != "Google Gemini Enterprise (Standard / Plus license)" {
		t.Fatalf("third choice = %+v, want Gemini Enterprise Standard / Plus license", m.choices[2])
	}
	if last := m.choices[len(m.choices)-1]; last.kind != choiceKindCustom {
		t.Fatal("last choice should be Custom")
	}
}

// TestSelectPresetPreparesByID verifies choosing a preset routes the API key to
// PreparePreset with the preset id and begins discovery.
func TestSelectPresetPreparesByID(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{models: []string{"m1"}}
	m := New(context.Background(), deps)

	// Locate the openrouter preset row.
	idx := -1
	for i, c := range m.choices {
		if c.kind == choiceKindPreset && c.presetID == "openrouter" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("openrouter preset missing from choices")
	}
	m.cursor = idx
	m, _ = m.activate() // choose → API key screen
	if m.screen != screenAPIKey {
		t.Fatalf("screen = %v, want screenAPIKey", m.screen)
	}
	m.input.SetValue("sk-test")
	next, prepCmd := m.activate()
	if prepCmd == nil {
		t.Fatal("expected async prepare command after preset key")
	}
	if deps.presetID != "" {
		t.Fatalf("PreparePreset ran synchronously in Update (%q)", deps.presetID)
	}
	next, cmd := next.Update(prepCmd())
	if cmd == nil {
		t.Fatal("expected discover command after preset key")
	}
	if deps.presetID != "openrouter" {
		t.Fatalf("PreparePreset id = %q, want openrouter", deps.presetID)
	}
	if next.targetID != "openrouter" {
		t.Fatalf("targetID = %q, want openrouter", next.targetID)
	}
}

// TestVertexOnboardingKeyThenProject verifies the Vertex flow collects an
// optional key and a project, then hands both to PrepareVertex and discovers.
func TestVertexOnboardingKeyThenProject(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, key, project string
	}{
		{name: "pasted key and explicit project", key: `{"type":"service_account"}`, project: "team-gemini-enterprise"},
		{name: "gcloud login, project from environment", key: "", project: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := &fakeDeps{models: []string{"gemini-2.5-pro"}}
			m := New(context.Background(), deps)
			m.cursor = 1
			m, _ = m.activate()
			if m.screen != screenVertexKey {
				t.Fatalf("screen = %v, want Vertex key step", m.screen)
			}
			m.input.SetValue(tc.key)
			m, _ = m.activate()
			if m.screen != screenVertexProject {
				t.Fatalf("screen = %v, want project step", m.screen)
			}
			m.input.SetValue(tc.project)
			next, prepCmd := m.activate()
			if prepCmd == nil {
				t.Fatal("expected async PrepareVertex cmd")
			}
			next, cmd := next.Update(prepCmd())
			if cmd == nil || next.screen != screenModels {
				t.Fatalf("screen = %v cmd nil = %v, want discovery", next.screen, cmd == nil)
			}
			if deps.vertexKey != tc.key || deps.vertexProject != tc.project {
				t.Fatalf("PrepareVertex(%q, %q), want (%q, %q)", deps.vertexKey, deps.vertexProject, tc.key, tc.project)
			}
			if next.vertexKey != "" {
				t.Fatal("pasted key kept in dialog state after setup")
			}
		})
	}
}

func TestGeminiEnterpriseOnboardingFlow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		project      string
		location     string
		wantLocation string
		engine       string
	}{
		{
			name:         "default location global",
			project:      "corp-proj",
			location:     "",
			wantLocation: "global",
			engine:       "corp-app-1",
		},
		{
			name:         "explicit location us",
			project:      "123456789012",
			location:     "us",
			wantLocation: "us",
			engine:       "agentspace-us",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := &fakeDeps{models: []string{"default", "gemini-2.5-flash", "gemini-2.5-pro"}}
			m := New(context.Background(), deps)
			m.cursor = 2
			m, _ = m.activate()
			if m.screen != screenEnterpriseProject {
				t.Fatalf("screen = %v, want screenEnterpriseProject", m.screen)
			}

			// Blank project is rejected.
			m.input.SetValue("   ")
			m, _ = m.activate()
			if m.errMsg == "" || m.screen != screenEnterpriseProject {
				t.Fatalf("blank project accepted: screen=%v err=%q", m.screen, m.errMsg)
			}

			m.input.SetValue(tc.project)
			m, _ = m.activate()
			if m.screen != screenEnterpriseLocation {
				t.Fatalf("screen = %v, want screenEnterpriseLocation", m.screen)
			}
			if m.input.Value() != "global" {
				t.Fatalf("location prefill = %q, want global", m.input.Value())
			}

			m.input.SetValue(tc.location)
			m, _ = m.activate()
			if m.screen != screenEnterpriseEngine {
				t.Fatalf("screen = %v, want screenEnterpriseEngine", m.screen)
			}

			// Esc returns to Location and preserves value, then forward again.
			m = m.back()
			if m.screen != screenEnterpriseLocation || m.input.Value() != tc.wantLocation {
				t.Fatalf("back from engine: screen=%v val=%q", m.screen, m.input.Value())
			}
			m, _ = m.activate()

			// Blank engine is rejected.
			m.input.SetValue("")
			m, _ = m.activate()
			if m.errMsg == "" || m.screen != screenEnterpriseEngine {
				t.Fatalf("blank engine accepted: screen=%v err=%q", m.screen, m.errMsg)
			}

			m.input.SetValue(tc.engine)
			next, prepCmd := m.activate()
			if prepCmd == nil {
				t.Fatal("expected async PrepareGeminiEnterprise cmd")
			}
			next, cmd := next.Update(prepCmd())
			if cmd == nil || next.screen != screenModels {
				t.Fatalf("screen=%v cmd nil=%v, want discovery", next.screen, cmd == nil)
			}
			if deps.enterpriseProject != tc.project || deps.enterpriseLocation != tc.wantLocation || deps.enterpriseEngine != tc.engine {
				t.Fatalf("PrepareGeminiEnterprise(%q, %q, %q), want (%q, %q, %q)",
					deps.enterpriseProject, deps.enterpriseLocation, deps.enterpriseEngine,
					tc.project, tc.wantLocation, tc.engine)
			}
		})
	}
}

func TestSelectModelCompletesSetup(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{models: []string{"gpt-4o-mini"}}
	m := New(context.Background(), deps)
	m.screen = screenModels
	m.targetID = OpenRouterProviderID
	m.models = deps.models
	m.loading = false

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected async CompleteSetup cmd")
	}
	next, _ = next.Update(cmd())
	if !next.Done() {
		t.Fatal("expected dialog done after model selection")
	}
	if deps.complete.providerID != OpenRouterProviderID || deps.complete.model != "gpt-4o-mini" {
		t.Fatalf("CompleteSetup = %+v", deps.complete)
	}
}
