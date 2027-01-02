package mcpdialog

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

// fakeDeps is an in-memory Deps. ListServers mimics the real adapter's
// keychain probe: it is counted in keychainLists and is the only list that
// reports HasOAuthToken / HasOAuthClientSecret. ListServersNoKeychain clears
// both flags, exactly like the production in-memory list.
type fakeDeps struct {
	project       bool
	servers       []ServerEntry
	forms         map[string]ServerForm
	saved         []ServerForm
	savedScopes   []config.SettingScope
	removed       []string
	removeErr     error
	disabledCalls []string
	disableErr    error
	reloads       int
	keychainLists int
	oauthStart    OAuthStartInfo
	oauthStartFn  func(name string) (OAuthStartInfo, error)
	oauthWaitFn   func(ctx context.Context, flowID string) error
	completed     [][2]string
	cancelled     []string
	loggedOut     []string
	openedURLs    []string
	browserErr    error
}

func (f *fakeDeps) ListServers() []ServerEntry {
	f.keychainLists++
	return slices.Clone(f.servers)
}

func (f *fakeDeps) ListServersNoKeychain() []ServerEntry {
	out := slices.Clone(f.servers)
	for i := range out {
		out[i].HasOAuthToken = false
		out[i].HasOAuthClientSecret = false
	}
	return out
}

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
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removed = append(f.removed, name)
	f.servers = slices.DeleteFunc(f.servers, func(e ServerEntry) bool { return e.Name == name })
	return nil
}

func (f *fakeDeps) SetDisabled(_ context.Context, name string, disabled bool) error {
	if f.disableErr != nil {
		return f.disableErr
	}
	f.disabledCalls = append(f.disabledCalls, name)
	for i := range f.servers {
		if f.servers[i].Name == name {
			f.servers[i].Disabled = disabled
		}
	}
	return nil
}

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

// newClickUpFake returns deps with one HTTP server that needs OAuth.
func newClickUpFake() *fakeDeps {
	return &fakeDeps{
		project: true,
		servers: []ServerEntry{{
			Name:      "clickup",
			Transport: TransportHTTP,
			Status:    "auth_required",
			Editable:  true,
			Source:    "settings",
			Scope:     config.ScopeGlobal,
		}},
		forms: map[string]ServerForm{
			"clickup": {Name: "clickup", Transport: TransportHTTP, URL: "https://mcp.clickup.com/mcp"},
		},
	}
}

// newModel builds the dialog without running its init command, the state a
// user sees on the very first frame.
func newModel(deps Deps) Model {
	m, _ := New(context.Background(), deps)
	return m
}

// newLoadedModel builds the dialog and applies its async server-list load,
// the steady state after the first background refresh lands.
func newLoadedModel(t *testing.T, deps Deps) Model {
	t.Helper()
	m, cmd := New(context.Background(), deps)
	for _, msg := range runCmd(cmd) {
		m, _ = m.Update(msg)
	}
	return m
}

// runCmd executes cmd and every command nested in a tea.BatchMsg, returning
// all non-nil messages. It mirrors what the Bubble Tea runtime does, minus
// concurrency, so tests exercise the real command closures.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, sub := range batch {
			out = append(out, runCmd(sub)...)
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

// findMsg returns the first message of type T in msgs.
func findMsg[T tea.Msg](t *testing.T, msgs []tea.Msg) T {
	t.Helper()
	for _, msg := range msgs {
		if got, ok := msg.(T); ok {
			return got
		}
	}
	var zero T
	t.Fatalf("no %T among %d messages: %#v", zero, len(msgs), msgs)
	return zero
}

// applyAll feeds every message produced by cmd back into the model.
func applyAll(m Model, cmd tea.Cmd) Model {
	for _, msg := range runCmd(cmd) {
		m, _ = m.Update(msg)
	}
	return m
}

func TestEscClosesFromList(t *testing.T) {
	m := newModel(newFake())
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m.Done() {
		t.Fatal("esc should close the wizard from the list")
	}
}

func TestAddOpensForm(t *testing.T) {
	m := newModel(newFake())
	m, _ = m.Update(keyRunes("a"))
	if m.screen != screenForm {
		t.Fatalf("screen = %v, want screenForm", m.screen)
	}
	if !m.adding || m.form.Transport != TransportStdio {
		t.Fatalf("add form not initialized: adding=%v transport=%q", m.adding, m.form.Transport)
	}
}

func TestEnterEditsSettingsServer(t *testing.T) {
	m := newModel(newFake())
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenForm || m.adding {
		t.Fatalf("expected edit form, got screen=%v adding=%v", m.screen, m.adding)
	}
	if m.form.Command != "echo" {
		t.Fatalf("edit form command = %q, want echo", m.form.Command)
	}
}

func TestExtensionServerNotEditable(t *testing.T) {
	m := newModel(newFake())
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown}) // move to "ext"
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenList {
		t.Fatalf("extension server should not open an edit form; screen=%v", m.screen)
	}
}

func TestTransportToggleSwapsFields(t *testing.T) {
	m := newModel(newFake())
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
	tests := []struct {
		name       string
		removeErr  error
		wantInfo   string
		wantErr    string
		wantRemove []string
		wantCount  int
	}{
		{name: "success", wantInfo: "Removed demo.", wantRemove: []string{"demo"}, wantCount: 1},
		{name: "failure", removeErr: errors.New("settings locked"), wantErr: "settings locked", wantCount: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := newFake()
			deps.removeErr = tc.removeErr
			m := newModel(deps)
			m, _ = m.Update(keyRunes("x"))
			if m.screen != screenDelete {
				t.Fatalf("screen = %v, want screenDelete", m.screen)
			}
			m, cmd := m.Update(keyRunes("y"))
			if len(deps.removed) != 0 {
				t.Fatal("RemoveServer must run in a command, not inline in Update")
			}
			if !m.reloading || m.screen != screenList {
				t.Fatalf("want reloading on list screen, got reloading=%v screen=%v", m.reloading, m.screen)
			}
			m = applyAll(m, cmd)
			if m.reloading {
				t.Fatal("reloading should clear after removeResultMsg")
			}
			if !slices.Equal(deps.removed, tc.wantRemove) {
				t.Fatalf("removed = %v, want %v", deps.removed, tc.wantRemove)
			}
			if m.info != tc.wantInfo || m.errMsg != tc.wantErr {
				t.Fatalf("info=%q errMsg=%q, want info=%q errMsg=%q", m.info, m.errMsg, tc.wantInfo, tc.wantErr)
			}
			if len(m.servers) != tc.wantCount {
				t.Fatalf("servers = %d, want %d", len(m.servers), tc.wantCount)
			}
			if m.listCursor >= max(len(m.servers), 1) {
				t.Fatalf("listCursor %d out of range for %d servers", m.listCursor, len(m.servers))
			}
		})
	}
}

func TestToggleDisabledRunsAsync(t *testing.T) {
	tests := []struct {
		name       string
		disableErr error
		wantInfo   string
		wantErr    string
		wantState  bool
	}{
		{name: "success", wantInfo: "demo disabled.", wantState: true},
		{name: "failure", disableErr: errors.New("write failed"), wantErr: "write failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := newFake()
			deps.disableErr = tc.disableErr
			m := newModel(deps)
			m, cmd := m.Update(keyRunes("d"))
			if len(deps.disabledCalls) != 0 {
				t.Fatal("SetDisabled must run in a command, not inline in Update")
			}
			if !m.reloading || !strings.Contains(m.View(), "Reconnecting MCP servers") {
				t.Fatal("toggle should show the reconnect spinner while SetDisabled runs")
			}
			m = applyAll(m, cmd)
			if m.reloading {
				t.Fatal("reloading should clear after disableResultMsg")
			}
			if m.info != tc.wantInfo || m.errMsg != tc.wantErr {
				t.Fatalf("info=%q errMsg=%q, want info=%q errMsg=%q", m.info, m.errMsg, tc.wantInfo, tc.wantErr)
			}
			if m.servers[0].Disabled != tc.wantState {
				t.Fatalf("servers[0].Disabled = %v, want %v", m.servers[0].Disabled, tc.wantState)
			}
		})
	}
}

func TestReloadShowsSpinnerWhileAsync(t *testing.T) {
	deps := newFake()
	m := newModel(deps)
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

	m = applyAll(m, cmd)
	if deps.reloads != 1 {
		t.Fatalf("reloads = %d, want 1", deps.reloads)
	}
	if m.reloading {
		t.Fatal("reloading should clear after reloadResultMsg")
	}
	if m.info != "reloaded" {
		t.Fatalf("info = %q, want reloaded", m.info)
	}
	if len(m.servers) != 2 {
		t.Fatalf("reload result should carry the refreshed list; servers = %d", len(m.servers))
	}
}

func TestViewToolsCrossLink(t *testing.T) {
	m := newModel(newFake())
	m, _ = m.Update(keyRunes("t"))
	if !m.Done() || !m.OpenTools() {
		t.Fatal("t should close the wizard and request the /tools inventory")
	}
}

func TestSaveShowsSpinnerWhileAsync(t *testing.T) {
	deps := newFake()
	m := newModel(deps)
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

	m = applyAll(m, cmd)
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

	m := newModel(deps).SetSize(80, 24)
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
	m = applyAll(m, cmd)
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

func TestAddDefaultsToGlobalScopeWhenProjectAvailable(t *testing.T) {
	deps := newFake()
	deps.project = true

	m := newModel(deps).SetSize(80, 24)
	if m.scopeSel.EffectiveScope() != config.ScopeGlobal || m.scopeSel.Disabled {
		t.Fatalf("initial scopeSel = %+v, want enabled ScopeGlobal", m.scopeSel)
	}

	m, _ = m.Update(keyRunes("a"))
	if m.scopeSel.EffectiveScope() != config.ScopeGlobal {
		t.Fatalf("add scope = %v, want ScopeGlobal", m.scopeSel.EffectiveScope())
	}
	if !containsField(m.fields, fRunsOn) {
		t.Fatalf("global stdio add form should include fRunsOn field, got %v", m.fields)
	}
}

func containsField(fields []fieldID, id fieldID) bool {
	return slices.Contains(fields, id)
}

// TestNewDefersKeychainListToCommand guards the pure-Update contract: the
// constructor runs on the Update goroutine, so it must use the in-memory list
// and leave the keychain probe to the returned command.
func TestNewDefersKeychainListToCommand(t *testing.T) {
	deps := newClickUpFake()
	deps.servers[0].HasOAuthToken = true
	deps.servers[0].HasOAuthClientSecret = true

	m, cmd := New(context.Background(), deps)
	if deps.keychainLists != 0 {
		t.Fatalf("New probed the keychain %d time(s); it must not", deps.keychainLists)
	}
	if len(m.servers) != 1 || m.servers[0].HasOAuthToken {
		t.Fatalf("first frame should hold the in-memory list without keychain flags, got %+v", m.servers)
	}
	if cmd == nil {
		t.Fatal("New must return a command that loads the full server list")
	}

	msgs := runCmd(cmd)
	if deps.keychainLists != 1 {
		t.Fatalf("init command keychain lists = %d, want 1", deps.keychainLists)
	}
	m, _ = m.Update(findMsg[serversLoadedMsg](t, msgs))
	if !m.servers[0].HasOAuthToken || !m.servers[0].HasOAuthClientSecret {
		t.Fatalf("loaded list should carry keychain flags, got %+v", m.servers[0])
	}
	if !strings.Contains(m.SetSize(100, 30).View(), "oauth") {
		t.Fatal("list should show the oauth tag after the async load")
	}
}

// TestUpdatePathsNeverProbeKeychain drives every list/form action that used to
// call ListServers inline and checks that Update itself never does.
func TestUpdatePathsNeverProbeKeychain(t *testing.T) {
	tests := []struct {
		name string
		keys []tea.KeyMsg
	}{
		{name: "toggle disabled", keys: []tea.KeyMsg{keyRunes("d")}},
		{name: "delete confirm", keys: []tea.KeyMsg{keyRunes("x"), keyRunes("y")}},
		{name: "form esc", keys: []tea.KeyMsg{keyRunes("a"), {Type: tea.KeyEsc}}},
		{name: "reload", keys: []tea.KeyMsg{keyRunes("r")}},
		{name: "sign in", keys: []tea.KeyMsg{keyRunes("o")}},
		{name: "sign out", keys: []tea.KeyMsg{keyRunes("O")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := newClickUpFake()
			deps.servers[0].HasOAuthToken = true
			m := newLoadedModel(t, deps)
			deps.keychainLists = 0

			var cmd tea.Cmd
			for _, k := range tc.keys {
				m, cmd = m.Update(k)
			}
			if deps.keychainLists != 0 {
				t.Fatalf("Update probed the keychain %d time(s)", deps.keychainLists)
			}
			if cmd == nil {
				t.Fatal("action should schedule async work")
			}
		})
	}
}

func TestFormEscKeepsCredentialFlagsUntilRefresh(t *testing.T) {
	deps := newClickUpFake()
	deps.servers[0].HasOAuthToken = true
	m := newLoadedModel(t, deps)

	m, _ = m.Update(keyRunes("a"))
	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.screen != screenList {
		t.Fatalf("screen = %v, want list", m.screen)
	}
	if !m.servers[0].HasOAuthToken {
		t.Fatal("in-memory refresh must carry over the oauth flag to avoid flicker")
	}
	if _, ok := cmd().(serversLoadedMsg); !ok {
		t.Fatal("form esc should schedule a background server-list refresh")
	}
}

// TestStaleServerListsAreDropped covers every way a background list can be
// superseded before it lands.
func TestStaleServerListsAreDropped(t *testing.T) {
	stale := []ServerEntry{{Name: "stale"}}
	tests := []struct {
		name string
		// supersede returns the model after a newer list source took over,
		// plus the token of the refresh that is now stale.
		supersede func(t *testing.T, m Model) (Model, uint64)
	}{
		{
			name: "newer refresh scheduled",
			supersede: func(t *testing.T, m Model) (Model, uint64) {
				old := m.listToken
				m, _ = m.Update(keyRunes("a"))
				m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
				return m, old
			},
		},
		{
			name: "action result applied",
			supersede: func(t *testing.T, m Model) (Model, uint64) {
				old := m.listToken
				m, _ = m.Update(reloadResultMsg{status: "ok", entries: []ServerEntry{{Name: "fresh"}}})
				return m, old
			},
		},
		{
			name: "refresh from a closed dialog instance",
			supersede: func(t *testing.T, m Model) (Model, uint64) {
				other := newModel(newFake())
				return m, other.listToken
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(newFake())
			m, token := tc.supersede(t, m)
			before := slices.Clone(m.servers)
			m, _ = m.Update(serversLoadedMsg{token: token, entries: stale})
			if !slices.EqualFunc(m.servers, before, func(a, b ServerEntry) bool { return a.Name == b.Name }) {
				t.Fatalf("stale list applied: servers = %+v, want %+v", m.servers, before)
			}
		})
	}

	t.Run("current refresh applied", func(t *testing.T) {
		m := newModel(newFake())
		m.listCursor = 1
		m, _ = m.Update(serversLoadedMsg{token: m.listToken, entries: stale})
		if len(m.servers) != 1 || m.servers[0].Name != "stale" {
			t.Fatalf("current refresh not applied: %+v", m.servers)
		}
		if m.listCursor != 0 {
			t.Fatalf("listCursor = %d, want clamped to 0", m.listCursor)
		}
	})
}

// startFlow presses o on the selected server and applies the StartOAuth
// result, returning the model on screenOAuth and the browser/wait batch.
func startFlow(t *testing.T, m Model) (Model, tea.Cmd) {
	t.Helper()
	m, cmd := m.Update(keyRunes("o"))
	if !m.startingOAuth {
		t.Fatal("expected startingOAuth=true on 'o'")
	}
	m, batch := m.Update(findMsg[oauthStartResultMsg](t, runCmd(cmd)))
	if m.screen != screenOAuth || !m.waitingOAuth {
		t.Fatalf("after start: screen=%v waiting=%v, want screenOAuth waiting", m.screen, m.waitingOAuth)
	}
	return m, batch
}

// TestOAuthStartResultRunsBrowserAndWait executes the real batch returned by
// handleOAuthStartResult with a non-blocking WaitOAuth and walks both wait
// outcomes through handleOAuthWaitResult.
func TestOAuthStartResultRunsBrowserAndWait(t *testing.T) {
	const authURL = "https://mcp.clickup.com/oauth/authorize?state=abc"
	tests := []struct {
		name       string
		waitErr    error
		wantInfo   string
		wantErr    string
		wantOAuth  bool
		wantStatus string
	}{
		{
			name:       "success",
			wantInfo:   "Signed in to clickup (5 tools).",
			wantOAuth:  true,
			wantStatus: "connected",
		},
		{
			name:       "failure",
			waitErr:    errors.New("authorization denied"),
			wantErr:    "authorization denied",
			wantStatus: "auth_required",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := newClickUpFake()
			deps.oauthWaitFn = func(_ context.Context, flowID string) error {
				if flowID != "flow-1" {
					t.Errorf("WaitOAuth flowID = %q, want flow-1", flowID)
				}
				if tc.waitErr != nil {
					return tc.waitErr
				}
				// Simulate the token exchange landing before WaitOAuth returns.
				deps.servers[0].Status = "connected"
				deps.servers[0].HasOAuthToken = true
				deps.servers[0].ToolCount = 5
				return nil
			}
			m := newLoadedModel(t, deps).SetSize(100, 30)
			m, batch := startFlow(t, m)
			deps.keychainLists = 0

			msgs := runCmd(batch)
			if !slices.Equal(deps.openedURLs, []string{authURL}) {
				t.Fatalf("openedURLs = %v, want [%s]", deps.openedURLs, authURL)
			}
			browser := findMsg[oauthBrowserMsg](t, msgs)
			wait := findMsg[oauthWaitResultMsg](t, msgs)
			if browser.flowID != "flow-1" || wait.flowID != "flow-1" {
				t.Fatalf("flow IDs: browser=%q wait=%q, want flow-1", browser.flowID, wait.flowID)
			}
			if deps.keychainLists != 1 {
				t.Fatalf("wait command should list servers once off-thread, got %d", deps.keychainLists)
			}

			m, _ = m.Update(browser)
			if m.info != "Opened authorization page in your browser." {
				t.Fatalf("browser info = %q", m.info)
			}

			deps.keychainLists = 0
			m, _ = m.Update(wait)
			if deps.keychainLists != 0 {
				t.Fatal("handleOAuthWaitResult must not probe the keychain")
			}
			if m.screen != screenList || m.waitingOAuth || m.oauthFlow.FlowID != "" {
				t.Fatalf("after wait: screen=%v waiting=%v flow=%q", m.screen, m.waitingOAuth, m.oauthFlow.FlowID)
			}
			if m.info != tc.wantInfo || m.errMsg != tc.wantErr {
				t.Fatalf("info=%q errMsg=%q, want info=%q errMsg=%q", m.info, m.errMsg, tc.wantInfo, tc.wantErr)
			}
			if m.servers[0].HasOAuthToken != tc.wantOAuth || m.servers[0].Status != tc.wantStatus {
				t.Fatalf("server after wait = %+v", m.servers[0])
			}
		})
	}
}

func TestOAuthWaitResultForOtherFlowIgnored(t *testing.T) {
	m := newLoadedModel(t, newClickUpFake())
	m, _ = startFlow(t, m)
	tests := []struct {
		name   string
		flowID string
	}{
		{name: "empty flow", flowID: ""},
		{name: "older flow", flowID: "flow-0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := m.Update(oauthWaitResultMsg{flowID: tc.flowID, err: errors.New("boom")})
			if got.screen != screenOAuth || got.errMsg != "" || !got.waitingOAuth {
				t.Fatalf("stale wait result changed state: screen=%v err=%q waiting=%v", got.screen, got.errMsg, got.waitingOAuth)
			}
		})
	}
}

func TestStaleOAuthBrowserAndCopyIgnored(t *testing.T) {
	const prior = "prior info"
	tests := []struct {
		name      string
		screen    screen
		msg       tea.Msg
		wantInfo  string
		wantError string
	}{
		{name: "browser other flow", screen: screenOAuth, msg: oauthBrowserMsg{flowID: "flow-0"}, wantInfo: prior},
		{name: "browser empty flow", screen: screenOAuth, msg: oauthBrowserMsg{}, wantInfo: prior},
		{name: "browser after leaving", screen: screenList, msg: oauthBrowserMsg{flowID: "flow-1"}, wantInfo: prior},
		{name: "copy other flow", screen: screenOAuth, msg: oauthCopyMsg{flowID: "flow-0", err: errors.New("x")}, wantInfo: prior},
		{name: "copy after leaving", screen: screenList, msg: oauthCopyMsg{flowID: "flow-1", notice: "Copied."}, wantInfo: prior},
		{name: "browser current flow", screen: screenOAuth, msg: oauthBrowserMsg{flowID: "flow-1", err: ErrBrowserUnavailable}, wantInfo: "Copy or open the link below in your browser, then press p to paste the callback URL."},
		{name: "copy current flow on paste screen", screen: screenOAuthPaste, msg: oauthCopyMsg{flowID: "flow-1", notice: "Copied."}, wantInfo: "Copied."},
		{name: "copy failure current flow", screen: screenOAuth, msg: oauthCopyMsg{flowID: "flow-1", err: errors.New("no clipboard")}, wantInfo: prior, wantError: "Clipboard copy failed: no clipboard"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(newClickUpFake())
			m.oauthFlow = OAuthStartInfo{FlowID: "flow-1", ServerName: "clickup"}
			m.screen = tc.screen
			m.info = prior
			m, _ = m.Update(tc.msg)
			if m.info != tc.wantInfo || m.errMsg != tc.wantError {
				t.Fatalf("info=%q errMsg=%q, want info=%q errMsg=%q", m.info, m.errMsg, tc.wantInfo, tc.wantError)
			}
		})
	}
}

func TestOAuthPasteShowsCompletingSpinner(t *testing.T) {
	deps := newClickUpFake()
	m := newLoadedModel(t, deps).SetSize(100, 30)
	m, _ = startFlow(t, m)

	m, _ = m.Update(keyRunes("p"))
	if m.screen != screenOAuthPaste {
		t.Fatalf("screen = %v, want screenOAuthPaste", m.screen)
	}
	m.input.SetValue("http://127.0.0.1:54321/callback?code=xyz&state=abc")
	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.completingOAuth || m.screen != screenOAuth {
		t.Fatalf("after enter: completing=%v screen=%v, want completing on screenOAuth", m.completingOAuth, m.screen)
	}
	if v := m.View(); !strings.Contains(v, "Exchanging authorization code") {
		t.Fatalf("view should show the code-exchange spinner, got:\n%s", v)
	}
	if blocked, c := m.Update(tea.KeyMsg{Type: tea.KeyEsc}); blocked.screen != screenOAuth || c != nil {
		t.Fatal("keys should be ignored while the code exchange runs")
	}

	deps.servers[0].HasOAuthToken = true
	m = applyAll(m, cmd)
	if m.screen != screenList || m.completingOAuth {
		t.Fatalf("after complete: screen=%v completing=%v", m.screen, m.completingOAuth)
	}
	if !m.servers[0].HasOAuthToken {
		t.Fatal("complete result should carry the refreshed list")
	}
}

func TestSignInRequiredUsesWarningStyle(t *testing.T) {
	th := theme.Default()
	th.Warning = lipgloss.NewStyle().Transform(func(s string) string { return "<warn>" + s + "</warn>" })
	m := newModel(newClickUpFake()).SetSize(100, 30).SetTheme(th)
	if v := m.View(); !strings.Contains(v, "<warn>sign-in required</warn>") {
		t.Fatalf("sign-in required should render with the warning style, got:\n%s", v)
	}
}

// openEdit returns a loaded model with the edit form open for the only server.
func openEdit(t *testing.T, deps *fakeDeps) Model {
	t.Helper()
	m := newLoadedModel(t, deps).SetSize(120, 40)
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenForm {
		t.Fatalf("screen = %v, want screenForm", m.screen)
	}
	return m
}

func TestClientSecretToggleVisibility(t *testing.T) {
	tests := []struct {
		name       string
		stored     bool
		adding     bool
		transport  string
		wantToggle bool
		wantLabel  string
	}{
		{name: "edit http with stored secret", stored: true, transport: TransportHTTP, wantToggle: true, wantLabel: "stored in keychain, leave empty to keep"},
		{name: "edit sse with stored secret", stored: true, transport: TransportSSE, wantToggle: true, wantLabel: "stored in keychain, leave empty to keep"},
		{name: "edit http without secret", transport: TransportHTTP, wantLabel: "(none"},
		{name: "edit stdio with stored secret", stored: true, transport: TransportStdio},
		{name: "add http", adding: true, transport: TransportHTTP, wantLabel: "(none"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(newClickUpFake()).SetSize(120, 40)
			m.adding = tc.adding
			m.storedClientSecret = tc.stored
			m.form = ServerForm{Name: "clickup", Transport: tc.transport}
			m.screen = screenForm
			m.rebuildFields()
			if got := containsField(m.fields, fClearOAuthSecret); got != tc.wantToggle {
				t.Fatalf("toggle present = %v, want %v (fields %v)", got, tc.wantToggle, m.fields)
			}
			if tc.wantLabel != "" && !strings.Contains(m.fieldLabel(fOAuthClientSecret), tc.wantLabel) {
				t.Fatalf("secret label = %q, want it to contain %q", m.fieldLabel(fOAuthClientSecret), tc.wantLabel)
			}
		})
	}
}

func TestClientSecretRemoveToggleSaves(t *testing.T) {
	deps := newClickUpFake()
	deps.servers[0].HasOAuthClientSecret = true
	m := openEdit(t, deps)
	if !m.storedClientSecret {
		t.Fatal("edit should track the stored client secret from the loaded list")
	}

	m.fieldCursor = slices.Index(m.fields, fClearOAuthSecret)
	if m.fieldCursor < 0 {
		t.Fatalf("remove toggle missing from fields %v", m.fields)
	}
	m, _ = m.Update(keyRunes(" "))
	if !m.form.ClearOAuthClientSecret {
		t.Fatal("space should turn the remove toggle on")
	}
	if !strings.Contains(m.View(), "Remove stored client secret: yes") || !strings.Contains(m.View(), "(removed on save)") {
		t.Fatalf("form should show the pending removal, got:\n%s", m.View())
	}

	// Typing a replacement secret cancels the removal.
	m.editing = fOAuthClientSecret
	m.applyFieldValue(fOAuthClientSecret, "new-secret")
	if m.form.ClearOAuthClientSecret {
		t.Fatal("entering a new secret should clear the remove toggle")
	}
	// Turning removal back on discards the typed secret.
	m, _ = m.Update(keyRunes(" "))
	if !m.form.ClearOAuthClientSecret || m.form.OAuthClientSecret != "" {
		t.Fatalf("remove toggle should discard the typed secret: clear=%v secret=%q", m.form.ClearOAuthClientSecret, m.form.OAuthClientSecret)
	}

	m.fieldCursor = slices.Index(m.fields, fSave)
	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_ = applyAll(m, cmd)
	if len(deps.saved) != 1 || !deps.saved[0].ClearOAuthClientSecret || deps.saved[0].OAuthClientSecret != "" {
		t.Fatalf("saved = %+v, want ClearOAuthClientSecret with empty secret", deps.saved)
	}
}

func TestClientSecretClearResetWhenTransportLeavesHTTP(t *testing.T) {
	deps := newClickUpFake()
	deps.servers[0].HasOAuthClientSecret = true
	m := openEdit(t, deps)
	m.form.ClearOAuthClientSecret = true
	m.form.Transport = TransportStdio
	m.rebuildFields()
	if m.form.ClearOAuthClientSecret {
		t.Fatal("a hidden remove toggle must not stay armed")
	}
}

// TestStoredSecretPickedUpWhenListLoadsLate covers opening the edit form
// before the first keychain-backed list arrives.
func TestStoredSecretPickedUpWhenListLoadsLate(t *testing.T) {
	deps := newClickUpFake()
	deps.servers[0].HasOAuthClientSecret = true
	m, initCmd := New(context.Background(), deps)
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.storedClientSecret || containsField(m.fields, fClearOAuthSecret) {
		t.Fatal("in-memory list cannot know about the stored secret yet")
	}
	m = applyAll(m, initCmd)
	if !m.storedClientSecret || !containsField(m.fields, fClearOAuthSecret) {
		t.Fatal("late list load should enable the stored-secret label and toggle")
	}
}

func TestOAuthSignInCopyPasteCancelAndLogout(t *testing.T) {
	deps := newClickUpFake()
	deps.browserErr = ErrBrowserUnavailable

	var copiedText string
	m := newLoadedModel(t, deps).SetSize(100, 30).WithCopyFn(func(text string) (string, error) {
		copiedText = text
		return "Copied via OSC 52.", nil
	})

	if !strings.Contains(m.View(), "sign-in required") {
		t.Fatalf("expected 'sign-in required' in list view, got:\n%s", m.View())
	}

	// Save result with auth_required surfaces sign-in prompt.
	m, _ = m.Update(saveResultMsg{name: "clickup", adding: true, entries: deps.ListServers()})
	if !strings.Contains(m.info, "OAuth sign-in required") {
		t.Fatalf("expected OAuth sign-in required info after save, got %q", m.info)
	}

	// Press 'o' to start OAuth sign-in and run the real browser/wait batch.
	// Hold the wait result back to model the browser round trip still
	// being in progress.
	m, batch := startFlow(t, m)
	msgs := runCmd(batch)
	heldWait := findMsg[oauthWaitResultMsg](t, msgs)
	m, _ = m.Update(findMsg[oauthBrowserMsg](t, msgs))
	if !strings.Contains(m.info, "paste the callback URL") {
		t.Fatalf("expected remote browser fallback hint, got %q", m.info)
	}

	// Press 'c' to copy authorization URL.
	m, copyCmd := m.Update(keyRunes("c"))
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

	m, completeBatch := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = applyAll(m, completeBatch)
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

	// The held wait result for the finished flow must be ignored.
	afterWait, _ := m.Update(heldWait)
	if afterWait.info != m.info || afterWait.errMsg != "" {
		t.Fatalf("late wait result changed state: info=%q err=%q", afterWait.info, afterWait.errMsg)
	}

	// Start another OAuth flow and press Esc to cancel.
	m, _ = m.Update(oauthStartResultMsg{info: OAuthStartInfo{FlowID: "flow-2", ServerName: "clickup", AuthURL: "https://mcp.clickup.com/oauth/authorize?state=def"}})
	var cancelCmd tea.Cmd
	m, cancelCmd = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	_ = runCmd(cancelCmd)
	if m.screen != screenList || len(deps.cancelled) != 1 || deps.cancelled[0] != "flow-2" {
		t.Fatalf("expected flow-2 cancelled and screenList, got screen=%v cancelled=%v", m.screen, deps.cancelled)
	}

	// Press 'O' (Shift+O) to sign out.
	deps.servers[0].HasOAuthToken = false
	m, logoutBatch := m.Update(keyRunes("O"))
	m = applyAll(m, logoutBatch)
	if len(deps.loggedOut) != 1 || deps.loggedOut[0] != "clickup" || m.info != "Signed out of clickup." {
		t.Fatalf("loggedOut=%v, info=%q", deps.loggedOut, m.info)
	}
	if m.servers[0].HasOAuthToken {
		t.Fatal("logout result should carry the refreshed list")
	}
}
