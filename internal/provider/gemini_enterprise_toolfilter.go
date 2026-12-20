package provider

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
)

const (
	maxSanitizedToolNameLen     = 32
	fallbackSanitizedToolName   = "tool"
	openSagittariusToolCallTag  = "<sagittarius_tool_call>"
	closeSagittariusToolCallTag = "</sagittarius_tool_call>"
	// enterpriseToolResultTagPrefix identifies a host-generated tool-result
	// block. The model must never emit this tag; seeing it after a tool call
	// (or with an id= attribute outside a code fence) marks a hallucinated
	// continuation.
	enterpriseToolResultTagPrefix = "<sagittarius_tool_result"
	// enterpriseMaxPostCallProseBytes bounds non-whitespace prose tolerated
	// between or after valid <sagittarius_tool_call> blocks before treating
	// the stream as a runaway hallucinated continuation and aborting early.
	enterpriseMaxPostCallProseBytes = 512
)

var (
	errEnterpriseHallucinatedStop           = errors.New("enterprise stream truncated at hallucinated turn boundary")
	enterprisePreCallHallucinationSentinels = []string{
		"[User]\n" + enterpriseToolResultTagPrefix,
		"[User]\r\n" + enterpriseToolResultTagPrefix,
		enterpriseToolResultTagPrefix + " id=",
	}
	enterpriseInTagHallucinationSentinels = []string{
		"\n[User]\n" + enterpriseToolResultTagPrefix,
		"\n[User]\r\n" + enterpriseToolResultTagPrefix,
		"\r\n[User]\r\n" + enterpriseToolResultTagPrefix,
		"\n" + enterpriseToolResultTagPrefix + " id=",
		"\r\n" + enterpriseToolResultTagPrefix + " id=",
	}
	openSagittariusToolCallTagBytes           = []byte(openSagittariusToolCallTag)
	closeSagittariusToolCallTagBytes          = []byte(closeSagittariusToolCallTag)
	enterpriseInTagHallucinationSentinelBytes = func() [][]byte {
		out := make([][]byte, len(enterpriseInTagHallucinationSentinels))
		for i, s := range enterpriseInTagHallucinationSentinels {
			out[i] = []byte(s)
		}
		return out
	}()
	// maxInTagLookback retains enough overlap before len(buf) so incremental
	// scanning never advances past a closing tag or hallucination sentinel split
	// across consecutive streaming deltas.
	maxInTagLookback = func() int {
		m := len(closeSagittariusToolCallTag)
		for _, s := range enterpriseInTagHallucinationSentinels {
			m = max(m, len(s))
		}
		return m - 1
	}()
	enterpriseToolCallSeq atomic.Uint64
)

// enterpriseToolStreamFilter holds back potential <sagittarius_tool_call> spans
// during streaming so raw XML tool tags never leak into TextDelta, parses
// completed blocks into []ToolCall, suppresses inter-call whitespace, and stops
// immediately if the model hallucinates a subsequent [User]/[Assistant] turn or
// <sagittarius_tool_result> block instead of stopping after its tool calls.
// Zero value is ready for use.
type enterpriseToolStreamFilter struct {
	schemas          enterpriseToolSchemaIndex
	inTag            bool
	sawValidToolCall bool
	stopped          bool
	hallucinated     bool
	inCodeFence      bool
	notAtLineStart   bool
	buf              []byte
	tagScanPos       int
	tagInString      bool
	tagEscaped       bool
	parsedCalls      []ToolCall
	toolCallErr      *EnterpriseToolCallError
}

func newEnterpriseToolStreamFilter(tools []ToolDeclaration) enterpriseToolStreamFilter {
	return enterpriseToolStreamFilter{
		schemas: newEnterpriseToolSchemaIndex(tools),
	}
}

func (f *enterpriseToolStreamFilter) resetTagScan() {
	f.tagScanPos = 0
	f.tagInString = false
	f.tagEscaped = false
}

func (f *enterpriseToolStreamFilter) consumeBufPrefix(n int) {
	rem := len(f.buf) - n
	if rem <= 0 {
		f.buf = f.buf[:0]
	} else {
		copy(f.buf, f.buf[n:])
		f.buf = f.buf[:rem]
	}
	f.resetTagScan()
}

func (f *enterpriseToolStreamFilter) clearBuf() {
	f.buf = f.buf[:0]
	f.resetTagScan()
}

func (f *enterpriseToolStreamFilter) emitPreCall(dst *strings.Builder, s string) {
	if s == "" {
		return
	}
	dst.WriteString(s)
	inFence, atStart := advanceFenceState(s, f.inCodeFence, !f.notAtLineStart)
	f.inCodeFence = inFence
	f.notAtLineStart = !atStart
}

func (f *enterpriseToolStreamFilter) push(delta string) (string, bool) {
	if f.stopped || delta == "" {
		return "", f.stopped
	}
	f.buf = append(f.buf, delta...)
	var safe strings.Builder

	for {
		if f.inTag {
			closeIdx, hallucIdx := f.scanInTag()
			if closeIdx < 0 {
				if hallucIdx >= 0 {
					f.buf = f.buf[:hallucIdx]
					f.resetTagScan()
					f.hallucinated = true
					f.stopped = true
				}
				break
			}
			raw := string(f.buf[:closeIdx])
			if tc, parseErr := parseEnterpriseToolCallJSONWithSchema(raw, true, f.schemas); parseErr == nil {
				f.consumeBufPrefix(closeIdx + len(closeSagittariusToolCallTag))
				f.inTag = false
				f.parsedCalls = append(f.parsedCalls, tc)
				f.sawValidToolCall = true
			} else if looksLikeAttemptedToolCallJSON(raw) {
				// If raw does not end with '}' (e.g. an odd unescaped quote
				// flipped string parity before a literal </sagittarius_tool_call>
				// embedded inside file content, or the payload was cut off mid-value),
				// wait until EOF so finish() can split on the real outer closing tag
				// via LastIndex or report Truncated=true.
				if !strings.HasSuffix(stripEnterpriseToolFence(raw), "}") {
					if hallucIdx < 0 {
						hallucIdx = findHallucinatedBoundaryOutsideStrings(f.buf)
					}
					if hallucIdx >= 0 {
						f.buf = f.buf[:hallucIdx]
						f.resetTagScan()
						f.hallucinated = true
						f.stopped = true
					}
					break
				}
				f.toolCallErr = &EnterpriseToolCallError{
					ToolName:  extractAttemptedToolName(raw),
					Truncated: false,
					Cause:     parseErr,
				}
				f.parsedCalls = nil
				f.clearBuf()
				f.inTag = false
				f.stopped = true
				break
			} else if !f.sawValidToolCall {
				f.consumeBufPrefix(closeIdx + len(closeSagittariusToolCallTag))
				f.inTag = false
				f.emitPreCall(&safe, openSagittariusToolCallTag+raw+closeSagittariusToolCallTag)
			} else {
				f.consumeBufPrefix(closeIdx + len(closeSagittariusToolCallTag))
				f.inTag = false
				f.hallucinated = true
			}
			continue
		}

		if f.sawValidToolCall {
			openIdx := bytes.Index(f.buf, openSagittariusToolCallTagBytes)
			if openIdx >= 0 {
				gap := string(f.buf[:openIdx])
				if detectPostCallHallucination(gap) {
					f.clearBuf()
					f.hallucinated = true
					f.stopped = true
					break
				}
				f.consumeBufPrefix(openIdx + len(openSagittariusToolCallTag))
				f.inTag = true
				continue
			}
			if detectPostCallHallucination(string(f.buf)) {
				f.clearBuf()
				f.hallucinated = true
				f.stopped = true
			}
			break
		}

		bufStr := string(f.buf)
		openIdx := bytes.Index(f.buf, openSagittariusToolCallTagBytes)
		hallucIdx := findPreCallHallucinationOutsideCodeFence(bufStr, f.inCodeFence, !f.notAtLineStart)

		if hallucIdx >= 0 && (openIdx < 0 || hallucIdx < openIdx) {
			prefix := strings.TrimRight(bufStr[:hallucIdx], " \t\r\n")
			f.emitPreCall(&safe, prefix)
			f.clearBuf()
			f.hallucinated = true
			f.stopped = true
			break
		}
		if openIdx >= 0 {
			f.emitPreCall(&safe, bufStr[:openIdx])
			f.consumeBufPrefix(openIdx + len(openSagittariusToolCallTag))
			f.inTag = true
			continue
		}

		keep := longestPreCallHoldback(bufStr, f.inCodeFence, !f.notAtLineStart)
		emitLen := len(f.buf) - keep
		if emitLen > 0 {
			f.emitPreCall(&safe, bufStr[:emitLen])
			f.consumeBufPrefix(emitLen)
		}
		break
	}

	return safe.String(), f.stopped
}

// scanInTag incrementally scans f.buf from the committed quote-parity cursor
// (tagScanPos, tagInString, tagEscaped) for either </sagittarius_tool_call> or
// a hallucinated turn boundary outside JSON string literals. When neither is
// found it advances the cursor up to len(buf)-maxInTagLookback so subsequent
// streaming chunks stay O(len(delta)) while still catching split boundaries.
func (f *enterpriseToolStreamFilter) scanInTag() (closeIdx, hallucIdx int) {
	hallucIdx = -1
	buf := f.buf
	n := len(buf)
	if n == 0 || f.tagScanPos >= n {
		return -1, -1
	}

	commitAt := max(n-maxInTagLookback, f.tagScanPos)
	inString := f.tagInString
	escaped := f.tagEscaped
	newScanPos, newInString, newEscaped := f.tagScanPos, inString, escaped
	committed := false
	tagLen := len(closeSagittariusToolCallTagBytes)

	for i := f.tagScanPos; i < n; i++ {
		if !committed && i == commitAt {
			newScanPos, newInString, newEscaped = i, inString, escaped
			committed = true
		}
		ch := buf[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			continue
		}
		if ch == '<' && i+tagLen <= n && bytes.Equal(buf[i:i+tagLen], closeSagittariusToolCallTagBytes) {
			return i, hallucIdx
		}
		if (ch == '\n' || ch == '\r') && hallucIdx < 0 {
			for _, sentinel := range enterpriseInTagHallucinationSentinelBytes {
				if bytes.HasPrefix(buf[i:], sentinel) {
					hallucIdx = i
					break
				}
			}
		}
	}

	if hallucIdx < 0 && committed {
		f.tagScanPos = newScanPos
		f.tagInString = newInString
		f.tagEscaped = newEscaped
	}
	return -1, hallucIdx
}

// findHallucinatedBoundaryOutsideStrings detects a fabricated [User] or
// <sagittarius_tool_result id=...> boundary appended after an unclosed
// <sagittarius_tool_call> tag outside JSON string literals.
func findHallucinatedBoundaryOutsideStrings(buf []byte) int {
	inString := false
	escaped := false
	for i := 0; i < len(buf); i++ {
		ch := buf[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			continue
		}
		if ch == '\n' || ch == '\r' {
			for _, sentinel := range enterpriseInTagHallucinationSentinelBytes {
				if bytes.HasPrefix(buf[i:], sentinel) {
					return i
				}
			}
		}
	}
	return -1
}

func (f *enterpriseToolStreamFilter) finish() (string, []ToolCall, bool, *EnterpriseToolCallError) {
	if f.toolCallErr != nil {
		f.clearBuf()
		f.inTag = false
		return "", nil, false, f.toolCallErr
	}
	buf := string(f.buf)
	f.clearBuf()

	var trailing string
	for f.inTag {
		// Odd-quote recovery: if an odd number of unescaped '"' inside a string
		// caused scanInTag to miss </sagittarius_tool_call>,
		// split on the genuine outer closing tag so closed-tag repair can run.
		if raw, rest, found := splitClosedTagAtEOF(buf); found {
			f.inTag = false
			if tc, parseErr := parseEnterpriseToolCallJSONWithSchema(raw, true, f.schemas); parseErr == nil {
				f.parsedCalls = append(f.parsedCalls, tc)
				f.sawValidToolCall = true
				trimmed := strings.TrimSpace(rest)
				if strings.HasPrefix(trimmed, openSagittariusToolCallTag) {
					openIdx := strings.Index(rest, openSagittariusToolCallTag)
					buf = rest[openIdx+len(openSagittariusToolCallTag):]
					f.inTag = true
					continue
				}
				if trimmed != "" {
					f.hallucinated = true
				}
				buf = ""
				break
			} else if looksLikeAttemptedToolCallJSON(raw) {
				f.toolCallErr = &EnterpriseToolCallError{
					ToolName:  extractAttemptedToolName(raw),
					Truncated: isStructurallyTruncatedToolJSON(raw, f.schemas),
					Cause:     parseErr,
				}
				f.parsedCalls = nil
				return "", nil, false, f.toolCallErr
			} else if !f.sawValidToolCall && !f.stopped {
				trailing = openSagittariusToolCallTag + raw + closeSagittariusToolCallTag + rest
				buf = ""
				break
			} else {
				f.hallucinated = true
				buf = ""
				break
			}
		}

		// Truly unclosed tag at EOF: allow ONLY strictly valid RFC 8259 JSON
		// (closed=false disables jsonrepair/quote-repair so a cut-off write_file
		// can never be auto-closed and write half a file to disk).
		if tc, parseErr := parseEnterpriseToolCallJSONWithSchema(buf, false, f.schemas); parseErr == nil {
			f.parsedCalls = append(f.parsedCalls, tc)
			f.sawValidToolCall = true
		} else if looksLikeAttemptedToolCallJSON(buf) {
			if f.stopped && f.sawValidToolCall {
				// Already cut short due to a hallucinated continuation after at
				// least one valid tool call: keep the valid calls and reset chain.
				f.hallucinated = true
			} else {
				f.toolCallErr = &EnterpriseToolCallError{
					ToolName:  extractAttemptedToolName(buf),
					Truncated: true,
					Cause:     parseErr,
				}
				f.parsedCalls = nil
				f.inTag = false
				return "", nil, false, f.toolCallErr
			}
		} else if !f.sawValidToolCall && !f.stopped {
			trailing = openSagittariusToolCallTag + buf
		} else if strings.TrimSpace(buf) != "" {
			f.hallucinated = true
		}
		buf = ""
		f.inTag = false
	}

	if buf != "" {
		if f.sawValidToolCall {
			if strings.TrimSpace(buf) != "" {
				f.hallucinated = true
			}
		} else if !f.stopped {
			trailing = buf
		}
	}
	return trailing, f.parsedCalls, f.hallucinated, nil
}

// splitClosedTagAtEOF finds the outer </sagittarius_tool_call> closing tag in
// buf at stream end when streaming string tracking got out of sync due to an
// odd number of unescaped double quotes inside a JSON string. For multi-call
// streams it first splits on a closing tag immediately followed by whitespace
// and another <sagittarius_tool_call> whose preceding payload ends with '}';
// otherwise it uses strings.LastIndex so a literal </sagittarius_tool_call>
// inside file content never shadows the real outer closer.
func splitClosedTagAtEOF(buf string) (raw, rest string, found bool) {
	tagLen := len(closeSagittariusToolCallTag)
	searchFrom := 0
	for {
		rel := strings.Index(buf[searchFrom:], closeSagittariusToolCallTag)
		if rel < 0 {
			break
		}
		idx := searchFrom + rel
		after := buf[idx+tagLen:]
		trimmedAfter := strings.TrimSpace(after)
		if strings.HasPrefix(trimmedAfter, openSagittariusToolCallTag) &&
			strings.HasSuffix(stripEnterpriseToolFence(buf[:idx]), "}") {
			return buf[:idx], after, true
		}
		searchFrom = idx + tagLen
	}
	if lastIdx := strings.LastIndex(buf, closeSagittariusToolCallTag); lastIdx >= 0 {
		return buf[:lastIdx], buf[lastIdx+tagLen:], true
	}
	return "", "", false
}

func detectPostCallHallucination(buf string) bool {
	if buf == "" {
		return false
	}
	if strings.Contains(buf, enterpriseToolResultTagPrefix) {
		return true
	}
	if hasLineMarker(buf, "[User]") || hasLineMarker(buf, "[Assistant]") {
		return true
	}
	return len(strings.TrimSpace(buf)) > enterpriseMaxPostCallProseBytes
}

func hasLineMarker(s, marker string) bool {
	mLen := len(marker)
	atStart := true
	for i := 0; i < len(s); i++ {
		if atStart && strings.HasPrefix(s[i:], marker) {
			rest := s[i+mLen:]
			j := 0
			for j < len(rest) && (rest[j] == ' ' || rest[j] == '\t') {
				j++
			}
			if j < len(rest) && (rest[j] == '\n' || rest[j] == '\r') {
				return true
			}
		}
		atStart = s[i] == '\n' || s[i] == '\r'
	}
	return false
}

func startsCodeFenceLine(s string) bool {
	spaces := 0
	for spaces < len(s) && spaces < 3 && s[spaces] == ' ' {
		spaces++
	}
	return strings.HasPrefix(s[spaces:], "```")
}

func advanceFenceState(s string, inFence, atLineStart bool) (bool, bool) {
	for i := 0; i < len(s); {
		if atLineStart && startsCodeFenceLine(s[i:]) {
			inFence = !inFence
		}
		nl := strings.IndexByte(s[i:], '\n')
		if nl < 0 {
			return inFence, false
		}
		i += nl + 1
		atLineStart = true
	}
	return inFence, atLineStart
}

func findPreCallHallucinationOutsideCodeFence(buf string, inFence, atLineStart bool) int {
	for i := 0; i < len(buf); {
		if atLineStart {
			if startsCodeFenceLine(buf[i:]) {
				inFence = !inFence
				nl := strings.IndexByte(buf[i:], '\n')
				if nl < 0 {
					return -1
				}
				i += nl + 1
				atLineStart = true
				continue
			}
			if !inFence {
				if strings.HasPrefix(buf[i:], "[User]\n"+enterpriseToolResultTagPrefix) ||
					strings.HasPrefix(buf[i:], "[User]\r\n"+enterpriseToolResultTagPrefix) {
					return i
				}
			}
		}
		if !inFence && strings.HasPrefix(buf[i:], enterpriseToolResultTagPrefix+" id=") {
			if i == 0 || buf[i-1] != '`' {
				return i
			}
		}
		atLineStart = buf[i] == '\n'
		i++
	}
	return -1
}

func longestPreCallHoldback(buf string, startInFence, startAtLineStart bool) int {
	keep := longestSuffixMatchingPrefix(buf, openSagittariusToolCallTag)

	// Hold back a partial line-start code fence (0..3 spaces + 1..2 backticks)
	// split across stream chunks so fence state toggles accurately.
	lastNL := strings.LastIndexByte(buf, '\n')
	tailStart := -1
	if lastNL >= 0 {
		tailStart = lastNL + 1
	} else if startAtLineStart {
		tailStart = 0
	}
	if tailStart >= 0 && tailStart < len(buf) {
		tail := buf[tailStart:]
		spaces := 0
		for spaces < len(tail) && spaces < 3 && tail[spaces] == ' ' {
			spaces++
		}
		rem := tail[spaces:]
		if rem == "`" || rem == "``" {
			keep = max(keep, len(tail))
		}
	}

	endInFence, _ := advanceFenceState(buf, startInFence, startAtLineStart)
	if !endInFence {
		for _, sentinel := range enterprisePreCallHallucinationSentinels {
			keep = max(keep, longestSuffixMatchingPrefix(buf, sentinel))
		}
	}
	return keep
}

func longestSuffixMatchingPrefix(s, prefix string) int {
	maxCheck := min(len(s), len(prefix)-1)
	for k := maxCheck; k > 0; k-- {
		if s[len(s)-k:] == prefix[:k] {
			return k
		}
	}
	return 0
}

func sanitizeToolCallIDSegment(name string) string {
	var b strings.Builder
	b.Grow(min(len(name), maxSanitizedToolNameLen))
	lastUnderscore := false
	for i := 0; i < len(name) && b.Len() < maxSanitizedToolNameLen; i++ {
		ch := name[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
		if isAlphaNum || ch == '-' || ch == '_' {
			b.WriteByte(ch)
			lastUnderscore = ch == '_'
			continue
		}
		if b.Len() > 0 && !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return fallbackSanitizedToolName
	}
	return out
}

func mintEnterpriseToolCallID(name string) string {
	var rnd [4]byte
	// crypto/rand.Read in Go 1.24+ fills rnd from the OS CSPRNG without returning an error.
	_, _ = rand.Read(rnd[:])
	seq := enterpriseToolCallSeq.Add(1)
	return fmt.Sprintf("call_%s_%s_%d", sanitizeToolCallIDSegment(name), hex.EncodeToString(rnd[:]), seq)
}
