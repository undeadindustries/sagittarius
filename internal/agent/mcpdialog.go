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
	endpoints := d.MCPOAuthEndpoints()
	ctx := context.Background()
	for i := range entries {
		if entries[i].Transport == mcpdialog.TransportStdio {
			continue
		}
		entries[i].HasOAuthToken = HasMatchingMCPOAuthToken(ctx, entries[i].Name, endpoints[entries[i].Name])
		if sec, err := credentials.ResolveMCPServerOAuthClientSecret(ctx, entries[i].Name); err == nil && strings.TrimSpace(sec) != "" {
			entries[i].HasOAuthClientSecret = true
		}
	}
	return entries
}

// HasMatchingMCPOAuthToken reports whether name has a stored OAuth access
// token that was issued for endpoint (the canonical URL from
// MCPOAuthEndpoints). A record bound to a different URL is reported as absent
// because the MCP token source refuses to send it; showing "signed in" for a
// token that will never be used would mislead the user into skipping sign-in.
// It probes the credential store, so callers must not hold session locks.
func HasMatchingMCPOAuthToken(ctx context.Context, name, endpoint string) bool {
	if strings.TrimSpace(endpoint) == "" {
		return false
	}
	rec, err := credentials.ResolveMCPServerOAuth(ctx, name)
	if err != nil || rec == nil {
		return false
	}
	return strings.TrimSpace(rec.AccessToken) != "" && rec.ServerURL == endpoint
}

// MCPOAuthEndpoints maps every configured HTTP/SSE server (settings and
// extensions, settings winning) to the canonical endpoint its OAuth record
// must be bound to. It reads only in-memory state so the daemon can snapshot
// it under its op lock and probe the keychain after releasing it. Servers
// without a valid OAuth-capable URL are omitted.
func (d *mcpDialogDeps) MCPOAuthEndpoints() map[string]string {
	settingsServers, extServers := d.serverSources()
	baseEnv := d.clientEnv()
	out := make(map[string]string, len(settingsServers)+len(extServers))
	for name, cfg := range extServers {
		if ep := mcpOAuthEndpoint(cfg, baseEnv); ep != "" {
			out[name] = ep
		}
	}
	for name, cfg := range settingsServers {
		// A settings entry shadows an extension entry of the same name, so its
		// endpoint (or lack of one) must replace the extension's.
		delete(out, name)
		if ep := mcpOAuthEndpoint(cfg, baseEnv); ep != "" {
			out[name] = ep
		}
	}
	return out
}

// serverSources returns the merged settings servers (project overriding
// global) and the active extension servers. It is the single source both the
// list view and the OAuth endpoint map read, so they never disagree about
// which definition of a name is live.
func (d *mcpDialogDeps) serverSources() (settingsServers, extServers map[string]config.MCPServerConfig) {
	settingsServers = map[string]config.MCPServerConfig{}
	merged := d.settings()
	if docs := d.docs(); docs != nil {
		merged = docs.Merged()
	}
	if merged != nil {
		if got, err := merged.MCPServers(); err == nil {
			settingsServers = got
		}
	}
	extServers = map[string]config.MCPServerConfig{}
	if d.app != nil && d.app.runtime != nil && d.app.runtime.Catalog != nil {
		extServers = d.app.runtime.Catalog.ExtensionLoader().ActiveMCPServers()
	}
	return settingsServers, extServers
}

// clientEnv returns the environment the MCP manager expands ${VAR} URL
// placeholders with. Using the same env as StartFlow keeps the endpoint we
// compare stored records against identical to the one sign-in binds them to.
func (d *mcpDialogDeps) clientEnv() []string {
	if d.app != nil && d.app.runtime != nil && d.app.runtime.Catalog != nil {
		if mgr := d.app.runtime.Catalog.MCPManager(); mgr != nil {
			return mgr.ClientEnv()
		}
	}
	return nil
}

// mcpOAuthEndpoint returns the canonical endpoint StartFlow would bind an
// OAuth record to for cfg (HTTPURL before URL, env-expanded, normalized), or
// "" for stdio servers and URLs OAuth cannot use.
func mcpOAuthEndpoint(cfg config.MCPServerConfig, baseEnv []string) string {
	if mcpTransport(cfg) == mcpdialog.TransportStdio {
		return ""
	}
	raw := strings.TrimSpace(cfg.HTTPURL)
	if raw == "" {
		raw = strings.TrimSpace(cfg.URL)
	}
	if raw == "" {
		return ""
	}
	endpoint, err := mcp.NormalizeEndpointURL(mcp.ExpandEnvVarsWith(raw, baseEnv))
	if err != nil {
		return ""
	}
	return endpoint
}

// mcpEndpointIdentity fingerprints the parts of a server config an in-flight
// OAuth flow is bound to (transport and endpoint). When it changes, a pending
// sign-in would otherwise finish against the old target, so saveServer
// cancels it. URLs OAuth cannot normalize still contribute their raw expanded
// form so any edit is detected.
func mcpEndpointIdentity(cfg config.MCPServerConfig, baseEnv []string) string {
	transport := mcpTransport(cfg)
	if transport == mcpdialog.TransportStdio {
		return transport
	}
	if ep := mcpOAuthEndpoint(cfg, baseEnv); ep != "" {
		return transport + "|" + ep
	}
	raw := cfg.HTTPURL
	if strings.TrimSpace(raw) == "" {
		raw = cfg.URL
	}
	return transport + "|" + strings.TrimSpace(mcp.ExpandEnvVarsWith(raw, baseEnv))
}

// ListServersNoKeychain builds the in-memory MCP server list without probing
// OS keyring or encrypted file storage, allowing daemon RPCs to release session
// locks before performing credential probes.
func (d *mcpDialogDeps) ListServersNoKeychain() []mcpdialog.ServerEntry {
	docs := d.docs()
	settingsServers, extServers := d.serverSources()

	// Build a project-server set so we can badge entries with their scope.
	projectServers := map[string]struct{}{}
	if docs != nil && docs.Project != nil {
		if got, err := docs.Project.MCPServers(); err == nil {
			for name := range got {
				projectServers[name] = struct{}{}
			}
		}
	}

	statusByName := map[string]mcp.ServerState{}
	if d.app.runtime != nil && d.app.runtime.Catalog != nil {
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

	var (
		oldHeaders map[string]string
		oldCfg     config.MCPServerConfig
		oldFound   bool
	)
	if originalName != "" {
		if hasOriginalScope {
			oldCfg, oldFound = d.findServerConfigInScope(originalScope, originalName)
		}
		if !oldFound {
			oldCfg, oldFound = d.findServerConfig(originalName)
		}
		if oldFound {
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
	baseEnv := d.clientEnv()
	newEndpoint := mcpOAuthEndpoint(cfg, baseEnv)
	identityChanged := renamed || !oldFound ||
		mcpEndpointIdentity(oldCfg, baseEnv) != mcpEndpointIdentity(cfg, baseEnv)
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
	if identityChanged {
		// Cancel after the new settings are durable and before credential
		// cleanup: CancelServerFlows waits for an in-flight redemption, so any
		// record it writes for the old identity exists by the time
		// persistMCPOAuthCredentials drops mismatched records.
		flows := d.app.oauthFlowManager()
		flows.CancelServerFlows(name)
		if renamed {
			flows.CancelServerFlows(originalName)
		}
	}
	if err := d.persistMCPBearer(ctx, originalName, name, form.Bearer, form.ClearBearer, renamed); err != nil {
		return err
	}
	if err := d.persistMCPHeaderSecrets(ctx, originalName, name, headerSecretsToSet, cfg.Headers, oldHeaders, renamed); err != nil {
		return err
	}
	if err := d.persistMCPOAuthCredentials(ctx, mcpOAuthCredentialChange{
		originalName: originalName,
		name:         name,
		transport:    form.Transport,
		endpoint:     newEndpoint,
		clientSecret: form.OAuthClientSecret,
		clearSecret:  form.ClearOAuthClientSecret,
		renamed:      renamed,
	}); err != nil {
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
			// Best-effort: a missing header secret is not an error on removal.
			_ = credentials.DeleteMCPServerHeader(ctx, name, ref)
		}
	}
	scope := d.serverScope(name)
	if err := d.app.persistScope(scope, func(target *config.Settings) error {
		return target.RemoveMCPServer(name)
	}); err != nil {
		return err
	}
	// A pending sign-in for a removed server must not later persist a token
	// that would silently re-authenticate a future server reusing the name.
	// Cancelling waits for any in-flight redemption, so the deletes below also
	// remove a record it just wrote.
	d.app.oauthFlowManager().CancelServerFlows(name)
	// Best-effort cleanup: the server is already gone from settings, the keys
	// may never have held a value, and a store failure must not resurrect it.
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

// mcpOAuthCredentialChange describes how a saveServer call affects a
// server's stored OAuth credentials. endpoint is the canonical URL of the
// saved config ("" when OAuth cannot apply) that a token must be bound to.
type mcpOAuthCredentialChange struct {
	originalName string
	name         string
	transport    string
	endpoint     string
	clientSecret string
	clearSecret  bool
	renamed      bool
}

// persistMCPOAuthCredentials keeps stored OAuth state consistent with a saved
// server. Tokens are bound to the endpoint they were issued for: a URL change
// deletes the token rather than migrating it, because sending a token minted
// for one resource server to another leaks it (RFC 8707 audience binding).
// The pre-registered client secret is user configuration, not a grant, so it
// survives URL edits and follows renames. On rename, an original credential is
// deleted only after its copy succeeded (or it was deliberately discarded),
// so a failing store never loses the only copy.
func (d *mcpDialogDeps) persistMCPOAuthCredentials(ctx context.Context, ch mcpOAuthCredentialChange) error {
	if ch.transport != mcpdialog.TransportHTTP && ch.transport != mcpdialog.TransportSSE {
		// Best-effort purge: stdio servers cannot use OAuth, the keys usually
		// hold nothing, and the token source refuses records for a server
		// without an HTTP endpoint, so a failed delete cannot leak a token.
		_ = credentials.DeleteMCPServerOAuth(ctx, ch.name)
		_ = credentials.DeleteMCPServerOAuthClientSecret(ctx, ch.name)
		if ch.renamed {
			_ = credentials.DeleteMCPServerOAuth(ctx, ch.originalName)
			_ = credentials.DeleteMCPServerOAuthClientSecret(ctx, ch.originalName)
		}
		return nil
	}
	if err := persistMCPOAuthClientSecret(ctx, ch); err != nil {
		return err
	}
	if ch.renamed {
		return migrateMCPOAuthToken(ctx, ch.originalName, ch.name, ch.endpoint)
	}
	return dropMismatchedMCPOAuthToken(ctx, ch.name, ch.endpoint)
}

// persistMCPOAuthClientSecret applies an explicit secret set/clear and, on
// rename, copies the original secret before deleting it.
func persistMCPOAuthClientSecret(ctx context.Context, ch mcpOAuthCredentialChange) error {
	secret := strings.TrimSpace(ch.clientSecret)
	// originalHandled is true once the original's secret is either preserved
	// under the new name or intentionally replaced, making deletion safe.
	originalHandled := true
	switch {
	case ch.clearSecret && secret == "":
		if err := credentials.DeleteMCPServerOAuthClientSecret(ctx, ch.name); err != nil {
			return fmt.Errorf("server saved but OAuth client secret delete failed: %w", err)
		}
	case secret != "":
		if err := credentials.SetMCPServerOAuthClientSecret(ctx, ch.name, secret); err != nil {
			return fmt.Errorf("server saved but OAuth client secret store failed: %w", err)
		}
	case ch.renamed:
		existing, err := credentials.ResolveMCPServerOAuthClientSecret(ctx, ch.originalName)
		switch {
		case err != nil:
			// Unreadable: keep the original rather than delete a secret we
			// could not copy.
			originalHandled = false
		case strings.TrimSpace(existing) != "":
			if err := credentials.SetMCPServerOAuthClientSecret(ctx, ch.name, existing); err != nil {
				return fmt.Errorf("server saved but migrating OAuth client secret from %q failed (original kept): %w", ch.originalName, err)
			}
		}
	}
	if ch.renamed && originalHandled {
		if err := credentials.DeleteMCPServerOAuthClientSecret(ctx, ch.originalName); err != nil {
			return fmt.Errorf("server saved but deleting OAuth client secret for %q failed: %w", ch.originalName, err)
		}
	}
	return nil
}

// migrateMCPOAuthToken moves the OAuth token stored under from to the key for to when it is
// still bound to endpoint, and otherwise discards it. Any record already
// stored under the new name for a different endpoint is dropped too.
func migrateMCPOAuthToken(ctx context.Context, from, to, endpoint string) error {
	rec, err := credentials.ResolveMCPServerOAuth(ctx, from)
	if err != nil || rec == nil {
		// Nothing readable to carry over. An unreadable record is equally
		// unusable by the token source, and deleting it blind could destroy
		// the only copy during a transient store failure.
		return dropMismatchedMCPOAuthToken(ctx, to, endpoint)
	}
	if endpoint != "" && rec.ServerURL == endpoint {
		if err := credentials.SetMCPServerOAuth(ctx, to, *rec); err != nil {
			return fmt.Errorf("server saved but migrating OAuth token from %q to %q failed (original kept): %w", from, to, err)
		}
	} else if err := dropMismatchedMCPOAuthToken(ctx, to, endpoint); err != nil {
		return err
	}
	if err := credentials.DeleteMCPServerOAuth(ctx, from); err != nil {
		return fmt.Errorf("server saved but deleting OAuth token for %q failed: %w", from, err)
	}
	return nil
}

// dropMismatchedMCPOAuthToken deletes name's OAuth token when it was issued
// for a different endpoint than the saved config now targets.
func dropMismatchedMCPOAuthToken(ctx context.Context, name, endpoint string) error {
	rec, err := credentials.ResolveMCPServerOAuth(ctx, name)
	if err != nil || rec == nil {
		// Absent, or unreadable and therefore never sent by the token source.
		return nil
	}
	if endpoint != "" && rec.ServerURL == endpoint {
		return nil
	}
	if err := credentials.DeleteMCPServerOAuth(ctx, name); err != nil {
		return fmt.Errorf("server saved but deleting OAuth token for previous URL of %q failed: %w", name, err)
	}
	return nil
}

func (d *mcpDialogDeps) StartOAuth(ctx context.Context, name string) (mcpdialog.OAuthStartInfo, error) {
	target, err := d.SnapshotOAuthTarget(name)
	if err != nil {
		return mcpdialog.OAuthStartInfo{}, err
	}
	return d.StartOAuthTarget(ctx, target, func(rctx context.Context) error {
		if d.app == nil || d.app.deps.Hooks == nil || d.app.runtime == nil {
			return nil
		}
		_, err := d.Reload(rctx)
		return err
	})
}

// MCPOAuthTarget is an immutable snapshot of everything an OAuth sign-in needs
// (server config, ${VAR} expansion env, and the flow manager). Splitting
// snapshot from start lets the daemon read shared settings and runtime state
// under its op lock, then run the network-bound StartFlow after releasing it.
type MCPOAuthTarget struct {
	cfg     mcp.ServerConfig
	baseEnv []string
	flows   *mcp.OAuthFlowManager
}

// SnapshotOAuthTarget captures the sign-in target for name from in-memory
// settings and runtime state without any network or credential I/O.
func (d *mcpDialogDeps) SnapshotOAuthTarget(name string) (MCPOAuthTarget, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return MCPOAuthTarget{}, fmt.Errorf("server name is required")
	}
	cfg, ok := d.findAnyServerConfig(name)
	if !ok {
		return MCPOAuthTarget{}, fmt.Errorf("unknown MCP server %q", name)
	}
	return MCPOAuthTarget{
		cfg:     mcp.FromSettings(name, cfg),
		baseEnv: d.clientEnv(),
		flows:   d.app.oauthFlowManager(),
	}, nil
}

// StartOAuthTarget begins the OAuth 2.1 flow for a snapshot taken by
// SnapshotOAuthTarget and invokes onSuccess once the token is persisted. It
// performs metadata discovery over the network, so callers must not hold
// session locks.
func (d *mcpDialogDeps) StartOAuthTarget(
	ctx context.Context,
	target MCPOAuthTarget,
	onSuccess func(context.Context) error,
) (mcpdialog.OAuthStartInfo, error) {
	if target.flows == nil {
		return mcpdialog.OAuthStartInfo{}, fmt.Errorf("OAuth target not initialized")
	}
	start, err := target.flows.StartFlow(ctx, target.cfg, target.baseEnv, onSuccess)
	if err != nil {
		return mcpdialog.OAuthStartInfo{}, fmt.Errorf("start OAuth sign-in for %q: %w", target.cfg.Name, err)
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
	// Cancel first so a sign-in that is mid-redemption cannot re-persist a
	// token right after it is deleted; cancellation waits for that redemption.
	d.app.oauthFlowManager().CancelServerFlows(name)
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
	for pair := range strings.SplitSeq(s, ",") {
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
