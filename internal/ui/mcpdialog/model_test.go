package mcpdialog

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
)

type fakeDeps struct {
	project     bool
	servers     []ServerEntry
	forms       map[string]ServerForm
	saved       []ServerForm
	savedScopes []config.SettingScope
	removed     []string
	reloads     int
}

func (f *fakeDeps) ListServers() []ServerEntry { return f.servers }

func (f *fakeDeps) GetServer(name string) (ServerForm, bool) {
	form, ok := f.forms[name]
	return form, ok
}

func (f *fakeDeps) SaveServer(_ context.Context, _ string, form ServerForm, scope config.SettingScope) error {
	f.saved = append(f.saved, form)
	f.savedScopes = append(f.savedScopes, scope)
	return nil
}

func (f *fakeDeps) ProjectAvailable() bool { return f.project }

func (f *fakeDeps) RemoveServer(_ context.Context, name string) error {
	f.removed = append(f.removed, name)
	f.servers = nil
	return nil
}

func (f *fakeDeps) SetDisabled(_ context.Context, _ string, _ bool) error { return nil }

func (f *fakeDeps) Reload(context.Context) (string, error) {
	f.reloads++
	return "reloaded", nil
}

func keyRunes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func newFake() *fakeDeps {
	return &fakeDeps{
		project: true,
		servers: []ServerEntry{
			{Name: "demo", Transport: TransportStdio, Editable: true, Source: "settings"},
			{Name: "ext", Transport: TransportHTTP, Editable: false, Source: "extension"},
		},
		forms: map[string]ServerForm{
			"demo": {Name: "demo", Transport: TransportStdio, Command: "echo"},
		},
	}
}

func TestEscClosesFromList(t *testing.T) {
	m := New(context.Background(), newFake())
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m.Done() {
		t.Fatal("esc should close the wizard from the list")
	}
}

func TestAddOpensForm(t *testing.T) {
	m := New(context.Background(), newFake())
	m, _ = m.Update(keyRunes("a"))
	if m.screen != screenForm {
		t.Fatalf("screen = %v, want screenForm", m.screen)
	}
	if !m.adding || m.form.Transport != TransportStdio {
		t.Fatalf("add form not initialized: adding=%v transport=%q", m.adding, m.form.Transport)
	}
}

func TestEnterEditsSettingsServer(t *testing.T) {
	m := New(context.Background(), newFake())
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenForm || m.adding {
		t.Fatalf("expected edit form, got screen=%v adding=%v", m.screen, m.adding)
	}
	if m.form.Command != "echo" {
		t.Fatalf("edit form command = %q, want echo", m.form.Command)
	}
}

func TestExtensionServerNotEditable(t *testing.T) {
	m := New(context.Background(), newFake())
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown}) // move to "ext"
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenList {
		t.Fatalf("extension server should not open an edit form; screen=%v", m.screen)
	}
}

func TestTransportToggleSwapsFields(t *testing.T) {
	m := New(context.Background(), newFake())
	m, _ = m.Update(keyRunes("a")) // add form, stdio
	// stdio: env is passed to the child process; HTTP fields do not apply.
	if !containsField(m.fields, fEnv) {
		t.Fatal("stdio transport should expose the env field")
	}
	if containsField(m.fields, fHeaders) || containsField(m.fields, fBearer) {
		t.Fatal("stdio transport should not expose HTTP fields")
	}
	// fields[1] is fTransport; move cursor to it and toggle.
	m.fieldCursor = 1
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.form.Transport != TransportHTTP {
		t.Fatalf("transport = %q, want http after toggle", m.form.Transport)
	}
	// The HTTP form should expose a URL field.
	if !containsField(m.fields, fURL) {
		t.Fatal("http transport should expose the URL field")
	}
	if containsField(m.fields, fCommand) {
		t.Fatal("http transport should not expose the command field")
	}
	// Env only reaches stdio child processes; showing it for HTTP servers
	// invites HTTP headers to be entered there, where they are never sent.
	if containsField(m.fields, fEnv) {
		t.Fatal("http transport should not expose the env field (inert for HTTP servers)")
	}
	if !containsField(m.fields, fHeaders) {
		t.Fatal("http transport should expose the headers field")
	}
}

func TestDeleteFlow(t *testing.T) {
	deps := newFake()
	m := New(context.Background(), deps)
	m, _ = m.Update(keyRunes("x"))
	if m.screen != screenDelete {
		t.Fatalf("screen = %v, want screenDelete", m.screen)
	}
	m, _ = m.Update(keyRunes("y"))
	if len(deps.removed) != 1 || deps.removed[0] != "demo" {
		t.Fatalf("removed = %v, want [demo]", deps.removed)
	}
}

func TestReloadShowsSpinnerWhileAsync(t *testing.T) {
	deps := newFake()
	m := New(context.Background(), deps)
	m, cmd := m.Update(keyRunes("r"))
	if !m.reloading {
		t.Fatal("expected reloading=true after pressing r")
	}
	if cmd == nil {
		t.Fatal("expected spinner tick command while reloading")
	}
	if deps.reloads != 0 {
		t.Fatalf("reload should be async; reloads = %d before completion", deps.reloads)
	}
	view := m.View()
	if !strings.Contains(view, "Reconnecting MCP servers") {
		t.Fatalf("view should show reload spinner line, got %q", view)
	}

	m2, cmd2 := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m2.reloading || cmd2 != nil {
		t.Fatal("input should be ignored while reloading")
	}

	// Simulate async reload completion.
	deps.reloads++
	m, _ = m.Update(reloadResultMsg{status: "reloaded"})
	if m.reloading {
		t.Fatal("reloading should clear after reloadResultMsg")
	}
	if m.info != "reloaded" {
		t.Fatalf("info = %q, want reloaded", m.info)
	}
}

func TestViewToolsCrossLink(t *testing.T) {
	m := New(context.Background(), newFake())
	m, _ = m.Update(keyRunes("t"))
	if !m.Done() || !m.OpenTools() {
		t.Fatal("t should close the wizard and request the /tools inventory")
	}
}

func TestSaveShowsSpinnerWhileAsync(t *testing.T) {
	deps := newFake()
	m := New(context.Background(), deps)
	m, _ = m.Update(keyRunes("a"))
	m.form.Name = "new"
	m.form.Command = "echo"
	m.rebuildFields()
	m.fieldCursor = len(m.fields) - 1 // Save

	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.saving {
		t.Fatal("expected saving=true after activating Save")
	}
	if cmd == nil {
		t.Fatal("expected spinner tick command while saving")
	}
	view := m.View()
	if !strings.Contains(view, "Saving and reconnecting") {
		t.Fatalf("view should show saving spinner line, got %q", view)
	}

	// Keys are ignored while saving.
	m2, cmd2 := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m2.saving || cmd2 != nil {
		t.Fatal("input should be ignored while saving")
	}

	m, _ = m.Update(saveResultMsg{name: "new", adding: true})
	if m.saving {
		t.Fatal("saving should clear after saveResultMsg")
	}
	if m.screen != screenList {
		t.Fatalf("screen = %v, want list after save", m.screen)
	}
	if m.info != "Server new added." {
		t.Fatalf("info = %q", m.info)
	}
}

func TestAddAndEditForceGlobalScopeWhenProjectUnavailable(t *testing.T) {
	deps := newFake()
	deps.project = false
	deps.servers[0].Scope = config.ScopeProject

	m := New(context.Background(), deps).SetSize(80, 24)
	if m.scopeSel.EffectiveScope() != config.ScopeGlobal || !m.scopeSel.Disabled {
		t.Fatalf("initial scopeSel = %+v, want disabled ScopeGlobal", m.scopeSel)
	}

	// Opening the Add form must keep ScopeGlobal instead of resetting to ScopeProject.
	m, _ = m.Update(keyRunes("a"))
	if strings.Contains(m.View(), "Save to:") {
		t.Fatalf("add form should hide scope selector when project unavailable")
	}
	m.form.Name = "home-srv"
	m.form.Command = "echo"
	m.rebuildFields()
	m.fieldCursor = len(m.fields) - 1 // Save

	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				if res, ok := sub().(saveResultMsg); ok {
					m, _ = m.Update(res)
				}
			}
		}
	}
	if len(deps.savedScopes) != 1 || deps.savedScopes[0] != config.ScopeGlobal {
		t.Fatalf("savedScopes after add = %v, want [global]", deps.savedScopes)
	}

	// Editing a server also coerces to ScopeGlobal when project scope is unavailable.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.scopeSel.EffectiveScope() != config.ScopeGlobal {
		t.Fatalf("edit scope = %v, want ScopeGlobal", m.scopeSel.EffectiveScope())
	}
	if !containsField(m.fields, fRunsOn) {
		t.Fatalf("global stdio form should include fRunsOn field, got %v", m.fields)
	}
}

func containsField(fields []fieldID, id fieldID) bool {
	for _, f := range fields {
		if f == id {
			return true
		}
	}
	return false
}
