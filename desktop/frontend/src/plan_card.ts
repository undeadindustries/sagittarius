/**
 * Pure plan card state machine and prompt response parser. Mirrors
 * internal/planflow.ParseResponse so Go and TypeScript agree on the exact
 * wire format (verified against internal/planflow/testdata/responses.txt).
 */
import type { ActiveModelItem, ModelsListResult, PlanCard } from "./types.ts";

export const MAX_PLAN_COMMENTS = 50;

const PROCEED_HEADER = "Proceed with plan: ";
const FEEDBACK_HEADER = "Feedback on plan: ";
const PLAN_FILE_PREFIX = "Plan file: ";
const COMMENTS_PREFIX = "Comments: ";
const PROCEED_PREAMBLE =
  "I approve this plan. Read the plan file and implement it now, step by step, and run the verification it lists.";
const PROCEED_TEAM_LEAD_PREAMBLE =
  "I approve this plan. Read the plan file and coordinate your Team Members to execute and verify it step by step (do not edit source files or run shell commands directly yourself).";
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

  if (
    kind === "proceed" &&
    !body.startsWith(PROCEED_PREAMBLE) &&
    !body.startsWith(PROCEED_TEAM_LEAD_PREAMBLE)
  ) {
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

/** Explicit execution model override chosen in a pending plan's model selector. */
export interface PlanExecModelChoice {
  providerId: string;
  model: string;
}

/**
 * Resolved execution model displayed on the inline Plan Card and PlanViewer
 * footer, plus validation metadata used before invoking plan/respond.
 */
export interface ResolvedPlanExecModel {
  providerId: string;
  displayId: string;
  model: string;
  label: string;
  isExplicit: boolean;
  isAgentModeOverride: boolean;
  toolsEnabled: boolean;
  switchWarning: string;
}

function sameProvider(a: string, b: string): boolean {
  return a.trim().toLowerCase() === b.trim().toLowerCase();
}

function findActiveModelItem(
  modelsData: ModelsListResult | null,
  providerId: string,
  model: string,
): ActiveModelItem | null {
  if (!modelsData || !model.trim()) return null;
  const wantModel = model.trim();
  const wantProv = providerId.trim().toLowerCase();
  for (const item of modelsData.models) {
    if (item.model !== wantModel) continue;
    if (!wantProv) return item;
    if (
      item.providerId.toLowerCase() === wantProv ||
      item.displayId.toLowerCase() === wantProv
    ) {
      return item;
    }
  }
  return null;
}

function formatPlanModelLabel(displayId: string, model: string): string {
  const d = displayId.trim();
  const m = model.trim();
  if (d && m) return `${d}/${m}`;
  return m || d || "Default model";
}

/**
 * Resolves the model that will execute a pending plan:
 *   1. An explicit user selection in the Plan Card / PlanViewer dropdown
 *      (kept only while still present and tool-enabled in modelsData),
 *   2. The daemon's resolved ModeAgent target (`modes.agent` override if set,
 *      otherwise the session's agent-mode base/current model),
 *   3. The live session status provider/model as a fallback before modelsList loads.
 */
export function resolvePlanExecSelection(
  modelsData: ModelsListResult | null,
  explicit: PlanExecModelChoice | null,
  fallbackProvider: string,
  fallbackModel: string,
  sessionMode?: string,
): ResolvedPlanExecModel {
  const isTeamLead = sessionMode?.trim().toLowerCase() === "team-lead";
  const hasAgentTarget = !isTeamLead && Boolean(modelsData?.agentTargetModel?.trim());
  const defaultProv = (
    (hasAgentTarget ? modelsData?.agentTargetProviderId : modelsData?.currentProviderId) ??
    fallbackProvider
  ).trim();
  const defaultModel = (
    (hasAgentTarget ? modelsData?.agentTargetModel : modelsData?.currentModel) ??
    fallbackModel
  ).trim();
  const defaultFromMode = hasAgentTarget && Boolean(modelsData?.agentTargetFromMode);

  if (explicit && explicit.providerId.trim() && explicit.model.trim()) {
    const matched = findActiveModelItem(modelsData, explicit.providerId, explicit.model);
    const explicitUsable = !modelsData || (matched !== null && matched.toolsEnabled !== false);
    if (explicitUsable) {
      const prov = matched?.providerId ?? explicit.providerId.trim();
      const disp = matched?.displayId ?? prov;
      const mod = matched?.model ?? explicit.model.trim();
      const matchesDefault =
        sameProvider(prov, defaultProv) && mod === defaultModel;
      return {
        providerId: prov,
        displayId: disp,
        model: mod,
        label: formatPlanModelLabel(disp, mod),
        isExplicit: !matchesDefault,
        isAgentModeOverride: matchesDefault && defaultFromMode,
        toolsEnabled: matched ? matched.toolsEnabled !== false : true,
        switchWarning: matched?.switchWarning ?? "",
      };
    }
  }

  const defItem = findActiveModelItem(modelsData, defaultProv, defaultModel);
  const prov = defItem?.providerId ?? defaultProv;
  const disp = defItem?.displayId ?? defaultProv;
  return {
    providerId: prov,
    displayId: disp,
    model: defaultModel,
    label: formatPlanModelLabel(disp, defaultModel),
    isExplicit: false,
    isAgentModeOverride: defaultFromMode,
    toolsEnabled: defItem ? defItem.toolsEnabled !== false : true,
    switchWarning: defItem?.switchWarning ?? "",
  };
}

/**
 * Sorts and filters activated models for the Plan Execution selector.
 * Tool-capable models always appear ahead of `toolsEnabled === false` models.
 */
export function filterPlanExecModels(
  models: readonly ActiveModelItem[],
  query: string,
): ActiveModelItem[] {
  const tokens = query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter((t) => t !== "");

  const filtered =
    tokens.length === 0
      ? [...models]
      : models.filter((m) => {
          const hay = `${m.displayId}/${m.model} ${m.displayName} ${m.providerId}`.toLowerCase();
          return tokens.every((tok) => hay.includes(tok));
        });

  filtered.sort((a, b) => {
    const aOn = a.toolsEnabled !== false ? 0 : 1;
    const bOn = b.toolsEnabled !== false ? 0 : 1;
    if (aOn !== bOn) return aOn - bOn;
    const dCmp = a.displayId.localeCompare(b.displayId, undefined, { sensitivity: "base" });
    if (dCmp !== 0) return dCmp;
    return a.model.localeCompare(b.model, undefined, { sensitivity: "base" });
  });
  return filtered;
}
