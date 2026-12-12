// Pure, DOM-free state and formatting helpers for Desktop Side Question (/btw)
// tabs. Kept free of DOM imports so Node unit tests exercise every rule directly.

import { formatToolDisplay } from "./format.ts";
import type { TranscriptItem } from "./state.ts";

/** Maximum character length for an auto-derived Side Question tab title. */
export const SIDE_QUESTION_TITLE_MAX_CHARS = 48;

/** Maximum character length for a quoted transcript selection in /btw. */
export const SIDE_QUESTION_QUOTE_MAX_CHARS = 600;

/** Fallback tab title when a Side Question prompt has no usable text. */
export const DEFAULT_SIDE_QUESTION_TITLE = "Side Question";

/** One logical user -> tools/reasoning -> assistant turn in a Side Question thread. */
export interface SideQuestionTurnGroup {
  id: string;
  turnId: string;
  user: Extract<TranscriptItem, { kind: "user" }> | null;
  tools: Array<Extract<TranscriptItem, { kind: "tool" }>>;
  reasoning: string;
  assistant: Extract<TranscriptItem, { kind: "assistant" }> | null;
  notes: Array<Extract<TranscriptItem, { kind: "info" | "error" | "diff" }>>;
}

/**
 * Derives a concise tab title (~48 chars) from the first non-empty line of a
 * Side Question prompt, falling back to "Side Question".
 */
export function deriveSideQuestionTitle(question: string): string {
  const lines = question.replace(/\r\n/g, "\n").split("\n");
  let firstLine = "";
  for (const raw of lines) {
    const cleaned = raw
      .replace(/^\s*(?:#+\s*|>\s*)/, "")
      .replace(/\s+/g, " ")
      .trim();
    if (cleaned.length > 0) {
      firstLine = cleaned;
      break;
    }
  }
  if (!firstLine) {
    return DEFAULT_SIDE_QUESTION_TITLE;
  }
  if (firstLine.length <= SIDE_QUESTION_TITLE_MAX_CHARS) {
    return firstLine;
  }
  const hardLimit = SIDE_QUESTION_TITLE_MAX_CHARS - 1;
  const slice = firstLine.slice(0, hardLimit);
  const lastSpace = slice.lastIndexOf(" ");
  const cut =
    lastSpace >= Math.floor(hardLimit * 0.65)
      ? slice.slice(0, lastSpace).trimEnd()
      : slice.trimEnd();
  return `${cut}…`;
}

/**
 * Formats an elapsed duration in milliseconds into a compact human string
 * ("0s", "<1s", "3s", "1m 12s").
 */
function formatElapsedDuration(elapsedMs: number): string {
  if (!Number.isFinite(elapsedMs) || elapsedMs <= 0) {
    return "0s";
  }
  if (elapsedMs < 1000) {
    return "<1s";
  }
  const totalSec = Math.round(elapsedMs / 1000);
  if (totalSec < 60) {
    return `${totalSec}s`;
  }
  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;
  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}

/**
 * Formats the collapsible steps summary line for a Side Question turn, e.g.
 * "Worked for 3s · Called 4 tools (3 Read file, 1 Shell)" or "Worked for 2s"
 * when no tools were invoked.
 */
export function formatWorkedForSummary(
  elapsedMs: number,
  toolNames: readonly string[],
): string {
  const duration = formatElapsedDuration(elapsedMs);
  if (toolNames.length === 0) {
    return `Worked for ${duration}`;
  }
  const counts = new Map<string, number>();
  for (const rawName of toolNames) {
    const trimmed = rawName.trim();
    const label = trimmed ? formatToolDisplay(trimmed).displayName : "tool";
    counts.set(label, (counts.get(label) ?? 0) + 1);
  }
  const breakdown = [...counts.entries()]
    .map(([label, n]) => `${n} ${label}`)
    .join(", ");
  const noun = toolNames.length === 1 ? "tool" : "tools";
  return `Worked for ${duration} · Called ${toolNames.length} ${noun} (${breakdown})`;
}

/**
 * Normalizes and caps a selected transcript snippet for quoting into a Side
 * Question composer or origin banner.
 */
export function formatQuotedSelectionForBtw(
  selectedText: string,
  maxChars = SIDE_QUESTION_QUOTE_MAX_CHARS,
): string {
  const normalized = selectedText
    .replace(/\r\n/g, "\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
  if (!normalized) {
    return "";
  }
  const limit = Math.max(16, Math.floor(maxChars));
  if (normalized.length <= limit) {
    return normalized;
  }
  return `${normalized.slice(0, limit - 1).trimEnd()}…`;
}

/**
 * Returns the full Markdown text of the most recent assistant message in a
 * Side Question transcript (used by /copy btw), or "" when none exists.
 */
export function extractLatestSideQuestionAnswer(
  items: readonly TranscriptItem[],
): string {
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item && item.kind === "assistant" && item.text.trim().length > 0) {
      return item.text;
    }
  }
  return "";
}

/**
 * Groups consecutive transcript items into logical user -> tools/reasoning ->
 * assistant turn blocks so each turn's tool calls render together inside one
 * collapsible `<details class="sag-btw-steps">` element.
 */
export function groupSideQuestionTurns(
  items: readonly TranscriptItem[],
): SideQuestionTurnGroup[] {
  const groups: SideQuestionTurnGroup[] = [];
  let current: SideQuestionTurnGroup | null = null;

  const ensureGroup = (fallbackId: string, turnId: string): SideQuestionTurnGroup => {
    if (!current) {
      current = {
        id: fallbackId,
        turnId,
        user: null,
        tools: [],
        reasoning: "",
        assistant: null,
        notes: [],
      };
      groups.push(current);
    } else if (!current.turnId && turnId) {
      current.turnId = turnId;
    }
    return current;
  };

  for (const item of items) {
    switch (item.kind) {
      case "user": {
        current = {
          id: item.id,
          turnId: "",
          user: item,
          tools: [],
          reasoning: "",
          assistant: null,
          notes: [],
        };
        groups.push(current);
        break;
      }
      case "tool": {
        const g = ensureGroup(item.id, item.turnId);
        g.tools.push(item);
        break;
      }
      case "assistant": {
        if (
          current &&
          current.assistant &&
          item.turnId &&
          current.turnId &&
          item.turnId !== current.turnId
        ) {
          current = {
            id: item.id,
            turnId: item.turnId,
            user: null,
            tools: [],
            reasoning: item.reasoning,
            assistant: item,
            notes: [],
          };
          groups.push(current);
          break;
        }
        const g = ensureGroup(item.id, item.turnId);
        if (item.reasoning) {
          g.reasoning = g.reasoning
            ? `${g.reasoning}\n\n${item.reasoning}`
            : item.reasoning;
        }
        if (!g.assistant) {
          g.assistant = item;
        } else {
          const mergedText = [g.assistant.text, item.text]
            .filter((part) => part.length > 0)
            .join("\n\n");
          const mergedReasoning = [g.assistant.reasoning, item.reasoning]
            .filter((part) => part.length > 0)
            .join("\n\n");
          g.assistant = {
            ...item,
            text: mergedText,
            reasoning: mergedReasoning,
          };
        }
        break;
      }
      case "info":
      case "error":
      case "diff": {
        const g = ensureGroup(item.id, "");
        g.notes.push(item);
        break;
      }
      case "plan":
      case "plan_proceed":
      case "plan_feedback":
        // Side questions are read-only and do not render plan approval cards.
        break;
    }
  }

  return groups;
}
