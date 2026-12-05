/**
 * Pure block anchoring, re-anchoring, and payload validation for inline plan
 * review comments. Mirrors the caps enforced on the Go daemon in
 * internal/planflow.
 */
import type { MarkdownBlock } from "./markdown.ts";
import type { PlanComment } from "./types.ts";

export const MAX_COMMENTS = 50;
export const MAX_COMMENT_RUNES = 4000;
export const MAX_QUOTE_RUNES = 300;
export const MAX_HEADING_TRAIL_RUNES = 240;

export interface PlanAnchor {
  blockKey: string;
  ordinal: number;
  headingTrail: string;
  quote: string;
  fullText: string;
  blockIndex: number;
  listItemIndex?: number | undefined;
}

export interface DraftComment {
  id: string;
  anchor: {
    blockKey: string;
    ordinal: number;
    headingTrail: string;
    quote: string;
  };
  body: string;
  outdated: boolean;
}

function truncateRunes(s: string, maxRunes: number): string {
  const chars = Array.from(s);
  if (chars.length <= maxRunes) return s;
  return chars.slice(0, maxRunes).join("").trimEnd();
}

function normalizeWhitespace(s: string): string {
  return s.replace(/\s+/g, " ").trim();
}

/** Deterministic 32-bit FNV-1a hex hash used for stable block keys across reloads. */
export function hashText(input: string): string {
  let h = 0x811c9dc5;
  for (let i = 0; i < input.length; i++) {
    h ^= input.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h.toString(16).padStart(8, "0");
}

function makeBlockKey(kind: string, text: string): string {
  return `${kind}:${hashText(normalizeWhitespace(text))}`;
}

function blockPlainText(block: MarkdownBlock): string {
  switch (block.kind) {
    case "heading":
      return block.text;
    case "paragraph":
      return block.text;
    case "blockquote":
      return block.lines.join("\n");
    case "code":
      return block.code;
    case "table": {
      const rows = [block.headers.join(" | "), ...block.rows.map((r) => r.join(" | "))];
      return rows.join("\n");
    }
    case "list":
      return block.items.join("\n");
    case "hr":
      return "";
  }
}

/**
 * Extracts every comment-anchorable unit from parsed Markdown blocks, giving
 * headings, paragraphs, code blocks, tables, blockquotes, and each individual
 * list item its own stable key, ordinal, and heading breadcrumb trail.
 */
export function anchorsFor(blocks: readonly MarkdownBlock[]): PlanAnchor[] {
  const anchors: PlanAnchor[] = [];
  const headingStack: Array<{ level: number; text: string }> = [];
  let ordinal = 0;

  const currentTrail = (): string =>
    truncateRunes(
      headingStack.map((h) => normalizeWhitespace(h.text)).join(" › "),
      MAX_HEADING_TRAIL_RUNES,
    );

  for (let blockIndex = 0; blockIndex < blocks.length; blockIndex++) {
    const block = blocks[blockIndex];
    if (!block || block.kind === "hr") continue;

    if (block.kind === "heading") {
      while (headingStack.length > 0) {
        const top = headingStack[headingStack.length - 1];
        if (!top || top.level < block.level) break;
        headingStack.pop();
      }
      headingStack.push({ level: block.level, text: block.text });
      const text = block.text.trim();
      anchors.push({
        blockKey: makeBlockKey("heading", text),
        ordinal: ordinal++,
        headingTrail: currentTrail(),
        quote: truncateRunes(normalizeWhitespace(text), MAX_QUOTE_RUNES),
        fullText: text,
        blockIndex,
      });
      continue;
    }

    if (block.kind === "list") {
      const trail = currentTrail();
      for (let itemIndex = 0; itemIndex < block.items.length; itemIndex++) {
        const itemText = (block.items[itemIndex] ?? "").trim();
        anchors.push({
          blockKey: makeBlockKey("list-item", itemText),
          ordinal: ordinal++,
          headingTrail: trail,
          quote: truncateRunes(normalizeWhitespace(itemText), MAX_QUOTE_RUNES),
          fullText: itemText,
          blockIndex,
          listItemIndex: itemIndex,
        });
      }
      continue;
    }

    const fullText = blockPlainText(block).trim();
    anchors.push({
      blockKey: makeBlockKey(block.kind, fullText),
      ordinal: ordinal++,
      headingTrail: currentTrail(),
      quote: truncateRunes(normalizeWhitespace(fullText), MAX_QUOTE_RUNES),
      fullText,
      blockIndex,
    });
  }

  return anchors;
}

/**
 * Picks the comment quote from the user's text selection inside a block when
 * present, falling back to the block text, capped at MAX_QUOTE_RUNES.
 */
export function selectionQuote(blockText: string, selected: string): string {
  const sel = selected.replace(/\r\n/g, "\n").trim();
  const raw = sel !== "" ? sel : blockText.replace(/\r\n/g, "\n").trim();
  return truncateRunes(raw, MAX_QUOTE_RUNES);
}

/**
 * Re-anchors existing draft comments against a newly loaded plan document.
 * Matches exact blockKey first (nearest ordinal on ties), then substring match
 * of the quote in a block's full text; unmatched comments are marked outdated
 * rather than dropped.
 */
export function reanchor(
  drafts: readonly DraftComment[],
  anchors: readonly PlanAnchor[],
): DraftComment[] {
  return drafts.map((draft) => {
    const exactMatches = anchors.filter((a) => a.blockKey === draft.anchor.blockKey);
    let matched: PlanAnchor | undefined;
    if (exactMatches.length > 0) {
      matched = exactMatches.reduce((best, cand) =>
        Math.abs(cand.ordinal - draft.anchor.ordinal) <
        Math.abs(best.ordinal - draft.anchor.ordinal)
          ? cand
          : best,
      );
    } else {
      const q = normalizeWhitespace(draft.anchor.quote);
      if (q.length > 0) {
        const subMatches = anchors.filter((a) =>
          normalizeWhitespace(a.fullText).includes(q),
        );
        if (subMatches.length > 0) {
          matched = subMatches.reduce((best, cand) =>
            Math.abs(cand.ordinal - draft.anchor.ordinal) <
            Math.abs(best.ordinal - draft.anchor.ordinal)
              ? cand
              : best,
          );
        }
      }
    }

    if (!matched) {
      return {
        ...draft,
        anchor: { ...draft.anchor },
        outdated: true,
      };
    }

    return {
      ...draft,
      anchor: {
        blockKey: matched.blockKey,
        ordinal: matched.ordinal,
        headingTrail: matched.headingTrail,
        quote: draft.anchor.quote || matched.quote,
      },
      outdated: false,
    };
  });
}

/**
 * Converts draft comments into the wire payload ordered by document position
 * (with outdated comments last), applying the same caps enforced by the daemon.
 */
export function toPayload(drafts: readonly DraftComment[]): PlanComment[] {
  const ordered = [...drafts]
    .filter((d) => d.body.trim() !== "")
    .sort((a, b) => {
      if (a.outdated !== b.outdated) return a.outdated ? 1 : -1;
      return a.anchor.ordinal - b.anchor.ordinal;
    })
    .slice(0, MAX_COMMENTS);

  return ordered.map((d) => {
    const out: PlanComment = {
      body: truncateRunes(d.body.replace(/\r\n/g, "\n").trim(), MAX_COMMENT_RUNES),
    };
    const trail = truncateRunes(
      normalizeWhitespace(d.anchor.headingTrail),
      MAX_HEADING_TRAIL_RUNES,
    );
    if (trail) out.headingTrail = trail;
    const quote = truncateRunes(
      d.anchor.quote.replace(/\r\n/g, "\n").trim(),
      MAX_QUOTE_RUNES,
    );
    if (quote) out.quote = quote;
    if (d.outdated) out.outdated = true;
    return out;
  });
}
