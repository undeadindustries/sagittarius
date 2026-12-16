package mcpdialog

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/overlay"
)

// minContentWidth is the MCP wizard's minimum inner width (wider than the shared
// default because its forms need room for URLs and headers).
const minContentWidth = 24

// View renders the MCP server wizard overlay.
func (m Model) View() string {
	if m.saving {
		return m.wrapBox(m.viewSaving())
	}
	if m.reloading {
		return m.wrapBox(m.viewReloading())
	}
	if m.startingOAuth {
		return m.wrapBox(m.viewStartingOAuth())
	}

	switch m.screen {
	case screenForm:
		return m.fitBox(m.formList())
	case screenField:
		return m.wrapBox(m.viewField() + m.statusLines())
	case screenDelete:
		return m.wrapBox(m.viewDelete() + m.statusLines())
	case screenOAuth:
		return m.wrapBox(m.viewOAuth() + m.statusLines())
	case screenOAuthPaste:
		return m.wrapBox(m.viewOAuthPaste() + m.statusLines())
	default:
		return m.fitBox(m.serverList())
	}
}

func (m Model) wrapBox(body string) string {
	return overlay.Frame(m.th, m.width, minContentWidth, body)
}

// fitBox frames a list screen windowed to the terminal height.
func (m Model) fitBox(l overlay.List) string {
	return overlay.FitFrame(m.th, overlay.Box{Width: m.width, Height: m.height, MinWidth: minContentWidth}, l)
}

// statusLines renders the info and error messages for the non-list screens.
func (m Model) statusLines() string {
	var b strings.Builder
	if m.info != "" {
		b.WriteString("\n\n" + m.th.Dim.Render(m.wrap(m.info)))
	}
	if m.errMsg != "" {
		b.WriteString("\n\n" + m.th.Error.Render(m.wrap("✗ "+m.errMsg)))
	}
	return b.String()
}

func (m Model) viewSaving() string {
	var b strings.Builder
	title := "Add MCP Server"
	if !m.adding {
		title = "Edit MCP Server: " + m.originalName
	}
	b.WriteString(overlay.Title(m.th, title) + "\n\n")
	b.WriteString(m.spin.View() + " " + m.th.Dim.Render("Saving and reconnecting MCP servers…"))
	return b.String()
}

func (m Model) viewReloading() string {
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "MCP Servers") + "\n\n")
	b.WriteString(m.spin.View() + " " + m.th.Dim.Render("Reconnecting MCP servers…"))
	return b.String()
}

func (m Model) viewStartingOAuth() string {
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "OAuth Sign-In") + "\n\n")
	b.WriteString(m.spin.View() + " " + m.th.Dim.Render("Discovering OAuth metadata and registering client…"))
	return b.String()
}

func (m Model) viewOAuth() string {
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "OAuth Sign-In: "+m.oauthFlow.ServerName) + "\n\n")
	if m.completingOAuth {
		b.WriteString(m.spin.View() + " " + m.th.Dim.Render("Exchanging authorization code and reconnecting…") + "\n\n")
	} else {
		b.WriteString(m.spin.View() + " " + m.th.Dim.Render("Waiting for browser authorization…") + "\n\n")
	}
	b.WriteString(m.th.Dim.Render("Authorization URL:") + "\n")
	b.WriteString(m.wrap(m.oauthFlow.AuthURL) + "\n\n")
	b.WriteString(m.th.Dim.Render(m.wrap("Remote SSH session? Copy the URL (c), authorize in your local browser, then press p to paste the resulting http://127.0.0.1 callback URL.")))
	b.WriteString("\n\n" + overlay.Hints(m.th, "o open browser • c copy URL • p paste callback URL • Esc cancel"))
	return b.String()
}

func (m Model) viewOAuthPaste() string {
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "Complete OAuth Sign-In: "+m.oauthFlow.ServerName) + "\n\n")
	b.WriteString(m.wrap("Paste the full http://127.0.0.1 callback URL from your browser address bar:") + "\n\n")
	b.WriteString(m.input.View())
	b.WriteString("\n\n" + overlay.Hints(m.th, "Enter complete sign-in • Esc back"))
	return b.String()
}

func (m Model) serverList() overlay.List {
	dim := m.th.Dim
	rows := make([]string, 0, len(m.servers))
	if len(m.servers) == 0 {
		rows = append(rows, dim.Render("No MCP servers configured."))
	}
	for i, srv := range m.servers {
		label := srv.Name
		if meta := m.serverMeta(srv); meta != "" {
			label += dim.Render("  — ") + meta
		}
		rows = append(rows, m.renderRow(label, i == m.listCursor))
	}
	return overlay.List{
		Head:   overlay.Title(m.th, "MCP Servers") + "\n",
		Rows:   rows,
		Foot:   overlay.Foot(m.th, m.info, m.errMsg, "↑/↓ move • Enter edit • a add • o sign in • O sign out • x remove • d disable • r reload • t tools • Esc close"),
		Cursor: m.listCursor,
	}
}

// serverMeta renders the comma-separated tags after a server name. Each tag
// is styled on its own so "sign-in required" can use the warning style: it is
// the one state that needs the user to act, and dim text hides it.
func (m Model) serverMeta(srv ServerEntry) string {
	dim := m.th.Dim
	var tags []string
	if srv.Transport != "" {
		tags = append(tags, dim.Render(srv.Transport))
	}
	switch {
	case srv.Disabled:
		tags = append(tags, dim.Render("disabled"))
	case srv.Status == "auth_required":
		tags = append(tags, m.th.Warning.Render("sign-in required"))
	case srv.Status != "":
		tags = append(tags, dim.Render(srv.Status))
	}
	if srv.HasOAuthToken {
		tags = append(tags, dim.Render("oauth"))
	}
	if srv.ToolCount > 0 {
		tags = append(tags, dim.Render(fmt.Sprintf("%d tools", srv.ToolCount)))
	}
	if !srv.Editable {
		tags = append(tags, dim.Render(srv.Source))
	}
	return strings.Join(tags, dim.Render(", "))
}

func (m Model) formList() overlay.List {
	title := "Add MCP Server"
	if !m.adding {
		title = "Edit MCP Server: " + m.originalName
	}
	head := overlay.Title(m.th, title) + "\n"
	if !m.scopeSel.Disabled {
		head += m.scopeSel.View(m.th) + "\n"
	}
	rows := make([]string, len(m.fields))
	for i, id := range m.fields {
		rows[i] = m.renderRow(m.fieldLabel(id), i == m.fieldCursor)
	}
	return overlay.List{
		Head:   head,
		Rows:   rows,
		Foot:   overlay.Foot(m.th, m.info, m.errMsg, "↑/↓ move • Enter edit/save • Space toggle • Esc back"),
		Cursor: m.fieldCursor,
	}
}

func (m Model) fieldLabel(id fieldID) string {
	switch id {
	case fName:
		return "Name: " + m.valueOrPlaceholder(m.form.Name)
	case fTransport:
		return "Transport: " + m.form.Transport
	case fCommand:
		return "Command: " + m.valueOrPlaceholder(m.form.Command)
	case fArgs:
		return "Args: " + m.valueOrPlaceholder(m.form.Args)
	case fURL:
		return "URL: " + m.valueOrPlaceholder(m.form.URL)
	case fEnv:
		return "Process env (K=V,K=V): " + m.valueOrPlaceholder(m.form.Env)
	case fHeaders:
		return "HTTP headers (K=V,K=V): " + m.valueOrPlaceholder(m.form.Headers)
	case fBearer:
		return "Bearer token: " + m.secretPlaceholder(m.form.Bearer)
	case fReadOnlyTools:
		return "Read-only tool patterns: " + m.valueOrPlaceholder(derefOpt(m.form.ReadOnlyTools))
	case fOAuthClientID:
		return "OAuth client ID (optional): " + m.valueOrPlaceholder(derefOpt(m.form.OAuthClientID))
	case fOAuthClientSecret:
		return "OAuth client secret (optional): " + m.clientSecretPlaceholder()
	case fClearOAuthSecret:
		return "Remove stored client secret: " + boolLabel(m.form.ClearOAuthClientSecret)
	case fOAuthScopes:
		return "OAuth scopes (optional): " + m.valueOrPlaceholder(derefOpt(m.form.OAuthScopes))
	case fOAuthRedirectPort:
		return "OAuth redirect port (optional): " + m.valueOrPlaceholder(derefOpt(m.form.OAuthRedirectPort))
	case fOAuthClientMetadataURL:
		return "OAuth client metadata URL (optional): " + m.valueOrPlaceholder(derefOpt(m.form.OAuthClientMetadataURL))
	case fTimeout:
		return "Timeout ms: " + m.valueOrPlaceholder(m.form.Timeout)
	case fDescription:
		return "Description: " + m.valueOrPlaceholder(m.form.Description)
	case fRunsOn:
		val := m.form.RunsOn
		if strings.TrimSpace(val) == "" {
			val = "client"
		}
		return "Runs on (SSH stdio): " + val
	case fTrust:
		return "Trust (skip confirmations): " + boolLabel(m.form.Trust)
	case fDisabled:
		return "Disabled: " + boolLabel(m.form.Disabled)
	case fSave:
		return "Save"
	}
	return ""
}

func (m Model) valueOrPlaceholder(v string) string {
	if strings.TrimSpace(v) == "" {
		return m.th.Dim.Render("(empty)")
	}
	return v
}

func (m Model) secretPlaceholder(v string) string {
	if strings.TrimSpace(v) == "" {
		return m.th.Dim.Render("(none — stored in keychain)")
	}
	return m.th.Dim.Render("(set — write-only)")
}

// clientSecretPlaceholder describes the client secret row. Unlike the bearer
// row it knows whether a secret is already stored (storedClientSecret), so it
// can tell the user that leaving the field empty keeps it.
func (m Model) clientSecretPlaceholder() string {
	switch {
	case strings.TrimSpace(m.form.OAuthClientSecret) != "":
		return m.secretPlaceholder(m.form.OAuthClientSecret)
	case m.form.ClearOAuthClientSecret:
		return m.th.Dim.Render("(removed on save)")
	case m.storedClientSecret:
		return m.th.Dim.Render("(stored in keychain, leave empty to keep)")
	default:
		return m.secretPlaceholder("")
	}
}

func boolLabel(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func (m Model) viewField() string {
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "Edit field") + "\n\n")
	b.WriteString(m.fieldEditLabel() + "\n\n")
	b.WriteString(m.input.View())
	b.WriteString("\n\n" + overlay.Hints(m.th, "Enter save • Esc cancel"))
	return b.String()
}

func (m Model) fieldEditLabel() string {
	switch m.editing {
	case fArgs:
		return "Space-separated arguments:"
	case fEnv, fHeaders:
		return "Comma-separated K=V pairs:"
	case fBearer:
		return "Bearer token (stored in keychain, not settings.json):"
	case fReadOnlyTools:
		return "Comma-separated tool names or glob patterns (e.g. *_get_*, *_list_*):"
	case fOAuthClientID:
		return "Pre-registered OAuth Client ID (leave empty for Dynamic Client Registration):"
	case fOAuthClientSecret:
		if m.storedClientSecret {
			return "OAuth client secret (stored in keychain, leave empty to keep):"
		}
		return "OAuth Client Secret (stored in keychain, not settings.json):"
	case fOAuthScopes:
		return "Space- or comma-separated OAuth scopes (leave empty for server defaults):"
	case fOAuthRedirectPort:
		return "Fixed loopback callback port (0 or empty for automatic ephemeral port):"
	case fOAuthClientMetadataURL:
		return "HTTPS Client ID Metadata Document URL (CIMD, optional):"
	default:
		return "New value:"
	}
}

func (m Model) viewDelete() string {
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "Remove MCP Server") + "\n\n")
	b.WriteString(m.wrap(fmt.Sprintf("Remove %q? This deletes its settings entry and stored credentials.", m.deleteName)))
	b.WriteString("\n\n" + overlay.Hints(m.th, "y/Enter confirm • n/Esc cancel"))
	return b.String()
}

func (m Model) renderRow(label string, selected bool) string {
	return overlay.Row(m.th, label, selected)
}

func (m Model) wrap(s string) string {
	return ui.WrapText(s, overlay.ContentWidth(m.width, minContentWidth))
}
