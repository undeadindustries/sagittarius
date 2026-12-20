/**
 * Pure, DOM-free Hot Exit backup scheduler.
 * Debounces dirty buffer snapshots at 1,000 ms with a 5,000 ms max-wait,
 * skips oversize buffers (> 4 MiB UTF-8), remaps keys on rename/move,
 * deletes backups when buffers become clean, and flushes all pending
 * buffers deterministically on quit.
 */

import type { HotExitMode, HotExitRecord } from "./types.ts";

export const HOT_EXIT_RECORD_VERSION = 1;
export const HOT_EXIT_DEBOUNCE_MS = 1000;
export const HOT_EXIT_MAX_WAIT_MS = 5000;
export const HOT_EXIT_MAX_BYTES = 4 * 1024 * 1024;
export const HOT_EXIT_OVERSIZE_NOTE = "Unsaved changes exceed 4 MiB backup limit";

export interface HotExitBufferSnapshot {
  wsKey: string;
  hostId?: string | undefined;
  root: string;
  relPath: string;
  untitled?: boolean | undefined;
  title?: string | undefined;
  text: string;
  eol: string;
  bom: boolean;
  baseHash: string;
  baseMtimeNano: number;
}

export interface HotExitFlushFailure {
  wsKey: string;
  relPath: string;
  reason: string;
  oversize: boolean;
}

export interface HotExitFlushResult {
  ok: boolean;
  failures: HotExitFlushFailure[];
}

export type TimerHandle = ReturnType<typeof setTimeout>;

export interface HotExitSchedulerDeps {
  saveRecord(rec: HotExitRecord): Promise<void>;
  deleteRecord(wsKey: string, relPath: string): Promise<void>;
  renameRecord?(wsKey: string, fromRel: string, toRel: string): Promise<void>;
  onStatusNote?(wsKey: string, relPath: string, note: string | null): void;
  debounceMs?: number | undefined;
  maxWaitMs?: number | undefined;
  maxBytes?: number | undefined;
  now?: (() => number) | undefined;
  setTimer?: ((fn: () => void, ms: number) => TimerHandle) | undefined;
  clearTimer?: ((id: TimerHandle) => void) | undefined;
}

interface TrackedEntry {
  snap: HotExitBufferSnapshot;
  debounceTimer: TimerHandle | null;
  maxWaitTimer: TimerHandle | null;
  dirtyPending: boolean;
  oversize: boolean;
  inFlight: Promise<void> | null;
  gen: number;
}

const utf8Encoder = new TextEncoder();

export function utf8ByteLength(text: string): number {
  return utf8Encoder.encode(text).byteLength;
}

export function parseHotExitMode(raw: string): HotExitMode {
  return raw.trim() === "off" ? "off" : "onExit";
}

function entryKey(wsKey: string, relPath: string): string {
  return `${wsKey}\0${relPath}`;
}

export class HotExitScheduler {
  private readonly deps: HotExitSchedulerDeps;
  private readonly debounceMs: number;
  private readonly maxWaitMs: number;
  private readonly maxBytes: number;
  private readonly nowFn: () => number;
  private readonly setTimerFn: (fn: () => void, ms: number) => TimerHandle;
  private readonly clearTimerFn: (id: TimerHandle) => void;
  private readonly entries = new Map<string, TrackedEntry>();
  private enabled = true;

  constructor(deps: HotExitSchedulerDeps) {
    this.deps = deps;
    this.debounceMs = deps.debounceMs ?? HOT_EXIT_DEBOUNCE_MS;
    this.maxWaitMs = deps.maxWaitMs ?? HOT_EXIT_MAX_WAIT_MS;
    this.maxBytes = deps.maxBytes ?? HOT_EXIT_MAX_BYTES;
    this.nowFn = deps.now ?? (() => Date.now());
    this.setTimerFn = deps.setTimer ?? ((fn, ms) => setTimeout(fn, ms));
    this.clearTimerFn = deps.clearTimer ?? ((id) => clearTimeout(id));
  }

  public setEnabled(enabled: boolean): void {
    this.enabled = enabled;
    if (!enabled) {
      for (const entry of this.entries.values()) {
        this.clearEntryTimers(entry);
      }
    }
  }

  public isEnabled(): boolean {
    return this.enabled;
  }

  public markDirty(snap: HotExitBufferSnapshot): void {
    if (!snap.wsKey || !snap.relPath) return;
    const key = entryKey(snap.wsKey, snap.relPath);
    let entry = this.entries.get(key);
    if (!entry) {
      entry = {
        snap,
        debounceTimer: null,
        maxWaitTimer: null,
        dirtyPending: false,
        oversize: false,
        inFlight: null,
        gen: 0,
      };
      this.entries.set(key, entry);
    } else {
      entry.snap = snap;
    }
    entry.gen++;

    if (utf8ByteLength(snap.text) > this.maxBytes) {
      this.clearEntryTimers(entry);
      entry.dirtyPending = false;
      if (!entry.oversize) {
        entry.oversize = true;
        this.deps.onStatusNote?.(snap.wsKey, snap.relPath, HOT_EXIT_OVERSIZE_NOTE);
      }
      return;
    }

    if (entry.oversize) {
      entry.oversize = false;
      this.deps.onStatusNote?.(snap.wsKey, snap.relPath, null);
    }

    entry.dirtyPending = true;
    if (!this.enabled) return;

    if (entry.debounceTimer !== null) {
      this.clearTimerFn(entry.debounceTimer);
      entry.debounceTimer = null;
    }
    const targetEntry = entry;
    entry.debounceTimer = this.setTimerFn(() => {
      targetEntry.debounceTimer = null;
      void this.flushEntry(targetEntry);
    }, this.debounceMs);

    if (entry.maxWaitTimer === null) {
      entry.maxWaitTimer = this.setTimerFn(() => {
        targetEntry.maxWaitTimer = null;
        void this.flushEntry(targetEntry);
      }, this.maxWaitMs);
    }
  }

  public async markClean(wsKey: string, relPath: string): Promise<void> {
    if (!wsKey || !relPath) return;
    const key = entryKey(wsKey, relPath);
    const entry = this.entries.get(key);
    if (entry) {
      this.clearEntryTimers(entry);
      entry.dirtyPending = false;
      entry.gen++;
      if (entry.oversize) {
        entry.oversize = false;
        this.deps.onStatusNote?.(wsKey, relPath, null);
      }
      this.entries.delete(key);
      if (entry.inFlight) {
        await entry.inFlight.catch(() => undefined);
      }
    }
    try {
      await this.deps.deleteRecord(wsKey, relPath);
    } catch {
      // Deleting a nonexistent or inaccessible backup is non-fatal.
    }
  }

  public async remapPaths(wsKey: string, fromRel: string, toRel: string): Promise<void> {
    if (!wsKey || !fromRel || !toRel || fromRel === toRel) return;
    const prefix = `${fromRel}/`;
    const updates: Array<{ oldKey: string; newKey: string; newRel: string; entry: TrackedEntry }> = [];
    for (const [key, entry] of this.entries) {
      if (
        entry.snap.wsKey !== wsKey ||
        entry.snap.untitled ||
        entry.snap.relPath.startsWith("untitled:")
      ) {
        continue;
      }
      const rel = entry.snap.relPath;
      if (rel === fromRel) {
        updates.push({ oldKey: key, newKey: entryKey(wsKey, toRel), newRel: toRel, entry });
      } else if (rel.startsWith(prefix)) {
        const nextRel = `${toRel}/${rel.slice(prefix.length)}`;
        updates.push({ oldKey: key, newKey: entryKey(wsKey, nextRel), newRel: nextRel, entry });
      }
    }
    for (const u of updates) {
      this.entries.delete(u.oldKey);
    }
    const prevInFlights: Promise<void>[] = [];
    let releaseRenameBarrier = () => {};
    const renameBarrier = new Promise<void>((resolve) => {
      releaseRenameBarrier = resolve;
    });
    for (const u of updates) {
      if (u.entry.inFlight) {
        prevInFlights.push(u.entry.inFlight.catch(() => undefined));
      }
      // Chain renameBarrier onto entry.inFlight synchronously BEFORE any
      // queued saveEntryNow can wake up and write under newRel, so
      // renameRecord(fromRel -> toRel) always runs before later saves to newRel.
      u.entry.inFlight = renameBarrier;
      u.entry.snap = { ...u.entry.snap, relPath: u.newRel };
      this.entries.set(u.newKey, u.entry);
    }
    try {
      if (prevInFlights.length > 0) {
        await Promise.all(prevInFlights);
      }
      if (this.deps.renameRecord) {
        try {
          await this.deps.renameRecord(wsKey, fromRel, toRel);
        } catch {
          // Non-fatal: next debounced save writes under the new path.
        }
      }
    } finally {
      for (const u of updates) {
        if (u.entry.inFlight === renameBarrier) {
          u.entry.inFlight = null;
        }
      }
      releaseRenameBarrier();
    }
  }

  public async flushAll(
    extraDirty?: readonly HotExitBufferSnapshot[],
  ): Promise<HotExitFlushResult> {
    if (extraDirty) {
      for (const snap of extraDirty) {
        if (!snap.wsKey || !snap.relPath) continue;
        const key = entryKey(snap.wsKey, snap.relPath);
        const existing = this.entries.get(key);
        if (existing) {
          existing.snap = snap;
          existing.dirtyPending = true;
          existing.oversize = utf8ByteLength(snap.text) > this.maxBytes;
        } else {
          this.entries.set(key, {
            snap,
            debounceTimer: null,
            maxWaitTimer: null,
            dirtyPending: true,
            oversize: utf8ByteLength(snap.text) > this.maxBytes,
            inFlight: null,
            gen: 1,
          });
        }
      }
    }

    const failures: HotExitFlushFailure[] = [];
    const tasks: Promise<void>[] = [];

    for (const entry of Array.from(this.entries.values())) {
      this.clearEntryTimers(entry);
      const { wsKey, relPath } = entry.snap;
      if (utf8ByteLength(entry.snap.text) > this.maxBytes) {
        entry.oversize = true;
        entry.dirtyPending = false;
        this.deps.onStatusNote?.(wsKey, relPath, HOT_EXIT_OVERSIZE_NOTE);
        failures.push({
          wsKey,
          relPath,
          reason: HOT_EXIT_OVERSIZE_NOTE,
          oversize: true,
        });
        continue;
      }
      entry.oversize = false;
      tasks.push(
        this.saveEntryNow(entry).catch((err: unknown) => {
          failures.push({
            wsKey,
            relPath,
            reason: err instanceof Error ? err.message : String(err),
            oversize: false,
          });
        }),
      );
    }

    await Promise.all(tasks);
    return { ok: failures.length === 0, failures };
  }

  public dispose(): void {
    for (const entry of this.entries.values()) {
      this.clearEntryTimers(entry);
    }
    this.entries.clear();
  }

  private clearEntryTimers(entry: TrackedEntry): void {
    if (entry.debounceTimer !== null) {
      this.clearTimerFn(entry.debounceTimer);
      entry.debounceTimer = null;
    }
    if (entry.maxWaitTimer !== null) {
      this.clearTimerFn(entry.maxWaitTimer);
      entry.maxWaitTimer = null;
    }
  }

  private async flushEntry(entry: TrackedEntry): Promise<void> {
    this.clearEntryTimers(entry);
    if (!this.enabled || !entry.dirtyPending || entry.oversize) return;
    try {
      await this.saveEntryNow(entry);
    } catch {
      // Background backup failure is non-fatal; flushAll on quit surfaces errors.
    }
  }

  private async saveEntryNow(entry: TrackedEntry): Promise<void> {
    while (entry.inFlight) {
      await entry.inFlight.catch(() => undefined);
    }
    const key = entryKey(entry.snap.wsKey, entry.snap.relPath);
    if (this.entries.get(key) !== entry) {
      return;
    }
    const snap = entry.snap;
    const savedGen = entry.gen;
    const rec: HotExitRecord = {
      v: HOT_EXIT_RECORD_VERSION,
      wsKey: snap.wsKey,
      ...(snap.hostId ? { hostId: snap.hostId } : {}),
      root: snap.root,
      relPath: snap.relPath,
      ...(snap.untitled ? { untitled: true } : {}),
      ...(snap.title ? { title: snap.title } : {}),
      text: snap.text,
      eol: snap.eol || "lf",
      bom: snap.bom,
      baseHash: snap.baseHash,
      baseMtimeNano: snap.baseMtimeNano,
      savedAt: new Date(this.nowFn()).toISOString(),
    };
    const p = this.deps.saveRecord(rec);
    entry.inFlight = p;
    try {
      await p;
      if (entry.gen === savedGen) {
        entry.dirtyPending = false;
      }
    } finally {
      if (entry.inFlight === p) {
        entry.inFlight = null;
      }
    }
  }
}
