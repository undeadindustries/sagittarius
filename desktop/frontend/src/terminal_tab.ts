/**
 * Right-panel Terminal tab controller (`PanelBodyTab`). Manages workspace-scoped
 * multi-terminal instances, lazy-loads `@xterm/xterm@6.0.0` (`terminal_xterm.ts`)
 * on first activation, streams raw base64 PTY chunks with credit backpressure,
 * and supports Find, Clear, Rename, Restart, Kill, and folder-targeted spawns.
 */
import { clearNode, el, formatError, isIMEComposing } from "./dom.ts";
import { renderPanelIcon } from "./file_icons.ts";
import { TERMINAL_TAB_ID } from "./panel_tabs.ts";
import type { PanelBodyTab } from "./right_panel.ts";
import { TerminalClient, TerminalHostUpgradeError } from "./terminal_client.ts";
import {
  AckBatcher,
  TERMINAL_ACK_THRESHOLD_BYTES,
  base64ToBytes,
  formatTerminalExitBadge,
  formatTerminalLabel,
  reconcileActiveTerminalId,
  terminalWorkspaceKey,
} from "./terminal_model.ts";
import type { XtermInstanceHandle } from "./terminal_xterm.ts";
import type { DaemonEvent, FSRef, TerminalInfo } from "./types.ts";

export interface TerminalTabCallbacks {
  isMac: boolean;
  onShowToast(message: string): void;
  onPromptRename(currentTitle: string): Promise<string | null>;
  onWorkspaceShellActivity?(): void;
}

type XtermModule = typeof import("./terminal_xterm.ts");

interface MountedTerminalEntry {
  termId: string;
  ref: FSRef;
  hostEl: HTMLDivElement;
  xterm: XtermInstanceHandle;
  ackBatcher: AckBatcher;
  attached: boolean;
  attaching: boolean;
  pendingLive: Uint8Array[];
  pendingExitNotice: string | null;
  pendingInput: string;
  writeFlushing: boolean;
  disposed: boolean;
}

export class TerminalTab implements PanelBodyTab {
  public readonly id = TERMINAL_TAB_ID;
  public readonly title = "Terminal";

  private readonly client: TerminalClient;
  private readonly cb: TerminalTabCallbacks;

  private rootEl: HTMLDivElement | null = null;
  private pillsEl: HTMLDivElement | null = null;
  private findBtnEl: HTMLButtonElement | null = null;
  private clearBtnEl: HTMLButtonElement | null = null;
  private renameBtnEl: HTMLButtonElement | null = null;
  private killBtnEl: HTMLButtonElement | null = null;
  private findBarEl: HTMLDivElement | null = null;
  private findInputEl: HTMLInputElement | null = null;
  private stageEl: HTMLDivElement | null = null;
  private statusBannerEl: HTMLDivElement | null = null;
  private emptyStateEl: HTMLDivElement | null = null;

  private xtermModPromise: Promise<XtermModule> | null = null;
  private active = false;
  private supported = true;
  private workspaceLoadedKey = "";
  private pendingCreateCwd: string | null = null;
  private pendingRunCommand: string | null = null;
  private terminals: TerminalInfo[] = [];
  private activeTermId: string | null = null;
  private readonly mounted = new Map<string, MountedTerminalEntry>();
  private readonly mounting = new Map<string, Promise<MountedTerminalEntry | null>>();
  private loadSeq = 0;

  constructor(cb: TerminalTabCallbacks, client = new TerminalClient()) {
    this.cb = cb;
    this.client = client;
  }

  public setSupported(supported: boolean): void {
    this.supported = supported;
    if (!supported) {
      this.showStatusBanner("Update Sagittarius daemon to use the integrated terminal.");
    }
  }

  public render(container: HTMLElement): void {
    clearNode(container);

    const pills = el("div", {
      className: "sag-term-pills",
      attrs: { role: "tablist", "aria-label": "Workspace terminals" },
    });

    const newBtn = el(
      "button",
      {
        className: "sag-rpanel-icon-btn sag-term-action-btn",
        title: "New terminal (Ctrl+Shift+`)",
        attrs: { type: "button", "aria-label": "New terminal" },
      },
      [renderPanelIcon("plus", 14)],
    );
    newBtn.addEventListener("click", () => {
      void this.createAndActivate();
    });

    const findBtn = el(
      "button",
      {
        className: "sag-rpanel-icon-btn sag-term-action-btn",
        title: this.cb.isMac ? "Find in terminal (⌘F)" : "Find in terminal (Ctrl+Shift+F)",
        attrs: { type: "button", "aria-label": "Find in terminal" },
      },
      [renderPanelIcon("search", 13)],
    );
    findBtn.addEventListener("click", () => this.toggleFindBar());

    const clearBtn = el(
      "button",
      {
        className: "sag-rpanel-icon-btn sag-term-action-btn",
        title: "Clear terminal scrollback",
        attrs: { type: "button", "aria-label": "Clear terminal" },
      },
      [el("span", { className: "sag-term-btn-text", text: "Clear" })],
    );
    clearBtn.addEventListener("click", () => {
      const entry = this.activeTermId ? this.mounted.get(this.activeTermId) : undefined;
      entry?.xterm.clear();
      entry?.xterm.focus();
    });

    const renameBtn = el(
      "button",
      {
        className: "sag-rpanel-icon-btn sag-term-action-btn",
        title: "Rename active terminal",
        attrs: { type: "button", "aria-label": "Rename terminal" },
      },
      [el("span", { className: "sag-term-btn-text", text: "Rename" })],
    );
    renameBtn.addEventListener("click", () => {
      void this.renameActiveTerminal();
    });

    const killBtn = el("button", {
      className: "sag-rpanel-icon-btn sag-term-action-btn sag-term-kill-btn",
      title: "Kill active terminal",
      text: "×",
      attrs: { type: "button", "aria-label": "Kill terminal" },
    });
    killBtn.addEventListener("click", () => {
      void this.killActiveTerminal();
    });

    const header = el("div", { className: "sag-term-header" }, [
      pills,
      el("div", { className: "sag-term-actions" }, [newBtn, findBtn, clearBtn, renameBtn, killBtn]),
    ]);

    const findInput = el("input", {
      className: "sag-term-find-input",
      attrs: { type: "text", placeholder: "Find in terminal...", "aria-label": "Find in terminal" },
    });
    const prevBtn = el("button", {
      className: "sag-rpanel-icon-btn",
      title: "Previous match (Shift+Enter)",
      text: "↑",
      attrs: { type: "button", "aria-label": "Previous match" },
    });
    const nextBtn = el("button", {
      className: "sag-rpanel-icon-btn",
      title: "Next match (Enter)",
      text: "↓",
      attrs: { type: "button", "aria-label": "Next match" },
    });
    const closeFindBtn = el("button", {
      className: "sag-rpanel-icon-btn",
      title: "Close find (Esc)",
      text: "×",
      attrs: { type: "button", "aria-label": "Close find" },
    });

    const runFind = (dir: "next" | "prev"): void => {
      const q = findInput.value;
      const entry = this.activeTermId ? this.mounted.get(this.activeTermId) : undefined;
      if (!entry) return;
      if (!q) {
        entry.xterm.clearSearch();
        return;
      }
      if (dir === "next") {
        entry.xterm.findNext(q);
      } else {
        entry.xterm.findPrevious(q);
      }
    };
    findInput.addEventListener("input", () => runFind("next"));
    findInput.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (ev.key === "Enter") {
        ev.preventDefault();
        runFind(ev.shiftKey ? "prev" : "next");
      }
    });
    prevBtn.addEventListener("click", () => runFind("prev"));
    nextBtn.addEventListener("click", () => runFind("next"));
    closeFindBtn.addEventListener("click", () => this.closeFindBar());

    const findBar = el(
      "div",
      { className: "sag-term-findbar", attrs: { hidden: "" } },
      [findInput, prevBtn, nextBtn, closeFindBtn],
    );
    findBar.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        this.closeFindBar();
      }
    });

    const statusBanner = el("div", {
      className: "sag-term-banner",
      attrs: { hidden: "", role: "status" },
    });

    const emptyState = el("div", { className: "sag-term-empty", attrs: { hidden: "" } });
    const stage = el("div", { className: "sag-term-stage" }, [emptyState]);

    const root = el("div", { className: "sag-term-tab" }, [header, findBar, statusBanner, stage]);
    container.appendChild(root);

    this.rootEl = root;
    this.pillsEl = pills;
    this.findBtnEl = findBtn;
    this.clearBtnEl = clearBtn;
    this.renameBtnEl = renameBtn;
    this.killBtnEl = killBtn;
    this.findBarEl = findBar;
    this.findInputEl = findInput;
    this.statusBannerEl = statusBanner;
    this.emptyStateEl = emptyState;
    this.stageEl = stage;
    this.active = true;

    this.renderPills();
    void this.activateCurrentWorkspace();
  }

  public setWorkspace(ref: FSRef | null, hostLabel?: string): void {
    const prevKey = this.client.currentWorkspaceKey();
    const nextKey = terminalWorkspaceKey(ref);
    if (prevKey === nextKey) return;

    this.detachAndDisposeAllMounted();
    this.client.setWorkspace(ref, hostLabel);
    this.workspaceLoadedKey = "";
    this.terminals = [];
    this.activeTermId = null;
    this.hideStatusBanner();
    this.renderPills();

    if (this.active) {
      void this.ensureWorkspaceLoaded(true);
    }
  }

  public onActivate(): void {
    this.active = true;
    void this.activateCurrentWorkspace();
  }

  /**
   * Queues a new terminal spawn (optionally in a workspace-relative directory)
   * to run once the Terminal tab mounts or activates, preventing a double-spawn
   * on first open.
   */
  public queueCreateInCwd(cwdRel?: string): void {
    this.pendingCreateCwd = cwdRel ?? "";
    this.pendingRunCommand = null;
  }

  /**
   * Queues a fresh terminal spawn that sends `command` to the new interactive
   * PTY once attached. If the Terminal tab is already mounted and active,
   * spawns immediately.
   */
  public runCommandInNewTerminal(command: string): void {
    if (this.active && this.rootEl) {
      void this.createAndActivate(undefined, command);
      return;
    }
    this.pendingCreateCwd = "";
    this.pendingRunCommand = command;
  }

  private async activateCurrentWorkspace(): Promise<void> {
    const epoch = this.client.currentEpoch();
    const pendingCwd = this.pendingCreateCwd;
    const pendingCmd = this.pendingRunCommand;
    if (pendingCwd !== null || pendingCmd !== null) {
      this.pendingCreateCwd = null;
      this.pendingRunCommand = null;
      const wsKey = this.client.currentWorkspaceKey();
      if (this.workspaceLoadedKey !== wsKey || wsKey === "") {
        await this.ensureWorkspaceLoaded(false);
      }
      if (!this.active || !this.client.isEpochCurrent(epoch)) return;
      await this.createAndActivate(pendingCwd || undefined, pendingCmd ?? undefined);
      return;
    }

    const wsKey = this.client.currentWorkspaceKey();
    if (this.workspaceLoadedKey === wsKey && wsKey !== "" && this.activeTermId) {
      const entry = this.mounted.get(this.activeTermId);
      if (entry) {
        entry.xterm.syncThemeAndFont();
        entry.xterm.fit();
        entry.xterm.focus();
        return;
      }
    }
    await this.ensureWorkspaceLoaded(true);
    if (!this.client.isEpochCurrent(epoch)) return;
    const entry = this.activeTermId ? this.mounted.get(this.activeTermId) : undefined;
    if (entry && this.active) {
      entry.xterm.syncThemeAndFont();
      entry.xterm.fit();
      entry.xterm.focus();
    }
  }

  public onDeactivate(): void {
    this.active = false;
    this.closeFindBar(false);
    // Files or git state may have changed while the user worked in the shell.
    if (this.terminals.length > 0) {
      this.cb.onWorkspaceShellActivity?.();
    }
  }

  public refresh(): void {
    if (!this.active) return;
    void this.ensureWorkspaceLoaded(false);
  }

  public handleReconnect(): void {
    this.client.bumpEpoch();
    this.loadSeq++;
    this.detachAndDisposeAllMounted(false);
    this.workspaceLoadedKey = "";
    if (this.active) {
      void this.ensureWorkspaceLoaded(false);
    }
  }

  public syncThemeAndFont(): void {
    for (const entry of this.mounted.values()) {
      entry.xterm.syncThemeAndFont();
    }
  }

  public focus(): void {
    this.focusActive();
  }

  public focusActive(): void {
    const entry = this.activeTermId ? this.mounted.get(this.activeTermId) : undefined;
    entry?.xterm.focus();
  }

  public containsElement(target: EventTarget | null): boolean {
    if (!this.rootEl || !(target instanceof Node)) return false;
    return this.rootEl.contains(target);
  }

  /** Creates a new terminal (optionally inside a workspace-relative subdir) and activates it. */
  public async createAndActivate(cwdRel?: string, initialCommand?: string): Promise<void> {
    if (!this.supported) {
      this.showStatusBanner("Update Sagittarius daemon to use the integrated terminal.");
      return;
    }
    const ref = this.client.currentRef();
    if (!ref) {
      this.cb.onShowToast("Open a project before starting a terminal.");
      return;
    }
    const epoch = this.client.currentEpoch();
    this.hideStatusBanner();
    try {
      const dims = this.activeTermId ? this.mounted.get(this.activeTermId)?.xterm.dimensions() : undefined;
      const createOpts: { cwd?: string; rows?: number; cols?: number } = {};
      if (cwdRel) createOpts.cwd = cwdRel;
      if (dims) {
        createOpts.rows = dims.rows;
        createOpts.cols = dims.cols;
      }
      const created = await this.client.create(createOpts);
      if (!created || !this.client.isEpochCurrent(epoch)) return;
      this.terminals = [...this.terminals.filter((t) => t.id !== created.id), created];
      this.workspaceLoadedKey = this.client.currentWorkspaceKey();
      await this.selectTerminal(created.id, true);
      const entry = this.mounted.get(created.id);
      if (
        initialCommand &&
        entry?.attached &&
        !entry.disposed &&
        this.activeTermId === created.id &&
        this.client.isEpochCurrent(epoch)
      ) {
        const line = initialCommand.endsWith("\n") ? initialCommand : `${initialCommand}\n`;
        await this.client.writeText(created.id, line);
      }
    } catch (err) {
      this.handleError(err);
    }
  }

  public handleDaemonEvent(ev: DaemonEvent): void {
    if (!ev.termId) return;
    if (ev.type !== "terminal_output" && ev.type !== "terminal_exit") return;

    const curRef = this.client.currentRef();
    if (!curRef) return;
    const evKey = terminalWorkspaceKey({ root: ev.root ?? "", ...(ev.hostId ? { hostId: ev.hostId } : {}) });
    if (evKey && evKey !== this.client.currentWorkspaceKey()) {
      return;
    }

    if (ev.type === "terminal_output") {
      const entry = this.mounted.get(ev.termId);
      if (!entry || !ev.termData) return;
      const bytes = base64ToBytes(ev.termData);
      if (bytes.byteLength === 0) return;
      if (entry.attaching) {
        entry.pendingLive.push(bytes);
        return;
      }
      entry.xterm.write(bytes, () => {
        entry.ackBatcher.add(bytes.byteLength);
      });
      return;
    }

    if (ev.type === "terminal_exit") {
      let changed = false;
      this.terminals = this.terminals.map((t) => {
        if (t.id !== ev.termId) return t;
        changed = true;
        return {
          ...t,
          running: false,
          ...(typeof ev.exitCode === "number" ? { exitCode: ev.exitCode } : {}),
          ...(ev.text ? { exitReason: ev.text } : {}),
        };
      });
      const entry = this.mounted.get(ev.termId);
      if (entry) {
        entry.attached = false;
        const badge = ev.text === "disconnected" ? "disconnected" : `exit ${ev.exitCode ?? 0}`;
        const noticeText = `\r\n\x1b[2m[Process ${badge}]\x1b[0m\r\n`;
        if (entry.attaching) {
          entry.pendingExitNotice = noticeText;
        } else {
          entry.xterm.write(new TextEncoder().encode(noticeText));
        }
      }
      if (changed) {
        this.renderPills();
        this.renderExitBannerIfNeeded();
      }
      this.cb.onWorkspaceShellActivity?.();
    }
  }

  public dispose(): void {
    this.active = false;
    this.workspaceLoadedKey = "";
    this.pendingCreateCwd = null;
    this.pendingRunCommand = null;
    this.detachAndDisposeAllMounted();
    this.rootEl = null;
    this.pillsEl = null;
    this.findBtnEl = null;
    this.clearBtnEl = null;
    this.renameBtnEl = null;
    this.killBtnEl = null;
    this.findBarEl = null;
    this.findInputEl = null;
    this.stageEl = null;
    this.statusBannerEl = null;
    this.emptyStateEl = null;
  }

  private async ensureWorkspaceLoaded(autoCreateIfEmpty: boolean): Promise<void> {
    const ref = this.client.currentRef();
    if (!ref) {
      this.showEmptyState("Open a project to launch a workspace terminal.");
      return;
    }
    if (!this.supported) {
      this.showStatusBanner("Update Sagittarius daemon to use the integrated terminal.");
      return;
    }
    const wsKey = this.client.currentWorkspaceKey();
    const epoch = this.client.currentEpoch();
    const seq = ++this.loadSeq;

    try {
      const list = await this.client.list();
      if (!list || seq !== this.loadSeq || !this.client.isEpochCurrent(epoch)) return;
      this.terminals = list;
      this.workspaceLoadedKey = wsKey;

      if (list.length === 0) {
        if (autoCreateIfEmpty) {
          await this.createAndActivate();
          return;
        }
        this.activeTermId = null;
        this.renderPills();
        this.showEmptyState("No terminals open in this workspace.", true);
        return;
      }

      const nextId = reconcileActiveTerminalId(list, this.activeTermId);
      this.renderPills();
      if (nextId) {
        await this.selectTerminal(nextId, this.active);
      }
    } catch (err) {
      if (seq !== this.loadSeq || !this.client.isEpochCurrent(epoch)) return;
      this.handleError(err);
    }
  }

  private async selectTerminal(termId: string, focus: boolean): Promise<void> {
    const info = this.terminals.find((t) => t.id === termId);
    if (!info || !this.stageEl) return;

    this.activeTermId = termId;
    this.hideEmptyState();
    this.renderPills();

    for (const [id, entry] of this.mounted) {
      entry.hostEl.hidden = id !== termId;
    }

    let entry = this.mounted.get(termId);
    if (!entry) {
      const mountedEntry = await this.mountAndAttach(info);
      if (!mountedEntry) return;
      entry = mountedEntry;
      if (this.mounted.get(termId) !== entry) {
        return;
      }
      if (this.activeTermId !== termId) {
        entry.hostEl.hidden = true;
        return;
      }
    } else if (!entry.attached && !entry.attaching && info.running) {
      await this.attachExisting(entry, info);
      if (this.mounted.get(termId) !== entry) {
        return;
      }
    }

    entry.hostEl.hidden = false;
    this.renderExitBannerIfNeeded();
    entry.xterm.syncThemeAndFont();
    entry.xterm.fit();
    if (focus && this.active) {
      entry.xterm.focus();
    }
  }

  private mountAndAttach(info: TerminalInfo): Promise<MountedTerminalEntry | null> {
    const existing = this.mounted.get(info.id);
    if (existing) {
      return Promise.resolve(existing);
    }
    const inflight = this.mounting.get(info.id);
    if (inflight) {
      return inflight;
    }
    const promise = this.mountAndAttachInner(info).finally(() => {
      if (this.mounting.get(info.id) === promise) {
        this.mounting.delete(info.id);
      }
    });
    this.mounting.set(info.id, promise);
    return promise;
  }

  private async mountAndAttachInner(info: TerminalInfo): Promise<MountedTerminalEntry | null> {
    if (!this.stageEl) return null;
    const ref = this.client.currentRef();
    if (!ref) return null;
    const epoch = this.client.currentEpoch();

    const mod = await this.loadXtermModule();
    if (!this.client.isEpochCurrent(epoch) || !this.stageEl) return null;
    // The terminal may have been killed or exited-and-removed while the
    // xterm chunk loaded; mounting now would attach to a dead id.
    if (!this.terminals.some((t) => t.id === info.id)) return null;
    const already = this.mounted.get(info.id);
    if (already) return already;

    const hostEl = el("div", { className: "sag-terminal-xterm" });
    this.stageEl.appendChild(hostEl);

    const termId = info.id;
    const ackBatcher = new AckBatcher(
      (n) => {
        this.client.ack(termId, n, ref);
      },
      TERMINAL_ACK_THRESHOLD_BYTES,
      0,
    );

    const entryRef: { current: MountedTerminalEntry | null } = { current: null };
    const xterm = mod.mountXtermInstance(hostEl, {
      isMac: this.cb.isMac,
      onData: (data) => {
        const cur = entryRef.current;
        if (!cur || cur.disposed || !data) return;
        cur.pendingInput += data;
        if (cur.writeFlushing) return;
        cur.writeFlushing = true;
        void (async () => {
          try {
            while (cur.pendingInput.length > 0 && !cur.disposed) {
              const batch = cur.pendingInput;
              cur.pendingInput = "";
              await this.client.writeText(termId, batch);
            }
          } catch {
            // Discard buffered keystrokes on write failure so stale input
            // (including \r) cannot ambush a subsequent keystroke.
            cur.pendingInput = "";
          } finally {
            cur.writeFlushing = false;
          }
        })();
      },
      onResize: (rows, cols) => {
        const curInfo = this.terminals.find((t) => t.id === termId);
        if (!curInfo?.running) return;
        void this.client.resize(termId, rows, cols).catch(() => {});
      },
      onToggleFind: () => this.toggleFindBar(),
    });

    const entry: MountedTerminalEntry = {
      termId,
      ref,
      hostEl,
      xterm,
      ackBatcher,
      attached: false,
      attaching: false,
      pendingLive: [],
      pendingExitNotice: null,
      pendingInput: "",
      writeFlushing: false,
      disposed: false,
    };
    entryRef.current = entry;
    this.mounted.set(termId, entry);

    await this.attachExisting(entry, info);
    if (this.mounted.get(termId) !== entry) return null;
    return entry;
  }

  private async attachExisting(entry: MountedTerminalEntry, info: TerminalInfo): Promise<void> {
    const epoch = this.client.currentEpoch();
    entry.attaching = true;
    entry.pendingLive = [];
    entry.pendingExitNotice = null;
    try {
      const dims = entry.xterm.fit() ?? entry.xterm.dimensions();
      const res = await this.client.attach(info.id, dims);
      if (!res || !this.client.isEpochCurrent(epoch) || this.mounted.get(info.id) !== entry) {
        entry.attaching = false;
        entry.pendingLive = [];
        entry.pendingExitNotice = null;
        // Entry was unmounted mid-attach on the same workspace: release the
        // subscription the daemon just created. Leave it alone when a newer
        // entry owns the id (its attach reuses our per-client subscriber id)
        // or when the epoch moved (TerminalClient.attach already cleaned up).
        if (
          res?.terminal.running &&
          this.client.isEpochCurrent(epoch) &&
          !this.mounted.has(info.id)
        ) {
          void this.client.detach(info.id, entry.ref);
        }
        return;
      }
      const exitArrived = entry.pendingExitNotice !== null;
      entry.attached = res.terminal.running && !exitArrived;
      this.terminals = this.terminals.map((t) =>
        t.id === res.terminal.id ? (exitArrived ? { ...res.terminal, running: false } : res.terminal) : t,
      );
      if (res.replay) {
        const bytes = base64ToBytes(res.replay);
        if (bytes.byteLength > 0) {
          entry.xterm.reset();
          entry.xterm.write(bytes);
        }
      }
      const buffered = entry.pendingLive;
      const pendingExit = entry.pendingExitNotice;
      entry.pendingLive = [];
      entry.pendingExitNotice = null;
      entry.attaching = false;

      for (const chunk of buffered) {
        entry.xterm.write(chunk, () => {
          entry.ackBatcher.add(chunk.byteLength);
        });
      }
      if (pendingExit) {
        entry.xterm.write(new TextEncoder().encode(pendingExit));
      }
      this.renderPills();
      this.renderExitBannerIfNeeded();
    } catch (err) {
      entry.attaching = false;
      entry.pendingLive = [];
      entry.pendingExitNotice = null;
      if (!this.client.isEpochCurrent(epoch)) return;
      this.handleError(err);
    }
  }

  private async renameActiveTerminal(): Promise<void> {
    if (!this.activeTermId) return;
    const cur = this.terminals.find((t) => t.id === this.activeTermId);
    if (!cur) return;
    const next = await this.cb.onPromptRename(cur.title);
    if (!next || next.trim() === "" || next.trim() === cur.title) return;
    try {
      const updated = await this.client.rename(cur.id, next.trim());
      if (!updated) return;
      this.terminals = this.terminals.map((t) => (t.id === updated.id ? updated : t));
      this.renderPills();
      this.focusActive();
    } catch (err) {
      this.cb.onShowToast(`Rename failed: ${formatError(err)}`);
    }
  }

  private async killActiveTerminal(): Promise<void> {
    if (!this.activeTermId) return;
    const epoch = this.client.currentEpoch();
    const victimId = this.activeTermId;
    this.mounting.delete(victimId);
    const entry = this.mounted.get(victimId);
    if (entry) {
      entry.disposed = true;
      entry.pendingInput = "";
      entry.ackBatcher.dispose();
      entry.xterm.dispose();
      entry.hostEl.remove();
      this.mounted.delete(victimId);
    }
    this.terminals = this.terminals.filter((t) => t.id !== victimId);
    this.activeTermId = reconcileActiveTerminalId(this.terminals, null);
    this.renderPills();
    this.renderExitBannerIfNeeded();

    try {
      await this.client.kill(victimId);
    } catch (err) {
      if (!this.client.isEpochCurrent(epoch)) return;
      this.cb.onShowToast(`Kill terminal failed: ${formatError(err)}`);
    }
    if (!this.client.isEpochCurrent(epoch)) return;

    if (this.activeTermId) {
      await this.selectTerminal(this.activeTermId, this.active);
    } else {
      this.hideStatusBanner();
      this.showEmptyState("Terminal closed.", true);
    }
  }

  private async restartActiveTerminal(): Promise<void> {
    const epoch = this.client.currentEpoch();
    const cur = this.activeTermId ? this.terminals.find((t) => t.id === this.activeTermId) : undefined;
    const cwd = cur?.cwd;
    if (cur) {
      await this.killActiveTerminal();
    }
    if (!this.client.isEpochCurrent(epoch)) return;
    await this.createAndActivate(cwd);
  }

  private renderPills(): void {
    const noActive = !this.activeTermId;
    if (this.findBtnEl) this.findBtnEl.disabled = noActive;
    if (this.clearBtnEl) this.clearBtnEl.disabled = noActive;
    if (this.renameBtnEl) this.renameBtnEl.disabled = noActive;
    if (this.killBtnEl) this.killBtnEl.disabled = noActive;
    if (!this.pillsEl) return;
    clearNode(this.pillsEl);
    for (let i = 0; i < this.terminals.length; i++) {
      const info = this.terminals[i];
      if (!info) continue;
      const isSelected = info.id === this.activeTermId;
      const dot = el("span", {
        className: info.running ? "sag-term-dot sag-term-dot-live" : "sag-term-dot sag-term-dot-dead",
        attrs: { "aria-hidden": "true" },
      });
      const label = el("span", {
        className: "sag-term-pill-label",
        text: formatTerminalLabel(info, i),
      });
      const children: Node[] = [dot, label];
      const badgeText = formatTerminalExitBadge(info);
      if (badgeText) {
        children.push(el("span", { className: "sag-term-exit-pill", text: badgeText }));
      }
      const pill = el(
        "button",
        {
          className: isSelected ? "sag-term-pill active" : "sag-term-pill",
          title: info.cwd ? `${info.title} (${info.cwd})` : info.title,
          attrs: {
            type: "button",
            role: "tab",
            "aria-selected": isSelected ? "true" : "false",
          },
        },
        children,
      );
      pill.addEventListener("click", () => {
        void this.selectTerminal(info.id, true);
      });
      this.pillsEl.appendChild(pill);
    }
  }

  private renderExitBannerIfNeeded(): void {
    const info = this.activeTermId ? this.terminals.find((t) => t.id === this.activeTermId) : undefined;
    if (!info || info.running) {
      this.hideStatusBanner();
      return;
    }
    const badge = formatTerminalExitBadge(info);
    this.showStatusBanner(`Shell exited (${badge}).`, true);
  }

  private showStatusBanner(text: string, withRestart = false): void {
    if (!this.statusBannerEl) return;
    clearNode(this.statusBannerEl);
    this.statusBannerEl.appendChild(el("span", { className: "sag-term-banner-text", text }));
    if (withRestart) {
      const restartBtn = el("button", {
        className: "btn btn-sm btn-outline-secondary sag-term-restart-btn",
        text: "Restart",
        attrs: { type: "button" },
      });
      restartBtn.addEventListener("click", () => {
        restartBtn.disabled = true;
        void this.restartActiveTerminal();
      });
      this.statusBannerEl.appendChild(restartBtn);
    }
    this.statusBannerEl.hidden = false;
  }

  private hideStatusBanner(): void {
    if (!this.statusBannerEl) return;
    this.statusBannerEl.hidden = true;
    clearNode(this.statusBannerEl);
  }

  private showEmptyState(message: string, withLaunchBtn = false): void {
    if (!this.emptyStateEl) return;
    clearNode(this.emptyStateEl);
    this.emptyStateEl.appendChild(renderPanelIcon("terminal", 24));
    this.emptyStateEl.appendChild(el("p", { className: "sag-term-empty-copy", text: message }));
    if (withLaunchBtn) {
      const btn = el("button", {
        className: "btn btn-sm btn-primary",
        text: "New Terminal",
        attrs: { type: "button" },
      });
      btn.addEventListener("click", () => {
        void this.createAndActivate();
      });
      this.emptyStateEl.appendChild(btn);
    }
    this.emptyStateEl.hidden = false;
  }

  private hideEmptyState(): void {
    if (!this.emptyStateEl) return;
    this.emptyStateEl.hidden = true;
    clearNode(this.emptyStateEl);
  }

  private toggleFindBar(): void {
    if (!this.findBarEl || !this.findInputEl) return;
    const willOpen = this.findBarEl.hidden;
    this.findBarEl.hidden = !willOpen;
    if (willOpen) {
      this.findInputEl.focus();
      this.findInputEl.select();
    } else {
      this.closeFindBar(true);
    }
  }

  private closeFindBar(refocusTerminal = true): void {
    if (!this.findBarEl) return;
    this.findBarEl.hidden = true;
    const entry = this.activeTermId ? this.mounted.get(this.activeTermId) : undefined;
    entry?.xterm.clearSearch();
    if (refocusTerminal && this.active) {
      entry?.xterm.focus();
    }
  }

  private detachAndDisposeAllMounted(sendDetach = true): void {
    this.mounting.clear();
    for (const entry of this.mounted.values()) {
      entry.disposed = true;
      entry.pendingInput = "";
      entry.ackBatcher.dispose();
      if (sendDetach && (entry.attached || entry.attaching)) {
        void this.client.detach(entry.termId, entry.ref);
      }
      entry.xterm.dispose();
      entry.hostEl.remove();
    }
    this.mounted.clear();
  }

  private loadXtermModule(): Promise<XtermModule> {
    if (!this.xtermModPromise) {
      const promise = import("./terminal_xterm.ts");
      this.xtermModPromise = promise;
      // Drop a rejected chunk load (transient asset error) so the next mount
      // retries instead of replaying the cached failure forever.
      promise.catch(() => {
        if (this.xtermModPromise === promise) {
          this.xtermModPromise = null;
        }
      });
    }
    return this.xtermModPromise;
  }

  private handleError(err: unknown): void {
    if (err instanceof TerminalHostUpgradeError) {
      this.showStatusBanner(err.message);
      return;
    }
    const msg = formatError(err);
    this.showStatusBanner(msg);
  }
}
