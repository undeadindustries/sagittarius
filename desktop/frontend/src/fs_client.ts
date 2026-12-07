import { rpc } from "./rpc.ts";
import type {
  FSCopyResult,
  FSCreateResult,
  FSEntry,
  FSGitStatusResult,
  FSIndexResult,
  FSListResult,
  FSReadResult,
  FSRef,
  FSRenameResult,
  FSRestoreResult,
  FSStatBatchResult,
  FSStatResult,
  FSTrashListResult,
  FSTrashPurgeResult,
  FSTrashResult,
  FSWriteResult,
} from "./types.ts";

export const LOCAL_POLL_INTERVAL_MS = 4000;
export const REMOTE_POLL_INTERVAL_MS = 10000;
export const MAX_STAT_BATCH_PATHS = 500;

export interface WorkspaceFSWatchCallbacks {
  getTrackedPaths(): string[];
  isPanelVisible(): boolean;
  onStatBatch(ref: FSRef, res: FSStatBatchResult): void;
}

/**
 * Stale-safe workspace filesystem client + batched `fs/statBatch` poller.
 * Drops responses belonging to a superseded workspace root so rapid project
 * switches never mix directory entries across workspaces.
 */
export class WorkspaceFSClient {
  private ref: FSRef | null = null;
  private workspaceEpoch = 0;
  private gitStatusSeq = 0;
  private pollTimer: ReturnType<typeof setInterval> | null = null;
  private pollInFlight = false;
  private readonly watchCb: WorkspaceFSWatchCallbacks;

  constructor(watchCb: WorkspaceFSWatchCallbacks) {
    this.watchCb = watchCb;
    window.addEventListener("focus", () => {
      void this.pollNow();
    });
  }

  public getRef(): FSRef | null {
    return this.ref;
  }

  public isRemote(): boolean {
    return Boolean(this.ref?.hostId);
  }

  public setWorkspace(root: string, hostId: string): boolean {
    const cleanRoot = root.trim();
    const cleanHost = hostId.trim();
    const prevRoot = this.ref?.root ?? "";
    const prevHost = this.ref?.hostId ?? "";
    if (cleanRoot === prevRoot && cleanHost === prevHost) {
      return false;
    }
    this.workspaceEpoch++;
    this.gitStatusSeq++;
    this.ref = cleanRoot
      ? { root: cleanRoot, ...(cleanHost ? { hostId: cleanHost } : {}) }
      : null;
    this.restartPollTimer();
    return true;
  }

  public epoch(): number {
    return this.workspaceEpoch;
  }

  public async list(
    dirRel = "",
    offset = 0,
    limit = 5000,
    overrideRef?: FSRef,
  ): Promise<{ epoch: number; res: FSListResult } | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    const reqEpoch = this.workspaceEpoch;
    const res = await rpc.fsList({
      ref,
      ...(dirRel ? { path: dirRel } : {}),
      ...(offset > 0 ? { offset } : {}),
      limit,
    });
    if (!overrideRef && reqEpoch !== this.workspaceEpoch) return null;
    return { epoch: reqEpoch, res };
  }

  public async stat(relPath: string, includeHash = false): Promise<FSStatResult | null> {
    if (!this.ref) return null;
    const reqEpoch = this.workspaceEpoch;
    const res = await rpc.fsStat({
      ref: this.ref,
      path: relPath,
      ...(includeHash ? { includeHash: true } : {}),
    });
    if (reqEpoch !== this.workspaceEpoch) return null;
    return res;
  }

  public async read(relPath: string, offset = 0, length = 0): Promise<FSReadResult | null> {
    if (!this.ref) return null;
    const reqEpoch = this.workspaceEpoch;
    const res = await rpc.fsRead({
      ref: this.ref,
      path: relPath,
      ...(offset > 0 ? { offset } : {}),
      ...(length > 0 ? { length } : {}),
    });
    if (reqEpoch !== this.workspaceEpoch) return null;
    return res;
  }

  public async index(): Promise<FSIndexResult | null> {
    if (!this.ref) return null;
    const reqEpoch = this.workspaceEpoch;
    const res = await rpc.fsIndex({ ref: this.ref });
    if (reqEpoch !== this.workspaceEpoch) return null;
    return res;
  }

  public async gitStatus(): Promise<FSGitStatusResult | null> {
    if (!this.ref) return null;
    const reqEpoch = this.workspaceEpoch;
    const seq = ++this.gitStatusSeq;
    const res = await rpc.fsGitStatus({ ref: this.ref });
    if (reqEpoch !== this.workspaceEpoch || seq !== this.gitStatusSeq) return null;
    return res;
  }

  public async create(
    relPath: string,
    kind: "file" | "dir",
    overrideRef?: FSRef,
  ): Promise<FSCreateResult | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    return rpc.fsCreate({ ref, path: relPath, kind });
  }

  public async write(params: {
    path: string;
    text: string;
    eol?: string | undefined;
    bom?: boolean | undefined;
    ifHash?: string | undefined;
    createOnly?: boolean | undefined;
    ref?: FSRef | undefined;
  }): Promise<FSWriteResult | null> {
    const ref = params.ref ?? this.ref;
    if (!ref) return null;
    return rpc.fsWrite({
      ref,
      path: params.path,
      text: params.text,
      ...(params.eol ? { eol: params.eol } : {}),
      ...(params.bom ? { bom: true } : {}),
      ...(params.ifHash ? { ifHash: params.ifHash } : {}),
      ...(params.createOnly ? { createOnly: true } : {}),
    });
  }

  public async rename(
    from: string,
    to: string,
    overwrite = false,
    overrideRef?: FSRef,
  ): Promise<FSRenameResult | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    return rpc.fsRename({
      ref,
      from,
      to,
      ...(overwrite ? { overwrite: true } : {}),
    });
  }

  public async copy(from: string, to: string, overrideRef?: FSRef): Promise<FSCopyResult | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    return rpc.fsCopy({ ref, from, to });
  }

  public async trash(
    paths: string[],
    permanent = false,
    overrideRef?: FSRef,
  ): Promise<FSTrashResult | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    return rpc.fsTrash({
      ref,
      paths,
      ...(permanent ? { permanent: true } : {}),
    });
  }

  public async restore(
    trashIds: string[],
    overwrite = false,
    overrideRef?: FSRef,
  ): Promise<FSRestoreResult | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    return rpc.fsRestore({
      ref,
      trashIds,
      ...(overwrite ? { overwrite: true } : {}),
    });
  }

  public async trashList(overrideRef?: FSRef): Promise<FSTrashListResult | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    const reqEpoch = this.workspaceEpoch;
    const res = await rpc.fsTrashList({ ref });
    if (!overrideRef && reqEpoch !== this.workspaceEpoch) return null;
    return res;
  }

  public async trashPurge(
    trashIds: string[],
    overrideRef?: FSRef,
  ): Promise<FSTrashPurgeResult | null> {
    const ref = overrideRef ?? this.ref;
    if (!ref) return null;
    return rpc.fsTrashPurge({ ref, trashIds });
  }

  public async pollNow(explicitPaths?: readonly string[]): Promise<void> {
    if (!this.ref || this.pollInFlight) return;
    if (!explicitPaths && (!this.watchCb.isPanelVisible() || document.hidden)) {
      return;
    }
    const tracked = explicitPaths ? [...explicitPaths] : this.watchCb.getTrackedPaths();
    if (tracked.length === 0) return;
    const capped = tracked.slice(0, MAX_STAT_BATCH_PATHS);
    const targetRef = this.ref;
    const reqEpoch = this.workspaceEpoch;

    this.pollInFlight = true;
    try {
      const res = await rpc.fsStatBatch({ ref: targetRef, paths: capped });
      if (reqEpoch === this.workspaceEpoch && this.ref) {
        this.watchCb.onStatBatch(targetRef, res);
      }
    } catch {
      // Transient poll errors (for example reconnecting SSH) stay silent.
    } finally {
      this.pollInFlight = false;
    }
  }

  private restartPollTimer(): void {
    if (this.pollTimer !== null) {
      clearInterval(this.pollTimer);
      this.pollTimer = null;
    }
    if (!this.ref) return;
    const interval = this.isRemote() ? REMOTE_POLL_INTERVAL_MS : LOCAL_POLL_INTERVAL_MS;
    this.pollTimer = setInterval(() => {
      void this.pollNow();
    }, interval);
  }
}

export type { FSEntry };
