// Package mcpdialog implements the /mcp server management overlay: a menu-first
// wizard to list, add, edit, enable/disable, and remove MCP servers configured
// in settings.json. Extension-sourced servers are shown read-only. All side
// effects go through Deps so the dialog never imports the agent or slash
// packages (preserves AD-004).
package mcpdialog

import (
	"context"
	"errors"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// ErrBrowserUnavailable reports that automatic system-browser launch was
// skipped because the session runs over SSH or without a local GUI display.
var ErrBrowserUnavailable = errors.New("automatic browser launch unavailable in remote or headless session")

// Transport identifiers for the form transport toggle.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
	TransportSSE   = "sse"
)

// OAuthStartInfo describes an initiated interactive OAuth 2.1 sign-in flow.
type OAuthStartInfo struct {
	FlowID      string
	ServerName  string
	AuthURL     string
	RedirectURL string
	ExpiresAt   time.Time
}

// ServerEntry is a row in the server list.
type ServerEntry struct {
	Name      string
	Transport string
	Detail    string // command or URL summary
	Status    string // connection status text
	LastError string // most recent connection or discovery error, if any
	ToolCount int
	Disabled  bool
	// Editable is false for extension-sourced servers, which can be viewed but
	// not edited or removed.
	Editable bool
	// Source is "settings" or an extension descriptor for display.
	Source string
	// Scope indicates whether this server is defined in global or project settings.
	// Only meaningful when Editable is true (Source == "settings").
	Scope                config.SettingScope
	HasOAuthToken        bool
	HasOAuthClientSecret bool
}

// ServerForm holds the editable string/bool fields for one server. Args, Env,
// and Headers use compact text encodings the adapter parses on save:
//   - Args:    space-separated tokens
//   - Env:     comma-separated K=V pairs
//   - Headers: comma-separated K=V pairs
//
// Bearer and OAuthClientSecret are write-only: they are never read back into
// the form and, when set, are stored in the credentials layer rather than
// settings.json.
type ServerForm struct {
	Name                   string
	Transport              string
	Command                string
	Args                   string
	URL                    string
	Env                    string
	Headers                string
	Bearer                 string
	Timeout                string
	Description            string
	RunsOn                 string // "client" (default) | "host" (stdio only)
	Trust                  bool
	Disabled               bool
	ClearBearer            bool
	ReadOnlyTools          *string
	OAuthClientID          *string
	OAuthClientSecret      string
	ClearOAuthClientSecret bool
	OAuthScopes            *string
	OAuthRedirectPort      *string
	OAuthClientMetadataURL *string
}

// Deps performs the settings and credential side effects the wizard needs.
type Deps interface {
	// ListServers returns every configured server (settings + extension),
	// including HasOAuthToken and HasOAuthClientSecret. It probes the OS
	// keychain, which can block for seconds, so the dialog only calls it
	// from a tea.Cmd goroutine.
	ListServers() []ServerEntry
	// ListServersNoKeychain returns the same list from in-memory settings
	// and MCP runtime state without credential probes (HasOAuthToken and
	// HasOAuthClientSecret are always false). It is cheap enough to call
	// from Update, which must never block.
	ListServersNoKeychain() []ServerEntry
	// GetServer returns the editable form for a server, or ok=false if absent.
	GetServer(name string) (ServerForm, bool)
	// SaveServer adds or replaces a server into the specified scope.
	// originalName is empty when adding; on edit it identifies the existing
	// entry. Persists settings, stores any bearer token, and reloads.
	SaveServer(ctx context.Context, originalName string, form ServerForm, scope config.SettingScope) error
	// RemoveServer deletes a settings-owned server. The implementation
	// auto-detects which scope owns the server and removes it there.
	RemoveServer(ctx context.Context, name string) error
	// SetDisabled toggles a server's disabled flag in the scope that owns it.
	SetDisabled(ctx context.Context, name string, disabled bool) error
	// Reload reconnects servers and rediscovers tools, returning a status line.
	Reload(ctx context.Context) (string, error)
	// ProjectAvailable reports whether the project scope is writable.
	ProjectAvailable() bool
	// StartOAuth begins an interactive OAuth 2.1 Authorization Code + PKCE flow.
	StartOAuth(ctx context.Context, name string) (OAuthStartInfo, error)
	// WaitOAuth blocks until flowID finishes or ctx is cancelled.
	WaitOAuth(ctx context.Context, flowID string) error
	// CompleteOAuth finishes flowID using a manually pasted callback URL.
	CompleteOAuth(ctx context.Context, flowID, callbackURL string) error
	// CancelOAuth aborts flowID and closes its loopback callback listener.
	CancelOAuth(flowID string)
	// LogoutOAuth deletes the stored OAuth token for name and reloads MCP.
	LogoutOAuth(ctx context.Context, name string) error
	// OpenBrowser opens rawURL in the user's local system browser when available.
	OpenBrowser(rawURL string) error
}
