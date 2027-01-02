// Pure, DOM-free document model for Antigravity-style inline slash command and
// skill chips inside the CodeMirror 6 Desktop composer. Zero DOM or CodeMirror
// imports so node --test exercises every transaction, serialization, and edge
// case deterministically.

import {
  addComposerChip,
  buildChipSubmission,
  decodeComposerDraftText,
  escapeAtMentionToken,
  parseDraftChip,
  spliceSlashTrigger,
  splitChipSlots,
  type ChipSubmission,
  type ComposerSlashChip,
  type SlashTrigger,
} from "./slash_chips_model.ts";

/** One committed inline chip span inside a composer document (`[from, to)`). */
export interface InlineChipSpan {
  from: number;
  to: number;
  chip: ComposerSlashChip;
}

/** Serializable snapshot of a session's inline composer contents. */
export interface InlineComposerSnapshot {
  text: string;
  spans: InlineChipSpan[];
}

/** Minimal character-range edit matching CodeMirror 6's `ChangeSpec` shape. */
export interface TextChange {
  from: number;
  to: number;
  insert: string;
}

/** Result of planning an inline chip insertion or removal transaction. */
export interface InlineChipPlan {
  changes: TextChange[];
  nextText: string;
  nextSpans: InlineChipSpan[];
  nextCursor: number;
}

const DRAFT_CHIPS_ANY_PREFIX = "\x1esag-chips-";
const DRAFT_CHIPS_V2_PREFIX = "\x1esag-chips-v2:";

/**
 * Returns the canonical plain-text token stored inside the CodeMirror document
 * under an inline chip widget, so copy/paste produces readable syntax.
 */
export function chipDocToken(chip: ComposerSlashChip): string {
  if (chip.kind === "skill") {
    return `@skill:${escapeAtMentionToken(chip.op)}`;
  }
  return `/${chip.op}`;
}

/**
 * Normalizes and validates chip spans against `docText`: sorted ascending,
 * non-overlapping, in bounds, and matching `chipDocToken(span.chip)`.
 */
export function normalizeInlineChipSpans(
  docText: string,
  spans: readonly InlineChipSpan[],
): InlineChipSpan[] {
  const sorted = [...spans].sort((a, b) => a.from - b.from || a.to - b.to);
  const out: InlineChipSpan[] = [];
  let lastEnd = 0;
  for (const s of sorted) {
    if (
      !Number.isInteger(s.from) ||
      !Number.isInteger(s.to) ||
      s.from < lastEnd ||
      s.to <= s.from ||
      s.to > docText.length
    ) {
      continue;
    }
    if (docText.slice(s.from, s.to) !== chipDocToken(s.chip)) {
      continue;
    }
    out.push({ from: s.from, to: s.to, chip: s.chip });
    lastEnd = s.to;
  }
  return out;
}

/**
 * Replaces every committed chip span with spaces of the exact same length so
 * `extractSlashTrigger` and `@mention` detection preserve 1:1 character
 * offsets outside chips without scanning backward into committed chip tokens.
 */
export function maskChipRanges(
  docText: string,
  spans: readonly InlineChipSpan[],
): string {
  if (spans.length === 0) return docText;
  const normalized = normalizeInlineChipSpans(docText, spans);
  if (normalized.length === 0) return docText;
  let out = "";
  let pos = 0;
  for (const s of normalized) {
    out += docText.slice(pos, s.from);
    out += " ".repeat(s.to - s.from);
    pos = s.to;
  }
  out += docText.slice(pos);
  return out;
}

/**
 * Reports whether the document has at least one chip and only whitespace
 * outside its committed chip spans (drives the trailing contextual hint).
 */
export function hasOnlyChipsAndWhitespace(
  docText: string,
  spans: readonly InlineChipSpan[],
): boolean {
  const normalized = normalizeInlineChipSpans(docText, spans);
  if (normalized.length === 0) return false;
  return maskChipRanges(docText, normalized).trim() === "";
}

/** Reports whether the document contains any non-whitespace prose outside chips. */
export function hasNonChipText(
  docText: string,
  spans: readonly InlineChipSpan[],
): boolean {
  return maskChipRanges(docText, spans).trim() !== "";
}

function isHorizontalSpace(ch: string | undefined): boolean {
  return ch === " " || ch === "\t";
}

/**
 * Expands a removed chip span `[from, to)` by at most one redundant horizontal
 * space without crossing `[minBound, maxBound]` or eating newlines.
 */
function expandRemovalRange(
  docText: string,
  from: number,
  to: number,
  minBound = 0,
  maxBound = docText.length,
): { from: number; to: number } {
  const prevCh = from > minBound ? docText[from - 1] : undefined;
  const nextCh = to < maxBound ? docText[to] : undefined;
  const atLineStart = from === minBound || prevCh === "\n";
  const atLineEnd = to === maxBound || nextCh === "\n";

  if (atLineStart && isHorizontalSpace(nextCh)) {
    return { from, to: to + 1 };
  }
  if (isHorizontalSpace(prevCh) && isHorizontalSpace(nextCh)) {
    return { from, to: to + 1 };
  }
  if (isHorizontalSpace(prevCh) && atLineEnd) {
    return { from: from - 1, to };
  }
  return { from, to };
}

interface InternalEdit {
  from: number;
  to: number;
  insert: string;
  insertedChip?: {
    chip: ComposerSlashChip;
    leadLen: number;
    tokenLen: number;
    cursorDeltaAfterInsert: number;
  };
}

/**
 * Applies a sorted, non-overlapping list of edits to `docText`, remapping all
 * surviving `keptSpans` and inserting any newly created chip span cleanly.
 */
function applyPlannedEdits(
  docText: string,
  keptSpans: readonly InlineChipSpan[],
  edits: readonly InternalEdit[],
  fallbackCursor: number,
): InlineChipPlan {
  const sortedEdits = [...edits].sort((a, b) => a.from - b.from || a.to - b.to);
  const changes: TextChange[] = sortedEdits.map((e) => ({
    from: e.from,
    to: e.to,
    insert: e.insert,
  }));

  let nextText = "";
  let srcPos = 0;
  let dstPos = 0;
  const nextSpans: InlineChipSpan[] = [];
  let nextCursor = fallbackCursor;
  let cursorAssigned = false;

  const mapOffset = (offset: number): number => {
    let delta = 0;
    for (const e of sortedEdits) {
      if (e.to <= offset) {
        delta += e.insert.length - (e.to - e.from);
      } else if (e.from < offset) {
        return e.from + delta + e.insert.length;
      } else {
        break;
      }
    }
    return offset + delta;
  };

  for (const s of keptSpans) {
    const mappedFrom = mapOffset(s.from);
    const mappedTo = mapOffset(s.to);
    if (mappedTo > mappedFrom) {
      nextSpans.push({ from: mappedFrom, to: mappedTo, chip: s.chip });
    }
  }

  for (const e of sortedEdits) {
    const untouched = docText.slice(srcPos, e.from);
    nextText += untouched;
    dstPos += untouched.length;

    const editDstStart = dstPos;
    nextText += e.insert;
    dstPos += e.insert.length;
    srcPos = e.to;

    if (e.insertedChip) {
      const chipFrom = editDstStart + e.insertedChip.leadLen;
      const chipTo = chipFrom + e.insertedChip.tokenLen;
      nextSpans.push({ from: chipFrom, to: chipTo, chip: e.insertedChip.chip });
      nextCursor = editDstStart + e.insert.length + e.insertedChip.cursorDeltaAfterInsert;
      cursorAssigned = true;
    }
  }
  nextText += docText.slice(srcPos);

  if (!cursorAssigned) {
    nextCursor = Math.max(0, Math.min(nextText.length, mapOffset(fallbackCursor)));
  } else {
    nextCursor = Math.max(0, Math.min(nextText.length, nextCursor));
  }

  nextSpans.sort((a, b) => a.from - b.from || a.to - b.to);
  return { changes, nextText, nextSpans, nextCursor };
}

/**
 * Plans an atomic CodeMirror transaction that inserts `nextChip` inline at
 * `[trigger.start, trigger.end)`, enforcing the 3-slot compatibility matrix
 * (`[Mode?, Workflow?, ...Skills]`) by evicting incompatible command chips or
 * deduplicating existing skill chips in the same transaction.
 */
export function planInlineChipInsert(
  docText: string,
  spans: readonly InlineChipSpan[],
  trigger: Pick<SlashTrigger, "start" | "end">,
  nextChip: ComposerSlashChip,
): InlineChipPlan {
  const normalized = normalizeInlineChipSpans(docText, spans);
  const start = Math.max(0, Math.min(trigger.start, docText.length));
  const end = Math.max(start, Math.min(trigger.end, docText.length));

  // Duplicate skill chip: remove only the typed `/query` trigger without
  // adding a duplicate chip.
  if (
    nextChip.kind === "skill" &&
    normalized.some(
      (s) => s.chip.kind === "skill" && s.chip.op.toLowerCase() === nextChip.op.toLowerCase(),
    )
  ) {
    const spliced = spliceSlashTrigger(docText, { start, end });
    // Compute exact deletion span matching spliceSlashTrigger.
    const prefix = docText.slice(0, start);
    const suffix = docText.slice(end);
    let delTo = end;
    if (
      prefix === "" ||
      isHorizontalSpace(prefix[prefix.length - 1]) ||
      prefix.endsWith("\n")
    ) {
      let extra = 0;
      while (extra < suffix.length && isHorizontalSpace(suffix[extra])) {
        extra++;
      }
      delTo = end + extra;
    }
    const edit: InternalEdit = { from: start, to: delTo, insert: "" };
    const plan = applyPlannedEdits(docText, normalized, [edit], spliced.cursor);
    return { ...plan, nextCursor: spliced.cursor };
  }

  const survivingChips = addComposerChip(
    normalized.map((s) => s.chip),
    nextChip,
  );
  const survivingIds = new Set(survivingChips.map((c) => c.id));

  const keptSpans: InlineChipSpan[] = [];
  const evictedSpans: InlineChipSpan[] = [];
  for (const s of normalized) {
    // Also evict any existing chip with the same id (e.g. re-selecting a mode).
    if (s.chip.id === nextChip.id || !survivingIds.has(s.chip.id)) {
      evictedSpans.push(s);
    } else {
      keptSpans.push(s);
    }
  }

  const edits: InternalEdit[] = [];
  // Build eviction edits bounded so they never overlap each other or `[start, end)`.
  let prevEditEnd = 0;
  for (let i = 0; i < evictedSpans.length; i++) {
    const ev = evictedSpans[i];
    if (!ev) continue;
    const nextEv = evictedSpans[i + 1];
    let maxBound = docText.length;
    if (ev.to <= start && start < maxBound) {
      maxBound = start;
    }
    if (nextEv && nextEv.from < maxBound) {
      maxBound = nextEv.from;
    }
    const minBound = ev.from >= end ? Math.max(prevEditEnd, end) : prevEditEnd;
    const range = expandRemovalRange(docText, ev.from, ev.to, minBound, maxBound);
    edits.push({ from: range.from, to: range.to, insert: "" });
    prevEditEnd = range.to;
  }

  // Determine spacing around the inserted chip token.
  const prevChar = start > 0 ? docText[start - 1] : undefined;
  const evictedImmediatelyBefore = edits.some((e) => e.to === start);
  const effectivePrevChar = evictedImmediatelyBefore
    ? (() => {
        const match = edits.find((e) => e.to === start);
        return match && match.from > 0 ? docText[match.from - 1] : undefined;
      })()
    : prevChar;
  const needLeadSpace =
    effectivePrevChar !== undefined && !/\s/.test(effectivePrevChar);

  const nextChar = end < docText.length ? docText[end] : undefined;
  const hasTrailingSpace = isHorizontalSpace(nextChar);
  const needTrailSpace = !hasTrailingSpace && nextChar !== "\n";

  const token = chipDocToken(nextChip);
  const lead = needLeadSpace ? " " : "";
  const trail = needTrailSpace ? " " : "";

  edits.push({
    from: start,
    to: end,
    insert: `${lead}${token}${trail}`,
    insertedChip: {
      chip: nextChip,
      leadLen: lead.length,
      tokenLen: token.length,
      // When a space already existed right after `end`, land right after it.
      cursorDeltaAfterInsert: hasTrailingSpace ? 1 : 0,
    },
  });

  return applyPlannedEdits(docText, keptSpans, edits, start);
}

/**
 * Programmatically inserts a chip at offset 0 (e.g. clicking the Team Member
 * banner's "Ask /btw" action button).
 */
export function planProgrammaticChipInsert(
  docText: string,
  spans: readonly InlineChipSpan[],
  nextChip: ComposerSlashChip,
): InlineChipPlan {
  const normalized = normalizeInlineChipSpans(docText, spans);
  if (normalized.some((s) => s.chip.id === nextChip.id)) {
    return {
      changes: [],
      nextText: docText,
      nextSpans: normalized,
      nextCursor: docText.length,
    };
  }
  return planInlineChipInsert(docText, normalized, { start: 0, end: 0 }, nextChip);
}

/**
 * Plans an atomic transaction removing a single committed chip by id (e.g.
 * clicking the chip's `×` button) while collapsing redundant horizontal space.
 */
export function planInlineChipRemoval(
  docText: string,
  spans: readonly InlineChipSpan[],
  chipId: string,
): InlineChipPlan | null {
  const normalized = normalizeInlineChipSpans(docText, spans);
  const idx = normalized.findIndex((s) => s.chip.id === chipId);
  if (idx < 0) return null;
  const target = normalized[idx];
  if (!target) return null;

  const kept = normalized.filter((_, i) => i !== idx);
  const range = expandRemovalRange(docText, target.from, target.to, 0, docText.length);
  const edit: InternalEdit = { from: range.from, to: range.to, insert: "" };
  return applyPlannedEdits(docText, kept, [edit], range.from);
}

/**
 * Removes `spansToStrip` from `docText` and collapses duplicate horizontal
 * whitespace left behind without modifying newlines.
 */
function stripSpansFromText(
  docText: string,
  spansToStrip: readonly InlineChipSpan[],
): string {
  if (spansToStrip.length === 0) return docText.trim();
  const sorted = [...spansToStrip].sort((a, b) => a.from - b.from || a.to - b.to);
  let text = docText;
  // Walk backward so earlier indices stay valid.
  for (let i = sorted.length - 1; i >= 0; i--) {
    const s = sorted[i];
    if (!s) continue;
    const range = expandRemovalRange(text, s.from, s.to, 0, text.length);
    text = text.slice(0, range.from) + text.slice(range.to);
  }
  return text.trim();
}

/**
 * Computes the submission payload for an inline-chip composer document:
 * - Command chips (`mode`, `workflow`) are stripped from prose and control
 *   routing (`modeTarget`, `slash_op`, `bang`).
 * - For plain prompts, `mode_and_prompt`, and `/btw`, skill chips remain inline
 *   in place as `@skill:<escaped-name>` so mid-sentence references read
 *   naturally and expand via `internal/atmention`.
 * - For `/goal`, `/grill`, `/proceed`, and other workflow ops, skill chips are
 *   hoisted into the leading `@skill:` prefix via `buildChipSubmission` so
 *   backend flag/path parsing (`internal/slash/{goal,grill,proceed}.go`) works
 *   identically to separate-chip submission.
 */
export function extractInlineSubmission(
  docText: string,
  spans: readonly InlineChipSpan[],
  hasAttachments: boolean,
): ChipSubmission {
  const normalized = normalizeInlineChipSpans(docText, spans);
  if (normalized.length === 0) {
    const trimmed = docText.trim();
    if (!trimmed && !hasAttachments) return { kind: "empty" };
    return { kind: "prompt", text: trimmed };
  }

  const chips = normalized.map((s) => s.chip);
  const { mode, workflow } = splitChipSlots(chips);
  const commandSpans = normalized.filter((s) => s.chip.kind === "command");

  if (workflow) {
    if (workflow.op === "btw" && !workflow.isBang) {
      const proseWithInlineSkills = stripSpansFromText(docText, commandSpans);
      return { kind: "slash_op", op: "btw", args: proseWithInlineSkills };
    }
    const proseWithoutChips = stripSpansFromText(docText, normalized);
    return buildChipSubmission(chips, proseWithoutChips, hasAttachments);
  }

  const proseWithInlineSkills = stripSpansFromText(docText, commandSpans);
  if (mode?.modeTarget) {
    if (!proseWithInlineSkills && !hasAttachments) {
      return { kind: "mode_only", modeTarget: mode.modeTarget };
    }
    return {
      kind: "mode_and_prompt",
      modeTarget: mode.modeTarget,
      text: proseWithInlineSkills,
    };
  }

  if (!proseWithInlineSkills && !hasAttachments) {
    return { kind: "empty" };
  }
  return { kind: "prompt", text: proseWithInlineSkills };
}

/**
 * Converts legacy separate `{ text, chips }` state (e.g. `sag-chips-v1:` drafts
 * or RunAs resume snapshots) into an inline document by prepending chips at
 * offset 0 separated by single spaces.
 */
export function upgradeLegacyChipsToInline(
  text: string,
  chips: readonly ComposerSlashChip[],
): InlineComposerSnapshot {
  if (chips.length === 0) {
    return { text, spans: [] };
  }
  let out = "";
  const spans: InlineChipSpan[] = [];
  for (const chip of chips) {
    if (out.length > 0) {
      out += " ";
    }
    const from = out.length;
    const tok = chipDocToken(chip);
    out += tok;
    spans.push({ from, to: out.length, chip });
  }
  if (text.length > 0) {
    if (!/^\s/.test(text)) {
      out += " ";
    }
    out += text;
  } else {
    out += " ";
  }
  return { text: out, spans };
}

/**
 * Serializes inline composer text and chip spans into `ComposerDraftRecord.text`.
 * Plain text with no chips passes through unchanged for backward compatibility.
 */
export function encodeInlineComposerDraft(
  docText: string,
  spans: readonly InlineChipSpan[],
): string {
  const normalized = normalizeInlineChipSpans(docText, spans);
  if (normalized.length === 0 && !docText.startsWith(DRAFT_CHIPS_ANY_PREFIX)) {
    return docText;
  }
  return `${DRAFT_CHIPS_V2_PREFIX}${JSON.stringify({ text: docText, spans: normalized })}`;
}

/**
 * Restores inline composer text and chip spans from `ComposerDraftRecord.text`.
 * Supports plain text, legacy `sag-chips-v1:`, and inline `sag-chips-v2:`.
 */
export function decodeInlineComposerDraft(raw: string): InlineComposerSnapshot {
  if (raw.startsWith(DRAFT_CHIPS_V2_PREFIX)) {
    try {
      const parsed: unknown = JSON.parse(raw.slice(DRAFT_CHIPS_V2_PREFIX.length));
      if (parsed && typeof parsed === "object") {
        const obj = parsed as Record<string, unknown>;
        if (typeof obj.text === "string" && Array.isArray(obj.spans)) {
          const parsedSpans: InlineChipSpan[] = [];
          for (const entry of obj.spans) {
            if (!entry || typeof entry !== "object") continue;
            const rec = entry as Record<string, unknown>;
            if (typeof rec.from !== "number" || typeof rec.to !== "number") continue;
            const chip = parseDraftChip(rec.chip);
            if (!chip) continue;
            parsedSpans.push({ from: rec.from, to: rec.to, chip });
          }
          return {
            text: obj.text,
            spans: normalizeInlineChipSpans(obj.text, parsedSpans),
          };
        }
      }
    } catch {
      return { text: raw, spans: [] };
    }
    return { text: raw, spans: [] };
  }

  const v1 = decodeComposerDraftText(raw);
  return upgradeLegacyChipsToInline(v1.text, v1.chips);
}
