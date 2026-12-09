/**
 * Epoch-guarded RPC client for workspace-scoped integrated PTY terminals.
 * Switching workspaces bumps the epoch so stale in-flight responses are
 * discarded cleanly instead of attaching to the wrong workspace.
 */
import { isMethodNotFoundError } from "./changes_model.ts";
import { rpc } from "./rpc.ts";
import {
  bytesToBase64,
  chunkUtf8Bytes,
  clampTerminalSize,
  formatTerminalUpgradeMessage,
  terminalWorkspaceKey,
} from "./terminal_model.ts";
import type {
  FSRef,
  OKResult,
  TerminalAckParams,
  TerminalAttachParams,
  TerminalAttachResult,
  TerminalCreateParams,
  TerminalCreateResult,
  TerminalIDParams,
  TerminalInfo,
  TerminalListParams,
  TerminalListResult,
  TerminalRenameParams,
  TerminalResizeParams,
  TerminalWriteParams,
} from "./types.ts";

export interface TerminalRPCTransport {
  terminalCreate(params: TerminalCreateParams): Promise<TerminalCreateResult>;
  terminalList(params: TerminalListParams): Promise<TerminalListResult>;
  terminalAttach(params: TerminalAttachParams): Promise<TerminalAttachResult>;
  terminalDetach(params: TerminalIDParams): Promise<OKResult>;
  terminalWrite(params: TerminalWriteParams): Promise<OKResult>;
  terminalResize(params: TerminalResizeParams): Promise<OKResult>;
  terminalRename(params: TerminalRenameParams): Promise<TerminalInfo>;
  terminalAck(params: TerminalAckParams): Promise<OKResult>;
  terminalKill(params: TerminalIDParams): Promise<OKResult>;
}

export class TerminalHostUpgradeError extends Error {
  public readonly hostLabel: string;
  constructor(hostLabel: string) {
    super(formatTerminalUpgradeMessage(hostLabel));
    this.name = "TerminalHostUpgradeError";
    this.hostLabel = hostLabel;
  }
}

export class TerminalClient {
  private readonly transport: TerminalRPCTransport;
  private epoch = 0;
  private ref: FSRef | null = null;
  private hostLabel = "this host";

  constructor(transport: TerminalRPCTransport = rpc) {
    this.transport = transport;
  }

  public setWorkspace(ref: FSRef | null, hostLabel?: string): number {
    const prevKey = terminalWorkspaceKey(this.ref);
    const nextKey = terminalWorkspaceKey(ref);
    if (prevKey !== nextKey) {
      this.epoch++;
    }
    this.ref = ref ? { root: ref.root, ...(ref.hostId ? { hostId: ref.hostId } : {}) } : null;
    this.hostLabel = hostLabel?.trim() || ref?.hostId?.trim() || "this host";
    return this.epoch;
  }

  public currentEpoch(): number {
    return this.epoch;
  }

  public currentRef(): FSRef | null {
    return this.ref;
  }

  public currentWorkspaceKey(): string {
    return terminalWorkspaceKey(this.ref);
  }

  public isEpochCurrent(epoch: number): boolean {
    return epoch === this.epoch;
  }

  /** Invalidates any in-flight RPCs from before a reconnect or reset. */
  public bumpEpoch(): void {
    this.epoch++;
  }

  public async list(): Promise<TerminalInfo[] | null> {
    const ref = this.ref;
    if (!ref) return [];
    const epoch = this.epoch;
    try {
      const res = await this.transport.terminalList({ ref });
      if (epoch !== this.epoch) return null;
      return res.terminals ?? [];
    } catch (err) {
      throw this.wrapError(err);
    }
  }

  public async create(opts?: {
    cwd?: string;
    title?: string;
    rows?: number;
    cols?: number;
  }): Promise<TerminalInfo | null> {
    const ref = this.ref;
    if (!ref) return null;
    const epoch = this.epoch;
    const params: TerminalCreateParams = { ref };
    if (opts?.cwd) params.cwd = opts.cwd;
    if (opts?.title) params.title = opts.title;
    if (opts?.rows && opts?.cols) {
      const clamped = clampTerminalSize(opts.rows, opts.cols);
      params.rows = clamped.rows;
      params.cols = clamped.cols;
    }
    try {
      const res = await this.transport.terminalCreate(params);
      if (epoch !== this.epoch) return null;
      return res.terminal;
    } catch (err) {
      throw this.wrapError(err);
    }
  }

  public async attach(
    termId: string,
    dims?: { rows: number; cols: number },
  ): Promise<TerminalAttachResult | null> {
    const ref = this.ref;
    if (!ref) return null;
    const epoch = this.epoch;
    const params: TerminalAttachParams = { ref, termId };
    if (dims) {
      const clamped = clampTerminalSize(dims.rows, dims.cols);
      params.rows = clamped.rows;
      params.cols = clamped.cols;
    }
    try {
      const res = await this.transport.terminalAttach(params);
      if (epoch !== this.epoch) {
        // The daemon registered a live subscription we will never consume;
        // release it so output and credit do not pile up for a dead view.
        // Skip when we are back on the same workspace (A -> B -> A): the
        // subscriber id is per client, so a detach here would cancel the
        // fresh attach issued by the remount.
        if (res?.terminal.running && terminalWorkspaceKey(this.ref) !== terminalWorkspaceKey(ref)) {
          void this.detach(termId, ref);
        }
        return null;
      }
      return res;
    } catch (err) {
      throw this.wrapError(err);
    }
  }

  public async detach(termId: string, overrideRef?: FSRef): Promise<void> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return;
    try {
      await this.transport.terminalDetach({ ref, termId });
    } catch {
      // Best-effort cleanup on workspace switch or unmount.
    }
  }

  public async writeText(termId: string, text: string): Promise<void> {
    const ref = this.ref;
    if (!ref || !text) return;
    const chunks = chunkUtf8Bytes(text);
    for (const chunk of chunks) {
      await this.transport.terminalWrite({
        ref,
        termId,
        data: bytesToBase64(chunk),
      });
    }
  }

  public async resize(termId: string, rows: number, cols: number): Promise<void> {
    const ref = this.ref;
    if (!ref) return;
    const clamped = clampTerminalSize(rows, cols);
    await this.transport.terminalResize({
      ref,
      termId,
      rows: clamped.rows,
      cols: clamped.cols,
    });
  }

  public async rename(termId: string, title: string): Promise<TerminalInfo | null> {
    const ref = this.ref;
    if (!ref) return null;
    const epoch = this.epoch;
    const res = await this.transport.terminalRename({ ref, termId, title });
    if (epoch !== this.epoch) return null;
    return res;
  }

  public ack(termId: string, bytes: number, overrideRef?: FSRef): void {
    const ref = overrideRef ?? this.ref;
    if (!ref || bytes <= 0) return;
    void this.transport.terminalAck({ ref, termId, bytes }).catch(() => {});
  }

  public async kill(termId: string): Promise<void> {
    const ref = this.ref;
    if (!ref) return;
    await this.transport.terminalKill({ ref, termId });
  }

  private wrapError(err: unknown): unknown {
    if (isMethodNotFoundError(err)) {
      return new TerminalHostUpgradeError(this.hostLabel);
    }
    return err;
  }
}
