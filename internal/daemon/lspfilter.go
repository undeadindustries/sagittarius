package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// JSON-RPC 2.0 error codes the editor LSP relay generates itself. They are
// LSP-level codes carried inside lsp_message payloads, distinct from the
// daemon's Protocol v2 error codes.
const (
	lspCodeParseError     = -32700
	lspCodeInvalidRequest = -32600
	lspCodeMethodNotFound = -32601
	lspCodeInvalidParams  = -32602
	// lspCodeRequestFailed is LSP's RequestFailed: the request was valid but
	// the relay could not deliver the server's answer.
	lspCodeRequestFailed = -32803
)

const (
	// lspJSONRPCVersion is the only JSON-RPC version LSP speaks.
	lspJSONRPCVersion = "2.0"
	// lspURICacheMax bounds the per-session cache of already-confined
	// document URIs. Confinement can cost several Lstat/EvalSymlinks calls
	// (SSH round trips on remote hosts), so caching keeps per-keystroke
	// didChange traffic free of I/O; clearing on overflow keeps memory flat.
	lspURICacheMax = 4096
	// lspMaxConfigItems caps the reply to a server's workspace/configuration
	// request so a hostile item count cannot make the daemon allocate a huge
	// array of nulls.
	lspMaxConfigItems = 1024
	// lspShutdownRequestID is the JSON id of the daemon's own graceful
	// shutdown request. The string form cannot collide with the numeric ids
	// editor LSP clients use, and responses carrying it are never forwarded.
	lspShutdownRequestID = `"sagittarius-shutdown"`
	// lspApplyEditRefusal explains to the server why workspace/applyEdit
	// failed. Server-initiated edits are refused because the relay cannot
	// show the user what would change before it lands on disk.
	lspApplyEditRefusal = "Sagittarius does not apply server-initiated workspace edits"
	// lspMaxJSONDepth caps object/array nesting in relayed messages. Real LSP
	// payloads nest a few dozen levels at most; the cap keeps the strict
	// decoder's recursion bounded against hostile input.
	lspMaxJSONDepth = 256
)

var (
	// errLSPDuplicateKey marks a JSON object carrying two keys that are equal
	// under Unicode case folding. See lspDecodeStrict.
	errLSPDuplicateKey = errors.New("duplicate JSON object key")
	// errLSPTooDeep marks JSON nested beyond lspMaxJSONDepth.
	errLSPTooDeep = errors.New("JSON nested too deeply")
)

// lspClientAllowedMethods is the client-to-server method allowlist for the v1
// editor feature set: diagnostics, hover, completion, navigation, and
// signature help. Anything that can make the server write files or run
// commands (rename, formatting, executeCommand, codeAction) is absent on
// purpose.
var lspClientAllowedMethods = map[string]bool{
	"initialize":                  true,
	"initialized":                 true,
	"shutdown":                    true,
	"exit":                        true,
	"textDocument/didOpen":        true,
	"textDocument/didChange":      true,
	"textDocument/didClose":       true,
	"textDocument/didSave":        true,
	"textDocument/hover":          true,
	"textDocument/completion":     true,
	"textDocument/definition":     true,
	"textDocument/declaration":    true,
	"textDocument/typeDefinition": true,
	"textDocument/implementation": true,
	"textDocument/references":     true,
	"textDocument/signatureHelp":  true,
	"completionItem/resolve":      true,
	"$/cancelRequest":             true,
}

// lspServerForwardedNotifications are the server-to-client notifications the
// editor needs. Everything else (telemetry, custom extensions) is dropped.
var lspServerForwardedNotifications = map[string]bool{
	"textDocument/publishDiagnostics": true,
	"window/logMessage":               true,
	"window/showMessage":              true,
	"$/progress":                      true,
}

// lspMessage is the JSON-RPC envelope shared by requests, responses, and
// notifications. A message with a method and an id is a request, a method
// without an id is a notification, and an id without a method is a response.
type lspMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// hasID reports whether the message carries a usable id. A JSON null id is
// treated as absent so it can never be mistaken for a request.
func (m *lspMessage) hasID() bool {
	return len(m.ID) > 0 && !bytes.Equal(m.ID, []byte("null"))
}

type lspRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type lspErrorEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   lspRPCError     `json:"error"`
}

type lspResultEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type lspNotificationEnvelope struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type lspWorkspaceFolder struct {
	URI  string `json:"uri"`
	Name string `json:"name"`
}

// lspErrorReply builds a JSON-RPC error response. Encoding these fixed types
// cannot fail; the fallback only exists so a future change never yields nil.
func lspErrorReply(id json.RawMessage, code int, msg string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	b, err := json.Marshal(lspErrorEnvelope{JSONRPC: lspJSONRPCVersion, ID: id, Error: lspRPCError{Code: code, Message: msg}})
	if err != nil {
		return []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"internal error"}}`)
	}
	return b
}

// lspResultReply builds a JSON-RPC success response.
func lspResultReply(id json.RawMessage, result any) ([]byte, error) {
	b, err := json.Marshal(lspResultEnvelope{JSONRPC: lspJSONRPCVersion, ID: id, Result: result})
	if err != nil {
		return nil, fmt.Errorf("encode lsp result: %w", err)
	}
	return b, nil
}

// lspNotification builds a JSON-RPC notification.
func lspNotification(method string, params any) ([]byte, error) {
	b, err := json.Marshal(lspNotificationEnvelope{JSONRPC: lspJSONRPCVersion, Method: method, Params: params})
	if err != nil {
		return nil, fmt.Errorf("encode lsp notification %s: %w", method, err)
	}
	return b, nil
}

// lspClientVerdict is the filter's decision for one editor message.
type lspClientVerdict struct {
	// Forward holds the messages to write to the server, in order.
	Forward [][]byte
	// Reply is a daemon-generated message for the editor, or nil.
	Reply []byte
	// Violation, when non-empty, means the message breached confinement and
	// the session must be killed with reason "violation".
	Violation string
	// OpenDocs is the number of documents open after this message.
	OpenDocs int
	// ClientExit is set when the editor sent the LSP exit notification, so
	// the server's departure that follows is a normal stop, not a crash.
	ClientExit bool
}

// lspServerVerdict is the filter's decision for one server message.
type lspServerVerdict struct {
	// ToClient is the message to relay to the editor, or nil.
	ToClient []byte
	// ToServer is a daemon-generated reply to a server request, or nil.
	ToServer []byte
	// ShutdownAck is set when the server answered the daemon's shutdown
	// request.
	ShutdownAck bool
	// Fatal, when non-empty, means the server spoke malformed JSON-RPC and
	// the session must be killed with reason "crashed".
	Fatal string
}

// lspInitState tracks the initialize handshake so a reconnecting editor (for
// example after a webview reload on the same connection) can reuse a live
// server instead of sending it a second, protocol-illegal initialize.
type lspInitState int

const (
	lspInitNone lspInitState = iota
	lspInitPending
	lspInitDone
)

// lspFilter enforces the editor LSP relay policy: the method allowlist, URI
// confinement to the workspace root, forced root fields in initialize, and
// daemon-side answers to server requests. It holds per-session state behind
// its own short-lived mutex; the only I/O (symlink resolution for new URIs)
// runs outside the lock.
type lspFilter struct {
	root      string
	aliasRoot string
	rootURI   string
	rootName  string
	// resolve canonicalizes an absolute path and fails when it escapes the
	// workspace through symlinks. It may perform host I/O.
	resolve func(path string) (string, error)

	mu                  sync.Mutex
	openDocs            map[string]struct{}
	uriOK               map[string]struct{}
	initState           lspInitState
	initID              string
	initResult          json.RawMessage
	suppressInitialized bool
}

// newLSPFilter builds a filter for a workspace whose canonical root is root.
// aliasRoot is the root the user configured (it differs from root when the
// configured path traverses a symlink, as /tmp does on macOS); URIs under
// either are accepted.
func newLSPFilter(root, aliasRoot string, resolve func(string) (string, error)) *lspFilter {
	root = filepath.Clean(root)
	if aliasRoot == "" {
		aliasRoot = root
	}
	return &lspFilter{
		root:      root,
		aliasRoot: filepath.Clean(aliasRoot),
		rootURI:   lspPathToURI(root),
		rootName:  filepath.Base(root),
		resolve:   resolve,
		openDocs:  make(map[string]struct{}),
		uriOK:     make(map[string]struct{}),
	}
}

// RootURI is the file URI forced into the server's initialize request.
func (f *lspFilter) RootURI() string { return f.rootURI }

// OpenDocs reports how many documents the editor currently has open.
func (f *lspFilter) OpenDocs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.openDocs)
}

// canonicalLSPMessage strictly decodes raw into a generic object so the
// filter can forward a re-encoded canonical form instead of the raw bytes.
// Objects with keys that are equal under Unicode case folding are rejected
// with errLSPDuplicateKey: Go's typed decoding matches field names
// case-insensitively and keeps the last match, while language servers match
// exactly, so {"textDocument":{outside},"textdocument":{inside}} would let the
// daemon validate one URI and the server open the other.
func canonicalLSPMessage(raw []byte) (map[string]any, error) {
	v, err := lspDecodeStrict(raw, true)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("decode lsp message: not a JSON object")
	}
	return obj, nil
}

// lspDecodeStrict decodes one JSON value from raw, rejecting fold-equal
// duplicate object keys, nesting deeper than lspMaxJSONDepth, and trailing
// data. With build false it only validates (no tree is allocated), which is
// how server frames are screened before the filter trusts their method or id.
func lspDecodeStrict(raw []byte, build bool) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := lspDecodeValue(dec, 0, build)
	if err != nil {
		return nil, fmt.Errorf("decode lsp message: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode lsp message: trailing data")
	}
	return v, nil
}

// lspDecodeValue reads the next JSON value from dec.
func lspDecodeValue(dec *json.Decoder, depth int, build bool) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		if build {
			return tok, nil
		}
		return nil, nil
	}
	if depth >= lspMaxJSONDepth {
		return nil, errLSPTooDeep
	}
	if delim == '{' {
		return lspDecodeObject(dec, depth, build)
	}
	return lspDecodeArray(dec, depth, build)
}

// lspDecodeObject reads object members after the opening brace.
func lspDecodeObject(dec *json.Decoder, depth int, build bool) (any, error) {
	var obj map[string]any
	if build {
		obj = make(map[string]any)
	}
	seen := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("object key is not a string")
		}
		folded := lspFoldKey(key)
		if _, dup := seen[folded]; dup {
			return nil, fmt.Errorf("%w: %q", errLSPDuplicateKey, key)
		}
		seen[folded] = struct{}{}
		v, err := lspDecodeValue(dec, depth+1, build)
		if err != nil {
			return nil, err
		}
		if build {
			obj[key] = v
		}
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return nil, err
	}
	if build {
		return obj, nil
	}
	return nil, nil
}

// lspDecodeArray reads array elements after the opening bracket.
func lspDecodeArray(dec *json.Decoder, depth int, build bool) (any, error) {
	var arr []any
	if build {
		arr = make([]any, 0)
	}
	for dec.More() {
		v, err := lspDecodeValue(dec, depth+1, build)
		if err != nil {
			return nil, err
		}
		if build {
			arr = append(arr, v)
		}
	}
	if _, err := dec.Token(); err != nil { // closing bracket
		return nil, err
	}
	if build {
		return arr, nil
	}
	return nil, nil
}

// lspFoldKey maps key to a representative that is identical for exactly the
// keys strings.EqualFold considers equal: every rune becomes the smallest
// member of its simple case-folding orbit. ASCII keys take a fast path; for
// ASCII letters the orbit minimum is always the upper-case letter (the
// non-ASCII members such as KELVIN SIGN sort above it), so both paths agree.
func lspFoldKey(key string) string {
	ascii := true
	for i := 0; i < len(key); i++ {
		if key[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToUpper(key)
	}
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range key {
		b.WriteRune(lspFoldRune(r))
	}
	return b.String()
}

// lspFoldRune returns the smallest rune in r's simple case-folding orbit.
func lspFoldRune(r rune) rune {
	smallest := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < smallest {
			smallest = f
		}
	}
	return smallest
}

func encodeLSPObject(obj map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return nil, fmt.Errorf("encode lsp message: %w", err)
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// FromClient filters one raw editor message.
func (f *lspFilter) FromClient(raw []byte) lspClientVerdict {
	obj, err := canonicalLSPMessage(raw)
	if errors.Is(err, errLSPDuplicateKey) {
		// Ambiguous keys have no honest benign use; treat them as an attempt
		// to smuggle a field past the confinement checks.
		return lspClientVerdict{Violation: "editor message has ambiguous duplicate keys", OpenDocs: f.OpenDocs()}
	}
	if err != nil {
		return lspClientVerdict{Reply: lspErrorReply(nil, lspCodeParseError, "parse error"), OpenDocs: f.OpenDocs()}
	}
	obj["jsonrpc"] = lspJSONRPCVersion
	canon, err := encodeLSPObject(obj)
	if err != nil {
		return lspClientVerdict{Reply: lspErrorReply(nil, lspCodeParseError, "parse error"), OpenDocs: f.OpenDocs()}
	}
	var msg lspMessage
	if err := json.Unmarshal(canon, &msg); err != nil {
		return lspClientVerdict{Reply: lspErrorReply(nil, lspCodeInvalidRequest, "invalid request"), OpenDocs: f.OpenDocs()}
	}
	isRequest := msg.hasID()
	if msg.Method == "" {
		// Responses to server requests: the daemon already answered every
		// server request itself, so an editor response has nowhere to go.
		return lspClientVerdict{OpenDocs: f.OpenDocs()}
	}
	if !lspClientAllowedMethods[msg.Method] {
		if isRequest {
			return lspClientVerdict{Reply: lspErrorReply(msg.ID, lspCodeMethodNotFound, "method not allowed by Sagittarius: "+msg.Method), OpenDocs: f.OpenDocs()}
		}
		return lspClientVerdict{OpenDocs: f.OpenDocs()}
	}

	switch {
	case msg.Method == "initialize":
		return f.clientInitialize(obj, &msg)
	case msg.Method == "initialized":
		f.mu.Lock()
		suppress := f.suppressInitialized
		f.suppressInitialized = false
		n := len(f.openDocs)
		f.mu.Unlock()
		if suppress {
			return lspClientVerdict{OpenDocs: n}
		}
		return lspClientVerdict{Forward: [][]byte{canon}, OpenDocs: n}
	case strings.HasPrefix(msg.Method, "textDocument/"):
		return f.clientTextDocument(canon, &msg, isRequest)
	default:
		return lspClientVerdict{Forward: [][]byte{canon}, OpenDocs: f.OpenDocs(), ClientExit: msg.Method == "exit"}
	}
}

type lspTextDocumentParams struct {
	TextDocument *struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
}

func (f *lspFilter) clientTextDocument(canon []byte, msg *lspMessage, isRequest bool) lspClientVerdict {
	var p lspTextDocumentParams
	if len(msg.Params) == 0 || json.Unmarshal(msg.Params, &p) != nil || p.TextDocument == nil || p.TextDocument.URI == "" {
		if isRequest {
			return lspClientVerdict{Reply: lspErrorReply(msg.ID, lspCodeInvalidParams, "textDocument.uri is required"), OpenDocs: f.OpenDocs()}
		}
		return lspClientVerdict{OpenDocs: f.OpenDocs()}
	}
	uri := p.TextDocument.URI
	if err := f.confineURI(uri); err != nil {
		return lspClientVerdict{Violation: err.Error(), OpenDocs: f.OpenDocs()}
	}
	f.mu.Lock()
	switch msg.Method {
	case "textDocument/didOpen":
		f.openDocs[uri] = struct{}{}
	case "textDocument/didClose":
		delete(f.openDocs, uri)
	}
	n := len(f.openDocs)
	f.mu.Unlock()
	return lspClientVerdict{Forward: [][]byte{canon}, OpenDocs: n}
}

// clientInitialize forces the workspace root into the handshake. The editor
// is not trusted to name the root: rootUri, rootPath, and workspaceFolders are
// overwritten and processId is nulled so the server never watches a client
// pid it cannot see. initializationOptions are removed outright: several
// servers accept options that name binaries to run (rust-analyzer's
// overrideCommand, tsserver.path), so forwarding them would turn the editor
// channel into command execution on the workspace host.
func (f *lspFilter) clientInitialize(obj map[string]any, msg *lspMessage) lspClientVerdict {
	if !msg.hasID() {
		return lspClientVerdict{OpenDocs: f.OpenDocs()}
	}
	f.mu.Lock()
	switch f.initState {
	case lspInitDone:
		closes := make([]string, 0, len(f.openDocs))
		for uri := range f.openDocs {
			closes = append(closes, uri)
		}
		clear(f.openDocs)
		f.suppressInitialized = true
		cached := f.initResult
		f.mu.Unlock()
		reply, err := lspResultReply(msg.ID, cached)
		if err != nil {
			return lspClientVerdict{Reply: lspErrorReply(msg.ID, lspCodeInvalidRequest, "cannot replay initialize result")}
		}
		forward := make([][]byte, 0, len(closes))
		for _, uri := range closes {
			b, nErr := lspNotification("textDocument/didClose", map[string]any{"textDocument": map[string]string{"uri": uri}})
			if nErr == nil {
				forward = append(forward, b)
			}
		}
		return lspClientVerdict{Forward: forward, Reply: reply}
	case lspInitPending:
		n := len(f.openDocs)
		f.mu.Unlock()
		return lspClientVerdict{Reply: lspErrorReply(msg.ID, lspCodeInvalidRequest, "initialize already in progress"), OpenDocs: n}
	}
	f.mu.Unlock()

	params, _ := obj["params"].(map[string]any)
	if params == nil {
		params = make(map[string]any)
	}
	params["processId"] = nil
	params["rootUri"] = f.rootURI
	params["rootPath"] = f.root
	params["workspaceFolders"] = []lspWorkspaceFolder{{URI: f.rootURI, Name: f.rootName}}
	delete(params, "initializationOptions")
	obj["params"] = params
	out, err := encodeLSPObject(obj)
	if err != nil {
		return lspClientVerdict{Reply: lspErrorReply(msg.ID, lspCodeInvalidParams, "invalid initialize params"), OpenDocs: f.OpenDocs()}
	}

	f.mu.Lock()
	f.initState = lspInitPending
	f.initID = compactLSPID(msg.ID)
	n := len(f.openDocs)
	f.mu.Unlock()
	return lspClientVerdict{Forward: [][]byte{out}, OpenDocs: n}
}

// compactLSPID normalizes a raw JSON id so the server's echo compares equal
// regardless of whitespace.
func compactLSPID(id json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, id); err != nil {
		return string(id)
	}
	return buf.String()
}

// confineURI verifies that uri is a file URI inside the workspace, resolving
// symlinks on first sight and caching the outcome.
func (f *lspFilter) confineURI(uri string) error {
	f.mu.Lock()
	_, ok := f.uriOK[uri]
	f.mu.Unlock()
	if ok {
		return nil
	}
	p, err := lspURIToPath(uri)
	if err != nil {
		return err
	}
	target, ok := f.lexicalTarget(p)
	if !ok {
		return fmt.Errorf("document %s is outside the workspace", uri)
	}
	if f.resolve != nil {
		if _, err := f.resolve(target); err != nil {
			return fmt.Errorf("document %s: %w", uri, err)
		}
	}
	f.mu.Lock()
	if len(f.uriOK) >= lspURICacheMax {
		clear(f.uriOK)
	}
	f.uriOK[uri] = struct{}{}
	f.mu.Unlock()
	return nil
}

// lexicalTarget maps p onto the canonical root when it sits under either the
// canonical or the alias root, reporting false when it is outside both.
func (f *lspFilter) lexicalTarget(p string) (string, bool) {
	if lspPathWithin(f.root, p) {
		return p, true
	}
	if f.aliasRoot != f.root && lspPathWithin(f.aliasRoot, p) {
		rel, err := filepath.Rel(f.aliasRoot, p)
		if err != nil {
			return "", false
		}
		return filepath.Join(f.root, rel), true
	}
	return "", false
}

// FromServer filters one raw server message.
func (f *lspFilter) FromServer(raw []byte) lspServerVerdict {
	// Screen for fold-equal duplicate keys before trusting method or id: the
	// editor's parser may read a different duplicate than Go's typed decode.
	if _, err := lspDecodeStrict(raw, false); err != nil {
		if errors.Is(err, errLSPDuplicateKey) {
			return lspServerVerdict{Fatal: "language server sent ambiguous JSON (duplicate keys)"}
		}
		return lspServerVerdict{Fatal: "language server sent malformed JSON-RPC"}
	}
	var msg lspMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return lspServerVerdict{Fatal: "language server sent malformed JSON-RPC"}
	}
	switch {
	case msg.Method == "" && msg.hasID():
		return f.serverResponse(raw, &msg)
	case msg.Method != "" && msg.hasID():
		return lspServerVerdict{ToServer: f.answerServerRequest(&msg)}
	case msg.Method != "":
		return f.serverNotification(raw, &msg)
	default:
		return lspServerVerdict{}
	}
}

func (f *lspFilter) serverResponse(raw []byte, msg *lspMessage) lspServerVerdict {
	id := compactLSPID(msg.ID)
	if id == lspShutdownRequestID {
		return lspServerVerdict{ShutdownAck: true}
	}
	f.mu.Lock()
	if f.initState == lspInitPending && id == f.initID {
		if len(msg.Error) == 0 && len(msg.Result) > 0 {
			f.initResult = append(json.RawMessage(nil), msg.Result...)
			f.initState = lspInitDone
		} else {
			f.initState = lspInitNone
		}
	}
	f.mu.Unlock()
	return lspServerVerdict{ToClient: raw}
}

type lspPublishDiagnosticsParams struct {
	URI string `json:"uri"`
}

func (f *lspFilter) serverNotification(raw []byte, msg *lspMessage) lspServerVerdict {
	if !lspServerForwardedNotifications[msg.Method] {
		return lspServerVerdict{}
	}
	if msg.Method == "textDocument/publishDiagnostics" {
		var p lspPublishDiagnosticsParams
		if json.Unmarshal(msg.Params, &p) != nil {
			return lspServerVerdict{}
		}
		path, err := lspURIToPath(p.URI)
		if err != nil {
			return lspServerVerdict{}
		}
		if _, ok := f.lexicalTarget(path); !ok {
			return lspServerVerdict{}
		}
	}
	return lspServerVerdict{ToClient: raw}
}

type lspConfigurationParams struct {
	Items []json.RawMessage `json:"items"`
}

// answerServerRequest replies to a server-to-client request inside the
// daemon. The editor never sees server requests: the ones that would let a
// server edit files or open documents are refused, and the rest get the
// neutral answer a minimal client would give.
func (f *lspFilter) answerServerRequest(msg *lspMessage) []byte {
	var result any
	switch msg.Method {
	case "client/registerCapability", "client/unregisterCapability",
		"window/workDoneProgress/create", "window/showMessageRequest":
		result = nil
	case "workspace/configuration":
		var p lspConfigurationParams
		if len(msg.Params) > 0 && json.Unmarshal(msg.Params, &p) != nil {
			return lspErrorReply(msg.ID, lspCodeInvalidParams, "invalid workspace/configuration params")
		}
		n := min(len(p.Items), lspMaxConfigItems)
		result = make([]any, n)
	case "workspace/workspaceFolders":
		result = []lspWorkspaceFolder{{URI: f.rootURI, Name: f.rootName}}
	case "workspace/applyEdit":
		result = map[string]any{"applied": false, "failureReason": lspApplyEditRefusal}
	case "window/showDocument":
		result = map[string]bool{"success": false}
	default:
		return lspErrorReply(msg.ID, lspCodeMethodNotFound, "method not supported by Sagittarius: "+msg.Method)
	}
	b, err := lspResultReply(msg.ID, result)
	if err != nil {
		return lspErrorReply(msg.ID, lspCodeMethodNotFound, "method not supported by Sagittarius: "+msg.Method)
	}
	return b
}

// lspShutdownRequest is the daemon's graceful-stop request.
func lspShutdownRequest() []byte {
	return []byte(`{"jsonrpc":"2.0","id":` + lspShutdownRequestID + `,"method":"shutdown"}`)
}

// lspExitNotification follows the shutdown request.
func lspExitNotification() []byte {
	return []byte(`{"jsonrpc":"2.0","method":"exit"}`)
}

// lspURIToPath converts a file URI to a clean absolute OS path. Percent
// decoding happens before cleaning, so an encoded traversal such as %2e%2e is
// normalized and then caught by the root check.
func lspURIToPath(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", fmt.Errorf("invalid document URI: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "file") {
		return "", fmt.Errorf("document URI scheme %q is not file", u.Scheme)
	}
	if u.Opaque != "" || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) {
		return "", errors.New("document URI must be a local file:/// path")
	}
	p := u.Path
	if strings.ContainsRune(p, 0) {
		return "", errors.New("document URI contains a NUL byte")
	}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	p = filepath.FromSlash(p)
	if !filepath.IsAbs(p) {
		return "", errors.New("document URI path is not absolute")
	}
	return filepath.Clean(p), nil
}

// lspPathToURI renders an absolute OS path as a file URI.
func lspPathToURI(p string) string {
	slash := filepath.ToSlash(p)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return (&url.URL{Scheme: "file", Path: slash}).String()
}

// lspPathWithin reports whether clean path p equals root or sits below it.
// Windows paths compare case-insensitively.
func lspPathWithin(root, p string) bool {
	if runtime.GOOS == "windows" {
		root = strings.ToLower(root)
		p = strings.ToLower(p)
	}
	if p == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(p, prefix)
}

// lspMessageTooLarge is the lsp/send rejection for oversized editor messages.
func lspMessageTooLarge(n int) error {
	return fmt.Errorf("lsp message is %d bytes, over the %d byte limit", n, protocol.MaxLSPClientMessageBytes)
}
