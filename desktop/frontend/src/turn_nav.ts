// Pure conversation turn-navigation helpers: sliding dot-rail windowing with
// progressive edge fade, active-turn scroll resolution, and rewind eligibility.

import type { SessionViewState } from "./state.ts";

/** Maximum dots rendered simultaneously on the vertical turn-navigation rail. */
export const MAX_VISIBLE_TURN_DOTS = 19;

/** Number of tapered dots at each clipped edge when totalTurns > MAX_VISIBLE_TURN_DOTS. */
export const EDGE_FADE_STEPS = 3;

/** Maximum number of trailing user prompts eligible for in-place rewind. */
export const MAX_REWIND_TURNS_BACK = 2;

/** Scroll distance (px) from the bottom at which the Jump-to-Latest button appears. */
export const JUMP_TO_BOTTOM_THRESHOLD_PX = 120;

/** Distance (px) from the bottom treated as "pinned to latest turn". */
export const BOTTOM_ACTIVE_SNAP_PX = 48;

/** Distance (px) from the bottom at which user scrolling re-engages auto-follow. */
export const AUTO_FOLLOW_REENGAGE_PX = 8;

/** Deadband (px) around turn boundaries preventing ±1px subpixel oscillation. */
export const TURN_SWITCH_HYSTERESIS_PX = 8;

export interface AutoFollowScrollInput {
  wasFollowing: boolean;
  prevScrollTop: number;
  scrollTop: number;
  clientHeight: number;
  scrollHeight: number;
}

/**
 * Updates the auto-follow-bottom latch on a user-driven scroll event:
 * - Any upward scroll (> 1px) disengages auto-follow immediately.
 * - Reaching within AUTO_FOLLOW_REENGAGE_PX of the bottom re-engages it.
 * - Otherwise preserves the prior latch state rather than silently snapping
 *   back down from mid-transcript.
 */
export function nextAutoFollowFromScroll(input: AutoFollowScrollInput): boolean {
  const distFromBottom = Math.max(
    0,
    input.scrollHeight - input.scrollTop - input.clientHeight,
  );
  if (input.scrollTop < input.prevScrollTop - 1) {
    return false;
  }
  if (distFromBottom <= AUTO_FOLLOW_REENGAGE_PX) {
    return true;
  }
  return input.wasFollowing;
}

export interface TurnNavItem {
  /** 1-based user turn ordinal across the full conversation. */
  turn: number;
  messageId: string;
  /** Single-line preview for rail tooltips and confirmation dialogs. */
  preview: string;
  /** Full (or daemon-bounded) prompt text for the sticky bar and Copy to Input. */
  promptText: string;
  imageCount: number;
  /** Absolute entry index in the daemon transcript (-1 if live/unpersisted). */
  transcriptIndex: number;
  /** DOM TranscriptItem.id of the user bubble when loaded ("" if above historyStart). */
  userDomItemId: string;
  /** DOM TranscriptItem.id of the first assistant/tool/plan row after this prompt ("" if none). */
  firstResponseDomItemId: string;
  /** Number of distinct workspace files with tracked agent writes in this turn. */
  trackedFiles: number;
}

export interface VisibleDotSpec {
  /** 0-based index into turns[]. */
  turnIndex: number;
  /** 1-based turn ordinal. */
  turn: number;
  isActive: boolean;
  /**
   * Progressive edge-fade tier when clipped turns exist past this end of the
   * window: 0 = full size, 1 = slight taper, 2 = medium taper, 3 = outer edge.
   * Mapped to CSS `data-fade` attributes (zero inline styles for strict CSP).
   */
  fadeTier: 0 | 1 | 2 | 3;
  /** Non-null on the outermost clipped dot so clicking can step the window. */
  isEdgePager: "older" | "newer" | null;
}

/**
 * Computes the sliding window of dots centered around `activeIndex`. When
 * `totalTurns <= maxDots`, every turn is shown at full size (`fadeTier = 0`).
 * When `totalTurns > maxDots`, up to `EDGE_FADE_STEPS` (3) dots at each
 * clipped edge receive progressive `fadeTier` values (`3` outermost -> `1`).
 */
export function computeVisibleDotWindow(
  totalTurns: number,
  activeIndex: number,
  maxDots = MAX_VISIBLE_TURN_DOTS,
): VisibleDotSpec[] {
  if (totalTurns <= 0) return [];
  const safeMax = Math.max(1, maxDots);
  const clampedActive = Math.max(0, Math.min(activeIndex, totalTurns - 1));

  if (totalTurns <= safeMax) {
    const out: VisibleDotSpec[] = [];
    for (let i = 0; i < totalTurns; i++) {
      out.push({
        turnIndex: i,
        turn: i + 1,
        isActive: i === clampedActive,
        fadeTier: 0,
        isEdgePager: null,
      });
    }
    return out;
  }

  const half = Math.floor(safeMax / 2);
  let start = clampedActive - half;
  if (start < 0) start = 0;
  if (start + safeMax > totalTurns) start = totalTurns - safeMax;
  const end = start + safeMax - 1;

  const hasOlder = start > 0;
  const hasNewer = end < totalTurns - 1;

  const out: VisibleDotSpec[] = [];
  for (let i = start; i <= end; i++) {
    const distFromTop = i - start;
    const distFromBottom = end - i;
    let fadeTier: 0 | 1 | 2 | 3 = 0;
    let isEdgePager: "older" | "newer" | null = null;

    if (hasOlder && distFromTop < EDGE_FADE_STEPS) {
      fadeTier = (EDGE_FADE_STEPS - distFromTop) as 1 | 2 | 3;
      if (distFromTop === 0) isEdgePager = "older";
    }
    if (hasNewer && distFromBottom < EDGE_FADE_STEPS) {
      const bottomTier = (EDGE_FADE_STEPS - distFromBottom) as 1 | 2 | 3;
      if (bottomTier > fadeTier) {
        fadeTier = bottomTier;
      }
      if (distFromBottom === 0) isEdgePager = "newer";
    }
    if (i === clampedActive) {
      fadeTier = 0;
    }

    out.push({
      turnIndex: i,
      turn: i + 1,
      isActive: i === clampedActive,
      fadeTier,
      isEdgePager,
    });
  }
  return out;
}

/** Formats a single-line bounded preview from raw prompt text. */
export function compactPromptPreview(text: string, maxChars = 120): string {
  const single = text.replace(/\s+/g, " ").trim();
  if (!single) return "(attachment)";
  if (single.length <= maxChars) return single;
  return `${single.slice(0, maxChars - 1)}…`;
}

/**
 * Merges full-conversation `state.turnAnchors` (covering unloaded history above
 * `state.historyStart`) with loaded/live `state.items` so the dot rail and
 * sticky prompt header stay accurate across paged history and live streaming.
 */
export function deriveSessionTurns(state: SessionViewState): TurnNavItem[] {
  const turns: TurnNavItem[] = [];
  const byTurn = new Map<number, TurnNavItem>();

  for (const anchor of state.turnAnchors) {
    if (anchor.turn <= 0) continue;
    const item: TurnNavItem = {
      turn: anchor.turn,
      messageId: anchor.messageId ?? "",
      preview: anchor.preview || compactPromptPreview(anchor.promptText ?? ""),
      promptText: anchor.promptText ?? anchor.preview ?? "",
      imageCount: anchor.imageCount ?? 0,
      transcriptIndex: anchor.transcriptIndex,
      userDomItemId: "",
      firstResponseDomItemId: "",
      trackedFiles: anchor.trackedFiles ?? 0,
    };
    turns.push(item);
    byTurn.set(anchor.turn, item);
  }

  let currentTurnItem: TurnNavItem | null = null;
  for (const row of state.items) {
    const isUserPrompt =
      row.kind === "user" || row.kind === "plan_proceed" || row.kind === "plan_feedback";
    if (isUserPrompt) {
      const explicitTurn = row.kind === "user" ? (row.turn ?? 0) : 0;
      const explicitMsgId = row.kind === "user" ? (row.messageId ?? "") : "";
      let existing = explicitTurn > 0 ? byTurn.get(explicitTurn) : undefined;
      if (!existing && row.id.startsWith("hist-")) {
        const absIdx = Number.parseInt(row.id.slice("hist-".length), 10);
        if (Number.isFinite(absIdx)) {
          existing = turns.find((t) => t.transcriptIndex === absIdx);
        }
      }
      if (existing) {
        existing.userDomItemId = row.id;
        if (!existing.messageId && explicitMsgId) existing.messageId = explicitMsgId;
        if (!existing.promptText && row.text) existing.promptText = row.text;
        currentTurnItem = existing;
      } else {
        const nextTurnNum = turns.length > 0 ? turns[turns.length - 1]!.turn + 1 : 1;
        const created: TurnNavItem = {
          turn: explicitTurn > 0 ? explicitTurn : nextTurnNum,
          messageId: explicitMsgId,
          preview: compactPromptPreview(row.text),
          promptText: row.text,
          imageCount: row.kind === "user" ? row.imageCount : 0,
          transcriptIndex: -1,
          userDomItemId: row.id,
          firstResponseDomItemId: "",
          trackedFiles: 0,
        };
        turns.push(created);
        byTurn.set(created.turn, created);
        currentTurnItem = created;
      }
      continue;
    }

    if (
      currentTurnItem &&
      !currentTurnItem.firstResponseDomItemId &&
      (row.kind === "assistant" || row.kind === "tool" || row.kind === "plan")
    ) {
      currentTurnItem.firstResponseDomItemId = row.id;
    }
  }

  return turns;
}

export interface MeasuredTurnOffset {
  turnIndex: number;
  topPx: number;
}

/**
 * Resolves which 0-based turn index owns the current scroll position.
 * Defaults to the latest turn (`totalTurns - 1`) whenever pinned near the
 * bottom of the transcript.
 */
export function resolveActiveTurnFromScroll(
  measured: readonly MeasuredTurnOffset[],
  totalTurns: number,
  scrollTop: number,
  clientHeight: number,
  scrollHeight: number,
  readingOffsetPx = 36,
  prevActiveIndex?: number,
): number {
  if (totalTurns <= 0) return -1;
  const distFromBottom = scrollHeight - scrollTop - clientHeight;
  const bottomThreshold =
    prevActiveIndex === totalTurns - 1
      ? BOTTOM_ACTIVE_SNAP_PX + TURN_SWITCH_HYSTERESIS_PX
      : BOTTOM_ACTIVE_SNAP_PX;
  if (distFromBottom < bottomThreshold) {
    return totalTurns - 1;
  }
  if (measured.length === 0) {
    return totalTurns - 1;
  }

  const target = scrollTop + readingOffsetPx;
  let lo = 0;
  let hi = measured.length - 1;
  let best = measured[0]!.turnIndex;
  while (lo <= hi) {
    const mid = (lo + hi) >>> 1;
    const entry = measured[mid]!;
    if (entry.topPx <= target) {
      best = entry.turnIndex;
      lo = mid + 1;
    } else {
      hi = mid - 1;
    }
  }

  if (
    prevActiveIndex !== undefined &&
    prevActiveIndex >= 0 &&
    prevActiveIndex < totalTurns &&
    best !== prevActiveIndex
  ) {
    const bestPos = measured.findIndex((m) => m.turnIndex === best);
    const prevPos = measured.findIndex((m) => m.turnIndex === prevActiveIndex);
    if (bestPos >= 0 && prevPos >= 0 && Math.abs(bestPos - prevPos) === 1) {
      const boundaryTop =
        bestPos > prevPos ? measured[bestPos]!.topPx : measured[prevPos]!.topPx;
      if (Math.abs(target - boundaryTop) < TURN_SWITCH_HYSTERESIS_PX) {
        return prevActiveIndex;
      }
    }
  }
  return best;
}

/**
 * Determines whether in-place Rewind is allowed for `turn` (1-based) in a
 * conversation with `totalTurns` user turns.
 */
export function canRewindTurn(
  turn: number,
  totalTurns: number,
  isBusy: boolean,
): { allowed: boolean; turnsBack: number; reason?: string } {
  if (totalTurns <= 0 || turn < 1 || turn > totalTurns) {
    return { allowed: false, turnsBack: 0, reason: "Turn is out of range." };
  }
  const turnsBack = totalTurns - turn + 1;
  if (isBusy) {
    return {
      allowed: false,
      turnsBack,
      reason: "Stop the active turn before rewinding.",
    };
  }
  if (turnsBack > MAX_REWIND_TURNS_BACK) {
    return {
      allowed: false,
      turnsBack,
      reason: `Rewind is limited to the last ${MAX_REWIND_TURNS_BACK} prompts — use Fork from Here instead.`,
    };
  }
  return { allowed: true, turnsBack };
}
