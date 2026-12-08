// Package diff computes structured Myers diffs, applies or reverses hunks,
// parses unified git diffs, and renders git-style unified diffs. It is a leaf
// package (stdlib only) shared by internal/snapshot, internal/tools,
// internal/fsservice, and internal/agent without coupling them to each other.
package diff

import (
	"errors"
	"fmt"
	"strings"
)

// DefaultContext is the standard number of unchanged lines shown around each
// hunk in unified diffs.
const DefaultContext = 3

type opKind int

const (
	opEqual opKind = iota
	opDelete
	opInsert
)

type diffOp struct {
	kind opKind
	a    int // index into the "before" lines (opEqual/opDelete)
	b    int // index into the "after" lines (opEqual/opInsert)
}

// Hunks computes structured unified-diff hunks transforming before into after
// with ctx lines of surrounding context (negative ctx defaults to
// DefaultContext). Lines retain their exact '\r' and trailing-newline state so
// ForwardApply and ReverseApply round-trip byte-for-byte. Returns ErrTooLarge
// when the input exceeds MaxDiffLines or MaxDiffEdits.
func Hunks(before, after string, ctx int) ([]Hunk, error) {
	if before == after {
		return nil, nil
	}
	if ctx < 0 {
		ctx = DefaultContext
	}
	a := splitRawLines(before)
	b := splitRawLines(after)
	ops, err := myersOps(a, b)
	if err != nil {
		return nil, err
	}
	return buildHunkList(ops, a, b, ctx), nil
}

// UnifiedDiff renders a git-style unified diff of before -> after for path.
// It returns "" when the two inputs are identical. For inputs exceeding the
// Myers line or edit budget it returns a one-line summary instead of a full
// diff.
func UnifiedDiff(before, after, path string) string {
	if before == after {
		return ""
	}
	header := fmt.Sprintf("--- a/%s\n+++ b/%s\n", path, path)
	hunks, err := Hunks(before, after, DefaultContext)
	if errors.Is(err, ErrTooLarge) {
		a := splitRawLines(before)
		b := splitRawLines(after)
		return header + fmt.Sprintf("@@ diff too large to render (%d -> %d lines) @@\n", len(a), len(b))
	}
	if err != nil || len(hunks) == 0 {
		return ""
	}
	return header + FormatHunks(hunks)
}

// FormatHunks renders a slice of Hunks into git-style unified diff text
// (starting at each `@@ ... @@` header).
func FormatHunks(hunks []Hunk) string {
	var out strings.Builder
	for _, h := range hunks {
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
		for _, l := range h.Lines {
			out.WriteByte(l.Op)
			out.WriteString(l.Text)
			out.WriteByte('\n')
			if l.NoNewline {
				out.WriteString("\\ No newline at end of file\n")
			}
		}
	}
	return out.String()
}

// ChangedLines returns the 1-based line numbers in after that differ from
// before: inserted lines, plus the lines on either side of a deletion, since a
// removal can leave a problem at the seam (a dangling use, an unused import's
// neighbor). Post-write checks use it to tell findings an edit caused from
// ones that were already there. ok is false when the inputs exceed the Myers
// budget, in which case callers should treat every line as changed.
func ChangedLines(before, after string) (lines map[int]bool, ok bool) {
	lines = map[int]bool{}
	if before == after {
		return lines, true
	}
	a := splitRawLines(before)
	b := splitRawLines(after)
	ops, err := myersOps(a, b)
	if err != nil {
		return nil, false
	}
	next := 0 // index in b of the next line after the ops seen so far
	for _, op := range ops {
		switch op.kind {
		case opEqual:
			next = op.b + 1
		case opInsert:
			lines[op.b+1] = true
			next = op.b + 1
		case opDelete:
			if next > 0 {
				lines[next] = true // line before the deletion
			}
			if next < len(b) {
				lines[next+1] = true // line after the deletion
			}
		}
	}
	return lines, true
}

// splitRawLines splits s into raw lines where each element keeps its trailing
// '\n' if present, so strings.Join(splitRawLines(s), "") == s for every s.
func splitRawLines(s string) []string {
	if s == "" {
		return nil
	}
	n := strings.Count(s, "\n") + 1
	lines := make([]string, 0, n)
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func rawToLine(op byte, raw string) Line {
	if strings.HasSuffix(raw, "\n") {
		return Line{Op: op, Text: raw[:len(raw)-1]}
	}
	return Line{Op: op, Text: raw, NoNewline: true}
}

// buildHunkList groups the edit script into unified-diff Hunks with ctx lines
// of surrounding context, tracking exact (aPos, bPos) anchors across every op
// so zero-length old/new ranges anchor accurately at start, middle, or EOF.
func buildHunkList(ops []diffOp, a, b []string, ctx int) []Hunk {
	if len(ops) == 0 {
		return nil
	}
	// Precompute (aPos, bPos) immediately before each op so hunk start anchors
	// are exact even when a hunk consists purely of insertions or deletions.
	aPos := make([]int, len(ops)+1)
	bPos := make([]int, len(ops)+1)
	for idx, op := range ops {
		aPos[idx+1] = aPos[idx]
		bPos[idx+1] = bPos[idx]
		switch op.kind {
		case opEqual:
			aPos[idx+1]++
			bPos[idx+1]++
		case opDelete:
			aPos[idx+1]++
		case opInsert:
			bPos[idx+1]++
		}
	}

	var hunks []Hunk
	i := 0
	for i < len(ops) {
		if ops[i].kind == opEqual {
			i++
			continue
		}
		start := i
		lead := 0
		for start > 0 && ops[start-1].kind == opEqual && lead < ctx {
			start--
			lead++
		}

		end := i
		for end < len(ops) {
			if ops[end].kind != opEqual {
				end++
				continue
			}
			run := 0
			for end+run < len(ops) && ops[end+run].kind == opEqual {
				run++
			}
			hasMore := end+run < len(ops)
			if hasMore && run <= 2*ctx {
				end += run
				continue
			}
			trail := run
			if trail > ctx {
				trail = ctx
			}
			end += trail
			break
		}

		hunks = append(hunks, makeHunk(ops[start:end], aPos[start], bPos[start], a, b))
		i = end
	}
	return hunks
}

func makeHunk(ops []diffOp, aStartIdx, bStartIdx int, a, b []string) Hunk {
	aCount, bCount := 0, 0
	lines := make([]Line, 0, len(ops))
	for _, op := range ops {
		switch op.kind {
		case opEqual:
			lines = append(lines, rawToLine(' ', a[op.a]))
			aCount++
			bCount++
		case opDelete:
			lines = append(lines, rawToLine('-', a[op.a]))
			aCount++
		case opInsert:
			lines = append(lines, rawToLine('+', b[op.b]))
			bCount++
		}
	}
	a1 := aStartIdx + 1
	b1 := bStartIdx + 1
	if aCount == 0 {
		a1 = aStartIdx
	}
	if bCount == 0 {
		b1 = bStartIdx
	}
	return Hunk{
		OldStart: a1,
		OldLines: aCount,
		NewStart: b1,
		NewLines: bCount,
		Lines:    lines,
	}
}
