package agent

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
)

func TestMCPServerEntryPopulatesLastError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		lastError string
	}{
		{name: "no error", lastError: ""},
		{name: "connection error", lastError: "dial tcp 127.0.0.1:9999: connection refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := mcpServerEntry("demo", config.MCPServerConfig{Command: "demo-mcp"}, mcp.ServerState{
				Name:      "demo",
				Status:    mcp.ServerDisconnected,
				LastError: tc.lastError,
			}, true, "settings")
			if entry.LastError != tc.lastError {
				t.Fatalf("LastError = %q, want %q", entry.LastError, tc.lastError)
			}
		})
	}
}

// Env is only consumed by the stdio transport (it becomes the child process
// environment). For HTTP/SSE servers it is inert, so saving an HTTP form must
// not persist it — otherwise values entered there (typically HTTP headers, in
// the wrong field) sit in settings.json looking like they do something.
func TestConfigFromFormDropsEnvForHTTPTransport(t *testing.T) {
	t.Parallel()
	form := mcpdialog.ServerForm{
		Name:      "mempalace",
		Transport: mcpdialog.TransportHTTP,
		URL:       "https://example.com/mcp",
		Env:       "CF-Access-Client-Id=abc",
		Headers:   "CF-Access-Client-Secret=xyz",
	}
	cfg, err := configFromForm(form)
	if err != nil {
		t.Fatalf("configFromForm: %v", err)
	}
	if len(cfg.Env) != 0 {
		t.Fatalf("env must not be stored for an HTTP server (it is never sent); got %v", cfg.Env)
	}
	if cfg.Headers["CF-Access-Client-Secret"] != "xyz" {
		t.Fatalf("headers not parsed: %v", cfg.Headers)
	}
	if cfg.HTTPURL != "https://example.com/mcp" || cfg.Type != "http" {
		t.Fatalf("http transport fields wrong: %+v", cfg)
	}
}

func TestConfigFromFormKeepsEnvForStdio(t *testing.T) {
	t.Parallel()
	form := mcpdialog.ServerForm{
		Name:    "demo",
		Command: "echo",
		Env:     "A=B",
	}
	cfg, err := configFromForm(form)
	if err != nil {
		t.Fatalf("configFromForm: %v", err)
	}
	if cfg.Env["A"] != "B" {
		t.Fatalf("env not parsed for stdio: %v", cfg.Env)
	}
}

func testMCPDialogDeps(t *testing.T) (mcpdialog.Deps, *config.Documents, []string) {
	t.Helper()
	return testMCPDialogDepsWithStores(t, nil)
}

// testMCPDialogDepsWithStores is testMCPDialogDeps with an optional wrap hook
// that lets a test interpose on a service's in-memory store (for example to
// inject Set failures) without touching the real keychain.
func testMCPDialogDepsWithStores(
	t *testing.T,
	wrap func(service string, store *memoryCredStore) credentials.Store,
) (mcpdialog.Deps, *config.Documents, []string) {
	t.Helper()
	t.Cleanup(credentials.LockTestGlobals())

	stores := map[string]*memoryCredStore{}
	var mu sync.Mutex
	credentials.SetActiveBackendForTesting(func(_ context.Context, service string) credentials.Store {
		mu.Lock()
		defer mu.Unlock()
		if stores[service] == nil {
			stores[service] = &memoryCredStore{values: map[string]string{}}
		}
		if wrap != nil {
			return wrap(service, stores[service])
		}
		return stores[service]
	})
	t.Cleanup(credentials.ResetForTesting)

	home, project := t.TempDir(), t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	docs, err := config.LoadDocuments(project)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	app := &App{docs: docs}
	return app.MCPDialogDeps(), docs, []string{home, project}
}

func TestMCPSaveServerDivertsSecretHeaders(t *testing.T) {
	deps, docs, dirs := testMCPDialogDeps(t)
	ctx := testContext(t)

	form := mcpdialog.ServerForm{
		Name:      "cf-mcp",
		Transport: mcpdialog.TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   "CF-Access-Client-Id=my-id,CF-Access-Client-Secret=cfast_12345,X-Custom=plain",
	}

	if err := deps.SaveServer(ctx, "", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	// Secret header must be diverted to the credentials layer.
	secretVal, err := credentials.ResolveMCPServerHeader(ctx, "cf-mcp", "CF-Access-Client-Secret")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader: %v", err)
	}
	if secretVal != "cfast_12345" {
		t.Fatalf("header secret in credentials store = %q, want cfast_12345", secretVal)
	}

	// Non-secret header must NOT be stored in credentials layer.
	nonSecret, err := credentials.ResolveMCPServerHeader(ctx, "cf-mcp", "CF-Access-Client-Id")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader non-secret: %v", err)
	}
	if nonSecret != "" {
		t.Fatalf("non-secret header stored in credentials: %q", nonSecret)
	}

	// In settings.json, the secret header must be replaced with ${secret:NAME}.
	servers, err := docs.Global.MCPServers()
	if err != nil {
		t.Fatalf("MCPServers: %v", err)
	}
	cfg := servers["cf-mcp"]
	if cfg.Headers["CF-Access-Client-Secret"] != "${secret:CF-Access-Client-Secret}" {
		t.Fatalf("CF-Access-Client-Secret in config = %q, want ${secret:CF-Access-Client-Secret}", cfg.Headers["CF-Access-Client-Secret"])
	}
	if cfg.Headers["CF-Access-Client-Id"] != "my-id" {
		t.Fatalf("CF-Access-Client-Id in config = %q, want my-id", cfg.Headers["CF-Access-Client-Id"])
	}
	if cfg.Headers["X-Custom"] != "plain" {
		t.Fatalf("X-Custom in config = %q, want plain", cfg.Headers["X-Custom"])
	}

	// Plaintext secret must never appear on disk.
	assertNoFileContains(t, dirs, "cfast_12345")
}

func TestMCPSaveServerRetainsExistingSecretReferencesWithoutClobbering(t *testing.T) {
	deps, _, _ := testMCPDialogDeps(t)
	ctx := testContext(t)

	// Pre-seed credentials store with the secret.
	if err := credentials.SetMCPServerHeaderSecret(ctx, "cf-mcp", "CF-Access-Client-Secret", "initial_secret"); err != nil {
		t.Fatalf("SetMCPServerHeaderSecret: %v", err)
	}

	// Form with an existing reference (as loaded when editing).
	form := mcpdialog.ServerForm{
		Name:      "cf-mcp",
		Transport: mcpdialog.TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   "CF-Access-Client-Secret=${secret:CF-Access-Client-Secret},CF-Access-Client-Id=my-id",
	}

	if err := deps.SaveServer(ctx, "cf-mcp", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	// Secret in store must NOT be overwritten with "${secret:...}".
	secretVal, err := credentials.ResolveMCPServerHeader(ctx, "cf-mcp", "CF-Access-Client-Secret")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader: %v", err)
	}
	if secretVal != "initial_secret" {
		t.Fatalf("header secret in credentials store = %q, want initial_secret", secretVal)
	}
}

func TestMCPSaveServerRemovesUnreferencedHeaderSecrets(t *testing.T) {
	deps, _, _ := testMCPDialogDeps(t)
	ctx := testContext(t)

	// First save with a secret header.
	form := mcpdialog.ServerForm{
		Name:      "cf-mcp",
		Transport: mcpdialog.TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   "CF-Access-Client-Secret=initial_secret",
	}
	if err := deps.SaveServer(ctx, "", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	// Second save: user removes CF-Access-Client-Secret and uses CF-Access-Token instead.
	form.Headers = "CF-Access-Token=new_token_secret"
	if err := deps.SaveServer(ctx, "cf-mcp", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer edit: %v", err)
	}

	// Old secret header must be deleted.
	oldVal, err := credentials.ResolveMCPServerHeader(ctx, "cf-mcp", "CF-Access-Client-Secret")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader old: %v", err)
	}
	if oldVal != "" {
		t.Fatalf("old header secret was not cleaned up: %q", oldVal)
	}

	// New secret header must exist.
	newVal, err := credentials.ResolveMCPServerHeader(ctx, "cf-mcp", "CF-Access-Token")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader new: %v", err)
	}
	if newVal != "new_token_secret" {
		t.Fatalf("new header secret = %q, want new_token_secret", newVal)
	}
}

func TestMCPSaveServerRenamesServerMigratesHeaderSecrets(t *testing.T) {
	deps, _, _ := testMCPDialogDeps(t)
	ctx := testContext(t)

	// Save original server.
	form := mcpdialog.ServerForm{
		Name:      "old-server",
		Transport: mcpdialog.TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   "CF-Access-Client-Secret=migrated_secret",
	}
	if err := deps.SaveServer(ctx, "", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	// Rename server.
	form.Name = "new-server"
	form.Headers = "CF-Access-Client-Secret=${secret:CF-Access-Client-Secret}"
	if err := deps.SaveServer(ctx, "old-server", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer rename: %v", err)
	}

	// New server must have the secret.
	newVal, err := credentials.ResolveMCPServerHeader(ctx, "new-server", "CF-Access-Client-Secret")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader new-server: %v", err)
	}
	if newVal != "migrated_secret" {
		t.Fatalf("new server secret = %q, want migrated_secret", newVal)
	}

	// Old server secret must be cleaned up.
	oldVal, err := credentials.ResolveMCPServerHeader(ctx, "old-server", "CF-Access-Client-Secret")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader old-server: %v", err)
	}
	if oldVal != "" {
		t.Fatalf("old server secret was not deleted: %q", oldVal)
	}
}

func TestMCPRemoveServerDeletesHeaderSecrets(t *testing.T) {
	deps, _, _ := testMCPDialogDeps(t)
	ctx := testContext(t)

	// Save server with header secret and bearer token.
	form := mcpdialog.ServerForm{
		Name:      "to-delete",
		Transport: mcpdialog.TransportHTTP,
		URL:       "https://example.com/mcp",
		Headers:   "CF-Access-Client-Secret=doomed_secret",
		Bearer:    "doomed_bearer",
	}
	if err := deps.SaveServer(ctx, "", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer: %v", err)
	}

	// Remove server.
	if err := deps.RemoveServer(ctx, "to-delete"); err != nil {
		t.Fatalf("RemoveServer: %v", err)
	}

	// Header secret must be deleted.
	headerVal, err := credentials.ResolveMCPServerHeader(ctx, "to-delete", "CF-Access-Client-Secret")
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader: %v", err)
	}
	if headerVal != "" {
		t.Fatalf("header secret still present after remove: %q", headerVal)
	}

	// Bearer token must be deleted.
	bearerVal, err := credentials.ResolveMCPServerBearer(ctx, "to-delete")
	if err != nil {
		t.Fatalf("ResolveMCPServerBearer: %v", err)
	}
	if bearerVal != "" {
		t.Fatalf("bearer token still present after remove: %q", bearerVal)
	}
}

func TestMCPSaveServerPreservesToolFiltersAndCwd(t *testing.T) {
	deps, docs, _ := testMCPDialogDeps(t)
	ctx := testContext(t)

	initial := config.MCPServerConfig{
		Command:       "npx",
		Args:          []string{"-y", "demo-mcp"},
		Cwd:           "/workspace/sub",
		IncludeTools:  []string{"read_item"},
		ExcludeTools:  []string{"delete_item"},
		ReadOnlyTools: []string{"read_item"},
	}
	if err := docs.MutateGlobal(func(s *config.Settings) error {
		return s.SetMCPServer("demo", initial)
	}); err != nil {
		t.Fatalf("seed global MCP server: %v", err)
	}

	// Editing description via SaveServer must preserve non-form fields.
	form := mcpdialog.ServerForm{
		Name:        "demo",
		Transport:   mcpdialog.TransportStdio,
		Command:     "npx",
		Args:        "-y demo-mcp",
		Description: "updated description",
	}
	if err := deps.SaveServer(ctx, "demo", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer edit: %v", err)
	}

	servers, err := docs.Global.MCPServers()
	if err != nil {
		t.Fatalf("MCPServers: %v", err)
	}
	got := servers["demo"]
	if got.Cwd != "/workspace/sub" {
		t.Errorf("Cwd = %q, want /workspace/sub", got.Cwd)
	}
	if !slices.Equal(got.IncludeTools, []string{"read_item"}) {
		t.Errorf("IncludeTools = %v, want [read_item]", got.IncludeTools)
	}
	if !slices.Equal(got.ExcludeTools, []string{"delete_item"}) {
		t.Errorf("ExcludeTools = %v, want [delete_item]", got.ExcludeTools)
	}
	if !slices.Equal(got.ReadOnlyTools, []string{"read_item"}) {
		t.Errorf("ReadOnlyTools = %v, want [read_item]", got.ReadOnlyTools)
	}
	if got.Description != "updated description" {
		t.Errorf("Description = %q, want updated description", got.Description)
	}

	// Non-nil ReadOnlyTools updates, validates globs, and clears when empty.
	patterns := "*_get_*, *_list_*, *_get_*"
	form.ReadOnlyTools = &patterns
	if err := deps.SaveServer(ctx, "demo", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer update patterns: %v", err)
	}
	servers, _ = docs.Global.MCPServers()
	if !slices.Equal(servers["demo"].ReadOnlyTools, []string{"*_get_*", "*_list_*"}) {
		t.Errorf("ReadOnlyTools = %v, want [*_get_* *_list_*]", servers["demo"].ReadOnlyTools)
	}

	badPat := "gam_["
	form.ReadOnlyTools = &badPat
	if err := deps.SaveServer(ctx, "demo", form, config.ScopeGlobal); err == nil {
		t.Fatal("expected error for malformed glob pattern")
	}

	emptyPat := ""
	form.ReadOnlyTools = &emptyPat
	if err := deps.SaveServer(ctx, "demo", form, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer clear patterns: %v", err)
	}
	servers, _ = docs.Global.MCPServers()
	if len(servers["demo"].ReadOnlyTools) != 0 {
		t.Errorf("ReadOnlyTools = %v, want cleared", servers["demo"].ReadOnlyTools)
	}
}

func TestMCPSaveServerMovesScopeWithoutRename(t *testing.T) {
	cases := []struct {
		name              string
		seedGlobal        bool
		seedProject       bool
		useOriginalScope  bool
		originalScope     config.SettingScope
		targetScope       config.SettingScope
		wantInGlobal      bool
		wantInProject     bool
		wantExcludeCopied bool
	}{
		{
			name:              "project to global implicit move without rename",
			seedProject:       true,
			targetScope:       config.ScopeGlobal,
			wantInGlobal:      true,
			wantInProject:     false,
			wantExcludeCopied: true,
		},
		{
			name:              "global to project implicit move without rename",
			seedGlobal:        true,
			targetScope:       config.ScopeProject,
			wantInGlobal:      false,
			wantInProject:     true,
			wantExcludeCopied: true,
		},
		{
			name:              "project override moved to global via originalScope",
			seedGlobal:        true,
			seedProject:       true,
			useOriginalScope:  true,
			originalScope:     config.ScopeProject,
			targetScope:       config.ScopeGlobal,
			wantInGlobal:      true,
			wantInProject:     false,
			wantExcludeCopied: true,
		},
		{
			name:          "project override edited in place keeps global intact",
			seedGlobal:    true,
			seedProject:   true,
			targetScope:   config.ScopeProject,
			wantInGlobal:  true,
			wantInProject: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps, docs, _ := testMCPDialogDeps(t)
			ctx := testContext(t)

			if tc.seedGlobal {
				if err := docs.MutateGlobal(func(s *config.Settings) error {
					return s.SetMCPServer("demo", config.MCPServerConfig{
						Command:      "global-cmd",
						ExcludeTools: []string{"danger"},
					})
				}); err != nil {
					t.Fatalf("seed global: %v", err)
				}
			}
			if tc.seedProject {
				if err := docs.MutateProject(func(p, _ *config.Settings) error {
					return p.SetMCPServer("demo", config.MCPServerConfig{
						Command:      "project-cmd",
						ExcludeTools: []string{"danger"},
					})
				}); err != nil {
					t.Fatalf("seed project: %v", err)
				}
			}

			form := mcpdialog.ServerForm{
				Name:      "demo",
				Transport: mcpdialog.TransportStdio,
				Command:   "updated-cmd",
			}
			var err error
			if tc.useOriginalScope {
				err = deps.(*mcpDialogDeps).SaveServerFromScope(ctx, "demo", tc.originalScope, form, tc.targetScope)
			} else {
				err = deps.SaveServer(ctx, "demo", form, tc.targetScope)
			}
			if err != nil {
				t.Fatalf("SaveServer: %v", err)
			}

			gServers, _ := docs.Global.MCPServers()
			_, inGlobal := gServers["demo"]
			if inGlobal != tc.wantInGlobal {
				t.Errorf("inGlobal = %v, want %v", inGlobal, tc.wantInGlobal)
			}

			var pServers map[string]config.MCPServerConfig
			if docs.Project != nil {
				pServers, _ = docs.Project.MCPServers()
			}
			_, inProject := pServers["demo"]
			if inProject != tc.wantInProject {
				t.Errorf("inProject = %v, want %v", inProject, tc.wantInProject)
			}

			if tc.wantExcludeCopied {
				var targetCfg config.MCPServerConfig
				if tc.targetScope == config.ScopeGlobal {
					targetCfg = gServers["demo"]
				} else {
					targetCfg = pServers["demo"]
				}
				if !slices.Equal(targetCfg.ExcludeTools, []string{"danger"}) {
					t.Errorf("moved server ExcludeTools = %v, want [danger]", targetCfg.ExcludeTools)
				}
			}
		})
	}
}

func TestMCPOAuthFormSaveRenameLogoutAndBrowserGuard(t *testing.T) {
	deps, docs, _ := testMCPDialogDeps(t)
	ctx := testContext(t)

	cid := "cid-clickup"
	scopes := "read, write"
	port := "49152"
	metaURL := "https://app.example.com/oauth/client.json"
	if err := deps.SaveServer(ctx, "", mcpdialog.ServerForm{
		Name:                   "clickup",
		Transport:              mcpdialog.TransportHTTP,
		URL:                    "https://mcp.clickup.com/mcp",
		OAuthClientID:          &cid,
		OAuthClientSecret:      "super-secret-cs",
		OAuthScopes:            &scopes,
		OAuthRedirectPort:      &port,
		OAuthClientMetadataURL: &metaURL,
	}, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer(clickup) error = %v", err)
	}

	if err := credentials.SetMCPServerOAuth(ctx, "clickup", credentials.MCPOAuthRecord{
		ServerURL:   "https://mcp.clickup.com/mcp",
		TokenURL:    "https://mcp.clickup.com/oauth/token",
		ClientID:    cid,
		AccessToken: "at-initial",
	}); err != nil {
		t.Fatalf("SetMCPServerOAuth: %v", err)
	}

	gServers, _ := docs.Global.MCPServers()
	saved := gServers["clickup"]
	if saved.OAuth == nil || saved.OAuth.ClientID != cid || saved.OAuth.RedirectPort != 49152 {
		t.Fatalf("saved OAuth config = %+v, want ClientID=%q RedirectPort=49152", saved.OAuth, cid)
	}
	if !slices.Equal(saved.OAuth.Scopes, []string{"read", "write"}) {
		t.Fatalf("saved OAuth scopes = %v, want [read write]", saved.OAuth.Scopes)
	}

	// Rename clickup -> clickup2 without re-sending optional OAuth pointers or secret:
	// both OAuth settings and stored OAuth tokens/client-secret migrate cleanly.
	if err := deps.SaveServer(ctx, "clickup", mcpdialog.ServerForm{
		Name:      "clickup2",
		Transport: mcpdialog.TransportHTTP,
		URL:       "https://mcp.clickup.com/mcp",
	}, config.ScopeGlobal); err != nil {
		t.Fatalf("SaveServer(rename) error = %v", err)
	}

	entries := deps.ListServers()
	if len(entries) != 1 || entries[0].Name != "clickup2" || !entries[0].HasOAuthToken || !entries[0].HasOAuthClientSecret {
		t.Fatalf("ListServers() after rename = %+v, want clickup2 with HasOAuthToken && HasOAuthClientSecret", entries)
	}
	if oldRec, _ := credentials.ResolveMCPServerOAuth(ctx, "clickup"); oldRec != nil {
		t.Fatalf("old OAuth token should be deleted on rename, got %+v", oldRec)
	}

	// LogoutOAuth deletes the OAuth token while keeping client secret intact.
	if err := deps.LogoutOAuth(ctx, "clickup2"); err != nil {
		t.Fatalf("LogoutOAuth() error = %v", err)
	}
	entries = deps.ListServers()
	if entries[0].HasOAuthToken || !entries[0].HasOAuthClientSecret {
		t.Fatalf("after LogoutOAuth entry = %+v, want !HasOAuthToken && HasOAuthClientSecret", entries[0])
	}

	// RemoveServer deletes remaining OAuth client secret too.
	if err := deps.RemoveServer(ctx, "clickup2"); err != nil {
		t.Fatalf("RemoveServer() error = %v", err)
	}
	if cs, _ := credentials.ResolveMCPServerOAuthClientSecret(ctx, "clickup2"); cs != "" {
		t.Fatalf("OAuth client secret should be deleted on RemoveServer, got %q", cs)
	}

	// Browser URL validator blocks non-HTTPS non-loopback schemes and SSH sessions.
	if _, err := validateBrowserURL("javascript:alert(1)"); err == nil {
		t.Fatal("validateBrowserURL should reject javascript: scheme")
	}
	if _, err := validateBrowserURL("http://evil.example.com/authorize"); err == nil {
		t.Fatal("validateBrowserURL should reject non-loopback http://")
	}
	if _, err := validateBrowserURL("https://mcp.clickup.com/oauth/authorize?client_id=1"); err != nil {
		t.Fatalf("validateBrowserURL(https) error = %v", err)
	}
	if err := openSystemBrowser("https://mcp.clickup.com/oauth/authorize", func(k string) string {
		if k == "SSH_CONNECTION" {
			return "10.0.0.1 55555 10.0.0.2 22"
		}
		return ""
	}); !errors.Is(err, mcpdialog.ErrBrowserUnavailable) {
		t.Fatalf("openSystemBrowser(SSH) = %v, want ErrBrowserUnavailable", err)
	}
}
