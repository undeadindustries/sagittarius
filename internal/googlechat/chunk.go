package googlechat

import (
	"strings"
	"unicode/utf8"
)

const (
	// DefaultMaxMessageRunes keeps split messages readable on mobile clients.
	DefaultMaxMessageRunes = 3800
	// DefaultMaxMessageBytes stays safely below Google Chat's 32,000-byte hard limit.
	DefaultMaxMessageBytes = 28000
	// DefaultMaxCardBytes keeps CardV2 text widgets safely under Google Chat's 32 KB card limit.
	DefaultMaxCardBytes = 24000
	// maxFenceInfoRunes caps preserved language tags (e.g. "luau", "typescript")
	// so long lines starting with ``` never bloat reopened fence headers.
	maxFenceInfoRunes = 32
)

type fenceSpec struct {
	char   byte   // '`' or '~'
	runLen int    // >= 3
	info   string // optional short language token without whitespace or backticks
}

func (f fenceSpec) active() bool {
	return f.runLen >= 3 && (f.char == '`' || f.char == '~')
}

func (f fenceSpec) openLine() string {
	if !f.active() {
		return ""
	}
	marker := strings.Repeat(string(f.char), f.runLen)
	if f.info != "" {
		return marker + f.info
	}
	return marker
}

func (f fenceSpec) closeSuffix() string {
	if !f.active() {
		return ""
	}
	return "\n" + strings.Repeat(string(f.char), f.runLen)
}

func (f fenceSpec) fitsBudget(maxRunes, maxBytes int) bool {
	if !f.active() {
		return false
	}
	open := f.openLine()
	closeSuf := f.closeSuffix()
	needBytes := len(open) + len(closeSuf) + 8
	needRunes := utf8.RuneCountInString(open) + utf8.RuneCountInString(closeSuf) + 4
	return needBytes <= maxBytes && needRunes*2 <= maxRunes
}

// parseFenceOpener parses a CommonMark §4.5 fenced code block opener:
// up to 3 leading spaces, 3+ identical '`' or '~' characters, and an info
// string (for backtick fences, the info string may not contain any '`', which
// distinguishes single-line inline ```code``` spans from block fences).
func parseFenceOpener(line string) (fenceSpec, bool) {
	s := stripUpTo3LeadingSpaces(line)
	if len(s) < 3 || (s[0] != '`' && s[0] != '~') {
		return fenceSpec{}, false
	}
	ch := s[0]
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	if n < 3 {
		return fenceSpec{}, false
	}
	rest := strings.TrimSpace(s[n:])
	if ch == '`' && strings.ContainsRune(rest, '`') {
		return fenceSpec{}, false
	}
	// Preserve only the first whitespace-delimited language token if short.
	lang := rest
	if idx := strings.IndexAny(lang, " \t"); idx >= 0 {
		lang = lang[:idx]
	}
	if utf8.RuneCountInString(lang) > maxFenceInfoRunes {
		lang = ""
	}
	// Cap exaggerated fence run lengths (e.g. 500 backticks) to a sane ceiling
	// unless needed for normal 3..12 nested blocks.
	if n > 12 {
		n = 12
	}
	return fenceSpec{char: ch, runLen: n, info: lang}, true
}

// closesFence reports whether line closes an open CommonMark fence:
// up to 3 leading spaces, at least open.runLen of open.char, and only optional
// spaces/tabs to end of line.
func closesFence(open fenceSpec, line string) bool {
	if !open.active() {
		return false
	}
	s := stripUpTo3LeadingSpaces(line)
	n := 0
	for n < len(s) && s[n] == open.char {
		n++
	}
	if n < open.runLen {
		return false
	}
	return strings.Trim(s[n:], " \t\r") == ""
}

func stripUpTo3LeadingSpaces(s string) string {
	spaces := 0
	for spaces < 3 && spaces < len(s) && s[spaces] == ' ' {
		spaces++
	}
	return s[spaces:]
}

// SplitMarkdownMessage splits text into chunks bounded by both maxRunes and
// maxBytes (UTF-8). It prefers line boundaries and cleanly closes/reopens
// active Markdown code fences across chunk breaks so code blocks remain valid.
func SplitMarkdownMessage(text string, maxRunes, maxBytes int) []string {
	if text == "" {
		return nil
	}
	if maxRunes <= 0 {
		maxRunes = DefaultMaxMessageRunes
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxMessageBytes
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return []string{text}
	}

	lines := strings.Split(text, "\n")
	var (
		chunks    []string
		cur       strings.Builder
		curRunes  int
		openFence fenceSpec
	)

	effectiveFence := func() fenceSpec {
		if openFence.fitsBudget(maxRunes, maxBytes) {
			return openFence
		}
		return fenceSpec{}
	}

	flush := func(reopen bool) {
		if cur.Len() == 0 {
			return
		}
		s := cur.String()
		eff := effectiveFence()
		if reopen && eff.active() {
			s += eff.closeSuffix()
		}
		chunks = append(chunks, s)
		cur.Reset()
		curRunes = 0
		if reopen && eff.active() {
			openStr := eff.openLine()
			cur.WriteString(openStr)
			curRunes = utf8.RuneCountInString(openStr)
		}
	}

	appendLine := func(line string, isClosingFence bool) {
		eff := effectiveFence()
		reserveBytes := 0
		reserveRunes := 0
		if !isClosingFence && eff.active() {
			cs := eff.closeSuffix()
			reserveBytes = len(cs)
			reserveRunes = utf8.RuneCountInString(cs)
		}

		if isClosingFence && cur.Len() > 0 {
			// If the closing fence itself fits in the current chunk (since we
			// no longer need synthetic closeSuffix), append it directly and do
			// NOT reopen an empty phantom block!
			addB := 1 + len(line)
			addR := 1 + utf8.RuneCountInString(line)
			if cur.Len()+addB <= maxBytes && curRunes+addR <= maxRunes {
				cur.WriteByte('\n')
				cur.WriteString(line)
				curRunes += addR
				return
			}
			// Otherwise flush WITH synthetic closeSuffix and drop the redundant
			// standalone closing fence line rather than reopening an empty block.
			flush(true)
			cur.Reset()
			curRunes = 0
			return
		}

		sep := ""
		if cur.Len() > 0 {
			sep = "\n"
		}
		addBytes := len(sep) + len(line)
		addRunes := len(sep) + utf8.RuneCountInString(line)

		if cur.Len() > 0 && (cur.Len()+addBytes+reserveBytes > maxBytes || curRunes+addRunes+reserveRunes > maxRunes) {
			flush(true)
			sep = ""
			if cur.Len() > 0 {
				sep = "\n"
			}
			addBytes = len(sep) + len(line)
			addRunes = len(sep) + utf8.RuneCountInString(line)
		}

		// Single line exceeds budget even on a fresh chunk: split by runes,
		// strictly guaranteeing forward progress (>= 1 rune consumed per step).
		if cur.Len()+addBytes+reserveBytes > maxBytes || curRunes+addRunes+reserveRunes > maxRunes {
			rem := line
			for rem != "" {
				hasPrefix := cur.Len() > 0
				sepLen := 0
				if hasPrefix {
					sepLen = 1
				}
				availBytes := maxBytes - cur.Len() - sepLen - reserveBytes
				availRunes := maxRunes - curRunes - sepLen - reserveRunes
				if availBytes <= 0 || availRunes <= 0 {
					if hasPrefix {
						// Drop synthetic prefix if budget cannot hold even 1 byte alongside it.
						cur.Reset()
						curRunes = 0
						hasPrefix = false
						sepLen = 0
						availBytes = maxBytes - reserveBytes
						availRunes = maxRunes - reserveRunes
					}
				}
				cut := takePrefixWithinBudget(rem, max(availRunes, 1), max(availBytes, 1))
				if cut <= 0 {
					_, cut = utf8.DecodeRuneInString(rem)
				}
				if hasPrefix {
					cur.WriteByte('\n')
					curRunes++
				}
				part := rem[:cut]
				cur.WriteString(part)
				curRunes += utf8.RuneCountInString(part)
				rem = rem[cut:]
				if rem != "" {
					flush(true)
				}
			}
			return
		}

		cur.WriteString(sep)
		cur.WriteString(line)
		curRunes += addRunes
	}

	for _, line := range lines {
		if openFence.active() {
			if closesFence(openFence, line) {
				appendLine(line, true)
				openFence = fenceSpec{}
				continue
			}
			appendLine(line, false)
			continue
		}
		appendLine(line, false)
		if spec, ok := parseFenceOpener(line); ok {
			openFence = spec
		}
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

func takePrefixWithinBudget(s string, maxRunes, maxBytes int) int {
	bytes := 0
	runes := 0
	for i, r := range s {
		rLen := utf8.RuneLen(r)
		if runes+1 > maxRunes || bytes+rLen > maxBytes {
			return i
		}
		runes++
		bytes += rLen
	}
	return len(s)
}

// CapCardText truncates text to fit safely within maxBytes UTF-8 bytes without
// splitting multi-byte runes, appending an ellipsis when truncated.
func CapCardText(text string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxCardBytes
	}
	if len(text) <= maxBytes {
		return text
	}
	const suffix = "\n… (truncated)"
	budget := maxBytes - len(suffix)
	if budget <= 0 {
		return text[:takePrefixWithinBudget(text, maxBytes, maxBytes)]
	}
	cut := takePrefixWithinBudget(text, budget, budget)
	return strings.TrimRight(text[:cut], " \t\r\n") + suffix
}
