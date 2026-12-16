package credentials

import (
	"context"
	"path/filepath"
	"testing"
)

// TestMCPOAuthNamespaceIsolation guards against the old layout where OAuth
// records shared the sagittarius-mcp-<name> service with bearer tokens keyed by
// server name, so a server named "oauth" or "oauth-client-secret" clobbered
// another server's OAuth bundle or client secret.
func TestMCPOAuthNamespaceIsolation(t *testing.T) {
	cases := []struct {
		name       string
		bearerName string // server whose bearer token is stored
		oauthName  string // server whose OAuth record + client secret are stored
	}{
		{name: "server named oauth", bearerName: "oauth", oauthName: "oauth"},
		{name: "server named oauth-client-secret", bearerName: "oauth-client-secret", oauthName: "oauth-client-secret"},
		{name: "bearer server collides with other OAuth service", bearerName: "oauth-clickup", oauthName: "clickup"},
		{name: "bearer server named token under oauth prefix", bearerName: "oauth-token", oauthName: "token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(LockTestGlobals())
			ctx := testContext(t)
			stores := useMemoryBackends(t)

			const (
				bearer       = "bearer-value"
				headerSecret = "header-value"
				clientSecret = "client-secret-value"
			)
			if err := SetMCPServerBearer(ctx, tc.bearerName, bearer); err != nil {
				t.Fatalf("SetMCPServerBearer() error = %v", err)
			}
			if err := SetMCPServerHeaderSecret(ctx, tc.bearerName, "token", headerSecret); err != nil {
				t.Fatalf("SetMCPServerHeaderSecret() error = %v", err)
			}
			rec := MCPOAuthRecord{ServerURL: "https://example.com/mcp", TokenURL: "https://example.com/token", ClientID: "cid", AccessToken: "at"}
			if err := SetMCPServerOAuth(ctx, tc.oauthName, rec); err != nil {
				t.Fatalf("SetMCPServerOAuth() error = %v", err)
			}
			if err := SetMCPServerOAuthClientSecret(ctx, tc.oauthName, clientSecret); err != nil {
				t.Fatalf("SetMCPServerOAuthClientSecret() error = %v", err)
			}

			if got, err := ResolveMCPServerBearer(ctx, tc.bearerName); err != nil || got != bearer {
				t.Fatalf("ResolveMCPServerBearer() = %q, %v; want %q", got, err, bearer)
			}
			if got, err := ResolveMCPServerHeader(ctx, tc.bearerName, "token"); err != nil || got != headerSecret {
				t.Fatalf("ResolveMCPServerHeader() = %q, %v; want %q", got, err, headerSecret)
			}
			gotRec, err := ResolveMCPServerOAuth(ctx, tc.oauthName)
			if err != nil || gotRec == nil || gotRec.AccessToken != "at" {
				t.Fatalf("ResolveMCPServerOAuth() = %+v, %v; want AccessToken=at", gotRec, err)
			}
			if got, err := ResolveMCPServerOAuthClientSecret(ctx, tc.oauthName); err != nil || got != clientSecret {
				t.Fatalf("ResolveMCPServerOAuthClientSecret() = %q, %v; want %q", got, err, clientSecret)
			}

			oauthStore := stores[MCPServerOAuthServiceName(tc.oauthName)]
			if oauthStore == nil || oauthStore.values[mcpOAuthAccount] == "" || oauthStore.values[mcpOAuthClientSecretAccount] != clientSecret {
				t.Fatalf("OAuth material not stored in %q", MCPServerOAuthServiceName(tc.oauthName))
			}
			if bearerStore := stores[MCPServerServiceName(tc.oauthName)]; bearerStore != nil {
				if _, ok := bearerStore.values[mcpOAuthAccount]; ok {
					t.Fatalf("OAuth record leaked into bearer service %q", MCPServerServiceName(tc.oauthName))
				}
			}

			// Deleting OAuth material must leave bearer/header secrets intact.
			if err := DeleteMCPServerOAuth(ctx, tc.oauthName); err != nil {
				t.Fatalf("DeleteMCPServerOAuth() error = %v", err)
			}
			if err := DeleteMCPServerOAuthClientSecret(ctx, tc.oauthName); err != nil {
				t.Fatalf("DeleteMCPServerOAuthClientSecret() error = %v", err)
			}
			if got, err := ResolveMCPServerBearer(ctx, tc.bearerName); err != nil || got != bearer {
				t.Fatalf("bearer after OAuth delete = %q, %v; want %q", got, err, bearer)
			}
			if got, err := ResolveMCPServerHeader(ctx, tc.bearerName, "token"); err != nil || got != headerSecret {
				t.Fatalf("header after OAuth delete = %q, %v; want %q", got, err, headerSecret)
			}
		})
	}
}

// TestMCPOAuthFileStoreRoundTrip verifies the separate OAuth namespace keeps
// working on the encrypted-file fallback used when no OS keychain exists.
func TestMCPOAuthFileStoreRoundTrip(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	ctx := testContext(t)
	SetCredentialsPathForTesting(filepath.Join(t.TempDir(), "creds.json"))
	t.Cleanup(func() {
		SetCredentialsPathForTesting("")
		ResetForTesting()
	})
	SetActiveBackendForTesting(func(_ context.Context, service string) Store {
		store, err := sharedEncryptedFileStore(service)
		if err != nil {
			t.Fatalf("sharedEncryptedFileStore(%q): %v", service, err)
		}
		return store
	})

	const server = "oauth"
	if err := SetMCPServerBearer(ctx, server, "b"); err != nil {
		t.Fatalf("SetMCPServerBearer() error = %v", err)
	}
	if err := SetMCPServerOAuth(ctx, server, MCPOAuthRecord{ServerURL: "https://x/mcp", AccessToken: "at"}); err != nil {
		t.Fatalf("SetMCPServerOAuth() error = %v", err)
	}
	if got, err := ResolveMCPServerBearer(ctx, server); err != nil || got != "b" {
		t.Fatalf("ResolveMCPServerBearer() = %q, %v; want b", got, err)
	}
	if rec, err := ResolveMCPServerOAuth(ctx, server); err != nil || rec == nil || rec.AccessToken != "at" {
		t.Fatalf("ResolveMCPServerOAuth() = %+v, %v", rec, err)
	}
}
