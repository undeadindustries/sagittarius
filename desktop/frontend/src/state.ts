import type { QueuedPrompt } from "./composer.ts";
import { formatToolDisplay, looksLikeUnifiedDiff } from "./format.ts";
import { parsePlanResponse } from "./plan_card.ts";
import type {
  DaemonEvent,
  InteractionPayload,
  PlanCard,
  SessionHandle,
  SessionSnapshotResult,
  StatusSnapshot,
} from "./types.ts";

export interface ToolCallView {
  id: string;
  toolName: string;
  displayName: string;
  mcpServer: string;
  badge: string;
  summary: string;
  liveStatus: string;
  state: "running" | "done" | "error";
  output: string;
  /**
   * Bumped on every output change. PTY frames replace the screen and can keep
   * the same length, so renderers key live updates on this, not output.length.
   */
  outputRev: number;
  resultText: string;
  diff: string;
  exitCode?: number;
  isShell: boolean;
  isSubagent: boolean;
}

export type TranscriptItem =
  | { kind: "user"; id: string; text: string; imageCount: number }
  | { kind: "assistant"; id: string; turnId: string; reasoning: string; text: string }
  | { kind: "tool"; id: string; turnId: string; tool: ToolCallView }
  | { kind: "plan"; id: string; turnId: string; toolCallId: string; plan: PlanCard }
  | { kind: "plan_proceed"; id: string; plan: PlanCard; text: string }
  | { kind: "plan_feedback"; id: string; plan: PlanCard; text: string }
  | { kind: "info"; id: string; text: string }
  | { kind: "error"; id: string; text: string }
  | { kind: "diff"; id: string; text: string };

export interface ResolvedInteractionNote {
  interactionId: string;
  decision: string;
  by: string;
}

export interface SessionViewState {
  handle: SessionHandle;
  latestSeq: number;
  activeTurnId: string;
  completedTurnIds: Set<string>;
  showThinkingOverride: boolean | null;
  pendingOpLabel: string;
  pendingOpStartedAtMs: number;
  turnStartedAtMs: number;
  lastTextDeltaAtMs: number;
  stepThinking: string;
  items: TranscriptItem[];
  pendingInteractions: InteractionPayload[];
  resolvedNotes: ResolvedInteractionNote[];
  needsResync: boolean;
  nextLocalId: number;
  /** Prompts typed while a turn ran; they flush as one turn on turn_done. */
  queued: QueuedPrompt[];
  /** When the user pressed Stop for the active turn (0 when not cancelling). */
  cancelRequestedAtMs: number;
  /**
   * Turn the user force-stopped. The daemon may still be draining it, so its
   * late stream events are dropped instead of reviving the busy state.
   */
  abandonedTurnId: string;
}

const MAX_COMPLETED_TURN_IDS = 64;

function recordCompletedTurn(state: SessionViewState, turnId: string): void {
  if (!turnId) return;
  if (state.completedTurnIds.has(turnId)) {
    state.completedTurnIds.delete(turnId);
  }
  state.completedTurnIds.add(turnId);
  while (state.completedTurnIds.size > MAX_COMPLETED_TURN_IDS) {
    const oldest = state.completedTurnIds.values().next().value;
    if (oldest === undefined) break;
    state.completedTurnIds.delete(oldest);
  }
}

function isTurnStreamEvent(type: string): boolean {
  switch (type) {
    case "text":
    case "reasoning":
    case "thinking_budget":
    case "tool_start":
    case "tool_output":
    case "tool_result":
    case "plan_ready":
    case "interaction_request":
      return true;
    default:
      return false;
  }
}

export interface EventSideEffects {
  resyncSessionId?: string;
  openDialog?: string;
  copyToClipboard?: string;
  themeChanged?: string;
  sessionClosed?: string;
  settingsChanged?: boolean;
  planReady?: { sessionId: string; path: string };
  /** Set when the daemon wiped the transcript (/clear, /chat resume). */
  scrollbackReset?: boolean;
}

export function createSessionState(handle: SessionHandle): SessionViewState {
  return {
    handle: { ...handle, status: { ...handle.status } },
    latestSeq: handle.latestSeq,
    activeTurnId: "",
    completedTurnIds: new Set<string>(),
    showThinkingOverride: null,
    pendingOpLabel: "",
    pendingOpStartedAtMs: 0,
    turnStartedAtMs: 0,
    lastTextDeltaAtMs: 0,
    stepThinking: "",
    items: [],
    pendingInteractions: [],
    resolvedNotes: [],
    needsResync: false,
    nextLocalId: 1,
    queued: [],
    cancelRequestedAtMs: 0,
    abandonedTurnId: "",
  };
}

export function effectiveShowThinking(state: SessionViewState): boolean {
  return state.showThinkingOverride ?? Boolean(state.handle.status.showThinking);
}

export function applySnapshotToSession(
  prev: SessionViewState | undefined,
  snap: SessionSnapshotResult,
): SessionViewState {
  const next = createSessionState(snap.session);
  next.latestSeq = snap.latestSeq;
  const snapTurn = snap.activeTurn ?? "";
  // Keep ignoring a force-stopped turn only while the daemon still runs it;
  // once the snapshot shows it gone, its turn_done was missed, so forget it.
  const prevAbandoned = prev?.abandonedTurnId ?? "";
  next.abandonedTurnId = prevAbandoned && snapTurn === prevAbandoned ? prevAbandoned : "";
  next.activeTurnId = snapTurn === next.abandonedTurnId ? "" : snapTurn;
  next.cancelRequestedAtMs = next.activeTurnId ? (prev?.cancelRequestedAtMs ?? 0) : 0;
  next.queued = prev ? [...prev.queued] : [];
  next.completedTurnIds = new Set<string>(prev?.completedTurnIds ?? []);
  next.showThinkingOverride = prev?.showThinkingOverride ?? null;
  next.turnStartedAtMs = next.activeTurnId ? Date.now() : 0;
  next.pendingInteractions = snap.pending ? [...snap.pending] : [];
  next.nextLocalId = (prev?.nextLocalId ?? 1) + 1;

  for (const entry of snap.transcript) {
    const id = `snap-${next.nextLocalId++}`;
    if (entry.role === "plan" && entry.plan) {
      next.items.push({
        kind: "plan",
        id,
        turnId: "",
        toolCallId: "",
        plan: { ...entry.plan },
      });
    } else if (entry.role === "plan_proceed" && entry.plan) {
      next.items.push({
        kind: "plan_proceed",
        id,
        plan: { ...entry.plan },
        text: entry.text,
      });
    } else if (entry.role === "plan_feedback" && entry.plan) {
      next.items.push({
        kind: "plan_feedback",
        id,
        plan: { ...entry.plan },
        text: entry.text,
      });
    } else if (entry.role === "assistant") {
      next.items.push({
        kind: "assistant",
        id,
        turnId: "",
        reasoning: "",
        text: entry.text,
      });
    } else if (entry.role === "info") {
      next.items.push({ kind: "info", id, text: entry.text });
    } else {
      const parsed = parsePlanResponse(entry.text);
      if (parsed) {
        next.items.push({
          kind: parsed.kind === "feedback" ? "plan_feedback" : "plan_proceed",
          id,
          plan: parsed.card,
          text: entry.text,
        });
      } else {
        next.items.push({ kind: "user", id, text: entry.text, imageCount: 0 });
      }
    }
  }
  return next;
}

export function activateTurn(
  state: SessionViewState,
  turnId: string,
  nowMs = Date.now(),
): void {
  if (!turnId || state.completedTurnIds.has(turnId)) {
    return;
  }
  state.activeTurnId = turnId;
  state.turnStartedAtMs = nowMs;
  state.lastTextDeltaAtMs = 0;
  state.stepThinking = "";
  state.cancelRequestedAtMs = 0;
}

/**
 * Stops waiting for the active turn without the daemon's confirmation (the
 * GUI counterpart of the TUI's second Esc). Running tool cards settle, and
 * the turn's late events are ignored until its turn_done arrives. Returns
 * false when no turn is active.
 */
export function abandonTurn(state: SessionViewState): boolean {
  if (!state.activeTurnId) return false;
  state.abandonedTurnId = state.activeTurnId;
  recordCompletedTurn(state, state.activeTurnId);
  state.activeTurnId = "";
  state.turnStartedAtMs = 0;
  state.lastTextDeltaAtMs = 0;
  state.stepThinking = "";
  state.cancelRequestedAtMs = 0;
  state.pendingInteractions = [];
  for (const item of state.items) {
    if (item.kind === "tool" && item.tool.state === "running") {
      item.tool.state = "error";
    }
  }
  state.items.push({
    kind: "info",
    id: `abandon-${state.nextLocalId++}`,
    text: "Stopped waiting for the turn.",
  });
  return true;
}

export function appendOptimisticUserItem(
  state: SessionViewState,
  text: string,
  imageCount: number,
): string {
  const id = `local-${state.nextLocalId++}`;
  state.items.push({
    kind: "user",
    id,
    text,
    imageCount,
  });
  return id;
}

export function removeTranscriptItem(state: SessionViewState, id: string): void {
  const idx = state.items.findIndex((it) => it.id === id);
  if (idx >= 0) {
    state.items.splice(idx, 1);
  }
}

export function appendLocalUserTurn(
  state: SessionViewState,
  text: string,
  imageCount: number,
  turnId: string,
  nowMs = Date.now(),
): void {
  appendOptimisticUserItem(state, text, imageCount);
  activateTurn(state, turnId, nowMs);
}

function findOrCreateStreamingAssistant(
  state: SessionViewState,
  turnId: string,
): Extract<TranscriptItem, { kind: "assistant" }> {
  const last = state.items[state.items.length - 1];
  if (last && last.kind === "assistant" && last.turnId === turnId) {
    return last;
  }
  const created: Extract<TranscriptItem, { kind: "assistant" }> = {
    kind: "assistant",
    id: `asst-${state.nextLocalId++}`,
    turnId,
    reasoning: "",
    text: "",
  };
  state.items.push(created);
  return created;
}

function findToolItem(
  state: SessionViewState,
  toolCallId: string,
): Extract<TranscriptItem, { kind: "tool" }> | undefined {
  for (let i = state.items.length - 1; i >= 0; i--) {
    const it = state.items[i];
    if (it && it.kind === "tool" && it.tool.id === toolCallId) {
      return it;
    }
  }
  return undefined;
}

function updateStatus(handle: SessionHandle, status: StatusSnapshot): void {
  handle.status = { ...status };
  if (status.mode) {
    handle.mode = status.mode;
  }
  if (status.provider) {
    handle.provider = status.provider;
  }
  if (status.model) {
    handle.model = status.model;
  }
}

export function applyDaemonEvent(
  state: SessionViewState,
  ev: DaemonEvent,
  nowMs = Date.now(),
): EventSideEffects {
  const effects: EventSideEffects = {};

  if (ev.type === "resync_required") {
    state.needsResync = true;
    if (ev.sessionId) {
      effects.resyncSessionId = ev.sessionId;
    }
    return effects;
  }

  if (ev.seq !== undefined && ev.seq > 0) {
    if (ev.seq <= state.latestSeq) {
      return effects;
    }
    state.latestSeq = ev.seq;
  }

  if (
    ev.turnId &&
    ev.turnId === state.abandonedTurnId &&
    isTurnStreamEvent(ev.type)
  ) {
    return effects;
  }

  const turnId = ev.turnId ?? state.activeTurnId;
  if (
    ev.turnId &&
    state.activeTurnId === "" &&
    isTurnStreamEvent(ev.type) &&
    !state.completedTurnIds.has(ev.turnId)
  ) {
    state.activeTurnId = ev.turnId;
    state.turnStartedAtMs = nowMs;
  }

  switch (ev.type) {
    case "text": {
      if (ev.text) {
        const block = findOrCreateStreamingAssistant(state, turnId);
        block.text += ev.text;
        state.lastTextDeltaAtMs = nowMs;
        state.stepThinking = "";
      }
      break;
    }
    case "reasoning": {
      if (ev.text) {
        const block = findOrCreateStreamingAssistant(state, turnId);
        block.reasoning += ev.text;
        state.stepThinking += ev.text;
      }
      break;
    }
    case "thinking_budget": {
      state.stepThinking = "";
      const lastItem = state.items[state.items.length - 1];
      if (
        lastItem &&
        lastItem.kind === "assistant" &&
        lastItem.turnId === turnId &&
        lastItem.text === ""
      ) {
        state.items.pop();
      }
      const trimmedBudget = (ev.text ?? "").trim();
      if (trimmedBudget) {
        state.items.push({
          kind: "info",
          id: `info-${state.nextLocalId++}`,
          text: trimmedBudget,
        });
      }
      break;
    }
    case "tool_start": {
      state.stepThinking = "";
      const callId = ev.toolCallId || `tool-${state.nextLocalId++}`;
      const name = ev.toolName || "tool";
      const disp = formatToolDisplay(name, callId);
      const existing = findToolItem(state, callId);
      if (existing) {
        if (ev.badge) existing.tool.badge = ev.badge;
        if (!existing.tool.summary && ev.text) {
          existing.tool.summary = ev.text.trim();
        }
      } else {
        const toolView: ToolCallView = {
          id: callId,
          toolName: name,
          displayName: disp.displayName,
          mcpServer: disp.mcpServer,
          badge: ev.badge ?? "",
          summary: (ev.text ?? "").trim(),
          liveStatus: "",
          state: "running",
          output: "",
          outputRev: 0,
          resultText: "",
          diff: ev.diff ?? "",
          isShell: disp.isShell,
          isSubagent: disp.isSubagent,
        };
        state.items.push({
          kind: "tool",
          id: `tool-item-${callId}`,
          turnId,
          tool: toolView,
        });
      }
      break;
    }
    case "tool_output":
    case "shell_output": {
      const callId = ev.toolCallId ?? ev.procId ?? "";
      const existing = callId ? findToolItem(state, callId) : undefined;
      if (existing) {
        if (existing.tool.isSubagent && ev.type === "tool_output") {
          existing.tool.liveStatus = (ev.text ?? "").trim();
        } else if (existing.tool.isShell && ev.type === "tool_output") {
          // Shell emulator frames replace the rendered screen snapshot cleanly.
          existing.tool.output = ev.text ?? "";
        } else {
          existing.tool.output += ev.text ?? "";
        }
        existing.tool.outputRev++;
        if (ev.badge) existing.tool.badge = ev.badge;
      }
      break;
    }
    case "plan_ready": {
      if (ev.plan) {
        const callId = ev.toolCallId ?? "";
        const planCopy: PlanCard = { ...ev.plan };
        const replaceIdx = callId
          ? state.items.findIndex(
              (it) => it.kind === "tool" && it.tool.id === callId,
            )
          : -1;
        if (replaceIdx >= 0) {
          const prevItem = state.items[replaceIdx];
          state.items[replaceIdx] = {
            kind: "plan",
            id: prevItem ? prevItem.id : `plan-${state.nextLocalId++}`,
            turnId: ev.turnId ?? "",
            toolCallId: callId,
            plan: planCopy,
          };
        } else {
          state.items.push({
            kind: "plan",
            id: `plan-${state.nextLocalId++}`,
            turnId: ev.turnId ?? "",
            toolCallId: callId,
            plan: planCopy,
          });
        }
        effects.planReady = {
          sessionId: state.handle.sessionId,
          path: planCopy.path,
        };
      }
      break;
    }
    case "tool_result": {
      const callId = ev.toolCallId ?? "";
      const existing = callId ? findToolItem(state, callId) : undefined;
      if (existing) {
        existing.tool.state = ev.isError ? "error" : "done";
        if (ev.text) existing.tool.resultText = ev.text;
        if (ev.diff) existing.tool.diff = ev.diff;
        if (ev.badge) existing.tool.badge = ev.badge;
        if (ev.exitCode !== undefined) existing.tool.exitCode = ev.exitCode;
      }
      break;
    }
    case "info": {
      const trimmed = (ev.text ?? "").trim();
      if (trimmed) {
        state.items.push({
          kind: "info",
          id: `info-${state.nextLocalId++}`,
          text: trimmed,
        });
      }
      break;
    }
    case "error": {
      const trimmed = (ev.text ?? "").trim();
      if (trimmed) {
        state.items.push({
          kind: "error",
          id: `err-${state.nextLocalId++}`,
          text: trimmed,
        });
      }
      break;
    }
    case "scrollback_reset": {
      state.items = [];
      effects.scrollbackReset = true;
      break;
    }
    case "scrollback": {
      const text = ev.text ?? "";
      if (ev.scrollbackRole === "plan_proceed" && ev.plan) {
        state.items.push({
          kind: "plan_proceed",
          id: `sb-${state.nextLocalId++}`,
          plan: { ...ev.plan },
          text,
        });
      } else if (ev.scrollbackRole === "plan_feedback" && ev.plan) {
        state.items.push({
          kind: "plan_feedback",
          id: `sb-${state.nextLocalId++}`,
          plan: { ...ev.plan },
          text,
        });
      } else if (looksLikeUnifiedDiff(text)) {
        state.items.push({
          kind: "diff",
          id: `diff-${state.nextLocalId++}`,
          text,
        });
      } else if (ev.scrollbackRole === "assistant") {
        state.items.push({
          kind: "assistant",
          id: `sb-${state.nextLocalId++}`,
          turnId: "",
          reasoning: "",
          text,
        });
      } else if (ev.scrollbackRole === "user") {
        const parsed = parsePlanResponse(text);
        if (parsed) {
          state.items.push({
            kind: parsed.kind === "feedback" ? "plan_feedback" : "plan_proceed",
            id: `sb-${state.nextLocalId++}`,
            plan: parsed.card,
            text,
          });
        } else {
          // Replayed user turns (/chat resume, /chat load) render as "You"
          // bubbles, matching the TUI's scrollback.
          state.items.push({
            kind: "user",
            id: `sb-${state.nextLocalId++}`,
            text,
            imageCount: 0,
          });
        }
      } else {
        state.items.push({
          kind: "info",
          id: `sb-${state.nextLocalId++}`,
          text,
        });
      }
      break;
    }
    case "status": {
      if (ev.status) {
        updateStatus(state.handle, ev.status);
        // The optimistic thinking toggle only bridges the settings round
        // trip; once the daemon reports the same value, defer to it so later
        // /settings or other-client changes show up.
        if (
          state.showThinkingOverride !== null &&
          Boolean(ev.status.showThinking) === state.showThinkingOverride
        ) {
          state.showThinkingOverride = null;
        }
      }
      break;
    }
    case "interaction_request": {
      if (ev.interaction) {
        const id = ev.interaction.interactionId;
        const idx = state.pendingInteractions.findIndex(
          (p) => p.interactionId === id,
        );
        if (idx >= 0) {
          state.pendingInteractions[idx] = ev.interaction;
        } else {
          state.pendingInteractions.push(ev.interaction);
        }
      }
      break;
    }
    case "interaction_resolved": {
      const id = ev.interactionId ?? "";
      state.pendingInteractions = state.pendingInteractions.filter(
        (p) => p.interactionId !== id,
      );
      if (id) {
        state.resolvedNotes.push({
          interactionId: id,
          decision: ev.decision ?? "",
          by: ev.by ?? "",
        });
        const by = ev.by ?? "";
        if (by && by !== "canceled" && by !== "closed") {
          state.items.push({
            kind: "info",
            id: `res-${state.nextLocalId++}`,
            text: formatInteractionResolved(ev.decision ?? "", by),
          });
        }
      }
      break;
    }
    case "turn_done": {
      const doneId = ev.turnId || state.activeTurnId;
      if (doneId) {
        recordCompletedTurn(state, doneId);
      }
      if (ev.turnId && ev.turnId === state.abandonedTurnId) {
        // The force-stopped turn finally drained; nothing else to settle.
        state.abandonedTurnId = "";
        break;
      }
      state.cancelRequestedAtMs = 0;
      if (!ev.turnId || ev.turnId === state.activeTurnId) {
        state.activeTurnId = "";
        state.turnStartedAtMs = 0;
        state.lastTextDeltaAtMs = 0;
        state.stepThinking = "";
      }
      for (const item of state.items) {
        if (item.kind === "tool" && item.tool.state === "running") {
          item.tool.state = "done";
        }
      }
      break;
    }
    case "open_dialog": {
      if (ev.dialog) {
        effects.openDialog = ev.dialog;
      }
      break;
    }
    case "copy_to_clipboard": {
      if (ev.text !== undefined) {
        effects.copyToClipboard = ev.text;
      }
      break;
    }
    case "theme_changed": {
      if (ev.text) {
        effects.themeChanged = ev.text;
      }
      break;
    }
    case "settings_changed": {
      effects.settingsChanged = true;
      break;
    }
    case "remote_state": {
      if (ev.hostId) {
        state.handle.hostId = ev.hostId;
        state.handle.status = {
          ...state.handle.status,
          hostId: ev.hostId,
          ...(ev.hostState !== undefined ? { hostState: ev.hostState } : {}),
        };
      }
      break;
    }
    case "session_closed": {
      state.activeTurnId = "";
      state.turnStartedAtMs = 0;
      state.lastTextDeltaAtMs = 0;
      state.stepThinking = "";
      state.pendingInteractions = [];
      if (ev.sessionId) {
        effects.sessionClosed = ev.sessionId;
      }
      break;
    }
    default:
      break;
  }

  return effects;
}

/**
 * Formats an interaction_resolved banner in plain language while preserving
 * non-desktop peer attribution (e.g. TUI or Google Chat).
 */
export function formatInteractionResolved(decision: string, by: string): string {
  let label: string;
  switch (decision) {
    case "once":
      label = "Approved once";
      break;
    case "session":
      label = "Approved for this session";
      break;
    case "always":
      label = "Approved always";
      break;
    case "deny":
      label = "Denied";
      break;
    default:
      label = decision ? `Answered: ${decision}` : "Interaction resolved";
      break;
  }
  const peer = by && !by.startsWith("desktop-") ? ` (via ${by})` : "";
  return `${label}${peer}.`;
}
