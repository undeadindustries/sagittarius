/**
 * Pure plan card state machine and prompt response parser. Mirrors
 * internal/planflow.ParseResponse so Go and TypeScript agree on the exact
 * wire format (verified against internal/planflow/testdata/responses.txt).
 */
import type { PlanCard } from "./types.ts";

export const MAX_PLAN_COMMENTS = 50;

const PROCEED_HEADER = "Proceed with plan: ";
const FEEDBACK_HEADER = "Feedback on plan: ";
const PLAN_FILE_PREFIX = "Plan file: ";
const COMMENTS_PREFIX = "Comments: ";
const PROCEED_PREAMBLE =
  "I approve this plan. Read the plan file and implement it now, step by step, and run the verification it lists.";
const FEEDBACK_PREAMBLE =
  "Revise the plan file to address every comment below. Do not implement anything. When the plan is updated, call present_plan again.";

export interface ParsedPlanResponse {
  kind: "proceed" | "feedback";
  card: PlanCard;
}

/** Recognises a Go-templated proceed or feedback user prompt from byte 0. */
export function parsePlanResponse(text: string): ParsedPlanResponse | null {
  const norm = text.replace(/\r\n/g, "\n");
  const lines = norm.split("\n");
  if (lines.length < 5) {
    return null;
  }
  const line0 = lines[0] ?? "";
  const line1 = lines[1] ?? "";
  const line2 = lines[2] ?? "";
  const line3 = lines[3] ?? "";
  const body = lines.slice(4).join("\n");

  let kind: "proceed" | "feedback";
  let title: string;
  if (line0.startsWith(PROCEED_HEADER)) {
    kind = "proceed";
    title = line0.slice(PROCEED_HEADER.length).trim();
  } else if (line0.startsWith(FEEDBACK_HEADER)) {
    kind = "feedback";
    title = line0.slice(FEEDBACK_HEADER.length).trim();
  } else {
    return null;
  }
  if (!title) return null;

  if (!line1.startsWith(PLAN_FILE_PREFIX)) return null;
  const path = line1.slice(PLAN_FILE_PREFIX.length).trim();
  if (!path) return null;

  if (!line2.startsWith(COMMENTS_PREFIX)) return null;
  const rawCount = line2.slice(COMMENTS_PREFIX.length).trim();
  if (!/^\d+$/.test(rawCount)) return null;
  const comments = Number.parseInt(rawCount, 10);
  if (!Number.isSafeInteger(comments) || comments < 0 || comments > MAX_PLAN_COMMENTS) {
    return null;
  }
  if (kind === "feedback" && comments === 0) {
    return null;
  }

  if (line3 !== "") return null;

  if (kind === "proceed" && !body.startsWith(PROCEED_PREAMBLE)) {
    return null;
  }
  if (kind === "feedback" && !body.startsWith(FEEDBACK_PREAMBLE)) {
    return null;
  }

  return {
    kind,
    card: { path, title, comments },
  };
}

export interface PlanTranscriptLike {
  kind: string;
  id: string;
  plan?: PlanCard | undefined;
}

export type PlanCardStatus = "pending" | "superseded" | "proceeded" | "feedback";

/**
 * Computes the lifecycle status of a specific plan card item within the
 * transcript. Only the newest unanswered plan card is "pending".
 */
export function planCardState(
  itemId: string,
  items: readonly PlanTranscriptLike[],
): PlanCardStatus {
  const idx = items.findIndex((it) => it.id === itemId && it.kind === "plan");
  if (idx < 0) return "superseded";
  const targetPath = items[idx]?.plan?.path ?? "";

  let sawFeedback = false;
  for (let i = idx + 1; i < items.length; i++) {
    const later = items[i];
    if (!later) continue;
    if (later.kind === "plan") {
      return "superseded";
    }
    if (later.kind === "plan_proceed" && (!targetPath || later.plan?.path === targetPath)) {
      return "proceeded";
    }
    if (later.kind === "plan_feedback" && (!targetPath || later.plan?.path === targetPath)) {
      sawFeedback = true;
    }
  }
  return sawFeedback ? "feedback" : "pending";
}

/** Returns the transcript item id of the newest pending plan card, or null. */
export function pendingPlanId(items: readonly PlanTranscriptLike[]): string | null {
  for (let i = items.length - 1; i >= 0; i--) {
    const it = items[i];
    if (it && it.kind === "plan") {
      return planCardState(it.id, items) === "pending" ? it.id : null;
    }
  }
  return null;
}

/** Returns the newest pending plan card item itself, or null. */
export function pendingPlanItem<T extends PlanTranscriptLike>(
  items: readonly T[],
): T | null {
  const id = pendingPlanId(items);
  if (!id) return null;
  return items.find((it) => it.id === id) ?? null;
}

export interface ProceedShortcutKey {
  key: string;
  metaKey: boolean;
  ctrlKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
  repeat?: boolean;
}

/**
 * Returns true when Cmd+Enter (macOS) or Ctrl+Enter (other OSes) should fire
 * Proceed instead of submitting the composer: only when the composer is empty,
 * a plan card is pending, the key is not auto-repeating, and no turn is running.
 */
export function shouldShortcutProceed(
  ev: ProceedShortcutKey,
  isMac: boolean,
  composerValue: string,
  hasPendingPlan: boolean,
  activeTurnId: string,
): boolean {
  if (ev.repeat) return false;
  if (!hasPendingPlan || activeTurnId !== "") return false;
  if (composerValue.trim() !== "") return false;
  if (ev.key !== "Enter" || ev.altKey || ev.shiftKey) return false;
  return isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey;
}
