// Package archtest holds architecture-boundary tests. It has no production code;
// it exists so `go test ./...` enforces the import seams documented in AGENTS.md.
package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const modulePrefix = "github.com/undeadindustries/sagittarius/"

// charmPrefix is the import-path prefix for the charm UI libraries (bubbletea,
// bubbles, lipgloss, x/vt, x/ansi, …). The TUI seam keeps these out of the
// agent/core packages so the UI stays swappable.
const charmPrefix = "github.com/charmbracelet/"

// charmAllowedDirs are the module-relative directory prefixes permitted to import
// charm. Everything else (notably internal/agent and internal/slash) must stay
// charm-free so the agent core never depends on a concrete UI toolkit.
var charmAllowedDirs = []string{
	"internal/ui/",    // the Bubble Tea UI implementation and its dialog leaves
	"internal/tools/", // shell.go/ptyrun.go use x/vt + x/ansi for PTY emulation
}

// skipNonModuleDir reports whether a directory encountered while walking from
// root should be skipped because it is VCS/vendor/fixture state or a nested Go
// module / nested git repository (such as desktop/, which has its own boundary
// test, or an isolated worktree).
func skipNonModuleDir(root, path, name string) bool {
	switch name {
	case ".git", "vendor", "testdata", "node_modules":
		return true
	}
	if path != root {
		if _, err := os.Lstat(filepath.Join(path, "go.mod")); err == nil {
			return true
		}
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
			return true
		}
	}
	return false
}

// TestNoCharmOutsideUI walks every Go file in the module and fails if any file
// outside the allowed directories imports a charm package.
func TestNoCharmOutsideUI(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipNonModuleDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", rel, err)
			return nil
		}
		for _, imp := range f.Imports {
			ipath := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(ipath, charmPrefix) {
				continue
			}
			if !allowedCharmFile(rel) {
				t.Errorf("forbidden charm import %q in %s: charm is only allowed under %s", ipath, rel, strings.Join(charmAllowedDirs, ", "))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
}

// TestAgentAndSlashHaveNoCharm is a focused assertion of the most important half
// of the rule: the agent core and slash layer must never import charm.
func TestAgentAndSlashHaveNoCharm(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	for _, pkg := range []string{"internal/agent", "internal/slash"} {
		dir := filepath.Join(root, filepath.FromSlash(pkg))
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Errorf("parse %s: %v", path, err)
				return nil
			}
			for _, imp := range f.Imports {
				if strings.HasPrefix(strings.Trim(imp.Path.Value, `"`), charmPrefix) {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s must not import charm (%s)", pkg, filepath.ToSlash(rel))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", pkg, err)
		}
	}
}

// TestGoogleChatLeafBoundary asserts that internal/googlechat is a strict leaf
// package and never imports internal/agent or internal/ui.
func TestGoogleChatLeafBoundary(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	dir := filepath.Join(root, "internal", "googlechat")

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}
		for _, imp := range f.Imports {
			ipath := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(ipath, "/internal/agent") || strings.Contains(ipath, "/internal/ui") {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("internal/googlechat must not import %s (found in %s)", ipath, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/googlechat: %v", err)
	}
}

// TestNoGetwdBelowCmd enforces that non-test production files outside cmd/
// never reference os.Getwd (either called directly or stored as a function
// value). Multi-project hosts pass explicit workspace roots instead.
func TestNoGetwdBelowCmd(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipNonModuleDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "cmd/") || strings.HasPrefix(rel, "tests/") {
			return nil
		}

		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", rel, err)
			return nil
		}

		osAliases := map[string]bool{}
		for _, imp := range f.Imports {
			if strings.Trim(imp.Path.Value, `"`) != "os" {
				continue
			}
			switch {
			case imp.Name == nil:
				osAliases["os"] = true
			case imp.Name.Name == ".":
				t.Errorf("dot import of \"os\" is forbidden in %s", rel)
			case imp.Name.Name != "_":
				osAliases[imp.Name.Name] = true
			}
		}
		if len(osAliases) == 0 {
			return nil
		}

		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel == nil || sel.Sel.Name != "Getwd" {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || !osAliases[ident.Name] {
				return true
			}
			pos := fset.Position(sel.Pos())
			t.Errorf("forbidden %s.Getwd reference at %s:%d: pass an explicit workspace root instead", ident.Name, rel, pos.Line)
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
}

// TestProtocolImportsOnlyStdlibAndSelf asserts that pkg/protocol/... depends
// only on the Go standard library and pkg/protocol/..., and that the legacy
// internal/protocol path does not reappear.
func TestProtocolImportsOnlyStdlibAndSelf(t *testing.T) {
	root := moduleRoot(t)
	if _, err := os.Stat(filepath.Join(root, "internal", "protocol")); err == nil {
		t.Fatal("internal/protocol must not exist; protocol wire types live in pkg/protocol")
	}

	dir := filepath.Join(root, "pkg", "protocol")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("stat pkg/protocol: %v", err)
	}

	fset := token.NewFileSet()
	const selfPrefix = modulePrefix + "pkg/protocol"
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ipath := strings.Trim(imp.Path.Value, `"`)
			if isStdlibImport(ipath) {
				continue
			}
			if ipath == selfPrefix || strings.HasPrefix(ipath, selfPrefix+"/") {
				continue
			}
			t.Errorf("pkg/protocol must import only stdlib or itself; found %q in %s", ipath, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk pkg/protocol: %v", err)
	}
}

// TestPkgClientImportsOnlyStdlibAndProtocol asserts that pkg/client/... depends
// only on the Go standard library, pkg/protocol/..., and pkg/client/... so
// external modules (such as desktop/) never transitively pull in internal
// engine or TUI packages.
func TestPkgClientImportsOnlyStdlibAndProtocol(t *testing.T) {
	root := moduleRoot(t)
	dir := filepath.Join(root, "pkg", "client")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("stat pkg/client: %v", err)
	}

	fset := token.NewFileSet()
	const (
		protoPrefix = modulePrefix + "pkg/protocol"
		selfPrefix  = modulePrefix + "pkg/client"
	)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ipath := strings.Trim(imp.Path.Value, `"`)
			if isStdlibImport(ipath) {
				continue
			}
			if ipath == protoPrefix || strings.HasPrefix(ipath, protoPrefix+"/") ||
				ipath == selfPrefix || strings.HasPrefix(ipath, selfPrefix+"/") {
				continue
			}
			t.Errorf("pkg/client must import only stdlib, pkg/protocol, or itself; found %q in %s", ipath, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk pkg/client: %v", err)
	}
}

// TestNoCharmIn20Packages enforces that internal/engine, internal/daemon,
// pkg/protocol, pkg/client, internal/client, internal/launcher, and desktop/
// never import Charm TUI packages.
func TestNoCharmIn20Packages(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()

	for _, pkg := range []string{
		"internal/engine",
		"internal/daemon",
		"internal/toolhost",
		"internal/remote",
		"pkg/protocol",
		"pkg/client",
		"internal/client",
		"internal/launcher",
		"desktop",
	} {
		dir := filepath.Join(root, filepath.FromSlash(pkg))
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Errorf("parse %s: %v", path, err)
				return nil
			}
			for _, imp := range f.Imports {
				ipath := strings.Trim(imp.Path.Value, `"`)
				if strings.HasPrefix(ipath, charmPrefix) {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s must not import charm (%s in %s)", pkg, ipath, filepath.ToSlash(rel))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", pkg, err)
		}
	}
}

// TestDesktopProtocolClientSeam enforces that desktop/ is a pure protocol
// client: any import from the root sagittarius module must come exclusively
// from pkg/protocol/... or pkg/client/... (never internal/... or cmd/...).
func TestDesktopProtocolClientSeam(t *testing.T) {
	root := moduleRoot(t)
	dir := filepath.Join(root, "desktop")
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return
	}

	const (
		protoPrefix   = modulePrefix + "pkg/protocol"
		clientPrefix  = modulePrefix + "pkg/client"
		desktopPrefix = modulePrefix + "desktop"
	)
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ipath := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(ipath, modulePrefix) {
				continue
			}
			if ipath == protoPrefix || strings.HasPrefix(ipath, protoPrefix+"/") ||
				ipath == clientPrefix || strings.HasPrefix(ipath, clientPrefix+"/") ||
				ipath == desktopPrefix || strings.HasPrefix(ipath, desktopPrefix+"/") {
				continue
			}
			t.Errorf("desktop/ may import only pkg/protocol, pkg/client, or desktop/... from %s; found %q in %s", strings.TrimSuffix(modulePrefix, "/"), ipath, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk desktop/: %v", err)
	}
}

// TestRemoteAndToolHostCredentialIsolation enforces that internal/toolhost and
// internal/remote never import internal/credentials, internal/provider, or
// internal/agent, keeping API keys and provider logic strictly off the proxy
// and SSH transport import graphs.
func TestRemoteAndToolHostCredentialIsolation(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	forbidden := []string{
		modulePrefix + "internal/credentials",
		modulePrefix + "internal/provider",
		modulePrefix + "internal/agent",
	}
	for _, pkg := range []string{"internal/toolhost", "internal/remote"} {
		dir := filepath.Join(root, filepath.FromSlash(pkg))
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Errorf("parse %s: %v", path, err)
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			for _, imp := range f.Imports {
				ipath := strings.Trim(imp.Path.Value, `"`)
				for _, bad := range forbidden {
					if ipath == bad || strings.HasPrefix(ipath, bad+"/") {
						t.Errorf("%s must not import %s (found in %s)", pkg, ipath, rel)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", pkg, err)
		}
	}
}

// TestWorkspacePackagesDoNotBypassHost ensures workspace-facing packages do not
// introduce direct os/exec/filepath.Walk* calls outside explicit local-fallback
// adapters, preventing silent regressions on remote SSH workspaces.
func TestWorkspacePackagesDoNotBypassHost(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()

	inspectedDirs := []string{
		"internal/atmention",
		"internal/skills",
		"internal/agents",
		"internal/hooks",
		"internal/lsp",
		"internal/mcp",
		"internal/diagnostics",
		"internal/tools/checks",
	}
	allowedFallbackFiles := map[string]bool{
		"internal/skills/loader.go":       true, // osFS local default
		"internal/agents/loader.go":       true, // osFS local default
		"internal/hooks/runner.go":        true, // localCommandExec default
		"internal/hooks/trust.go":         true, // client-local trust file
		"internal/lsp/client.go":          true, // startLocalProcess default
		"internal/mcp/client.go":          true, // client-local stdio transport
		"internal/diagnostics/collect.go": true, // osProbeFS local default
		"internal/tools/checks/detect.go": true, // DetectWithStat os.Stat default
		"internal/tools/checks/run.go":    true, // defaultCommandRunner fallback
	}
	forbiddenOS := map[string]bool{
		"ReadFile": true, "WriteFile": true, "ReadDir": true,
		"Stat": true, "Lstat": true, "Open": true, "OpenFile": true, "Create": true,
	}
	forbiddenExec := map[string]bool{
		"Command": true, "CommandContext": true,
	}
	forbiddenFilepath := map[string]bool{
		"Walk": true, "WalkDir": true,
	}

	for _, pkg := range inspectedDirs {
		dir := filepath.Join(root, filepath.FromSlash(pkg))
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if allowedFallbackFiles[rel] {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Errorf("parse %s: %v", rel, err)
				return nil
			}
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || sel.Sel == nil {
					return true
				}
				ident, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				pos := fset.Position(sel.Pos())
				switch ident.Name {
				case "os":
					if forbiddenOS[sel.Sel.Name] {
						t.Errorf("direct os.%s in %s:%d bypasses tools.Host; route workspace I/O through Host/FS", sel.Sel.Name, rel, pos.Line)
					}
				case "exec":
					if forbiddenExec[sel.Sel.Name] {
						t.Errorf("direct exec.%s in %s:%d bypasses tools.Host; route subprocesses through Host", sel.Sel.Name, rel, pos.Line)
					}
				case "filepath":
					if forbiddenFilepath[sel.Sel.Name] {
						t.Errorf("direct filepath.%s in %s:%d bypasses tools.Host; use tools.Walker or Host.ReadDir", sel.Sel.Name, rel, pos.Line)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", pkg, err)
		}
	}
}

func isStdlibImport(importPath string) bool {
	first, _, _ := strings.Cut(importPath, "/")
	return !strings.Contains(first, ".")
}

// TestInternalTLSCAImportsOnlyStdlibAndCredentials guarantees that
// internal/tlsca stays a minimal PKI package with zero third-party or UI/daemon
// imports, depending only on the Go standard library and internal/credentials.
func TestInternalTLSCAImportsOnlyStdlibAndCredentials(t *testing.T) {
	root := moduleRoot(t)
	tlscaDir := filepath.Join(root, "internal", "tlsca")
	fset := token.NewFileSet()
	const (
		selfPrefix = modulePrefix + "internal/tlsca"
		credPrefix = modulePrefix + "internal/credentials"
		// winsec is the Windows owner-only DACL leaf (stdlib + x/sys); tlsca
		// needs it because NTFS ignores chmod 0700 on the key directory.
		winsecPrefix = modulePrefix + "internal/winsec"
	)

	err := filepath.WalkDir(tlscaDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse %s: %v", path, parseErr)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ipath, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				continue
			}
			if isStdlibImport(ipath) || ipath == credPrefix || ipath == winsecPrefix || ipath == selfPrefix || strings.HasPrefix(ipath, selfPrefix+"/") {
				continue
			}
			t.Errorf("internal/tlsca must import only stdlib, internal/credentials, or internal/winsec; found %q in %s", ipath, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/tlsca: %v", err)
	}
}

// TestTCPListenRestrictedToDaemonTCP ensures no non-test production file
// outside internal/daemon/tcp.go opens a TCP or TLS listener, and that
// InsecureSkipVerify never appears in production code.
func TestTCPListenRestrictedToDaemonTCP(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	scanDirs := []string{"cmd", "internal", "pkg", "desktop"}

	for _, top := range scanDirs {
		dir := filepath.Join(root, top)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" || name == "vendor" || name == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, parseErr := parser.ParseFile(fset, path, nil, 0)
			if parseErr != nil {
				t.Errorf("parse %s: %v", path, parseErr)
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)

			ast.Inspect(f, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.Ident:
					if node.Name == "InsecureSkipVerify" {
						pos := fset.Position(node.Pos())
						t.Errorf("forbidden InsecureSkipVerify in %s:%d", rel, pos.Line)
					}
				case *ast.CallExpr:
					sel, ok := node.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkgIdent, ok := sel.X.(*ast.Ident)
					if !ok {
						return true
					}
					if rel == "internal/daemon/tcp.go" {
						return true
					}
					call := pkgIdent.Name + "." + sel.Sel.Name
					switch call {
					case "tls.Listen", "net.ListenTCP", "http.ListenAndServe", "http.ListenAndServeTLS":
						pos := fset.Position(node.Pos())
						t.Errorf("forbidden TCP/HTTP listener %s in %s:%d (only internal/daemon/tcp.go may listen on TCP)", call, rel, pos.Line)
					case "net.Listen":
						if rel == "internal/mcp/oauth_loopback.go" && isLoopbackIPv4ListenCall(node) {
							return true
						}
						if len(node.Args) > 0 {
							if lit, ok := node.Args[0].(*ast.BasicLit); ok {
								netw, _ := strconv.Unquote(lit.Value)
								if strings.HasPrefix(netw, "tcp") {
									pos := fset.Position(node.Pos())
									t.Errorf("forbidden net.Listen(%q) in %s:%d (only internal/daemon/tcp.go may listen on TCP)", netw, rel, pos.Line)
								}
							}
						}
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", top, err)
		}
	}
}

// isLoopbackIPv4ListenCall permits net.Listen("tcp4", "127.0.0.1:...") strictly
// for the one-shot RFC 8252 loopback OAuth callback receiver.
func isLoopbackIPv4ListenCall(call *ast.CallExpr) bool {
	if len(call.Args) != 2 {
		return false
	}
	netLit, ok := call.Args[0].(*ast.BasicLit)
	if !ok {
		return false
	}
	if netw, err := strconv.Unquote(netLit.Value); err != nil || netw != "tcp4" {
		return false
	}
	switch addr := call.Args[1].(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(addr.Value)
		return err == nil && strings.HasPrefix(s, "127.0.0.1:")
	case *ast.BinaryExpr:
		if lit, ok := addr.X.(*ast.BasicLit); ok {
			s, err := strconv.Unquote(lit.Value)
			return err == nil && strings.HasPrefix(s, "127.0.0.1:")
		}
	}
	return false
}

func allowedCharmFile(rel string) bool {
	for _, dir := range charmAllowedDirs {
		if strings.HasPrefix(rel, dir) {
			return true
		}
	}
	return false
}

// moduleRoot returns the repository root, derived from this test file's location
// (internal/archtest is two levels below the module root).
func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// TestFSServiceBoundary ensures internal/fsservice stays decoupled from UI,
// agent, and daemon layers (importing only stdlib, internal/tools, and pkg/protocol).
func TestFSServiceBoundary(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	dir := filepath.Join(root, "internal", "fsservice")

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse %s: %v", path, parseErr)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ipath, _ := strconv.Unquote(imp.Path.Value)
			for _, bad := range []string{
				modulePrefix + "internal/agent",
				modulePrefix + "internal/daemon",
				modulePrefix + "internal/ui",
				charmPrefix,
			} {
				if ipath == bad || strings.HasPrefix(ipath, bad) {
					t.Errorf("internal/fsservice must not import %q (found in %s)", ipath, rel)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/fsservice: %v", err)
	}
}

// TestTermServiceBoundary ensures internal/termservice stays decoupled from UI,
// agent, daemon, and Charm packages (importing only stdlib and internal/tools).
func TestTermServiceBoundary(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	dir := filepath.Join(root, "internal", "termservice")

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse %s: %v", path, parseErr)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ipath, _ := strconv.Unquote(imp.Path.Value)
			for _, bad := range []string{
				modulePrefix + "internal/agent",
				modulePrefix + "internal/daemon",
				modulePrefix + "internal/ui",
				charmPrefix,
			} {
				if ipath == bad || strings.HasPrefix(ipath, bad) {
					t.Errorf("internal/termservice must not import %q (found in %s)", ipath, rel)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/termservice: %v", err)
	}
}

// TestFSWatchBoundary ensures internal/fswatch remains a minimal leaf package
// importing only the Go standard library and github.com/fsnotify/fsnotify so
// both internal/daemon and internal/toolhost can share it safely.
func TestFSWatchBoundary(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	dir := filepath.Join(root, "internal", "fswatch")

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse %s: %v", path, parseErr)
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			ipath, _ := strconv.Unquote(imp.Path.Value)
			if ipath == "github.com/fsnotify/fsnotify" {
				continue
			}
			// Stdlib packages never contain a dot in their first path element.
			firstSeg, _, _ := strings.Cut(ipath, "/")
			if strings.Contains(firstSeg, ".") {
				t.Errorf("internal/fswatch must import only stdlib and github.com/fsnotify/fsnotify (found %q in %s)", ipath, rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/fswatch: %v", err)
	}
}
