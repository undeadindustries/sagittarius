package credentials

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestMCPHeaderSecretRoundTrip(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	ctx := testContext(t)
	stores := useMemoryBackends(t)

	const (
		server = "mempalace"
		header = "CF-Access-Client-Secret"
		secret = "cfast_12345"
		bearer = "bearer-token-xyz"
	)

	// Set both bearer and a header secret on the same server.
	if err := SetMCPServerBearer(ctx, server, bearer); err != nil {
		t.Fatalf("SetMCPServerBearer() error = %v", err)
	}
	if err := SetMCPServerHeaderSecret(ctx, server, header, secret); err != nil {
		t.Fatalf("SetMCPServerHeaderSecret() error = %v", err)
	}

	// Verify both can be resolved independently.
	gotBearer, err := ResolveMCPServerBearer(ctx, server)
	if err != nil {
		t.Fatalf("ResolveMCPServerBearer() error = %v", err)
	}
	if gotBearer != bearer {
		t.Fatalf("ResolveMCPServerBearer() = %q, want %q", gotBearer, bearer)
	}

	gotSecret, err := ResolveMCPServerHeader(ctx, server, header)
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader() error = %v", err)
	}
	if gotSecret != secret {
		t.Fatalf("ResolveMCPServerHeader() = %q, want %q", gotSecret, secret)
	}

	// Verify internal storage layout: same service, different accounts.
	svc := MCPServerServiceName(server)
	s := stores[svc]
	if s == nil {
		t.Fatalf("store for %q is nil", svc)
	}
	if s.values[server] != bearer {
		t.Errorf("bearer stored under account %q = %q, want %q", server, s.values[server], bearer)
	}
	if s.values["header:"+header] != secret {
		t.Errorf("header secret stored under account %q = %q, want %q", "header:"+header, s.values["header:"+header], secret)
	}

	// Delete header secret only. Bearer must remain.
	if err := DeleteMCPServerHeader(ctx, server, header); err != nil {
		t.Fatalf("DeleteMCPServerHeader() error = %v", err)
	}
	gotSecret, err = ResolveMCPServerHeader(ctx, server, header)
	if err != nil {
		t.Fatalf("after delete ResolveMCPServerHeader() error = %v", err)
	}
	if gotSecret != "" {
		t.Fatalf("after delete ResolveMCPServerHeader() = %q, want empty", gotSecret)
	}
	gotBearer, err = ResolveMCPServerBearer(ctx, server)
	if err != nil || gotBearer != bearer {
		t.Fatalf("bearer should survive header deletion: got %q, err = %v", gotBearer, err)
	}

	// Delete bearer.
	if err := DeleteMCPServerBearer(ctx, server); err != nil {
		t.Fatalf("DeleteMCPServerBearer() error = %v", err)
	}
	gotBearer, err = ResolveMCPServerBearer(ctx, server)
	if err != nil || gotBearer != "" {
		t.Fatalf("after delete ResolveMCPServerBearer() = %q, want empty", gotBearer)
	}

	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	rec := MCPOAuthRecord{
		ServerURL:    "https://mcp.clickup.com/mcp",
		Resource:     "https://mcp.clickup.com/mcp",
		Issuer:       "https://mcp.clickup.com",
		TokenURL:     "https://mcp.clickup.com/oauth/token",
		ClientID:     "dcr-client-1",
		AccessToken:  "at-123",
		RefreshToken: "rt-456",
		Expiry:       exp,
	}
	if err := SetMCPServerOAuth(ctx, server, rec); err != nil {
		t.Fatalf("SetMCPServerOAuth() error = %v", err)
	}
	if err := SetMCPServerOAuthClientSecret(ctx, server, "cs-secret-789"); err != nil {
		t.Fatalf("SetMCPServerOAuthClientSecret() error = %v", err)
	}
	gotOAuth, err := ResolveMCPServerOAuth(ctx, server)
	if err != nil || gotOAuth == nil {
		t.Fatalf("ResolveMCPServerOAuth() = %+v, err = %v", gotOAuth, err)
	}
	if gotOAuth.AccessToken != "at-123" || gotOAuth.RefreshToken != "rt-456" || !gotOAuth.Expiry.Equal(exp) {
		t.Fatalf("ResolveMCPServerOAuth() = %+v, want matching record", gotOAuth)
	}
	gotCS, err := ResolveMCPServerOAuthClientSecret(ctx, server)
	if err != nil || gotCS != "cs-secret-789" {
		t.Fatalf("ResolveMCPServerOAuthClientSecret() = %q, err = %v", gotCS, err)
	}
	if err := DeleteMCPServerOAuth(ctx, server); err != nil {
		t.Fatalf("DeleteMCPServerOAuth() error = %v", err)
	}
	if after, err := ResolveMCPServerOAuth(ctx, server); err != nil || after != nil {
		t.Fatalf("after DeleteMCPServerOAuth() = %+v, err = %v", after, err)
	}
	if err := DeleteMCPServerOAuthClientSecret(ctx, server); err != nil {
		t.Fatalf("DeleteMCPServerOAuthClientSecret() error = %v", err)
	}
	if afterCS, err := ResolveMCPServerOAuthClientSecret(ctx, server); err != nil || afterCS != "" {
		t.Fatalf("after DeleteMCPServerOAuthClientSecret() = %q, err = %v", afterCS, err)
	}
}

func TestMCPHeaderSecretFileStoreRoundTrip(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	ctx := testContext(t)

	tmpDir := t.TempDir()
	credPath := filepath.Join(tmpDir, "test-credentials.json")
	SetCredentialsPathForTesting(credPath)
	t.Cleanup(func() {
		SetCredentialsPathForTesting("")
		ResetForTesting()
	})

	// Force file storage backend by making keyring unavailable.
	SetActiveBackendForTesting(func(_ context.Context, service string) Store {
		store, err := sharedEncryptedFileStore(service)
		if err != nil {
			t.Fatalf("sharedEncryptedFileStore(%q): %v", service, err)
		}
		return store
	})

	const (
		server = "cloudflare-mcp"
		header = "CF-Access-Client-Secret"
		secret = "cfast_secret_value_999"
	)

	if err := SetMCPServerHeaderSecret(ctx, server, header, secret); err != nil {
		t.Fatalf("SetMCPServerHeaderSecret() error = %v", err)
	}

	got, err := ResolveMCPServerHeader(ctx, server, header)
	if err != nil {
		t.Fatalf("ResolveMCPServerHeader() error = %v", err)
	}
	if got != secret {
		t.Fatalf("ResolveMCPServerHeader() = %q, want %q", got, secret)
	}

	if err := DeleteMCPServerHeader(ctx, server, header); err != nil {
		t.Fatalf("DeleteMCPServerHeader() error = %v", err)
	}

	got, err = ResolveMCPServerHeader(ctx, server, header)
	if err != nil {
		t.Fatalf("after delete ResolveMCPServerHeader() error = %v", err)
	}
	if got != "" {
		t.Fatalf("after delete ResolveMCPServerHeader() = %q, want empty", got)
	}
}
