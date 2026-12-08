/**
 * Epoch-guarded RPC client for the Changes tab (session snapshots and
 * read-only git worktree diffs). Switching sessions or workspaces bumps the
 * epoch so stale in-flight responses are discarded instead of mutating the
 * wrong session's UI.
 */
import { rpc } from "./rpc.ts";
import { formatUpgradeHostMessage, isMethodNotFoundError } from "./changes_model.ts";
import type {
  ChangesAcceptParams,
  ChangesAcceptResult,
  ChangesDiffParams,
  ChangesDiffResult,
  ChangesListParams,
  ChangesListResult,
  ChangesRejectParams,
  ChangesRejectResult,
  ChangesRejectTurnParams,
  ChangesRejectTurnResult,
  ChangesUndoParams,
  ChangesUndoResult,
  FSGitDiffParams,
  FSGitDiffResult,
  FSRef,
} from "./types.ts";

export interface ChangesRPCTransport {
  changesList(params: ChangesListParams): Promise<ChangesListResult>;
  changesDiff(params: ChangesDiffParams): Promise<ChangesDiffResult>;
  changesReject(params: ChangesRejectParams): Promise<ChangesRejectResult>;
  changesRejectTurn(params: ChangesRejectTurnParams): Promise<ChangesRejectTurnResult>;
  changesAccept(params: ChangesAcceptParams): Promise<ChangesAcceptResult>;
  changesUndo(params: ChangesUndoParams): Promise<ChangesUndoResult>;
  fsGitDiff(params: FSGitDiffParams): Promise<FSGitDiffResult>;
}

/**
 * Thrown when a brain-remote peer does not yet support changes/* (-32601),
 * allowing the UI to render a clear host-upgrade prompt.
 */
export class ChangesHostUpgradeError extends Error {
  public readonly hostLabel: string;
  constructor(hostLabel: string) {
    super(formatUpgradeHostMessage(hostLabel));
    this.name = "ChangesHostUpgradeError";
    this.hostLabel = hostLabel;
  }
}

export class ChangesClient {
  private readonly transport: ChangesRPCTransport;
  private epoch = 0;
  private sessionId: string | null = null;
  private ref: FSRef | null = null;
  private hostLabel = "this host";
  private lastRev = 0;

  constructor(transport: ChangesRPCTransport = rpc) {
    this.transport = transport;
  }

  /** Binds the client to a new active session/workspace and invalidates stale calls. */
  public setContext(
    sessionId: string | null,
    ref: FSRef | null,
    hostLabel = "this host",
  ): number {
    const sameSession = this.sessionId === sessionId;
    const sameRef =
      this.ref?.root === ref?.root && (this.ref?.hostId ?? "") === (ref?.hostId ?? "");
    this.hostLabel = hostLabel || "this host";
    if (sameSession && sameRef) {
      return this.epoch;
    }
    this.epoch++;
    this.sessionId = sessionId;
    this.ref = ref;
    this.lastRev = 0;
    return this.epoch;
  }

  public getEpoch(): number {
    return this.epoch;
  }

  public getSessionId(): string | null {
    return this.sessionId;
  }

  public getRef(): FSRef | null {
    return this.ref;
  }

  public getLastRev(): number {
    return this.lastRev;
  }

  private wrapError(err: unknown): never {
    if (isMethodNotFoundError(err)) {
      throw new ChangesHostUpgradeError(this.hostLabel);
    }
    throw err;
  }

  public async list(): Promise<ChangesListResult | null> {
    const sid = this.sessionId;
    if (!sid) return null;
    const myEpoch = this.epoch;
    try {
      const res = await this.transport.changesList({ sessionId: sid });
      if (myEpoch !== this.epoch) return null;
      this.lastRev = res.rev;
      return res;
    } catch (err) {
      if (myEpoch !== this.epoch) return null;
      this.wrapError(err);
    }
  }

  public async diff(
    path: string,
    mode: "session" | "turn" = "session",
    turn?: number,
  ): Promise<ChangesDiffResult | null> {
    const sid = this.sessionId;
    if (!sid) return null;
    const myEpoch = this.epoch;
    const params: ChangesDiffParams =
      turn !== undefined
        ? { sessionId: sid, path, mode, turn }
        : { sessionId: sid, path, mode };
    try {
      const res = await this.transport.changesDiff(params);
      if (myEpoch !== this.epoch) return null;
      return res;
    } catch (err) {
      if (myEpoch !== this.epoch) return null;
      this.wrapError(err);
    }
  }

  public async reject(
    path: string,
    hunkIds?: string[],
    ifHash?: string,
  ): Promise<ChangesRejectResult | null> {
    const sid = this.sessionId;
    if (!sid) return null;
    const myEpoch = this.epoch;
    const params: ChangesRejectParams = { sessionId: sid, path };
    if (hunkIds && hunkIds.length > 0) params.hunkIds = hunkIds;
    if (ifHash) params.ifHash = ifHash;
    try {
      const res = await this.transport.changesReject(params);
      if (myEpoch !== this.epoch) return null;
      this.lastRev = res.rev;
      return res;
    } catch (err) {
      if (myEpoch !== this.epoch) return null;
      this.wrapError(err);
    }
  }

  public async rejectTurn(turn: number): Promise<ChangesRejectTurnResult | null> {
    const sid = this.sessionId;
    if (!sid) return null;
    const myEpoch = this.epoch;
    try {
      const res = await this.transport.changesRejectTurn({ sessionId: sid, turn });
      if (myEpoch !== this.epoch) return null;
      this.lastRev = res.rev;
      return res;
    } catch (err) {
      if (myEpoch !== this.epoch) return null;
      this.wrapError(err);
    }
  }

  public async accept(path?: string, hunkIds?: string[]): Promise<ChangesAcceptResult | null> {
    const sid = this.sessionId;
    if (!sid) return null;
    const myEpoch = this.epoch;
    const params: ChangesAcceptParams = { sessionId: sid };
    if (path) params.path = path;
    if (hunkIds && hunkIds.length > 0) params.hunkIds = hunkIds;
    try {
      const res = await this.transport.changesAccept(params);
      if (myEpoch !== this.epoch) return null;
      this.lastRev = res.rev;
      return res;
    } catch (err) {
      if (myEpoch !== this.epoch) return null;
      this.wrapError(err);
    }
  }

  public async undo(expectSeq: number, count = 1): Promise<ChangesUndoResult | null> {
    const sid = this.sessionId;
    if (!sid) return null;
    const myEpoch = this.epoch;
    try {
      const res = await this.transport.changesUndo({
        sessionId: sid,
        expectSeq,
        count,
      });
      if (myEpoch !== this.epoch) return null;
      this.lastRev = res.rev;
      return res;
    } catch (err) {
      if (myEpoch !== this.epoch) return null;
      this.wrapError(err);
    }
  }

  public async gitDiff(path?: string, staged = false): Promise<FSGitDiffResult | null> {
    const ref = this.ref;
    if (!ref) return null;
    const myEpoch = this.epoch;
    const params: FSGitDiffParams = { ref, staged };
    if (path) params.path = path;
    try {
      const res = await this.transport.fsGitDiff(params);
      if (myEpoch !== this.epoch) return null;
      return res;
    } catch (err) {
      if (myEpoch !== this.epoch) return null;
      this.wrapError(err);
    }
  }
}
