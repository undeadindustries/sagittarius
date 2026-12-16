package mcpdialog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/clipboard"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/ui/overlay"
	"github.com/undeadindustries/sagittarius/internal/ui/scopedialog"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

type screen int

const (
	screenList       screen = iota // server list
	screenForm                     // add/edit field list
	screenField                    // single text/secret field editor
	screenDelete                   // delete confirmation
	screenOAuth                    // interactive OAuth 2.1 browser authorization
	screenOAuthPaste               // paste remote callback URL
)

type fieldID int

const (
	fName fieldID = iota
	fTransport
	fCommand
	fArgs
	fURL
	fEnv
	fHeaders
	fBearer
	fReadOnlyTools
	fOAuthClientID
	fOAuthClientSecret
	fOAuthScopes
	fOAuthRedirectPort
	fOAuthClientMetadataURL
	fTimeout
	fDescription
	fRunsOn
	fTrust
	fDisabled
	fSave
)

type fieldKind int

const (
	kindText fieldKind = iota
	kindSecret
	kindTransport
	kindRunsOn
	kindToggle
	kindAction
)

// Model is the /mcp server management overlay.
type Model struct {
	deps   Deps
	ctx    context.Context
	th     theme.Theme
	copyFn func(text string) (string, error)

	width  int
	height int

	screen     screen
	servers    []ServerEntry
	listCursor int

	// form state
	adding       bool
	originalName string
	form         ServerForm
	fields       []fieldID
	fieldCursor  int

	// scopeSel is shown under the add/edit form title.
	scopeSel scopedialog.ScopeSelector

	// field editor state
	input   textinput.Model
	editing fieldID

	deleteName string

	// OAuth 2.1 flow state
	oauthFlow       OAuthStartInfo
	startingOAuth   bool
	waitingOAuth    bool
	completingOAuth bool

	done      bool
	openTools bool
	status    string
	errMsg    string
	info      string

	saving    bool
	reloading bool
	spin      spinner.Model
}

type saveResultMsg struct {
	err    error
	adding bool
	name   string
}

type reloadResultMsg struct {
	err    error
	status string
}

type oauthStartResultMsg struct {
	info OAuthStartInfo
	err  error
}

type oauthWaitResultMsg struct {
	flowID     string
	serverName string
	err        error
}

type oauthCompleteResultMsg struct {
	flowID     string
	serverName string
	err        error
}

type oauthBrowserMsg struct {
	err error
}

type oauthCopyMsg struct {
	notice string
	err    error
}

type oauthLogoutResultMsg struct {
	serverName string
	err        error
}

// New constructs the MCP server wizard.
func New(ctx context.Context, deps Deps) Model {
	m := Model{
		deps:     deps,
		ctx:      ctx,
		th:       theme.Default(),
		screen:   screenList,
		spin:     newDialogSpinner(theme.Default()),
		scopeSel: scopedialog.NewScopeSelectorFor(config.ScopeProject, deps.ProjectAvailable()),
	}
	m.servers = deps.ListServers()
	return m
}

// WithCopyFn configures a terminal-aware clipboard helper (local clipboard +
// OSC 52 fallback over SSH) used when copying OAuth URLs.
func (m Model) WithCopyFn(fn func(text string) (string, error)) Model {
	m.copyFn = fn
	return m
}

// Done reports whether the dialog has finished and should be removed.
func (m Model) Done() bool { return m.done }

// OpenTools reports whether the dialog asked to switch to the /tools inventory.
func (m Model) OpenTools() bool { return m.openTools }

// Status returns a one-line message to surface after the dialog closes.
func (m Model) Status() string { return m.status }

// SetSize informs the dialog of the terminal dimensions.
func (m Model) SetSize(w, h int) Model {
	m.width = w
	m.height = h
	return m
}

// SetTheme applies the resolved color theme to the overlay.
func (m Model) SetTheme(th theme.Theme) Model {
	m.th = th
	// Copy the style onto the live spinner. Replacing the spinner assigns a
	// new ID, and an in-flight tick is then ignored.
	m.spin.Style = newDialogSpinner(th).Style
	overlay.StyleTextInput(&m.input, th)
	return m
}

// Update advances the wizard for one message.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !m.spinActive() {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case saveResultMsg:
		return m.handleSaveResult(msg)
	case reloadResultMsg:
		return m.handleReloadResult(msg)
	case oauthStartResultMsg:
		return m.handleOAuthStartResult(msg)
	case oauthWaitResultMsg:
		return m.handleOAuthWaitResult(msg)
	case oauthCompleteResultMsg:
		return m.handleOAuthCompleteResult(msg)
	case oauthBrowserMsg:
		if errors.Is(msg.err, ErrBrowserUnavailable) {
			m.info = "Copy or open the link below in your browser, then press p to paste the callback URL."
		} else if msg.err != nil {
			m.info = "Could not open browser automatically (" + msg.err.Error() + ") — press c to copy the link."
		} else {
			m.info = "Opened authorization page in your browser."
		}
		return m, nil
	case oauthCopyMsg:
		if msg.err != nil {
			m.errMsg = "Clipboard copy failed: " + msg.err.Error()
		} else {
			m.errMsg = ""
			m.info = msg.notice
		}
		return m, nil
	case oauthLogoutResultMsg:
		m.reloading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.info = fmt.Sprintf("Signed out of %s.", msg.serverName)
		m.servers = m.deps.ListServers()
		return m, nil
	}

	if m.busy() {
		return m, nil
	}

	if m.screen == screenField {
		return m.updateField(msg)
	}
	if m.screen == screenOAuthPaste {
		return m.updateOAuthPaste(msg)
	}
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	switch m.screen {
	case screenList:
		return m.updateList(key)
	case screenForm:
		return m.updateForm(key)
	case screenDelete:
		return m.updateDelete(key)
	case screenOAuth:
		return m.updateOAuth(key)
	}
	return m, nil
}

func (m Model) updateList(key tea.KeyMsg) (Model, tea.Cmd) {
	switch key.String() {
	case "esc", "q":
		m.done = true
		return m, nil
	case "up", "k":
		m.listCursor = wrapDec(m.listCursor, len(m.servers))
		return m, nil
	case "down", "j":
		m.listCursor = wrapInc(m.listCursor, len(m.servers))
		return m, nil
	case "a":
		m.startAdd()
		return m, nil
	case "enter":
		return m.startEdit()
	case "x":
		return m.startDelete()
	case "d":
		return m.toggleDisabled()
	case "r":
		return m.reload()
	case "o":
		return m.startOAuth()
	case "O":
		return m.logoutOAuth()
	case "t":
		m.openTools = true
		m.done = true
		return m, nil
	}
	return m, nil
}

func (m Model) startOAuth() (Model, tea.Cmd) {
	srv, ok := m.currentServer()
	if !ok {
		return m, nil
	}
	if srv.Transport != TransportHTTP && srv.Transport != TransportSSE {
		m.errMsg = ""
		m.info = fmt.Sprintf("%s uses stdio transport and does not use OAuth.", srv.Name)
		return m, nil
	}
	if srv.Disabled {
		m.errMsg = ""
		m.info = fmt.Sprintf("%s is disabled — press d to enable it before signing in.", srv.Name)
		return m, nil
	}
	m.startingOAuth = true
	m.errMsg = ""
	m.info = ""
	return m, tea.Batch(
		m.spin.Tick,
		startOAuthCmd(m.ctx, m.deps, srv.Name),
	)
}

func (m Model) logoutOAuth() (Model, tea.Cmd) {
	srv, ok := m.currentServer()
	if !ok {
		return m, nil
	}
	if !srv.HasOAuthToken {
		m.errMsg = ""
		m.info = fmt.Sprintf("%s has no stored OAuth token.", srv.Name)
		return m, nil
	}
	m.reloading = true
	m.errMsg = ""
	m.info = ""
	return m, tea.Batch(
		m.spin.Tick,
		logoutOAuthCmd(m.ctx, m.deps, srv.Name),
	)
}

func startOAuthCmd(ctx context.Context, deps Deps, name string) tea.Cmd {
	return func() tea.Msg {
		info, err := deps.StartOAuth(ctx, name)
		return oauthStartResultMsg{info: info, err: err}
	}
}

func waitOAuthCmd(ctx context.Context, deps Deps, flowID, serverName string) tea.Cmd {
	return func() tea.Msg {
		err := deps.WaitOAuth(ctx, flowID)
		return oauthWaitResultMsg{flowID: flowID, serverName: serverName, err: err}
	}
}

func completeOAuthCmd(ctx context.Context, deps Deps, flowID, serverName, callbackURL string) tea.Cmd {
	return func() tea.Msg {
		err := deps.CompleteOAuth(ctx, flowID, callbackURL)
		return oauthCompleteResultMsg{flowID: flowID, serverName: serverName, err: err}
	}
}

func cancelOAuthCmd(deps Deps, flowID string) tea.Cmd {
	return func() tea.Msg {
		deps.CancelOAuth(flowID)
		return nil
	}
}

func openBrowserCmd(deps Deps, rawURL string) tea.Cmd {
	return func() tea.Msg {
		return oauthBrowserMsg{err: deps.OpenBrowser(rawURL)}
	}
}

func copyURLCmd(copyFn func(string) (string, error), text string) tea.Cmd {
	return func() tea.Msg {
		if copyFn != nil {
			notice, err := copyFn(text)
			return oauthCopyMsg{notice: notice, err: err}
		}
		if err := clipboard.Copy(text); err != nil {
			return oauthCopyMsg{err: err}
		}
		return oauthCopyMsg{notice: "Copied authorization URL to clipboard."}
	}
}

func logoutOAuthCmd(ctx context.Context, deps Deps, name string) tea.Cmd {
	return func() tea.Msg {
		err := deps.LogoutOAuth(ctx, name)
		return oauthLogoutResultMsg{serverName: name, err: err}
	}
}

func (m Model) handleOAuthStartResult(msg oauthStartResultMsg) (Model, tea.Cmd) {
	m.startingOAuth = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	m.oauthFlow = msg.info
	m.waitingOAuth = true
	m.errMsg = ""
	m.info = ""
	m.screen = screenOAuth
	return m, tea.Batch(
		m.spin.Tick,
		openBrowserCmd(m.deps, msg.info.AuthURL),
		waitOAuthCmd(m.ctx, m.deps, msg.info.FlowID, msg.info.ServerName),
	)
}

func (m Model) handleOAuthWaitResult(msg oauthWaitResultMsg) (Model, tea.Cmd) {
	if msg.flowID == "" || msg.flowID != m.oauthFlow.FlowID {
		return m, nil
	}
	m.waitingOAuth = false
	m.completingOAuth = false
	m.oauthFlow = OAuthStartInfo{}
	m.servers = m.deps.ListServers()
	m.screen = screenList
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	m.errMsg = ""
	m.info = m.signedInSummary(msg.serverName)
	return m, nil
}

func (m Model) handleOAuthCompleteResult(msg oauthCompleteResultMsg) (Model, tea.Cmd) {
	if msg.flowID == "" || msg.flowID != m.oauthFlow.FlowID {
		return m, nil
	}
	m.completingOAuth = false
	if msg.err != nil {
		// Keep screenOAuth active when the pasted string was malformed so the
		// user can paste again; if the flow itself failed terminally, WaitOAuth
		// will deliver the terminal transition.
		m.errMsg = msg.err.Error()
		m.screen = screenOAuth
		return m, nil
	}
	m.waitingOAuth = false
	m.oauthFlow = OAuthStartInfo{}
	m.servers = m.deps.ListServers()
	m.screen = screenList
	m.errMsg = ""
	m.info = m.signedInSummary(msg.serverName)
	return m, nil
}

func (m *Model) signedInSummary(serverName string) string {
	for i, srv := range m.servers {
		if srv.Name == serverName {
			m.listCursor = i
			if srv.ToolCount > 0 {
				return fmt.Sprintf("Signed in to %s (%d tools).", serverName, srv.ToolCount)
			}
			break
		}
	}
	return fmt.Sprintf("Signed in to %s.", serverName)
}

func (m Model) updateOAuth(key tea.KeyMsg) (Model, tea.Cmd) {
	switch key.String() {
	case "esc":
		flowID := m.oauthFlow.FlowID
		m.waitingOAuth = false
		m.completingOAuth = false
		m.oauthFlow = OAuthStartInfo{}
		m.errMsg = ""
		m.info = "OAuth sign-in cancelled."
		m.screen = screenList
		if flowID != "" {
			return m, cancelOAuthCmd(m.deps, flowID)
		}
		return m, nil
	case "o":
		return m, openBrowserCmd(m.deps, m.oauthFlow.AuthURL)
	case "c":
		return m, copyURLCmd(m.copyFn, m.oauthFlow.AuthURL)
	case "p":
		ti := textinput.New()
		ti.CharLimit = 8192
		ti.Prompt = "> "
		ti.Placeholder = "http://127.0.0.1:.../callback?code=...&state=..."
		overlay.StyleTextInput(&ti, m.th)
		ti.Focus()
		m.input = ti
		m.errMsg = ""
		m.screen = screenOAuthPaste
		return m, nil
	}
	return m, nil
}

func (m Model) updateOAuthPaste(msg tea.Msg) (Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok {
		switch key.String() {
		case "esc":
			m.screen = screenOAuth
			return m, nil
		case "enter":
			cbURL := strings.TrimSpace(m.input.Value())
			if cbURL == "" {
				m.errMsg = "Paste the full callback URL from your browser address bar."
				return m, nil
			}
			m.completingOAuth = true
			m.errMsg = ""
			return m, tea.Batch(
				m.spin.Tick,
				completeOAuthCmd(m.ctx, m.deps, m.oauthFlow.FlowID, m.oauthFlow.ServerName, cbURL),
			)
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) startAdd() {
	m.adding = true
	m.originalName = ""
	m.form = ServerForm{Transport: TransportStdio}
	m.fieldCursor = 0
	m.errMsg = ""
	m.info = ""
	// Default new servers to project scope when a project tier is available.
	m.scopeSel = m.scopeSel.WithScope(config.ScopeProject)
	m.rebuildFields()
	m.screen = screenForm
}

func (m Model) startEdit() (Model, tea.Cmd) {
	srv, ok := m.currentServer()
	if !ok {
		return m, nil
	}
	if !srv.Editable {
		m.info = fmt.Sprintf("%s is provided by %s and cannot be edited here.", srv.Name, srv.Source)
		return m, nil
	}
	form, ok := m.deps.GetServer(srv.Name)
	if !ok {
		m.errMsg = fmt.Sprintf("server %q not found", srv.Name)
		return m, nil
	}
	if form.Transport == "" {
		form.Transport = TransportStdio
	}
	m.adding = false
	m.originalName = srv.Name
	m.form = form
	m.fieldCursor = 0
	m.errMsg = ""
	m.info = ""
	// Pre-select the scope the server is currently stored in.
	m.scopeSel = m.scopeSel.WithScope(srv.Scope)
	m.rebuildFields()
	m.screen = screenForm
	return m, nil
}

func (m Model) startDelete() (Model, tea.Cmd) {
	srv, ok := m.currentServer()
	if !ok {
		return m, nil
	}
	if !srv.Editable {
		m.info = fmt.Sprintf("%s is provided by %s and cannot be removed here.", srv.Name, srv.Source)
		return m, nil
	}
	m.deleteName = srv.Name
	m.screen = screenDelete
	return m, nil
}

func (m Model) toggleDisabled() (Model, tea.Cmd) {
	srv, ok := m.currentServer()
	if !ok {
		return m, nil
	}
	if !srv.Editable {
		m.info = fmt.Sprintf("%s is provided by %s and cannot be changed here.", srv.Name, srv.Source)
		return m, nil
	}
	if err := m.deps.SetDisabled(m.ctx, srv.Name, !srv.Disabled); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	state := "enabled"
	if !srv.Disabled {
		state = "disabled"
	}
	m.info = fmt.Sprintf("%s %s.", srv.Name, state)
	m.errMsg = ""
	m.servers = m.deps.ListServers()
	return m, nil
}

func (m Model) reload() (Model, tea.Cmd) {
	if m.busy() {
		return m, nil
	}
	m.reloading = true
	m.errMsg = ""
	return m, tea.Batch(
		m.spin.Tick,
		reloadServerCmd(m.ctx, m.deps),
	)
}

func reloadServerCmd(ctx context.Context, deps Deps) tea.Cmd {
	return func() tea.Msg {
		status, err := deps.Reload(ctx)
		return reloadResultMsg{err: err, status: status}
	}
}

func (m Model) handleReloadResult(msg reloadResultMsg) (Model, tea.Cmd) {
	m.reloading = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	m.info = msg.status
	m.errMsg = ""
	m.servers = m.deps.ListServers()
	return m, nil
}

func (m Model) busy() bool {
	return m.saving || m.reloading || m.startingOAuth || m.completingOAuth
}

func (m Model) spinActive() bool {
	return m.busy() || m.waitingOAuth
}

func (m Model) updateForm(key tea.KeyMsg) (Model, tea.Cmd) {
	if sel, _, taken := m.scopeSel.HandleKey(key); taken {
		m.scopeSel = sel
		m.rebuildFields()
		return m, nil
	}
	switch key.String() {
	case "esc":
		m.screen = screenList
		m.servers = m.deps.ListServers()
		return m, nil
	case "up", "k":
		m.fieldCursor = wrapDec(m.fieldCursor, len(m.fields))
		return m, nil
	case "down", "j":
		m.fieldCursor = wrapInc(m.fieldCursor, len(m.fields))
		return m, nil
	case "enter", " ", "space", "left", "right":
		return m.activateField(key.String())
	}
	return m, nil
}

func (m Model) activateField(keyStr string) (Model, tea.Cmd) {
	if m.fieldCursor < 0 || m.fieldCursor >= len(m.fields) {
		return m, nil
	}
	id := m.fields[m.fieldCursor]
	switch fieldKindOf(id) {
	case kindText, kindSecret:
		if keyStr != "enter" {
			return m, nil
		}
		m.editing = id
		m.input = m.freshFieldInput(id)
		m.screen = screenField
		return m, nil
	case kindTransport:
		m.form.Transport = nextTransport(m.form.Transport)
		m.rebuildFields()
		return m, nil
	case kindRunsOn:
		if m.form.RunsOn == "host" {
			m.form.RunsOn = "client"
		} else {
			m.form.RunsOn = "host"
		}
		return m, nil
	case kindToggle:
		switch id {
		case fTrust:
			m.form.Trust = !m.form.Trust
		case fDisabled:
			m.form.Disabled = !m.form.Disabled
		}
		return m, nil
	case kindAction:
		if keyStr != "enter" {
			return m, nil
		}
		return m.save()
	}
	return m, nil
}

func (m Model) save() (Model, tea.Cmd) {
	if m.saving {
		return m, nil
	}
	m.saving = true
	m.errMsg = ""
	form := m.form
	scope := m.scopeSel.EffectiveScope()
	return m, tea.Batch(
		m.spin.Tick,
		saveServerCmd(m.ctx, m.deps, m.originalName, form, m.adding, scope),
	)
}

func saveServerCmd(ctx context.Context, deps Deps, originalName string, form ServerForm, adding bool, scope config.SettingScope) tea.Cmd {
	return func() tea.Msg {
		err := deps.SaveServer(ctx, originalName, form, scope)
		return saveResultMsg{err: err, adding: adding, name: form.Name}
	}
}

func (m Model) handleSaveResult(msg saveResultMsg) (Model, tea.Cmd) {
	m.saving = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	verb := "added"
	if !msg.adding {
		verb = "updated"
	}
	m.errMsg = ""
	m.servers = m.deps.ListServers()
	savedName := strings.TrimSpace(msg.name)
	needsOAuth := false
	for i, srv := range m.servers {
		if srv.Name == savedName {
			m.listCursor = i
			if srv.Status == "auth_required" && !srv.Disabled {
				needsOAuth = true
			}
			break
		}
	}
	if needsOAuth {
		m.info = fmt.Sprintf("Server %s %s — OAuth sign-in required (press o to sign in).", savedName, verb)
	} else {
		m.info = fmt.Sprintf("Server %s %s.", savedName, verb)
	}
	m.screen = screenList
	return m, nil
}

func newDialogSpinner(th theme.Theme) spinner.Model {
	s := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	if th.Colored {
		s.Style = s.Style.Foreground(th.Accent.GetForeground())
	}
	return s
}

func (m Model) updateField(msg tea.Msg) (Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if ok {
		switch key.String() {
		case "esc":
			m.screen = screenForm
			return m, nil
		case "enter":
			m.applyFieldValue(m.editing, m.input.Value())
			m.screen = screenForm
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) applyFieldValue(id fieldID, value string) {
	switch id {
	case fName:
		m.form.Name = value
	case fCommand:
		m.form.Command = value
	case fArgs:
		m.form.Args = value
	case fURL:
		m.form.URL = value
	case fEnv:
		m.form.Env = value
	case fHeaders:
		m.form.Headers = value
	case fBearer:
		m.form.Bearer = value
	case fReadOnlyTools:
		v := value
		m.form.ReadOnlyTools = &v
	case fOAuthClientID:
		v := value
		m.form.OAuthClientID = &v
	case fOAuthClientSecret:
		m.form.OAuthClientSecret = value
	case fOAuthScopes:
		v := value
		m.form.OAuthScopes = &v
	case fOAuthRedirectPort:
		v := value
		m.form.OAuthRedirectPort = &v
	case fOAuthClientMetadataURL:
		v := value
		m.form.OAuthClientMetadataURL = &v
	case fTimeout:
		m.form.Timeout = value
	case fDescription:
		m.form.Description = value
	}
}

func (m Model) updateDelete(key tea.KeyMsg) (Model, tea.Cmd) {
	switch key.String() {
	case "y", "enter":
		if err := m.deps.RemoveServer(m.ctx, m.deleteName); err != nil {
			m.errMsg = err.Error()
			m.screen = screenList
			return m, nil
		}
		m.info = fmt.Sprintf("Removed %s.", m.deleteName)
		m.errMsg = ""
		m.servers = m.deps.ListServers()
		if m.listCursor >= len(m.servers) {
			m.listCursor = 0
		}
		m.screen = screenList
		return m, nil
	case "esc", "n":
		m.screen = screenList
		return m, nil
	}
	return m, nil
}

func (m *Model) rebuildFields() {
	fields := []fieldID{fName, fTransport}
	switch m.form.Transport {
	case TransportHTTP, TransportSSE:
		fields = append(
			fields,
			fURL,
			fHeaders,
			fBearer,
			fOAuthClientID,
			fOAuthClientSecret,
			fOAuthScopes,
			fOAuthRedirectPort,
			fOAuthClientMetadataURL,
		)
	default:
		// Env is only offered for stdio: it becomes the child process
		// environment and is never sent on HTTP/SSE requests.
		fields = append(fields, fCommand, fArgs, fEnv)
		if m.scopeSel.EffectiveScope() == config.ScopeGlobal {
			fields = append(fields, fRunsOn)
		}
	}
	fields = append(fields, fReadOnlyTools, fTimeout, fDescription, fTrust, fDisabled, fSave)
	m.fields = fields
	if m.fieldCursor >= len(m.fields) {
		m.fieldCursor = 0
	}
}

func (m Model) currentServer() (ServerEntry, bool) {
	if m.listCursor < 0 || m.listCursor >= len(m.servers) {
		return ServerEntry{}, false
	}
	return m.servers[m.listCursor], true
}

func (m Model) freshFieldInput(id fieldID) textinput.Model {
	ti := textinput.New()
	ti.CharLimit = 8192
	ti.Prompt = "> "
	overlay.StyleTextInput(&ti, m.th)
	ti.Focus()
	if fieldKindOf(id) == kindSecret {
		ti.EchoMode = textinput.EchoPassword
		return ti
	}
	ti.SetValue(m.fieldValue(id))
	ti.CursorEnd()
	return ti
}

func derefOpt(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (m Model) fieldValue(id fieldID) string {
	switch id {
	case fName:
		return m.form.Name
	case fCommand:
		return m.form.Command
	case fArgs:
		return m.form.Args
	case fURL:
		return m.form.URL
	case fEnv:
		return m.form.Env
	case fHeaders:
		return m.form.Headers
	case fReadOnlyTools:
		return derefOpt(m.form.ReadOnlyTools)
	case fOAuthClientID:
		return derefOpt(m.form.OAuthClientID)
	case fOAuthScopes:
		return derefOpt(m.form.OAuthScopes)
	case fOAuthRedirectPort:
		return derefOpt(m.form.OAuthRedirectPort)
	case fOAuthClientMetadataURL:
		return derefOpt(m.form.OAuthClientMetadataURL)
	case fTimeout:
		return m.form.Timeout
	case fDescription:
		return m.form.Description
	}
	return ""
}

func fieldKindOf(id fieldID) fieldKind {
	switch id {
	case fTransport:
		return kindTransport
	case fRunsOn:
		return kindRunsOn
	case fTrust, fDisabled:
		return kindToggle
	case fBearer, fOAuthClientSecret:
		return kindSecret
	case fSave:
		return kindAction
	default:
		return kindText
	}
}

func nextTransport(t string) string {
	switch t {
	case TransportStdio:
		return TransportHTTP
	case TransportHTTP:
		return TransportSSE
	default:
		return TransportStdio
	}
}

func wrapInc(i, n int) int {
	if n <= 0 {
		return 0
	}
	return (i + 1) % n
}

func wrapDec(i, n int) int {
	if n <= 0 {
		return 0
	}
	return (i - 1 + n) % n
}
