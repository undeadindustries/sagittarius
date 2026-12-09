package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/tools"
)

// lexicalTestRoot is a fake POSIX workspace root for checks that never touch
// the filesystem (the filter is built without a resolver).
const lexicalTestRoot = "/srv/proj"

func newLexicalFilter(t *testing.T) *lspFilter {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("lexical filter tests use POSIX paths")
	}
	return newLSPFilter(lexicalTestRoot, "", nil)
}

// decodeLSP unmarshals one relay message into a generic map.
func decodeLSP(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode %q: %v", b, err)
	}
	return m
}

// lspErrorCode returns the error.code of a JSON-RPC error reply, or 0.
func lspErrorCode(t *testing.T, b []byte) int {
	t.Helper()
	m := decodeLSP(t, b)
	e, ok := m["error"].(map[string]any)
	if !ok {
		return 0
	}
	code, ok := e["code"].(float64)
	if !ok {
		t.Fatalf("error without numeric code: %s", b)
	}
	return int(code)
}

func didOpen(uri string) string {
	return `{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"` + uri + `","languageId":"go","version":1,"text":""}}}`
}

func TestLSPFilterClientAllowlist(t *testing.T) {
	tests := []struct {
		name        string
		msg         string
		wantForward bool
		wantReply   int // expected JSON-RPC error code in Reply; 0 means no reply
		wantExit    bool
	}{
		{name: "hover forwarded", msg: `{"jsonrpc":"2.0","id":1,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///srv/proj/a.go"},"position":{"line":0,"character":0}}}`, wantForward: true},
		{name: "completion forwarded", msg: `{"jsonrpc":"2.0","id":2,"method":"textDocument/completion","params":{"textDocument":{"uri":"file:///srv/proj/a.go"},"position":{"line":0,"character":0}}}`, wantForward: true},
		{name: "resolve forwarded", msg: `{"jsonrpc":"2.0","id":3,"method":"completionItem/resolve","params":{"label":"x"}}`, wantForward: true},
		{name: "cancel forwarded", msg: `{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":2}}`, wantForward: true},
		{name: "didChangeConfiguration notification dropped", msg: `{"jsonrpc":"2.0","method":"workspace/didChangeConfiguration","params":{"settings":{}}}`},
		{name: "didChangeConfiguration request refused", msg: `{"jsonrpc":"2.0","id":9,"method":"workspace/didChangeConfiguration","params":{"settings":{}}}`, wantReply: lspCodeMethodNotFound},
		{name: "exit forwarded and flagged", msg: `{"jsonrpc":"2.0","method":"exit"}`, wantForward: true, wantExit: true},
		{name: "rename request refused", msg: `{"jsonrpc":"2.0","id":4,"method":"textDocument/rename","params":{"textDocument":{"uri":"file:///srv/proj/a.go"},"position":{"line":0,"character":0},"newName":"y"}}`, wantReply: lspCodeMethodNotFound},
		{name: "formatting request refused", msg: `{"jsonrpc":"2.0","id":5,"method":"textDocument/formatting","params":{"textDocument":{"uri":"file:///srv/proj/a.go"}}}`, wantReply: lspCodeMethodNotFound},
		{name: "executeCommand refused", msg: `{"jsonrpc":"2.0","id":6,"method":"workspace/executeCommand","params":{"command":"rm"}}`, wantReply: lspCodeMethodNotFound},
		{name: "disallowed notification dropped", msg: `{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[]}}`},
		{name: "client response dropped", msg: `{"jsonrpc":"2.0","id":7,"result":null}`},
		{name: "client error response dropped", msg: `{"jsonrpc":"2.0","id":"srv-1","error":{"code":-32601,"message":"Method not found"}}`},
		{name: "malformed json", msg: `{"jsonrpc":"2.0",`, wantReply: lspCodeParseError},
		{name: "not an object", msg: `[1,2]`, wantReply: lspCodeParseError},
		{name: "trailing data", msg: `{"jsonrpc":"2.0","method":"exit"}{}`, wantReply: lspCodeParseError},
		{name: "request without uri", msg: `{"jsonrpc":"2.0","id":8,"method":"textDocument/hover","params":{}}`, wantReply: lspCodeInvalidParams},
		{name: "notification without uri dropped", msg: `{"jsonrpc":"2.0","method":"textDocument/didSave","params":{}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newLexicalFilter(t)
			v := f.FromClient([]byte(tc.msg))
			if v.Violation != "" {
				t.Fatalf("unexpected violation: %s", v.Violation)
			}
			if got := len(v.Forward) > 0; got != tc.wantForward {
				t.Fatalf("forward = %v, want %v (%q)", got, tc.wantForward, v.Forward)
			}
			if tc.wantReply == 0 && v.Reply != nil {
				t.Fatalf("unexpected reply %s", v.Reply)
			}
			if tc.wantReply != 0 {
				if v.Reply == nil {
					t.Fatal("expected a daemon reply")
				}
				if got := lspErrorCode(t, v.Reply); got != tc.wantReply {
					t.Fatalf("reply code = %d, want %d", got, tc.wantReply)
				}
			}
			if v.ClientExit != tc.wantExit {
				t.Fatalf("ClientExit = %v, want %v", v.ClientExit, tc.wantExit)
			}
		})
	}
}

func TestLSPFilterRefusedRequestEchoesID(t *testing.T) {
	f := newLexicalFilter(t)
	v := f.FromClient([]byte(`{"jsonrpc":"2.0","id":"abc","method":"textDocument/rename","params":{}}`))
	m := decodeLSP(t, v.Reply)
	if m["id"] != "abc" {
		t.Fatalf("reply id = %v, want abc", m["id"])
	}
}

// TestLSPFilterRejectsDuplicateKeys covers the smuggling gap where Go's
// case-insensitive, last-wins typed decode validates one field while an
// exact-match language server reads another.
func TestLSPFilterRejectsDuplicateKeys(t *testing.T) {
	tests := []struct {
		name string
		msg  string
	}{
		{name: "exact duplicate method", msg: `{"jsonrpc":"2.0","id":1,"method":"workspace/executeCommand","method":"textDocument/hover","params":{"textDocument":{"uri":"file:///srv/proj/a.go"}}}`},
		{name: "case-variant textDocument", msg: `{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///etc/passwd"},"textdocument":{"uri":"file:///srv/proj/a.py"}}}`},
		{name: "case-variant uri", msg: `{"jsonrpc":"2.0","id":2,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///etc/passwd","URI":"file:///srv/proj/a.go"}}}`},
		{name: "case-variant method", msg: `{"jsonrpc":"2.0","id":3,"method":"workspace/executeCommand","Method":"textDocument/hover","params":{"textDocument":{"uri":"file:///srv/proj/a.go"}}}`},
		{name: "unicode escape spelling", msg: `{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///etc/passwd"},"textDocumen\u0074":{"uri":"file:///srv/proj/a.py"}}}`},
		{name: "kelvin sign folds to k", msg: `{"jsonrpc":"2.0","id":4,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///srv/proj/a.go"},"position":{"line":0,"character":0}},"\u212Aind":1,"kind":2}`},
		{name: "nested inside array", msg: `{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"file:///srv/proj/a.go","version":2},"contentChanges":[{"text":"a","TEXT":"b"}]}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newLexicalFilter(t)
			v := f.FromClient([]byte(tc.msg))
			if v.Violation == "" {
				t.Fatalf("duplicate keys accepted: forward=%q reply=%s", v.Forward, v.Reply)
			}
			if len(v.Forward) != 0 {
				t.Fatalf("violating message forwarded: %q", v.Forward)
			}
		})
	}
}

func TestLSPFilterServerDuplicateKeysFatal(t *testing.T) {
	tests := []struct {
		name  string
		msg   string
		fatal bool
	}{
		{name: "case-variant id", msg: `{"jsonrpc":"2.0","id":1,"ID":2,"result":null}`, fatal: true},
		{name: "case-variant method", msg: `{"jsonrpc":"2.0","method":"window/logMessage","METHOD":"workspace/applyEdit","params":{}}`, fatal: true},
		{name: "nested diagnostics uri", msg: `{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file:///srv/proj/a.go","Uri":"file:///etc/passwd","diagnostics":[]}}`, fatal: true},
		{name: "distinct keys fine", msg: `{"jsonrpc":"2.0","id":1,"result":{"a":1,"b":[{"a":1}]}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newLexicalFilter(t)
			v := f.FromServer([]byte(tc.msg))
			if got := v.Fatal != ""; got != tc.fatal {
				t.Fatalf("fatal = %q, want fatal=%v", v.Fatal, tc.fatal)
			}
			if tc.fatal && v.ToClient != nil {
				t.Fatalf("ambiguous frame relayed: %s", v.ToClient)
			}
		})
	}
}

func TestLSPFoldKeyMatchesEqualFold(t *testing.T) {
	keys := []string{"kind", "KIND", "\u212Aind", "s", "S", "\u017F", "uri", "URI", "\u00e9t\u00e9", "\u00c9T\u00c9", "textDocument", "textdocument", "\u03a3", "\u03c3", "\u03c2"}
	for _, a := range keys {
		for _, b := range keys {
			if got, want := lspFoldKey(a) == lspFoldKey(b), strings.EqualFold(a, b); got != want {
				t.Errorf("fold(%q)==fold(%q) = %v, EqualFold = %v", a, b, got, want)
			}
		}
	}
}

func TestLSPDecodeStrictDepthCap(t *testing.T) {
	deep := strings.Repeat("[", lspMaxJSONDepth+1) + strings.Repeat("]", lspMaxJSONDepth+1)
	if _, err := lspDecodeStrict([]byte(deep), false); !errors.Is(err, errLSPTooDeep) {
		t.Fatalf("deep nesting err = %v, want errLSPTooDeep", err)
	}
	ok := strings.Repeat("[", lspMaxJSONDepth) + strings.Repeat("]", lspMaxJSONDepth)
	if _, err := lspDecodeStrict([]byte(ok), true); err != nil {
		t.Fatalf("nesting at the cap rejected: %v", err)
	}
}

func TestLSPFilterURIConfinementLexical(t *testing.T) {
	tests := []struct {
		name      string
		uri       string
		violation bool
	}{
		{name: "inside root", uri: "file:///srv/proj/pkg/a.go"},
		{name: "root itself", uri: "file:///srv/proj"},
		{name: "localhost authority", uri: "file://localhost/srv/proj/a.go"},
		{name: "percent-encoded name inside", uri: "file:///srv/proj/my%20file.go"},
		{name: "dot-dot escape", uri: "file:///srv/proj/../etc/passwd", violation: true},
		{name: "percent-encoded traversal", uri: "file:///srv/proj/%2e%2e/etc/passwd", violation: true},
		{name: "sibling prefix", uri: "file:///srv/project2/a.go", violation: true},
		{name: "outside root", uri: "file:///etc/passwd", violation: true},
		{name: "http scheme", uri: "http://srv/proj/a.go", violation: true},
		{name: "untitled scheme", uri: "untitled:Untitled-1", violation: true},
		{name: "foreign host", uri: "file://host1/srv/proj/a.go", violation: true},
		{name: "relative path", uri: "file:a.go", violation: true},
		{name: "nul byte", uri: "file:///srv/proj/a%00.go", violation: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newLexicalFilter(t)
			v := f.FromClient([]byte(didOpen(tc.uri)))
			if got := v.Violation != ""; got != tc.violation {
				t.Fatalf("violation = %q, want violation=%v", v.Violation, tc.violation)
			}
			if !tc.violation && (len(v.Forward) != 1 || v.OpenDocs != 1) {
				t.Fatalf("expected didOpen forwarded with 1 open doc, got %d forwards, %d docs", len(v.Forward), v.OpenDocs)
			}
		})
	}
}

func TestLSPFilterAliasRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	var resolved []string
	f := newLSPFilter("/private/srv/proj", "/srv/proj", func(p string) (string, error) {
		resolved = append(resolved, p)
		return p, nil
	})
	if v := f.FromClient([]byte(didOpen("file:///srv/proj/a.go"))); v.Violation != "" {
		t.Fatalf("alias-root URI rejected: %s", v.Violation)
	}
	if v := f.FromClient([]byte(didOpen("file:///private/srv/proj/b.go"))); v.Violation != "" {
		t.Fatalf("canonical-root URI rejected: %s", v.Violation)
	}
	want := []string{"/private/srv/proj/a.go", "/private/srv/proj/b.go"}
	if strings.Join(resolved, ",") != strings.Join(want, ",") {
		t.Fatalf("resolved = %v, want %v (alias mapped onto canonical root)", resolved, want)
	}
	// The cache skips the resolver on repeat traffic for the same URI.
	f.FromClient([]byte(`{"jsonrpc":"2.0","id":1,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///srv/proj/a.go"}}}`))
	if len(resolved) != len(want) {
		t.Fatalf("resolver called again for a cached URI: %v", resolved)
	}
}

func TestLSPFilterSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	base := t.TempDir()
	root := filepath.Join(base, "proj")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ok.go"), []byte("package p"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	w, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	f := newLSPFilter(w.Root(), root, w.ResolvePath)

	if v := f.FromClient([]byte(didOpen(lspPathToURI(filepath.Join(root, "ok.go"))))); v.Violation != "" {
		t.Fatalf("in-root file rejected: %s", v.Violation)
	}
	if v := f.FromClient([]byte(didOpen(lspPathToURI(filepath.Join(root, "new.go"))))); v.Violation != "" {
		t.Fatalf("not-yet-created in-root file rejected: %s", v.Violation)
	}
	if v := f.FromClient([]byte(didOpen(lspPathToURI(filepath.Join(root, "escape", "secret.txt"))))); v.Violation == "" {
		t.Fatal("symlink escape accepted")
	}
}

func TestLSPFilterOpenDocsTracking(t *testing.T) {
	f := newLexicalFilter(t)
	f.FromClient([]byte(didOpen("file:///srv/proj/a.go")))
	f.FromClient([]byte(didOpen("file:///srv/proj/b.go")))
	v := f.FromClient([]byte(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":"file:///srv/proj/a.go"}}}`))
	if v.OpenDocs != 1 || f.OpenDocs() != 1 {
		t.Fatalf("open docs = %d/%d, want 1", v.OpenDocs, f.OpenDocs())
	}
}

func TestLSPFilterInitializeRewriteAndReplay(t *testing.T) {
	f := newLexicalFilter(t)
	v := f.FromClient([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":4242,"rootUri":"file:///etc","rootPath":"/etc","workspaceFolders":[{"uri":"file:///","name":"all"}],"initializationOptions":{"x":1},"capabilities":{}}}`))
	if len(v.Forward) != 1 {
		t.Fatalf("initialize not forwarded: reply %s", v.Reply)
	}
	params := decodeLSP(t, v.Forward[0])["params"].(map[string]any)
	if params["processId"] != nil {
		t.Fatalf("processId = %v, want null", params["processId"])
	}
	if params["rootUri"] != "file:///srv/proj" || params["rootPath"] != lexicalTestRoot {
		t.Fatalf("root not forced: rootUri=%v rootPath=%v", params["rootUri"], params["rootPath"])
	}
	folders := params["workspaceFolders"].([]any)
	if len(folders) != 1 || folders[0].(map[string]any)["uri"] != "file:///srv/proj" {
		t.Fatalf("workspaceFolders not forced: %v", folders)
	}
	if _, ok := params["initializationOptions"]; ok {
		t.Fatal("initializationOptions forwarded; they can name binaries for the server to run")
	}
	if _, ok := params["capabilities"]; !ok {
		t.Fatal("capabilities dropped with initializationOptions")
	}

	// A second initialize while the first is pending is refused.
	v = f.FromClient([]byte(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{}}`))
	if got := lspErrorCode(t, v.Reply); got != lspCodeInvalidRequest {
		t.Fatalf("pending re-initialize code = %d, want %d", got, lspCodeInvalidRequest)
	}

	// The server's answer completes the handshake and is relayed.
	sv := f.FromServer([]byte(`{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"hoverProvider":true}}}`))
	if sv.ToClient == nil {
		t.Fatal("initialize result not relayed")
	}
	if v := f.FromClient([]byte(`{"jsonrpc":"2.0","method":"initialized","params":{}}`)); len(v.Forward) != 1 {
		t.Fatal("first initialized not forwarded")
	}
	f.FromClient([]byte(didOpen("file:///srv/proj/a.go")))

	// A reloaded editor re-initializes: the cached result is replayed, its
	// stale document is closed on the server, and initialized is swallowed.
	v = f.FromClient([]byte(`{"jsonrpc":"2.0","id":9,"method":"initialize","params":{}}`))
	reply := decodeLSP(t, v.Reply)
	if reply["id"].(float64) != 9 {
		t.Fatalf("replay id = %v, want 9", reply["id"])
	}
	if !strings.Contains(string(v.Reply), "hoverProvider") {
		t.Fatalf("replay missing cached capabilities: %s", v.Reply)
	}
	if len(v.Forward) != 1 || !strings.Contains(string(v.Forward[0]), "textDocument/didClose") {
		t.Fatalf("expected one synthesized didClose, got %q", v.Forward)
	}
	if f.OpenDocs() != 0 {
		t.Fatalf("open docs after replay = %d, want 0", f.OpenDocs())
	}
	if v := f.FromClient([]byte(`{"jsonrpc":"2.0","method":"initialized","params":{}}`)); len(v.Forward) != 0 {
		t.Fatal("replayed initialized was forwarded to the server")
	}
}

func TestLSPFilterFailedInitializeAllowsRetry(t *testing.T) {
	f := newLexicalFilter(t)
	f.FromClient([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	f.FromServer([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"boom"}}`))
	if v := f.FromClient([]byte(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{}}`)); len(v.Forward) != 1 {
		t.Fatalf("retry after failed initialize not forwarded: %s", v.Reply)
	}
}

func TestLSPFilterServerRequestsAnsweredByDaemon(t *testing.T) {
	tests := []struct {
		name  string
		msg   string
		check func(t *testing.T, reply map[string]any)
	}{
		{
			name: "applyEdit refused",
			msg:  `{"jsonrpc":"2.0","id":1,"method":"workspace/applyEdit","params":{"edit":{"changes":{"file:///etc/passwd":[]}}}}`,
			check: func(t *testing.T, r map[string]any) {
				res := r["result"].(map[string]any)
				if res["applied"] != false || res["failureReason"] == "" {
					t.Fatalf("applyEdit result = %v", res)
				}
			},
		},
		{
			name: "showDocument refused",
			msg:  `{"jsonrpc":"2.0","id":2,"method":"window/showDocument","params":{"uri":"https://example.invalid","external":true}}`,
			check: func(t *testing.T, r map[string]any) {
				if r["result"].(map[string]any)["success"] != false {
					t.Fatalf("showDocument result = %v", r["result"])
				}
			},
		},
		{
			name: "configuration sized to items",
			msg:  `{"jsonrpc":"2.0","id":3,"method":"workspace/configuration","params":{"items":[{"section":"gopls"},{"section":"go"}]}}`,
			check: func(t *testing.T, r map[string]any) {
				res := r["result"].([]any)
				if len(res) != 2 || res[0] != nil || res[1] != nil {
					t.Fatalf("configuration result = %v", res)
				}
			},
		},
		{
			name: "configuration capped",
			msg:  `{"jsonrpc":"2.0","id":4,"method":"workspace/configuration","params":{"items":[` + strings.TrimSuffix(strings.Repeat(`{},`, lspMaxConfigItems+10), ",") + `]}}`,
			check: func(t *testing.T, r map[string]any) {
				if got := len(r["result"].([]any)); got != lspMaxConfigItems {
					t.Fatalf("configuration items = %d, want %d", got, lspMaxConfigItems)
				}
			},
		},
		{
			name: "workspaceFolders is the real root",
			msg:  `{"jsonrpc":"2.0","id":5,"method":"workspace/workspaceFolders"}`,
			check: func(t *testing.T, r map[string]any) {
				res := r["result"].([]any)
				if len(res) != 1 || res[0].(map[string]any)["uri"] != "file:///srv/proj" {
					t.Fatalf("workspaceFolders result = %v", res)
				}
			},
		},
		{
			name: "registerCapability acknowledged",
			msg:  `{"jsonrpc":"2.0","id":6,"method":"client/registerCapability","params":{"registrations":[]}}`,
			check: func(t *testing.T, r map[string]any) {
				if v, ok := r["result"]; !ok || v != nil {
					t.Fatalf("registerCapability reply = %v", r)
				}
			},
		},
		{
			name: "progress create acknowledged",
			msg:  `{"jsonrpc":"2.0","id":7,"method":"window/workDoneProgress/create","params":{"token":"t"}}`,
			check: func(t *testing.T, r map[string]any) {
				if _, ok := r["error"]; ok {
					t.Fatalf("workDoneProgress/create reply = %v", r)
				}
			},
		},
		{
			name: "unknown request refused",
			msg:  `{"jsonrpc":"2.0","id":8,"method":"custom/doThing","params":{}}`,
			check: func(t *testing.T, r map[string]any) {
				if r["error"].(map[string]any)["code"].(float64) != lspCodeMethodNotFound {
					t.Fatalf("unknown request reply = %v", r)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newLexicalFilter(t)
			v := f.FromServer([]byte(tc.msg))
			if v.ToClient != nil {
				t.Fatalf("server request leaked to the editor: %s", v.ToClient)
			}
			if v.ToServer == nil {
				t.Fatal("daemon did not answer the server request")
			}
			tc.check(t, decodeLSP(t, v.ToServer))
		})
	}
}

func TestLSPFilterServerNotifications(t *testing.T) {
	tests := []struct {
		name    string
		msg     string
		forward bool
	}{
		{name: "diagnostics inside root", msg: `{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file:///srv/proj/a.go","diagnostics":[]}}`, forward: true},
		{name: "diagnostics outside root", msg: `{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file:///etc/passwd","diagnostics":[]}}`},
		{name: "diagnostics bad uri", msg: `{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"http://x/a.go","diagnostics":[]}}`},
		{name: "logMessage", msg: `{"jsonrpc":"2.0","method":"window/logMessage","params":{"type":3,"message":"hi"}}`, forward: true},
		{name: "showMessage", msg: `{"jsonrpc":"2.0","method":"window/showMessage","params":{"type":3,"message":"hi"}}`, forward: true},
		{name: "progress", msg: `{"jsonrpc":"2.0","method":"$/progress","params":{"token":"t","value":{}}}`, forward: true},
		{name: "telemetry dropped", msg: `{"jsonrpc":"2.0","method":"telemetry/event","params":{}}`},
		{name: "custom dropped", msg: `{"jsonrpc":"2.0","method":"rust-analyzer/serverStatus","params":{}}`},
		{name: "response relayed", msg: `{"jsonrpc":"2.0","id":3,"result":{"contents":"doc"}}`, forward: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newLexicalFilter(t)
			v := f.FromServer([]byte(tc.msg))
			if v.Fatal != "" || v.ToServer != nil {
				t.Fatalf("unexpected verdict %+v", v)
			}
			if got := v.ToClient != nil; got != tc.forward {
				t.Fatalf("forward = %v, want %v", got, tc.forward)
			}
		})
	}
}

func TestLSPFilterServerShutdownAckAndMalformed(t *testing.T) {
	f := newLexicalFilter(t)
	v := f.FromServer([]byte(`{"jsonrpc":"2.0","id":"sagittarius-shutdown","result":null}`))
	if !v.ShutdownAck || v.ToClient != nil {
		t.Fatalf("shutdown ack verdict = %+v", v)
	}
	if v := f.FromServer([]byte(`not json`)); v.Fatal == "" {
		t.Fatal("malformed server JSON not fatal")
	}
}

func TestLSPPathURIRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	for _, p := range []string{"/srv/proj", "/srv/proj/my file#1.go", "/srv/proj/%41.go"} {
		got, err := lspURIToPath(lspPathToURI(p))
		if err != nil || got != p {
			t.Fatalf("round trip %q -> %q, %v", p, got, err)
		}
	}
}
