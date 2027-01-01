package tools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

type editTool struct {
	ws *Workspace
}

func newEditTool(ws *Workspace) Tool {
	return &editTool{ws: ws}
}

func (t *editTool) Name() string { return EditToolName }

func (t *editTool) Description() string {
	return `Replaces old_string with new_string in a file.
Prefer this over write_file for modifying existing files, as it is much faster and reduces truncation risks.
Matches exactly first, then falls back to Unicode-punctuation, line-trimmed, and whitespace-normalized matching when unique.`
}

func (t *editTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				ParamFilePath: map[string]any{
					"type":        "string",
					"description": "The absolute or workspace-relative path to the file to edit.",
				},
				EditParamOldString: map[string]any{
					"type":        "string",
					"description": "The text to replace. Exact matches are preferred; unique Unicode-punctuation, line-trimmed, or whitespace-normalized matches are also accepted. If the file does not exist, leave this empty to create it.",
				},
				EditParamNewString: map[string]any{
					"type":        "string",
					"description": "The string to replace old_string with.",
				},
				EditParamReplaceAll: map[string]any{
					"type":        "boolean",
					"description": "If true, replaces all occurrences of old_string. If false (default), the match must be unique in the file.",
				},
			},
			"required": []string{ParamFilePath, EditParamOldString, EditParamNewString},
		},
	}
}

func (t *editTool) RequiresConfirmation() bool { return true }

func (t *editTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	relPath, err := stringArg(args, ParamFilePath)
	if err != nil {
		return nil, err
	}
	absPath, host, filePerm, dirPerm, _, err := t.ws.ResolveFileIO(relPath, true)
	if err != nil {
		return nil, err
	}

	oldStr, err := presentStringArg(args, EditParamOldString)
	if err != nil {
		return nil, err
	}

	newStr, err := presentStringArg(args, EditParamNewString)
	if err != nil {
		return nil, err
	}

	replaceAll := false
	if v, ok := args[EditParamReplaceAll].(bool); ok {
		replaceAll = v
	}

	if oldStr == newStr {
		return nil, fmt.Errorf("old_string and new_string are identical; no changes to make")
	}

	contentBytes, err := host.ReadFile(absPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if oldStr != "" {
				return nil, fmt.Errorf("file %q does not exist, but old_string is not empty. To create a new file, old_string must be empty", relPath)
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// Create new file
			if err := host.MkdirAll(hostDir(absPath), dirPerm); err != nil {
				return nil, fmt.Errorf("create parent directories: %w", err)
			}
			if err := host.WriteFile(absPath, []byte(newStr), filePerm); err != nil {
				return nil, fmt.Errorf("failed to write new file: %w", err)
			}
			return map[string]any{
				"file_path": relPath,
				"status":    "ok",
				"message":   "File created successfully.",
			}, nil
		}
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	content := string(contentBytes)

	if oldStr == "" {
		if content != "" {
			return nil, fmt.Errorf("old_string is empty but the file exists and is not empty. Use write_file if you intend to completely replace the file's contents, or provide the exact old_string to replace")
		}
		// Existing 0-byte file with empty old_string: write new_string directly.
		if err := host.WriteFile(absPath, []byte(newStr), filePerm); err != nil {
			return nil, fmt.Errorf("failed to write file: %w", err)
		}
		return map[string]any{
			"file_path": relPath,
			"status":    "ok",
			"message":   "File edited successfully.",
		}, nil
	}

	// Normalize incoming CRLF in oldStr/newStr to LF first so matching works
	// cleanly even on mixed-ending files, then match against an LF-normalized view.
	rawOld := strings.ReplaceAll(oldStr, "\r\n", "\n")
	rawNew := strings.ReplaceAll(newStr, "\r\n", "\n")
	hasCRLF := strings.Contains(content, "\r\n")
	oldStr = normalizeLineEndings(rawOld, hasCRLF)

	match, matchedOld, matchErr := findMatch(content, oldStr, replaceAll)
	if !match && hasCRLF && (matchErr == nil || strings.Contains(matchErr.Error(), "could not find old_string")) {
		// Mixed-ending files may contain LF-only regions even when CRLF appears
		// elsewhere. Only retry with rawOld on a miss so ambiguity errors from
		// the CRLF match are preserved.
		match, matchedOld, matchErr = findMatch(content, rawOld, replaceAll)
	}
	if matchErr != nil {
		if !match && strings.Contains(matchErr.Error(), "could not find old_string") {
			if hint := buildEditMissHint(content, rawOld, rawNew); hint != "" {
				return nil, fmt.Errorf("%w\n%s", matchErr, hint)
			}
		}
		return nil, matchErr
	}
	if !match {
		msg := "could not find old_string in the file. Read the file with read_file and retry with the exact text"
		if hint := buildEditMissHint(content, rawOld, rawNew); hint != "" {
			msg += "\n" + hint
		}
		return nil, errors.New(msg)
	}

	// Preserve the matched region's line ending. Multi-line matches decide from
	// their own newlines so LF-only regions in mixed files stay LF; single-line
	// matches inspect their enclosing line and fall back to file-wide hasCRLF.
	regionHasCRLF := hasCRLF
	if strings.Contains(matchedOld, "\n") {
		regionHasCRLF = strings.Contains(matchedOld, "\r\n")
	} else if idx := strings.Index(content, matchedOld); idx >= 0 {
		if nl := strings.IndexByte(content[idx+len(matchedOld):], '\n'); nl >= 0 {
			endIdx := idx + len(matchedOld) + nl
			regionHasCRLF = endIdx > 0 && content[endIdx-1] == '\r'
		}
	}
	newStr = normalizeLineEndings(rawNew, regionHasCRLF)

	// Apply
	var newContent string
	if replaceAll {
		newContent = strings.ReplaceAll(content, matchedOld, newStr)
	} else {
		newContent = strings.Replace(content, matchedOld, newStr, 1)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := host.WriteFile(absPath, []byte(newContent), filePerm); err != nil {
		return nil, fmt.Errorf("failed to write file: %w", err)
	}

	return map[string]any{
		"file_path": relPath,
		"status":    "ok",
		"message":   "File edited successfully.",
	}, nil
}

func normalizeLineEndings(s string, wantCRLF bool) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if wantCRLF {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	return s
}

func isDisproportionateMatch(oldStr, matched string) bool {
	if len(matched) < 20 {
		return false
	}
	if len(oldStr) > 0 && len(matched) > len(oldStr)*3 {
		return true
	}
	return false
}

func findMatch(content, oldStr string, replaceAll bool) (bool, string, error) {
	if oldStr == "" {
		return false, "", nil
	}

	// 1. Exact match
	countExact := strings.Count(content, oldStr)
	if countExact > 0 {
		if !replaceAll && countExact > 1 {
			return false, "", fmt.Errorf("found multiple matches for old_string. Provide more surrounding context to make the match unique")
		}
		return true, oldStr, nil
	}

	// 1.5. Unicode-punctuation normalized match (smart quotes, dashes, exotic spaces)
	if matched, ok := tryUnicodeNormalizedMatch(content, oldStr, replaceAll); ok {
		return true, matched, nil
	}

	// 2. Line-trimmed match
	if matched, ok := tryTrimmedMatch(content, oldStr, replaceAll); ok {
		return true, matched, nil
	}

	// 3. Whitespace-normalized match
	if matched, ok := tryWhitespaceNormalizedMatch(content, oldStr, replaceAll); ok {
		return true, matched, nil
	}

	return false, "", fmt.Errorf("could not find old_string in the file. Read the file with read_file and retry with the exact text")
}

func normalizeUnicodePunct(r rune) rune {
	switch r {
	case '\u2018', '\u2019', '\u201A', '\u201B':
		return '\''
	case '\u201C', '\u201D', '\u201E', '\u201F':
		return '"'
	case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
		return '-'
	case '\u00A0', '\u2000', '\u2001', '\u2002', '\u2003', '\u2004', '\u2005',
		'\u2006', '\u2007', '\u2008', '\u2009', '\u200A', '\u202F', '\u205F', '\u3000':
		return ' '
	default:
		return r
	}
}

func unicodeNormWithOffsets(s string) (norm string, runeByteStarts []int) {
	var b strings.Builder
	b.Grow(len(s))
	runeByteStarts = make([]int, 0, len(s)+1)
	for idx, r := range s {
		nr := normalizeUnicodePunct(r)
		runeByteStarts = append(runeByteStarts, idx)
		b.WriteRune(nr)
	}
	runeByteStarts = append(runeByteStarts, len(s))
	return b.String(), runeByteStarts
}

func tryUnicodeNormalizedMatch(content, oldStr string, replaceAll bool) (string, bool) {
	normContent, offsets := unicodeNormWithOffsets(content)
	normOld, _ := unicodeNormWithOffsets(oldStr)
	if normOld == "" || (normContent == content && normOld == oldStr) {
		return "", false
	}

	// Build byte-offset -> rune-index lookup for normContent so we can slice
	// back into the exact original bytes of content.
	normByteToRune := make(map[int]int, len(offsets))
	bytePos := 0
	for ri, r := range normContent {
		normByteToRune[bytePos] = ri
		bytePos += utf8.RuneLen(r)
	}
	normByteToRune[bytePos] = len(offsets) - 1

	var matches []string
	searchFrom := 0
	for {
		rel := strings.Index(normContent[searchFrom:], normOld)
		if rel < 0 {
			break
		}
		startNormByte := searchFrom + rel
		endNormByte := startNormByte + len(normOld)
		startRune, ok1 := normByteToRune[startNormByte]
		endRune, ok2 := normByteToRune[endNormByte]
		if !ok1 || !ok2 || endRune >= len(offsets) {
			return "", false
		}
		origStart := offsets[startRune]
		origEnd := offsets[endRune]
		matches = append(matches, content[origStart:origEnd])
		searchFrom = endNormByte
		if len(normOld) == 0 {
			break
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	if !replaceAll && len(matches) > 1 {
		return "", false
	}
	uniqueMatch := matches[0]
	for _, m := range matches[1:] {
		if m != uniqueMatch {
			return "", false
		}
	}
	if isDisproportionateMatch(oldStr, uniqueMatch) {
		return "", false
	}
	return uniqueMatch, true
}

const (
	editMissHintMaxLines      = 10
	editMissHintMaxLineRunes  = 200
	editMissAlreadyAppliedMin = 20
)

func buildEditMissHint(content, oldStr, newStr string) string {
	if len(strings.TrimSpace(newStr)) >= editMissAlreadyAppliedMin && strings.Contains(strings.ReplaceAll(content, "\r\n", "\n"), newStr) {
		return "Hint: new_string already appears in the file; this edit may already be applied."
	}

	contentLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	oldLines := strings.Split(oldStr, "\n")

	indexByLine := make(map[string][]int, len(contentLines))
	for i, line := range contentLines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		indexByLine[t] = append(indexByLine[t], i)
	}

	votes := make(map[int]int)
	nonEmptyOld := 0
	for j, ol := range oldLines {
		t := strings.TrimSpace(ol)
		if t == "" {
			continue
		}
		nonEmptyOld++
		for _, ci := range indexByLine[t] {
			start := ci - j
			if start >= 0 && start < len(contentLines) {
				votes[start]++
			}
		}
	}
	if nonEmptyOld == 0 || len(votes) == 0 {
		return ""
	}
	bestStart, bestVotes := -1, 0
	for start, count := range votes {
		if count > bestVotes || (count == bestVotes && (bestStart < 0 || start < bestStart)) {
			bestStart = start
			bestVotes = count
		}
	}
	minVotes := max(1, (nonEmptyOld+1)/2)
	if nonEmptyOld >= 2 && minVotes < 2 {
		minVotes = 2
	}
	if bestVotes < minVotes {
		return ""
	}

	endIdx := min(bestStart+min(len(oldLines)+2, editMissHintMaxLines), len(contentLines))
	var b strings.Builder
	b.WriteString("Hint: closest region in file (check whitespace/text carefully):\n")
	for i := bestStart; i < endIdx; i++ {
		line := contentLines[i]
		if utf8.RuneCountInString(line) > editMissHintMaxLineRunes {
			line = string([]rune(line)[:editMissHintMaxLineRunes]) + "…"
		}
		fmt.Fprintf(&b, "%d: %s\n", i+1, line)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func tryTrimmedMatch(content, oldStr string, replaceAll bool) (string, bool) {
	normalize := func(s string) string {
		lines := strings.Split(s, "\n")
		var out []string
		for _, l := range lines {
			out = append(out, strings.TrimSpace(l))
		}
		return strings.Join(out, "\n")
	}

	normOld := normalize(oldStr)
	contentLines := strings.Split(content, "\n")
	oldLines := strings.Split(normOld, "\n")

	if len(oldLines) == 0 || len(contentLines) < len(oldLines) {
		return "", false
	}

	var matches []string
	for i := 0; i <= len(contentLines)-len(oldLines); i++ {
		match := true
		for j := 0; j < len(oldLines); j++ {
			if strings.TrimSpace(contentLines[i+j]) != oldLines[j] {
				match = false
				break
			}
		}
		if match {
			matches = append(matches, strings.Join(contentLines[i:i+len(oldLines)], "\n"))
		}
	}

	if len(matches) == 0 {
		return "", false
	}
	if !replaceAll && len(matches) > 1 {
		return "", false
	}

	uniqueMatch := matches[0]
	for _, m := range matches {
		if m != uniqueMatch {
			return "", false
		}
	}

	if isDisproportionateMatch(oldStr, uniqueMatch) {
		return "", false
	}

	return uniqueMatch, true
}

const (
	// maxWhitespaceMatchBytes and maxWhitespaceMatchFields bound the NFA size
	// compiled by tryWhitespaceNormalizedMatch on large old_string inputs.
	maxWhitespaceMatchBytes  = 32 * 1024
	maxWhitespaceMatchFields = 1024
)

// hostDir returns the parent directory of an absolute workspace path while
// preserving POSIX '/' separators for remote Unix paths even on a Windows client.
func hostDir(p string) string {
	if strings.HasPrefix(p, "/") && !strings.ContainsRune(p, '\\') {
		return path.Dir(p)
	}
	return filepath.Dir(p)
}

func tryWhitespaceNormalizedMatch(content, oldStr string, replaceAll bool) (string, bool) {
	if len(oldStr) > maxWhitespaceMatchBytes {
		return "", false
	}
	fields := strings.Fields(oldStr)
	if len(fields) == 0 || len(fields) > maxWhitespaceMatchFields {
		return "", false
	}

	var parts []string
	for _, f := range fields {
		parts = append(parts, regexp.QuoteMeta(f))
	}
	pattern := strings.Join(parts, `\s+`)
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", false
	}

	matches := re.FindAllString(content, -1)
	if len(matches) == 0 {
		return "", false
	}
	if !replaceAll && len(matches) > 1 {
		return "", false
	}

	uniqueMatch := matches[0]
	for _, m := range matches {
		if m != uniqueMatch {
			return "", false
		}
	}

	if isDisproportionateMatch(oldStr, uniqueMatch) {
		return "", false
	}

	return uniqueMatch, true
}
