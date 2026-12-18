// Pure composer and transcript helpers for the Phase B parity features. They
// hold no DOM or RPC state so node --test can exercise them directly.

import type { ContentBlock } from "./types.ts";
import type { TranscriptItem } from "./state.ts";

/** Smallest composer height in text rows; matches the original rows="2". */
export const COMPOSER_MIN_ROWS = 2;

/**
 * Tallest the composer grows before it scrolls. Ten rows keeps a long prompt
 * readable without pushing the transcript off a laptop screen.
 */
export const COMPOSER_MAX_ROWS = 10;

/**
 * How long a cancel may stay pending before the Stop button turns into Force
 * Stop. A turn whose tool ignores cancellation (a hung subprocess, a stalled
 * stream) would otherwise wedge the composer with no way out.
 */
export const FORCE_STOP_DELAY_MS = 3000;

/** Characters of a queued prompt shown in the pill before truncation. */
const QUEUED_PREVIEW_CHARS = 80;

/** Separator between queued prompts when they flush as one turn (TUI parity). */
const QUEUE_JOINER = "\n\n";

/** A prompt typed while a turn was running, waiting to send. */
export interface QueuedPrompt {
  text: string;
  images: ContentBlock[];
}

/**
 * Returns the composer height in pixels for a given content scrollHeight,
 * clamped between COMPOSER_MIN_ROWS and COMPOSER_MAX_ROWS rows so the box
 * grows with the prompt but never swallows the window.
 */
export function composerHeightPx(
  scrollHeight: number,
  lineHeightPx: number,
  verticalPaddingPx: number,
): number {
  const line = lineHeightPx > 0 ? lineHeightPx : 20;
  const pad = Math.max(0, verticalPaddingPx);
  const min = COMPOSER_MIN_ROWS * line + pad;
  const max = COMPOSER_MAX_ROWS * line + pad;
  return Math.min(max, Math.max(min, scrollHeight));
}

/**
 * Converts unescaped '@' to '\@', leaving already-escaped ones alone. Pasted
 * code full of decorators or e-mail addresses would otherwise trigger @file
 * lookups. Port of the TUI's escapeAtSymbols (ui.escapeAtOnPaste).
 */
export function escapeAtSymbols(s: string): string {
  if (!s.includes("@")) return s;
  let out = "";
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (ch === "@") {
      let backslashes = 0;
      for (let j = i - 1; j >= 0 && s[j] === "\\"; j--) backslashes++;
      if (backslashes % 2 === 0) out += "\\";
    }
    out += ch;
  }
  return out;
}

/**
 * Merges every queued prompt into one turn, joined by blank lines, the same
 * way the TUI flushes its queue. Returns null for an empty queue.
 */
export function combineQueued(queue: readonly QueuedPrompt[]): QueuedPrompt | null {
  if (queue.length === 0) return null;
  const texts = queue.map((q) => q.text).filter((t) => t !== "");
  return {
    text: texts.join(QUEUE_JOINER),
    images: queue.flatMap((q) => q.images),
  };
}

/** Short single-line preview of the queue for the pill label. */
export function queuedPreview(queue: readonly QueuedPrompt[]): string {
  const combined = combineQueued(queue);
  if (!combined) return "";
  const flat = combined.text.replace(/\s+/g, " ").trim();
  const text = flat.length > QUEUED_PREVIEW_CHARS
    ? `${flat.slice(0, QUEUED_PREVIEW_CHARS - 1)}…`
    : flat;
  if (combined.images.length === 0) return text;
  const imgs = `${combined.images.length} image(s)`;
  return text ? `${text} (+${imgs})` : imgs;
}

/**
 * Reports whether the session transcript shows a completed file edit, which
 * is when /diff and /undo have something to act on. A tool result carrying a
 * unified diff is the signal every write/edit tool emits.
 */
export function hasFileEdits(items: readonly TranscriptItem[]): boolean {
  return items.some(
    (it) => it.kind === "tool" && it.tool.state === "done" && it.tool.diff !== "",
  );
}

/**
 * Formats an interaction deadline as a countdown, so the user knows how long
 * an approval or question waits before the daemon times it out.
 */
export function formatDeadline(deadline: string | undefined, nowMs: number): string {
  if (!deadline) return "";
  const at = Date.parse(deadline);
  if (Number.isNaN(at)) return "";
  const left = Math.floor((at - nowMs) / 1000);
  if (left <= 0) return "Expired";
  const mins = Math.floor(left / 60);
  const secs = left % 60;
  return mins > 0 ? `Expires in ${mins}m ${secs}s` : `Expires in ${secs}s`;
}

/** Whether a pending cancel has waited long enough to offer Force Stop. */
export function forceStopAvailable(cancelRequestedAtMs: number, nowMs: number): boolean {
  return cancelRequestedAtMs > 0 && nowMs - cancelRequestedAtMs >= FORCE_STOP_DELAY_MS;
}

/**
 * Maps an OS notification permission outcome or delivery error to a single
 * user-facing toast message, or null when notifications are active.
 */
export function notificationAuthToast(granted: boolean, err?: unknown): string | null {
  if (err !== undefined && err !== null) {
    return "Desktop notifications are unavailable. Watch the Dock or taskbar badge for waiting approvals.";
  }
  if (!granted) {
    return "Desktop notifications are turned off. Watch the Dock or taskbar badge for waiting approvals.";
  }
  return null;
}

/**
 * Reports whether pressing ArrowUp in the composer should step into input
 * history (or edit queued prompts) instead of letting the native textarea move
 * the caret upward. Matches TUI parity: only when the caret sits at offset 0
 * with no active selection.
 */
export function shouldNavigateHistoryUp(
  selectionStart: number,
  selectionEnd: number,
): boolean {
  return selectionStart === 0 && selectionEnd === 0;
}

/**
 * Reports whether pressing ArrowDown in the composer should step forward
 * through input history instead of letting the native textarea move the caret
 * downward. Matches TUI parity: only when the caret sits at the very end of
 * the text with no active selection.
 */
export function shouldNavigateHistoryDown(
  textLength: number,
  selectionStart: number,
  selectionEnd: number,
): boolean {
  return selectionStart === textLength && selectionEnd === textLength;
}

/**
 * Returns the caret offset to apply after loading a history entry so repeated
 * ArrowUp/ArrowDown presses continue stepping through history cleanly: offset 0
 * when stepping up, and text.length when stepping down.
 */
export function historyCursorOffset(direction: "up" | "down", text: string): number {
  return direction === "up" ? 0 : text.length;
}
