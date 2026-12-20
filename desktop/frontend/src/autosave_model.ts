/**
 * Pure, DOM-free Autosave policy and trigger controller.
 * Enforces safety blockers (clean, conflict, not_editable, restored, offline,
 * agent_active) and coordinates afterDelay, onFocusChange, onWindowChange,
 * and agent-turn deferral.
 */

import type { AutoSaveMode } from "./types.ts";
import type { TimerHandle } from "./hot_exit_model.ts";

export type { AutoSaveMode };

export const DEFAULT_AUTO_SAVE_DELAY_MS = 1000;
export const MIN_AUTO_SAVE_DELAY_MS = 1000;
export const MAX_AUTO_SAVE_DELAY_MS = 60000;

export type AutoSaveBlocker =
  | "clean"
  | "conflict"
  | "not_editable"
  | "restored"
  | "offline"
  | "agent_active";

export interface AutoSaveBufferState {
  dirty: boolean;
  conflict: boolean;
  readOnly: boolean;
  truncated: boolean;
  binary: boolean;
  restoredUnconfirmed: boolean;
  hostConnected: boolean;
  agentWroteThisTurn: boolean;
}

export function parseAutoSaveMode(raw: string): AutoSaveMode {
  switch (raw.trim()) {
    case "afterDelay":
      return "afterDelay";
    case "onFocusChange":
      return "onFocusChange";
    case "onWindowChange":
      return "onWindowChange";
    default:
      return "off";
  }
}

export function clampAutoSaveDelay(raw: number | string): number {
  const n = typeof raw === "number" ? raw : Number.parseInt(raw.trim(), 10);
  if (!Number.isFinite(n)) return DEFAULT_AUTO_SAVE_DELAY_MS;
  return Math.max(MIN_AUTO_SAVE_DELAY_MS, Math.min(MAX_AUTO_SAVE_DELAY_MS, Math.floor(n)));
}

/**
 * Returns the highest-precedence reason autosave must not run for this buffer,
 * or null when autosave is allowed.
 */
export function autoSaveBlocker(s: AutoSaveBufferState): AutoSaveBlocker | null {
  if (!s.dirty) return "clean";
  if (s.conflict) return "conflict";
  if (s.readOnly || s.truncated || s.binary) return "not_editable";
  if (s.restoredUnconfirmed) return "restored";
  if (!s.hostConnected) return "offline";
  if (s.agentWroteThisTurn) return "agent_active";
  return null;
}

export interface AutoSaveWorkspaceConfig {
  mode: AutoSaveMode;
  delayMs: number;
}

export interface AutoSaveControllerDeps {
  getBufferState(wsKey: string, relPath: string): AutoSaveBufferState | null;
  saveBuffer(wsKey: string, relPath: string): Promise<boolean>;
  isWorkspaceAgentBusy?: ((wsKey: string) => boolean) | undefined;
  setTimer?: ((fn: () => void, ms: number) => TimerHandle) | undefined;
  clearTimer?: ((id: TimerHandle) => void) | undefined;
}

function bufferKey(wsKey: string, relPath: string): string {
  return `${wsKey}\0${relPath}`;
}

export class AutoSaveController {
  private readonly deps: AutoSaveControllerDeps;
  private readonly setTimerFn: (fn: () => void, ms: number) => TimerHandle;
  private readonly clearTimerFn: (id: TimerHandle) => void;
  private readonly configs = new Map<string, AutoSaveWorkspaceConfig>();
  private readonly timers = new Map<string, TimerHandle>();
  private readonly agentWrittenByWs = new Map<string, Set<string>>();
  private readonly deferredByWs = new Map<string, Set<string>>();

  constructor(deps: AutoSaveControllerDeps) {
    this.deps = deps;
    this.setTimerFn = deps.setTimer ?? ((fn, ms) => setTimeout(fn, ms));
    this.clearTimerFn = deps.clearTimer ?? ((id) => clearTimeout(id));
  }

  public setWorkspaceConfig(wsKey: string, mode: AutoSaveMode, delayMs: number): void {
    if (!wsKey) return;
    this.configs.set(wsKey, {
      mode,
      delayMs: clampAutoSaveDelay(delayMs),
    });
    if (mode !== "afterDelay") {
      this.clearWorkspaceTimers(wsKey);
    }
  }

  public getWorkspaceConfig(wsKey: string): AutoSaveWorkspaceConfig {
    return (
      this.configs.get(wsKey) ?? {
        mode: "off",
        delayMs: DEFAULT_AUTO_SAVE_DELAY_MS,
      }
    );
  }

  public markAgentWrote(wsKey: string, relPaths: readonly string[]): void {
    if (!wsKey || relPaths.length === 0) return;
    let set = this.agentWrittenByWs.get(wsKey);
    if (!set) {
      set = new Set<string>();
      this.agentWrittenByWs.set(wsKey, set);
    }
    for (const raw of relPaths) {
      const clean = raw.replace(/^\/+|\/+$/g, "");
      if (clean) set.add(clean);
    }
  }

  public isAgentWritingPath(wsKey: string, relPath: string): boolean {
    const clean = relPath.replace(/^\/+|\/+$/g, "");
    return this.agentWrittenByWs.get(wsKey)?.has(clean) ?? false;
  }

  public onDocChanged(wsKey: string, relPath: string): void {
    const cfg = this.getWorkspaceConfig(wsKey);
    if (cfg.mode !== "afterDelay") return;
    const key = bufferKey(wsKey, relPath);
    const prev = this.timers.get(key);
    if (prev !== undefined) {
      this.clearTimerFn(prev);
    }
    const handle = this.setTimerFn(() => {
      this.timers.delete(key);
      void this.attemptSave(wsKey, relPath);
    }, cfg.delayMs);
    this.timers.set(key, handle);
  }

  public onEditorBlur(wsKey: string, relPath: string): void {
    if (this.getWorkspaceConfig(wsKey).mode !== "onFocusChange") return;
    void this.attemptSave(wsKey, relPath);
  }

  public onTabDeactivated(wsKey: string, relPath: string): void {
    if (this.getWorkspaceConfig(wsKey).mode !== "onFocusChange") return;
    void this.attemptSave(wsKey, relPath);
  }

  public onWindowBlur(buffers: readonly { wsKey: string; relPath: string }[]): void {
    for (const b of buffers) {
      if (this.getWorkspaceConfig(b.wsKey).mode !== "onWindowChange") continue;
      void this.attemptSave(b.wsKey, b.relPath);
    }
  }

  public onAgentTurnDone(wsKey: string): void {
    if (this.deps.isWorkspaceAgentBusy?.(wsKey)) {
      return;
    }
    this.agentWrittenByWs.delete(wsKey);
    const deferred = this.deferredByWs.get(wsKey);
    if (!deferred || deferred.size === 0) return;
    this.deferredByWs.delete(wsKey);
    const cfg = this.getWorkspaceConfig(wsKey);
    if (cfg.mode === "off") return;
    for (const relPath of deferred) {
      void this.attemptSave(wsKey, relPath);
    }
  }

  public cancelBuffer(wsKey: string, relPath: string): void {
    const key = bufferKey(wsKey, relPath);
    const prev = this.timers.get(key);
    if (prev !== undefined) {
      this.clearTimerFn(prev);
      this.timers.delete(key);
    }
    this.deferredByWs.get(wsKey)?.delete(relPath);
  }

  public remapPaths(wsKey: string, fromRel: string, toRel: string): void {
    if (!wsKey || !fromRel || !toRel || fromRel === toRel) return;
    const prefix = `${fromRel}/`;
    const remap = (p: string): string => {
      if (p === fromRel) return toRel;
      if (p.startsWith(prefix)) return `${toRel}/${p.slice(prefix.length)}`;
      return p;
    };

    const nextTimers: Array<{ oldKey: string; newKey: string; handle: TimerHandle }> = [];
    for (const [key, handle] of this.timers) {
      const sep = key.indexOf("\0");
      if (sep < 0) continue;
      const kWs = key.slice(0, sep);
      const kRel = key.slice(sep + 1);
      if (kWs !== wsKey) continue;
      const mapped = remap(kRel);
      if (mapped !== kRel) {
        this.clearTimerFn(handle);
        nextTimers.push({ oldKey: key, newKey: bufferKey(wsKey, mapped), handle });
      }
    }
    for (const t of nextTimers) {
      this.timers.delete(t.oldKey);
      const sep = t.newKey.indexOf("\0");
      const newRel = t.newKey.slice(sep + 1);
      this.onDocChanged(wsKey, newRel);
    }

    const deferred = this.deferredByWs.get(wsKey);
    if (deferred) {
      const next = new Set<string>();
      for (const p of deferred) next.add(remap(p));
      this.deferredByWs.set(wsKey, next);
    }

    const written = this.agentWrittenByWs.get(wsKey);
    if (written) {
      const next = new Set<string>();
      for (const p of written) next.add(remap(p));
      this.agentWrittenByWs.set(wsKey, next);
    }
  }

  public dispose(): void {
    for (const handle of this.timers.values()) {
      this.clearTimerFn(handle);
    }
    this.timers.clear();
    this.deferredByWs.clear();
    this.agentWrittenByWs.clear();
  }

  private clearWorkspaceTimers(wsKey: string): void {
    const prefix = `${wsKey}\0`;
    for (const [key, handle] of this.timers) {
      if (key.startsWith(prefix)) {
        this.clearTimerFn(handle);
        this.timers.delete(key);
      }
    }
  }

  private async attemptSave(wsKey: string, relPath: string): Promise<void> {
    const state = this.deps.getBufferState(wsKey, relPath);
    if (!state) return;
    const blocker = autoSaveBlocker(state);
    if (blocker === "agent_active") {
      let set = this.deferredByWs.get(wsKey);
      if (!set) {
        set = new Set<string>();
        this.deferredByWs.set(wsKey, set);
      }
      set.add(relPath);
      return;
    }
    if (blocker !== null) return;
    await this.deps.saveBuffer(wsKey, relPath);
  }
}
