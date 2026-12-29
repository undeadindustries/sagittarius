package providersdialog

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/overlay"
)

// View renders the active dialog screen.
func (m Model) View() string {
	dim := m.th.Dim
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "Providers") + "\n")
	if m.scopeScreen() {
		b.WriteString(m.wrap(m.scopeSel.View(m.th)) + "\n")
	}
	b.WriteString("\n" + m.screenBody())

	if m.info != "" {
		line := m.info
		if m.saving {
			line = m.spin.View() + " " + line
		}
		b.WriteString("\n\n" + dim.Render(m.wrap(line)))
	}
	if m.errMsg != "" {
		b.WriteString("\n\n" + m.th.Error.Render(m.wrap("✗ "+m.errMsg)))
	}
	b.WriteString("\n\n" + overlay.Hints(m.th, m.footerHint()))

	// Width is inner content only; border + padding add 4 cols (see overlay.ContentWidth).
	return overlay.Frame(m.th, m.width, overlay.DefaultMinWidth, b.String())
}

// wrap breaks s at the frame's text width (inside the border padding), so the
// frame never re-wraps a line and the chrome line counts stay exact.
func (m Model) wrap(s string) string {
	return ui.WrapText(s, max(overlay.ContentWidth(m.width, overlay.DefaultMinWidth)-framePaddingCols, 1))
}

// framePaddingCols is overlay.Frame's horizontal padding inside ContentWidth.
const framePaddingCols = 2

func (m Model) footerHint() string {
	switch m.screen {
	case screenEditField, screenSetKey, screenModelsAdd, screenSetServiceAccount:
		return "Enter to save • Esc to cancel"
	case screenEditPick:
		return "↑/↓ move • Enter edit • a add • x remove custom • Esc close"
	case screenEdit:
		if m.scopeScreen() && m.scope() == config.ScopeProject {
			return "↑/↓ move • Enter select • r reset field • Esc back\nAPI key, URL, and wire format always save to the global file"
		}
		return "↑/↓ move • Enter select • r reset field • Esc back"
	case screenAddTemplate:
		return "↑/↓ move • Enter choose template • Esc back"
	case screenAdd:
		if m.add.fieldIdx == addFieldWire {
			return "←/→ toggle • Enter next • Esc cancel"
		}
		if m.add.fieldIdx == addFieldIdOverride {
			return "Edit id or Enter to accept • Esc cancel"
		}
		return "Enter next field • Esc cancel"
	case screenRemove:
		return "y / Enter confirm • Esc cancel"
	case screenAddModels:
		return "↑/↓ select • Enter choose • a add model • Esc back"
	case screenModels:
		return "↑/↓ move • Space toggle • A all/none • a add • Enter save • Esc back"
	case screenSetupGuide:
		return "Esc / Enter back"
	default:
		return "↑/↓ move • Enter select • Esc back\nProvider keys and definitions are always saved globally"
	}
}

func (m Model) screenBody() string {
	switch m.screen {
	case screenEditPick:
		return m.renderProviderList(m.providers)
	case screenEdit:
		return m.renderEdit()
	case screenEditPicker:
		return m.renderPicker()
	case screenEditField:
		return m.renderTextEntry(fmt.Sprintf("Set %s for %s", m.editingKey, config.ProviderDisplayID(m.targetID)))
	case screenSetKey:
		return m.renderTextEntry(fmt.Sprintf("Set API key for %s\n(Paste your key, then Enter — field starts blank)", config.ProviderDisplayID(m.targetID)))
	case screenModelsAdd:
		return m.renderTextEntry("Add model name")
	case screenSetServiceAccount:
		return m.renderTextEntry(m.wrap("Paste the service account key JSON for Vertex AI, then press Enter.\n" +
			"Create one in the Google Cloud console under IAM > Service Accounts > Keys. " +
			"It is stored in your OS keychain, never in settings.json."))
	case screenAddTemplate:
		return m.renderAddTemplate()
	case screenAdd:
		return m.renderAdd()
	case screenAddModels:
		return m.renderModels("Select a default model for "+config.ProviderDisplayID(m.targetID), true)
	case screenRemove:
		return m.renderRemove()
	case screenModels:
		return m.renderActivation(m.activationHeader())
	case screenSetupGuide:
		if guide := m.deps.SetupGuide(m.targetID); guide != "" {
			return m.wrap(guide)
		}
		eff := m.deps.EffectiveProviderSettings(m.targetID)
		if m.targetID == enterpriseProviderID {
			return m.wrap(provider.GeminiEnterpriseSetupGuide(eff["project"], eff["engine"]))
		}
		return m.wrap(provider.VertexSetupGuide(eff["project"]))
	}
	return ""
}

// activationHeader builds a descriptive title for the model activation screen
// that shows the provider's display name, wire type, and an OpenRouter note.
func (m Model) activationHeader() string {
	displayID := config.ProviderDisplayID(m.targetID)
	wire := ""
	switch m.targetWire {
	case config.WireFormatGemini:
		wire = " (Gemini native API)"
	case config.WireFormatGeminiEnterprise:
		wire = " (Discovery Engine :streamAssist)"
	case config.WireFormatOpenAIChat:
		wire = " (OpenAI-compatible)"
	case config.WireFormatOpenAIResponses:
		wire = " (OpenAI Responses API)"
	case config.WireFormatAnthropic:
		wire = " (Anthropic Messages API)"
	}
	header := "Activate models on " + displayID + wire
	switch m.targetID {
	case "openrouter":
		header += "\nNote: google/* routes here are OpenRouter endpoints, not native Gemini."
	case "gemini-apikey":
		header += "\nNote: Google AI Studio serves Gemini/Gemma only. For Model Garden (Claude, OpenAI, DeepSeek, Grok), use Vertex AI."
	case vertexProviderID:
		header += "\nNote: Supports Gemini + Model Garden partner models (anthropic/*, openai/*, deepseek-ai/*, mistralai/*, xai/*, endpoints/<id>)."
	}
	return header
}

func (m Model) renderProviderList(entries []ProviderEntry) string {
	dim := m.th.Dim
	if len(entries) == 0 {
		return dim.Render("No providers configured. Press a to add one.")
	}
	labels := make([]string, len(entries))
	for i, p := range entries {
		label := fmt.Sprintf("%s (%s)", p.DisplayID, p.DisplayName)
		if p.IsCustom {
			label += dim.Render(" [custom]")
		}
		labels[i] = label
	}
	return m.renderWindowedRows(labels)
}

// editHeader returns the header block printed above the edit-sheet rows,
// ending in a trailing blank line ("\n\n") so screenBodyFixedLines can count
// its exact newline height.
func (m Model) editHeader() string {
	dim := m.th.Dim
	switch m.targetID {
	case vertexProviderID:
		return fmt.Sprintf("Editing %s (Google Cloud)\n", config.ProviderDisplayID(m.targetID)) +
			dim.Render(m.wrap(vertexSetupHelp)) + "\n\n"
	case enterpriseProviderID:
		return fmt.Sprintf("Editing %s (Gemini Enterprise :streamAssist)\n", config.ProviderDisplayID(m.targetID)) +
			dim.Render(m.wrap(m.enterpriseAuthStatusLine())) + "\n" +
			dim.Render(m.wrap(enterpriseSetupHelp)) + "\n\n"
	default:
		return fmt.Sprintf("Editing %s (%s)\n\n", config.ProviderDisplayID(m.targetID), m.targetWire)
	}
}

func (m Model) enterpriseAuthStatusLine() string {
	status := ""
	if p, ok := m.findProvider(m.targetID); ok {
		status = p.CredentialStatus
	}
	if status == "" {
		if currentValue(m.deps.ProviderSettings(m.targetID, config.ScopeGlobal), "credentialsFile") != "" {
			status = "file"
		} else {
			status = "missing"
		}
	}
	switch status {
	case "file":
		return "Human credentials: user credentials file (credentialsFile) — or gcloud auth application-default login."
	case "adc":
		return "Human credentials: Application Default Credentials active (gcloud auth application-default login)."
	default:
		return "Human credentials: not detected — run gcloud auth application-default login."
	}
}

// renderEdit labels each row with where its value comes from: "= v" when set
// in the selected scope, "(global: v)" when a project view inherits it, and
// "(default: v)" otherwise. In the project view, rows that always save
// globally are tagged so a project edit never silently lands elsewhere.
func (m Model) renderEdit() string {
	dim := m.th.Dim
	header := m.editHeader()
	values := m.deps.ProviderSettings(m.targetID, m.scope())
	var inherited map[string]string
	projectView := m.scopeScreen() && m.scope() == config.ScopeProject
	if projectView {
		inherited = m.deps.ProviderSettings(m.targetID, config.ScopeGlobal)
	}
	eff := m.deps.EffectiveProviderSettings(m.targetID)
	labels := make([]string, len(m.editItems))
	for i, item := range m.editItems {
		label := item.label
		if projectView && globalOnlyItem(item) {
			label += dim.Render(" [global only]")
		}
		switch item.kind {
		case editPreset:
			label += dim.Render("  = " + m.presetLabel())
		case editWireDefn:
			label += dim.Render("  = " + string(m.targetWire))
		case editDefn:
			if values[item.key] != "" {
				label += dim.Render("  = " + values[item.key])
			}
		case editOverride, editEnum, editToggleBool:
			if v := values[item.key]; v != "" {
				label += dim.Render("  = " + v)
			} else if g := inherited[item.key]; g != "" {
				label += dim.Render("  (global: " + g + ")")
			} else if e := eff[item.key]; e != "" {
				label += dim.Render("  (default: " + e + ")")
			}
		}
		labels[i] = label
	}
	return header + m.renderWindowedRows(labels)
}

// globalOnlyItem reports whether an edit-sheet row writes the global file
// whatever scope is selected: credentials, custom definitions, and the
// connection fields a project file is not allowed to change.
func globalOnlyItem(item editItem) bool {
	switch item.kind {
	case editAPIKey, editDefn, editWireDefn, editServiceAccount, editUseADC:
		return true
	case editOverride:
		switch item.key {
		case "baseUrl", "wireFormat", "workspaceId", "project", "location", "credentialsFile", "engine", "assistant", "collection", "dataStores":
			return true
		}
	}
	return false
}

// vertexSetupHelp is the one-time setup a Google Cloud project needs before
// Vertex AI requests succeed. Test connection names whichever step is missing.
const vertexSetupHelp = "Needs the Vertex AI API enabled in the project and the Vertex AI User role " +
	"(roles/aiplatform.user) for the signing account. Sign in with a pasted service account key, " +
	"a key file (credentialsFile), or gcloud auth application-default login. Location defaults to global."

// enterpriseSetupHelp summarizes the human OAuth + Discovery Engine setup
// required to consume a per-user Gemini Enterprise seat license.
const enterpriseSetupHelp = "Uses your human Google login to consume a per-user Gemini Enterprise seat license " +
	"(service accounts cannot hold seat licenses). Needs Discovery Engine API plus " +
	"roles/discoveryengine.agentspaceUser and roles/serviceusage.serviceUsageConsumer."

// presetLabel returns the display label for the provider's current system prompt
// preset, or "custom" when its personality/variant matches no preset.
func (m Model) presetLabel() string {
	id := m.deps.SystemPromptPresetID(m.targetID)
	if p, ok := config.LookupPreset(id); ok {
		return p.Label
	}
	return "custom"
}

func (m Model) renderPicker() string {
	dim := m.th.Dim
	var b strings.Builder
	b.WriteString(m.pickerTitle + "\n\n")
	if len(m.pickerOptions) == 0 {
		b.WriteString(dim.Render("(no options)"))
		return b.String()
	}
	labels := make([]string, len(m.pickerOptions))
	for i, opt := range m.pickerOptions {
		labels[i] = opt.label
	}
	b.WriteString(m.renderWindowedRows(labels))
	return b.String()
}

func (m Model) renderTextEntry(title string) string {
	return title + "\n\n" + m.input.View()
}

// renderAddTemplate lists the provider preset templates plus a Blank entry.
func (m Model) renderAddTemplate() string {
	var b strings.Builder
	b.WriteString("Add provider — choose a template\n\n")
	labels := make([]string, len(m.pickerOptions))
	for i, opt := range m.pickerOptions {
		label := opt.label
		if p, ok := config.LookupProviderPreset(opt.id); ok {
			suffix := string(p.WireFormat)
			label += m.th.Dim.Render("  " + suffix)
		}
		labels[i] = label
	}
	b.WriteString(m.renderWindowedRows(labels))
	return b.String()
}

func (m Model) renderAdd() string {
	var b strings.Builder
	title := "Add custom provider"
	if m.add.presetID != "" {
		title = "Add " + m.add.displayName
	}
	b.WriteString(title + "\n\n")
	b.WriteString(m.th.Dim.Render(m.addSummary()) + "\n\n")
	if m.add.note != "" {
		b.WriteString(m.th.Dim.Render(m.wrap("Note: "+m.add.note)) + "\n\n")
	}
	if m.add.fieldIdx == addFieldWire {
		b.WriteString("Wire format: " + m.renderWireToggle(m.add.wire))
		return b.String()
	}
	b.WriteString(addFieldLabel(m.add.fieldIdx) + "\n" + m.input.View())
	return b.String()
}

func (m Model) addSummary() string {
	parts := []string{}
	if m.add.displayName != "" {
		parts = append(parts, "name="+m.add.displayName)
	}
	if m.add.hostOrURL != "" {
		url := m.add.hostOrURL
		if m.add.port != "" {
			url += ":" + m.add.port
		}
		parts = append(parts, "url="+url)
	}
	if m.add.fieldIdx >= addFieldEnvVar {
		parts = append(parts, "wire="+string(m.add.wire))
	}
	if len(parts) == 0 {
		return "(new provider)"
	}
	return strings.Join(parts, "  ")
}

func (m Model) renderModels(title string, pickable bool) string {
	dim := m.th.Dim
	var b strings.Builder
	b.WriteString(title + "\n\n")
	if m.loading {
		b.WriteString(dim.Render("Connecting and listing models…"))
		return b.String()
	}
	if m.modelsErr != "" {
		b.WriteString(m.th.Error.Render("✗ "+m.modelsErr) + "\n\n")
		b.WriteString(dim.Render("Esc to go back."))
		return b.String()
	}
	if len(m.models) == 0 {
		b.WriteString(dim.Render("No models returned by the endpoint."))
		if pickable {
			b.WriteString("\n" + overlay.Hints(m.th, "Press a to type a model name, or Esc to set one later from the /providers edit sheet."))
		}
		return b.String()
	}
	b.WriteString(m.renderScrollableRows(m.models, nil))
	return strings.TrimRight(b.String(), "\n")
}

func (m Model) renderActivation(title string) string {
	dim := m.th.Dim
	var b strings.Builder
	b.WriteString(title + "\n\n")
	if m.loading {
		b.WriteString(dim.Render("Connecting and listing models…"))
		return b.String()
	}
	if m.modelsErr != "" {
		b.WriteString(m.th.Error.Render(m.wrap("✗ "+m.modelsErr)) + "\n\n")
		if len(m.models) > 0 {
			b.WriteString(overlay.Hints(m.th, "Showing saved models — edit below or press a to add more.") + "\n\n")
		} else {
			b.WriteString(overlay.Hints(m.th, "Press a to add a model name manually, or Esc to go back.") + "\n")
			return b.String()
		}
	}
	if len(m.models) == 0 {
		b.WriteString(dim.Render("No models yet. Press a to add a model name.") + "\n")
		return b.String()
	}
	b.WriteString(overlay.Hints(m.th, "Checked models are active. Space toggles, A all/none, a adds, Enter saves.") + "\n\n")
	b.WriteString(m.renderScrollableRows(m.models, m.checked))
	return strings.TrimRight(b.String(), "\n")
}

// renderWindowedRows renders only the [start,end) slice of pre-built row labels
// that fits the terminal height, with "… N more above/below" indicators.
// Selection highlight uses the absolute index so it tracks m.cursor. Used by the
// row-list screens (provider list, edit sheet, enum picker) so a long list never
// overflows the overlay and pushes the top border off-screen.
func (m Model) renderWindowedRows(labels []string) string {
	total := len(labels)
	if total == 0 {
		return ""
	}
	start, end := m.listWindow(total)
	dim := m.th.Dim
	var b strings.Builder
	if start > 0 {
		b.WriteString(dim.Render(fmt.Sprintf("  … %d more above", start)) + "\n")
	}
	for i := start; i < end; i++ {
		b.WriteString(m.renderRow(labels[i], i == m.cursor) + "\n")
	}
	if end < total {
		b.WriteString(dim.Render(fmt.Sprintf("  … %d more below", total-end)) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// renderScrollableRows renders a window of list rows that fits the terminal height.
func (m Model) renderScrollableRows(labels []string, checked []bool) string {
	total := len(labels)
	if total == 0 {
		return ""
	}
	start, end := m.listWindow(total)
	dim := m.th.Dim
	var b strings.Builder
	if start > 0 {
		b.WriteString(dim.Render(fmt.Sprintf("  … %d more above", start)) + "\n")
	}
	for i := start; i < end; i++ {
		label := labels[i]
		if checked != nil {
			box := "[ ]"
			if i < len(checked) && checked[i] {
				box = "[x]"
			}
			label = box + " " + label
		}
		b.WriteString(m.renderRow(label, i == m.cursor) + "\n")
	}
	if end < total {
		b.WriteString(dim.Render(fmt.Sprintf("  … %d more below", total-end)) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m Model) renderRemove() string {
	name := m.removeTarget
	if p, ok := m.findProvider(m.removeTarget); ok {
		name = p.DisplayName
		if name == "" {
			name = p.ID
		}
	}
	var b strings.Builder
	b.WriteString("Remove provider\n\n")
	fmt.Fprintf(&b, "Provider: %s\n\n", name)
	b.WriteString(m.th.Dim.Render("This removes the provider definition, its instance settings, and its stored API key."))
	return b.String()
}

func (m Model) renderRow(label string, selected bool) string {
	return overlay.Row(m.th, label, selected)
}

func (m Model) renderWireToggle(wire config.WireFormat) string {
	sel := m.th.Accent
	dim := m.th.Dim
	formats := []config.WireFormat{
		config.WireFormatOpenAIChat,
		config.WireFormatOpenAIResponses,
		config.WireFormatAnthropic,
	}
	parts := make([]string, 0, len(formats))
	for _, wf := range formats {
		if wf == wire {
			parts = append(parts, sel.Render("["+string(wf)+"]"))
		} else {
			parts = append(parts, dim.Render(" "+string(wf)+" "))
		}
	}
	return strings.Join(parts, "  ")
}

func addFieldLabel(idx int) string {
	switch idx {
	case addFieldName:
		return "Provider name"
	case addFieldHostOrURL:
		return "URL or host  (e.g. http://127.0.0.1:8000  or  127.0.0.1)"
	case addFieldPort:
		return "Port  (default: 8000)"
	case addFieldEnvVar:
		return "API key env var  (optional)"
	case addFieldAPIKey:
		return "API key  (optional)"
	case addFieldWorkspaceID:
		return "Workspace id  (blank if your key is workspace-scoped)"
	case addFieldIdOverride:
		return "Provider id  (auto-generated — edit to override)"
	}
	return ""
}
