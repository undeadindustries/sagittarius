export const DEFAULT_UNDO_STEPS = 50;

export type FileOpRecord =
  | {
      kind: "create";
      createdPath: string;
      entryKind: "file" | "dir";
      /** Populated when undone into project trash so Redo restores it. */
      trashId?: string | undefined;
    }
  | {
      kind: "rename";
      moves: Array<{ from: string; to: string }>;
    }
  | {
      kind: "trash";
      trashed: Array<{ path: string; trashId: string }>;
    }
  | {
      kind: "copy";
      copies: Array<{ from: string; to: string; trashId?: string | undefined }>;
    }
  | {
      kind: "upload";
      uploadedPaths: string[];
      replaced: Array<{ path: string; trashId: string }>;
      /** Populated when undone so Redo restores uploaded items and re-trashes replaced ones. */
      undoneTrashIds?: string[] | undefined;
      /** True when recorded by a cross-workspace paste rather than a drag-and-drop upload. */
      isPaste?: boolean | undefined;
    };

export interface CrossWorkspacePasteRecord {
  srcWsKey: string;
  dstWsKey: string;
  mode: "copy" | "cut";
  createdPaths: readonly string[];
  replaced?: ReadonlyArray<{ path: string; trashId: string }> | undefined;
  trashedSources?: ReadonlyArray<{ path: string; trashId: string }> | undefined;
}

export interface FileOpsDriver {
  create(relPath: string, kind: "file" | "dir"): Promise<void>;
  rename(from: string, to: string): Promise<void>;
  copy(from: string, to: string): Promise<void>;
  trash(paths: string[]): Promise<Array<{ path: string; trashId: string }>>;
  restore(trashIds: string[]): Promise<{ restoredPaths: string[]; conflicts: string[] }>;
}

/** Human-readable summary of a file operation for toast notifications and screen readers. */
export function describeFileOp(op: FileOpRecord, direction: "do" | "undo" | "redo"): string {
  const prefix = direction === "undo" ? "Undid " : direction === "redo" ? "Redid " : "";
  switch (op.kind) {
    case "create":
      return direction === "do"
        ? `Created ${op.createdPath}`
        : `${prefix}create ${op.createdPath}`;
    case "rename": {
      const n = op.moves.length;
      if (n === 1 && op.moves[0]) {
        return direction === "do"
          ? `Moved ${op.moves[0].from} → ${op.moves[0].to}`
          : `${prefix}move ${op.moves[0].from}`;
      }
      return direction === "do" ? `Moved ${n} items` : `${prefix}move of ${n} items`;
    }
    case "trash": {
      const n = op.trashed.length;
      if (n === 1 && op.trashed[0]) {
        return direction === "do"
          ? `Deleted ${op.trashed[0].path}`
          : `${prefix}delete of ${op.trashed[0].path}`;
      }
      return direction === "do" ? `Deleted ${n} items` : `${prefix}delete of ${n} items`;
    }
    case "copy": {
      const n = op.copies.length;
      if (n === 1 && op.copies[0]) {
        return direction === "do"
          ? `Copied to ${op.copies[0].to}`
          : `${prefix}copy ${op.copies[0].to}`;
      }
      return direction === "do" ? `Copied ${n} items` : `${prefix}copy of ${n} items`;
    }
    case "upload": {
      const n = op.uploadedPaths.length;
      const doVerb = op.isPaste ? "Pasted" : "Uploaded";
      const noun = op.isPaste ? "paste" : "upload";
      if (n === 1 && op.uploadedPaths[0]) {
        return direction === "do"
          ? `${doVerb} ${op.uploadedPaths[0]}`
          : `${prefix}${noun} of ${op.uploadedPaths[0]}`;
      }
      return direction === "do" ? `${doVerb} ${n} items` : `${prefix}${noun} of ${n} items`;
    }
  }
}

interface WorkspaceStacks {
  undo: FileOpRecord[];
  redo: FileOpRecord[];
}

/**
 * Per-workspace bounded undo/redo stack for file-tree operations (kept in memory
 * until the app quits, capped by `files.undoSteps`).
 */
class PartialUndoError extends Error {
  public readonly remainingOp: FileOpRecord | null;

  constructor(message: string, remainingOp: FileOpRecord | null) {
    super(message);
    this.name = "PartialUndoError";
    this.remainingOp = remainingOp;
  }
}

export class WorkspaceFileOpsHistory {
  private readonly stacks = new Map<string, WorkspaceStacks>();
  private readonly locks = new Map<string, Promise<unknown>>();
  private maxSteps = DEFAULT_UNDO_STEPS;

  public setMaxSteps(steps: number): void {
    if (!Number.isFinite(steps)) return;
    this.maxSteps = Math.max(1, Math.min(500, Math.floor(steps)));
    for (const s of this.stacks.values()) {
      if (s.undo.length > this.maxSteps) {
        s.undo.splice(0, s.undo.length - this.maxSteps);
      }
    }
  }

  public canUndo(wsKey: string): boolean {
    return (this.stacks.get(wsKey)?.undo.length ?? 0) > 0;
  }

  public canRedo(wsKey: string): boolean {
    return (this.stacks.get(wsKey)?.redo.length ?? 0) > 0;
  }

  public peekUndo(wsKey: string): FileOpRecord | undefined {
    const s = this.stacks.get(wsKey);
    return s?.undo[s.undo.length - 1];
  }

  public record(wsKey: string, op: FileOpRecord): void {
    if (!wsKey) return;
    const s = this.ensure(wsKey);
    s.undo.push(op);
    if (s.undo.length > this.maxSteps) {
      s.undo.splice(0, s.undo.length - this.maxSteps);
    }
    s.redo = [];
  }

  /**
   * Records paired undo operations for a cross-workspace copy or cut:
   * destination gets an upload/paste op for created paths (and any replaced
   * trash items); source gets a trash op on cut when sources were trashed.
   */
  public recordCrossWorkspacePaste(rec: CrossWorkspacePasteRecord): {
    dstOp: FileOpRecord | null;
    srcOp: FileOpRecord | null;
  } {
    let dstOp: FileOpRecord | null = null;
    let srcOp: FileOpRecord | null = null;

    if (rec.dstWsKey && rec.createdPaths.length > 0) {
      dstOp = {
        kind: "upload",
        uploadedPaths: [...rec.createdPaths],
        replaced: [...(rec.replaced ?? [])],
        isPaste: true,
      };
      this.record(rec.dstWsKey, dstOp);
    }

    if (
      rec.mode === "cut" &&
      rec.srcWsKey &&
      rec.trashedSources &&
      rec.trashedSources.length > 0
    ) {
      srcOp = {
        kind: "trash",
        trashed: [...rec.trashedSources],
      };
      this.record(rec.srcWsKey, srcOp);
    }

    return { dstOp, srcOp };
  }

  /** Executes the inverse of the top undo operation; preserves stack entry on conflict/error. */
  public undo(wsKey: string, driver: FileOpsDriver): Promise<FileOpRecord | null> {
    return this.serialize(wsKey, () => this.undoLocked(wsKey, driver));
  }

  /** Executes undo only when expectedOp is still at the top of wsKey's undo stack. */
  public undoSpecific(
    wsKey: string,
    expectedOp: FileOpRecord,
    driver: FileOpsDriver,
  ): Promise<FileOpRecord | null> {
    return this.serialize(wsKey, async () => {
      if (this.peekUndo(wsKey) !== expectedOp) {
        return null;
      }
      return this.undoLocked(wsKey, driver);
    });
  }

  /** Re-applies the top redo operation; preserves stack entry on conflict/error. */
  public redo(wsKey: string, driver: FileOpsDriver): Promise<FileOpRecord | null> {
    return this.serialize(wsKey, async () => {
      const s = this.stacks.get(wsKey);
      const op = s?.redo.pop();
      if (!s || !op) return null;

      try {
        const updated = await executeForwardAgain(op, driver);
        s.undo.push(updated);
        if (s.undo.length > this.maxSteps) {
          s.undo.splice(0, s.undo.length - this.maxSteps);
        }
        return updated;
      } catch (err) {
        s.redo.push(op);
        throw err;
      }
    });
  }

  private async undoLocked(wsKey: string, driver: FileOpsDriver): Promise<FileOpRecord | null> {
    const s = this.stacks.get(wsKey);
    const op = s?.undo.pop();
    if (!s || !op) return null;

    try {
      const updated = await executeInverse(op, driver);
      s.redo.push(updated);
      return updated;
    } catch (err) {
      if (err instanceof PartialUndoError) {
        if (err.remainingOp) {
          s.undo.push(err.remainingOp);
        }
      } else {
        s.undo.push(op);
      }
      throw err;
    }
  }

  private serialize<T>(wsKey: string, fn: () => Promise<T>): Promise<T> {
    const prev = this.locks.get(wsKey) ?? Promise.resolve();
    const next = prev.then(fn, fn);
    const settled = next.then(
      () => undefined,
      () => undefined,
    );
    this.locks.set(wsKey, settled);
    void settled.then(() => {
      if (this.locks.get(wsKey) === settled) {
        this.locks.delete(wsKey);
      }
    });
    return next;
  }

  private ensure(wsKey: string): WorkspaceStacks {
    let s = this.stacks.get(wsKey);
    if (!s) {
      s = { undo: [], redo: [] };
      this.stacks.set(wsKey, s);
    }
    return s;
  }
}

async function executeInverse(op: FileOpRecord, driver: FileOpsDriver): Promise<FileOpRecord> {
  switch (op.kind) {
    case "create": {
      const items = await driver.trash([op.createdPath]);
      const tid = items[0]?.trashId;
      return { ...op, trashId: tid };
    }
    case "rename": {
      const completed: Array<{ from: string; to: string }> = [];
      try {
        for (let i = op.moves.length - 1; i >= 0; i--) {
          const mv = op.moves[i];
          if (mv) {
            await driver.rename(mv.to, mv.from);
            completed.push(mv);
          }
        }
      } catch (err) {
        for (let j = completed.length - 1; j >= 0; j--) {
          const done = completed[j];
          if (done) {
            await driver.rename(done.from, done.to).catch(() => undefined);
          }
        }
        throw err;
      }
      return op;
    }
    case "trash": {
      const ids = op.trashed.map((t) => t.trashId).filter(Boolean);
      const res = await driver.restore(ids);
      if (res.conflicts.length > 0) {
        const restoredSet = new Set(res.restoredPaths);
        const remaining = op.trashed.filter((t) => !restoredSet.has(t.path));
        throw new PartialUndoError(
          `Can't undo delete: ${res.conflicts[0]} already exists on disk.`,
          remaining.length > 0 ? { kind: "trash", trashed: remaining } : null,
        );
      }
      return op;
    }
    case "copy": {
      const targets = op.copies.map((c) => c.to);
      const trashed = await driver.trash(targets);
      const byPath = new Map(trashed.map((t) => [t.path, t.trashId]));
      return {
        kind: "copy",
        copies: op.copies.map((c) => ({
          ...c,
          trashId: byPath.get(c.to),
        })),
      };
    }
    case "upload": {
      const trashedUploads = await driver.trash(op.uploadedPaths);
      const undoneIds = trashedUploads.map((t) => t.trashId).filter(Boolean);
      const replaceIds = op.replaced.map((r) => r.trashId).filter(Boolean);
      if (replaceIds.length > 0) {
        const res = await driver.restore(replaceIds);
        if (res.conflicts.length > 0) {
          const restoredSet = new Set(res.restoredPaths);
          const remaining = op.replaced
            .filter((r) => !restoredSet.has(r.path))
            .map((r) => ({ path: r.path, trashId: r.trashId }));
          throw new PartialUndoError(
            `Can't restore replaced file: ${res.conflicts[0]} already exists.`,
            remaining.length > 0 ? { kind: "trash", trashed: remaining } : null,
          );
        }
      }
      return {
        kind: "upload",
        uploadedPaths: op.uploadedPaths,
        replaced: op.replaced,
        undoneTrashIds: undoneIds,
        ...(op.isPaste ? { isPaste: true } : {}),
      };
    }
  }
}

async function executeForwardAgain(op: FileOpRecord, driver: FileOpsDriver): Promise<FileOpRecord> {
  switch (op.kind) {
    case "create": {
      if (op.trashId) {
        const res = await driver.restore([op.trashId]);
        if (res.conflicts.length > 0) {
          throw new Error(`Can't redo create: ${res.conflicts[0]} already exists on disk.`);
        }
        return { kind: "create", createdPath: op.createdPath, entryKind: op.entryKind };
      }
      await driver.create(op.createdPath, op.entryKind);
      return op;
    }
    case "rename": {
      const completed: Array<{ from: string; to: string }> = [];
      try {
        for (const mv of op.moves) {
          await driver.rename(mv.from, mv.to);
          completed.push(mv);
        }
      } catch (err) {
        for (let j = completed.length - 1; j >= 0; j--) {
          const done = completed[j];
          if (done) {
            await driver.rename(done.to, done.from).catch(() => undefined);
          }
        }
        throw err;
      }
      return op;
    }
    case "trash": {
      const paths = op.trashed.map((t) => t.path);
      const items = await driver.trash(paths);
      return {
        kind: "trash",
        trashed: items.map((it) => ({ path: it.path, trashId: it.trashId })),
      };
    }
    case "copy": {
      const ids = op.copies.map((c) => c.trashId).filter((x): x is string => Boolean(x));
      if (ids.length === op.copies.length && ids.length > 0) {
        const res = await driver.restore(ids);
        if (res.conflicts.length > 0) {
          throw new Error(`Can't redo copy: ${res.conflicts[0]} already exists on disk.`);
        }
        return {
          kind: "copy",
          copies: op.copies.map((c) => ({ from: c.from, to: c.to })),
        };
      }
      for (const c of op.copies) {
        await driver.copy(c.from, c.to);
      }
      return {
        kind: "copy",
        copies: op.copies.map((c) => ({ from: c.from, to: c.to })),
      };
    }
    case "upload": {
      const nextReplaced: Array<{ path: string; trashId: string }> = [];
      if (op.replaced.length > 0) {
        const reTrashed = await driver.trash(op.replaced.map((r) => r.path));
        for (const rt of reTrashed) {
          nextReplaced.push({ path: rt.path, trashId: rt.trashId });
        }
      }
      const restoreIds = (op.undoneTrashIds ?? []).filter(Boolean);
      if (restoreIds.length > 0) {
        const res = await driver.restore(restoreIds);
        if (res.conflicts.length > 0) {
          throw new Error(`Can't redo upload: ${res.conflicts[0]} already exists on disk.`);
        }
      }
      return {
        kind: "upload",
        uploadedPaths: op.uploadedPaths,
        replaced: nextReplaced,
        ...(op.isPaste ? { isPaste: true } : {}),
      };
    }
  }
}
