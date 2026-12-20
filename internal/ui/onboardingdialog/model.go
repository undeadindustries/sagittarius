// Package onboardingdialog implements the first-run provider setup overlay for
// the Bubble Tea TUI. It guides the user through choosing an endpoint (Gemini,
// one of the built-in provider presets, or a custom OpenAI-compatible base
// URL), entering credentials, and picking a starting model from a live
// discovery list.
package onboardingdialog

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/ui/overlay"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

type screen int

const (
	screenChoose screen = iota
	screenAPIKey
	screenCustomURL
	screenCustomKey
	screenModels
	screenManualModel
	screenVertexKey
	screenVertexProject
	screenEnterpriseProject
	screenEnterpriseLocation
	screenEnterpriseEngine
)

type choiceKind int

const (
	choiceKindGemini choiceKind = iota
	choiceKindPreset
	choiceKindCustom
	choiceKindVertex
	choiceKindEnterprise
)

// onboardChoice is one row on the connect-method screen: Gemini (native), a
// provider preset, or the custom base-URL flow.
type onboardChoice struct {
	kind     choiceKind
	presetID string
	label    string
	note     string
	// defaultModel lets the model step offer a sensible default when discovery
	// returns nothing (e.g. non-/v1 endpoints like z.ai).
	defaultModel string
}

// buildChoices assembles the ordered connect-method list: Gemini, Vertex AI,
// Gemini Enterprise, every provider preset, then the custom (blank) flow.
func buildChoices() []onboardChoice {
	choices := make([]onboardChoice, 0, len(config.ProviderPresets)+4)
	choices = append(choices,
		onboardChoice{
			kind:  choiceKindGemini,
			label: "Gemini — Google AI API key",
		},
		onboardChoice{
			kind:         choiceKindVertex,
			label:        "Google Cloud Vertex AI (pay-as-you-go)",
			defaultModel: config.BuiltInProviders[config.BuiltInGeminiVertex].DefaultModel,
		},
		onboardChoice{
			kind:         choiceKindEnterprise,
			label:        "Google Gemini Enterprise (Standard / Plus license)",
			defaultModel: config.BuiltInProviders[config.BuiltInGeminiEnterprise].DefaultModel,
		},
	)
	for _, p := range config.ProviderPresets {
		choices = append(choices, onboardChoice{
			kind:         choiceKindPreset,
			presetID:     p.ID,
			label:        fmt.Sprintf("%s — %s", p.DisplayName, string(p.WireFormat)),
			note:         p.Note,
			defaultModel: p.DefaultModel,
		})
	}
	choices = append(choices, onboardChoice{
		kind:  choiceKindCustom,
		label: "Custom — OpenAI-compatible endpoint (base URL + key)",
	})
	return choices
}

// modelsLoadedMsg is delivered when async DiscoverModels completes.
type modelsLoadedMsg struct {
	id     string
	models []string
	err    error
}

// Model is the first-run onboarding overlay.
type Model struct {
	deps Deps
	ctx  context.Context
	th   theme.Theme

	width  int
	height int

	screen screen
	done   bool
	status string

	errMsg string
	info   string

	choices   []onboardChoice
	choice    onboardChoice
	cursor    int
	targetID  string
	customURL string
	// vertexKey holds the pasted service-account JSON between the key and
	// project steps; it is cleared once handed to PrepareVertex.
	vertexKey string
	// enterpriseProject, enterpriseLocation, and enterpriseEngine hold inputs
	// across the 3-step Gemini Enterprise setup flow.
	enterpriseProject  string
	enterpriseLocation string
	enterpriseEngine   string
	// defaultModel carries the chosen preset's default so the model step can
	// offer it when discovery returns nothing.
	defaultModel string
	loading      bool
	saving       bool
	models       []string
	modelsErr    string
	listOffset   int

	input textinput.Model
}

type prepareDoneMsg struct {
	id             string
	clearVertexKey bool
	err            error
}

type completeSetupDoneMsg struct {
	targetID string
	model    string
	err      error
}

// New constructs the onboarding dialog at the provider-choice screen.
func New(ctx context.Context, deps Deps) Model {
	ti := textinput.New()
	ti.CharLimit = 8192
	ti.Prompt = "> "
	overlay.StyleTextInput(&ti, theme.Default())
	return Model{
		deps:    deps,
		ctx:     ctx,
		th:      theme.Default(),
		screen:  screenChoose,
		choices: buildChoices(),
		input:   ti,
	}
}

func (m Model) Done() bool     { return m.done }
func (m Model) Status() string { return m.status }

func (m Model) SetSize(w, h int) Model {
	m.width = w
	m.height = h
	m.syncInputWidth()
	m.ensureListVisible()
	return m
}

func (m Model) SetTheme(th theme.Theme) Model {
	m.th = th
	overlay.StyleTextInput(&m.input, th)
	return m
}

func (m *Model) syncInputWidth() {
	if m.width <= 0 {
		return
	}
	w := m.contentWidth() - 2
	if w < 1 {
		w = 1
	}
	m.input.Width = w
}

func (m Model) contentWidth() int {
	w := m.width - 4
	if w < 20 {
		return 20
	}
	return w
}

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case prepareDoneMsg:
		m.saving = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.info = ""
			return m, nil
		}
		if msg.clearVertexKey {
			m.vertexKey = ""
		}
		return m.beginDiscover(msg.id)
	case completeSetupDoneMsg:
		m.saving = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.info = ""
			return m, nil
		}
		m.status = fmt.Sprintf("Connected to %s with model %s.", msg.targetID, msg.model)
		m.done = true
		return m, nil
	case modelsLoadedMsg:
		return m.handleModelsLoaded(msg), nil
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m Model) handleModelsLoaded(msg modelsLoadedMsg) Model {
	if msg.id != m.targetID {
		return m
	}
	m.loading = false
	if msg.err != nil {
		m.modelsErr = msg.err.Error()
		m.models = nil
	} else {
		m.modelsErr = ""
		m.models = msg.models
	}
	// When discovery returns nothing (empty list or error), fall back to the
	// chosen preset's default model so non-/v1 endpoints (e.g. z.ai) are still
	// usable; the user can also press 'm' to type a model name.
	if len(m.models) == 0 && m.defaultModel != "" {
		m.models = []string{m.defaultModel}
		m.modelsErr = ""
	}
	m.cursor = 0
	m.listOffset = 0
	return m
}

func (m Model) handleKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "up", "k":
		return m.moveCursor(-1), nil
	case "down", "j":
		return m.moveCursor(1), nil
	case "esc":
		return m.back(), nil
	case "m":
		if m.screen == screenModels && !m.loading {
			return m.enterManualModel(), nil
		}
	case "enter":
		return m.activate()
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// enterManualModel opens a text field to type a model name when discovery does
// not surface the model the user wants (or returns nothing).
func (m Model) enterManualModel() Model {
	m.screen = screenManualModel
	m.input = freshInput(m.th, "model name (e.g. gpt-4o-mini)")
	m.errMsg = ""
	m.info = "Type the exact model id to use with this endpoint."
	m.syncInputWidth()
	return m
}

func (m Model) moveCursor(delta int) Model {
	switch m.screen {
	case screenChoose:
		n := len(m.choices)
		if n == 0 {
			return m
		}
		m.cursor = (m.cursor + delta%n + n) % n
		m.ensureListVisible()
	case screenModels:
		if len(m.models) == 0 {
			return m
		}
		m.cursor = (m.cursor + delta%len(m.models) + len(m.models)) % len(m.models)
		m.ensureListVisible()
	}
	return m
}

func (m Model) back() Model {
	switch m.screen {
	case screenAPIKey, screenCustomURL, screenVertexKey, screenEnterpriseProject:
		m.screen = screenChoose
		m.errMsg = ""
		m.vertexKey = ""
		m.input.Blur()
	case screenVertexProject:
		m.screen = screenVertexKey
		m.errMsg = ""
		m.input = freshSecretInput(m.th)
		m.info = vertexKeyInfo
		m.syncInputWidth()
	case screenEnterpriseLocation:
		m.screen = screenEnterpriseProject
		m.errMsg = ""
		m.input = freshInput(m.th, "project id (e.g. my-enterprise-project)")
		m.input.SetValue(m.enterpriseProject)
		m.info = enterpriseProjectInfo
		m.syncInputWidth()
	case screenEnterpriseEngine:
		m.screen = screenEnterpriseLocation
		m.errMsg = ""
		m.input = freshInput(m.th, "location (default: global)")
		loc := m.enterpriseLocation
		if loc == "" {
			loc = config.EnterpriseDefaultLocation
		}
		m.input.SetValue(loc)
		m.info = enterpriseLocationInfo
		m.syncInputWidth()
	case screenCustomKey:
		m.screen = screenCustomURL
		m.errMsg = ""
		m.input = freshInput(m.th, "base URL (e.g. http://127.0.0.1:8000/v1/chat/completions)")
		m.input.SetValue(m.customURL)
		m.syncInputWidth()
	case screenModels:
		m.screen = screenChoose
		m.models = nil
		m.loading = false
		m.errMsg = ""
	case screenManualModel:
		m.screen = screenModels
		m.errMsg = ""
		m.input.Blur()
	}
	return m
}

func (m Model) activate() (Model, tea.Cmd) {
	switch m.screen {
	case screenChoose:
		if m.cursor < 0 || m.cursor >= len(m.choices) {
			return m, nil
		}
		m.choice = m.choices[m.cursor]
		m.defaultModel = m.choice.defaultModel
		m.errMsg = ""
		switch m.choice.kind {
		case choiceKindGemini:
			m.screen = screenAPIKey
			m.input = freshSecretInput(m.th)
			m.info = "Paste your Gemini API key (from Google AI Studio)."
		case choiceKindVertex:
			m.screen = screenVertexKey
			m.input = freshSecretInput(m.th)
			m.info = vertexKeyInfo
		case choiceKindEnterprise:
			m.screen = screenEnterpriseProject
			m.input = freshInput(m.th, "project id (e.g. my-enterprise-project)")
			m.input.SetValue(m.enterpriseProject)
			m.info = enterpriseProjectInfo
		case choiceKindPreset:
			m.screen = screenAPIKey
			m.input = freshSecretInput(m.th)
			m.info = m.presetKeyInfo()
		case choiceKindCustom:
			m.screen = screenCustomURL
			m.input = freshInput(m.th, "base URL (e.g. http://127.0.0.1:8000/v1/chat/completions)")
			m.info = "Enter the chat-completions URL for your OpenAI-compatible server."
		}
		m.syncInputWidth()
		return m, nil
	case screenAPIKey:
		return m.submitAPIKey()
	case screenCustomURL:
		url := strings.TrimSpace(m.input.Value())
		if url == "" {
			m.errMsg = "Base URL is required."
			return m, nil
		}
		m.customURL = url
		m.screen = screenCustomKey
		m.input = freshSecretInput(m.th)
		m.info = "Paste the bearer token or API key for this endpoint."
		m.errMsg = ""
		m.syncInputWidth()
		return m, nil
	case screenCustomKey:
		return m.submitCustomKey()
	case screenVertexKey:
		m.vertexKey = strings.TrimSpace(m.input.Value())
		m.screen = screenVertexProject
		m.input = freshInput(m.th, "project id (e.g. my-gcp-project)")
		m.info = "Google Cloud project to bill. Leave blank to use the key's project or GOOGLE_CLOUD_PROJECT."
		m.errMsg = ""
		m.syncInputWidth()
		return m, nil
	case screenVertexProject:
		if m.saving {
			return m, nil
		}
		m.saving = true
		m.errMsg = ""
		m.info = "Saving provider configuration…"
		ctx, deps, vKey, proj := m.ctx, m.deps, m.vertexKey, strings.TrimSpace(m.input.Value())
		return m, func() tea.Msg {
			id, err := deps.PrepareVertex(ctx, vKey, proj)
			return prepareDoneMsg{id: id, clearVertexKey: true, err: err}
		}
	case screenEnterpriseProject:
		proj := strings.TrimSpace(m.input.Value())
		if proj == "" {
			m.errMsg = "Project ID is required."
			return m, nil
		}
		m.enterpriseProject = proj
		m.screen = screenEnterpriseLocation
		m.input = freshInput(m.th, "location (default: global)")
		loc := m.enterpriseLocation
		if loc == "" {
			loc = config.EnterpriseDefaultLocation
		}
		m.input.SetValue(loc)
		m.info = enterpriseLocationInfo
		m.errMsg = ""
		m.syncInputWidth()
		return m, nil
	case screenEnterpriseLocation:
		loc := strings.TrimSpace(m.input.Value())
		if loc == "" {
			loc = config.EnterpriseDefaultLocation
		}
		m.enterpriseLocation = loc
		m.screen = screenEnterpriseEngine
		m.input = freshInput(m.th, "app / engine id (e.g. my-enterprise-app)")
		m.input.SetValue(m.enterpriseEngine)
		m.info = enterpriseEngineInfo
		m.errMsg = ""
		m.syncInputWidth()
		return m, nil
	case screenEnterpriseEngine:
		if m.saving {
			return m, nil
		}
		eng := strings.TrimSpace(m.input.Value())
		if eng == "" {
			m.errMsg = "App / Engine ID is required."
			return m, nil
		}
		m.enterpriseEngine = eng
		m.saving = true
		m.errMsg = ""
		m.info = "Saving provider configuration…"
		ctx, deps, proj, loc := m.ctx, m.deps, m.enterpriseProject, m.enterpriseLocation
		return m, func() tea.Msg {
			id, err := deps.PrepareGeminiEnterprise(ctx, proj, loc, eng)
			return prepareDoneMsg{id: id, err: err}
		}
	case screenModels:
		return m.selectModel()
	case screenManualModel:
		return m.submitManualModel()
	}
	return m, nil
}

func (m Model) submitManualModel() (Model, tea.Cmd) {
	if m.saving {
		return m, nil
	}
	name := strings.TrimSpace(m.input.Value())
	if name == "" {
		m.errMsg = "Model name is required."
		return m, nil
	}
	m.saving = true
	m.errMsg = ""
	m.info = "Completing setup…"
	ctx, deps, targetID := m.ctx, m.deps, m.targetID
	return m, func() tea.Msg {
		err := deps.CompleteSetup(ctx, targetID, name)
		return completeSetupDoneMsg{targetID: targetID, model: name, err: err}
	}
}

// vertexKeyInfo explains the Vertex AI sign-in choices on the key step.
const vertexKeyInfo = "Paste a service account key (JSON) with the Vertex AI User role, " +
	"or leave blank and press Enter to use gcloud auth application-default login."

const (
	enterpriseProjectInfo  = "Google Cloud project hosting your Gemini Enterprise app. Sign in as a licensed user with gcloud auth application-default login."
	enterpriseLocationInfo = "Discovery Engine multi-region (global, us, or eu). Press Enter to accept global."
	enterpriseEngineInfo   = "App / Engine ID from Google Cloud Console -> Gemini Enterprise -> Apps."
)

// presetKeyInfo builds the API-key prompt for the chosen preset, appending its
// caveat note when present.
func (m Model) presetKeyInfo() string {
	name := m.choice.label
	if p, ok := config.LookupProviderPreset(m.choice.presetID); ok {
		name = p.DisplayName
	}
	info := fmt.Sprintf("Paste your %s API key.", name)
	if m.choice.note != "" {
		info += " Note: " + m.choice.note
	}
	return info
}

func (m Model) submitAPIKey() (Model, tea.Cmd) {
	if m.saving {
		return m, nil
	}
	key := strings.TrimSpace(m.input.Value())
	kind, presetID := m.choice.kind, m.choice.presetID
	if kind != choiceKindGemini && kind != choiceKindPreset {
		m.errMsg = "unexpected provider choice"
		return m, nil
	}
	m.saving = true
	m.errMsg = ""
	m.info = "Saving provider configuration…"
	ctx, deps := m.ctx, m.deps
	return m, func() tea.Msg {
		var id string
		var err error
		if kind == choiceKindGemini {
			id, err = deps.PrepareGemini(ctx, key)
		} else {
			id, err = deps.PreparePreset(ctx, presetID, key)
		}
		return prepareDoneMsg{id: id, err: err}
	}
}

func (m Model) submitCustomKey() (Model, tea.Cmd) {
	if m.saving {
		return m, nil
	}
	key := strings.TrimSpace(m.input.Value())
	m.saving = true
	m.errMsg = ""
	m.info = "Saving provider configuration…"
	ctx, deps, rawURL := m.ctx, m.deps, m.customURL
	return m, func() tea.Msg {
		id, err := deps.PrepareCustom(ctx, rawURL, key)
		return prepareDoneMsg{id: id, err: err}
	}
}

func (m Model) beginDiscover(id string) (Model, tea.Cmd) {
	m.targetID = id
	m.screen = screenModels
	m.loading = true
	m.models = nil
	m.modelsErr = ""
	m.cursor = 0
	m.listOffset = 0
	m.input.Blur()
	m.errMsg = ""
	m.info = "Discovering models from your endpoint…"
	return m, discoverCmd(m.ctx, m.deps, id)
}

func (m Model) selectModel() (Model, tea.Cmd) {
	if m.loading || m.saving || len(m.models) == 0 {
		return m, nil
	}
	if m.cursor < 0 || m.cursor >= len(m.models) {
		return m, nil
	}
	model := m.models[m.cursor]
	m.saving = true
	m.errMsg = ""
	m.info = "Completing setup…"
	ctx, deps, targetID := m.ctx, m.deps, m.targetID
	return m, func() tea.Msg {
		err := deps.CompleteSetup(ctx, targetID, model)
		return completeSetupDoneMsg{targetID: targetID, model: model, err: err}
	}
}

func discoverCmd(ctx context.Context, deps Deps, id string) tea.Cmd {
	return func() tea.Msg {
		models, err := deps.DiscoverModels(ctx, id)
		return modelsLoadedMsg{id: id, models: models, err: err}
	}
}

func freshInput(th theme.Theme, placeholder string) textinput.Model {
	ti := textinput.New()
	ti.Placeholder = placeholder
	ti.CharLimit = 8192
	ti.Prompt = "> "
	overlay.StyleTextInput(&ti, th)
	ti.Focus()
	return ti
}

func freshSecretInput(th theme.Theme) textinput.Model {
	ti := freshInput(th, "API key")
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = '•'
	return ti
}

func (m *Model) ensureListVisible() {
	var n int
	switch m.screen {
	case screenChoose:
		n = len(m.choices)
	case screenModels:
		n = len(m.models)
	default:
		return
	}
	if n == 0 {
		return
	}
	visible := m.visibleListRows()
	if m.cursor < m.listOffset {
		m.listOffset = m.cursor
	}
	if m.cursor >= m.listOffset+visible {
		m.listOffset = m.cursor - visible + 1
	}
}

func (m Model) visibleListRows() int {
	if m.height <= 0 {
		return 12
	}
	rows := m.height - 12
	if rows < 4 {
		return 4
	}
	return rows
}
