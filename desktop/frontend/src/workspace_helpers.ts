import type { QueuedPrompt } from "./composer.ts";
import type { ChoiceButton } from "./confirm.ts";
import { formatError } from "./dom.ts";
import {
  describeSystemPrompt,
  formatEffortLabel,
  formatProviderModelLabel,
} from "./format.ts";
import { utf8ByteLength } from "./hot_exit_model.ts";
import type { PlanCardStatus } from "./plan_card.ts";
import { encodeComposerDraftText, type ComposerSlashChip } from "./slash_chips_model.ts";
import { encodeInlineComposerDraft, type InlineChipSpan } from "./composer_inline_model.ts";
import { normalizeOpPath } from "./slashops.ts";
import type { SessionViewState, TranscriptItem } from "./state.ts";
import type {
  ActiveModelItem,
  ComposerDraftRecord,
  ContentBlock,
  InteractionPayload,
  ModelsListResult,
  PromptsListResult,
  SessionHandle,
  StatusSnapshot,
  TeamPendingConfirm,
} from "./types.ts";

/** Mirrors maxComposerDraftBytes (4 MiB) and maxComposerDraftQueueItems in desktop/internal/bridge/composer_draft.go. */
const MAX_COMPOSER_DRAFT_BYTES = 4 * 1024 * 1024;
export const MAX_COMPOSER_DRAFT_QUEUE_ITEMS = 128;

export function composerDraftKey(sessionId: string): string {
  return `session:${sessionId}`;
}

/**
 * Returns whether unsent composer drafts may be persisted to disk for a session.
 * Temporary chats must never write plaintext drafts to `~/.sagittarius/composer-drafts/`.
 */
export function canPersistSessionComposerDraft(
  hotExitMode: "off" | "onExit",
  isTemporary: boolean,
): boolean {
  return hotExitMode === "onExit" && !isTemporary;
}

/**
 * Classifies `/run` input to mirror Go's slash.IsBangInput:
 * - "usage": bare `/run` (missing command)
 * - "bang": `/run <command>` (routes through sendPrompt / HandleBang, not ops/invoke)
 * - "none": any other input (such as `/runner` or `/help`)
 */
export function classifyRunSlashInput(trimmed: string): "usage" | "bang" | "none" {
  const lower = trimmed.toLowerCase();
  if (lower === "/run") return "usage";
  if (
    lower.startsWith("/run ") ||
    lower.startsWith("/run\t") ||
    lower.startsWith("/run\n")
  ) {
    return "bang";
  }
  return "none";
}

export type SudoSlashAction =
  | { kind: "modal" }
  | { kind: "status" }
  | { kind: "off" }
  | { kind: "set"; user: string }
  | { kind: "usage" };

/**
 * Parses `/sudo`, `/sudo status`, `/sudo off` (or `clear`), and `/sudo <user>`
 * from a normalized slash op path and trimmed argument string so the desktop
 * frontend routes every elevation change through `project/setRunAs` instead of
 * `ops/invoke`.
 */
export function parseSudoSlashOp(cleanOp: string, trimmedArgs: string): SudoSlashAction | null {
  const lowerOp = cleanOp.toLowerCase();
  if (lowerOp === "sudo status") {
    return trimmedArgs === "" ? { kind: "status" } : { kind: "usage" };
  }
  if (lowerOp === "sudo off") {
    return trimmedArgs === "" ? { kind: "off" } : { kind: "usage" };
  }
  if (lowerOp !== "sudo") {
    return null;
  }
  if (trimmedArgs === "") {
    return { kind: "modal" };
  }
  const fields = trimmedArgs.split(/\s+/).filter(Boolean);
  if (fields.length !== 1) {
    return { kind: "usage" };
  }
  const arg = fields[0] ?? "";
  const lowerArg = arg.toLowerCase();
  if (lowerArg === "status") {
    return { kind: "status" };
  }
  if (lowerArg === "off" || lowerArg === "clear") {
    return { kind: "off" };
  }
  return { kind: "set", user: arg };
}

/** Filters sorted active models by case-insensitive substring across provider and model labels. */
export function filterActiveModels(
  models: readonly ActiveModelItem[],
  query: string,
): ActiveModelItem[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return [...models];
  return models.filter((item) => {
    const label = formatProviderModelLabel(
      item.displayId || item.providerId,
      item.model,
    ).toLowerCase();
    const dispName = (item.displayName ?? "").toLowerCase();
    return (
      label.includes(needle) ||
      dispName.includes(needle) ||
      item.providerId.toLowerCase().includes(needle)
    );
  });
}

/** Reports whether the pinned Orchestrator row should appear for the current popover filter. */
export function matchesOrchestratorFilter(query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  return "orchestrator auto routing".includes(needle);
}

/**
 * Computes the vertical `top` offset (px, relative to `menu`) for a cascading
 * popover submenu so it aligns with `row` while never extending below `menu`'s
 * bottom edge or above the viewport's 8px top margin.
 */
export function clampPopoverSubmenuTop(
  menuTop: number,
  menuHeight: number,
  rowTop: number,
  submenuHeight: number,
): number {
  const desiredTop = rowTop - menuTop;
  const maxTop = menuHeight - submenuHeight;
  const minTop = 8 - menuTop;
  return Math.round(Math.max(minTop, Math.min(desiredTop, maxTop)));
}

const MAX_GOAL_TOOLTIP_REASON_CHARS = 240;

/** Formats the hover tooltip for the posture-strip `/goal` badge. */
export function goalBadgeTooltip(goalReason?: string): string {
  const reason = (goalReason ?? "").trim();
  if (!reason) return "Manage active goal (/goal)";
  const summary =
    reason.length > MAX_GOAL_TOOLTIP_REASON_CHARS
      ? `${reason.slice(0, MAX_GOAL_TOOLTIP_REASON_CHARS - 1).trimEnd()}…`
      : reason;
  return `Manage active goal (/goal)\n${summary}`;
}

/** Formats the body text of the Autonomous Goal action modal. */
export function goalBadgeModalBody(goalText: string, busy: boolean, goalReason?: string): string {
  const parts = [goalText];
  const reason = (goalReason ?? "").trim();
  if (reason) {
    parts.push(`Reason: ${reason}`);
  }
  if (busy) {
    parts.push("Active turn running — Pause or Stop first before marking done or clearing.");
  }
  return parts.join("\n\n");
}

export interface CancelButtonDisplay {
  label: string;
  disabled: boolean;
  title: string;
  useWarningStyle: boolean;
}

/**
 * Computes the composer Stop / Pause / Stop Now / Stopping… / Force Stop button
 * presentation from pure session state.
 */
export function resolveCancelButtonDisplay(opts: {
  cancelRequestedAtMs: number;
  nowMs: number;
  forceStopDelayMs: number;
  mode: string;
  hasActiveTurn: boolean;
  pauseState?: string;
}): CancelButtonDisplay {
  const requested = opts.cancelRequestedAtMs;
  const isPausing = opts.mode === "team-lead" && opts.pauseState === "pausing";
  const isTeamLeadRunning = opts.mode === "team-lead" && opts.hasActiveTurn;

  if (requested > 0 && opts.nowMs - requested >= opts.forceStopDelayMs) {
    return {
      label: "Force Stop",
      disabled: false,
      title: "Stop waiting for this turn (Esc again)",
      useWarningStyle: false,
    };
  }
  if (requested > 0) {
    return {
      label: "Stopping…",
      disabled: true,
      title: "Waiting for the turn to stop",
      useWarningStyle: false,
    };
  }
  if (isPausing) {
    return {
      label: "Stop Now",
      disabled: false,
      title: "Abort immediately instead of waiting for current step to finish",
      useWarningStyle: false,
    };
  }
  if (isTeamLeadRunning) {
    return {
      label: "Pause",
      disabled: false,
      title: "Pause or stop Team Lead (Esc)",
      useWarningStyle: true,
    };
  }
  return {
    label: "Stop",
    disabled: false,
    title: "Cancel active turn (Esc)",
    useWarningStyle: false,
  };
}

/**
 * Reports whether a turn_done event ended via Cancel or Pause so queued
 * follow-up prompts are restored to the composer instead of auto-draining.
 */
export function shouldRestoreQueueOnTurnDone(
  wasCancelRequested: boolean,
  eventPaused?: boolean,
  pauseState?: string,
): boolean {
  return wasCancelRequested || Boolean(eventPaused) || pauseState === "paused";
}

/** Outcome of {@link resolveQueueDrain}. */
export type QueueDrainDecision = "empty" | "wait" | "restore" | "send";

/** Inputs for {@link resolveQueueDrain}, read from the session at drain time. */
export interface QueueDrainInput {
  queuedCount: number;
  /** A turn or local slash op is still running; its completion re-drains. */
  busy: boolean;
  /** This chat is a Team Member and its Team Lead is actively working. */
  leadBusy: boolean;
  /** A sibling Team Lead holds the project write lock. */
  projectLocked: boolean;
  /** Effective interaction mode, including a staged next-turn mode. */
  effectiveMode: string;
}

/**
 * Decides what to do with queued prompts when a session goes idle. Team holds
 * restore the queue to the composer instead of waiting, because no later event
 * re-drains it and a delayed send would land out of order behind the Team
 * Lead's work. Ask mode is read-only, so a project write lock never holds it.
 */
export function resolveQueueDrain(input: QueueDrainInput): QueueDrainDecision {
  if (input.queuedCount === 0) return "empty";
  if (input.busy) return "wait";
  if (input.leadBusy) return "restore";
  if (input.projectLocked && input.effectiveMode.trim().toLowerCase() !== "ask") return "restore";
  return "send";
}

/** Composer gating for a chat that may be attached to a Team Lead. */
export interface LeasedComposerState {
  /** Composer text and Send are locked (only /btw side questions pass). */
  lockInput: boolean;
  /** Stop is offered: something is running and the human owns it. */
  canStop: boolean;
}

/**
 * Resolves composer lock and Stop visibility for a possibly attached Team
 * Member. Input locks only while the Team Lead is working; Stop is hidden
 * only for turns the Team Lead started, so a human can always stop their own
 * turn or answer their own questions.
 */
export function resolveLeasedComposerState(input: {
  leadBusy: boolean;
  teamTurnActive: boolean;
  hasRunningWork: boolean;
  isBtw: boolean;
}): LeasedComposerState {
  return {
    lockInput: input.leadBusy && !input.isBtw,
    canStop: input.hasRunningWork && !input.teamTurnActive,
  };
}

/**
 * Returns the target interaction mode if a slash operation switches away from
 * `team-lead` mode (e.g. `/mode agent` or `/agent`), or null otherwise.
 */
export function parseLeavingTeamLeadModeOp(
  cleanOp: string,
  trimmedArgs: string,
): string | null {
  const op = cleanOp.trim().toLowerCase();
  if (op === "mode") {
    const target = trimmedArgs.trim().toLowerCase();
    if (target && target !== "team-lead" && isCanonicalMode(target)) {
      return target;
    }
    return null;
  }
  if (op === "agent" || op === "plan" || op === "ask" || op === "debug") {
    return op;
  }
  return null;
}

/** Builds action choices for the Team Lead Pause / Stop / Continue confirmation modal. */
export function teamPauseModalChoices(): ChoiceButton[] {
  return [
    { id: "pause", label: "Pause", className: "btn btn-sm btn-warning" },
    { id: "stop", label: "Stop immediately", className: "btn btn-sm btn-danger" },
    { id: "continue", label: "Continue working", className: "btn btn-sm btn-outline-light" },
  ];
}

/** Builds action choices for an active `/goal` posture strip badge. */
export function goalBadgeChoices(
  goalText: string,
  busy = false,
  specPath?: string,
  teamPauseState?: "" | "pausing" | "paused",
): ChoiceButton[] {
  const choices: ChoiceButton[] = [];
  if (specPath) {
    choices.push({ id: "open_spec", label: "Open Spec", className: "btn btn-sm btn-outline-info" });
  }
  if (busy) {
    if (teamPauseState !== "pausing") {
      choices.push({ id: "pause", label: "Pause", className: "btn btn-sm btn-outline-light" });
    }
    return choices;
  }
  const lower = goalText.toLowerCase();
  const isPausedOrBlocked =
    teamPauseState === "paused" ||
    lower.includes("paused") ||
    lower.includes("blocked") ||
    lower.includes("budget_limited");
  choices.push(
    isPausedOrBlocked
      ? { id: "resume", label: "Resume", className: "btn btn-sm btn-primary" }
      : { id: "pause", label: "Pause", className: "btn btn-sm btn-outline-light" },
    { id: "done", label: "Mark Done", className: "btn btn-sm btn-outline-success" },
    { id: "clear", label: "Clear Goal", className: "btn btn-sm btn-outline-danger" },
  );
  return choices;
}

/** Builds action choices for an active `/grill` posture strip badge. */
export function grillBadgeChoices(grillText: string, busy = false): ChoiceButton[] {
  if (busy) {
    return [{ id: "pause", label: "Pause", className: "btn btn-sm btn-outline-light" }];
  }
  const isPaused = grillText.toLowerCase().includes("paused");
  return [
    isPaused
      ? { id: "resume", label: "Resume", className: "btn btn-sm btn-primary" }
      : { id: "pause", label: "Pause", className: "btn btn-sm btn-outline-light" },
    { id: "done", label: "Finish & Write Spec", className: "btn btn-sm btn-outline-success" },
    { id: "clear", label: "Clear Grill", className: "btn btn-sm btn-outline-danger" },
  ];
}

/**
 * Builds a validated ComposerDraftRecord, returning `"empty"` when both text
 * and queue are empty (caller deletes any saved draft) or `"oversize"` when
 * the payload exceeds the 4 MiB cap.
 */
export function buildComposerDraftRecord(
  sessionId: string,
  text: string,
  rawQueue: readonly string[],
  savedAt: string,
  rawChips: readonly ComposerSlashChip[] = [],
  inlineSpans?: readonly InlineChipSpan[],
): { kind: "empty" } | { kind: "oversize" } | { kind: "record"; record: ComposerDraftRecord } {
  const queue = rawQueue
    .filter((t) => t.length > 0)
    .slice(0, MAX_COMPOSER_DRAFT_QUEUE_ITEMS);
  const encodedText =
    inlineSpans !== undefined
      ? encodeInlineComposerDraft(text, inlineSpans)
      : encodeComposerDraftText(text, rawChips);
  if (encodedText === "" && queue.length === 0) {
    return { kind: "empty" };
  }
  let totalBytes = utf8ByteLength(encodedText);
  for (const q of queue) {
    totalBytes += utf8ByteLength(q);
  }
  if (totalBytes > MAX_COMPOSER_DRAFT_BYTES) {
    return { kind: "oversize" };
  }
  return {
    kind: "record",
    record: {
      v: 1,
      key: composerDraftKey(sessionId),
      text: encodedText,
      ...(queue.length > 0 ? { queue } : {}),
      savedAt,
    },
  };
}

/** A shell tool still running owns a live PTY screen patched in place. */
export function isLiveShell(t: { isShell: boolean; state: string }): boolean {
  return t.isShell && t.state === "running";
}

/** A subagent tool still running patches its live status in place so Cancel stays clickable. */
export function isLiveSubagent(t: { isSubagent: boolean; state: string }): boolean {
  return t.isSubagent && t.state === "running";
}

const MODAL_SAFE_SHORTCUT_ACTIONS = new Set<string>(["zoom-in", "zoom-out", "zoom-reset"]);

/**
 * Reports whether a global shortcut or menu action is safe to run while a
 * modal `<dialog open>` is visible. Only non-mutating font-zoom controls pass;
 * workspace/navigation/session/mode shortcuts stay blocked so they cannot
 * mutate state or wipe unsaved edits behind an open modal.
 */
export function isModalSafeShortcutAction(action: string): boolean {
  return MODAL_SAFE_SHORTCUT_ACTIONS.has(action);
}

/** An assistant bubble belonging to the active turn patches reasoning/markdown in place. */
export function isLiveAssistant(
  cur: Pick<SessionViewState, "activeTurnId">,
  item: Extract<TranscriptItem, { kind: "assistant" }>,
): boolean {
  return Boolean(cur.activeTurnId && item.turnId === cur.activeTurnId);
}

/** Deterministic view-state signature for the queued-prompt pill. */
export function computeQueuedSignature(
  sessionId: string,
  queued: readonly QueuedPrompt[],
): string {
  if (!sessionId || queued.length === 0) return "";
  return JSON.stringify([
    sessionId,
    queued.map((q) => [q.text, q.images.length]),
  ]);
}

/** Deterministic view-state signature for the composer attachment chip strip. */
export function computeAttachmentsSignature(images: readonly ContentBlock[]): string {
  if (images.length === 0) return "";
  return JSON.stringify(
    images.map((img, idx) => [
      idx,
      img.type,
      img.mimeType ?? "",
      img.uri ?? "",
      img.text ?? "",
      (img.data ?? "").length,
      (img.data ?? "").slice(0, 16),
    ]),
  );
}

/**
 * Reconciles keyed card elements inside `container` without clearing existing
 * nodes whose keys remain present, preserving focused inputs and in-flight clicks.
 */
export function reconcileKeyedCards<T>(
  container: HTMLElement,
  nodes: Map<string, HTMLElement>,
  items: readonly T[],
  keyOf: (item: T) => string,
  build: (item: T) => HTMLElement,
): void {
  const activeKeys = new Set<string>();
  for (const item of items) {
    activeKeys.add(keyOf(item));
  }
  for (const [key, node] of nodes) {
    if (!activeKeys.has(key)) {
      node.remove();
      nodes.delete(key);
    }
  }
  for (const item of items) {
    const key = keyOf(item);
    if (!nodes.has(key)) {
      const card = build(item);
      nodes.set(key, card);
      container.appendChild(card);
    }
  }
}

/** Collapse key for the local machine's sidebar group (matches the host filter sentinel). */
const LOCAL_HOST_COLLAPSE_KEY = "local";

/** Maps a project's hostId to its persisted server-group collapse key. */
export function hostCollapseKey(hostId: string): string {
  return hostId || LOCAL_HOST_COLLAPSE_KEY;
}

/**
 * Returns the default bottom-bar popover scope for a workspace. When a project
 * workspace is open, Model and System Prompt picks default to `"project"` so
 * multi-project GUI sessions stay isolated from one another; without an open
 * workspace, picks fall back to `"global"`.
 */
export function defaultPopoverScopeForWorkspace(
  wsKey: string,
  pinnedForWs: string,
  currentScope: "global" | "project",
): "global" | "project" {
  if (!wsKey) return "global";
  if (pinnedForWs === wsKey) return currentScope;
  return "project";
}

export type CanonicalMode = "agent" | "plan" | "ask" | "debug" | "team-lead";

/** Reports whether `raw` names one of the five canonical interaction modes. */
export function isCanonicalMode(raw: string | undefined): raw is CanonicalMode {
  const m = (raw ?? "").trim().toLowerCase();
  return m === "agent" || m === "plan" || m === "ask" || m === "debug" || m === "team-lead";
}

/** Normalizes any mode string (including aliases) to one of the five canonical footer modes. */
export function normalizeCanonicalMode(raw: string | undefined): CanonicalMode {
  const m = (raw ?? "").trim().toLowerCase();
  if (m === "team-lead" || m === "teamlead" || m === "lead") return "team-lead";
  return m === "plan" || m === "ask" || m === "debug" ? m : "agent";
}

/** Reports whether a slash op invocation is a `/mode <target>` switch allowed mid-turn. */
export function isMidTurnModeInvoke(op: string, args: string): boolean {
  const normArg = args.trim().toLowerCase();
  return (
    normalizeOpPath(op).toLowerCase() === "mode" &&
    (isCanonicalMode(normArg) || normArg === "lead" || normArg === "teamlead")
  );
}

/**
 * Merges a session's own pending interactions with any bubbled member tool
 * confirmations from `status.team.pendingConfirms`, deduplicating by
 * `interactionId` and preserving the target member's `sessionId` and `memberName`.
 */
export function mergeEffectivePendingInteractions(
  sessionId: string,
  direct: readonly InteractionPayload[],
  teamConfirms?: readonly TeamPendingConfirm[],
): InteractionPayload[] {
  const out: InteractionPayload[] = [];
  const seen = new Set<string>();
  for (const p of direct) {
    if (!p.interactionId || seen.has(p.interactionId)) continue;
    seen.add(p.interactionId);
    out.push(p);
  }
  if (teamConfirms && teamConfirms.length > 0) {
    for (const pc of teamConfirms) {
      const id = pc.interaction.interactionId;
      if (!id || seen.has(id)) continue;
      seen.add(id);
      const targetSid = pc.interaction.sessionId || pc.memberSessionId;
      const memberName = pc.interaction.memberName || pc.memberName;
      out.push({
        ...pc.interaction,
        ...(targetSid && targetSid !== sessionId ? { sessionId: targetSid } : {}),
        ...(memberName ? { memberName } : {}),
      });
    }
  }
  return out;
}

/** Maps built-in provider IDs to their short display IDs (`gemini-apikey` -> `gemini`). */
export function normalizeProviderDisplayId(provider: string | undefined): string {
  const p = (provider ?? "").trim();
  const lower = p.toLowerCase();
  if (lower === "gemini-apikey") return "gemini";
  if (lower === "gemini-vertex") return "vertex";
  if (lower === "gemini-enterprise") return "enterprise";
  return p;
}

/** Matches a `PendingConfig.provider` value (either `providerId` or `displayId`) against an `ActiveModelItem`. */
export function matchesPendingProvider(
  pendingProvider: string | undefined,
  item: Pick<ActiveModelItem, "providerId" | "displayId">,
): boolean {
  const p = (pendingProvider ?? "").trim().toLowerCase();
  if (!p) return false;
  if (p === item.providerId.toLowerCase()) return true;
  const itemDisp = (item.displayId || normalizeProviderDisplayId(item.providerId)).toLowerCase();
  return p === itemDisp || normalizeProviderDisplayId(p).toLowerCase() === itemDisp;
}

export interface DisplayedFooterState {
  liveMode: CanonicalMode;
  pendingMode: CanonicalMode | null;
  composerMode: CanonicalMode;
  orchestratorActive: boolean;
  modelName: string;
  modelEffort: string;
  modelPending: boolean;
  modelTitle: string;
  promptLabel: string;
  promptVariantBadge: string;
  promptPending: boolean;
  promptTitle: string;
}

/**
 * Computes the bottom-bar mode, model/effort, and system-prompt display state
 * from a session handle, overlaying `status.pending` when changes are staged
 * for the next turn while keeping `liveMode` truthful to the active turn.
 */
export function resolveDisplayedFooterState(handle: SessionHandle): DisplayedFooterState {
  const pending = handle.status.pending;
  const liveMode = normalizeCanonicalMode(handle.mode || handle.status.mode);
  const rawPendingMode = (pending?.mode ?? "").trim().toLowerCase();
  const pendingMode: CanonicalMode | null =
    isCanonicalMode(rawPendingMode) && rawPendingMode !== liveMode ? rawPendingMode : null;
  const composerMode: CanonicalMode = pendingMode ?? liveMode;

  const liveProvider = normalizeProviderDisplayId(handle.provider ?? handle.status.provider);
  const liveModel = (handle.model ?? handle.status.model ?? "").trim();
  const liveFull = formatProviderModelLabel(liveProvider, liveModel);
  const liveEffortRaw = (
    handle.status.reasoningEffort ||
    handle.status.defaultReasoningEffort ||
    ""
  ).trim();

  const pendingModelVal = (pending?.model ?? "").trim();
  const pendingProviderVal = normalizeProviderDisplayId(pending?.provider);
  const hasPendingModel = pendingModelVal !== "";
  const hasPendingEffort = pending?.reasoningEffort !== undefined;
  const hasPendingOrchestrator = pending?.orchestrator !== undefined;
  const orchestratorActive = hasPendingOrchestrator
    ? Boolean(pending?.orchestrator)
    : Boolean(handle.status.orchestratorEnabled);
  const orchSummary = (handle.status.orchestratorSummary ?? "").trim();
  const modelPending = hasPendingModel || hasPendingEffort || hasPendingOrchestrator;

  let modelName: string;
  let modelEffort: string;
  let modelTitle: string;
  if (modelPending) {
    const dispProvider = hasPendingModel ? pendingProviderVal || liveProvider : liveProvider;
    const dispModel = hasPendingModel ? pendingModelVal : liveModel;
    const dispFull = formatProviderModelLabel(dispProvider, dispModel);
    modelName = dispFull || "Select Model";
    if (hasPendingEffort) {
      const rawEff = (pending?.reasoningEffort ?? "").trim();
      if (rawEff === "" || rawEff.toLowerCase() === "default") {
        modelEffort = !hasPendingModel
          ? formatEffortLabel(handle.status.defaultReasoningEffort)
          : "";
      } else {
        modelEffort = formatEffortLabel(rawEff);
      }
    } else if (dispProvider === liveProvider && dispModel === liveModel) {
      modelEffort = formatEffortLabel(liveEffortRaw);
    } else {
      modelEffort = "";
    }
    const orchPendingNote = hasPendingOrchestrator
      ? pending?.orchestrator
        ? "Orchestrator queued for next turn"
        : "Single-model mode queued for next turn"
      : "Queued for next turn";
    modelTitle = liveFull
      ? `${orchPendingNote} (currently running ${liveFull})`
      : orchPendingNote;
  } else {
    modelName = liveFull || "Select Model";
    modelEffort = formatEffortLabel(liveEffortRaw);
    if (orchestratorActive) {
      const summaryPart = orchSummary ? ` (${orchSummary})` : "";
      modelTitle = liveFull
        ? `Orchestrator active${summaryPart}. Current: ${liveFull}${modelEffort ? ` (${modelEffort})` : ""}. Click to switch to a single model or configure routes.`
        : `Orchestrator active${summaryPart}. Click to configure routes or switch models.`;
    } else {
      modelTitle = liveFull
        ? `Model: ${liveFull}${modelEffort ? ` (${modelEffort})` : ""}. Click to switch model or reasoning effort.`
        : "Select model and reasoning effort";
    }
  }

  const promptPending =
    pending?.systemPromptId !== undefined ||
    Boolean((pending?.systemPromptDetail ?? "").trim());
  const desc = promptPending
    ? describeSystemPrompt(pending?.systemPromptId, pending?.systemPromptDetail)
    : describeSystemPrompt(handle.status.systemPromptId, handle.status.detail);
  const promptLabel = desc.label;
  const promptVariantBadge =
    desc.variant === "lite" ? "Lite" : desc.variant === "custom" ? "Custom" : "";
  const variantSuffix =
    desc.variant === "lite"
      ? " (Lite)"
      : desc.variant === "custom"
        ? " (Custom)"
        : " (Normal)";
  const promptTitle = promptPending
    ? "Queued for next turn"
    : `System Prompt: ${desc.label}${variantSuffix}`;

  return {
    liveMode,
    pendingMode,
    composerMode,
    orchestratorActive,
    modelName,
    modelEffort,
    modelPending,
    modelTitle,
    promptLabel,
    promptVariantBadge,
    promptPending,
    promptTitle,
  };
}

export interface EffectiveModelPopoverSelection {
  providerId: string;
  model: string;
  effort: string;
  hasPendingEffort: boolean;
  isPending: boolean;
}

/**
 * Resolves the effective `(providerId, model, effort)` to highlight inside the
 * Model popover or advance from in `Ctrl+/`, preferring `status.pending` when a
 * next-turn selection is staged.
 */
export function resolveEffectiveModelPopoverSelection(
  data: Pick<ModelsListResult, "currentProviderId" | "currentModel" | "models">,
  status: StatusSnapshot,
): EffectiveModelPopoverSelection {
  const pending = status.pending;
  const pendingModel = (pending?.model ?? "").trim();
  const hasPendingEffort = pending?.reasoningEffort !== undefined;
  const normalizeStagedEffort = (raw: string | undefined): string => {
    const trimmed = (raw ?? "").trim();
    return trimmed.toLowerCase() === "default" ? "" : trimmed;
  };

  if (pendingModel) {
    const matched = data.models.find(
      (item) =>
        item.model === pendingModel &&
        (!pending?.provider || matchesPendingProvider(pending.provider, item)),
    );
    const providerId =
      matched?.providerId ??
      (pending?.provider ?? "").trim() ??
      (data.currentProviderId ?? "");
    const sameAsLive =
      providerId === (data.currentProviderId ?? "") &&
      pendingModel === (data.currentModel ?? "");
    const effort = hasPendingEffort
      ? normalizeStagedEffort(pending?.reasoningEffort)
      : sameAsLive
        ? (status.reasoningEffort ?? "").trim()
        : "";
    return {
      providerId,
      model: pendingModel,
      effort,
      hasPendingEffort,
      isPending: true,
    };
  }

  if (hasPendingEffort) {
    return {
      providerId: data.currentProviderId ?? "",
      model: data.currentModel ?? "",
      effort: normalizeStagedEffort(pending?.reasoningEffort),
      hasPendingEffort: true,
      isPending: true,
    };
  }

  return {
    providerId: data.currentProviderId ?? "",
    model: data.currentModel ?? "",
    effort: (status.reasoningEffort ?? "").trim(),
    hasPendingEffort: false,
    isPending: false,
  };
}

/**
 * Returns true when `item` already matches the effective Model popover
 * selection (including any mid-turn staged model), so applying a reasoning
 * effort for `item` does not need a preceding `models/select` call.
 */
export function isEffectivePopoverModel(
  data: Pick<ModelsListResult, "currentProviderId" | "currentModel" | "models">,
  status: StatusSnapshot,
  item: Pick<ActiveModelItem, "providerId" | "model">,
): boolean {
  const sel = resolveEffectiveModelPopoverSelection(data, status);
  return item.providerId === sel.providerId && item.model === sel.model;
}

/**
 * Records a newly forked Side Question key into the per-parent tab restore map
 * when the user switched away from `parentSessionId` while `sessionFork` was in
 * flight, so it does not open inside another session's Right Panel and restores
 * cleanly when returning to `parentSessionId`.
 */
export function recordDeferredParentBtwTab(
  stateMap: Map<string, { openKeys: string[]; activeKey: string | null }>,
  parentSessionId: string,
  key: string,
): void {
  if (!parentSessionId || !key) return;
  const existing = stateMap.get(parentSessionId);
  if (existing) {
    if (!existing.openKeys.includes(key)) {
      existing.openKeys.push(key);
    }
    existing.activeKey = key;
    return;
  }
  stateMap.set(parentSessionId, {
    openKeys: [key],
    activeKey: key,
  });
}

const REVERSE_BUILTIN_PROMPT_IDS: Readonly<Record<string, string>> = {
  programmer: "programmer",
  "system administrator": "sysadmin",
  "personal assistant": "personal-assistant",
  "creative assistant": "creative-assistant",
  "team lead": "team-lead",
};

/**
 * Resolves the effective system prompt ID to highlight with `✓` inside the
 * System Prompt popover, preferring `status.pending` when staged.
 */
export function resolveEffectivePromptPopoverId(
  data: Pick<PromptsListResult, "currentId">,
  status: StatusSnapshot,
): string {
  const pending = status.pending;
  if (pending?.systemPromptId !== undefined) {
    const trimmed = pending.systemPromptId.trim();
    if (trimmed !== "" && trimmed.toLowerCase() !== "default") {
      return trimmed;
    }
  }
  if (
    pending?.systemPromptId !== undefined ||
    Boolean((pending?.systemPromptDetail ?? "").trim())
  ) {
    const desc = describeSystemPrompt(pending?.systemPromptId, pending?.systemPromptDetail);
    if (desc.variant === "custom") {
      return desc.label;
    }
    const baseId = REVERSE_BUILTIN_PROMPT_IDS[desc.label.toLowerCase()] ?? "programmer";
    return desc.variant === "lite" ? `${baseId}-lite` : baseId;
  }
  return (data.currentId || status.systemPromptId || "").trim();
}

/** Returns the scope-aware reset action label for the System Prompt popover. */
export function promptResetLabelForScope(scope: "chat" | "project" | "global"): string {
  if (scope === "chat") {
    return "Clear Chat Override (Inherit Default)";
  }
  return scope === "project"
    ? "Clear Project Override (Use Global)"
    : "Reset Global to Default";
}

export function planStatusLabel(status: PlanCardStatus): string {
  switch (status) {
    case "proceeded":
      return "Proceeded";
    case "feedback":
      return "Feedback sent";
    case "superseded":
      return "Superseded";
    default:
      return "Pending";
  }
}

export function createDocIconSvg(className: string): SVGSVGElement {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "15");
  svg.setAttribute("height", "15");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.4");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", className);

  const page = document.createElementNS(ns, "path");
  page.setAttribute("d", "M4 2.25h5.25L12.75 5.75v8a1 1 0 0 1-1 1h-7.75a1 1 0 0 1-1-1v-10.5a1 1 0 0 1 1-1Z");
  const fold = document.createElementNS(ns, "path");
  fold.setAttribute("d", "M9.25 2.25v3.5h3.5");
  const l1 = document.createElementNS(ns, "path");
  l1.setAttribute("d", "M5.5 8.25h5");
  const l2 = document.createElementNS(ns, "path");
  l2.setAttribute("d", "M5.5 10.75h3.5");

  svg.append(page, fold, l1, l2);
  return svg;
}

/** Crisp 14px routing-nodes icon for the Orchestrator badge and popover row. */
export function createOrchestratorIconSvg(className = ""): SVGSVGElement {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "13");
  svg.setAttribute("height", "13");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.45");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  if (className) svg.setAttribute("class", className);

  const cTop = document.createElementNS(ns, "circle");
  cTop.setAttribute("cx", "3.25");
  cTop.setAttribute("cy", "8");
  cTop.setAttribute("r", "1.75");
  const cRightTop = document.createElementNS(ns, "circle");
  cRightTop.setAttribute("cx", "12.75");
  cRightTop.setAttribute("cy", "3.75");
  cRightTop.setAttribute("r", "1.75");
  const cRightBot = document.createElementNS(ns, "circle");
  cRightBot.setAttribute("cx", "12.75");
  cRightBot.setAttribute("cy", "12.25");
  cRightBot.setAttribute("r", "1.75");
  const branchTop = document.createElementNS(ns, "path");
  branchTop.setAttribute("d", "M5 7.25 C7.5 7.25, 7.5 3.75, 11 3.75");
  const branchBot = document.createElementNS(ns, "path");
  branchBot.setAttribute("d", "M5 8.75 C7.5 8.75, 7.5 12.25, 11 12.25");

  svg.append(branchTop, branchBot, cTop, cRightTop, cRightBot);
  return svg;
}

/** Crisp 14px sliders/configure icon for opening Modes & Subagents from the Model popover. */
export function createGearIconSvg(className = ""): SVGSVGElement {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "14");
  svg.setAttribute("height", "14");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.4");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  if (className) svg.setAttribute("class", className);

  const l1 = document.createElementNS(ns, "path");
  l1.setAttribute("d", "M2.5 4.25h11");
  const c1 = document.createElementNS(ns, "circle");
  c1.setAttribute("cx", "6");
  c1.setAttribute("cy", "4.25");
  c1.setAttribute("r", "1.5");
  c1.setAttribute("fill", "var(--sag-bg-elevated, #1d1a28)");
  const l2 = document.createElementNS(ns, "path");
  l2.setAttribute("d", "M2.5 11.75h11");
  const c2 = document.createElementNS(ns, "circle");
  c2.setAttribute("cx", "10.5");
  c2.setAttribute("cy", "11.75");
  c2.setAttribute("r", "1.5");
  c2.setAttribute("fill", "var(--sag-bg-elevated, #1d1a28)");

  svg.append(l1, c1, l2, c2);
  return svg;
}

/**
 * Returns true when an RPC error is the daemon's ErrCodeUnknownSession (-32002),
 * which occurs when deleting a live chat that never persisted a JSONL file on
 * disk (such as a temporary chat or an empty new chat).
 */
export function isUnknownSessionError(err: unknown): boolean {
  if (err && typeof err === "object" && "code" in err && err.code === -32002) {
    return true;
  }
  const msg = formatError(err);
  return msg.includes("-32002") || /unknown session/i.test(msg);
}

export interface WorkspaceLinkInput {
  kind: "rel" | "abs";
  path: string;
  workspaceRoot: string;
}

export type WorkspaceLinkResolution =
  | { ok: true; relPath: string }
  | { ok: false; reason: "no_workspace" | "outside_workspace" | "invalid_path" };

function normalizeWorkspacePathForCompare(raw: string): string {
  return raw.replace(/\\/g, "/").replace(/\/+$/, "");
}

/**
 * Resolves a clicked Markdown file link strictly inside `workspaceRoot`.
 * Relative paths are checked against `..` traversal; absolute paths (including
 * decoded `file://` URLs) must lie under `workspaceRoot + "/"` and are stripped
 * to a workspace-relative path before touching `fsClient`.
 */
export function resolveWorkspaceLinkTarget(
  input: WorkspaceLinkInput,
): WorkspaceLinkResolution {
  const rootNorm = normalizeWorkspacePathForCompare(input.workspaceRoot.trim());
  if (!rootNorm) {
    return { ok: false, reason: "no_workspace" };
  }

  const raw = input.path.trim().replace(/\\/g, "/");
  if (!raw) {
    return { ok: false, reason: "invalid_path" };
  }

  if (input.kind === "rel") {
    let rel = raw;
    while (rel.startsWith("./")) {
      rel = rel.slice(2);
    }
    rel = rel.replace(/\/+$/, "");
    if (!rel || rel.startsWith("/")) {
      return { ok: false, reason: "invalid_path" };
    }
    const segs = rel.split("/");
    if (segs.some((s) => s === "" || s === "." || s === "..")) {
      return { ok: false, reason: "invalid_path" };
    }
    return { ok: true, relPath: rel };
  }

  const absNorm = raw.replace(/\/+/g, "/").replace(/\/+$/, "");
  const isWin = /^[a-zA-Z]:\//.test(rootNorm);
  const rootCmp = isWin ? rootNorm.toLowerCase() : rootNorm;
  const absCmp = isWin ? absNorm.toLowerCase() : absNorm;
  const prefix = rootCmp.endsWith("/") ? rootCmp : `${rootCmp}/`;
  if (!absCmp.startsWith(prefix)) {
    return { ok: false, reason: "outside_workspace" };
  }
  const rel = absNorm.slice(prefix.length).replace(/^\/+|\/+$/g, "");
  if (!rel) {
    return { ok: false, reason: "invalid_path" };
  }
  const segs = rel.split("/");
  if (segs.some((s) => s === "" || s === "." || s === "..")) {
    return { ok: false, reason: "invalid_path" };
  }
  return { ok: true, relPath: rel };
}
