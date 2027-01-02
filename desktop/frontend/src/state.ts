import type { QueuedPrompt } from "./composer.ts";
import { formatToolDisplay, looksLikeUnifiedDiff } from "./format.ts";
import { parsePlanResponse, pendingPlanId } from "./plan_card.ts";
import type {
  DaemonEvent,
  InteractionPayload,
  PlanCard,
  SessionHandle,
  SessionHistoryResult,
  SessionSnapshotResult,
  SessionSummary,
  StatusSnapshot,
  ToolImagePreview,
  TranscriptEntry,
  TranscriptTool,
  TurnAnchor,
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
  images?: ToolImagePreview[];
  isShell: boolean;
  isSubagent: boolean;
}

export type TranscriptItem =
  | { kind: "user"; id: string; text: string; imageCount: number; origin?: string; turn?: number; messageId?: string }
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
  /** Per-window client identifier so self-echo is suppressed without hiding pop-out or peer prompts. */
  selfClientId: string;
  latestSeq: number;
  /** Latest sequence incorporated into a full transcript snapshot (applySnapshotToSession). */
  snapshotSeq: number;
  /** Latest sequence reflected in handle.status so status-only snapshots never advance latestSeq or regress status. */
  statusSeq: number;
  /** Out-of-order turn stream events dropped since the last full snapshot or turn_done. */
  droppedStreamEvents: number;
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
  /** Subagent tool call IDs whose Cancel Subagent button has been pressed. */
  cancellingSubagentIds: Set<string>;
  /**
   * Turn the user force-stopped. The daemon may still be draining it, so its
   * late stream events are dropped instead of reviving the busy state.
   */
  abandonedTurnId: string;
  /**
   * Absolute transcript index of the oldest loaded history row. Anything
   * above it is fetched on demand with session/history; 0 means the whole
   * chat is loaded (or the daemon predates paging).
   */
  historyStart: number;
  /** Transcript length reported with the last snapshot or history page. */
  historyTotal: number;
  /** Full-conversation turn anchors from session/snapshot for the turn rail & sticky prompt bar. */
  turnAnchors: TurnAnchor[];
  /** True while a history page request is in flight (single-flight guard). */
  loadingHistory: boolean;
  /** True when the most recent turn emitted an error event. */
  lastTurnErrored: boolean;
  /** Timestamp (ms) when the session's SSH host entered connecting/reconnecting (0 otherwise). */
  hostReconnectStartedAtMs: number;
  /** Last error reported on a remote_state event for this session's SSH host. */
  hostLastError: string;
  /** True after an idle SSH reconnect gave up so the working slot can show "Cannot reach <endpoint>". */
  hostUnreachableNotice: boolean;
}

export interface WorkingIndicatorState {
  visible: boolean;
  spinning: boolean;
  isError: boolean;
  text: string;
}

/** Returns true when an SSH host connection state is actively connecting or reconnecting. */
export function isHostReconnectingState(hostState: string | undefined): boolean {
  const st = (hostState ?? "").trim().toLowerCase();
  return st === "reconnecting" || st === "connecting";
}

function syncHostStateTransition(
  state: SessionViewState,
  nextState: string | undefined,
  errText?: string,
  nowMs = Date.now(),
): void {
  const prev = (state.handle.status.hostState ?? "").trim().toLowerCase();
  const next = (nextState ?? "").trim().toLowerCase();
  if (isHostReconnectingState(next)) {
    if (state.hostReconnectStartedAtMs === 0) {
      state.hostReconnectStartedAtMs = nowMs;
    }
    state.hostUnreachableNotice = false;
  } else if (next === "ready") {
    state.hostReconnectStartedAtMs = 0;
    state.hostLastError = "";
    state.hostUnreachableNotice = false;
  } else if (next === "down") {
    const wasReconnecting = isHostReconnectingState(prev) || state.hostReconnectStartedAtMs > 0;
    state.hostReconnectStartedAtMs = 0;
    if (errText !== undefined && errText.trim() !== "") {
      state.hostLastError = errText.trim();
    }
    if (wasReconnecting && !state.activeTurnId) {
      state.hostUnreachableNotice = true;
    }
  } else if (next === "idle" || next === "") {
    state.hostReconnectStartedAtMs = 0;
    state.hostUnreachableNotice = false;
  }
}

/**
 * Computes the single-line activity indicator rendered above the composer
 * (where "Working…" appears). Surfaces SSH reconnections in-place during
 * idle drops, prompt submission, and active turns (even when a tool is
 * blocked on SSH), and shows a quiet non-spinning "Cannot reach <endpoint>"
 * notice when an idle background reconnect exhausts its retries.
 */
/**
 * Formats an elapsed duration in whole seconds for the activity indicator
 * ("Working…", "Pursuing goal…", etc.): `42s`, `3m 12s`, `1h 05m`.
 */
export function formatTurnElapsedSec(secs: number): string {
  const s = Number.isFinite(secs) && secs > 0 ? Math.floor(secs) : 0;
  if (s < 60) return `${s}s`;
  if (s < 3600) {
    return `${Math.floor(s / 60)}m ${s % 60}s`;
  }
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  return `${h}h ${String(m).padStart(2, "0")}m`;
}

function parseSnapshotTurnStartedAtMs(raw: string | undefined, nowMs: number): number {
  if (!raw) return 0;
  const parsed = Date.parse(raw);
  if (!Number.isFinite(parsed) || parsed <= 0) return 0;
  // Clamp to nowMs so minor clock skew on a remote daemon never yields negative elapsed time.
  return Math.min(parsed, nowMs);
}

/**
 * Resolves the authoritative start timestamp (epoch ms) for an active turn
 * when applying a session snapshot: prefers the daemon's RFC3339
 * `activeTurnStartedAt`, falls back to the previous view's timestamp for the
 * same turn ID (older daemons), and finally `nowMs`.
 */
export function resolveSnapshotTurnStartedAtMs(
  snap: Pick<SessionSnapshotResult, "activeTurnStartedAt">,
  prev: Pick<SessionViewState, "activeTurnId" | "turnStartedAtMs"> | undefined,
  activeTurnId: string,
  nowMs = Date.now(),
): number {
  if (!activeTurnId) return 0;
  const fromDaemon = parseSnapshotTurnStartedAtMs(snap.activeTurnStartedAt, nowMs);
  if (fromDaemon > 0) return fromDaemon;
  if (prev && prev.activeTurnId === activeTurnId && prev.turnStartedAtMs > 0) {
    return Math.min(prev.turnStartedAtMs, nowMs);
  }
  return nowMs;
}

export function resolveWorkingIndicator(
  cur: SessionViewState | undefined,
  endpointName: string,
  nowMs: number,
): WorkingIndicatorState {
  const hidden: WorkingIndicatorState = { visible: false, spinning: false, isError: false, text: "" };
  if (!cur) {
    return hidden;
  }

  const hostId = (cur.handle.hostId ?? cur.handle.status.hostId ?? "").trim();
  const hostState = (cur.handle.status.hostState ?? "").trim().toLowerCase();
  const hasRemoteHost = hostId !== "";
  const targetName = endpointName.trim() || hostId || "remote host";
  const remoteReconnecting = hasRemoteHost && isHostReconnectingState(hostState);

  if (!cur.activeTurnId && cur.pendingOpLabel) {
    const started = cur.pendingOpStartedAtMs || nowMs;
    const secs = Math.max(0, Math.floor((nowMs - started) / 1000));
    const label = remoteReconnecting
      ? `Reconnecting to ${targetName}…`
      : cur.pendingOpLabel;
    return { visible: true, spinning: true, isError: false, text: `${label} (${secs}s)` };
  }

  const isPausing = cur.handle.status.team?.pauseState === "pausing";
  if (isPausing) {
    const waitingOn = (cur.handle.status.team?.pauseWaitingOn ?? "").trim();
    const text = waitingOn
      ? `Pausing — waiting on ${waitingOn}…`
      : "Pausing after current step…";
    return {
      visible: true,
      spinning: true,
      isError: false,
      text,
    };
  }

  if (cur.activeTurnId) {
    if (remoteReconnecting) {
      const started = cur.hostReconnectStartedAtMs || cur.turnStartedAtMs || nowMs;
      const secs = Math.max(0, Math.floor((nowMs - started) / 1000));
      return {
        visible: true,
        spinning: true,
        isError: false,
        text: `Reconnecting to ${targetName}… (${formatTurnElapsedSec(secs)} · Esc to stop)`,
      };
    }

    const hasPending = cur.pendingInteractions.length > 0;
    const hasRunningTool = cur.items.some(
      (it) => it.kind === "tool" && it.tool.state === "running",
    );
    const showingLiveThinking =
      effectiveShowThinking(cur) && cur.stepThinking !== "";
    const activelyStreamingText =
      cur.lastTextDeltaAtMs > 0 && nowMs - cur.lastTextDeltaAtMs < 400;

    if (hasPending || hasRunningTool || showingLiveThinking || activelyStreamingText) {
      return hidden;
    }

    const label = cur.stepThinking
      ? "Thinking…"
      : cur.handle.status.warmingUp
        ? "Connecting MCP servers…"
        : cur.handle.status.goalStatus
          ? "Pursuing goal…"
          : "Working…";
    const started = cur.turnStartedAtMs || nowMs;
    const secs = Math.max(0, Math.floor((nowMs - started) / 1000));
    return {
      visible: true,
      spinning: true,
      isError: false,
      text: `${label} (${formatTurnElapsedSec(secs)} · Esc to stop)`,
    };
  }

  if (remoteReconnecting) {
    const started = cur.hostReconnectStartedAtMs || nowMs;
    const secs = Math.max(0, Math.floor((nowMs - started) / 1000));
    return {
      visible: true,
      spinning: true,
      isError: false,
      text: `Reconnecting to ${targetName}… (${formatTurnElapsedSec(secs)})`,
    };
  }

  if (hasRemoteHost && hostState === "down" && cur.hostUnreachableNotice) {
    return {
      visible: true,
      spinning: false,
      isError: true,
      text: `Cannot reach ${targetName}`,
    };
  }

  return hidden;
}

export type SessionDotState =
  | "disconnected"
  | "paused"
  | "waiting"
  | "working"
  | "error"
  | "done";

/**
 * Computes the sidebar status dot for a session row:
 * - "paused": Team Lead session parked in a durable Paused state (live or cold)
 * - "disconnected": session is not live in the daemon (hollow circle)
 * - "waiting": live session awaiting user input (approval, ask_user, plan review, or /grill)
 * - "working": live session actively running a turn or operation
 * - "error": live session whose last turn ended with an error
 * - "done": live session that is connected and idle
 */
export function computeSessionDotState(
  summary: Pick<SessionSummary, "live" | "isPaused">,
  localState?: SessionViewState,
): SessionDotState {
  if (localState?.handle.status.team?.pauseState === "pausing") {
    return "working";
  }
  const isPaused =
    summary.live && localState !== undefined
      ? localState.handle.status.team?.pauseState === "paused"
      : Boolean(summary.isPaused) || localState?.handle.status.team?.pauseState === "paused";
  if (isPaused && !localState?.activeTurnId && !localState?.pendingOpLabel) {
    return "paused";
  }
  if (!summary.live) {
    return "disconnected";
  }
  if ((localState?.pendingInteractions.length ?? 0) > 0) {
    return "waiting";
  }
  if ((localState?.handle.status.team?.pendingConfirms?.length ?? 0) > 0) {
    return "waiting";
  }
  if (Boolean(localState?.activeTurnId || localState?.pendingOpLabel)) {
    return "working";
  }
  if (Boolean(localState?.lastTurnErrored)) {
    return "error";
  }
  if (
    localState &&
    (pendingPlanId(localState.items) !== null || Boolean(localState.handle.status.grillStatus))
  ) {
    return "waiting";
  }
  return "done";
}

const MAX_COMPLETED_TURN_IDS = 64;

/**
 * Live tool output kept in full only for the most recent tool cards. Older
 * cards keep a tail, matching the 16 KiB preview history pages carry, so a
 * chat open for days does not hold every PTY frame it ever printed.
 */
export const LIVE_FULL_OUTPUT_TOOLS = 30;
export const LIVE_OUTPUT_TAIL_CHARS = 16 * 1024;
const LIVE_OUTPUT_TRIMMED_PREFIX = "… [earlier output trimmed]\n";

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

function cloneStatusSnapshot(status: StatusSnapshot): StatusSnapshot {
  const copy: StatusSnapshot = { ...status };
  if (status.pending !== undefined) {
    copy.pending = { ...status.pending };
  } else {
    delete copy.pending;
  }
  if (status.team !== undefined) {
    copy.team = {
      ...status.team,
      ...(status.team.grants ? { grants: status.team.grants.map((g) => ({ ...g })) } : {}),
      ...(status.team.members ? { members: status.team.members.map((m) => ({ ...m })) } : {}),
      ...(status.team.pendingConfirms
        ? {
            pendingConfirms: status.team.pendingConfirms.map((pc) => ({
              ...pc,
              interaction: { ...pc.interaction },
            })),
          }
        : {}),
    };
  } else {
    delete copy.team;
  }
  if (status.leasedBy !== undefined) {
    copy.leasedBy = { ...status.leasedBy };
  } else {
    delete copy.leasedBy;
  }
  if (status.projectLockedBy !== undefined) {
    copy.projectLockedBy = { ...status.projectLockedBy };
  } else {
    delete copy.projectLockedBy;
  }
  return copy;
}

export function createSessionState(handle: SessionHandle, selfClientId = ""): SessionViewState {
  return {
    handle: { ...handle, status: cloneStatusSnapshot(handle.status) },
    selfClientId,
    latestSeq: handle.latestSeq,
    snapshotSeq: handle.latestSeq,
    statusSeq: 0,
    droppedStreamEvents: 0,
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
    cancellingSubagentIds: new Set<string>(),
    abandonedTurnId: "",
    historyStart: 0,
    historyTotal: 0,
    turnAnchors: [],
    loadingHistory: false,
    lastTurnErrored: false,
    hostReconnectStartedAtMs: isHostReconnectingState(handle.status.hostState) ? Date.now() : 0,
    hostLastError: "",
    hostUnreachableNotice: false,
  };
}

/**
 * Maps one daemon transcript entry to a transcript row. The id is derived
 * from the entry's absolute index so a page fetched later never collides
 * with rows already on screen.
 */
export function transcriptEntryToItem(
  entry: TranscriptEntry,
  absoluteIndex: number,
): TranscriptItem {
  const id = `hist-${absoluteIndex}`;
  if (entry.role === "plan" && entry.plan) {
    return { kind: "plan", id, turnId: "", toolCallId: "", plan: { ...entry.plan } };
  }
  if (entry.role === "plan_proceed" && entry.plan) {
    return { kind: "plan_proceed", id, plan: { ...entry.plan }, text: entry.text };
  }
  if (entry.role === "plan_feedback" && entry.plan) {
    return { kind: "plan_feedback", id, plan: { ...entry.plan }, text: entry.text };
  }
  if (entry.role === "tool" && entry.tool) {
    return { kind: "tool", id, turnId: "", tool: historicalToolView(entry.tool) };
  }
  if (entry.role === "assistant") {
    return {
      kind: "assistant",
      id,
      turnId: "",
      reasoning: entry.reasoning ?? "",
      text: entry.text,
    };
  }
  if (entry.role === "info") {
    return { kind: "info", id, text: entry.text };
  }
  const parsed = parsePlanResponse(entry.text);
  if (parsed) {
    return {
      kind: parsed.kind === "feedback" ? "plan_feedback" : "plan_proceed",
      id,
      plan: parsed.card,
      text: entry.text,
    };
  }
  return {
    kind: "user",
    id,
    text: entry.text,
    imageCount: entry.imageCount ?? 0,
    ...(entry.origin ? { origin: entry.origin } : {}),
    ...(entry.turn !== undefined ? { turn: entry.turn } : {}),
    ...(entry.messageId ? { messageId: entry.messageId } : {}),
  };
}

function historicalToolView(t: TranscriptTool): ToolCallView {
  const disp = formatToolDisplay(t.name, t.id);
  const state: ToolCallView["state"] =
    t.status === "error" ? "error" : t.status === "running" ? "running" : "done";
  const view: ToolCallView = {
    id: t.id || `hist-tool-${t.name}`,
    toolName: t.name,
    displayName: disp.displayName,
    mcpServer: disp.mcpServer,
    badge: "",
    summary: t.summary ?? "",
    liveStatus: "",
    state,
    output: state === "running" ? (t.resultPreview ?? "") : "",
    outputRev: 0,
    resultText: state === "running" ? "" : (t.resultPreview ?? ""),
    diff: "",
    isShell: disp.isShell,
    isSubagent: disp.isSubagent,
  };
  if (t.exitCode !== undefined && t.exitCode !== null) view.exitCode = t.exitCode;
  return view;
}

/** Rows fetched per "Load earlier" page; matches the daemon default. */
export const HISTORY_PAGE_LIMIT = 80;
/** Largest page the daemon accepts (protocol MaxTranscriptPageLimit). */
export const HISTORY_MAX_PAGE_LIMIT = 200;
/** "Load all" is offered only when this few rows remain, so it stays fast. */
export const HISTORY_LOAD_ALL_MAX = 400;

/**
 * Picks the transcript tail size for a full resync so the user keeps roughly
 * the depth they had already scrolled to instead of snapping back to one
 * page. Bounded by the daemon's page cap.
 */
export function resyncTranscriptLimit(prev: SessionViewState | undefined): number {
  if (!prev) return HISTORY_PAGE_LIMIT;
  const loaded = prev.historyTotal - prev.historyStart;
  return Math.min(HISTORY_MAX_PAGE_LIMIT, Math.max(HISTORY_PAGE_LIMIT, loaded));
}

/** Converts a page of entries starting at absolute index start into rows. */
export function historyItems(entries: TranscriptEntry[], start: number): TranscriptItem[] {
  return entries.map((entry, i) => transcriptEntryToItem(entry, start + i));
}

/**
 * Prepends an older history page. Rows whose id is already present are
 * dropped, so a repeated or overlapping page (a retry, or a cursor the
 * daemon clamped after /undo) never duplicates messages. Returns the number
 * of rows added.
 */
export function prependHistoryPage(
  state: SessionViewState,
  page: SessionHistoryResult,
): number {
  const have = new Set(state.items.map((it) => it.id));
  const fresh = historyItems(page.entries ?? [], page.start).filter((it) => !have.has(it.id));
  state.items = [...fresh, ...state.items];
  state.historyStart = Math.max(0, Math.min(page.start, state.historyStart));
  state.historyTotal = page.total;
  return fresh.length;
}

/**
 * Trims live output on all but the newest LIVE_FULL_OUTPUT_TOOLS tool cards
 * to a tail, bounding memory for long-lived chats. Running cards are left
 * alone.
 */
export function trimSettledToolOutput(state: SessionViewState): void {
  let seen = 0;
  for (let i = state.items.length - 1; i >= 0; i--) {
    const item = state.items[i];
    if (!item || item.kind !== "tool") continue;
    seen++;
    if (seen <= LIVE_FULL_OUTPUT_TOOLS || item.tool.state === "running") continue;
    const out = item.tool.output;
    if (out.length <= LIVE_OUTPUT_TAIL_CHARS + LIVE_OUTPUT_TRIMMED_PREFIX.length) continue;
    item.tool.output = LIVE_OUTPUT_TRIMMED_PREFIX + out.slice(-LIVE_OUTPUT_TAIL_CHARS);
    item.tool.outputRev++;
  }
}

export function effectiveShowThinking(state: SessionViewState): boolean {
  return state.showThinkingOverride ?? Boolean(state.handle.status.showThinking);
}

export function applySnapshotToSession(
  prev: SessionViewState | undefined,
  snap: SessionSnapshotResult,
  selfClientId = "",
): SessionViewState {
  const next = createSessionState(snap.session, selfClientId || prev?.selfClientId || "");
  next.latestSeq = snap.latestSeq;
  next.snapshotSeq = snap.latestSeq;
  next.statusSeq = prev?.statusSeq ?? 0;
  next.droppedStreamEvents = 0;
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
  next.turnStartedAtMs = resolveSnapshotTurnStartedAtMs(snap, prev, next.activeTurnId);
  next.pendingInteractions = snap.pending ? [...snap.pending] : [];
  next.nextLocalId = (prev?.nextLocalId ?? 1) + 1;

  // A paging daemon reports where the tail starts; an older one sends the
  // whole transcript with both counters omitted, which reads as start 0.
  const transcript = snap.transcript ?? [];
  next.historyStart = snap.transcriptStart ?? 0;
  next.historyTotal = snap.totalTranscript ?? transcript.length;
  next.turnAnchors = snap.turns ? snap.turns.map((t) => ({ ...t })) : [];
  next.items = historyItems(transcript, next.historyStart);
  if (prev && prev.items.length > 0) {
    const prevToolImages = new Map<string, ToolImagePreview[]>();
    for (const item of prev.items) {
      if (item.kind === "tool" && item.tool.id && item.tool.images && item.tool.images.length > 0) {
        prevToolImages.set(item.tool.id, item.tool.images);
      }
    }
    if (prevToolImages.size > 0) {
      for (const item of next.items) {
        if (item.kind === "tool" && !item.tool.images) {
          const cached = prevToolImages.get(item.tool.id);
          if (cached) item.tool.images = cached;
        }
      }
    }
  }
  const lastEntry = transcript[transcript.length - 1];
  next.lastTurnErrored = next.activeTurnId
    ? false
    : lastEntry?.role === "error" || Boolean(prev?.lastTurnErrored);
  next.hostLastError = prev?.hostLastError ?? "";
  next.hostReconnectStartedAtMs = isHostReconnectingState(next.handle.status.hostState)
    ? (prev?.hostReconnectStartedAtMs || Date.now())
    : 0;
  next.hostUnreachableNotice =
    (next.handle.status.hostState ?? "").trim().toLowerCase() === "down"
      ? Boolean(prev?.hostUnreachableNotice)
      : false;
  return next;
}

/**
 * Applies a status-only snapshot (omitTranscript) to an existing view: the
 * handle, status cursor, and pending prompts refresh while latestSeq, rows,
 * scroll position, and loaded history stay untouched so in-flight stream
 * events are never discarded as stale.
 */
export function applyStatusSnapshot(state: SessionViewState, snap: SessionSnapshotResult): void {
  if (snap.latestSeq > 0 && snap.latestSeq < state.statusSeq) {
    return;
  }
  syncHostStateTransition(state, snap.session.status.hostState);
  state.handle = { ...snap.session, status: cloneStatusSnapshot(snap.session.status) };
  if (snap.latestSeq > state.statusSeq) {
    state.statusSeq = snap.latestSeq;
  }
  state.pendingInteractions = snap.pending ? [...snap.pending] : [];
  if (state.activeTurnId && snap.activeTurn === state.activeTurnId && snap.activeTurnStartedAt) {
    const parsed = parseSnapshotTurnStartedAtMs(snap.activeTurnStartedAt, Date.now());
    if (parsed > 0) {
      state.turnStartedAtMs = parsed;
    }
  }
}

export function activateTurn(
  state: SessionViewState,
  turnId: string,
  nowMs = Date.now(),
): void {
  if (!turnId || state.completedTurnIds.has(turnId)) {
    return;
  }
  const sameTurn = state.activeTurnId === turnId;
  state.activeTurnId = turnId;
  if (!sameTurn || state.turnStartedAtMs === 0) {
    state.turnStartedAtMs = nowMs;
  }
  if (!sameTurn) {
    state.lastTextDeltaAtMs = 0;
    state.stepThinking = "";
    state.cancelRequestedAtMs = 0;
    state.lastTurnErrored = false;
    state.droppedStreamEvents = 0;
  }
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
  state.droppedStreamEvents = 0;
  state.cancellingSubagentIds.clear();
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
  handle.status = cloneStatusSnapshot(status);
  if (status.mode) {
    handle.mode = status.mode;
  }
  if (status.provider) {
    handle.provider = status.provider;
  }
  if (status.model) {
    handle.model = status.model;
  }
  handle.isTeamLead = status.mode === "team-lead" || Boolean(status.team);
  if (status.team?.pauseState === "paused") {
    handle.isPaused = true;
  } else {
    delete handle.isPaused;
  }
  if (status.leasedBy) {
    handle.leasedBySessionId = status.leasedBy.leadSessionId;
    if (status.leasedBy.memberName) {
      handle.teamMemberName = status.leasedBy.memberName;
    } else {
      delete handle.teamMemberName;
    }
  } else {
    delete handle.leasedBySessionId;
    delete handle.teamMemberName;
  }
  if (status.googleChatBridged !== undefined) {
    if (status.googleChatBridged) {
      handle.googleChatBridged = true;
    } else {
      delete handle.googleChatBridged;
    }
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
      // Events <= snapshotSeq are already baked into the full snapshot, and
      // ev.seq === latestSeq is an exact duplicate delivery. Strictly in-between
      // means a live event arrived out of order after a higher-seq event
      // advanced latestSeq, so its stream payload was missed.
      if (ev.seq > state.snapshotSeq && ev.seq < state.latestSeq) {
        const isAbandoned = Boolean(ev.turnId && ev.turnId === state.abandonedTurnId);
        if (!isAbandoned) {
          if (ev.type === "turn_done") {
            state.droppedStreamEvents = 0;
            state.needsResync = true;
            const sid = ev.sessionId || state.handle.sessionId;
            if (sid) {
              effects.resyncSessionId = sid;
            }
          } else if (isTurnStreamEvent(ev.type)) {
            state.droppedStreamEvents++;
          }
        }
      }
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

  const isMirroredMemberInteraction =
    ev.type === "interaction_request" &&
    Boolean(ev.interaction?.sessionId) &&
    ev.interaction?.sessionId !== state.handle.sessionId;
  const turnId = ev.turnId ?? state.activeTurnId;
  if (
    !isMirroredMemberInteraction &&
    ev.turnId &&
    state.activeTurnId === "" &&
    isTurnStreamEvent(ev.type) &&
    !state.completedTurnIds.has(ev.turnId)
  ) {
    state.activeTurnId = ev.turnId;
    state.turnStartedAtMs = nowMs;
    state.lastTurnErrored = false;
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
      if (callId) {
        state.cancellingSubagentIds.delete(callId);
      }
      const existing = callId ? findToolItem(state, callId) : undefined;
      if (existing) {
        existing.tool.state = ev.isError ? "error" : "done";
        if (ev.text) existing.tool.resultText = ev.text;
        if (ev.diff) existing.tool.diff = ev.diff;
        if (ev.badge) existing.tool.badge = ev.badge;
        if (ev.exitCode !== undefined) existing.tool.exitCode = ev.exitCode;
        if (ev.images && ev.images.length > 0) existing.tool.images = ev.images;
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
      state.lastTurnErrored = true;
      state.hostUnreachableNotice = false;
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
      state.historyStart = 0;
      state.historyTotal = 0;
      state.turnAnchors = [];
      state.lastTurnErrored = false;
      state.droppedStreamEvents = 0;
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
          // Replayed user turns (/chat resume, /chat load) and peer prompts
          // (Google Chat, --attach, pop-out windows) render as user bubbles.
          // Skip self-echo when this exact Desktop window already appended the
          // prompt optimistically before calling session/prompt.
          const lastItem = state.items[state.items.length - 1];
          const isSelfDesktopEcho = state.selfClientId
            ? Boolean(ev.clientId && ev.clientId === state.selfClientId)
            : Boolean(ev.clientId?.startsWith("desktop-")) &&
              lastItem?.kind === "user" &&
              lastItem.text === text;
          if (!isSelfDesktopEcho) {
            const displayText = text || ((ev.imageCount ?? 0) > 0 ? "(attachment)" : "");
            state.items.push({
              kind: "user",
              id: `sb-${state.nextLocalId++}`,
              text: displayText,
              imageCount: ev.imageCount ?? 0,
              ...(ev.origin ? { origin: ev.origin } : {}),
            });
            if (
              ev.turnId &&
              state.activeTurnId === "" &&
              ev.turnId !== state.abandonedTurnId &&
              !state.completedTurnIds.has(ev.turnId)
            ) {
              activateTurn(state, ev.turnId, nowMs);
            }
          }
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
        if (ev.seq !== undefined && ev.seq > 0 && ev.seq < state.statusSeq) {
          break;
        }
        if (ev.seq !== undefined && ev.seq > state.statusSeq) {
          state.statusSeq = ev.seq;
        }
        syncHostStateTransition(state, ev.status.hostState);
        updateStatus(state.handle, ev.status);
        state.handle.isTeamLead = Boolean(ev.status.team || ev.status.mode === "team-lead");
        if (ev.status.leasedBy) {
          state.handle.leasedBySessionId = ev.status.leasedBy.leadSessionId;
          if (ev.status.leasedBy.memberName) {
            state.handle.teamMemberName = ev.status.leasedBy.memberName;
          } else {
            delete state.handle.teamMemberName;
          }
        } else {
          delete state.handle.leasedBySessionId;
          delete state.handle.teamMemberName;
        }
        // Prune mirrored member confirmations once the Team Lead status drops them.
        const activeMirroredIds = new Set(
          (ev.status.team?.pendingConfirms ?? []).map((pc) => pc.interaction.interactionId),
        );
        state.pendingInteractions = state.pendingInteractions.filter(
          (p) =>
            !p.sessionId ||
            p.sessionId === state.handle.sessionId ||
            activeMirroredIds.has(p.interactionId),
        );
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
        delete state.handle.status.pending;
        break;
      }
      const turnInterrupted = state.cancelRequestedAtMs > 0 || state.lastTurnErrored;
      state.cancelRequestedAtMs = 0;
      state.cancellingSubagentIds.clear();
      if (!ev.turnId || ev.turnId === state.activeTurnId) {
        state.activeTurnId = "";
        state.turnStartedAtMs = 0;
        state.lastTextDeltaAtMs = 0;
        state.stepThinking = "";
        delete state.handle.status.pending;
      }
      for (const item of state.items) {
        if (item.kind === "tool" && item.tool.state === "running") {
          item.tool.state = turnInterrupted ? "error" : "done";
        }
      }
      trimSettledToolOutput(state);
      if (state.droppedStreamEvents > 0) {
        state.droppedStreamEvents = 0;
        state.needsResync = true;
        const sid = ev.sessionId || state.handle.sessionId;
        if (sid) {
          effects.resyncSessionId = sid;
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
        syncHostStateTransition(state, ev.hostState, ev.text);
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
