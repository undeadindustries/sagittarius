package providersdialog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

type fakeDeps struct {
	providers []ProviderEntry
	active    string

	switched     string
	added        string
	removed      string
	setModel     map[string]string
	applied      []string
	updatedDefn  []string
	keys         map[string]string
	models       []string
	discoverErr  error
	settingsByID map[string]map[string]string
	effective    map[string]map[string]string
	activeModels map[string][]string
	currentModel map[string]string
	presetID     map[string]string
	appliedPwith []string // "id:presetID" for ApplySystemPromptPreset
	cleared      []string // "id.key" for ClearSetting
	resetIDs     []string // ids passed to ResetSettings
	// project enables the scope switch; projectByID holds values set in the
	// project file; scopes records the scope of every preference write.
	project     bool
	projectByID map[string]map[string]string
	scopes      []config.SettingScope
	testErr     error
}

func newFakeDeps() *fakeDeps {
	return &fakeDeps{
		providers: []ProviderEntry{
			{ID: "gemini-apikey", DisplayID: "gemini", DisplayName: "Gemini", WireFormat: config.WireFormatGemini, IsActive: true},
			{ID: "openai", DisplayID: "openai", DisplayName: "OpenAI", WireFormat: config.WireFormatOpenAIChat},
			{ID: "my-vllm", DisplayID: "my-vllm", DisplayName: "Local", WireFormat: config.WireFormatOpenAIChat, IsCustom: true},
		},
		active:   "gemini-apikey",
		setModel: map[string]string{},
		keys:     map[string]string{},
	}
}

func (f *fakeDeps) ListProviders() []ProviderEntry { return f.providers }
func (f *fakeDeps) ActiveProviderID() string       { return f.active }
func (f *fakeDeps) ProjectAvailable() bool         { return f.project }
func (f *fakeDeps) SwitchProvider(_ context.Context, id string, scope config.SettingScope) error {
	f.scopes = append(f.scopes, scope)
	f.switched = id
	f.active = id
	return nil
}
func (f *fakeDeps) SetAPIKey(_ context.Context, id, key string) error {
	f.keys[id] = key
	return nil
}
func (f *fakeDeps) AddCustomProvider(_ context.Context, id string, _ config.CustomProviderDefinition, _ string) error {
	f.added = id
	return nil
}
func (f *fakeDeps) RemoveCustomProvider(_ context.Context, id string) error {
	f.removed = id
	return nil
}
func (f *fakeDeps) DiscoverModels(_ context.Context, _ string) ([]string, error) {
	return f.models, f.discoverErr
}
func (f *fakeDeps) SetModel(_ context.Context, id, model string, scope config.SettingScope) error {
	f.scopes = append(f.scopes, scope)
	f.setModel[id] = model
	return nil
}
func (f *fakeDeps) CurrentModel(id string) string {
	if f.currentModel == nil {
		return ""
	}
	return f.currentModel[id]
}
func (f *fakeDeps) ApplySetting(_ context.Context, id, key, value string, scope config.SettingScope) error {
	f.scopes = append(f.scopes, scope)
	f.applied = append(f.applied, id+"."+key+"="+value)
	return nil
}
func (f *fakeDeps) UpdateCustomDefinition(_ context.Context, id, field, value string) error {
	f.updatedDefn = append(f.updatedDefn, id+"."+field+"="+value)
	return nil
}
func (f *fakeDeps) ProviderSettings(id string, scope config.SettingScope) map[string]string {
	if scope == config.ScopeProject {
		if f.projectByID != nil {
			return f.projectByID[id]
		}
		return map[string]string{}
	}
	if f.settingsByID != nil {
		return f.settingsByID[id]
	}
	return map[string]string{}
}
func (f *fakeDeps) ValidSettingKeys(id string) []string {
	if id == vertexProviderID || id == enterpriseProviderID {
		return config.ValidSettingKeysForProvider(id, nil)
	}
	for _, p := range f.providers {
		if p.ID == id {
			return config.ValidSettingKeys(p.WireFormat)
		}
	}
	return nil
}
func (f *fakeDeps) ActiveModels(id string) []string       { return f.activeModels[id] }
func (f *fakeDeps) GlobalActiveModels(id string) []string { return f.activeModels[id] }
func (f *fakeDeps) ProjectActiveModels(string) []string   { return nil }
func (f *fakeDeps) SetActiveModels(_ context.Context, id string, models []string, scope config.SettingScope) error {
	f.scopes = append(f.scopes, scope)
	if f.activeModels == nil {
		f.activeModels = map[string][]string{}
	}
	f.activeModels[id] = models
	return nil
}
func (f *fakeDeps) EffectiveProviderSettings(id string) map[string]string {
	if f.effective != nil {
		return f.effective[id]
	}
	return map[string]string{}
}
func (f *fakeDeps) SystemPromptPresetID(id string) string {
	if f.presetID != nil {
		return f.presetID[id]
	}
	return ""
}
func (f *fakeDeps) ApplySystemPromptPreset(_ context.Context, id, presetID string, scope config.SettingScope) (string, error) {
	f.scopes = append(f.scopes, scope)
	f.appliedPwith = append(f.appliedPwith, id+":"+presetID)
	if f.presetID == nil {
		f.presetID = map[string]string{}
	}
	f.presetID[id] = presetID
	return "applied " + presetID, nil
}
func (f *fakeDeps) ClearSetting(_ context.Context, id, key string, scope config.SettingScope) error {
	f.scopes = append(f.scopes, scope)
	f.cleared = append(f.cleared, id+"."+key)
	return nil
}
func (f *fakeDeps) ResetSettings(_ context.Context, id string, scope config.SettingScope) error {
	f.scopes = append(f.scopes, scope)
	f.resetIDs = append(f.resetIDs, id)
	return nil
}
func (f *fakeDeps) GenerateProviderID(_ string) string { return "auto-id" }
func (f *fakeDeps) SetServiceAccountKey(_ context.Context, id, raw string) (string, error) {
	f.keys[id] = raw
	return "Saved key for sa@example.iam.gserviceaccount.com.", nil
}
func (f *fakeDeps) ClearServiceAccountKey(_ context.Context, id string) error {
	delete(f.keys, id)
	return nil
}
func (f *fakeDeps) TestConnection(_ context.Context, id string) (string, error) {
	if f.testErr != nil {
		return "", f.testErr
	}
	if id == enterpriseProviderID {
		return "Connected via Application Default Credentials to Gemini Enterprise engine corp-app-1 in project corp-proj (global, model default).", nil
	}
	return "Connected as sa@example.iam.gserviceaccount.com to project team-gemini-enterprise (global).", nil
}
func (f *fakeDeps) SetupGuide(id string) string {
	eff := f.EffectiveProviderSettings(id)
	switch id {
	case vertexProviderID:
		return provider.VertexSetupGuide(eff["project"])
	case enterpriseProviderID:
		return provider.GeminiEnterpriseSetupGuide(eff["project"], eff["engine"])
	default:
		return ""
	}
}

func key(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
}

func send(m Model, msgs ...tea.Msg) (Model, tea.Cmd) {
	var cmd tea.Cmd
	for _, msg := range msgs {
		m, cmd = m.Update(msg)
	}
	return m, cmd
}

// gotoBlankAdd opens the add flow (a → template picker) and selects the Blank
// entry (last option), landing on the field-by-field screenAdd. It mirrors the
// pre-template-picker behavior of pressing 'a'.
func gotoBlankAdd(m Model) Model {
	m, _ = send(m, key("a"))
	for i := 0; i < len(config.ProviderPresets); i++ {
		m, _ = send(m, key("down"))
	}
	m, _ = send(m, key("enter"))
	return m
}

// runAsync drives an async cmd (typically a tea.Batch of spin.Tick + the
// off-Update write) the way the Bubble Tea runtime would: it feeds every
// produced message except spinner ticks (which loop forever) back into the
// model, and returns the updated model plus the last command produced (e.g. the
// discover command after an add).
func runAsync(m Model, cmd tea.Cmd) (Model, tea.Cmd) {
	var last tea.Cmd
	var run func(c tea.Cmd)
	run = func(c tea.Cmd) {
		if c == nil {
			return
		}
		switch msg := c().(type) {
		case tea.BatchMsg:
			for _, sub := range msg {
				run(sub)
			}
		case spinner.TickMsg:
			// ignore: feeding it back would re-arm the tick forever
		case nil:
		default:
			m, last = m.Update(msg)
		}
	}
	run(cmd)
	return m, last
}

// openVertexSheet adds a Vertex AI row and opens its edit sheet.
func openVertexSheet(t *testing.T, deps *fakeDeps) Model {
	t.Helper()
	deps.providers = append(deps.providers, ProviderEntry{
		ID: vertexProviderID, DisplayID: "vertex", DisplayName: "Vertex AI", WireFormat: config.WireFormatGemini,
	})
	m := New(context.Background(), deps)
	for i := 0; i < len(deps.providers)-1; i++ {
		m, _ = send(m, key("down"))
	}
	m, _ = send(m, key("enter"))
	if m.screen != screenEdit || m.targetID != vertexProviderID {
		t.Fatalf("screen %d target %q, want Vertex edit sheet", m.screen, m.targetID)
	}
	return m
}

func TestVertexEditSheetRows(t *testing.T) {
	m := openVertexSheet(t, newFakeDeps())
	var kinds []editKind
	keys := map[string]bool{}
	for _, it := range m.editItems {
		kinds = append(kinds, it.kind)
		keys[it.key] = true
		if it.kind == editAPIKey {
			t.Fatal("Vertex AI sheet must not offer Set API key")
		}
	}
	for _, want := range []editKind{editServiceAccount, editUseADC, editTestConnection, editSetupGuide} {
		found := false
		for _, k := range kinds {
			found = found || k == want
		}
		if !found {
			t.Errorf("missing row kind %d", want)
		}
	}
	if !cursorTo(&m, editSetupGuide, "") {
		t.Fatal("missing editSetupGuide row")
	}
	m, _ = send(m, key("enter"))
	if m.screen != screenSetupGuide {
		t.Fatalf("screen = %d, want screenSetupGuide", m.screen)
	}
	guideView := m.SetSize(120, 40).View()
	if !strings.Contains(guideView, "gcloud auth application-default login") || !strings.Contains(guideView, "roles/aiplatform.user") {
		t.Errorf("Vertex setup guide missing expected commands:\n%s", guideView)
	}
	m, _ = send(m, key("esc"))
	if m.screen != screenEdit {
		t.Fatalf("after esc from guide, screen = %d, want screenEdit", m.screen)
	}
	for _, k := range []string{"project", "location", "credentialsFile"} {
		if !keys[k] {
			t.Errorf("missing %s row", k)
		}
	}
	view := m.SetSize(120, 40).View()
	if !strings.Contains(view, "roles/aiplatform.user") {
		t.Errorf("Vertex sheet does not name the required role:\n%s", view)
	}
}

func TestVertexPasteKeyAndTestConnection(t *testing.T) {
	deps := newFakeDeps()
	m := openVertexSheet(t, deps)

	if !cursorTo(&m, editServiceAccount, "") {
		t.Fatalf("edit sheet has no %s row", "editServiceAccount")
	}
	m, _ = send(m, key("enter"))
	if m.screen != screenSetServiceAccount {
		t.Fatalf("screen = %d, want paste screen", m.screen)
	}
	m, _ = send(m, key("enter"))
	if m.errMsg == "" {
		t.Fatal("empty paste accepted")
	}
	m, _ = send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(`{"type":"service_account"}`)})
	m, cmd := send(m, key("enter"))
	if !m.saving {
		t.Fatal("saving the key must run off the Update loop")
	}
	m, _ = runAsync(m, cmd)
	if deps.keys[vertexProviderID] != `{"type":"service_account"}` {
		t.Fatalf("stored key = %q", deps.keys[vertexProviderID])
	}
	if m.screen != screenEdit || m.saving || !strings.Contains(m.info, "Saved key") {
		t.Fatalf("after save: screen %d saving %v info %q", m.screen, m.saving, m.info)
	}

	if !cursorTo(&m, editTestConnection, "") {
		t.Fatalf("edit sheet has no %s row", "editTestConnection")
	}
	m, cmd = send(m, key("enter"))
	m, _ = runAsync(m, cmd)
	if !strings.Contains(m.info, "team-gemini-enterprise") || m.errMsg != "" {
		t.Fatalf("test connection info %q err %q", m.info, m.errMsg)
	}

	deps.testErr = errors.New("grant roles/aiplatform.user")
	m, cmd = send(m, key("enter"))
	m, _ = runAsync(m, cmd)
	if !strings.Contains(m.errMsg, "roles/aiplatform.user") {
		t.Fatalf("test connection error not shown: %q", m.errMsg)
	}

	if !cursorTo(&m, editUseADC, "") {
		t.Fatalf("edit sheet has no %s row", "editUseADC")
	}
	m, cmd = send(m, key("enter"))
	m, _ = runAsync(m, cmd)
	if _, ok := deps.keys[vertexProviderID]; ok {
		t.Fatal("stored key not removed")
	}
	if !strings.Contains(m.info, "Application Default Credentials") {
		t.Fatalf("ADC info = %q", m.info)
	}
}

// TestDialogOpensAtProviderList verifies the dialog opens directly at the
// provider list (screenEditPick), not at a top-level menu.
func TestDialogOpensAtProviderList(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	if m.screen != screenEditPick {
		t.Fatalf("initial screen = %d, want screenEditPick", m.screen)
	}
}

func TestEditPickToEditSheet(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)

	// Provider list starts at index 0 (gemini). Move to openai (index 1) and enter.
	m, _ = send(m, key("down"), key("enter"))
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit", m.screen)
	}
	if m.targetID != "openai" {
		t.Fatalf("targetID = %q, want openai", m.targetID)
	}
	// Edit sheet must include the openai-chat allowlist (temperature row).
	found := false
	for _, it := range m.editItems {
		if it.key == "temperature" {
			found = true
		}
	}
	if !found {
		t.Fatalf("edit items missing temperature: %+v", m.editItems)
	}
}

func TestAddFlowDiscoversAndPicksModel(t *testing.T) {
	deps := newFakeDeps()
	deps.models = []string{"qwen3", "llama3"}
	m := New(context.Background(), deps)

	// Press 'a' to add a new provider, then choose the Blank template.
	m = gotoBlankAdd(m)
	if m.screen != screenAdd {
		t.Fatalf("screen = %d, want add", m.screen)
	}
	if m.add.fieldIdx != addFieldName {
		t.Fatalf("first field = %d, want addFieldName", m.add.fieldIdx)
	}

	// Step 1: display name (required)
	m.input.SetValue("Local vLLM")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldHostOrURL {
		t.Fatalf("after name, fieldIdx = %d, want addFieldHostOrURL", m.add.fieldIdx)
	}

	// Step 2: URL with port (port step is skipped)
	m.input.SetValue("http://127.0.0.1:8000")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldWire {
		t.Fatalf("after URL-with-port, fieldIdx = %d, want addFieldWire (port skipped)", m.add.fieldIdx)
	}

	// Step 3: wireFormat toggle → Enter advances to envVar
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldEnvVar {
		t.Fatalf("after wire, fieldIdx = %d, want addFieldEnvVar", m.add.fieldIdx)
	}

	// Step 4: envVar (optional, blank)
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldAPIKey {
		t.Fatalf("after envVar, fieldIdx = %d, want addFieldAPIKey", m.add.fieldIdx)
	}

	// Step 5: apiKey (optional, blank) → advances to id override
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldIdOverride {
		t.Fatalf("after apiKey, fieldIdx = %d, want addFieldIdOverride", m.add.fieldIdx)
	}
	// The field is pre-filled with GenerateProviderID result ("auto-id").
	if m.add.idOverride != "auto-id" {
		t.Fatalf("idOverride = %q, want auto-id", m.add.idOverride)
	}

	// Step 6: accept the suggested id → submit (now an async write + spinner)
	m, cmd := send(m, key("enter"))
	if !m.saving {
		t.Fatal("expected saving=true while the add write is in flight")
	}
	if cmd == nil {
		t.Fatal("expected an async add command (spinner + write)")
	}
	// Drive the async AddCustomProvider; runAsync returns the discover command.
	m, cmd = runAsync(m, cmd)
	if m.saving {
		t.Fatal("saving should clear once the add result is delivered")
	}
	if deps.added != "auto-id" {
		t.Fatalf("added = %q, want auto-id", deps.added)
	}
	if m.screen != screenAddModels {
		t.Fatalf("screen = %d, want addModels", m.screen)
	}
	if cmd == nil {
		t.Fatal("expected a discover command after add")
	}
	// Execute the discover command and feed its message back.
	msg := cmd()
	m, _ = send(m, msg)
	if m.loading {
		t.Fatal("still loading after models delivered")
	}
	if len(m.models) != 2 {
		t.Fatalf("models = %v, want 2", m.models)
	}
	// Pick the first model.
	m, _ = send(m, key("enter"))
	if deps.setModel["auto-id"] != "qwen3" {
		t.Fatalf("setModel = %v, want qwen3 for auto-id", deps.setModel)
	}
	if deps.switched != "auto-id" {
		t.Fatalf("switched = %q, want auto-id", deps.switched)
	}
	if got := deps.activeModels["auto-id"]; len(got) != 1 || got[0] != "qwen3" {
		t.Fatalf("activeModels = %v, want [qwen3]", got)
	}
}

func TestSelectAddModelPersistsTypedExtras(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	m.targetID = "auto-id"
	m.models = []string{"qwen3", "llama3", "typed-extra"}
	m.typedModels = []string{"typed-extra"}
	m.cursor = 0
	m, _ = m.selectAddModel()
	got := deps.activeModels["auto-id"]
	if len(got) != 2 || got[0] != "qwen3" || got[1] != "typed-extra" {
		t.Fatalf("activeModels = %v, want [qwen3 typed-extra] (chosen default + typed extras, not the catalog)", got)
	}
}

func TestEscFromModelsAddReturnsToAddFlow(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	m.screen = screenAddModels
	m.models = []string{"qwen3"}
	m.targetID = "auto-id"
	m, _ = send(m, key("a"))
	if m.screen != screenModelsAdd {
		t.Fatalf("screen = %d, want screenModelsAdd", m.screen)
	}
	m, _ = send(m, key("esc"))
	if m.screen != screenAddModels {
		t.Fatalf("esc screen = %d, want screenAddModels (not the activation list)", m.screen)
	}
}

func TestToggleAllChecked(t *testing.T) {
	deps := newFakeDeps()
	deps.active = "openai"
	deps.models = []string{"a", "b", "c"}
	// Pre-curate so all three start checked.
	deps.activeModels = map[string][]string{"openai": {"a", "b", "c"}}
	m := New(context.Background(), deps)

	// Use enterModels directly so the test focuses on toggle behavior, not navigation.
	m, cmd := m.enterModels("openai")
	m, _ = send(m, cmd())
	if len(m.checked) != 3 || !m.checked[0] || !m.checked[1] || !m.checked[2] {
		t.Fatalf("expected all checked (from curated set), got %v", m.checked)
	}

	m, _ = send(m, key("A"))
	for i, c := range m.checked {
		if c {
			t.Fatalf("checked[%d] = true after deselect all", i)
		}
	}

	m, _ = send(m, key("A"))
	for i, c := range m.checked {
		if !c {
			t.Fatalf("checked[%d] = false after select all", i)
		}
	}
}

func viewLineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func TestListScrollWindow(t *testing.T) {
	deps := newFakeDeps()
	deps.active = "openai"
	models := make([]string, 40)
	for i := range models {
		models[i] = fmt.Sprintf("model-%02d", i)
	}
	deps.models = models
	m := New(context.Background(), deps)

	// Use enterModels directly; scroll/window behavior is independent of navigation path.
	m, cmd := m.enterModels("openai")
	m, _ = send(m, cmd())
	m = m.SetSize(80, 20)

	view := m.View()
	if !strings.Contains(view, "more below") {
		t.Fatalf("expected scroll indicator in view:\n%s", view)
	}
	if strings.Contains(view, "model-39") {
		t.Fatal("last model should not render when windowed")
	}

	for i := 0; i < 50; i++ {
		m, _ = send(m, key("down"))
	}
	view = m.View()
	if !strings.Contains(view, "more above") {
		t.Fatalf("expected above indicator after scrolling down:\n%s", view)
	}
	if strings.Contains(view, "model-00") {
		t.Fatal("first model should not render when scrolled down")
	}
}

func TestActivationViewFitsTerminal(t *testing.T) {
	deps := newFakeDeps()
	deps.active = "openai"
	models := make([]string, 40)
	for i := range models {
		models[i] = fmt.Sprintf("gemini-model-%02d-with-a-long-name", i)
	}
	deps.models = models
	m := New(context.Background(), deps)

	// Use enterModels directly; terminal-fit behavior is independent of navigation path.
	m, cmd := m.enterModels("openai")
	m, _ = send(m, cmd())
	m = m.SetSize(97, 35)

	view := m.View()
	lines := viewLineCount(view)
	if lines > 35 {
		t.Fatalf("view has %d lines, want <= 35:\n%s", lines, view)
	}
}

// TestEditSheetFitsSmallTerminal is the regression for the reported bug: a
// custom provider's edit sheet (many rows) on a small 80x24 window overflowed,
// pushing the "Providers" title and the top purple border off-screen. The
// windowed render must keep the view within the terminal height and show the
// title + a scroll indicator.
func TestEditSheetFitsSmallTerminal(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	// Navigate to my-vllm (index 2, custom) → its edit sheet has the most rows
	// (custom definition rows + the full openai-chat override allowlist).
	m, _ = send(m, key("down"), key("down"), key("enter"))
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit", m.screen)
	}
	m = m.SetSize(80, 24)

	view := m.View()
	if lines := viewLineCount(view); lines > 24 {
		t.Fatalf("edit sheet has %d lines, want <= 24 (overflows top border):\n%s", lines, view)
	}
	if !strings.Contains(view, "Providers") {
		t.Fatalf("edit sheet dropped the title (top border scrolled off):\n%s", view)
	}
	// With more rows than fit, there must be a scroll indicator.
	if !strings.Contains(view, "more below") {
		t.Fatalf("expected a scroll indicator when rows exceed the window:\n%s", view)
	}
}

// TestEditSheetCursorStaysVisibleWhenScrolling verifies arrowing down past the
// visible window scrolls the edit sheet (the bottom rows like "Back" become
// reachable) instead of rendering off-screen.
func TestEditSheetCursorStaysVisibleWhenScrolling(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	m, _ = send(m, key("down"), key("down"), key("enter")) // my-vllm edit sheet
	m = m.SetSize(80, 24)

	// Move the cursor to the last row (Back) and confirm it renders.
	for i := 0; i < len(m.editItems)-1; i++ {
		m, _ = send(m, key("down"))
	}
	view := m.View()
	if !strings.Contains(view, "Back") {
		t.Fatalf("cursor at last row but 'Back' not visible (not scrolled):\n%s", view)
	}
	if lines := viewLineCount(view); lines > 24 {
		t.Fatalf("scrolled edit sheet has %d lines, want <= 24:\n%s", lines, view)
	}
}

func TestManageModelsActivationSaves(t *testing.T) {
	deps := newFakeDeps()
	deps.active = "openai"
	deps.models = []string{"qwen3", "llama3", "mistral"}
	// Pre-curate so initChecked uses the curated set (all three checked).
	deps.activeModels = map[string][]string{"openai": {"qwen3", "llama3", "mistral"}}
	m := New(context.Background(), deps)

	// Provider list → pick openai (index 1) → edit sheet.
	m, _ = send(m, key("down"), key("enter"))
	if m.screen != screenEdit || m.targetID != "openai" {
		t.Fatalf("screen = %d target = %q, want edit/openai", m.screen, m.targetID)
	}
	// Move to "Manage models…" row on the edit sheet and select it.
	if !cursorTo(&m, editModel, "") {
		t.Fatal("Manage models row missing from edit sheet")
	}
	m, cmd := send(m, key("enter"))
	if m.screen != screenModels {
		t.Fatalf("screen = %d, want models after selecting Manage models", m.screen)
	}
	if cmd == nil {
		t.Fatal("expected discover command")
	}
	m, _ = send(m, cmd())
	// Curated → all three checked.
	for i, c := range m.checked {
		if !c {
			t.Fatalf("model %d not checked (curated set)", i)
		}
	}
	// Uncheck the second model (llama3), then save.
	m, _ = send(m, key("down"), key(" "), key("enter"))
	got := deps.activeModels["openai"]
	if len(got) != 2 || got[0] != "qwen3" || got[1] != "mistral" {
		t.Fatalf("saved activeModels = %v, want [qwen3 mistral]", got)
	}
	// After save from edit sheet flow, returns to edit sheet.
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit after save", m.screen)
	}
}

// TestManageModelsUncuratedDefaultsToSingleModel verifies that when a provider
// has no curated activeModels, initChecked checks only the configured default
// model rather than every discovered model.
func TestManageModelsUncuratedDefaultsToSingleModel(t *testing.T) {
	deps := newFakeDeps()
	deps.models = []string{"gemini-2.5-flash", "gemini-2.5-pro", "gemini-1.5-pro"}
	deps.settingsByID = map[string]map[string]string{
		"gemini-apikey": {"model": "gemini-2.5-pro"},
	}
	m := New(context.Background(), deps)

	// Directly enter the activation screen for gemini.
	m, cmd := m.enterModels("gemini-apikey")
	m, _ = send(m, cmd())

	// Only gemini-2.5-pro (index 1) should be checked; others unchecked.
	want := []bool{false, true, false}
	for i, got := range m.checked {
		if got != want[i] {
			t.Fatalf("checked[%d] = %v, want %v (model %q)", i, got, want[i], m.models[i])
		}
	}
}

// TestActivationSwitchesLiveModelWhenDeactivated verifies that deactivating the
// live model on the active provider re-points it at the first checked model.
func TestActivationSwitchesLiveModelWhenDeactivated(t *testing.T) {
	deps := newFakeDeps()
	deps.active = "openai"
	deps.models = []string{"qwen3", "llama3", "mistral"}
	deps.currentModel = map[string]string{"openai": "qwen3"}
	// Pre-curate so all three start checked.
	deps.activeModels = map[string][]string{"openai": {"qwen3", "llama3", "mistral"}}
	m := New(context.Background(), deps)

	// Directly enter the activation screen (bypasses main-menu picker for simplicity).
	m, cmd := m.enterModels("openai")
	m, _ = send(m, cmd())

	// Uncheck the live model (qwen3, index 0), then save.
	_, _ = send(m, key(" "), key("enter"))

	got := deps.activeModels["openai"]
	if len(got) != 2 || got[0] != "llama3" || got[1] != "mistral" {
		t.Fatalf("saved activeModels = %v, want [llama3 mistral]", got)
	}
	if deps.setModel["openai"] != "llama3" {
		t.Fatalf("live model = %q, want llama3 (first checked)", deps.setModel["openai"])
	}
}

// TestActivationKeepsLiveModelWhenStillChecked verifies that the live model is
// untouched when it remains in the curated set.
func TestActivationKeepsLiveModelWhenStillChecked(t *testing.T) {
	deps := newFakeDeps()
	deps.active = "openai"
	deps.models = []string{"qwen3", "llama3", "mistral"}
	deps.currentModel = map[string]string{"openai": "qwen3"}
	// Pre-curate so all three start checked.
	deps.activeModels = map[string][]string{"openai": {"qwen3", "llama3", "mistral"}}
	m := New(context.Background(), deps)

	// Directly enter the activation screen (bypasses main-menu picker for simplicity).
	m, cmd := m.enterModels("openai")
	m, _ = send(m, cmd())

	// Uncheck mistral (index 2), leaving the live model qwen3 checked.
	_, _ = send(m, key("down"), key("down"), key(" "), key("enter"))

	if _, ok := deps.setModel["openai"]; ok {
		t.Fatalf("SetModel should not be called when live model stays checked, got %v", deps.setModel)
	}
}

// TestEditModelOpensActivationAndReturns verifies the edit sheet's model row
// opens the activation screen for the edited provider and returns to the edit
// sheet after saving (not the top menu).
func TestEditModelOpensActivationAndReturns(t *testing.T) {
	deps := newFakeDeps()
	deps.models = []string{"gemini-2.5-pro", "gemini-2.5-flash"}
	// Pre-curate so both start checked.
	deps.activeModels = map[string][]string{"gemini-apikey": {"gemini-2.5-pro", "gemini-2.5-flash"}}
	m := New(context.Background(), deps)

	// Provider list: index 0 = gemini → edit sheet.
	m, _ = send(m, key("enter"))
	if m.screen != screenEdit || m.targetID != "gemini-apikey" {
		t.Fatalf("screen = %d target = %q, want edit/gemini-apikey", m.screen, m.targetID)
	}
	// Move to "Manage models…" row on edit sheet and select.
	if !cursorTo(&m, editModel, "") {
		t.Fatal("Manage models row missing")
	}
	m, cmd := send(m, key("enter"))
	if m.screen != screenModels {
		t.Fatalf("screen = %d, want models after selecting Manage models", m.screen)
	}
	if m.modelsFrom != screenEdit {
		t.Fatalf("modelsFrom = %d, want screenEdit", m.modelsFrom)
	}
	if cmd == nil {
		t.Fatal("expected discover command")
	}
	m, _ = send(m, cmd())
	// Both curated → both checked. Deactivate the second model, then save.
	m, _ = send(m, key("down"), key(" "), key("enter"))
	got := deps.activeModels["gemini-apikey"]
	if len(got) != 1 || got[0] != "gemini-2.5-pro" {
		t.Fatalf("saved activeModels = %v, want [gemini-2.5-pro]", got)
	}
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit after save (returned from activation)", m.screen)
	}
}

// TestEditModelActivationEscReturnsToEdit verifies Esc from the activation
// screen returns to the edit sheet when opened from there.
func TestEditModelActivationEscReturnsToEdit(t *testing.T) {
	deps := newFakeDeps()
	deps.models = []string{"gemini-2.5-pro"}
	m := New(context.Background(), deps)

	// editPick → gemini edit sheet (index 0, enter).
	m, _ = send(m, key("enter"))
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit", m.screen)
	}
	// Move to "Manage models…" and select.
	if !cursorTo(&m, editModel, "") {
		t.Fatal("Manage models row missing")
	}
	m, cmd := send(m, key("enter"))
	if m.screen != screenModels {
		t.Fatalf("screen = %d, want models", m.screen)
	}
	m, _ = send(m, cmd())
	m, _ = send(m, key("esc"))
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit after esc from activation", m.screen)
	}
}

func TestManageModelsGeminiStartsDiscovery(t *testing.T) {
	deps := newFakeDeps() // active is gemini-apikey (WireFormatGemini)
	m := New(context.Background(), deps)

	// Provider list at index 0 = gemini; Enter → edit sheet.
	m, _ = send(m, key("enter"))
	if m.screen != screenEdit || m.targetID != "gemini-apikey" {
		t.Fatalf("screen = %d target = %q, want edit/gemini-apikey", m.screen, m.targetID)
	}
	// Move to "Manage models…" row and select it → screenModels.
	if !cursorTo(&m, editModel, "") {
		t.Fatal("Manage models row missing from edit sheet")
	}
	m, cmd := send(m, key("enter"))
	if m.screen != screenModels {
		t.Fatalf("screen = %d, want models", m.screen)
	}
	if !m.loading {
		t.Fatal("expected loading=true while discovering Gemini models")
	}
	if cmd == nil {
		t.Fatal("expected discover command for Gemini (models.list API)")
	}
}

func TestModelsDiscoverError(t *testing.T) {
	deps := newFakeDeps()
	deps.discoverErr = errors.New("connection refused")
	m := New(context.Background(), deps)
	m.targetID = "openai"

	m, cmd := m.enterModels("openai")
	if cmd == nil {
		t.Fatal("expected discover command")
	}
	m, _ = send(m, cmd())
	if m.modelsErr == "" {
		t.Fatal("expected modelsErr to be set")
	}
}

func TestEscFromMenuCloses(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	m, _ = send(m, key("esc"))
	if !m.Done() {
		t.Fatal("esc from menu should close the dialog")
	}
}

func TestRemoveCustomProvider(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	// Provider list: 0=gemini, 1=openai, 2=my-vllm (custom). Navigate to my-vllm.
	m, _ = send(m, key("down"), key("down"))
	if m.screen != screenEditPick {
		t.Fatalf("screen = %d, want editPick", m.screen)
	}
	// Press 'x' to begin removal — should navigate to confirmation, not remove yet.
	m, _ = send(m, key("x"))
	if m.screen != screenRemove {
		t.Fatalf("screen = %d, want screenRemove (confirmation)", m.screen)
	}
	if m.removeTarget != "my-vllm" {
		t.Fatalf("removeTarget = %q, want my-vllm", m.removeTarget)
	}
	if deps.removed != "" {
		t.Fatalf("provider was removed before confirmation: %q", deps.removed)
	}
	// Confirm removal with 'y' — now an async delete + spinner.
	m, cmd := send(m, key("y"))
	if !m.saving {
		t.Fatal("expected saving=true while the remove write is in flight")
	}
	if deps.removed != "" {
		t.Fatalf("provider removed synchronously, want async: %q", deps.removed)
	}
	// Drive the async RemoveCustomProvider.
	m, _ = runAsync(m, cmd)
	if m.saving {
		t.Fatal("saving should clear once the remove result is delivered")
	}
	if deps.removed != "my-vllm" {
		t.Fatalf("removed = %q, want my-vllm after confirmation", deps.removed)
	}
	// Should return to provider list.
	if m.screen != screenEditPick {
		t.Fatalf("screen = %d, want editPick after confirmed remove", m.screen)
	}
}

func TestRemoveCustomProviderCancelledByEsc(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	// Navigate to my-vllm (index 2).
	m, _ = send(m, key("down"), key("down"), key("x"))
	if m.screen != screenRemove {
		t.Fatalf("screen = %d, want screenRemove", m.screen)
	}
	// Cancel with Esc — no removal.
	m, _ = send(m, key("esc"))
	if deps.removed != "" {
		t.Fatalf("provider was removed on cancel: %q", deps.removed)
	}
	if m.screen != screenEditPick {
		t.Fatalf("screen = %d, want editPick after cancel", m.screen)
	}
}

func TestRemoveBuiltInShowsError(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	// Press 'x' on gemini (index 0, not custom) — should show error, not navigate.
	m, _ = send(m, key("x"))
	if m.screen != screenEditPick {
		t.Fatalf("screen = %d, want editPick (built-in rejected)", m.screen)
	}
	if m.errMsg == "" {
		t.Fatal("expected errMsg for built-in remove attempt")
	}
}

// gotoOpenAIEdit drives the dialog to the openai-chat edit sheet.
// The dialog opens directly at screenEditPick; openai is at index 1.
func gotoOpenAIEdit(t *testing.T, deps *fakeDeps) Model {
	t.Helper()
	m := New(context.Background(), deps)
	m, _ = send(m, key("down"), key("enter")) // editPick: move to openai (index 1), enter → screenEdit
	if m.screen != screenEdit || m.targetID != "openai" {
		t.Fatalf("not on openai edit sheet: screen=%d target=%q", m.screen, m.targetID)
	}
	return m
}

// cursorTo positions the edit-sheet cursor on the first row matching kind (and
// key when non-empty), returning false when no such row exists.
func cursorTo(m *Model, kind editKind, k string) bool {
	for i, it := range m.editItems {
		if it.kind == kind && (k == "" || it.key == k) {
			m.cursor = i
			return true
		}
	}
	return false
}

func TestPersonalityRowsCollapsedIntoPicker(t *testing.T) {
	deps := newFakeDeps()
	m := gotoOpenAIEdit(t, deps)
	for _, it := range m.editItems {
		if it.key == "personality" || it.key == "promptMode" {
			t.Fatalf("row %q should be collapsed into the System prompt picker", it.key)
		}
	}
	if !cursorTo(&m, editPreset, "") {
		t.Fatal("System prompt picker row missing")
	}
}

func TestSystemPromptPickerAppliesPreset(t *testing.T) {
	deps := newFakeDeps()
	m := gotoOpenAIEdit(t, deps)
	if !cursorTo(&m, editPreset, "") {
		t.Fatal("System prompt row missing")
	}
	m, _ = send(m, key("enter"))
	if m.screen != screenEditPicker {
		t.Fatalf("screen = %d, want picker", m.screen)
	}
	if len(m.pickerOptions) != len(config.SystemPromptPresets) {
		t.Fatalf("picker options = %d, want %d", len(m.pickerOptions), len(config.SystemPromptPresets))
	}
	// Move to the second preset (in the sorted list) and apply it.
	m, _ = send(m, key("down"), key("enter"))
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit after applying preset", m.screen)
	}
	want := "openai:" + config.SortedSystemPromptPresets()[1].ID
	if len(deps.appliedPwith) != 1 || deps.appliedPwith[0] != want {
		t.Fatalf("applied preset = %v, want [%s]", deps.appliedPwith, want)
	}
}

func TestEnableToolsTogglesInPlace(t *testing.T) {
	deps := newFakeDeps()
	deps.effective = map[string]map[string]string{"openai": {"enableTools": "true"}}
	m := gotoOpenAIEdit(t, deps)
	if !cursorTo(&m, editToggleBool, "enableTools") {
		t.Fatal("enableTools row missing")
	}
	m, _ = send(m, key("enter"))
	want := "openai.enableTools=false"
	if len(deps.applied) == 0 || deps.applied[len(deps.applied)-1] != want {
		t.Fatalf("applied = %v, want last %s", deps.applied, want)
	}
	if m.screen != screenEdit {
		t.Fatalf("toggle should stay on edit sheet, got %d", m.screen)
	}
}

func TestResetAllSettings(t *testing.T) {
	deps := newFakeDeps()
	m := gotoOpenAIEdit(t, deps)
	if !cursorTo(&m, editResetAll, "") {
		t.Fatal("Reset all row missing")
	}
	m, _ = send(m, key("enter"))
	if len(deps.resetIDs) != 1 || deps.resetIDs[0] != "openai" {
		t.Fatalf("resetIDs = %v, want [openai]", deps.resetIDs)
	}
}

func TestResetFieldWithR(t *testing.T) {
	deps := newFakeDeps()
	m := gotoOpenAIEdit(t, deps)
	if !cursorTo(&m, editOverride, "temperature") {
		t.Fatal("temperature row missing")
	}
	m, _ = send(m, key("r"))
	want := "openai.temperature"
	if len(deps.cleared) == 0 || deps.cleared[len(deps.cleared)-1] != want {
		t.Fatalf("cleared = %v, want last %s", deps.cleared, want)
	}
}

func TestResetSystemPromptWithRClearsBothKeys(t *testing.T) {
	deps := newFakeDeps()
	m := gotoOpenAIEdit(t, deps)
	if !cursorTo(&m, editPreset, "") {
		t.Fatal("System prompt row missing")
	}
	m, _ = send(m, key("r"))
	// Resetting the system prompt clears both personality and promptMode.
	joined := strings.Join(deps.cleared, ",")
	if !strings.Contains(joined, "openai.personality") || !strings.Contains(joined, "openai.promptMode") {
		t.Fatalf("cleared = %v, want both personality and promptMode", deps.cleared)
	}
}

func TestAddWizardBareHostShowsPortStep(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)

	m = gotoBlankAdd(m)
	m.input.SetValue("My Local Model")
	m, _ = send(m, key("enter")) // name → hostOrURL

	// Enter a bare host (no scheme/port) → port step should appear.
	m.input.SetValue("127.0.0.1")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldPort {
		t.Fatalf("after bare host, fieldIdx = %d, want addFieldPort", m.add.fieldIdx)
	}

	// Enter a port → should advance to wire.
	m.input.SetValue("11434")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldWire {
		t.Fatalf("after port, fieldIdx = %d, want addFieldWire", m.add.fieldIdx)
	}
	if m.add.port != "11434" {
		t.Fatalf("port = %q, want 11434", m.add.port)
	}
}

func TestAddWizardURLWithPortSkipsPortStep(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)

	m = gotoBlankAdd(m)
	m.input.SetValue("My Model")
	m, _ = send(m, key("enter")) // name → hostOrURL

	// URL already has a port → port step should be skipped.
	m.input.SetValue("http://localhost:8080/v1")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldWire {
		t.Fatalf("URL-with-port should skip port step, got fieldIdx = %d", m.add.fieldIdx)
	}
}

func TestAddWizardRequiresName(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	m = gotoBlankAdd(m)
	// Press enter without entering a name.
	m, _ = send(m, key("enter"))
	if m.errMsg == "" {
		t.Fatal("expected error when name is empty")
	}
	if m.add.fieldIdx != addFieldName {
		t.Fatalf("should stay on addFieldName after empty-name error, got %d", m.add.fieldIdx)
	}
}

// TestAddOpensTemplatePicker verifies 'a' opens the preset/blank picker listing
// every preset plus a Blank entry.
func TestAddOpensTemplatePicker(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	m, _ = send(m, key("a"))
	if m.screen != screenAddTemplate {
		t.Fatalf("screen = %d, want screenAddTemplate", m.screen)
	}
	if len(m.pickerOptions) != len(config.ProviderPresets)+1 {
		t.Fatalf("options = %d, want %d (presets + Blank)", len(m.pickerOptions), len(config.ProviderPresets)+1)
	}
	// Blank entry is last and has an empty id.
	if last := m.pickerOptions[len(m.pickerOptions)-1]; last.id != "" {
		t.Fatalf("last option id = %q, want empty (Blank)", last.id)
	}
	if last := m.pickerOptions[len(m.pickerOptions)-1]; !strings.Contains(last.label, "Custom Local") {
		t.Fatalf("last option label = %q, want Custom Local", last.label)
	}
}

// TestSelectPresetSeedsAddFlow verifies choosing a preset pre-fills the add
// state and jumps straight to the API-key step.
func TestSelectPresetSeedsAddFlow(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	m, _ = send(m, key("a"))

	// Find the openrouter preset's position and select it.
	idx := -1
	for i, opt := range m.pickerOptions {
		if opt.id == "openrouter" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("openrouter preset missing from picker")
	}
	for i := 0; i < idx; i++ {
		m, _ = send(m, key("down"))
	}
	m, _ = send(m, key("enter"))

	if m.screen != screenAdd {
		t.Fatalf("screen = %d, want screenAdd after preset select", m.screen)
	}
	if m.add.fieldIdx != addFieldAPIKey {
		t.Fatalf("fieldIdx = %d, want addFieldAPIKey (URL/wire/env pre-filled)", m.add.fieldIdx)
	}
	p, _ := config.LookupProviderPreset("openrouter")
	if m.add.hostOrURL != p.BaseURL {
		t.Fatalf("hostOrURL = %q, want %q", m.add.hostOrURL, p.BaseURL)
	}
	if m.add.wire != p.WireFormat {
		t.Fatalf("wire = %q, want %q", m.add.wire, p.WireFormat)
	}
	if m.add.envVar != p.APIKeyEnvVar {
		t.Fatalf("envVar = %q, want %q", m.add.envVar, p.APIKeyEnvVar)
	}
	if m.add.presetID != "openrouter" {
		t.Fatalf("presetID = %q, want openrouter", m.add.presetID)
	}
}

// TestPresetIDCollisionDeduped verifies that when a preset id already exists in
// the provider list, the suggested id gets a numeric suffix.
func TestPresetIDCollisionDeduped(t *testing.T) {
	deps := newFakeDeps()
	// Seed an existing "openrouter" provider so the preset id collides.
	deps.providers = append(deps.providers, ProviderEntry{ID: "openrouter", DisplayID: "openrouter", DisplayName: "OpenRouter", WireFormat: config.WireFormatOpenAIChat, IsCustom: true})
	m := New(context.Background(), deps)
	m, _ = send(m, key("a"))
	idx := -1
	for i, opt := range m.pickerOptions {
		if opt.id == "openrouter" {
			idx = i
			break
		}
	}
	for i := 0; i < idx; i++ {
		m, _ = send(m, key("down"))
	}
	m, _ = send(m, key("enter")) // seed → API-key step

	// Enter an API key → advances to id override, pre-filled with a deduped id.
	m.input.SetValue("sk-test")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldIdOverride {
		t.Fatalf("fieldIdx = %d, want addFieldIdOverride", m.add.fieldIdx)
	}
	if m.add.idOverride != "openrouter-1" {
		t.Fatalf("idOverride = %q, want openrouter-1 (deduped)", m.add.idOverride)
	}
}

// TestAddFlowEmptyDiscoverySeedsPresetDefault verifies that when discovery
// returns no models for a template-seeded add, the preset's DefaultModel is
// offered as a pickable fallback (needed for non-/v1 endpoints like z.ai).
func TestAddFlowEmptyDiscoverySeedsPresetDefault(t *testing.T) {
	deps := newFakeDeps()
	deps.models = nil // discovery returns nothing
	m := New(context.Background(), deps)

	// zai preset has a DefaultModel and a non-/v1 URL.
	p, ok := config.LookupProviderPreset("zai")
	if !ok || p.DefaultModel == "" {
		t.Skip("zai preset has no default model")
	}
	m.add = addState{presetID: "zai"}
	m.targetID = "zai"
	m.screen = screenAddModels
	m = m.handleModelsLoaded(modelsLoadedMsg{id: "zai", models: nil, err: nil})
	if len(m.models) != 1 || m.models[0] != p.DefaultModel {
		t.Fatalf("models = %v, want [%s] (preset default fallback)", m.models, p.DefaultModel)
	}
}

func TestCustomEditSheetHasDecomposedURLRows(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)
	// Navigate to my-vllm (index 2, custom) and enter its edit sheet.
	m, _ = send(m, key("down"), key("down"), key("enter"))
	if m.screen != screenEdit {
		t.Fatalf("screen = %d, want edit", m.screen)
	}
	hasHostOrURL := false
	hasPort := false
	hasBaseURL := false
	for _, it := range m.editItems {
		switch it.key {
		case "hostOrURL":
			hasHostOrURL = true
		case "port":
			hasPort = true
		case "baseUrl":
			hasBaseURL = true
		}
	}
	if !hasHostOrURL {
		t.Error("custom edit sheet missing hostOrURL row")
	}
	if !hasPort {
		t.Error("custom edit sheet missing port row")
	}
	if hasBaseURL {
		t.Error("custom edit sheet should not have a raw baseUrl row")
	}
}

func TestAddWizardThreeWayWireToggleAndAnthropicWorkspaceID(t *testing.T) {
	deps := newFakeDeps()
	m := New(context.Background(), deps)

	// Blank add -> wire step -> cycle all three wire formats.
	m = gotoBlankAdd(m)
	m.input.SetValue("Claude Proxy")
	m, _ = send(m, key("enter"))
	m.input.SetValue("https://api.anthropic.com/v1/messages")
	m, _ = send(m, key("enter"))
	m, _ = send(m, key("enter")) // skip port
	if m.add.fieldIdx != addFieldWire || m.add.wire != config.WireFormatOpenAIChat {
		t.Fatalf("at wire step: field=%d wire=%q", m.add.fieldIdx, m.add.wire)
	}
	m, _ = send(m, key("right"))
	if m.add.wire != config.WireFormatOpenAIResponses {
		t.Fatalf("after 1 right: wire=%q, want openai-responses", m.add.wire)
	}
	m, _ = send(m, key("right"))
	if m.add.wire != config.WireFormatAnthropic {
		t.Fatalf("after 2 rights: wire=%q, want anthropic", m.add.wire)
	}
	m, _ = send(m, key("right"))
	if m.add.wire != config.WireFormatOpenAIChat {
		t.Fatalf("after 3 rights: wire=%q, want wrap to openai-chat", m.add.wire)
	}

	// Select anthropic preset: jumps to API key, then workspaceId, rejects "Default", accepts "wrkspc_01ABC".
	m = New(context.Background(), deps)
	m, _ = send(m, key("a"))
	idx := -1
	for i, opt := range m.pickerOptions {
		if opt.id == "anthropic" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("anthropic preset missing from picker")
	}
	for i := 0; i < idx; i++ {
		m, _ = send(m, key("down"))
	}
	m, _ = send(m, key("enter"))
	if m.add.wire != config.WireFormatAnthropic || m.add.fieldIdx != addFieldAPIKey {
		t.Fatalf("anthropic preset seed: wire=%q field=%d", m.add.wire, m.add.fieldIdx)
	}
	m.input.SetValue("sk-ant-test")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldWorkspaceID {
		t.Fatalf("after anthropic API key: field=%d, want addFieldWorkspaceID", m.add.fieldIdx)
	}
	m.input.SetValue("Default")
	m, _ = send(m, key("enter"))
	if m.errMsg == "" || m.add.fieldIdx != addFieldWorkspaceID {
		t.Fatalf("Default workspace should be rejected on addFieldWorkspaceID: err=%q field=%d", m.errMsg, m.add.fieldIdx)
	}
	m.input.SetValue("wrkspc_01ABC")
	m, _ = send(m, key("enter"))
	if m.add.fieldIdx != addFieldIdOverride || m.add.workspaceID != "wrkspc_01ABC" {
		t.Fatalf("after valid workspaceId: field=%d ws=%q", m.add.fieldIdx, m.add.workspaceID)
	}
}

func openEnterpriseSheet(t *testing.T, deps *fakeDeps, credStatus string) Model {
	t.Helper()
	deps.providers = append(deps.providers, ProviderEntry{
		ID:               enterpriseProviderID,
		DisplayID:        "enterprise",
		DisplayName:      "Gemini Enterprise",
		WireFormat:       config.WireFormatGeminiEnterprise,
		CredentialStatus: credStatus,
	})
	m := New(context.Background(), deps)
	for i := 0; i < len(deps.providers)-1; i++ {
		m, _ = send(m, key("down"))
	}
	m, _ = send(m, key("enter"))
	if m.screen != screenEdit || m.targetID != enterpriseProviderID {
		t.Fatalf("screen %d target %q, want Gemini Enterprise edit sheet", m.screen, m.targetID)
	}
	return m
}

func TestGeminiEnterpriseEditSheetRowsAndGuide(t *testing.T) {
	deps := newFakeDeps()
	deps.project = true
	deps.effective = map[string]map[string]string{
		enterpriseProviderID: {
			"project":     "corp-proj",
			"engine":      "corp-app-1",
			"location":    "global",
			"assistant":   "default_assistant",
			"collection":  "default_collection",
			"enableTools": "false",
		},
	}
	m := openEnterpriseSheet(t, deps, "adc")

	var kinds []editKind
	keys := map[string]bool{}
	for _, it := range m.editItems {
		kinds = append(kinds, it.kind)
		keys[it.key] = true
		switch it.kind {
		case editAPIKey:
			t.Fatal("Gemini Enterprise sheet must not offer Set API key")
		case editServiceAccount, editUseADC:
			t.Fatalf("Gemini Enterprise sheet must not offer service-account row kind %d", it.kind)
		}
	}
	for _, want := range []editKind{editTestConnection, editSetupGuide, editModel} {
		found := false
		for _, k := range kinds {
			found = found || k == want
		}
		if !found {
			t.Errorf("missing row kind %d", want)
		}
	}
	for _, k := range []string{"project", "location", "engine", "assistant", "collection", "dataStores", "credentialsFile", "webGrounding", "enableTools", "timeout", "firstTokenTimeout"} {
		if !keys[k] {
			t.Errorf("missing %s row", k)
		}
	}

	view := m.SetSize(120, 40).View()
	if !strings.Contains(view, "gcloud auth application-default login") || !strings.Contains(view, "Application Default Credentials active") {
		t.Errorf("Gemini Enterprise sheet missing human ADC status:\n%s", view)
	}
	if !strings.Contains(view, "roles/discoveryengine.agentspaceUser") {
		t.Errorf("Gemini Enterprise sheet missing required role:\n%s", view)
	}

	// Fits a small 80x24 terminal despite multi-line ADC header + 14 rows.
	small := m.SetSize(80, 24)
	if lines := viewLineCount(small.View()); lines > 24 {
		t.Fatalf("80x24 Gemini Enterprise sheet has %d lines, want <= 24:\n%s", lines, small.View())
	}

	// Setup guide opens and renders GeminiEnterpriseSetupGuide with project + engine.
	if !cursorTo(&m, editSetupGuide, "") {
		t.Fatal("missing editSetupGuide row")
	}
	m, _ = send(m, key("enter"))
	if m.screen != screenSetupGuide {
		t.Fatalf("screen = %d, want screenSetupGuide", m.screen)
	}
	guideView := m.SetSize(120, 40).View()
	for _, want := range []string{"corp-proj", "corp-app-1", "discoveryengine.googleapis.com", "gcloud auth application-default login"} {
		if !strings.Contains(guideView, want) {
			t.Errorf("Gemini Enterprise setup guide missing %q:\n%s", want, guideView)
		}
	}
	m, _ = send(m, key("esc"))
	if m.screen != screenEdit {
		t.Fatalf("after esc from guide, screen = %d, want screenEdit", m.screen)
	}

	// Test connection runs asynchronously off Update.
	if !cursorTo(&m, editTestConnection, "") {
		t.Fatal("missing editTestConnection row")
	}
	m, cmd := send(m, key("enter"))
	m, _ = runAsync(m, cmd)
	if !strings.Contains(m.info, "corp-app-1") || m.errMsg != "" {
		t.Fatalf("test connection info=%q err=%q", m.info, m.errMsg)
	}

	// Toggling enableTools from default false writes true.
	if !cursorTo(&m, editToggleBool, "enableTools") {
		t.Fatal("missing enableTools toggle row")
	}
	m, _ = send(m, key("enter"))
	if len(deps.applied) == 0 || deps.applied[len(deps.applied)-1] != enterpriseProviderID+".enableTools=true" {
		t.Fatalf("applied = %v, want %s.enableTools=true", deps.applied, enterpriseProviderID)
	}

	// Switching to project scope marks engine/assistant/collection as [global only].
	m, _ = send(m, tea.KeyMsg{Type: tea.KeyTab})
	projView := m.SetSize(120, 50).View()
	for _, k := range []string{"engine [global only]", "assistant [global only]", "collection [global only]"} {
		if !strings.Contains(projView, k) {
			t.Errorf("project view missing %q:\n%s", k, projView)
		}
	}
}
