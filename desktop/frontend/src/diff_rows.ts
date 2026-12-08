/**
 * Pure, DOM-free row layout, split pairing, intra-line word-diff spans, and
 * virtual scroll window calculations for DiffView.
 */
import type { DiffHunk, DiffLine } from "./types.ts";

export interface WordSpan {
  start: number;
  end: number;
}

export interface ExpandedGapMap {
  /** Keyed by gapId -> array of unchanged context lines loaded via fs/read. */
  [gapId: string]: readonly string[];
}

export type UnifiedDiffRow =
  | {
      kind: "gap";
      gapId: string;
      oldStart: number;
      newStart: number;
      count: number;
    }
  | {
      kind: "hunk";
      hunkIndex: number;
      hunkCount: number;
      hunkId: string;
      header: string;
      oldStart: number;
      oldLines: number;
      newStart: number;
      newLines: number;
      adds: number;
      dels: number;
    }
  | {
      kind: "line";
      op: " " | "-" | "+";
      hunkIndex: number;
      oldLine: number | null;
      newLine: number | null;
      text: string;
      noNewline: boolean;
      wordSpans?: readonly WordSpan[] | undefined;
    };

export interface SplitCell {
  op: " " | "-" | "+" | "empty";
  lineNum: number | null;
  text: string;
  noNewline: boolean;
  wordSpans?: readonly WordSpan[] | undefined;
}

export type SplitDiffRow =
  | {
      kind: "gap";
      gapId: string;
      oldStart: number;
      newStart: number;
      count: number;
    }
  | {
      kind: "hunk";
      hunkIndex: number;
      hunkCount: number;
      hunkId: string;
      header: string;
      oldStart: number;
      oldLines: number;
      newStart: number;
      newLines: number;
      adds: number;
      dels: number;
    }
  | {
      kind: "pair";
      hunkIndex: number;
      left: SplitCell;
      right: SplitCell;
    };

export interface VirtualWindow {
  start: number;
  end: number;
  topPadPx: number;
  bottomPadPx: number;
  totalHeightPx: number;
}

/**
 * Computes a cheap intra-line word/prefix-suffix diff highlight for 1:1
 * replaced line pairs (`-old` immediately followed by `+new`). Keeps runtime
 * O(len) with zero quadratic DP allocations so 5k-hunk diffs stay at 60fps.
 */
export function computeIntraLineHighlight(
  oldText: string,
  newText: string,
): { oldSpans: WordSpan[]; newSpans: WordSpan[] } {
  if (oldText === newText || (oldText.length === 0 && newText.length === 0)) {
    return { oldSpans: [], newSpans: [] };
  }
  const maxPrefix = Math.min(oldText.length, newText.length);
  let prefix = 0;
  while (prefix < maxPrefix && oldText.charCodeAt(prefix) === newText.charCodeAt(prefix)) {
    prefix++;
  }
  let suffix = 0;
  const maxSuffix = maxPrefix - prefix;
  while (
    suffix < maxSuffix &&
    oldText.charCodeAt(oldText.length - 1 - suffix) ===
      newText.charCodeAt(newText.length - 1 - suffix)
  ) {
    suffix++;
  }

  const oldEnd = oldText.length - suffix;
  const newEnd = newText.length - suffix;

  // Skip highlighting if the two lines share almost nothing (pure noise).
  const shared = prefix + suffix;
  const longest = Math.max(oldText.length, newText.length);
  if (longest > 0 && shared / longest < 0.15) {
    return { oldSpans: [], newSpans: [] };
  }

  const oldSpans: WordSpan[] = oldEnd > prefix ? [{ start: prefix, end: oldEnd }] : [];
  const newSpans: WordSpan[] = newEnd > prefix ? [{ start: prefix, end: newEnd }] : [];
  return { oldSpans, newSpans };
}

/** Builds flat virtualizable unified-diff rows from structured hunks. */
export function buildUnifiedRows(
  hunks: readonly DiffHunk[],
  expandedGaps: ExpandedGapMap = {},
): UnifiedDiffRow[] {
  const rows: UnifiedDiffRow[] = [];
  let prevOldEnd = 1;
  let prevNewEnd = 1;

  for (let hi = 0; hi < hunks.length; hi++) {
    const h = hunks[hi];
    if (!h) continue;

    // Emit a gap expander between hunks (or before the first hunk when it does
    // not start at line 1).
    const gapOldStart = prevOldEnd;
    const gapNewStart = prevNewEnd;
    const gapTargetNew = h.newLines === 0 ? h.newStart + 1 : h.newStart;
    const gapCount = gapTargetNew - gapNewStart;
    if (gapCount > 0) {
      const gapId = `gap-${gapNewStart}-${gapCount}`;
      const loaded = expandedGaps[gapId];
      if (loaded) {
        for (let k = 0; k < loaded.length; k++) {
          rows.push({
            kind: "line",
            op: " ",
            hunkIndex: hi,
            oldLine: gapOldStart + k,
            newLine: gapNewStart + k,
            text: loaded[k] ?? "",
            noNewline: false,
          });
        }
      } else {
        rows.push({
          kind: "gap",
          gapId,
          oldStart: gapOldStart,
          newStart: gapNewStart,
          count: gapCount,
        });
      }
    }

    let adds = 0;
    let dels = 0;
    for (const l of h.lines) {
      if (l.op === "+") adds++;
      else if (l.op === "-") dels++;
    }

    rows.push({
      kind: "hunk",
      hunkIndex: hi,
      hunkCount: hunks.length,
      hunkId: h.id ?? `hunk-${hi}`,
      header: `@@ -${h.oldStart},${h.oldLines} +${h.newStart},${h.newLines} @@`,
      oldStart: h.oldStart,
      oldLines: h.oldLines,
      newStart: h.newStart,
      newLines: h.newLines,
      adds,
      dels,
    });

    let oldNum = h.oldLines === 0 ? h.oldStart + 1 : h.oldStart;
    let newNum = h.newLines === 0 ? h.newStart + 1 : h.newStart;

    // Walk lines in runs so 1:1 del/add pairs receive intra-line word highlights.
    let li = 0;
    while (li < h.lines.length) {
      const cur = h.lines[li];
      if (!cur) break;
      if (cur.op === " ") {
        rows.push({
          kind: "line",
          op: " ",
          hunkIndex: hi,
          oldLine: oldNum++,
          newLine: newNum++,
          text: cur.text,
          noNewline: Boolean(cur.noNewline),
        });
        li++;
        continue;
      }

      const delsRun: DiffLine[] = [];
      while (li < h.lines.length && h.lines[li]?.op === "-") {
        const d = h.lines[li];
        if (d) delsRun.push(d);
        li++;
      }
      const addsRun: DiffLine[] = [];
      while (li < h.lines.length && h.lines[li]?.op === "+") {
        const a = h.lines[li];
        if (a) addsRun.push(a);
        li++;
      }

      const pairCount = delsRun.length === addsRun.length ? delsRun.length : 0;
      const oldSpanMap: WordSpan[][] = [];
      const newSpanMap: WordSpan[][] = [];
      for (let p = 0; p < pairCount; p++) {
        const dLine = delsRun[p];
        const aLine = addsRun[p];
        if (dLine && aLine) {
          const hl = computeIntraLineHighlight(dLine.text, aLine.text);
          oldSpanMap.push(hl.oldSpans);
          newSpanMap.push(hl.newSpans);
        }
      }

      for (let dIdx = 0; dIdx < delsRun.length; dIdx++) {
        const dLine = delsRun[dIdx];
        if (!dLine) continue;
        rows.push({
          kind: "line",
          op: "-",
          hunkIndex: hi,
          oldLine: oldNum++,
          newLine: null,
          text: dLine.text,
          noNewline: Boolean(dLine.noNewline),
          wordSpans: oldSpanMap[dIdx],
        });
      }
      for (let aIdx = 0; aIdx < addsRun.length; aIdx++) {
        const aLine = addsRun[aIdx];
        if (!aLine) continue;
        rows.push({
          kind: "line",
          op: "+",
          hunkIndex: hi,
          oldLine: null,
          newLine: newNum++,
          text: aLine.text,
          noNewline: Boolean(aLine.noNewline),
          wordSpans: newSpanMap[aIdx],
        });
      }
    }

    prevOldEnd = oldNum;
    prevNewEnd = newNum;
  }

  return rows;
}

/** Builds flat virtualizable side-by-side split-diff rows from structured hunks. */
export function buildSplitRows(
  hunks: readonly DiffHunk[],
  expandedGaps: ExpandedGapMap = {},
): SplitDiffRow[] {
  const rows: SplitDiffRow[] = [];
  let prevOldEnd = 1;
  let prevNewEnd = 1;

  for (let hi = 0; hi < hunks.length; hi++) {
    const h = hunks[hi];
    if (!h) continue;

    const gapOldStart = prevOldEnd;
    const gapNewStart = prevNewEnd;
    const gapTargetNew = h.newLines === 0 ? h.newStart + 1 : h.newStart;
    const gapCount = gapTargetNew - gapNewStart;
    if (gapCount > 0) {
      const gapId = `gap-${gapNewStart}-${gapCount}`;
      const loaded = expandedGaps[gapId];
      if (loaded) {
        for (let k = 0; k < loaded.length; k++) {
          const text = loaded[k] ?? "";
          rows.push({
            kind: "pair",
            hunkIndex: hi,
            left: { op: " ", lineNum: gapOldStart + k, text, noNewline: false },
            right: { op: " ", lineNum: gapNewStart + k, text, noNewline: false },
          });
        }
      } else {
        rows.push({
          kind: "gap",
          gapId,
          oldStart: gapOldStart,
          newStart: gapNewStart,
          count: gapCount,
        });
      }
    }

    let adds = 0;
    let dels = 0;
    for (const l of h.lines) {
      if (l.op === "+") adds++;
      else if (l.op === "-") dels++;
    }

    rows.push({
      kind: "hunk",
      hunkIndex: hi,
      hunkCount: hunks.length,
      hunkId: h.id ?? `hunk-${hi}`,
      header: `@@ -${h.oldStart},${h.oldLines} +${h.newStart},${h.newLines} @@`,
      oldStart: h.oldStart,
      oldLines: h.oldLines,
      newStart: h.newStart,
      newLines: h.newLines,
      adds,
      dels,
    });

    let oldNum = h.oldLines === 0 ? h.oldStart + 1 : h.oldStart;
    let newNum = h.newLines === 0 ? h.newStart + 1 : h.newStart;

    let li = 0;
    while (li < h.lines.length) {
      const cur = h.lines[li];
      if (!cur) break;
      if (cur.op === " ") {
        rows.push({
          kind: "pair",
          hunkIndex: hi,
          left: {
            op: " ",
            lineNum: oldNum++,
            text: cur.text,
            noNewline: Boolean(cur.noNewline),
          },
          right: {
            op: " ",
            lineNum: newNum++,
            text: cur.text,
            noNewline: Boolean(cur.noNewline),
          },
        });
        li++;
        continue;
      }

      const delsRun: DiffLine[] = [];
      while (li < h.lines.length && h.lines[li]?.op === "-") {
        const d = h.lines[li];
        if (d) delsRun.push(d);
        li++;
      }
      const addsRun: DiffLine[] = [];
      while (li < h.lines.length && h.lines[li]?.op === "+") {
        const a = h.lines[li];
        if (a) addsRun.push(a);
        li++;
      }

      const maxRun = Math.max(delsRun.length, addsRun.length);
      for (let k = 0; k < maxRun; k++) {
        const dLine = delsRun[k];
        const aLine = addsRun[k];
        const hl =
          dLine && aLine ? computeIntraLineHighlight(dLine.text, aLine.text) : null;
        rows.push({
          kind: "pair",
          hunkIndex: hi,
          left: dLine
            ? {
                op: "-",
                lineNum: oldNum++,
                text: dLine.text,
                noNewline: Boolean(dLine.noNewline),
                wordSpans: hl?.oldSpans,
              }
            : { op: "empty", lineNum: null, text: "", noNewline: false },
          right: aLine
            ? {
                op: "+",
                lineNum: newNum++,
                text: aLine.text,
                noNewline: Boolean(aLine.noNewline),
                wordSpans: hl?.newSpans,
              }
            : { op: "empty", lineNum: null, text: "", noNewline: false },
        });
      }
    }

    prevOldEnd = oldNum;
    prevNewEnd = newNum;
  }

  return rows;
}

/** Computes visible row slice and padding heights for fixed-height virtual scrolling. */
export function computeVirtualWindow(
  totalRows: number,
  scrollTop: number,
  viewportHeight: number,
  rowHeight: number,
  overscan = 16,
): VirtualWindow {
  if (totalRows <= 0 || rowHeight <= 0) {
    return { start: 0, end: 0, topPadPx: 0, bottomPadPx: 0, totalHeightPx: 0 };
  }
  const totalHeightPx = totalRows * rowHeight;
  const safeView = Math.max(rowHeight, viewportHeight);
  const maxScroll = Math.max(0, totalHeightPx - safeView);
  const safeScroll = Math.min(Math.max(0, scrollTop), maxScroll);
  const firstVisible = Math.floor(safeScroll / rowHeight);
  const visibleCount = Math.ceil(safeView / rowHeight);
  const end = Math.min(totalRows, firstVisible + visibleCount + overscan);
  const start = Math.min(end, Math.max(0, firstVisible - overscan));
  const topPadPx = start * rowHeight;
  const bottomPadPx = Math.max(0, totalHeightPx - end * rowHeight);
  return { start, end, topPadPx, bottomPadPx, totalHeightPx };
}

export interface DiffGutterMarkerInfo {
  kind: "add" | "mod" | "del";
  hunkId: string;
}

/**
 * Maps pending session diff hunks to 1-based line numbers in the current file
 * for the CodeMirror editor diff gutter. Pure and DOM-free for testing.
 */
export function computeDiffGutterLines(
  hunks: readonly DiffHunk[],
): Map<number, DiffGutterMarkerInfo> {
  const markers = new Map<number, DiffGutterMarkerInfo>();
  for (let hi = 0; hi < hunks.length; hi++) {
    const h = hunks[hi];
    if (!h) continue;
    const hunkId = h.id ?? `hunk-${hi}`;
    let newLine = h.newLines === 0 ? Math.max(1, h.newStart) : h.newStart;
    let li = 0;
    while (li < h.lines.length) {
      const cur = h.lines[li];
      if (!cur) break;
      if (cur.op === " ") {
        newLine++;
        li++;
        continue;
      }
      let delCount = 0;
      while (li < h.lines.length && h.lines[li]?.op === "-") {
        delCount++;
        li++;
      }
      let addCount = 0;
      const addStart = newLine;
      while (li < h.lines.length && h.lines[li]?.op === "+") {
        addCount++;
        newLine++;
        li++;
      }
      if (addCount > 0) {
        const kind: "add" | "mod" = delCount > 0 ? "mod" : "add";
        for (let ln = addStart; ln < addStart + addCount; ln++) {
          markers.set(ln, { kind, hunkId });
        }
      } else if (delCount > 0) {
        const anchor = Math.max(1, newLine);
        if (!markers.has(anchor)) {
          markers.set(anchor, { kind: "del", hunkId });
        }
      }
    }
  }
  return markers;
}
