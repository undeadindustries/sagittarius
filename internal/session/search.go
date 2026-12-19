package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// SearchDefaultMaxResults is the result count used when a caller does not
	// ask for one.
	SearchDefaultMaxResults = 20
	// SearchMaxResults is the hard ceiling. Fifty windows of ~600 runes keeps
	// worst-case output near 30 KB, under the 64 KiB tool-output spill
	// threshold, so a search never produces a spill artifact.
	SearchMaxResults = 50
	// SearchWindowRunes is how much text surrounds a hit on each side.
	SearchWindowRunes = 300

	// searchMaxLineBytes bounds what one pathological line can cost. A session
	// line can carry a whole file body; past this the line is skipped and
	// counted rather than buffered.
	searchMaxLineBytes = 4 * 1024 * 1024
)

// Message-record markers used to identify a conversation line without paying
// for a json.Unmarshal. Recorder.appendLinesLocked writes with json.Marshal,
// which emits compact JSON, so the no-space form is exact.
var (
	userLineMarkerBytes  = []byte(`"type":"` + string(MessageTypeUser) + `"`)
	modelLineMarkerBytes = []byte(`"type":"` + string(MessageTypeModel) + `"`)
)

// SearchRole filters matches by who said it.
type SearchRole string

const (
	SearchRoleAny   SearchRole = "any"
	SearchRoleUser  SearchRole = "user"
	SearchRoleModel SearchRole = "model"
)

// ErrSearchEmptyQuery is returned for a blank query rather than matching every
// line, which would hand back an arbitrary tail of the conversation.
var ErrSearchEmptyQuery = errors.New("session search: query is empty")

// SearchOptions configures Search.
type SearchOptions struct {
	// Query is a literal, case-insensitive substring. Not a regexp: the caller
	// is a language model recovering a remembered detail, and a malformed
	// pattern error is a worse outcome than a literal miss.
	Query string
	// Role restricts matches. Empty means SearchRoleAny.
	Role SearchRole
	// MaxResults caps the returned slice, clamped to SearchMaxResults.
	MaxResults int
}

// Match is one hit in the session transcript.
type Match struct {
	// TurnIndex is the ordinal of the message within the transcript, from 1.
	TurnIndex int
	Role      SearchRole
	Timestamp string
	// Excerpt is a window of at most 2*SearchWindowRunes runes around the hit,
	// marked with an ellipsis where it was cut.
	Excerpt string
}

// SearchResult reports what Search found and what it had to skip.
type SearchResult struct {
	Matches []Match
	// Total counts every match found, so a caller can say "showing 20 of 57"
	// instead of implying the list is complete.
	Total int
	// SkippedLines counts lines too large to buffer. Non-zero means the result
	// may be incomplete, which is worth telling the model.
	SkippedLines int
}

// Search scans a session JSONL file for a literal substring and returns the
// most recent matches, newest first.
//
// It is a pure function over a file path, so it is testable without a runner or
// a recorder. The scan is deliberately index-free: one streaming pass, no
// cache, no watcher, no background goroutine. A session file is append-only and
// read a handful of times per conversation, so an index would cost more to
// maintain than the scan costs to run.
func Search(path string, opts SearchOptions) (SearchResult, error) {
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		return SearchResult{}, ErrSearchEmptyQuery
	}
	if path == "" {
		return SearchResult{}, errors.New("session search: no session file (recording is disabled)")
	}

	role := opts.Role
	if role == "" {
		role = SearchRoleAny
	}
	limit := opts.MaxResults
	if limit <= 0 {
		limit = SearchDefaultMaxResults
	}
	limit = min(limit, SearchMaxResults)

	f, err := os.Open(path)
	if err != nil {
		return SearchResult{}, fmt.Errorf("session search: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	needle := strings.ToLower(query)
	needleIsASCII := isASCII(needle)
	reader := bufio.NewReaderSize(f, sessionReadBufferBytes)
	var scratch []byte
	result := SearchResult{}
	turn := 0

	for {
		line, readErr := readBoundedLineSlice(reader, &scratch, searchMaxLineBytes)

		// The marker check is a plain substring scan on the raw line, so
		// metadata and $set lines cost almost nothing and ASCII queries match
		// in-place without allocating a lowercase copy.
		if len(line) > 0 && isMessageLine(line) {
			turn++
			if rawLineMatches(line, needle, needleIsASCII) {
				if m, ok := matchLine(line, turn, needle, needleIsASCII, role); ok {
					result.Total++
					result.Matches = append(result.Matches, m)
				}
			}
		}

		switch {
		case readErr == nil:
			continue
		case errors.Is(readErr, errLineTooLong):
			result.SkippedLines++
		case errors.Is(readErr, io.EOF):
			// Newest first: the caller is recovering recent context far more
			// often than ancient context, and the cap has to drop something.
			if len(result.Matches) > limit {
				result.Matches = result.Matches[len(result.Matches)-limit:]
			}
			slices.Reverse(result.Matches)
			return result, nil
		default:
			return result, fmt.Errorf("session search: read %s: %w", path, readErr)
		}
	}
}

// isMessageLine reports whether a raw line is a user or model turn. Info, error,
// and warning records are UI notices rather than conversation, and metadata and
// $set lines carry no type at all.
func isMessageLine(line []byte) bool {
	return bytes.Contains(line, userLineMarkerBytes) || bytes.Contains(line, modelLineMarkerBytes)
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// UTF-8 byte sequences of the only two Unicode code points above U+007F whose
// strings.ToLower mapping produces ASCII bytes in Go:
//   - U+0130 'İ' (Latin Capital Letter I With Dot Above) -> "i" (2 -> 1 byte)
//   - U+212A 'K' (Kelvin Sign) -> "k" (3 -> 1 byte)
const (
	utf8CapitalIDotted = "\xc4\xb0"
	utf8KelvinSign     = "\xe2\x84\xaa"
)

func hasUnicodeToASCIIFoldBytes(b []byte) bool {
	return bytes.Contains(b, []byte(utf8CapitalIDotted)) || bytes.Contains(b, []byte(utf8KelvinSign))
}

func hasUnicodeToASCIIFoldString(s string) bool {
	return strings.Contains(s, utf8CapitalIDotted) || strings.Contains(s, utf8KelvinSign)
}

func rawLineMatches(line []byte, lowerNeedle string, needleIsASCII bool) bool {
	if needleIsASCII {
		if containsFoldASCII(line, lowerNeedle) {
			return true
		}
		if !hasUnicodeToASCIIFoldBytes(line) {
			return false
		}
	}
	return strings.Contains(strings.ToLower(string(line)), lowerNeedle)
}

// containsFoldASCII reports whether haystack contains lowerNeedle using
// allocation-free ASCII case folding. lowerNeedle must be non-empty lowercase
// ASCII.
func containsFoldASCII(haystack []byte, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if n > len(haystack) {
		return false
	}
	firstLower := lowerNeedle[0]
	firstUpper := firstLower
	if firstLower >= 'a' && firstLower <= 'z' {
		firstUpper = firstLower - ('a' - 'A')
	}
	limit := len(haystack) - n
	if firstLower == firstUpper {
		for i := 0; i <= limit; {
			off := bytes.IndexByte(haystack[i:limit+1], firstLower)
			if off < 0 {
				return false
			}
			i += off
			if matchFoldASCIIBytes(haystack[i:i+n], lowerNeedle) {
				return true
			}
			i++
		}
		return false
	}
	for i := 0; i <= limit; i++ {
		b := haystack[i]
		if b != firstLower && b != firstUpper {
			continue
		}
		if matchFoldASCIIBytes(haystack[i:i+n], lowerNeedle) {
			return true
		}
	}
	return false
}

func matchFoldASCIIBytes(seg []byte, lowerNeedle string) bool {
	for j := 1; j < len(lowerNeedle); j++ {
		c := seg[j]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerNeedle[j] {
			return false
		}
	}
	return true
}

// indexFoldASCIIString locates lowerNeedle (lowercase ASCII) in text without
// allocating, returning a UTF-8 rune-aligned [start, end) byte span.
func indexFoldASCIIString(text, lowerNeedle string) (start, end int, ok bool) {
	n := len(lowerNeedle)
	if n == 0 {
		return 0, 0, true
	}
	if n > len(text) {
		return 0, 0, false
	}
	firstLower := lowerNeedle[0]
	firstUpper := firstLower
	if firstLower >= 'a' && firstLower <= 'z' {
		firstUpper = firstLower - ('a' - 'A')
	}
	limit := len(text) - n
	if firstLower == firstUpper {
		for i := 0; i <= limit; {
			off := strings.IndexByte(text[i:limit+1], firstLower)
			if off < 0 {
				return 0, 0, false
			}
			i += off
			if matchFoldASCIIString(text[i:i+n], lowerNeedle) {
				return i, i + n, true
			}
			i++
		}
		return 0, 0, false
	}
	for i := 0; i <= limit; i++ {
		b := text[i]
		if b != firstLower && b != firstUpper {
			continue
		}
		if matchFoldASCIIString(text[i:i+n], lowerNeedle) {
			return i, i + n, true
		}
	}
	return 0, 0, false
}

func matchFoldASCIIString(seg, lowerNeedle string) bool {
	for j := 1; j < len(lowerNeedle); j++ {
		c := seg[j]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerNeedle[j] {
			return false
		}
	}
	return true
}

// indexFoldUnicode finds lowerNeedle (already lowercased via strings.ToLower)
// inside text and maps the lowered byte span back to valid UTF-8 rune
// boundaries in text, avoiding slice-offset drift when case folding changes
// byte length (for example 'İ' U+0130: 2 -> 1 byte, or 'Ⱥ' U+023A: 2 -> 3 bytes).
func indexFoldUnicode(text, lowerNeedle string) (start, end int, ok bool) {
	lower := strings.ToLower(text)
	lowerStart := strings.Index(lower, lowerNeedle)
	if lowerStart < 0 {
		return 0, 0, false
	}
	lowerEnd := lowerStart + len(lowerNeedle)

	start, end = -1, len(text)
	lowerPos := 0
	for pos := 0; pos < len(text); {
		r, w := utf8.DecodeRuneInString(text[pos:])
		var step int
		if r < utf8.RuneSelf {
			step = 1
		} else {
			step = len(strings.ToLower(text[pos : pos+w]))
		}
		nextLowerPos := lowerPos + step
		if start < 0 && nextLowerPos > lowerStart {
			start = pos
		}
		pos += w
		lowerPos = nextLowerPos
		if start >= 0 && lowerPos >= lowerEnd {
			end = pos
			break
		}
	}
	if start < 0 {
		return 0, 0, false
	}
	return start, end, true
}

// matchLine decodes a line whose raw text matched and extracts the excerpt. The
// raw hit can be a false positive — the needle may have landed in an id or a
// tool-call name — so the flattened text is re-checked here.
func matchLine(line []byte, turn int, needle string, needleIsASCII bool, want SearchRole) (Match, bool) {
	var rec MessageRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return Match{}, false
	}
	role := recordRole(rec)
	if role == "" || (want != SearchRoleAny && role != want) {
		return Match{}, false
	}

	text := messageText(rec)
	var matchStart, matchEnd int
	var found bool
	if needleIsASCII && !hasUnicodeToASCIIFoldString(text) {
		matchStart, matchEnd, found = indexFoldASCIIString(text, needle)
	} else {
		matchStart, matchEnd, found = indexFoldUnicode(text, needle)
	}
	if !found {
		return Match{}, false
	}

	return Match{
		TurnIndex: turn,
		Role:      role,
		Timestamp: rec.Timestamp,
		Excerpt:   excerpt(text, matchStart, matchEnd),
	}, true
}

func recordRole(rec MessageRecord) SearchRole {
	switch rec.Type {
	case MessageTypeUser:
		return SearchRoleUser
	case MessageTypeModel:
		return SearchRoleModel
	default:
		return ""
	}
}

// messageText flattens a record's parts into searchable text. Tool calls and
// responses are included because the detail being recovered is often an
// argument or a result — a path, a port, a command — rather than prose.
func messageText(rec MessageRecord) string {
	var b strings.Builder
	write := func(s string) {
		if s == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(s)
	}
	for _, p := range rec.Content {
		write(p.Text)
		if p.FunctionCall != nil {
			write(p.FunctionCall.Name + " " + marshalCompact(p.FunctionCall.Args))
		}
		if p.FunctionResponse != nil {
			write(p.FunctionResponse.Name + " " + marshalCompact(p.FunctionResponse.Response))
		}
	}
	return b.String()
}

// marshalCompact renders a tool payload for searching, yielding "" rather than
// an error string for anything that will not serialize.
func marshalCompact(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// excerpt returns a rune-safe window around [matchStart, matchEnd) without
// converting the entire text to []rune, marking each cut with an ellipsis.
func excerpt(text string, matchStart, matchEnd int) string {
	start := matchStart
	for range SearchWindowRunes {
		if start <= 0 {
			break
		}
		_, w := utf8.DecodeLastRuneInString(text[:start])
		start -= w
	}

	end := matchEnd
	for range SearchWindowRunes {
		if end >= len(text) {
			break
		}
		_, w := utf8.DecodeRuneInString(text[end:])
		end += w
	}

	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	b.WriteString(strings.TrimSpace(text[start:end]))
	if end < len(text) {
		b.WriteString("…")
	}
	return b.String()
}
