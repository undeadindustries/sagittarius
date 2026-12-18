package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const maxEnterpriseErrorToolNameLen = 64

// EnterpriseToolCallError reports that Gemini Enterprise (:streamAssist) emitted
// a truncated or malformed shimmed tool call that Sagittarius refused to execute.
// It is deliberately non-retryable by transport backoff so callers surface a
// clear error instead of leaking raw <sagittarius_tool_call> payloads or writing
// partial edits to disk.
type EnterpriseToolCallError struct {
	ToolName  string
	Truncated bool
	Cause     error
}

// Error returns a concise, actionable explanation describing why the tool call
// was rejected and noting Gemini Enterprise's best-effort tool limitations.
func (e *EnterpriseToolCallError) Error() string {
	toolLabel := ""
	if name := strings.TrimSpace(e.ToolName); name != "" {
		toolLabel = fmt.Sprintf(" (%q)", name)
	}
	const guidance = "Gemini Enterprise does not support native tool calling. Tools run on a best-effort basis and work most reliably in Ask mode. Retry the turn, break the change into smaller steps, or switch to Gemini API Key / Vertex AI for tool-heavy work."
	if e.Truncated {
		return "Gemini Enterprise cut off a tool call" + toolLabel + " before closing it, so Sagittarius refused to run it to avoid writing partial changes to disk. " + guidance
	}
	return "Gemini Enterprise returned a malformed tool call" + toolLabel + " that could not be safely repaired, so Sagittarius did not execute it. " + guidance
}

// Unwrap exposes the underlying JSON parse or schema validation failure.
func (e *EnterpriseToolCallError) Unwrap() error {
	return e.Cause
}

type shimToolCallPayload struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Args      map[string]any `json:"args"`
}

type enterpriseToolSchema struct {
	properties map[string]struct{}
	required   []string
}

type enterpriseToolSchemaIndex map[string]enterpriseToolSchema

// newEnterpriseToolSchemaIndex indexes declared tool names, property keys, and
// required argument keys from req.Tools so repaired payloads are validated
// against the request's actual tool contract before execution.
func newEnterpriseToolSchemaIndex(tools []ToolDeclaration) enterpriseToolSchemaIndex {
	if len(tools) == 0 {
		return nil
	}
	idx := make(enterpriseToolSchemaIndex, len(tools))
	for _, t := range tools {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			continue
		}
		var schema enterpriseToolSchema
		if t.Parameters != nil {
			if rawProps, ok := t.Parameters["properties"].(map[string]any); ok && len(rawProps) > 0 {
				schema.properties = make(map[string]struct{}, len(rawProps))
				for k := range rawProps {
					schema.properties[k] = struct{}{}
				}
			}
			schema.required = extractSchemaRequiredKeys(t.Parameters["required"])
		}
		idx[name] = schema
	}
	if len(idx) == 0 {
		return nil
	}
	return idx
}

func extractSchemaRequiredKeys(raw any) []string {
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, k := range v {
			if k = strings.TrimSpace(k); k != "" {
				out = append(out, k)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func (idx enterpriseToolSchemaIndex) validate(name string, args map[string]any, repaired bool) error {
	if name == "" {
		return errors.New("tool call missing name")
	}
	if args == nil {
		return errors.New("tool call missing arguments object")
	}
	if len(idx) > 0 {
		schema, ok := idx[name]
		if !ok {
			return fmt.Errorf("unknown tool %q", name)
		}
		for _, reqKey := range schema.required {
			val, present := args[reqKey]
			if !present || val == nil {
				return fmt.Errorf("tool %q missing required argument %q", name, reqKey)
			}
		}
		if repaired && len(schema.properties) > 0 {
			for k := range args {
				if _, known := schema.properties[k]; !known {
					return fmt.Errorf("repaired tool %q contains undeclared argument %q", name, k)
				}
			}
		}
		return nil
	}
	if repaired {
		// Without schema declarations (e.g. direct unit calls), reject obvious
		// synthetic placeholder keys produced by permissive JSON repair on
		// garbage input such as `{not valid json}` -> `{"not valid json": null}`.
		for k, val := range args {
			if val == nil && (strings.TrimSpace(k) == "" || strings.ContainsAny(k, " \t\r\n")) {
				return fmt.Errorf("repaired tool %q contains invalid nil argument %q", name, k)
			}
		}
	}
	return nil
}

func (idx enterpriseToolSchemaIndex) knownKeysFor(toolName string) map[string]struct{} {
	keys := map[string]struct{}{
		"name":      {},
		"arguments": {},
		"args":      {},
	}
	if len(idx) == 0 {
		return keys
	}
	if schema, ok := idx[toolName]; ok && len(schema.properties) > 0 {
		for k := range schema.properties {
			keys[k] = struct{}{}
		}
		return keys
	}
	for _, schema := range idx {
		for k := range schema.properties {
			keys[k] = struct{}{}
		}
	}
	return keys
}

func stripEnterpriseToolFence(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```") {
		if nl := strings.IndexByte(cleaned, '\n'); nl >= 0 {
			cleaned = strings.TrimSpace(cleaned[nl+1:])
		}
		cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, "```"))
	}
	return cleaned
}

// looksLikeAttemptedToolCallJSON reports whether raw inside a
// <sagittarius_tool_call> tag starts like a JSON object (as opposed to ordinary
// prose explaining the tag format, e.g. <sagittarius_tool_call>not-json</...>).
func looksLikeAttemptedToolCallJSON(raw string) bool {
	cleaned := stripEnterpriseToolFence(raw)
	return strings.HasPrefix(cleaned, "{")
}

// extractAttemptedToolName best-effort reads the "name" field from the leading
// prefix of a malformed or truncated tool-call JSON object for error reporting.
func extractAttemptedToolName(raw string) string {
	cleaned := stripEnterpriseToolFence(raw)
	if !strings.HasPrefix(cleaned, "{") {
		return ""
	}
	// Limit scan to the leading header so we never walk a multi-megabyte body.
	limit := min(len(cleaned), 512)
	head := cleaned[:limit]
	idx := strings.Index(head, `"name"`)
	if idx < 0 {
		idx = strings.Index(head, `'name'`)
		if idx < 0 {
			return ""
		}
	}
	rest := head[idx+len(`"name"`):]
	colon := strings.IndexByte(rest, ':')
	if colon < 0 {
		return ""
	}
	rest = strings.TrimSpace(rest[colon+1:])
	if len(rest) < 2 || (rest[0] != '"' && rest[0] != '\'') {
		return ""
	}
	quote := rest[0]
	rest = rest[1:]
	end := strings.IndexByte(rest, quote)
	if end <= 0 || end > maxEnterpriseErrorToolNameLen {
		return ""
	}
	candidate := strings.TrimSpace(rest[:end])
	if candidate == "" || strings.ContainsAny(candidate, "\r\n\t\"'\\") {
		return ""
	}
	return candidate
}

// checkNoDuplicateJSONKeys walks candidate with encoding/json's streaming
// decoder and rejects any JSON object containing duplicate keys (at any depth)
// or unexpected trailing tokens. This prevents a repair heuristic from splitting
// embedded content into a duplicate "file_path" or "content" key that silently
// overrides the real argument under json.Unmarshal's last-key-wins semantics.
func checkNoDuplicateJSONKeys(candidate string) error {
	dec := json.NewDecoder(strings.NewReader(candidate))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := walkJSONTokenForDuplicates(dec, tok); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func walkJSONTokenForDuplicates(dec *json.Decoder, tok json.Token) error {
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyTok.(string)
			if !ok {
				return fmt.Errorf("expected string object key, got %T", keyTok)
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = struct{}{}
			valTok, err := dec.Token()
			if err != nil {
				return err
			}
			if err := walkJSONTokenForDuplicates(dec, valTok); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	case '[':
		for dec.More() {
			elemTok, err := dec.Token()
			if err != nil {
				return err
			}
			if err := walkJSONTokenForDuplicates(dec, elemTok); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	}
	return nil
}

func unmarshalEnterpriseToolCall(candidate string, schemas enterpriseToolSchemaIndex, repaired bool) (string, map[string]any, error) {
	if err := checkNoDuplicateJSONKeys(candidate); err != nil {
		return "", nil, err
	}
	var payload shimToolCallPayload
	dec := json.NewDecoder(strings.NewReader(candidate))
	if repaired {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(&payload); err != nil {
		return "", nil, err
	}
	name := strings.TrimSpace(payload.Name)
	args := payload.Arguments
	if args == nil {
		args = payload.Args
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := schemas.validate(name, args, repaired); err != nil {
		return "", nil, err
	}
	return name, args, nil
}

// decodeEnterpriseToolCallPayload parses a closed shimmed tool-call payload
// without tool schema constraints. Retained for callers and unit tests.
func decodeEnterpriseToolCallPayload(raw string) (string, map[string]any, bool) {
	name, args, _, err := decodeEnterpriseToolCallPayloadWithSchema(raw, true, nil)
	if err != nil {
		return "", nil, false
	}
	return name, args, true
}

// decodeEnterpriseToolCallPayloadWithSchema parses a <sagittarius_tool_call>
// JSON payload through a bounded, lossless, schema-validated repair pipeline
// with zero external dependencies:
//
//  1. Strict RFC 8259 JSON with duplicate-key rejection (runs for both closed
//     and unclosed tags).
//  2. If closed is false, stop immediately so truncated tool calls never get
//     repaired and write partial files to disk.
//  3. Escape/control-char/trailing-comma repair (preserves literal \$, \', \d,
//     incomplete \u in bash/Python/regex strings).
//  4. Schema-aware inner-quote repair for large markdown/code values containing
//     unescaped double quotes, followed by escape/control-char/trailing-comma
//     repair.
//
// Every repaired candidate is gated by structural completeness (no open strings
// or containers at EOF), duplicate-key rejection, lossless byte-length checks,
// and strict schema validation (rejecting any undeclared key).
func decodeEnterpriseToolCallPayloadWithSchema(
	raw string,
	closed bool,
	schemas enterpriseToolSchemaIndex,
) (name string, args map[string]any, repaired bool, err error) {
	cleaned := stripEnterpriseToolFence(raw)
	if cleaned == "" {
		return "", nil, false, errors.New("empty tool call payload")
	}

	// Stage 1: strict RFC 8259 JSON (still rejects duplicate keys).
	if name, args, err = unmarshalEnterpriseToolCall(cleaned, schemas, false); err == nil {
		return name, args, false, nil
	}
	strictErr := err

	// Anti-truncation gate: never run repair on an unclosed tag.
	if !closed {
		return "", nil, false, strictErr
	}

	// Stage 2: preserve non-RFC-8259 backslash escapes (\$, \', \d), raw
	// control characters inside JSON strings, and trailing commas before }/].
	escapeRepaired, strippedCommas, complete := repairEnterpriseToolJSON(cleaned)
	if complete && escapeRepaired != cleaned && len(escapeRepaired)+strippedCommas >= len(cleaned) {
		if name, args, err = unmarshalEnterpriseToolCall(escapeRepaired, schemas, true); err == nil {
			return name, args, true, nil
		}
	}

	// Stage 3: schema-aware inner-quote repair for large string values (e.g.,
	// write_file markdown/code) containing unescaped double quotes. Run on the
	// raw cleaned input first so an unescaped quote does not throw off Stage 2's
	// string state, then apply escape/control-char/trailing-comma repair.
	knownKeys := schemas.knownKeysFor(extractAttemptedToolName(cleaned))
	quoted, quotedComplete := repairEnterpriseUnescapedQuotes(cleaned, knownKeys)
	if quotedComplete && len(quoted) >= len(cleaned) {
		if quoted != cleaned {
			if name, args, err = unmarshalEnterpriseToolCall(quoted, schemas, true); err == nil {
				return name, args, true, nil
			}
		}
		quotedEscaped, qStripped, qComplete := repairEnterpriseToolJSON(quoted)
		if qComplete && quotedEscaped != quoted && len(quotedEscaped)+qStripped >= len(quoted) {
			if name, args, err = unmarshalEnterpriseToolCall(quotedEscaped, schemas, true); err == nil {
				return name, args, true, nil
			}
		}
	}

	return "", nil, false, strictErr
}

// isStructurallyTruncatedToolJSON reports whether raw inside a closed tag is
// still structurally open (unclosed string or unclosed object/array container,
// or missing its outer closing '}') even after lenient inner-quote scanning.
func isStructurallyTruncatedToolJSON(raw string, schemas enterpriseToolSchemaIndex) bool {
	cleaned := stripEnterpriseToolFence(raw)
	if !strings.HasPrefix(cleaned, "{") {
		return false
	}
	if !strings.HasSuffix(cleaned, "}") {
		return true
	}
	knownKeys := schemas.knownKeysFor(extractAttemptedToolName(cleaned))
	_, complete := repairEnterpriseUnescapedQuotes(cleaned, knownKeys)
	return !complete
}

func parseEnterpriseToolCallJSONWithSchema(raw string, closed bool, schemas enterpriseToolSchemaIndex) (ToolCall, error) {
	name, args, _, err := decodeEnterpriseToolCallPayloadWithSchema(raw, closed, schemas)
	if err != nil {
		return ToolCall{}, err
	}
	return ToolCall{
		ID:   mintEnterpriseToolCallID(name),
		Name: name,
		Args: args,
	}, nil
}

func isEnterpriseHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// repairEnterpriseToolJSON fixes common non-RFC-8259 escapes (such as \$, \',
// \d, or incomplete \u), unescaped control characters inside JSON string
// literals, and trailing commas before '}' or ']' while leaving valid JSON
// escapes and structural tokens untouched. It returns the repaired text, the
// number of trailing commas stripped, and whether all strings and containers
// were balanced at EOF.
func repairEnterpriseToolJSON(raw string) (repaired string, strippedCommas int, complete bool) {
	var b strings.Builder
	b.Grow(len(raw) + 16)
	inString := false
	depth := 0
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if !inString {
			switch ch {
			case '"':
				inString = true
				b.WriteByte(ch)
			case '{', '[':
				depth++
				b.WriteByte(ch)
			case '}', ']':
				depth--
				b.WriteByte(ch)
			case ',':
				next := skipJSONASCIIWhitespace(raw, i+1)
				if next < len(raw) && (raw[next] == '}' || raw[next] == ']') {
					strippedCommas++
					continue
				}
				b.WriteByte(ch)
			default:
				b.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '"':
			inString = false
			b.WriteByte(ch)
		case '\\':
			if i+1 >= len(raw) {
				b.WriteString(`\\`)
				continue
			}
			next := raw[i+1]
			switch next {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				b.WriteByte('\\')
				b.WriteByte(next)
				i++
			case 'u':
				if i+5 < len(raw) &&
					isEnterpriseHexByte(raw[i+2]) &&
					isEnterpriseHexByte(raw[i+3]) &&
					isEnterpriseHexByte(raw[i+4]) &&
					isEnterpriseHexByte(raw[i+5]) {
					b.WriteString(raw[i : i+6])
					i += 5
				} else {
					b.WriteString(`\\u`)
					i++
				}
			default:
				b.WriteString(`\\`)
				b.WriteByte(next)
				i++
			}
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if ch < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, ch)
			} else {
				b.WriteByte(ch)
			}
		}
	}
	return b.String(), strippedCommas, !inString && depth == 0 && strings.HasSuffix(strings.TrimSpace(raw), "}")
}

type jsonContainerKind uint8

const (
	jsonContainerObject jsonContainerKind = iota + 1
	jsonContainerArray
)

type jsonContainerState struct {
	kind      jsonContainerKind
	expectKey bool
}

// repairEnterpriseUnescapedQuotes escapes bare double quotes embedded inside
// JSON string values by checking whether the characters following a quote form
// a valid JSON structural continuation (using knownKeys to disambiguate object
// member boundaries inside large markdown/code payloads). It returns the
// repaired string and whether all strings and containers were closed at EOF.
func repairEnterpriseUnescapedQuotes(raw string, knownKeys map[string]struct{}) (repaired string, complete bool) {
	var b strings.Builder
	b.Grow(len(raw) + 32)
	var stack []jsonContainerState
	inString := false
	inKeyString := false
	escaped := false

	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if !inString {
			switch ch {
			case '{':
				stack = append(stack, jsonContainerState{kind: jsonContainerObject, expectKey: true})
			case '[':
				stack = append(stack, jsonContainerState{kind: jsonContainerArray})
			case '}', ']':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			case ':':
				if len(stack) > 0 && stack[len(stack)-1].kind == jsonContainerObject {
					stack[len(stack)-1].expectKey = false
				}
			case ',':
				if len(stack) > 0 && stack[len(stack)-1].kind == jsonContainerObject {
					stack[len(stack)-1].expectKey = true
				}
			case '"':
				inString = true
				inKeyString = len(stack) > 0 && stack[len(stack)-1].kind == jsonContainerObject && stack[len(stack)-1].expectKey
			}
			b.WriteByte(ch)
			continue
		}

		if escaped {
			escaped = false
			b.WriteByte(ch)
			continue
		}
		if ch == '\\' {
			escaped = true
			b.WriteByte(ch)
			continue
		}
		if ch == '"' {
			if isValidJSONStringClose(raw, i, inKeyString, stack, knownKeys) {
				inString = false
				inKeyString = false
				b.WriteByte(ch)
			} else {
				b.WriteString(`\"`)
			}
			continue
		}
		b.WriteByte(ch)
	}
	return b.String(), !inString && !escaped && len(stack) == 0 && strings.HasSuffix(strings.TrimSpace(raw), "}")
}

func skipJSONASCIIWhitespace(s string, idx int) int {
	for idx < len(s) {
		switch s[idx] {
		case ' ', '\t', '\r', '\n':
			idx++
		default:
			return idx
		}
	}
	return idx
}

func isValidJSONStringClose(
	raw string,
	quoteIdx int,
	inKeyString bool,
	stack []jsonContainerState,
	knownKeys map[string]struct{},
) bool {
	next := skipJSONASCIIWhitespace(raw, quoteIdx+1)
	if next >= len(raw) {
		return true
	}
	ch := raw[next]
	if inKeyString {
		return ch == ':'
	}
	if len(stack) == 0 {
		return ch == '}' || ch == ']' || ch == ','
	}
	top := stack[len(stack)-1]
	switch top.kind {
	case jsonContainerObject:
		if ch == '}' {
			// Verify the '}' actually terminates an outer JSON object (followed
			// by EOF, another '}', ']', or ',' + a known outer object key) rather
			// than an embedded JSON snippet like `{"port": "443"}, done.`.
			afterBrace := skipJSONASCIIWhitespace(raw, next+1)
			if afterBrace >= len(raw) {
				return true
			}
			switch raw[afterBrace] {
			case '}', ']':
				return true
			case ',':
				return startsNextObjectKey(raw, afterBrace+1, knownKeys)
			default:
				return false
			}
		}
		if ch == ',' {
			return startsNextObjectKey(raw, next+1, knownKeys)
		}
		return false
	case jsonContainerArray:
		if ch == ']' {
			return true
		}
		if ch == ',' {
			afterComma := skipJSONASCIIWhitespace(raw, next+1)
			if afterComma >= len(raw) {
				return false
			}
			c := raw[afterComma]
			return c == '"' || c == '{' || c == '[' || c == '-' || (c >= '0' && c <= '9') || c == 't' || c == 'f' || c == 'n'
		}
		return false
	default:
		return false
	}
}

func startsNextObjectKey(raw string, idx int, knownKeys map[string]struct{}) bool {
	start := skipJSONASCIIWhitespace(raw, idx)
	if start >= len(raw) || raw[start] != '"' {
		return false
	}
	// Scan key string (keys in tool schemas are short, simple identifiers).
	end := -1
	for i := start + 1; i < len(raw) && i-start <= maxEnterpriseErrorToolNameLen+2; i++ {
		if raw[i] == '\\' {
			i++
			continue
		}
		if raw[i] == '"' {
			end = i
			break
		}
		if raw[i] == '\n' || raw[i] == '\r' {
			return false
		}
	}
	if end < 0 {
		return false
	}
	afterKey := skipJSONASCIIWhitespace(raw, end+1)
	if afterKey >= len(raw) || raw[afterKey] != ':' {
		return false
	}
	key := raw[start+1 : end]
	if key == "" {
		return false
	}
	if len(knownKeys) > 0 {
		_, ok := knownKeys[key]
		return ok
	}
	return !strings.ContainsAny(key, " \t\r\n")
}
