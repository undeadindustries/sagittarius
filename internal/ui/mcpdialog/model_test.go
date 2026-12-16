package mcpdialog

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
)

type fakeDeps struct {
	project      bool
	servers      []ServerEntry
	forms        map[string]ServerForm
	saved        []ServerForm
	savedScopes  []config.SettingScope
	removed      []string
	reloads      int
	oauthStart   OAuthStartInfo
	oauthStartFn func(name string) (OAuthStartInfo, error)
	oauthWaitFn  func(ctx context.Context, flowID string) error
	completed    [][2]string
	cancelled    []string
	loggedOut    []string
	openedURLs   []string
	browserErr   error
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

func (f *fakeDeps) StartOAuth(_ context.Context, name string) (OAuthStartInfo, error) {
	if f.oauthStartFn != nil {
		return f.oauthStartFn(name)
	}
	if f.oauthStart.FlowID != "" {
		return f.oauthStart, nil
	}
	return OAuthStartInfo{
		FlowID:      "flow-1",
		ServerName:  name,
		AuthURL:     "https://mcp.clickup.com/oauth/authorize?state=abc",
		RedirectURL: "http://127.0.0.1:54321/callback",
	}, nil
}

func (f *fakeDeps) WaitOAuth(ctx context.Context, flowID string) error {
	if f.oauthWaitFn != nil {
		return f.oauthWaitFn(ctx, flowID)
	}
	return nil
}

func (f *fakeDeps) CompleteOAuth(_ context.Context, flowID, callbackURL string) error {
	f.completed = append(f.completed, [2]string{flowID, callbackURL})
	return nil
}

func (f *fakeDeps) CancelOAuth(flowID string) {
	f.cancelled = append(f.cancelled, flowID)
}

func (f *fakeDeps) LogoutOAuth(_ context.Context, name string) error {
	f.loggedOut = append(f.loggedOut, name)
	return nil
}

func (f *fakeDeps) OpenBrowser(rawURL string) error {
	f.openedURLs = append(f.openedURLs, rawURL)
	return f.browserErr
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

func TestOAuthSignInCopyPasteCancelAndLogout(t *testing.T) {
	waitBlock := make(chan struct{})
	defer close(waitBlock)

	deps := &fakeDeps{
		project: true,
		servers: []ServerEntry{
			{
				Name:      "clickup",
				Transport: TransportHTTP,
				Status:    "auth_required",
				Editable:  true,
				Source:    "settings",
				Scope:     config.ScopeGlobal,
			},
		},
		forms: map[string]ServerForm{
			"clickup": {Name: "clickup", Transport: TransportHTTP, URL: "https://mcp.clickup.com/mcp"},
		},
		browserErr: ErrBrowserUnavailable,
		oauthWaitFn: func(ctx context.Context, _ string) error {
			select {
			case <-waitBlock:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}

	var copiedText string
	m := New(context.Background(), deps).SetSize(100, 30).WithCopyFn(func(text string) (string, error) {
		copiedText = text
		return "Copied via OSC 52.", nil
	})

	if !strings.Contains(m.View(), "sign-in required") {
		t.Fatalf("expected 'sign-in required' in list view, got:\n%s", m.View())
	}

	// Save result with auth_required surfaces sign-in prompt.
	m, _ = m.Update(saveResultMsg{name: "clickup", adding: true})
	if !strings.Contains(m.info, "OAuth sign-in required") {
		t.Fatalf("expected OAuth sign-in required info after save, got %q", m.info)
	}

	// Press 'o' to start OAuth sign-in.
	m, cmd := m.Update(keyRunes("o"))
	if !m.startingOAuth || cmd == nil {
		t.Fatal("expected startingOAuth=true and batch cmd on 'o'")
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				if startMsg, isStart := sub().(oauthStartResultMsg); isStart {
					m, _ = m.Update(startMsg)
				}
			}
		}
	}
	m, _ = m.Update(oauthBrowserMsg{err: deps.OpenBrowser(m.oauthFlow.AuthURL)})
	if m.screen != screenOAuth {
		t.Fatalf("screen = %v, want screenOAuth", m.screen)
	}
	if !strings.Contains(m.info, "paste the callback URL") {
		t.Fatalf("expected remote browser fallback hint, got %q", m.info)
	}

	// Press 'c' to copy authorization URL.
	var copyCmd tea.Cmd
	m, copyCmd = m.Update(keyRunes("c"))
	if copyCmd == nil {
		t.Fatal("expected copy command on 'c'")
	}
	m, _ = m.Update(copyCmd())
	if copiedText != "https://mcp.clickup.com/oauth/authorize?state=abc" || m.info != "Copied via OSC 52." {
		t.Fatalf("copiedText=%q, info=%q", copiedText, m.info)
	}

	// Press 'p' to paste remote callback URL and press Enter.
	m, _ = m.Update(keyRunes("p"))
	if m.screen != screenOAuthPaste {
		t.Fatalf("screen = %v, want screenOAuthPaste", m.screen)
	}
	m.input.SetValue("http://127.0.0.1:54321/callback?code=xyz&state=abc")
	deps.servers[0].Status = "connected"
	deps.servers[0].HasOAuthToken = true
	deps.servers[0].ToolCount = 5

	var completeBatch tea.Cmd
	m, completeBatch = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if batch, ok := completeBatch().(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				if doneMsg, isDone := sub().(oauthCompleteResultMsg); isDone {
					m, _ = m.Update(doneMsg)
				}
			}
		}
	}
	if m.screen != screenList {
		t.Fatalf("screen after complete = %v, want screenList", m.screen)
	}
	if len(deps.completed) != 1 || deps.completed[0][0] != "flow-1" {
		t.Fatalf("deps.completed = %+v, want flow-1", deps.completed)
	}
	if !strings.Contains(m.info, "Signed in to clickup (5 tools).") {
		t.Fatalf("info after sign-in = %q", m.info)
	}
	if !strings.Contains(m.View(), "oauth") {
		t.Fatalf("expected 'oauth' tag in list view after sign-in, got:\n%s", m.View())
	}

	// Start another OAuth flow and press Esc to cancel.
	m, _ = m.Update(oauthStartResultMsg{info: OAuthStartInfo{FlowID: "flow-2", ServerName: "clickup", AuthURL: "https://mcp.clickup.com/oauth/authorize?state=def"}})
	var cancelCmd tea.Cmd
	m, cancelCmd = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if cancelCmd != nil {
		_ = cancelCmd()
	}
	if m.screen != screenList || len(deps.cancelled) != 1 || deps.cancelled[0] != "flow-2" {
		t.Fatalf("expected flow-2 cancelled and screenList, got screen=%v cancelled=%v", m.screen, deps.cancelled)
	}

	// Press 'O' (Shift+O) to sign out.
	var logoutBatch tea.Cmd
	m, logoutBatch = m.Update(keyRunes("O"))
	if batch, ok := logoutBatch().(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				if outMsg, isOut := sub().(oauthLogoutResultMsg); isOut {
					m, _ = m.Update(outMsg)
				}
			}
		}
	}
	if len(deps.loggedOut) != 1 || deps.loggedOut[0] != "clickup" || m.info != "Signed out of clickup." {
		t.Fatalf("loggedOut=%v, info=%q", deps.loggedOut, m.info)
	}
}
