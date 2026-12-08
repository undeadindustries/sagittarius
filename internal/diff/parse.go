package diff

import (
	"strconv"
	"strings"
)

// ParsedFile is one file entry parsed from unified git diff output.
type ParsedFile struct {
	Path     string `json:"path"`
	OldPath  string `json:"oldPath,omitempty"`
	Status   string `json:"status"` // "added" | "modified" | "deleted" | "renamed"
	Binary   bool   `json:"binary,omitempty"`
	TooLarge bool   `json:"tooLarge,omitempty"`
	Hunks    []Hunk `json:"hunks,omitempty"`
}

const (
	// maxParsedFiles caps the number of file sections ParseUnified will decode
	// from a single diff stream to guard against pathological input.
	maxParsedFiles = 4096
	// maxParsedHunkLines caps total hunk lines per file in ParseUnified.
	maxParsedHunkLines = 100_000
)

// ParseUnified parses multi-file unified diff output (such as `git -c
// core.quotepath=off diff --no-color --no-ext-diff --no-textconv -U3`) into
// structured ParsedFile entries. Inside an active hunk, line counts from the
// `@@ -a,b +c,d @@` header govern boundaries so file content starting with
// `diff --git ` or `@@ ` is never mistaken for a header.
func ParseUnified(input string) []ParsedFile {
	if input == "" {
		return nil
	}
	lines := strings.Split(input, "\n")
	// Drop a single trailing empty element produced by a final newline.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var files []ParsedFile
	var cur *ParsedFile
	flush := func() {
		if cur == nil {
			return
		}
		if cur.Path == "" {
			cur.Path = cur.OldPath
		}
		if cur.Status == "" {
			cur.Status = "modified"
		}
		if cur.Path != "" {
			files = append(files, *cur)
		}
		cur = nil
	}

	i := 0
	for i < len(lines) {
		line := strings.TrimSuffix(lines[i], "\r")

		if strings.HasPrefix(line, "diff --git ") {
			flush()
			if len(files) >= maxParsedFiles {
				break
			}
			cur = &ParsedFile{Status: "modified"}
			if aPath, bPath, ok := parseDiffGitHeader(line); ok {
				cur.OldPath = aPath
				cur.Path = bPath
			}
			i++
			continue
		}

		// Handle standalone unified diffs that start with ---/+++ without a
		// `diff --git` banner.
		if cur == nil && strings.HasPrefix(line, "--- ") {
			if len(files) >= maxParsedFiles {
				break
			}
			cur = &ParsedFile{Status: "modified"}
		}
		if cur == nil {
			i++
			continue
		}

		switch {
		case strings.HasPrefix(line, "new file mode "):
			cur.Status = "added"
			i++
		case strings.HasPrefix(line, "deleted file mode "):
			cur.Status = "deleted"
			i++
		case strings.HasPrefix(line, "rename from "):
			cur.Status = "renamed"
			cur.OldPath = unquoteGitPath(strings.TrimPrefix(line, "rename from "))
			i++
		case strings.HasPrefix(line, "rename to "):
			cur.Status = "renamed"
			cur.Path = unquoteGitPath(strings.TrimPrefix(line, "rename to "))
			i++
		case strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ"):
			cur.Binary = true
			i++
		case line == "GIT binary patch":
			cur.Binary = true
			i++
		case strings.HasPrefix(line, "--- "):
			p := parseHeaderPath(strings.TrimPrefix(line, "--- "), "a/")
			if p == "/dev/null" {
				cur.Status = "added"
			} else if p != "" {
				cur.OldPath = p
				if cur.Path == "" {
					cur.Path = p
				}
			}
			i++
		case strings.HasPrefix(line, "+++ "):
			p := parseHeaderPath(strings.TrimPrefix(line, "+++ "), "b/")
			if p == "/dev/null" {
				cur.Status = "deleted"
				if cur.OldPath != "" {
					cur.Path = cur.OldPath
				}
			} else if p != "" {
				cur.Path = p
			}
			i++
		case strings.HasPrefix(line, "@@ "):
			h, nextIdx, ok := parseHunkBlock(lines, i)
			if !ok {
				i++
				continue
			}
			totalLines := 0
			for _, existing := range cur.Hunks {
				totalLines += len(existing.Lines)
			}
			if totalLines+len(h.Lines) > maxParsedHunkLines {
				cur.TooLarge = true
			} else {
				cur.Hunks = append(cur.Hunks, h)
			}
			i = nextIdx
		default:
			i++
		}
	}
	flush()
	return files
}

func parseHunkBlock(lines []string, start int) (Hunk, int, bool) {
	oldStart, oldLines, newStart, newLines, ok := parseHunkHeader(lines[start])
	if !ok {
		return Hunk{}, start + 1, false
	}
	h := Hunk{
		OldStart: oldStart,
		OldLines: oldLines,
		NewStart: newStart,
		NewLines: newLines,
	}
	oldRem := oldLines
	newRem := newLines
	i := start + 1
	for i < len(lines) {
		line := lines[i]
		if strings.HasPrefix(line, `\ `) {
			if len(h.Lines) > 0 {
				h.Lines[len(h.Lines)-1].NoNewline = true
			}
			i++
			continue
		}
		if oldRem == 0 && newRem == 0 {
			break
		}
		if line == "" {
			// Some tools strip the leading space from empty context lines.
			if oldRem > 0 && newRem > 0 {
				h.Lines = append(h.Lines, Line{Op: ' ', Text: ""})
				oldRem--
				newRem--
				i++
				continue
			}
			break
		}
		switch line[0] {
		case ' ':
			if oldRem == 0 || newRem == 0 {
				return h, i, true
			}
			h.Lines = append(h.Lines, Line{Op: ' ', Text: line[1:]})
			oldRem--
			newRem--
			i++
		case '-':
			if oldRem == 0 {
				return h, i, true
			}
			h.Lines = append(h.Lines, Line{Op: '-', Text: line[1:]})
			oldRem--
			i++
		case '+':
			if newRem == 0 {
				return h, i, true
			}
			h.Lines = append(h.Lines, Line{Op: '+', Text: line[1:]})
			newRem--
			i++
		default:
			return h, i, true
		}
	}
	// Handle a trailing "\ No newline at end of file" immediately after the
	// final line of the hunk.
	if i < len(lines) && strings.HasPrefix(lines[i], `\ `) && len(h.Lines) > 0 {
		h.Lines[len(h.Lines)-1].NoNewline = true
		i++
	}
	return h, i, true
}

func parseHunkHeader(line string) (oldStart, oldLines, newStart, newLines int, ok bool) {
	if !strings.HasPrefix(line, "@@ -") {
		return 0, 0, 0, 0, false
	}
	rest := strings.TrimPrefix(line, "@@ -")
	end := strings.Index(rest, " @@")
	if end < 0 {
		return 0, 0, 0, 0, false
	}
	rangeSpec := rest[:end]
	oldSpec, newSpec, found := strings.Cut(rangeSpec, " +")
	if !found {
		return 0, 0, 0, 0, false
	}
	var ok1, ok2 bool
	oldStart, oldLines, ok1 = parseRangeSpec(oldSpec)
	newStart, newLines, ok2 = parseRangeSpec(newSpec)
	if !ok1 || !ok2 {
		return 0, 0, 0, 0, false
	}
	return oldStart, oldLines, newStart, newLines, true
}

func parseRangeSpec(spec string) (start, count int, ok bool) {
	sPart, cPart, hasComma := strings.Cut(spec, ",")
	start, err := strconv.Atoi(sPart)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if !hasComma {
		return start, 1, true
	}
	count, err = strconv.Atoi(cPart)
	if err != nil || count < 0 {
		return 0, 0, false
	}
	return start, count, true
}

func parseHeaderPath(raw, prefix string) string {
	// Strip optional timestamp tab suffix ("path\t2026-01-01 ...") or bare
	// trailing tab emitted by git for paths with spaces/control chars.
	if idx := strings.IndexByte(raw, '\t'); idx >= 0 {
		raw = raw[:idx]
	}
	if raw == "/dev/null" {
		return "/dev/null"
	}
	p := unquoteGitPath(raw)
	return strings.TrimPrefix(p, prefix)
}

func parseDiffGitHeader(line string) (aPath, bPath string, ok bool) {
	rest := strings.TrimPrefix(line, "diff --git ")
	if strings.HasPrefix(rest, `"`) {
		aRaw, rem, ok := splitQuotedToken(rest)
		if !ok {
			return "", "", false
		}
		bRaw := strings.TrimSpace(rem)
		return strings.TrimPrefix(unquoteGitPath(aRaw), "a/"),
			strings.TrimPrefix(unquoteGitPath(bRaw), "b/"), true
	}
	if !strings.HasPrefix(rest, "a/") {
		return "", "", false
	}
	// When paths are unquoted and unchanged (no rename), `a/<p> b/<p>` splits
	// cleanly in half; otherwise fall back to the first ` b/` separator (and
	// subsequent `---`/`+++`/`rename` headers override with exact paths).
	body := rest[2:]
	if len(body) >= 3 && (len(body)-3)%2 == 0 {
		mid := (len(body) - 3) / 2
		if body[mid:mid+3] == " b/" && body[:mid] == body[mid+3:] {
			p := body[:mid]
			return p, p, true
		}
	}
	aPart, bPart, found := strings.Cut(body, " b/")
	if !found {
		return "", "", false
	}
	return aPart, bPart, true
}

func splitQuotedToken(s string) (tok, rest string, ok bool) {
	if len(s) < 2 || s[0] != '"' {
		return "", "", false
	}
	escaped := false
	for i := 1; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			return s[:i+1], s[i+1:], true
		}
	}
	return "", "", false
}

func unquoteGitPath(s string) string {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return s
	}
	var out strings.Builder
	out.Grow(len(s) - 2)
	for i := 1; i < len(s)-1; i++ {
		if s[i] != '\\' || i+1 >= len(s)-1 {
			out.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case '\\', '"':
			out.WriteByte(s[i])
		case '0', '1', '2', '3', '4', '5', '6', '7':
			if i+2 < len(s)-1 {
				val, err := strconv.ParseUint(s[i:i+3], 8, 8)
				if err == nil {
					out.WriteByte(byte(val))
					i += 2
					continue
				}
			}
			out.WriteByte(s[i])
		default:
			out.WriteByte(s[i])
		}
	}
	return out.String()
}
