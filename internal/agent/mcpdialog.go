package agent

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/clipboard"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
)

// MCPDialogDeps returns the side-effect adapter the /mcp wizard uses. It is
// consumed by the Bubble Tea layer when opening the MCP overlay.
func (a *App) MCPDialogDeps() mcpdialog.Deps {
	return &mcpDialogDeps{baseDialogDeps{app: a}}
}

// mcpDialogDeps implements mcpdialog.Deps over the App's settings, loader,
// runtime catalog, and credential store.
type mcpDialogDeps struct{ baseDialogDeps }

func (d *mcpDialogDeps) settings() *config.Settings { return d.app.deps.Settings }
func (d *mcpDialogDeps) docs() *config.Documents    { return d.app.docs }

// serverScope returns the scope that owns the named server: Project if it is
// defined in the project settings file, Global otherwise.
func (d *mcpDialogDeps) serverScope(name string) config.SettingScope {
	if docs := d.docs(); docs != nil {
		return docs.MCPServerScope(name)
	}
	return config.ScopeGlobal
}

func (d *mcpDialogDeps) ListServers() []mcpdialog.ServerEntry {
	entries := d.ListServersNoKeychain()
	ctx := context.Background()
	for i := range entries {
		if entries[i].Transport == mcpdialog.TransportStdio {
			continue
		}
		if rec, err := credentials.ResolveMCPServerOAuth(ctx, entries[i].Name); err == nil && rec != nil && strings.TrimSpace(rec.AccessToken) != "" {
			entries[i].HasOAuthToken = true
		}
		if sec, err := credentials.ResolveMCPServerOAuthClientSecret(ctx, entries[i].Name); err == nil && strings.TrimSpace(sec) != "" {
			entries[i].HasOAuthClientSecret = true
		}
	}
	return entries
}

// ListServersNoKeychain builds the in-memory MCP server list without probing
// OS keyring or encrypted file storage, allowing daemon RPCs to release session
// locks before performing credential probes.
func (d *mcpDialogDeps) ListServersNoKeychain() []mcpdialog.ServerEntry {
	// Read merged settings (project overrides global via shallow merge).
	docs := d.docs()
	merged := d.settings()
	if docs != nil {
		merged = docs.Merged()
	}

	settingsServers := map[string]config.MCPServerConfig{}
	if merged != nil {
		if got, err := merged.MCPServers(); err == nil {
			settingsServers = got
		}
	}

	// Build a project-server set so we can badge entries with their scope.
	projectServers := map[string]struct{}{}
	if docs != nil && docs.Project != nil {
		if got, err := docs.Project.MCPServers(); err == nil {
			for name := range got {
				projectServers[name] = struct{}{}
			}
		}
	}

	extServers := map[string]config.MCPServerConfig{}
	statusByName := map[string]mcp.ServerState{}
	if d.app.runtime != nil && d.app.runtime.Catalog != nil {
		extServers = d.app.runtime.Catalog.ExtensionLoader().ActiveMCPServers()
		for _, st := range d.app.runtime.Catalog.MCPManager().States() {
			statusByName[st.Name] = st
		}
	}

	entries := make([]mcpdialog.ServerEntry, 0, len(settingsServers)+len(extServers))
	for name, cfg := range settingsServers {
		scope := config.ScopeGlobal
		if _, inProject := projectServers[name]; inProject {
			scope = config.ScopeProject
		}
		e := mcpServerEntry(name, cfg, statusByName[name], true, "settings")
		e.Scope = scope
		entries = append(entries, e)
	}
	for name, cfg := range extServers {
		if _, ok := settingsServers[name]; ok {
			continue // a settings entry of the same name takes precedence
		}
		entries = append(entries, mcpServerEntry(name, cfg, statusByName[name], false, "extension"))
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries
}

func mcpServerEntry(name string, cfg config.MCPServerConfig, state mcp.ServerState, editable bool, source string) mcpdialog.ServerEntry {
	return mcpdialog.ServerEntry{
		Name:      name,
		Transport: mcpTransport(cfg),
		Detail:    mcpDetail(cfg),
		Status:    string(state.Status),
		LastError: state.LastError,
		ToolCount: state.ToolCount,
		Disabled:  cfg.Disabled != nil && *cfg.Disabled,
		Editable:  editable,
		Source:    source,
	}
}

func (d *mcpDialogDeps) GetServer(name string) (mcpdialog.ServerForm, bool) {
	// Read from merged so project-scoped servers are visible too.
	docs := d.docs()
	s := d.settings()
	if docs != nil {
		s = docs.Merged()
	}
	if s == nil {
		return mcpdialog.ServerForm{}, false
	}
	servers, err := s.MCPServers()
	if err != nil {
		return mcpdialog.ServerForm{}, false
	}
	cfg, ok := servers[name]
	if !ok {
		return mcpdialog.ServerForm{}, false
	}
	return formFromConfig(name, cfg), true
}

func (d *mcpDialogDeps) findServerConfig(name string) (config.MCPServerConfig, bool) {
	if name == "" {
		return config.MCPServerConfig{}, false
	}
	docs := d.docs()
	s := d.settings()
	if docs != nil {
		s = docs.Merged()
	}
	if s == nil {
		return config.MCPServerConfig{}, false
	}
	servers, err := s.MCPServers()
	if err != nil {
		return config.MCPServerConfig{}, false
	}
	cfg, ok := servers[name]
	return cfg, ok
}

var secretRefPattern = regexp.MustCompile(`\$\{secret:([^}]+)\}`)

func extractSecretHeaderRefs(headers map[string]string) []string {
	var refs []string
	seen := make(map[string]bool)
	for _, v := range headers {
		matches := secretRefPattern.FindAllStringSubmatch(v, -1)
		for _, m := range matches {
			if len(m) >= 2 {
				name := strings.TrimSpace(m[1])
				if name != "" && !seen[name] {
					seen[name] = true
					refs = append(refs, name)
				}
			}
		}
	}
	return refs
}

func (d *mcpDialogDeps) findServerConfigInScope(scope config.SettingScope, name string) (config.MCPServerConfig, bool) {
	if name == "" {
		return config.MCPServerConfig{}, false
	}
	docs := d.docs()
	if docs == nil {
		return config.MCPServerConfig{}, false
	}
	if scope == config.ScopeProject && !docs.ProjectAvailable() {
		return config.MCPServerConfig{}, false
	}
	doc := d.app.scopeDocument(scope)
	if doc == nil {
		return config.MCPServerConfig{}, false
	}
	servers, err := doc.MCPServers()
	if err != nil {
		return config.MCPServerConfig{}, false
	}
	cfg, ok := servers[name]
	return cfg, ok
}

func (d *mcpDialogDeps) SaveServer(ctx context.Context, originalName string, form mcpdialog.ServerForm, scope config.SettingScope) error {
	return d.saveServer(ctx, originalName, config.ScopeGlobal, false, form, scope)
}

// SaveServerFromScope adds or replaces an MCP server into scope, using
// originalScope to read preserved non-form fields and to clean up the previous
// scope when an existing server moves between Global and Project without
// renaming.
func (d *mcpDialogDeps) SaveServerFromScope(
	ctx context.Context,
	originalName string,
	originalScope config.SettingScope,
	form mcpdialog.ServerForm,
	scope config.SettingScope,
) error {
	return d.saveServer(ctx, originalName, originalScope, true, form, scope)
}

func (d *mcpDialogDeps) saveServer(
	ctx context.Context,
	originalName string,
	originalScope config.SettingScope,
	hasOriginalScope bool,
	form mcpdialog.ServerForm,
	scope config.SettingScope,
) error {
	docs := d.docs()
	if docs == nil {
		return fmt.Errorf("settings not loaded")
	}
	name := strings.TrimSpace(form.Name)
	if name == "" {
		return fmt.Errorf("server name is required")
	}
	cfg, err := configFromForm(form)
	if err != nil {
		return err
	}

	otherScope := config.ScopeGlobal
	if scope == config.ScopeGlobal {
		otherScope = config.ScopeProject
	}
	_, existedInTarget := d.findServerConfigInScope(scope, originalName)
	_, existedInOther := d.findServerConfigInScope(otherScope, originalName)

	var oldHeaders map[string]string
	if originalName != "" {
		var oldCfg config.MCPServerConfig
		var ok bool
		if hasOriginalScope {
			oldCfg, ok = d.findServerConfigInScope(originalScope, originalName)
		}
		if !ok {
			oldCfg, ok = d.findServerConfig(originalName)
		}
		if ok {
			oldHeaders = oldCfg.Headers
			// Preserve settings managed outside the server edit form (the
			// /tools filter toggles, hand-edited stdio cwd, readOnlyTools, and
			// optional OAuth fields omitted by older/minimal callers) so editing
			// unrelated fields never silently resets them.
			cfg.IncludeTools = slices.Clone(oldCfg.IncludeTools)
			cfg.ExcludeTools = slices.Clone(oldCfg.ExcludeTools)
			if form.ReadOnlyTools == nil {
				cfg.ReadOnlyTools = slices.Clone(oldCfg.ReadOnlyTools)
			}
			if (form.Transport == mcpdialog.TransportHTTP || form.Transport == mcpdialog.TransportSSE) && oldCfg.OAuth != nil {
				cfg.OAuth = mergeOAuthConfig(oldCfg.OAuth, cfg.OAuth, form)
			}
			cfg.Cwd = oldCfg.Cwd
		}
	}

	headerSecretsToSet := make(map[string]string)
	for k, v := range cfg.Headers {
		if config.IsInlineSecretHeader(k, v) {
			headerSecretsToSet[k] = v
			cfg.Headers[k] = fmt.Sprintf("${secret:%s}", k)
		}
	}

	renamed := originalName != "" && originalName != name
	if err := d.app.persistScope(scope, func(target *config.Settings) error {
		if renamed {
			_ = target.RemoveMCPServer(originalName)
		}
		return target.SetMCPServer(name, cfg)
	}); err != nil {
		return err
	}
	movedScope := originalName != "" && ((hasOriginalScope && originalScope != scope) || (!hasOriginalScope && !existedInTarget))
	if (renamed || movedScope) && existedInOther {
		// Remove the old entry from the other scope without allocating an
		// absent project document (existedInOther is already false when
		// ProjectAvailable() is false).
		if err := d.app.persistScope(otherScope, func(s *config.Settings) error {
			return s.RemoveMCPServer(originalName)
		}); err != nil {
			return err
		}
	}
	if err := d.persistMCPBearer(ctx, originalName, name, form.Bearer, form.ClearBearer, renamed); err != nil {
		return err
	}
	if err := d.persistMCPHeaderSecrets(ctx, originalName, name, headerSecretsToSet, cfg.Headers, oldHeaders, renamed); err != nil {
		return err
	}
	if err := d.persistMCPOAuthCredentials(ctx, originalName, name, form.Transport, form.OAuthClientSecret, form.ClearOAuthClientSecret, renamed); err != nil {
		return err
	}
	if d.app.deps.Hooks != nil {
		_, err = d.app.deps.Hooks.ReloadMCP(ctx)
		return err
	}
	return nil
}

// persistMCPBearer stores or clears the server's bearer token and, on rename,
// keeps the secret consistent with the new server name: it migrates the
// existing token to the new key when no new secret was entered (unless
// clearBearer was requested), and always clears the stale token keyed under the
// old name so the renamed server stays authenticated and no orphaned secret is
// left behind.
func (d *mcpDialogDeps) persistMCPBearer(ctx context.Context, originalName, name, bearer string, clearBearer, renamed bool) error {
	bearer = strings.TrimSpace(bearer)
	if clearBearer && bearer == "" {
		if err := credentials.DeleteMCPServerBearer(ctx, name); err != nil {
			return fmt.Errorf("server saved but bearer delete failed: %w", err)
		}
		if renamed {
			// Best-effort cleanup; the old key may not have held a token.
			_ = credentials.DeleteMCPServerBearer(ctx, originalName)
		}
		return nil
	}
	if bearer == "" && renamed {
		if existing, err := credentials.ResolveMCPServerBearer(ctx, originalName); err == nil {
			bearer = strings.TrimSpace(existing)
		}
	}
	if bearer != "" {
		if err := credentials.SetMCPServerBearer(ctx, name, bearer); err != nil {
			return fmt.Errorf("server saved but bearer store failed: %w", err)
		}
	}
	if renamed {
		// Best-effort cleanup; the old key may not have held a token.
		_ = credentials.DeleteMCPServerBearer(ctx, originalName)
	}
	return nil
}

func (d *mcpDialogDeps) persistMCPHeaderSecrets(
	ctx context.Context,
	originalName, name string,
	headerSecretsToSet map[string]string,
	newHeaders map[string]string,
	oldHeaders map[string]string,
	renamed bool,
) error {
	for headerName, secretVal := range headerSecretsToSet {
		if err := credentials.SetMCPServerHeaderSecret(ctx, name, headerName, secretVal); err != nil {
			return fmt.Errorf("server saved but header secret store failed: %w", err)
		}
	}

	newRefs := extractSecretHeaderRefs(newHeaders)
	if renamed {
		for _, ref := range newRefs {
			if _, newlySet := headerSecretsToSet[ref]; !newlySet {
				if existing, err := credentials.ResolveMCPServerHeader(ctx, originalName, ref); err == nil && existing != "" {
					if err := credentials.SetMCPServerHeaderSecret(ctx, name, ref, existing); err != nil {
						return fmt.Errorf("server saved but migrating header secret %q failed: %w", ref, err)
					}
				}
			}
		}
		for _, oldRef := range extractSecretHeaderRefs(oldHeaders) {
			_ = credentials.DeleteMCPServerHeader(ctx, originalName, oldRef)
		}
	} else if oldHeaders != nil {
		newRefSet := make(map[string]bool, len(newRefs))
		for _, ref := range newRefs {
			newRefSet[ref] = true
		}
		for _, oldRef := range extractSecretHeaderRefs(oldHeaders) {
			if !newRefSet[oldRef] {
				_ = credentials.DeleteMCPServerHeader(ctx, name, oldRef)
			}
		}
	}

	return nil
}

func (d *mcpDialogDeps) RemoveServer(ctx context.Context, name string) error {
	if d.app == nil || d.docs() == nil {
		return fmt.Errorf("settings not loaded")
	}
	if oldCfg, ok := d.findServerConfig(name); ok {
		for _, ref := range extractSecretHeaderRefs(oldCfg.Headers) {
			_ = credentials.DeleteMCPServerHeader(ctx, name, ref)
		}
	}
	scope := d.serverScope(name)
	if err := d.app.persistScope(scope, func(target *config.Settings) error {
		return target.RemoveMCPServer(name)
	}); err != nil {
		return err
	}
	_ = credentials.DeleteMCPServerBearer(ctx, name)
	_ = credentials.DeleteMCPServerOAuth(ctx, name)
	_ = credentials.DeleteMCPServerOAuthClientSecret(ctx, name)
	if d.app.deps.Hooks != nil {
		_, err := d.app.deps.Hooks.ReloadMCP(ctx)
		return err
	}
	return nil
}

func (d *mcpDialogDeps) SetDisabled(ctx context.Context, name string, disabled bool) error {
	if d.app == nil || d.docs() == nil {
		return fmt.Errorf("settings not loaded")
	}
	scope := d.serverScope(name)
	if err := d.app.persistScope(scope, func(target *config.Settings) error {
		return target.SetMCPServerDisabled(name, disabled)
	}); err != nil {
		return err
	}
	if d.app.deps.Hooks != nil {
		_, err := d.app.deps.Hooks.ReloadMCP(ctx)
		return err
	}
	return nil
}

func (d *mcpDialogDeps) Reload(ctx context.Context) (string, error) {
	return d.app.deps.Hooks.ReloadMCP(ctx)
}

func (d *mcpDialogDeps) persistMCPOAuthCredentials(
	ctx context.Context,
	originalName, name, transport, clientSecret string,
	clearSecret, renamed bool,
) error {
	if transport != mcpdialog.TransportHTTP && transport != mcpdialog.TransportSSE {
		_ = credentials.DeleteMCPServerOAuth(ctx, name)
		_ = credentials.DeleteMCPServerOAuthClientSecret(ctx, name)
		if renamed {
			_ = credentials.DeleteMCPServerOAuth(ctx, originalName)
			_ = credentials.DeleteMCPServerOAuthClientSecret(ctx, originalName)
		}
		return nil
	}

	clientSecret = strings.TrimSpace(clientSecret)
	switch {
	case clearSecret && clientSecret == "":
		if err := credentials.DeleteMCPServerOAuthClientSecret(ctx, name); err != nil {
			return fmt.Errorf("server saved but OAuth client secret delete failed: %w", err)
		}
	case clientSecret != "":
		if err := credentials.SetMCPServerOAuthClientSecret(ctx, name, clientSecret); err != nil {
			return fmt.Errorf("server saved but OAuth client secret store failed: %w", err)
		}
	case renamed:
		if existing, err := credentials.ResolveMCPServerOAuthClientSecret(ctx, originalName); err == nil && strings.TrimSpace(existing) != "" {
			if err := credentials.SetMCPServerOAuthClientSecret(ctx, name, existing); err != nil {
				return fmt.Errorf("server saved but migrating OAuth client secret failed: %w", err)
			}
		}
	}

	if renamed {
		if rec, err := credentials.ResolveMCPServerOAuth(ctx, originalName); err == nil && rec != nil {
			_ = credentials.SetMCPServerOAuth(ctx, name, *rec)
		}
		_ = credentials.DeleteMCPServerOAuth(ctx, originalName)
		_ = credentials.DeleteMCPServerOAuthClientSecret(ctx, originalName)
	}
	return nil
}

func (d *mcpDialogDeps) StartOAuth(ctx context.Context, name string) (mcpdialog.OAuthStartInfo, error) {
	return d.StartOAuthWithReloader(ctx, name, func(rctx context.Context) error {
		if d.app == nil || d.app.deps.Hooks == nil || d.app.runtime == nil {
			return nil
		}
		_, err := d.Reload(rctx)
		return err
	})
}

// StartOAuthWithReloader initiates an OAuth 2.1 flow for name and invokes
// onSuccess once token exchange succeeds. Daemon callers supply an opMu-guarded
// reloader so background callback redemption serializes cleanly with session ops.
func (d *mcpDialogDeps) StartOAuthWithReloader(
	ctx context.Context,
	name string,
	onSuccess func(context.Context) error,
) (mcpdialog.OAuthStartInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return mcpdialog.OAuthStartInfo{}, fmt.Errorf("server name is required")
	}
	cfg, ok := d.findAnyServerConfig(name)
	if !ok {
		return mcpdialog.OAuthStartInfo{}, fmt.Errorf("unknown MCP server %q", name)
	}
	var baseEnv []string
	if d.app != nil && d.app.runtime != nil && d.app.runtime.Catalog != nil && d.app.runtime.Catalog.MCPManager() != nil {
		baseEnv = d.app.runtime.Catalog.MCPManager().ClientEnv()
	}
	start, err := d.app.oauthFlowManager().StartFlow(ctx, mcp.FromSettings(name, cfg), baseEnv, onSuccess)
	if err != nil {
		return mcpdialog.OAuthStartInfo{}, err
	}
	return mcpdialog.OAuthStartInfo{
		FlowID:      start.FlowID,
		ServerName:  start.ServerName,
		AuthURL:     start.AuthURL,
		RedirectURL: start.RedirectURL,
		ExpiresAt:   start.ExpiresAt,
	}, nil
}

func (d *mcpDialogDeps) findAnyServerConfig(name string) (config.MCPServerConfig, bool) {
	if cfg, ok := d.findServerConfig(name); ok {
		return cfg, true
	}
	if d.app != nil && d.app.runtime != nil && d.app.runtime.Catalog != nil {
		if cfg, ok := d.app.runtime.Catalog.ExtensionLoader().ActiveMCPServers()[name]; ok {
			return cfg, true
		}
	}
	return config.MCPServerConfig{}, false
}

func (d *mcpDialogDeps) WaitOAuth(ctx context.Context, flowID string) error {
	return d.app.oauthFlowManager().WaitFlow(ctx, flowID)
}

func (d *mcpDialogDeps) CompleteOAuth(ctx context.Context, flowID, callbackURL string) error {
	return d.app.oauthFlowManager().CompleteFlow(ctx, flowID, callbackURL)
}

func (d *mcpDialogDeps) CancelOAuth(flowID string) {
	d.app.oauthFlowManager().CancelFlow(flowID)
}

func (d *mcpDialogDeps) LogoutOAuth(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("server name is required")
	}
	if err := credentials.DeleteMCPServerOAuth(ctx, name); err != nil {
		return fmt.Errorf("delete OAuth token for %q: %w", name, err)
	}
	if d.app != nil && d.app.deps.Hooks != nil && d.app.runtime != nil {
		_, err := d.Reload(ctx)
		return err
	}
	return nil
}

func (d *mcpDialogDeps) OpenBrowser(rawURL string) error {
	return openSystemBrowser(rawURL, os.Getenv)
}

func openSystemBrowser(rawURL string, getenv func(string) string) error {
	cleaned, err := validateBrowserURL(rawURL)
	if err != nil {
		return err
	}
	if clipboard.IsRemoteSession(getenv) {
		return mcpdialog.ErrBrowserUnavailable
	}
	if runtime.GOOS == "linux" && getenv != nil && getenv("DISPLAY") == "" && getenv("WAYLAND_DISPLAY") == "" {
		return mcpdialog.ErrBrowserUnavailable
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", cleaned)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", cleaned)
	default:
		cmd = exec.Command("xdg-open", cleaned)
	}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func validateBrowserURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("invalid authorization URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid authorization URL %q", trimmed)
	}
	scheme := strings.ToLower(u.Scheme)
	host := u.Hostname()
	loopback := strings.EqualFold(host, "localhost") || (net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback())
	if scheme != "https" && (scheme != "http" || !loopback) {
		return "", fmt.Errorf("refusing to open non-HTTPS authorization URL %q", trimmed)
	}
	return u.String(), nil
}

// mcpTransport classifies a server config into a transport label for display
// and form editing.
func mcpTransport(cfg config.MCPServerConfig) string {
	switch {
	case strings.TrimSpace(cfg.Command) != "":
		return mcpdialog.TransportStdio
	case cfg.Type == "sse" || strings.Contains(cfg.URL, "/sse"):
		return mcpdialog.TransportSSE
	case strings.TrimSpace(cfg.HTTPURL) != "" || strings.TrimSpace(cfg.URL) != "":
		return mcpdialog.TransportHTTP
	default:
		return mcpdialog.TransportStdio
	}
}

func mcpDetail(cfg config.MCPServerConfig) string {
	if strings.TrimSpace(cfg.Command) != "" {
		if len(cfg.Args) > 0 {
			return cfg.Command + " " + strings.Join(cfg.Args, " ")
		}
		return cfg.Command
	}
	if cfg.HTTPURL != "" {
		return cfg.HTTPURL
	}
	return cfg.URL
}

func formFromConfig(name string, cfg config.MCPServerConfig) mcpdialog.ServerForm {
	ro := strings.Join(cfg.ReadOnlyTools, ", ")
	var oauthCID, oauthScopes, oauthPort, oauthMeta string
	if cfg.OAuth != nil {
		oauthCID = cfg.OAuth.ClientID
		oauthScopes = strings.Join(cfg.OAuth.Scopes, " ")
		if cfg.OAuth.RedirectPort > 0 {
			oauthPort = strconv.Itoa(cfg.OAuth.RedirectPort)
		}
		oauthMeta = cfg.OAuth.ClientMetadataURL
	}
	form := mcpdialog.ServerForm{
		Name:                   name,
		Transport:              mcpTransport(cfg),
		Command:                cfg.Command,
		Args:                   strings.Join(cfg.Args, " "),
		Env:                    joinKV(cfg.Env),
		Headers:                joinKV(cfg.Headers),
		Description:            cfg.Description,
		RunsOn:                 cfg.RunsOn,
		Trust:                  cfg.Trust != nil && *cfg.Trust,
		Disabled:               cfg.Disabled != nil && *cfg.Disabled,
		ReadOnlyTools:          &ro,
		OAuthClientID:          &oauthCID,
		OAuthScopes:            &oauthScopes,
		OAuthRedirectPort:      &oauthPort,
		OAuthClientMetadataURL: &oauthMeta,
	}
	if cfg.HTTPURL != "" {
		form.URL = cfg.HTTPURL
	} else {
		form.URL = cfg.URL
	}
	if cfg.Timeout != nil {
		form.Timeout = strconv.Itoa(*cfg.Timeout)
	}
	return form
}

func configFromForm(form mcpdialog.ServerForm) (config.MCPServerConfig, error) {
	cfg := config.MCPServerConfig{Description: strings.TrimSpace(form.Description)}

	switch form.Transport {
	case mcpdialog.TransportHTTP, mcpdialog.TransportSSE:
		url := strings.TrimSpace(form.URL)
		if url == "" {
			return cfg, fmt.Errorf("URL is required for %s transport", form.Transport)
		}
		headers, err := parseKV(form.Headers)
		if err != nil {
			return cfg, fmt.Errorf("headers: %w", err)
		}
		cfg.Headers = headers
		// Env is deliberately not carried over: it only reaches stdio child
		// processes, so persisting it for an HTTP/SSE server would store
		// inert (and typically secret) values that are never sent.
		if form.Transport == mcpdialog.TransportSSE {
			cfg.URL = url
			cfg.Type = "sse"
		} else {
			cfg.HTTPURL = url
			cfg.Type = "http"
		}
	default:
		command := strings.TrimSpace(form.Command)
		if command == "" {
			return cfg, fmt.Errorf("command is required for stdio transport")
		}
		env, err := parseKV(form.Env)
		if err != nil {
			return cfg, fmt.Errorf("env: %w", err)
		}
		cfg.Env = env
		cfg.Command = command
		cfg.Args = splitArgs(form.Args)
		switch strings.ToLower(strings.TrimSpace(form.RunsOn)) {
		case "", "client":
			cfg.RunsOn = ""
		case "host":
			cfg.RunsOn = "host"
		default:
			return cfg, fmt.Errorf("runsOn must be 'client' or 'host', got %q", form.RunsOn)
		}
	}

	if t := strings.TrimSpace(form.Timeout); t != "" {
		ms, err := strconv.Atoi(t)
		if err != nil || ms < 0 {
			return cfg, fmt.Errorf("timeout must be a non-negative integer (milliseconds)")
		}
		cfg.Timeout = &ms
	}
	if form.Trust {
		trust := true
		cfg.Trust = &trust
	}
	if form.Disabled {
		disabled := true
		cfg.Disabled = &disabled
	}
	if form.ReadOnlyTools != nil {
		patterns := parseReadOnlyPatterns(*form.ReadOnlyTools)
		if err := config.ValidateMCPReadOnlyPatterns(patterns); err != nil {
			return cfg, err
		}
		cfg.ReadOnlyTools = patterns
	}
	if form.Transport == mcpdialog.TransportHTTP || form.Transport == mcpdialog.TransportSSE {
		oauthCfg, err := oauthConfigFromForm(form)
		if err != nil {
			return cfg, err
		}
		cfg.OAuth = oauthCfg
	}
	return cfg, nil
}

func oauthConfigFromForm(form mcpdialog.ServerForm) (*config.MCPOAuthConfig, error) {
	if form.OAuthClientID == nil && form.OAuthScopes == nil && form.OAuthRedirectPort == nil && form.OAuthClientMetadataURL == nil {
		return nil, nil
	}
	var out config.MCPOAuthConfig
	if form.OAuthClientID != nil {
		out.ClientID = strings.TrimSpace(*form.OAuthClientID)
	}
	if form.OAuthClientMetadataURL != nil {
		out.ClientMetadataURL = strings.TrimSpace(*form.OAuthClientMetadataURL)
	}
	if form.OAuthScopes != nil {
		out.Scopes = parseOAuthScopes(*form.OAuthScopes)
	}
	if form.OAuthRedirectPort != nil {
		if rawPort := strings.TrimSpace(*form.OAuthRedirectPort); rawPort != "" {
			p, err := strconv.Atoi(rawPort)
			if err != nil || p < 0 || p > 65535 {
				return nil, fmt.Errorf("OAuth redirect port must be between 0 and 65535")
			}
			out.RedirectPort = p
		}
	}
	if err := config.ValidateMCPOAuthConfig(&out); err != nil {
		return nil, err
	}
	if out.ClientID == "" && out.ClientMetadataURL == "" && len(out.Scopes) == 0 && out.RedirectPort == 0 {
		return nil, nil
	}
	return &out, nil
}

func mergeOAuthConfig(oldOAuth, newOAuth *config.MCPOAuthConfig, form mcpdialog.ServerForm) *config.MCPOAuthConfig {
	if oldOAuth == nil {
		return newOAuth
	}
	var merged config.MCPOAuthConfig
	if form.OAuthClientID != nil {
		if newOAuth != nil {
			merged.ClientID = newOAuth.ClientID
		}
	} else {
		merged.ClientID = oldOAuth.ClientID
	}
	if form.OAuthClientMetadataURL != nil {
		if newOAuth != nil {
			merged.ClientMetadataURL = newOAuth.ClientMetadataURL
		}
	} else {
		merged.ClientMetadataURL = oldOAuth.ClientMetadataURL
	}
	if form.OAuthScopes != nil {
		if newOAuth != nil {
			merged.Scopes = slices.Clone(newOAuth.Scopes)
		}
	} else {
		merged.Scopes = slices.Clone(oldOAuth.Scopes)
	}
	if form.OAuthRedirectPort != nil {
		if newOAuth != nil {
			merged.RedirectPort = newOAuth.RedirectPort
		}
	} else {
		merged.RedirectPort = oldOAuth.RedirectPort
	}
	if merged.ClientID == "" && merged.ClientMetadataURL == "" && len(merged.Scopes) == 0 && merged.RedirectPort == 0 {
		return nil
	}
	return &merged
}

func parseOAuthScopes(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == ',' || r == '\t' || r == '\n' || r == '\r'
	})
	var out []string
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func parseReadOnlyPatterns(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	var out []string
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func splitArgs(s string) []string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil
	}
	return fields
}

func joinKV(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}

func parseKV(s string) (map[string]string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	out := make(map[string]string)
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		key, value, ok := strings.Cut(pair, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid pair %q (want K=V)", pair)
		}
		out[key] = strings.TrimSpace(value)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
