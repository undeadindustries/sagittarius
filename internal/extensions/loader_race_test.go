package extensions

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// writeMCPExtension creates an extension that declares one HTTP MCP server
// with headers and scopes, so copy-isolation checks have reference-typed
// fields to probe.
func writeMCPExtension(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	manifest := `{"name":"` + name + `","version":"1.0.0","mcpServers":{"srv":{"httpUrl":"https://example.test/mcp","headers":{"X-Team":"core"},"oauth":{"scopes":["read"]}}}}`
	if err := os.WriteFile(filepath.Join(dir, "gemini-extension.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest %q: %v", name, err)
	}
}

// TestLoaderConcurrentReloadAndReads is the -race regression for the daemon
// OAuth goroutine reading ActiveMCPServers while the runtime reloads
// extensions. Before Loader had a mutex this tripped the race detector.
func TestLoaderConcurrentReloadAndReads(t *testing.T) {
	root := extensionsRoot(t)
	writeMCPExtension(t, filepath.Join(root, "alpha"), "alpha")

	l := NewLoader()
	if err := l.Reload(nil); err != nil {
		t.Fatalf("initial Reload: %v", err)
	}

	const iterations = 50
	var wg sync.WaitGroup
	errs := make(chan error, iterations)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range iterations {
			if err := l.Reload(nil); err != nil {
				errs <- err
				return
			}
		}
	}()
	readers := []func(){
		func() { _ = l.Extensions() },
		func() { _ = l.ActiveMCPServers() },
		func() { _ = l.ActiveSkills() },
		func() { _ = l.ActiveAgents() },
	}
	for _, read := range readers {
		wg.Add(1)
		go func(read func()) {
			defer wg.Done()
			for range iterations {
				read()
			}
		}(read)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Reload: %v", err)
	}
	if got := len(l.ActiveMCPServers()); got != 1 {
		t.Fatalf("ActiveMCPServers len = %d, want 1", got)
	}
}

// TestLoaderAccessorsReturnIsolatedCopies pins that mutating accessor results
// never writes through to loader state shared with other goroutines.
func TestLoaderAccessorsReturnIsolatedCopies(t *testing.T) {
	root := extensionsRoot(t)
	writeMCPExtension(t, filepath.Join(root, "alpha"), "alpha")

	l := NewLoader()
	if err := l.Reload(nil); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(t *testing.T)
	}{
		{
			name: "ActiveMCPServers headers and scopes",
			mutate: func(t *testing.T) {
				cfg, ok := l.ActiveMCPServers()["alpha-srv"]
				if !ok {
					t.Fatal("alpha-srv missing")
				}
				cfg.Headers["X-Team"] = "mutated"
				cfg.OAuth.Scopes[0] = "mutated"
			},
		},
		{
			name: "Extensions MCPServer map",
			mutate: func(t *testing.T) {
				exts := l.Extensions()
				if len(exts) != 1 {
					t.Fatalf("Extensions len = %d, want 1", len(exts))
				}
				exts[0].MCPServer["srv"] = exts[0].MCPServer["injected"]
				delete(exts[0].MCPServer, "srv")
				exts[0].Name = "mutated"
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.mutate(t)
			cfg, ok := l.ActiveMCPServers()["alpha-srv"]
			if !ok {
				t.Fatal("alpha-srv missing after caller mutation")
			}
			if got := cfg.Headers["X-Team"]; got != "core" {
				t.Fatalf("header = %q, want core", got)
			}
			if got := cfg.OAuth.Scopes[0]; got != "read" {
				t.Fatalf("scope = %q, want read", got)
			}
		})
	}
}
