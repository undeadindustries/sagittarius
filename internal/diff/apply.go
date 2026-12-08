package diff

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ErrHunkMismatch reports that a hunk's context or target lines do not match
// the supplied file content at the expected position, so applying or reversing
// it would silently corrupt the file.
var ErrHunkMismatch = errors.New("hunk does not match file content")

// Line represents a single line inside a unified diff hunk.
type Line struct {
	// Op is ' ' (context), '-' (removed), or '+' (added).
	Op byte `json:"op"`
	// Text holds the line bytes without a trailing '\n' (preserving any '\r').
	Text string `json:"text"`
	// NoNewline is true when this line had no trailing '\n' in its source.
	NoNewline bool `json:"noNewline,omitempty"`
}

// Raw returns the exact byte-faithful line representation including '\n' unless
// NoNewline is set.
func (l Line) Raw() string {
	if l.NoNewline {
		return l.Text
	}
	return l.Text + "\n"
}

// Hunk is one contiguous diff block with surrounding context lines.
type Hunk struct {
	// ID is an optional content-derived stable identifier (populated by
	// ComputeHunkID when serving hunks to review clients).
	ID       string `json:"id,omitempty"`
	OldStart int    `json:"oldStart"`
	OldLines int    `json:"oldLines"`
	NewStart int    `json:"newStart"`
	NewLines int    `json:"newLines"`
	Lines    []Line `json:"lines"`
}

// ComputeHunkID returns a stable 12-hex-character identifier derived from the
// file path, old anchor, and exact old/new hunk lines so stale review actions
// are detected when content shifts.
func ComputeHunkID(rel string, h Hunk) string {
	sum := sha256.New()
	writeField := func(s string) {
		_, _ = sum.Write([]byte(strconv.Itoa(len(s))))
		_, _ = sum.Write([]byte{':'})
		_, _ = sum.Write([]byte(s))
		_, _ = sum.Write([]byte{0})
	}
	writeField(rel)
	writeField(strconv.Itoa(h.OldStart))
	writeField(strconv.Itoa(h.OldLines))
	writeField(strconv.Itoa(h.NewStart))
	writeField(strconv.Itoa(h.NewLines))
	for _, l := range h.Lines {
		var tag [2]byte
		tag[0] = l.Op
		if l.NoNewline {
			tag[1] = 'N'
		} else {
			tag[1] = 'L'
		}
		_, _ = sum.Write(tag[:])
		writeField(l.Text)
	}
	return hex.EncodeToString(sum.Sum(nil))[:12]
}

// ReverseApply reverts the selected hunks (computed from before -> after) out
// of cur, returning the exact reconstructed bytes. Hunks may be a subset of the
// file's full hunk list and need not be sorted, but they must not overlap.
// Returns ErrHunkMismatch if any hunk's context or '+' lines differ from cur.
func ReverseApply(cur string, hunks []Hunk) (string, error) {
	if len(hunks) == 0 {
		return cur, nil
	}
	ordered := append([]Hunk(nil), hunks...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].NewStart != ordered[j].NewStart {
			return ordered[i].NewStart < ordered[j].NewStart
		}
		return ordered[i].OldStart < ordered[j].OldStart
	})

	lines := splitRawLines(cur)
	var out strings.Builder
	out.Grow(len(cur))
	cursor := 0
	lastZeroAnchor := -1

	for _, h := range ordered {
		startIdx := hunkAnchorIndex(h.NewStart, h.NewLines)
		if startIdx < cursor || startIdx > len(lines) {
			return "", fmt.Errorf("%w: hunk anchor %d out of range [%d..%d]", ErrHunkMismatch, startIdx, cursor, len(lines))
		}
		if h.NewLines == 0 {
			if startIdx == lastZeroAnchor {
				return "", fmt.Errorf("%w: overlapping zero-length hunk at anchor %d", ErrHunkMismatch, startIdx)
			}
			lastZeroAnchor = startIdx
		}
		for i := cursor; i < startIdx; i++ {
			out.WriteString(lines[i])
		}
		pos := startIdx
		matched := 0
		for _, l := range h.Lines {
			switch l.Op {
			case ' ':
				if pos >= len(lines) || lines[pos] != l.Raw() {
					return "", fmt.Errorf("%w: context mismatch at line %d", ErrHunkMismatch, pos+1)
				}
				out.WriteString(lines[pos])
				pos++
				matched++
			case '+':
				if pos >= len(lines) || lines[pos] != l.Raw() {
					return "", fmt.Errorf("%w: added-line mismatch at line %d", ErrHunkMismatch, pos+1)
				}
				pos++
				matched++
			case '-':
				out.WriteString(l.Raw())
			default:
				return "", fmt.Errorf("%w: invalid hunk op %q", ErrHunkMismatch, l.Op)
			}
		}
		if matched != h.NewLines {
			return "", fmt.Errorf("%w: hunk new-line count %d != expected %d", ErrHunkMismatch, matched, h.NewLines)
		}
		cursor = pos
	}

	for i := cursor; i < len(lines); i++ {
		out.WriteString(lines[i])
	}
	return out.String(), nil
}

// ForwardApply applies the selected hunks (computed from before -> after) onto
// base, returning the exact reconstructed bytes. Used by Accept to advance a
// file's review baseline by accepted hunks without touching disk. Returns
// ErrHunkMismatch if any hunk's context or '-' lines differ from base.
func ForwardApply(base string, hunks []Hunk) (string, error) {
	if len(hunks) == 0 {
		return base, nil
	}
	ordered := append([]Hunk(nil), hunks...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].OldStart != ordered[j].OldStart {
			return ordered[i].OldStart < ordered[j].OldStart
		}
		return ordered[i].NewStart < ordered[j].NewStart
	})

	lines := splitRawLines(base)
	var out strings.Builder
	out.Grow(len(base))
	cursor := 0
	lastZeroAnchor := -1

	for _, h := range ordered {
		startIdx := hunkAnchorIndex(h.OldStart, h.OldLines)
		if startIdx < cursor || startIdx > len(lines) {
			return "", fmt.Errorf("%w: hunk anchor %d out of range [%d..%d]", ErrHunkMismatch, startIdx, cursor, len(lines))
		}
		if h.OldLines == 0 {
			if startIdx == lastZeroAnchor {
				return "", fmt.Errorf("%w: overlapping zero-length hunk at anchor %d", ErrHunkMismatch, startIdx)
			}
			lastZeroAnchor = startIdx
		}
		for i := cursor; i < startIdx; i++ {
			out.WriteString(lines[i])
		}
		pos := startIdx
		matched := 0
		for _, l := range h.Lines {
			switch l.Op {
			case ' ':
				if pos >= len(lines) || lines[pos] != l.Raw() {
					return "", fmt.Errorf("%w: context mismatch at line %d", ErrHunkMismatch, pos+1)
				}
				out.WriteString(lines[pos])
				pos++
				matched++
			case '-':
				if pos >= len(lines) || lines[pos] != l.Raw() {
					return "", fmt.Errorf("%w: removed-line mismatch at line %d", ErrHunkMismatch, pos+1)
				}
				pos++
				matched++
			case '+':
				out.WriteString(l.Raw())
			default:
				return "", fmt.Errorf("%w: invalid hunk op %q", ErrHunkMismatch, l.Op)
			}
		}
		if matched != h.OldLines {
			return "", fmt.Errorf("%w: hunk old-line count %d != expected %d", ErrHunkMismatch, matched, h.OldLines)
		}
		cursor = pos
	}

	for i := cursor; i < len(lines); i++ {
		out.WriteString(lines[i])
	}
	return out.String(), nil
}

// hunkAnchorIndex converts a unified-diff 1-based anchor (start, count) into a
// 0-based slice index. When count == 0, unified diff encodes start as the line
// immediately before the empty range (0 at start-of-file, k after line k), which
// equals the 0-based insertion index directly.
func hunkAnchorIndex(start, count int) int {
	if count == 0 {
		return start
	}
	return start - 1
}
