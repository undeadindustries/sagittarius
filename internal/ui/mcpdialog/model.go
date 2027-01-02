package mcpdialog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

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
	fClearOAuthSecret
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
	// listToken identifies the only server-list refresh whose result may
	// still be applied; see nextListToken.
	listToken uint64

	// form state
	adding       bool
	originalName string
	form         ServerForm
	fields       []fieldID
	fieldCursor  int
	// storedClientSecret records that the server being edited already has
	// an OAuth client secret in the keychain. ServerForm never carries the
	// secret itself (write-only), so this flag is the only way the form can
	// say "leave empty to keep" and offer the remove toggle.
	storedClientSecret bool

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

// Async result messages that change server state carry entries: the full
// server list (including keychain-derived flags) computed inside the command
// goroutine after the action finished. Update installs it without touching
// the keychain. entries is nil when the action failed.

type saveResultMsg struct {
	err     error
	adding  bool
	name    string
	entries []ServerEntry
}

type reloadResultMsg struct {
	err     error
	status  string
	entries []ServerEntry
}

type removeResultMsg struct {
	name    string
	err     error
	entries []ServerEntry
}

type disableResultMsg struct {
	name     string
	disabled bool
	err      error
	entries  []ServerEntry
}

type oauthStartResultMsg struct {
	info OAuthStartInfo
	err  error
}

type oauthWaitResultMsg struct {
	flowID     string
	serverName string
	err        error
	entries    []ServerEntry
}

type oauthCompleteResultMsg struct {
	flowID     string
	serverName string
	err        error
	entries    []ServerEntry
}

// oauthBrowserMsg and oauthCopyMsg carry the flow they were issued for so a
// late result from a cancelled or finished flow cannot overwrite the status
// line of a newer one.
type oauthBrowserMsg struct {
	flowID string
	err    error
}

type oauthCopyMsg struct {
	flowID string
	notice string
	err    error
}

type oauthLogoutResultMsg struct {
	serverName string
	err        error
	entries    []ServerEntry
}

// serversLoadedMsg delivers a background ListServers result. token must match
// Model.listToken or the result is stale and dropped.
type serversLoadedMsg struct {
	token   uint64
	entries []ServerEntry
}

// listTokenSeq is process-wide rather than per Model so a refresh launched by
// a dialog that was closed and reopened can never match the new instance's
// token.
var listTokenSeq atomic.Uint64

// nextListToken returns a fresh, never-reused refresh token.
func nextListToken() uint64 { return listTokenSeq.Add(1) }

// New constructs the MCP server wizard. The first frame uses the in-memory
// server list because ListServers probes the OS keychain, which can block for
// seconds on a locked keyring. The returned command loads the full list off
// the Update goroutine; the caller must run it.
func New(ctx context.Context, deps Deps) (Model, tea.Cmd) {
	m := Model{
		deps:     deps,
		ctx:      ctx,
		th:       theme.Default(),
		screen:   screenList,
		spin:     newDialogSpinner(theme.Default()),
		scopeSel: scopedialog.NewScopeSelectorFor(config.ScopeGlobal, deps.ProjectAvailable()),
	}
	m.servers = deps.ListServersNoKeychain()
	cmd := m.scheduleRefresh()
	return m, cmd
}

// scheduleRefresh returns a command that loads the full server list in the
// background. It rotates listToken so any refresh already in flight is
// treated as stale when it lands.
func (m *Model) scheduleRefresh() tea.Cmd {
	m.listToken = nextListToken()
	return listServersCmd(m.deps, m.listToken)
}

func listServersCmd(deps Deps, token uint64) tea.Cmd {
	return func() tea.Msg {
		return serversLoadedMsg{token: token, entries: deps.ListServers()}
	}
}

// applyServers installs a list computed after an action completed. A refresh
// still in flight may have sampled state from before that action, so its
// token is invalidated.
func (m *Model) applyServers(entries []ServerEntry) {
	m.listToken = nextListToken()
	m.servers = entries
	m.clampListCursor()
}

// refreshFromMemory re-reads the in-memory server list for synchronous user
// actions and schedules a background keychain refresh. Credential flags from
// the previous list are carried over so the "oauth" badge does not flicker
// off until the refresh lands.
func (m *Model) refreshFromMemory() tea.Cmd {
	m.servers = carryCredentialFlags(m.deps.ListServersNoKeychain(), m.servers)
	m.clampListCursor()
	return m.scheduleRefresh()
}

// carryCredentialFlags returns a copy of fresh with HasOAuthToken and
// HasOAuthClientSecret copied from same-named entries in prev.
func carryCredentialFlags(fresh, prev []ServerEntry) []ServerEntry {
	out := slices.Clone(fresh)
	if len(prev) == 0 {
		return out
	}
	byName := make(map[string]ServerEntry, len(prev))
	for _, e := range prev {
		byName[e.Name] = e
	}
	for i := range out {
		if old, ok := byName[out[i].Name]; ok {
			out[i].HasOAuthToken = old.HasOAuthToken
			out[i].HasOAuthClientSecret = old.HasOAuthClientSecret
		}
	}
	return out
}

func (m *Model) clampListCursor() {
	if m.listCursor >= len(m.servers) {
		m.listCursor = max(len(m.servers)-1, 0)
	}
	if m.listCursor < 0 {
		m.listCursor = 0
	}
}

// handleServersLoaded applies a background refresh unless a newer refresh or
// action result superseded it. When the edit form is open it also picks up
// the stored-client-secret flag, which the first in-memory list cannot know.
func (m Model) handleServersLoaded(msg serversLoadedMsg) (Model, tea.Cmd) {
	if msg.token != m.listToken {
		return m, nil
	}
	m.servers = msg.entries
	m.clampListCursor()
	if !m.adding && (m.screen == screenForm || m.screen == screenField) {
		for _, srv := range m.servers {
			if srv.Name == m.originalName {
				m.storedClientSecret = srv.HasOAuthClientSecret
				m.rebuildFields()
				break
			}
		}
	}
	return m, nil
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
	case serversLoadedMsg:
		return m.handleServersLoaded(msg)
	case saveResultMsg:
		return m.handleSaveResult(msg)
	case reloadResultMsg:
		return m.handleReloadResult(msg)
	case removeResultMsg:
		return m.handleRemoveResult(msg)
	case disableResultMsg:
		return m.handleDisableResult(msg)
	case oauthStartResultMsg:
		return m.handleOAuthStartResult(msg)
	case oauthWaitResultMsg:
		return m.handleOAuthWaitResult(msg)
	case oauthCompleteResultMsg:
		return m.handleOAuthCompleteResult(msg)
	case oauthBrowserMsg:
		return m.handleOAuthBrowser(msg)
	case oauthCopyMsg:
		return m.handleOAuthCopy(msg)
	case oauthLogoutResultMsg:
		return m.handleLogoutResult(msg)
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

// waitOAuthCmd lists servers after the flow ends on success and failure
// alike: either way the server's auth state may have changed.
func waitOAuthCmd(ctx context.Context, deps Deps, flowID, serverName string) tea.Cmd {
	return func() tea.Msg {
		err := deps.WaitOAuth(ctx, flowID)
		return oauthWaitResultMsg{flowID: flowID, serverName: serverName, err: err, entries: deps.ListServers()}
	}
}

func completeOAuthCmd(ctx context.Context, deps Deps, flowID, serverName, callbackURL string) tea.Cmd {
	return func() tea.Msg {
		err := deps.CompleteOAuth(ctx, flowID, callbackURL)
		msg := oauthCompleteResultMsg{flowID: flowID, serverName: serverName, err: err}
		if err == nil {
			msg.entries = deps.ListServers()
		}
		return msg
	}
}

func cancelOAuthCmd(deps Deps, flowID string) tea.Cmd {
	return func() tea.Msg {
		deps.CancelOAuth(flowID)
		return nil
	}
}

func openBrowserCmd(deps Deps, flowID, rawURL string) tea.Cmd {
	return func() tea.Msg {
		return oauthBrowserMsg{flowID: flowID, err: deps.OpenBrowser(rawURL)}
	}
}

func copyURLCmd(copyFn func(string) (string, error), flowID, text string) tea.Cmd {
	return func() tea.Msg {
		if copyFn != nil {
			notice, err := copyFn(text)
			return oauthCopyMsg{flowID: flowID, notice: notice, err: err}
		}
		if err := clipboard.Copy(text); err != nil {
			return oauthCopyMsg{flowID: flowID, err: err}
		}
		return oauthCopyMsg{flowID: flowID, notice: "Copied authorization URL to clipboard."}
	}
}

func logoutOAuthCmd(ctx context.Context, deps Deps, name string) tea.Cmd {
	return func() tea.Msg {
		err := deps.LogoutOAuth(ctx, name)
		msg := oauthLogoutResultMsg{serverName: name, err: err}
		if err == nil {
			msg.entries = deps.ListServers()
		}
		return msg
	}
}

// isCurrentFlow reports whether a browser/copy result belongs to the flow the
// user is looking at. Results for other flows, or arriving after the user left
// the OAuth screens, are stale.
func (m Model) isCurrentFlow(flowID string) bool {
	if flowID == "" || flowID != m.oauthFlow.FlowID {
		return false
	}
	return m.screen == screenOAuth || m.screen == screenOAuthPaste
}

func (m Model) handleOAuthBrowser(msg oauthBrowserMsg) (Model, tea.Cmd) {
	if !m.isCurrentFlow(msg.flowID) {
		return m, nil
	}
	switch {
	case errors.Is(msg.err, ErrBrowserUnavailable):
		m.info = "Copy or open the link below in your browser, then press p to paste the callback URL."
	case msg.err != nil:
		m.info = "Could not open browser automatically (" + msg.err.Error() + "). Press c to copy the link."
	default:
		m.info = "Opened authorization page in your browser."
	}
	return m, nil
}

func (m Model) handleOAuthCopy(msg oauthCopyMsg) (Model, tea.Cmd) {
	if !m.isCurrentFlow(msg.flowID) {
		return m, nil
	}
	if msg.err != nil {
		m.errMsg = "Clipboard copy failed: " + msg.err.Error()
		return m, nil
	}
	m.errMsg = ""
	m.info = msg.notice
	return m, nil
}

func (m Model) handleLogoutResult(msg oauthLogoutResultMsg) (Model, tea.Cmd) {
	m.reloading = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	m.errMsg = ""
	m.info = fmt.Sprintf("Signed out of %s.", msg.serverName)
	m.applyServers(msg.entries)
	return m, nil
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
		openBrowserCmd(m.deps, msg.info.FlowID, msg.info.AuthURL),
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
	m.applyServers(msg.entries)
	m.screen = screenList
	if msg.err != nil {
		// Drop the browser hint left over from the flow; it no longer applies.
		m.info = ""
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
	m.applyServers(msg.entries)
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
		return m, openBrowserCmd(m.deps, m.oauthFlow.FlowID, m.oauthFlow.AuthURL)
	case "c":
		return m, copyURLCmd(m.copyFn, m.oauthFlow.FlowID, m.oauthFlow.AuthURL)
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
			// Return to the OAuth screen so its view renders the
			// "exchanging authorization code" spinner while the paste
			// input would otherwise sit frozen behind busy().
			m.completingOAuth = true
			m.screen = screenOAuth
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
	m.storedClientSecret = false
	m.fieldCursor = 0
	m.errMsg = ""
	m.info = ""
	// Default new servers to global scope (matching /settings); users can
	// switch to project scope when adding a repo-specific server.
	m.scopeSel = m.scopeSel.WithScope(config.ScopeGlobal)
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
	m.storedClientSecret = srv.HasOAuthClientSecret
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
	// SetDisabled writes settings and reconnects MCP servers, so it runs in a
	// command behind the reconnect spinner rather than inline in Update.
	m.reloading = true
	m.errMsg = ""
	m.info = ""
	return m, tea.Batch(
		m.spin.Tick,
		setDisabledCmd(m.ctx, m.deps, srv.Name, !srv.Disabled),
	)
}

func setDisabledCmd(ctx context.Context, deps Deps, name string, disabled bool) tea.Cmd {
	return func() tea.Msg {
		err := deps.SetDisabled(ctx, name, disabled)
		msg := disableResultMsg{name: name, disabled: disabled, err: err}
		if err == nil {
			msg.entries = deps.ListServers()
		}
		return msg
	}
}

func (m Model) handleDisableResult(msg disableResultMsg) (Model, tea.Cmd) {
	m.reloading = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	state := "enabled"
	if msg.disabled {
		state = "disabled"
	}
	m.info = fmt.Sprintf("%s %s.", msg.name, state)
	m.errMsg = ""
	m.applyServers(msg.entries)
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
		msg := reloadResultMsg{err: err, status: status}
		if err == nil {
			msg.entries = deps.ListServers()
		}
		return msg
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
	m.applyServers(msg.entries)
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
		cmd := m.refreshFromMemory()
		return m, cmd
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
		case fClearOAuthSecret:
			// Removing and replacing are mutually exclusive: the adapter
			// stores a typed secret in preference to clearing.
			m.form.ClearOAuthClientSecret = !m.form.ClearOAuthClientSecret
			if m.form.ClearOAuthClientSecret {
				m.form.OAuthClientSecret = ""
			}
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
		msg := saveResultMsg{err: err, adding: adding, name: form.Name}
		if err == nil {
			msg.entries = deps.ListServers()
		}
		return msg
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
	m.applyServers(msg.entries)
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
		if strings.TrimSpace(value) != "" {
			m.form.ClearOAuthClientSecret = false
		}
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
		// RemoveServer writes settings, deletes keychain entries, and
		// reconnects MCP servers; run it off the Update goroutine.
		m.reloading = true
		m.errMsg = ""
		m.info = ""
		m.screen = screenList
		return m, tea.Batch(
			m.spin.Tick,
			removeServerCmd(m.ctx, m.deps, m.deleteName),
		)
	case "esc", "n":
		m.screen = screenList
		return m, nil
	}
	return m, nil
}

func removeServerCmd(ctx context.Context, deps Deps, name string) tea.Cmd {
	return func() tea.Msg {
		err := deps.RemoveServer(ctx, name)
		msg := removeResultMsg{name: name, err: err}
		if err == nil {
			msg.entries = deps.ListServers()
		}
		return msg
	}
}

func (m Model) handleRemoveResult(msg removeResultMsg) (Model, tea.Cmd) {
	m.reloading = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		return m, nil
	}
	m.info = fmt.Sprintf("Removed %s.", msg.name)
	m.errMsg = ""
	m.applyServers(msg.entries)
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
		)
		if m.offerClearClientSecret() {
			fields = append(fields, fClearOAuthSecret)
		}
		fields = append(
			fields,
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
	if !slices.Contains(fields, fClearOAuthSecret) {
		// Never submit a removal the user can no longer see on screen.
		m.form.ClearOAuthClientSecret = false
	}
	if m.fieldCursor >= len(m.fields) {
		m.fieldCursor = 0
	}
}

// offerClearClientSecret reports whether the form should show the "remove
// stored client secret" toggle: only when editing an HTTP/SSE server that
// already has a secret in the keychain.
func (m Model) offerClearClientSecret() bool {
	if m.adding || !m.storedClientSecret {
		return false
	}
	return m.form.Transport == TransportHTTP || m.form.Transport == TransportSSE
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
	case fTrust, fDisabled, fClearOAuthSecret:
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
