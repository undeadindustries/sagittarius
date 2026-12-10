/**
 * Editor language-server session lifecycle (Right Panel L2).
 *
 * One session per (host, workspace root, server group) is shared by every
 * editor tab showing a file of that language. Sessions start lazily when the
 * first supported tab opens, stop 60 s after the right panel collapses (so a
 * collapsed panel runs zero language servers, AD-257) or after the last tab
 * closes, and restart lazily on the next edit after a server exit, except a
 * protocol violation, which turns the session off for good.
 *
 * Every start bumps a per-session epoch. Late lsp/start replies, transport
 * failures, and daemon events that belong to an earlier epoch are dropped, so
 * a stopped or restarted server can never feed messages into the new client.
 *
 * This module has no CodeMirror or Wails imports: the bridge API, client
 * factory, and timers are injected so the lifecycle is unit-testable in Node.
 */

import type {
  DaemonEvent,
  FSRef,
  LSPExitReason,
  LSPSendParams,
  LSPStartParams,
  LSPStartResult,
  LSPStopParams,
} from "../types.ts";
import { lspServerGroup } from "./languages.ts";
import { LspMessageTooLargeError, RelayTransport } from "./transport.ts";
import { displayPathForUri, relPathToUri, sameFileUri, uriToRelPath } from "./uri.ts";

/** How long servers survive a collapsed right panel before being stopped. */
export const COLLAPSE_GRACE_MS = 60_000;
/** How long a session with no open tabs lingers before being stopped. */
export const IDLE_GRACE_MS = 60_000;
/** How long a one-off status message (e.g. outside-workspace jump) stays up. */
export const FLASH_STATUS_MS = 6_000;
/** Crash-loop guard: this many abnormal stops inside the window turns a session off. */
export const MAX_FAILURES_IN_WINDOW = 3;
export const FAILURE_WINDOW_MS = 120_000;
/**
 * After a failed lsp/start, further starts wait this long. Restarts are
 * triggered by keystrokes, so without a backoff a deterministic start error
 * would hit the daemon on every edit.
 */
export const START_RETRY_BACKOFF_MS = 5_000;
/**
 * After a busy (-32025, all server slots taken) reply, wait this long before
 * asking again. Slots free up only when the user closes files elsewhere or a
 * server idles out, so retrying sooner just repeats the refusal.
 */
export const BUSY_RETRY_MS = 10_000;

const EVENT_LSP_MESSAGE = "lsp_message";
const EVENT_LSP_EXIT = "lsp_exit";
/** JSON-RPC codes from the daemon (see pkg/protocol errors). */
const ERR_UNKNOWN_SESSION = "-32024";
const ERR_LIMIT = "-32025";

export type LspStatusKind = "starting" | "ready" | "info" | "warn" | "error" | "muted";

export interface LspStatus {
  kind: LspStatusKind;
  text: string;
}

/** Bridge calls used by the manager (rpc.lspStart / lspSend / lspStop in production). */
export interface LspApi {
  start(params: LSPStartParams): Promise<LSPStartResult>;
  send(params: LSPSendParams): Promise<unknown>;
  stop(params: LSPStopParams): Promise<unknown>;
}

/** Thin wrapper over LSPClient so the lifecycle does not depend on CodeMirror. */
export interface LspClientHandle {
  /** Connects and sends initialize; resolves once the server is initialized. */
  connect(transport: RelayTransport): Promise<void>;
  /** Editor extension that binds one document (by URI) to this client. */
  extensionFor(uri: string, languageId: string): unknown;
  /** Pushes pending document changes to the server now. */
  sync(): void;
  disconnect(): void;
}

/** Live state of an already-open workspace file tab (opaque view keeps session.ts CM-free). */
export interface LspOpenFileSnapshot {
  view: unknown;
  readOnly: boolean;
  lspTooLarge: boolean;
}

export interface LspClientInit {
  ref: FSRef;
  rootUri: string;
  /** Opens a document for cross-file navigation; resolves to its editor view or null. */
  displayFile(uri: string): Promise<unknown>;
  /** Opens a workspace-relative file as a pinned tab; resolves to its editor view or null. */
  openFile(relPath: string): Promise<unknown>;
  /** Returns live state for an already-open workspace file, or null if not open. */
  getOpenFile(relPath: string): LspOpenFileSnapshot | null;
  /** Shows a brief user-facing notice or error toast. */
  showNotice(message: string, isError?: boolean): void;
}

export type LspClientFactory = (init: LspClientInit) => LspClientHandle;

/** One editor tab's view of a session. Implemented by FileEditorTab. */
export interface LspDocBinding {
  readonly ref: FSRef;
  readonly languageId: string;
  relPath(): string;
  /** Installs the client extension into the tab's editor. */
  attach(extension: unknown): void;
  /** Removes the client extension (this closes the document on the server). */
  detach(): void;
  setStatus(status: LspStatus | null): void;
  hasFocus(): boolean;
  /** Opens another workspace file in the editor; resolves to its view or null. */
  openFile(relPath: string): Promise<unknown>;
  /** Returns live state for an already-open workspace file, or null if not open. */
  getOpenFile?(relPath: string): LspOpenFileSnapshot | null;
  /** Shows a brief user-facing notice or error toast. */
  showNotice?(message: string, isError?: boolean): void;
  /**
   * The document grew past what one LSP message may carry, so the transport
   * refused to send it. The tab must unbind itself (close(), drop the
   * extension) and show a "too large" status; the shared server keeps
   * running for the other tabs.
   */
  onTooLarge(): void;
}

export interface LspTimers {
  set(fn: () => void, ms: number): unknown;
  clear(handle: unknown): void;
  now(): number;
}

export const realTimers: LspTimers = {
  set: (fn, ms) => setTimeout(fn, ms),
  clear: (handle) => clearTimeout(handle as ReturnType<typeof setTimeout>),
  now: () => Date.now(),
};

export interface LspSessionManagerDeps {
  api: LspApi;
  createClient: LspClientFactory;
  timers?: LspTimers | undefined;
  supported: boolean;
  panelOpen: boolean;
  collapseGraceMs?: number | undefined;
  idleGraceMs?: number | undefined;
}

type SessionState = "idle" | "starting" | "running" | "stopped" | "unavailable" | "off";

interface Session {
  readonly key: string;
  readonly ref: FSRef;
  readonly languageId: string;
  state: SessionState;
  epoch: number;
  readonly bindings: Set<LspDocBinding>;
  lspId: string;
  rootUri: string;
  server: string;
  client: LspClientHandle | null;
  transport: RelayTransport | null;
  status: LspStatus | null;
  idleTimer: unknown;
  pausedForCollapse: boolean;
  failures: number[];
  /** Timestamp (timers.now) before which ensureStarted will not start; 0 when clear. */
  retryAfter: number;
  /**
   * In-flight lsp/start and lsp/stop calls. The daemon keys sessions by
   * server command, so a restart can be handed the same sessionId as the
   * server being stopped; a new start waits for this so a late stop can
   * never kill the fresh server. Never rejects.
   */
  pendingOp: Promise<void> | null;
}

/**
 * Stable key for (host, root, server group). Grouping mirrors the daemon,
 * which shares one server process across e.g. TypeScript and JavaScript.
 */
export function lspSessionKey(ref: FSRef, languageId: string): string {
  return `${ref.hostId ?? ""}\u0000${ref.root}\u0000${lspServerGroup(languageId)}`;
}

function errorText(err: unknown): string {
  if (err instanceof Error) return err.message;
  if (typeof err === "string") return err;
  if (err && typeof err === "object" && "message" in err && typeof err.message === "string") {
    return err.message;
  }
  try {
    return JSON.stringify(err);
  } catch {
    return String(err);
  }
}

function label(server: string): string {
  return server || "Language server";
}

// ---- User-facing status copy (kept here so it is testable in one place). ----

export function startingStatus(server: string): LspStatus {
  return { kind: "starting", text: `${label(server)}: starting` };
}

export function readyStatus(server: string): LspStatus {
  return { kind: "ready", text: `${label(server)}: ready` };
}

export function unavailableStatus(res: LSPStartResult): LspStatus {
  switch (res.reason) {
    case "not_installed":
      return {
        kind: "warn",
        text: res.installHint
          ? `${label(res.server ?? "")} not installed (${res.installHint})`
          : `${label(res.server ?? "")} not installed`,
      };
    case "disabled":
      return { kind: "muted", text: "Language features off for this workspace" };
    default:
      return { kind: "muted", text: "No language server for this file type" };
  }
}

const EXIT_REASON_LABEL: Record<LSPExitReason, string> = {
  stopped: "stopped",
  idle: "idle",
  evicted: "slot needed by another project",
  overflow: "too much output",
  crashed: "crashed",
  violation: "blocked request",
  disconnected: "connection lost",
};

/** How to recover from an "off" session; matches the reset in close(). */
const RETRY_AFTER_OFF = "To try again, close every file that uses it and reopen one.";

export function exitStatus(server: string, reason: LSPExitReason): LspStatus {
  if (reason === "violation") {
    return {
      kind: "muted",
      text: `${label(server)} turned off after a blocked request. ${RETRY_AFTER_OFF}`,
    };
  }
  if (reason === "idle") {
    return { kind: "muted", text: `${label(server)} paused while idle. Edit to resume.` };
  }
  if (reason === "stopped") {
    return { kind: "warn", text: `${label(server)} stopped. Edit to restart.` };
  }
  return {
    kind: "warn",
    text: `${label(server)} stopped (${EXIT_REASON_LABEL[reason] ?? reason}). Edit to restart.`,
  };
}

export function failedStatus(server: string, detail: string): LspStatus {
  return { kind: "error", text: `${label(server)} could not start: ${detail}` };
}

export const BUSY_STATUS: LspStatus = {
  kind: "warn",
  text: "All language server slots are busy. Close files from another project to free one.",
};

export const CRASH_LOOP_STATUS_SUFFIX = `keeps stopping, so language features are off. ${RETRY_AFTER_OFF}`;

function tooLargeStatus(server: string): LspStatus {
  return { kind: "warn", text: `${label(server)} stopped (file too large to send). Edit to restart.` };
}

export function outsideWorkspaceStatus(uri: string): LspStatus {
  return { kind: "info", text: `Definition is outside the workspace: ${displayPathForUri(uri)}` };
}

function normalizeExitReason(raw: string | undefined): LSPExitReason {
  return raw && raw in EXIT_REASON_LABEL ? (raw as LSPExitReason) : "crashed";
}

/**
 * Returns params.textDocument.uri of a raw LSP message, or null. Used to find
 * which document an oversized didOpen/didChange/didSave belonged to.
 */
export function lspMessageDocumentUri(message: string): string | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(message);
  } catch {
    return null; // Not JSON: no document to blame.
  }
  if (!parsed || typeof parsed !== "object" || !("params" in parsed)) return null;
  const params: unknown = parsed.params;
  if (!params || typeof params !== "object" || !("textDocument" in params)) return null;
  const doc: unknown = params.textDocument;
  if (!doc || typeof doc !== "object" || !("uri" in doc)) return null;
  return typeof doc.uri === "string" ? doc.uri : null;
}

/** Owns every editor language-server session for one desktop window. */
export class LspSessionManager {
  private readonly api: LspApi;
  private readonly createClient: LspClientFactory;
  private readonly timers: LspTimers;
  private readonly collapseGraceMs: number;
  private readonly idleGraceMs: number;
  private readonly sessions = new Map<string, Session>();
  private readonly byLspId = new Map<string, Session>();
  private readonly bindingSession = new Map<LspDocBinding, Session>();
  private readonly flashTimers = new Map<LspDocBinding, unknown>();
  private supported: boolean;
  private panelOpen: boolean;
  private collapseTimer: unknown = null;

  constructor(deps: LspSessionManagerDeps) {
    this.api = deps.api;
    this.createClient = deps.createClient;
    this.timers = deps.timers ?? realTimers;
    this.supported = deps.supported;
    this.panelOpen = deps.panelOpen;
    this.collapseGraceMs = deps.collapseGraceMs ?? COLLAPSE_GRACE_MS;
    this.idleGraceMs = deps.idleGraceMs ?? IDLE_GRACE_MS;
  }

  /** Registers an editor tab and starts (or joins) its session. */
  public open(binding: LspDocBinding): void {
    if (this.bindingSession.has(binding)) return;
    const key = lspSessionKey(binding.ref, binding.languageId);
    let session = this.sessions.get(key);
    if (!session) {
      session = {
        key,
        ref: { root: binding.ref.root, ...(binding.ref.hostId ? { hostId: binding.ref.hostId } : {}) },
        languageId: binding.languageId,
        state: "idle",
        epoch: 0,
        bindings: new Set(),
        lspId: "",
        rootUri: "",
        server: "",
        client: null,
        transport: null,
        status: null,
        idleTimer: null,
        pausedForCollapse: false,
        failures: [],
        retryAfter: 0,
        pendingOp: null,
      };
      this.sessions.set(key, session);
    }
    this.bindingSession.set(binding, session);
    session.bindings.add(binding);
    this.clearIdleTimer(session);
    binding.setStatus(session.status);
    if (session.state === "running" && session.client) {
      this.attachBinding(session, binding);
    } else {
      this.ensureStarted(session);
    }
  }

  /**
   * Unregisters an editor tab. The caller removes the extension from its own
   * view (or destroys the view); the server is stopped once no tab has used
   * the session for the idle grace period.
   */
  public close(binding: LspDocBinding): void {
    const session = this.bindingSession.get(binding);
    if (!session) return;
    this.bindingSession.delete(binding);
    session.bindings.delete(binding);
    this.clearFlash(binding);
    if (session.bindings.size > 0) return;
    this.clearIdleTimer(session);
    if (session.state === "off") {
      // Nothing is running. Closing every file is the documented way to
      // retry, so the next open starts fresh.
      this.resetSession(session);
      return;
    }
    session.idleTimer = this.timers.set(() => {
      session.idleTimer = null;
      if (session.bindings.size > 0) return;
      this.stopSession(session);
      this.resetSession(session);
    }, this.idleGraceMs);
  }

  /** Called on edits and tab activation: lazily restarts a stopped session. */
  public touch(binding: LspDocBinding): void {
    const session = this.bindingSession.get(binding);
    if (!session) return;
    if (session.state === "stopped" || session.state === "idle") {
      this.ensureStarted(session);
    }
  }

  /** Pushes pending edits now (used after an external reload replaces the buffer). */
  public sync(binding: LspDocBinding): void {
    const session = this.bindingSession.get(binding);
    if (session?.state === "running") session.client?.sync();
  }

  /** Reflects the daemon's editorLsp capability; turning it off stops everything. */
  public setSupported(supported: boolean): void {
    if (this.supported === supported) return;
    this.supported = supported;
    for (const session of this.sessions.values()) {
      if (!supported) {
        this.stopSession(session);
        if (session.state !== "off") session.state = "idle";
        this.setSessionStatus(session, null);
      } else if (session.state === "idle" || session.state === "unavailable") {
        session.state = "idle";
        this.ensureStarted(session);
      }
    }
  }

  /** Right panel visibility: collapse stops servers after a grace period, reopen revives them. */
  public setPanelOpen(open: boolean): void {
    this.panelOpen = open;
    if (!open) {
      if (this.collapseTimer !== null) return;
      this.collapseTimer = this.timers.set(() => {
        this.collapseTimer = null;
        if (this.panelOpen) return;
        for (const session of this.sessions.values()) {
          if (session.state !== "starting" && session.state !== "running") continue;
          this.stopSession(session);
          session.state = "stopped";
          session.pausedForCollapse = true;
          this.setSessionStatus(session, null);
        }
      }, this.collapseGraceMs);
      return;
    }
    if (this.collapseTimer !== null) {
      this.timers.clear(this.collapseTimer);
      this.collapseTimer = null;
    }
    for (const session of this.sessions.values()) {
      if (session.pausedForCollapse || session.state === "idle") {
        session.pausedForCollapse = false;
        this.ensureStarted(session);
      }
    }
  }

  /** Routes lsp_message / lsp_exit daemon events; everything else is ignored. */
  public handleEvent(ev: DaemonEvent): void {
    if (ev.type !== EVENT_LSP_MESSAGE && ev.type !== EVENT_LSP_EXIT) return;
    const id = ev.lspSessionId;
    if (!id) return;
    const session = this.byLspId.get(id);
    if (!session) return; // Stopped, restarted, or never ours: drop.
    if (ev.type === EVENT_LSP_MESSAGE) {
      if (typeof ev.lspMessage === "string") session.transport?.deliver(ev.lspMessage);
      return;
    }
    this.onServerExit(session, normalizeExitReason(ev.lspReason));
  }

  /**
   * The daemon connection was replaced: every server it owned is gone. Mark
   * sessions stopped (no lsp/stop call, the old IDs are meaningless now) and
   * let the next edit restart them. Unavailable verdicts are re-checked since
   * the new daemon may differ.
   */
  public handleReconnected(): void {
    for (const session of this.sessions.values()) {
      // A new daemon has fresh slots and no memory of earlier failures, and
      // calls still pending against the old connection cannot affect it.
      session.retryAfter = 0;
      session.pendingOp = null;
      if (session.state === "unavailable" || session.state === "off") {
        session.failures = [];
        session.state = "idle";
        this.setSessionStatus(session, null);
        continue;
      }
      if (session.state !== "starting" && session.state !== "running") continue;
      this.teardown(session);
      session.state = "stopped";
      this.setSessionStatus(session, exitStatus(session.server, "disconnected"));
    }
  }

  /** Stops every server and clears timers (window teardown and tests). */
  public dispose(): void {
    if (this.collapseTimer !== null) this.timers.clear(this.collapseTimer);
    this.collapseTimer = null;
    for (const handle of this.flashTimers.values()) this.timers.clear(handle);
    this.flashTimers.clear();
    for (const session of this.sessions.values()) {
      this.clearIdleTimer(session);
      this.stopSession(session);
    }
    this.sessions.clear();
    this.bindingSession.clear();
  }

  /** Snapshot for diagnostics and tests. */
  public describe(binding: LspDocBinding): { state: SessionState; lspId: string; epoch: number } | null {
    const session = this.bindingSession.get(binding);
    return session ? { state: session.state, lspId: session.lspId, epoch: session.epoch } : null;
  }

  private ensureStarted(session: Session): void {
    if (!this.supported || !this.panelOpen) return;
    if (session.bindings.size === 0) return;
    if (session.state !== "idle" && session.state !== "stopped") return;
    if (this.timers.now() < session.retryAfter) return;
    session.pausedForCollapse = false;
    void this.start(session).catch((err: unknown) => {
      console.error("[lsp] session start failed unexpectedly", err);
    });
  }

  private async start(session: Session): Promise<void> {
    const epoch = ++session.epoch;
    session.state = "starting";
    this.setSessionStatus(session, startingStatus(session.server));

    // Let earlier start/stop calls settle first (see Session.pendingOp). The
    // loop re-reads because a settling start may queue a stop of its own.
    while (session.pendingOp) {
      await session.pendingOp;
      if (session.epoch !== epoch || session.state !== "starting") return;
    }

    let finishOp: () => void = () => undefined;
    this.trackOp(session, new Promise<void>((resolve) => (finishOp = resolve)));
    try {
      await this.startAndConnect(session, epoch);
    } finally {
      finishOp();
    }
  }

  /** Issues lsp/start and wires up the client; runs with the start tracked in pendingOp. */
  private async startAndConnect(session: Session, epoch: number): Promise<void> {
    let res: LSPStartResult;
    try {
      res = await this.api.start({ ref: session.ref, languageId: session.languageId });
    } catch (err) {
      if (session.epoch !== epoch) return;
      const msg = errorText(err);
      if (msg.includes(ERR_LIMIT)) {
        // Not this server's fault: back off without counting a failure.
        session.state = "stopped";
        session.retryAfter = this.timers.now() + BUSY_RETRY_MS;
        this.setSessionStatus(session, BUSY_STATUS);
        return;
      }
      this.recordStartFailure(session, failedStatus(session.server, msg));
      return;
    }

    if (session.epoch !== epoch || session.state !== "starting") {
      // Superseded while the daemon was spawning: do not leak the process.
      if (res.available && res.sessionId) this.requestStop(session, res.sessionId);
      return;
    }
    if (res.server) session.server = res.server;
    if (!res.available || !res.sessionId || !res.rootUri) {
      session.state = "unavailable";
      this.setSessionStatus(session, unavailableStatus(res));
      return;
    }

    const lspId = res.sessionId;
    session.lspId = lspId;
    session.rootUri = res.rootUri;
    this.byLspId.set(lspId, session);
    const transport: RelayTransport = new RelayTransport(
      (message) => this.api.send({ sessionId: lspId, message }),
      (err) => this.onTransportFailure(session, transport, err),
    );
    session.transport = transport;

    let client: LspClientHandle;
    try {
      client = this.createClient({
        ref: session.ref,
        rootUri: res.rootUri,
        displayFile: (uri) => this.displayFile(session, uri),
        openFile: (relPath) => this.openRelFile(session, relPath),
        getOpenFile: (relPath) => this.pickBinding(session)?.getOpenFile?.(relPath) ?? null,
        showNotice: (message, isError) => this.showNotice(session, message, isError),
      });
    } catch (err) {
      this.stopSession(session);
      this.recordStartFailure(session, failedStatus(session.server, errorText(err)));
      return;
    }
    session.client = client;
    this.setSessionStatus(session, startingStatus(session.server));

    // Editors attach only once initialize succeeds. lsp-client queues
    // notifications (didOpen) on its initializing promise without a
    // rejection handler, so attaching earlier turns a failed initialize
    // into unhandled rejections. The state stays "starting" until then.
    client.connect(transport).then(
      () => {
        if (session.epoch !== epoch || session.state !== "starting") return;
        session.state = "running";
        session.retryAfter = 0;
        for (const binding of session.bindings) this.attachBinding(session, binding);
        this.setSessionStatus(session, readyStatus(session.server));
      },
      (err: unknown) => {
        if (session.epoch !== epoch) return;
        this.stopSession(session);
        this.recordStartFailure(session, failedStatus(session.server, errorText(err)));
      },
    );
  }

  private attachBinding(session: Session, binding: LspDocBinding): void {
    const client = session.client;
    if (!client) return;
    const uri = relPathToUri(session.rootUri, binding.relPath());
    if (!uri) return;
    binding.attach(client.extensionFor(uri, binding.languageId));
  }

  private onServerExit(session: Session, reason: LSPExitReason): void {
    this.teardown(session);
    if (reason === "violation") {
      session.state = "off";
      this.setSessionStatus(session, exitStatus(session.server, reason));
      return;
    }
    if (reason === "crashed" || reason === "overflow") {
      this.recordFailure(session, exitStatus(session.server, reason));
      return;
    }
    session.state = "stopped";
    this.setSessionStatus(session, exitStatus(session.server, reason));
  }

  private onTransportFailure(session: Session, transport: RelayTransport, err: unknown): void {
    if (session.transport !== transport) return; // An earlier epoch's send failing late.
    const msg = errorText(err);
    if (msg.includes(ERR_UNKNOWN_SESSION)) {
      // The daemon already forgot this server; nothing to stop.
      this.teardown(session);
      session.state = "stopped";
      this.setSessionStatus(session, exitStatus(session.server, "stopped"));
      return;
    }
    if (err instanceof LspMessageTooLargeError) {
      this.onMessageTooLarge(session, err);
      return;
    }
    this.stopSession(session);
    this.recordFailure(session, {
      kind: "warn",
      text: `${label(session.server)} stopped (${msg}). Edit to restart.`,
    });
  }

  /**
   * The transport refused an oversized message, so nothing reached the
   * server. That is a property of one document, not of the server: unbind
   * the tabs showing that document and keep the session for everyone else.
   * Only when the message cannot be traced to a tab is the session stopped,
   * and even then it does not count toward the crash-loop guard.
   */
  private onMessageTooLarge(session: Session, err: LspMessageTooLargeError): void {
    const uri = lspMessageDocumentUri(err.payload);
    const owners = uri ? [...session.bindings].filter((b) => this.bindingHasUri(session, b, uri)) : [];
    if (owners.length > 0) {
      for (const binding of owners) {
        try {
          binding.onTooLarge();
        } catch (cbErr) {
          console.error("[lsp] tab failed to handle an oversized document", cbErr);
        }
      }
      return;
    }
    this.stopSession(session);
    session.state = "stopped";
    this.setSessionStatus(session, tooLargeStatus(session.server));
  }

  private bindingHasUri(session: Session, binding: LspDocBinding, uri: string): boolean {
    const own = relPathToUri(session.rootUri, binding.relPath());
    return own !== null && sameFileUri(own, uri);
  }

  /**
   * Records an abnormal stop. Restarts stay lazy (next edit), but a session
   * that fails repeatedly inside the window is switched off so a crashing
   * server cannot respawn on every keystroke.
   */
  private recordFailure(session: Session, status: LspStatus): void {
    const now = this.timers.now();
    session.failures = session.failures.filter((t) => now - t < FAILURE_WINDOW_MS);
    session.failures.push(now);
    if (session.failures.length >= MAX_FAILURES_IN_WINDOW) {
      session.state = "off";
      this.setSessionStatus(session, {
        kind: "muted",
        text: `${label(session.server)} ${CRASH_LOOP_STATUS_SUFFIX}`,
      });
      return;
    }
    session.state = "stopped";
    this.setSessionStatus(session, status);
  }

  /** A failed start counts toward the crash-loop guard and delays the next attempt. */
  private recordStartFailure(session: Session, status: LspStatus): void {
    session.retryAfter = this.timers.now() + START_RETRY_BACKOFF_MS;
    this.recordFailure(session, status);
  }

  /** Back to a clean slate: no failures, no backoff, no status, lazily startable. */
  private resetSession(session: Session): void {
    session.state = "idle";
    session.failures = [];
    session.retryAfter = 0;
    session.status = null;
  }

  private displayFile(session: Session, uri: string): Promise<unknown> {
    const rel = session.rootUri ? uriToRelPath(session.rootUri, uri) : null;
    const target = this.pickBinding(session);
    if (rel === null) {
      if (target) this.flash(target, outsideWorkspaceStatus(uri));
      return Promise.resolve(null);
    }
    return target ? target.openFile(rel) : Promise.resolve(null);
  }

  private openRelFile(session: Session, relPath: string): Promise<unknown> {
    const target = this.pickBinding(session);
    return target ? target.openFile(relPath) : Promise.resolve(null);
  }

  private showNotice(session: Session, message: string, isError?: boolean): void {
    const target = this.pickBinding(session);
    if (!target) return;
    if (target.showNotice) {
      target.showNotice(message, isError);
      return;
    }
    this.flash(target, { kind: isError ? "error" : "info", text: message });
  }

  private pickBinding(session: Session): LspDocBinding | null {
    let first: LspDocBinding | null = null;
    for (const binding of session.bindings) {
      if (binding.hasFocus()) return binding;
      first ??= binding;
    }
    return first;
  }

  private flash(binding: LspDocBinding, status: LspStatus): void {
    this.clearFlash(binding);
    binding.setStatus(status);
    const handle = this.timers.set(() => {
      this.flashTimers.delete(binding);
      binding.setStatus(this.bindingSession.get(binding)?.status ?? null);
    }, FLASH_STATUS_MS);
    this.flashTimers.set(binding, handle);
  }

  private clearFlash(binding: LspDocBinding): void {
    const handle = this.flashTimers.get(binding);
    if (handle === undefined) return;
    this.timers.clear(handle);
    this.flashTimers.delete(binding);
  }

  private setSessionStatus(session: Session, status: LspStatus | null): void {
    session.status = status;
    for (const binding of session.bindings) {
      if (!this.flashTimers.has(binding)) binding.setStatus(status);
    }
  }

  /** Sends lsp/stop now and records it in pendingOp so the next start waits for it. */
  private requestStop(session: Session, lspId: string): void {
    let call: Promise<unknown>;
    try {
      call = this.api.stop({ sessionId: lspId });
    } catch (err) {
      call = Promise.reject(err);
    }
    this.trackOp(
      session,
      call.then(
        () => undefined,
        (err: unknown) => {
          // Unknown-session means it is already gone, which is what we wanted.
          if (!errorText(err).includes(ERR_UNKNOWN_SESSION)) {
            console.warn("[lsp] stop failed", err);
          }
        },
      ),
    );
  }

  /** Adds a never-rejecting operation to session.pendingOp; clears it once all settle. */
  private trackOp(session: Session, op: Promise<void>): void {
    const prev = session.pendingOp;
    const combined = prev ? Promise.all([prev, op]).then(() => undefined) : op;
    session.pendingOp = combined;
    void combined.then(() => {
      if (session.pendingOp === combined) session.pendingOp = null;
    });
  }

  /** Asks the daemon to stop a live server, then tears the client down. */
  private stopSession(session: Session): void {
    if (session.lspId && (session.state === "running" || session.state === "starting")) {
      this.requestStop(session, session.lspId);
    }
    this.teardown(session);
  }

  /**
   * Drops all client-side state for a session and bumps its epoch. The
   * transport closes first so the didClose notifications fired by detaching
   * editors go nowhere instead of hitting a dead server.
   */
  private teardown(session: Session): void {
    session.epoch++;
    if (session.lspId) this.byLspId.delete(session.lspId);
    session.lspId = "";
    session.transport?.close();
    session.transport = null;
    const client = session.client;
    session.client = null;
    for (const binding of session.bindings) binding.detach();
    client?.disconnect();
  }

  private clearIdleTimer(session: Session): void {
    if (session.idleTimer === null) return;
    this.timers.clear(session.idleTimer);
    session.idleTimer = null;
  }
}
