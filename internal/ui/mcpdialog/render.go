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

	switch m.screen {
	case screenForm:
		return m.fitBox(m.formList())
	case screenField:
		return m.wrapBox(m.viewField() + m.statusLines())
	case screenDelete:
		return m.wrapBox(m.viewDelete() + m.statusLines())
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

func (m Model) serverList() overlay.List {
	dim := m.th.Dim
	rows := make([]string, 0, len(m.servers))
	if len(m.servers) == 0 {
		rows = append(rows, dim.Render("No MCP servers configured."))
	}
	for i, srv := range m.servers {
		label := srv.Name
		meta := []string{}
		if srv.Transport != "" {
			meta = append(meta, srv.Transport)
		}
		if srv.Disabled {
			meta = append(meta, "disabled")
		} else if srv.Status != "" {
			meta = append(meta, srv.Status)
		}
		if srv.ToolCount > 0 {
			meta = append(meta, fmt.Sprintf("%d tools", srv.ToolCount))
		}
		if !srv.Editable {
			meta = append(meta, srv.Source)
		}
		if len(meta) > 0 {
			label += dim.Render("  — " + strings.Join(meta, ", "))
		}
		rows = append(rows, m.renderRow(label, i == m.listCursor))
	}
	return overlay.List{
		Head:   overlay.Title(m.th, "MCP Servers") + "\n",
		Rows:   rows,
		Foot:   overlay.Foot(m.th, m.info, m.errMsg, "↑/↓ move • Enter edit • a add • x remove • d disable • r reload • t tools • Esc close"),
		Cursor: m.listCursor,
	}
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
	default:
		return "New value:"
	}
}

func (m Model) viewDelete() string {
	var b strings.Builder
	b.WriteString(overlay.Title(m.th, "Remove MCP Server") + "\n\n")
	b.WriteString(m.wrap(fmt.Sprintf("Remove %q? This deletes its settings entry and stored bearer token.", m.deleteName)))
	b.WriteString("\n\n" + overlay.Hints(m.th, "y/Enter confirm • n/Esc cancel"))
	return b.String()
}

func (m Model) renderRow(label string, selected bool) string {
	return overlay.Row(m.th, label, selected)
}

func (m Model) wrap(s string) string {
	return ui.WrapText(s, overlay.ContentWidth(m.width, minContentWidth))
}
