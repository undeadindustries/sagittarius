import { btn, clearNode, el, formatError, shortPath } from "./dom.ts";
import { renderMarkdownInto, renderUnifiedDiff } from "./markdown.ts";
import { rpc } from "./rpc.ts";
import { TranscriptReconciler, type TranscriptEntry } from "./transcript.ts";
import {
  appendLocalUserTurn,
  applyDaemonEvent,
  applySnapshotToSession,
  type SessionViewState,
  type TranscriptItem,
} from "./state.ts";
import type {
  BootstrapResult,
  CompleteItem,
  ContentBlock,
  DaemonEvent,
  InteractionPayload,
  LaunchFlags,
  OperationDescriptor,
  ProjectRef,
  SessionAttachResult,
  SessionHandle,
  SessionSummary,
} from "./types.ts";

export type DialogName =
  | "command-palette"
  | "settings"
  | "onboarding"
  | "providers"
  | "model-picker"
  | "models"
  | "modes"
  | "subagents"
  | "mcp"
  | "tools"
  | "prompts"
  | "bgproc"
  | "sessions"
  | "new-project";

export interface WorkspaceCallbacks {
  openDialog: (name: DialogName) => void;
}

const MAX_IMAGE_BYTES = 5 * 1024 * 1024;

export class WorkspaceController {
  private readonly rootEl: HTMLElement;
  private readonly callbacks: WorkspaceCallbacks;

  private initInfo: BootstrapResult["init"] | null = null;
  private projects: ProjectRef[] = [];
  private sessionSummaries: SessionSummary[] = [];
  private sessions = new Map<string, SessionViewState>();
  private activeSessionId = "";
  private activeRoot = "";
  /** Monotonic counter so only the newest attachAndActivate commits focus. */
  private attachGeneration = 0;
  private operations: OperationDescriptor[] = [];

  private attachedImages: ContentBlock[] = [];
  private completions: CompleteItem[] = [];
  private completionReplaceFrom = 0;
  private completionIndex = 0;
  private completeSeq = 0;

  private renderQueued = false;
  private transcript!: TranscriptReconciler<HTMLElement>;

  // Persistent layout nodes so focus and scroll position are preserved across updates.
  private sidebarHostEl!: HTMLElement;
  private sidebarListEl!: HTMLElement;
  private topbarEl!: HTMLElement;
  private yoloBannerEl!: HTMLElement;
  private transcriptEl!: HTMLElement;
  private transcriptItemsEl!: HTMLElement;
  private interactionsEl!: HTMLElement;
  private attachmentsEl!: HTMLElement;
  private completionsEl!: HTMLElement;
  private composerInput!: HTMLTextAreaElement;
  private sendBtn!: HTMLButtonElement;
  private cancelBtn!: HTMLButtonElement;
  private statusFooterEl!: HTMLElement;
  private toastBannerEl!: HTMLElement;

  constructor(rootEl: HTMLElement, callbacks: WorkspaceCallbacks) {
    this.rootEl = rootEl;
    this.callbacks = callbacks;
    this.mountSkeleton();
    this.transcript = new TranscriptReconciler<HTMLElement>(
      this.transcriptItemsEl,
      () => clearNode(this.transcriptItemsEl),
    );
    this.bindGlobalShortcuts();
  }

  public getActiveSession(): SessionViewState | undefined {
    return this.sessions.get(this.activeSessionId);
  }

  public getActiveRoot(): string {
    const cur = this.getActiveSession();
    if (cur) return cur.handle.root;
    if (this.activeRoot) return this.activeRoot;
    return this.projects[0]?.root ?? "";
  }

  public getOperations(): OperationDescriptor[] {
    return this.operations;
  }

  public getProjects(): ProjectRef[] {
    return this.projects;
  }

  public getSessionSummaries(): SessionSummary[] {
    return this.sessionSummaries;
  }

  public showToast(msg: string, isError = false): void {
    clearNode(this.toastBannerEl);
    if (!msg) {
      this.toastBannerEl.hidden = true;
      return;
    }
    this.toastBannerEl.hidden = false;
    this.toastBannerEl.className = isError
      ? "alert alert-danger py-1 px-3 mb-0 rounded-0 small d-flex justify-content-between align-items-center"
      : "alert alert-info py-1 px-3 mb-0 rounded-0 small d-flex justify-content-between align-items-center";
    this.toastBannerEl.append(
      el("span", { text: msg }),
      btn("Dismiss", "btn btn-sm btn-link text-reset py-0", () => {
        this.toastBannerEl.hidden = true;
      }),
    );
  }

  public async start(): Promise<void> {
    rpc.onDaemonEvent((ev) => {
      this.handleDaemonEvent(ev);
    });
    rpc.onLaunchHandOff((flags) => {
      void this.handleLaunchHandOff(flags);
    });
    rpc.onMenuAction((action) => {
      void this.handleMenuAction(action);
    });
    rpc.onReconnected(() => {
      void this.handleDaemonReconnected();
    });

    try {
      const boot = await rpc.bootstrap();
      this.initInfo = boot.init;
      this.projects = boot.projects ?? [];
      this.sessionSummaries = boot.sessions ?? [];
      this.renderSidebar();

      // Request notification authorization non-blockingly so unfocused approvals alert.
      void rpc.requestNotificationPermission().catch(() => undefined);

      await this.openInitialSession(boot.initialLaunch);
    } catch (err) {
      this.showToast(`Failed to connect to Sagittarius daemon: ${formatError(err)}`, true);
    }
  }

  public async refreshLists(): Promise<void> {
    try {
      const [projRes, sessRes] = await Promise.all([
        rpc.projectList(),
        rpc.sessionList("", ""),
      ]);
      this.projects = projRes.projects ?? [];
      this.sessionSummaries = sessRes.sessions ?? [];
      this.renderSidebar();
    } catch (err) {
      this.showToast(`Refresh failed: ${formatError(err)}`, true);
    }
  }

  public async refreshActiveSessionSnapshot(): Promise<void> {
    if (!this.activeSessionId) return;
    await this.resyncSession(this.activeSessionId);
  }

  public async openAndSelectProject(root: string): Promise<void> {
    try {
      const proj = await rpc.projectOpen(root);
      this.activeRoot = proj.root;
      await this.refreshLists();
      await this.createOrResumeInRoot(proj.root, false);
    } catch (err) {
      this.showToast(`Open project failed: ${formatError(err)}`, true);
    }
  }

  public async createNewSession(root?: string): Promise<void> {
    const targetRoot = root || this.getActiveRoot();
    if (!targetRoot) {
      await this.pickAndOpenProject();
      return;
    }
    try {
      const handle = await rpc.sessionNew({ root: targetRoot });
      await this.attachAndActivate(handle);
      await this.refreshLists();
    } catch (err) {
      this.showToast(`New session failed: ${formatError(err)}`, true);
    }
  }

  public async resumeAndActivate(root: string, ref: string): Promise<void> {
    try {
      const handle = await rpc.sessionResume({ root, ref });
      await this.attachAndActivate(handle);
      await this.refreshLists();
    } catch (err) {
      this.showToast(`Resume session failed: ${formatError(err)}`, true);
    }
  }

  public async invokeSlashOp(op: string, args = ""): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;

    if (op.trim().replace(/^\//, "") === "screen") {
      this.showToast("Screen mode (/screen) applies to the terminal UI only.");
      return;
    }

    try {
      const res = await rpc.opsInvoke({
        sessionId: cur.handle.sessionId,
        op,
        args,
      });
      if (res.clipboard !== undefined) {
        await rpc.copyText(res.clipboard);
        this.showToast("Copied to clipboard.");
      }
      if (res.themeName) {
        this.applyTheme(res.themeName);
      }
      if (res.turnId) {
        cur.activeTurnId = res.turnId;
      }
      if (res.openDialog) {
        this.mapServerDialog(res.openDialog);
      }
      await this.refreshOperations(cur.handle.sessionId);
      this.scheduleRender();
    } catch (err) {
      this.showToast(formatError(err), true);
    }
  }

  public applySessionHandleUpdate(handle: SessionHandle, notice?: string): void {
    const state = this.sessions.get(handle.sessionId);
    if (state) {
      state.handle = { ...handle, status: { ...handle.status } };
    }
    if (notice) {
      this.showToast(notice);
    }
    this.scheduleRender();
    void this.refreshLists();
  }

  public async pickAndOpenProject(): Promise<void> {
    let folder: string;
    try {
      folder = await rpc.pickProjectFolder();
    } catch (err) {
      this.showToast(`Open project failed: ${formatError(err)}`, true);
      return;
    }
    if (!folder) return; // the user cancelled the chooser
    await this.openAndSelectProject(folder);
  }

  public async toggleYolo(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    try {
      const res = await rpc.sessionYolo(cur.handle.sessionId);
      cur.handle.yolo = res.yolo;
      cur.handle.mode = res.mode;
      cur.handle.status = res.status;
      this.scheduleRender();
    } catch (err) {
      this.showToast(`Toggle yolo failed: ${formatError(err)}`, true);
    }
  }

  public async cycleReasoning(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    try {
      const res = await rpc.reasoningCycle(cur.handle.sessionId);
      cur.handle.status = res.status;
      this.showToast(res.description);
      this.scheduleRender();
    } catch (err) {
      this.showToast(formatError(err), true);
    }
  }

  public async cancelActiveTurn(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur || !cur.activeTurnId) return;
    try {
      await rpc.cancel(cur.handle.sessionId, cur.activeTurnId);
    } catch (err) {
      this.showToast(`Cancel failed: ${formatError(err)}`, true);
    }
  }

  private async openInitialSession(launch: LaunchFlags): Promise<void> {
    if (launch.sessionId) {
      const matched = this.sessionSummaries.find(
        (s) => s.sessionId === launch.sessionId,
      );
      const root = launch.workDir || matched?.root || this.projects[0]?.root || "";
      if (root) {
        await this.resumeAndActivate(root, launch.sessionId);
        return;
      }
    }
    if (launch.workDir) {
      await this.openAndSelectProject(launch.workDir);
      return;
    }
    const firstLive = this.sessionSummaries.find((s) => s.live && s.root);
    if (firstLive?.root) {
      await this.resumeAndActivate(firstLive.root, firstLive.sessionId);
      return;
    }
    const firstProj = this.projects[0];
    if (firstProj) {
      await this.createOrResumeInRoot(firstProj.root, true);
      return;
    }
    this.scheduleRender();
  }

  private async createOrResumeInRoot(root: string, preferLatest: boolean): Promise<void> {
    if (preferLatest) {
      try {
        const resumed = await rpc.sessionResume({ root, ref: "latest" });
        await this.attachAndActivate(resumed);
        await this.refreshLists();
        return;
      } catch {
        // Fall through to opening a fresh session when none exists on disk.
      }
    }
    await this.createNewSession(root);
  }

  /**
   * Snapshots and attaches handle's session, then activates it. Activation is
   * committed last and only by the newest call: a slow attach from an earlier
   * click must not steal focus from a session the user picked afterwards, and
   * a failed snapshot or attach must leave the previously active session (and
   * its transcript) in place instead of pointing the view at a dead session.
   */
  private async attachAndActivate(handle: SessionHandle): Promise<void> {
    const gen = ++this.attachGeneration;
    const wasTracked = this.sessions.has(handle.sessionId);
    let state: SessionViewState;
    let attachRes: SessionAttachResult;
    try {
      const snap = await rpc.sessionSnapshot(handle.sessionId);
      state = applySnapshotToSession(this.sessions.get(handle.sessionId), snap);
      this.sessions.set(handle.sessionId, state);
      attachRes = await rpc.sessionAttach(handle.sessionId, snap.latestSeq);
    } catch (err) {
      if (!wasTracked) this.sessions.delete(handle.sessionId);
      throw err;
    }
    state.handle = attachRes.session;
    if (attachRes.pending) {
      state.pendingInteractions = [...attachRes.pending];
    }
    if (attachRes.resyncRequired) {
      await this.resyncSession(handle.sessionId);
    }

    if (gen !== this.attachGeneration) {
      // A newer activation won; keep this session attached in the background.
      this.renderSidebar();
      return;
    }
    this.activeRoot = handle.root;
    this.activeSessionId = handle.sessionId;

    await this.refreshOperations(handle.sessionId);
    this.resetTranscriptView();
    this.scheduleRender();

    if (state.handle.needsOnboarding) {
      this.callbacks.openDialog("onboarding");
    }
  }

  private async resyncSession(sessionId: string): Promise<void> {
    try {
      const snap = await rpc.sessionSnapshot(sessionId);
      const updated = applySnapshotToSession(this.sessions.get(sessionId), snap);
      this.sessions.set(sessionId, updated);
      await rpc.sessionAttach(sessionId, snap.latestSeq);
      if (sessionId === this.activeSessionId) {
        this.resetTranscriptView();
        this.scheduleRender();
      }
    } catch (err) {
      this.showToast(`Session resync failed: ${formatError(err)}`, true);
    }
  }

  /**
   * Forces the next render to rebuild the transcript DOM from state, so a
   * resync or re-attach never appends a second copy of every item.
   */
  private resetTranscriptView(): void {
    this.transcript.reset();
  }

  private async refreshOperations(sessionId: string): Promise<void> {
    try {
      const res = await rpc.opsList(sessionId);
      if (sessionId === this.activeSessionId) {
        this.operations = res.operations ?? [];
      }
    } catch {
      // Non-fatal; operations remain cached.
    }
  }

  private handleDaemonEvent(ev: DaemonEvent): void {
    if (ev.type === "settings_changed") {
      // Capture the session now: the user may switch sessions before the
      // snapshot resolves, and its handle must not land on the new one.
      const sid = this.activeSessionId;
      if (sid) {
        void rpc.sessionSnapshot(sid).then((snap) => {
          const cur = this.sessions.get(sid);
          if (cur) {
            cur.handle = snap.session;
            this.scheduleRender();
          }
        }).catch(() => undefined);
      }
      return;
    }

    const sid = ev.sessionId ?? "";
    if (!sid) return;
    const state = this.sessions.get(sid);
    if (!state) return;

    const effects = applyDaemonEvent(state, ev);
    if (effects.resyncSessionId) {
      void this.resyncSession(effects.resyncSessionId);
      return;
    }
    if (effects.copyToClipboard !== undefined) {
      void rpc.copyText(effects.copyToClipboard);
    }
    if (effects.themeChanged) {
      this.applyTheme(effects.themeChanged);
    }
    if (effects.openDialog && sid === this.activeSessionId) {
      this.mapServerDialog(effects.openDialog);
    }
    if (effects.sessionClosed) {
      this.sessions.delete(effects.sessionClosed);
      if (this.activeSessionId === effects.sessionClosed) {
        this.activeSessionId = "";
        this.resetTranscriptView();
      }
      void this.refreshLists();
    }
    if (sid === this.activeSessionId) {
      this.scheduleRender();
    } else {
      this.renderSidebar();
    }
  }

  private async handleLaunchHandOff(flags: LaunchFlags): Promise<void> {
    // A Dock/Finder re-open carries no session or workspace: the Go side has
    // already focused the window, so do nothing else (no RPCs, no "/" project).
    if (!flags.sessionId && !flags.workDir) return;
    await this.refreshLists();
    await this.openInitialSession(flags);
  }

  /**
   * Re-establishes event streams after the bridge reconnects to the daemon.
   * Attachments are per-connection, so every tracked session is re-snapshotted
   * and re-attached; sessions the daemon no longer has (it restarted) are
   * dropped with one notice instead of one error toast each.
   */
  private async handleDaemonReconnected(): Promise<void> {
    const lost: string[] = [];
    for (const sessionId of [...this.sessions.keys()]) {
      try {
        const snap = await rpc.sessionSnapshot(sessionId);
        this.sessions.set(
          sessionId,
          applySnapshotToSession(this.sessions.get(sessionId), snap),
        );
        await rpc.sessionAttach(sessionId, snap.latestSeq);
      } catch {
        lost.push(sessionId);
        this.sessions.delete(sessionId);
      }
    }
    if (lost.includes(this.activeSessionId)) {
      this.activeSessionId = "";
    }
    this.resetTranscriptView();
    this.scheduleRender();
    await this.refreshLists();
    if (lost.length > 0) {
      this.showToast(
        `Reconnected to the daemon; ${lost.length} session(s) are no longer live. Resume them from the sidebar.`,
      );
    }
  }

  private async handleMenuAction(action: string): Promise<void> {
    switch (action) {
      case "new-session":
        await this.createNewSession();
        break;
      case "open-project":
        await this.pickAndOpenProject();
        break;
      case "open-sessions":
        this.callbacks.openDialog("sessions");
        break;
      case "command-palette":
        this.callbacks.openDialog("command-palette");
        break;
      case "open-settings":
        this.callbacks.openDialog("settings");
        break;
      case "open-providers":
        this.callbacks.openDialog("providers");
        break;
      case "open-model-picker":
        this.callbacks.openDialog("model-picker");
        break;
      case "open-models":
        this.callbacks.openDialog("models");
        break;
      case "open-modes":
        this.callbacks.openDialog("modes");
        break;
      case "open-prompts":
        this.callbacks.openDialog("prompts");
        break;
      case "open-mcp":
        this.callbacks.openDialog("mcp");
        break;
      case "open-tools":
        this.callbacks.openDialog("tools");
        break;
      case "open-bgproc":
        this.callbacks.openDialog("bgproc");
        break;
      case "cycle-reasoning":
        await this.cycleReasoning();
        break;
      case "toggle-yolo":
        await this.toggleYolo();
        break;
      case "cancel-turn":
        await this.cancelActiveTurn();
        break;
      default:
        break;
    }
  }

  private mapServerDialog(serverDialog: string): void {
    switch (serverDialog) {
      case "providers":
        this.callbacks.openDialog("providers");
        break;
      case "models":
        this.callbacks.openDialog("models");
        break;
      case "model_pick":
      case "model":
        this.callbacks.openDialog("model-picker");
        break;
      case "modes":
        this.callbacks.openDialog("modes");
        break;
      case "subagents":
        this.callbacks.openDialog("subagents");
        break;
      case "mcp":
        this.callbacks.openDialog("mcp");
        break;
      case "tools":
        this.callbacks.openDialog("tools");
        break;
      case "settings":
        this.callbacks.openDialog("settings");
        break;
      case "system_prompt":
        this.callbacks.openDialog("prompts");
        break;
      case "session_pick":
        this.callbacks.openDialog("sessions");
        break;
      case "background":
        this.callbacks.openDialog("bgproc");
        break;
      case "onboarding":
        this.callbacks.openDialog("onboarding");
        break;
      case "screen":
        this.showToast("Screen mode (/screen) applies to the terminal UI only.");
        break;
      default:
        this.showToast(`Dialog "${serverDialog}" is not available.`);
        break;
    }
  }

  private applyTheme(themeName: string): void {
    const normalized = themeName.trim().toLowerCase();
    if (normalized === "greyscale") {
      document.documentElement.setAttribute("data-sag-theme", "greyscale");
    } else {
      document.documentElement.removeAttribute("data-sag-theme");
    }
  }

  private mountSkeleton(): void {
    clearNode(this.rootEl);

    // Sidebar (<nav>)
    this.sidebarHostEl = el("div", {
      className: "px-3 pb-2 border-bottom border-secondary-subtle sag-no-drag",
    });
    this.sidebarListEl = el("div", {
      className: "sag-sidebar-scroll sag-no-drag",
    });
    const sidebarActions = el(
      "div",
      { className: "p-2 border-top border-secondary-subtle d-flex gap-2 sag-no-drag" },
      [
        btn("Open Project", "btn btn-sm btn-outline-light flex-grow-1", () => {
          void this.pickAndOpenProject();
        }),
        btn("New...", "btn btn-sm btn-outline-secondary", () => {
          this.callbacks.openDialog("new-project");
        }),
      ],
    );
    const sidebar = el(
      "nav",
      {
        className: "sag-sidebar sag-titlebar-drag",
        attrs: { "aria-label": "Projects and sessions" },
      },
      [this.sidebarHostEl, this.sidebarListEl, sidebarActions],
    );

    // Workspace (<header>, alerts, <main>, <footer>)
    this.topbarEl = el("header", {
      className:
        "sag-topbar sag-titlebar-drag d-flex flex-wrap align-items-center justify-content-between gap-2",
    });
    this.yoloBannerEl = el("div", {
      className:
        "sag-yolo-banner d-flex align-items-center justify-content-between gap-2",
      attrs: { role: "status", "aria-live": "polite" },
    });
    this.yoloBannerEl.hidden = true;

    this.toastBannerEl = el("div", { attrs: { role: "alert" } });
    this.toastBannerEl.hidden = true;

    this.transcriptItemsEl = el("div", {
      attrs: { "aria-live": "polite" },
    });
    this.interactionsEl = el("div", {
      attrs: { "aria-live": "assertive" },
    });
    this.transcriptEl = el(
      "main",
      {
        id: "main-transcript",
        className: "sag-transcript",
        attrs: { tabindex: "-1" },
      },
      [this.transcriptItemsEl, this.interactionsEl],
    );

    // Composer footer
    this.completionsEl = el("div", {
      className: "sag-completions shadow",
      attrs: { role: "listbox", "aria-label": "Input completions" },
    });
    this.completionsEl.hidden = true;

    this.attachmentsEl = el("div", {
      className: "d-flex flex-wrap gap-2 mb-2",
    });
    this.attachmentsEl.hidden = true;

    const composerLabel = el("label", {
      className: "visually-hidden",
      text: "Prompt or slash command",
      attrs: { for: "composer-input" },
    });
    this.composerInput = el("textarea", {
      id: "composer-input",
      className: "form-control bg-dark text-light border-secondary",
      attrs: {
        rows: "2",
        placeholder:
          "Ask Sagittarius, reference @file / @skill:, or run a /command (Enter to send, Shift+Enter for newline)",
      },
    });
    this.composerInput.addEventListener("input", () => {
      this.onComposerInput();
    });
    this.composerInput.addEventListener("keydown", (ev) => {
      this.onComposerKeyDown(ev);
    });
    this.composerInput.addEventListener("paste", (ev) => {
      this.onComposerPaste(ev);
    });

    const attachBtn = btn(
      "Attach Image",
      "btn btn-sm btn-outline-secondary",
      () => {
        void this.onPickImages();
      },
      { title: "Attach PNG, JPEG, WebP, or GIF image (max 5 MiB)" },
    );
    this.cancelBtn = btn(
      "Stop",
      "btn btn-sm btn-outline-danger",
      () => {
        void this.cancelActiveTurn();
      },
      { title: "Cancel active turn (Esc)" },
    );
    this.cancelBtn.hidden = true;

    this.sendBtn = btn("Send", "btn btn-sm btn-primary px-3", () => {
      void this.submitComposer();
    });

    this.statusFooterEl = el("div", {
      className:
        "d-flex flex-wrap align-items-center justify-content-between gap-2 mt-2 small text-secondary font-monospace",
    });

    const composerFooter = el("footer", { className: "sag-composer-wrap" }, [
      this.completionsEl,
      this.attachmentsEl,
      composerLabel,
      el("div", { className: "d-flex gap-2 align-items-end" }, [
        this.composerInput,
        el("div", { className: "d-flex flex-column gap-1" }, [
          attachBtn,
          this.cancelBtn,
          this.sendBtn,
        ]),
      ]),
      this.statusFooterEl,
    ]);

    const workspace = el("div", { className: "sag-workspace" }, [
      this.topbarEl,
      this.yoloBannerEl,
      this.toastBannerEl,
      this.transcriptEl,
      composerFooter,
    ]);

    // Support drag-and-drop image attachments onto workspace.
    workspace.addEventListener("dragover", (ev) => {
      ev.preventDefault();
    });
    workspace.addEventListener("drop", (ev) => {
      ev.preventDefault();
      if (ev.dataTransfer?.files && ev.dataTransfer.files.length > 0) {
        void this.attachBrowserFiles(ev.dataTransfer.files);
      }
    });

    this.rootEl.append(sidebar, workspace);
  }

  private bindGlobalShortcuts(): void {
    window.addEventListener("keydown", (ev) => {
      const meta = ev.metaKey || ev.ctrlKey;
      if (meta && ev.key.toLowerCase() === "k") {
        ev.preventDefault();
        this.callbacks.openDialog("command-palette");
        return;
      }
      if (meta && ev.key === ",") {
        ev.preventDefault();
        this.callbacks.openDialog("settings");
        return;
      }
      if (meta && ev.key.toLowerCase() === "n") {
        ev.preventDefault();
        void this.createNewSession();
        return;
      }
      if (meta && ev.key.toLowerCase() === "o") {
        ev.preventDefault();
        void this.pickAndOpenProject();
        return;
      }
      if (ev.altKey && ev.code === "KeyR") {
        ev.preventDefault();
        void this.cycleReasoning();
        return;
      }
      if (ev.altKey && ev.code === "KeyY") {
        ev.preventDefault();
        void this.toggleYolo();
        return;
      }
      if (ev.key === "Escape" && !document.querySelector("dialog[open]")) {
        if (!this.completionsEl.hidden) {
          this.hideCompletions();
          return;
        }
        const cur = this.getActiveSession();
        if (cur?.activeTurnId) {
          ev.preventDefault();
          void this.cancelActiveTurn();
        }
      }
    });
  }

  private scheduleRender(): void {
    if (this.renderQueued) return;
    this.renderQueued = true;
    window.requestAnimationFrame(() => {
      this.renderQueued = false;
      this.renderAll();
    });
  }

  private renderAll(): void {
    this.renderSidebar();
    this.renderTopbarAndBanners();
    this.renderTranscriptAndInteractions();
    this.renderComposerControls();
  }

  private renderSidebar(): void {
    clearNode(this.sidebarHostEl);
    const hostLabel = this.initInfo
      ? `Local Host (${this.initInfo.hostOS}/${this.initInfo.hostArch})`
      : "Local Host";
    const daemonMeta = this.initInfo
      ? `daemon pid ${this.initInfo.daemon.pid} · ${this.initInfo.daemon.version}`
      : "connecting...";

    const hostSelectId = "host-switcher-select";
    const hostSelect = el(
      "select",
      {
        id: hostSelectId,
        className: "form-select form-select-sm bg-dark text-light border-secondary",
        attrs: { "aria-label": "Target execution host" },
      },
      [
        el("option", { text: hostLabel, attrs: { value: "local", selected: "selected" } }),
        el("option", {
          text: "SSH Remote Hosts (Phase 4)",
          attrs: { value: "ssh", disabled: "disabled" },
        }),
      ],
    );
    this.sidebarHostEl.append(
      el("h2", { className: "h6 mb-1 fw-semibold", text: "Hosts & Workspaces" }),
      hostSelect,
      el("div", { className: "text-secondary small mt-1 font-monospace", text: daemonMeta }),
    );

    clearNode(this.sidebarListEl);
    if (this.projects.length === 0) {
      this.sidebarListEl.appendChild(
        el("p", {
          className: "text-secondary small px-2 py-3 mb-0",
          text: "No workspaces opened yet. Click Open Project to begin.",
        }),
      );
      return;
    }

    for (const proj of this.projects) {
      const groupSessions = this.sessionSummaries.filter((s) => s.root === proj.root);
      const header = el(
        "div",
        {
          className:
            "d-flex align-items-center justify-content-between px-1 mb-1",
        },
        [
          el(
            "span",
            {
              className: "fw-semibold small text-truncate",
              title: proj.root,
              text: shortPath(proj.root),
            },
          ),
          btn(
            "+ New",
            "btn btn-sm btn-link text-info text-decoration-none py-0 px-1",
            () => {
              void this.createNewSession(proj.root);
            },
            { "aria-label": `New session in ${shortPath(proj.root)}` },
          ),
        ],
      );

      const list = el("div", { className: "d-flex flex-column gap-1" });
      for (const s of groupSessions.slice(0, 12)) {
        const isCurrent = s.sessionId === this.activeSessionId;
        const localState = this.sessions.get(s.sessionId);
        const isBusy = Boolean(localState?.activeTurnId);
        const titleText = s.title || s.sessionId.slice(0, 8);

        const rowBtn = el(
          "button",
          {
            className: "sag-session-btn flex-grow-1 text-truncate",
            title: `${titleText} (${s.sessionId})`,
            attrs: {
              type: "button",
              ...(isCurrent ? { "aria-current": "true" } : {}),
            },
          },
          [
            el("div", { className: "d-flex align-items-center gap-2" }, [
              s.live
                ? el("span", {
                    className: "sag-live-dot",
                    title: isBusy ? "Turn running" : "Live in daemon",
                    attrs: { "aria-hidden": "true" },
                  })
                : el("span", {
                    className: "text-secondary small",
                    text: "○",
                    attrs: { "aria-hidden": "true" },
                  }),
              el("span", {
                className: "small text-truncate fw-medium",
                text: isBusy ? `${titleText} (running)` : titleText,
              }),
            ]),
            el("div", {
              className: "text-secondary small text-truncate font-monospace",
              text: [s.branch, s.model].filter(Boolean).join(" · ") || s.sessionId.slice(0, 8),
            }),
          ],
        );
        rowBtn.addEventListener("click", () => {
          void this.resumeAndActivate(proj.root, s.sessionId);
        });

        const rowWrap = el("div", { className: "d-flex align-items-center gap-1" }, [rowBtn]);
        if (s.live) {
          rowWrap.appendChild(
            btn(
              "×",
              "btn btn-sm btn-link text-secondary text-decoration-none px-1 py-0",
              (ev) => {
                ev.stopPropagation();
                void rpc
                  .sessionClose(s.sessionId)
                  .then(() => this.refreshLists())
                  .catch((e) => this.showToast(formatError(e), true));
              },
              { "aria-label": `Close live session ${titleText}`, title: "Close live session" },
            ),
          );
        }
        list.appendChild(rowWrap);
      }

      this.sidebarListEl.appendChild(
        el("section", { className: "sag-project-group" }, [header, list]),
      );
    }
  }

  private renderTopbarAndBanners(): void {
    clearNode(this.topbarEl);
    const cur = this.getActiveSession();

    const titleWrap = el("div", { className: "d-flex flex-column min-w-0" }, [
      el("h1", {
        className: "h6 mb-0 fw-semibold text-truncate",
        text: cur ? shortPath(cur.handle.root) : "Sagittarius",
      }),
      el("span", {
        className: "text-secondary small font-monospace text-truncate",
        text: cur ? cur.handle.root : "Open a project to start a session",
      }),
    ]);

    const controls = el("div", {
      className: "d-flex flex-wrap align-items-center gap-2 sag-no-drag",
    });

    if (cur) {
      const modeGroup = el("div", {
        className: "btn-group btn-group-sm",
        attrs: { role: "group", "aria-label": "Interaction mode" },
      });
      for (const m of ["agent", "plan", "ask", "debug"]) {
        const active = cur.handle.mode.toLowerCase() === m;
        modeGroup.appendChild(
          btn(
            m,
            active ? "btn btn-primary" : "btn btn-outline-secondary",
            () => {
              void this.invokeSlashOp("mode", m);
            },
            { "aria-pressed": active ? "true" : "false" },
          ),
        );
      }

      const modelLabel = [cur.handle.provider, cur.handle.model]
        .filter(Boolean)
        .join(" / ") || "Select Model";

      controls.append(
        modeGroup,
        btn(modelLabel, "btn btn-sm btn-outline-info font-monospace", () => {
          this.callbacks.openDialog("model-picker");
        }),
        btn(
          "Effort",
          "btn btn-sm btn-outline-secondary",
          () => {
            void this.cycleReasoning();
          },
          { title: "Cycle reasoning effort (Alt+R)" },
        ),
        btn(
          cur.handle.yolo ? "Yolo: ON" : "Yolo: Off",
          cur.handle.yolo ? "btn btn-sm btn-danger" : "btn btn-sm btn-outline-secondary",
          () => {
            void this.toggleYolo();
          },
          { title: "Toggle session yolo auto-approval (Alt+Y)" },
        ),
      );
    }

    controls.append(
      btn(
        "Commands (⌘K)",
        "btn btn-sm btn-outline-light",
        () => {
          this.callbacks.openDialog("command-palette");
        },
      ),
      btn(
        "Settings",
        "btn btn-sm btn-outline-secondary",
        () => {
          this.callbacks.openDialog("settings");
        },
      ),
    );

    this.topbarEl.append(titleWrap, controls);

    // Persistent YOLO banner (AD-202 requirement).
    clearNode(this.yoloBannerEl);
    if (cur?.handle.yolo) {
      this.yoloBannerEl.hidden = false;
      this.yoloBannerEl.append(
        el("span", {
          className: "fw-semibold",
          text: "WARNING: YOLO MODE ACTIVE — Tools run without approval prompts (project boundaries and mode gates remain enforced).",
        }),
        btn("Disable Yolo (Alt+Y)", "btn btn-sm btn-outline-light py-0", () => {
          void this.toggleYolo();
        }),
      );
    } else {
      this.yoloBannerEl.hidden = true;
    }
  }

  private renderTranscriptAndInteractions(): void {
    const cur = this.getActiveSession();
    if (!cur) {
      clearNode(this.transcriptItemsEl);
      clearNode(this.interactionsEl);
      // The welcome card now occupies the container; force a full rebuild
      // when any session (even the previous one) becomes active again.
      this.transcript.reset();
      this.transcriptItemsEl.appendChild(
        el("section", { className: "text-center py-5 text-secondary" }, [
          el("h2", { className: "h5 text-light mb-2", text: "Welcome to Sagittarius" }),
          el("p", {
            className: "mb-3",
            text: "Open a local project directory or resume an existing session from the sidebar.",
          }),
          btn("Open Project (⌘O)", "btn btn-primary", () => {
            void this.pickAndOpenProject();
          }),
        ]),
      );
      return;
    }

    const nearBottom =
      this.transcriptEl.scrollHeight -
        this.transcriptEl.scrollTop -
        this.transcriptEl.clientHeight <
      90;

    const sessionId = cur.handle.sessionId;
    const entries: TranscriptEntry<HTMLElement>[] = [];
    // Banners prepend in this order, so the notice ends up above onboarding.
    if (cur.handle.needsOnboarding) {
      entries.push({
        id: "__onboarding__",
        signature: "onboarding",
        prepend: true,
        build: () =>
          this.buildBannerCard(
            "Provider Setup Required",
            "Configure Gemini, Vertex AI, Anthropic, OpenAI, OpenRouter, or a local server to start chatting.",
            "Configure Provider",
            () => this.callbacks.openDialog("onboarding"),
          ),
      });
    }
    const notice = cur.handle.notice;
    if (notice) {
      entries.push({
        id: "__notice__",
        signature: notice,
        prepend: true,
        build: () =>
          this.buildBannerCard("Provider Notice", notice, "Open Providers", () =>
            this.callbacks.openDialog("providers"),
          ),
      });
    }
    for (const item of cur.items) {
      entries.push({
        id: item.id,
        signature: this.itemSignature(item),
        build: () => this.buildTranscriptItemNode(sessionId, item),
      });
    }
    this.transcript.reconcile(sessionId, entries);

    // Render pending approvals and ask_user prompts.
    clearNode(this.interactionsEl);
    for (const p of cur.pendingInteractions) {
      this.interactionsEl.appendChild(
        this.buildInteractionCard(sessionId, p),
      );
    }

    if (nearBottom) {
      this.transcriptEl.scrollTop = this.transcriptEl.scrollHeight;
    }
  }

  private buildBannerCard(
    title: string,
    body: string,
    actionLabel: string,
    onAction: () => void,
  ): HTMLElement {
    return el(
      "div",
      {
        className:
          "alert alert-warning d-flex align-items-center justify-content-between gap-3",
      },
      [
        el("div", undefined, [
          el("div", { className: "fw-semibold", text: title }),
          el("div", { className: "small", text: body }),
        ]),
        btn(actionLabel, "btn btn-sm btn-warning", onAction),
      ],
    );
  }

  private itemSignature(item: TranscriptItem): string {
    switch (item.kind) {
      case "user":
        return `u:${item.text.length}:${item.imageCount}`;
      case "assistant":
        return `a:${item.reasoning.length}:${item.text.length}`;
      case "tool":
        return `t:${item.tool.state}:${item.tool.badge}:${item.tool.output.length}:${item.tool.resultText.length}:${item.tool.diff.length}:${item.tool.exitCode ?? ""}`;
      case "info":
      case "error":
      case "diff":
        return `${item.kind}:${item.text.length}`;
    }
  }

  private buildTranscriptItemNode(
    sessionId: string,
    item: TranscriptItem,
  ): HTMLElement {
    switch (item.kind) {
      case "user": {
        const header = el(
          "div",
          { className: "d-flex align-items-center justify-content-between mb-1" },
          [
            el("span", { className: "badge text-bg-secondary", text: "You" }),
            ...(item.imageCount > 0
              ? [
                  el("span", {
                    className: "badge text-bg-info",
                    text: `${item.imageCount} image(s)`,
                  }),
                ]
              : []),
          ],
        );
        return el("article", { className: "sag-msg-user" }, [
          header,
          el("div", { text: item.text }),
        ]);
      }

      case "assistant": {
        const children: HTMLElement[] = [];
        if (item.reasoning) {
          const details = el("details", { className: "sag-thinking-box" }, [
            el("summary", {
              className: "fw-medium text-info",
              text: "Reasoning / Thinking",
            }),
            el("pre", { className: "sag-thinking-pre font-monospace", text: item.reasoning }),
          ]);
          children.push(details);
        }
        const mdBody = el("div");
        if (item.text) {
          renderMarkdownInto(mdBody, item.text, (code) => {
            void rpc.copyText(code);
          });
        }
        children.push(mdBody);
        return el("article", { className: "sag-msg-assistant" }, children);
      }

      case "tool": {
        const t = item.tool;
        const stateLabel =
          t.state === "running"
            ? "Running"
            : t.state === "error"
              ? `Failed${t.exitCode !== undefined ? ` (exit ${t.exitCode})` : ""}`
              : `Done${t.exitCode !== undefined ? ` (exit ${t.exitCode})` : ""}`;
        const badgeClass =
          t.state === "running"
            ? "badge text-bg-warning"
            : t.state === "error"
              ? "badge text-bg-danger"
              : "badge text-bg-success";

        const headerRight: HTMLElement[] = [
          el("span", { className: badgeClass, text: stateLabel }),
        ];
        if (t.state === "running" && t.isSubagent) {
          headerRight.push(
            btn("Cancel Subagent", "btn btn-sm btn-outline-danger py-0", () => {
              void rpc.subagentCancel(sessionId, t.id);
            }),
          );
        }

        const header = el(
          "div",
          { className: "d-flex align-items-center justify-content-between gap-2" },
          [
            el("div", { className: "d-flex align-items-center gap-2 min-w-0" }, [
              el("code", { className: "fw-semibold text-light", text: t.toolName }),
              ...(t.badge
                ? [
                    el("span", {
                      className: "text-secondary small text-truncate font-monospace",
                      text: t.badge,
                    }),
                  ]
                : []),
            ]),
            el("div", { className: "d-flex align-items-center gap-2" }, headerRight),
          ],
        );

        const cardChildren: HTMLElement[] = [header];

        if (t.diff) {
          cardChildren.push(renderUnifiedDiff(t.diff));
        }

        if (t.isShell && (t.output || t.state === "running")) {
          const ptyScreen = el("pre", {
            className: "sag-pty-screen font-monospace mt-2 mb-0",
            text: t.output || "(waiting for terminal output...)",
          });
          cardChildren.push(ptyScreen);

          if (t.state === "running") {
            const ptyInputId = `pty-in-${t.id}`;
            const ptyLabel = el("label", {
              className: "visually-hidden",
              text: "Interactive shell PTY input",
              attrs: { for: ptyInputId },
            });
            const ptyInput = el("input", {
              id: ptyInputId,
              className:
                "form-control form-control-sm bg-dark text-light border-secondary font-monospace",
              attrs: {
                type: "text",
                placeholder: "Send keystrokes to interactive PTY...",
              },
            });
            ptyInput.addEventListener("focus", () => {
              void rpc.shellInput({ sessionId, toolCallId: t.id, focus: true });
            });
            ptyInput.addEventListener("blur", () => {
              void rpc.shellInput({ sessionId, toolCallId: t.id, focus: false });
            });
            const sendLine = (): void => {
              const data = `${ptyInput.value}\n`;
              ptyInput.value = "";
              void rpc.shellInput({ sessionId, toolCallId: t.id, data });
            };
            ptyInput.addEventListener("keydown", (ev) => {
              if (ev.key === "Enter") {
                ev.preventDefault();
                sendLine();
              }
            });

            cardChildren.push(
              el("div", { className: "d-flex gap-1 mt-2 align-items-center" }, [
                ptyLabel,
                ptyInput,
                btn("Enter", "btn btn-sm btn-outline-light", sendLine),
                btn("Ctrl+C", "btn btn-sm btn-outline-warning", () => {
                  void rpc.shellInput({ sessionId, toolCallId: t.id, data: "\x03" });
                }),
                btn("Ctrl+D", "btn btn-sm btn-outline-secondary", () => {
                  void rpc.shellInput({ sessionId, toolCallId: t.id, data: "\x04" });
                }),
              ]),
            );
          }
        } else if (t.output || t.resultText) {
          const outText = [t.output, t.resultText].filter(Boolean).join("\n");
          const details = el("details", { className: "mt-2" }, [
            el("summary", {
              className: "small text-secondary",
              text: `Output (${outText.split("\n").length} lines)`,
            }),
            el("pre", {
              className: "sag-pty-screen font-monospace mt-1 mb-0",
              text: outText,
            }),
          ]);
          cardChildren.push(details);
        }

        return el(
          "section",
          { className: `sag-tool-card sag-tool-${t.state}` },
          cardChildren,
        );
      }

      case "diff":
        return renderUnifiedDiff(item.text);

      case "info":
        return el("div", {
          className: "alert alert-secondary py-2 px-3 small font-monospace pre-wrap",
          text: item.text,
        });

      case "error":
        return el("div", {
          className: "alert alert-danger py-2 px-3 small font-monospace",
          text: item.text,
        });
    }
  }

  private buildInteractionCard(
    sessionId: string,
    p: InteractionPayload,
  ): HTMLElement {
    if (p.kind === "ask") {
      const optionsWrap = el("div", { className: "d-flex flex-column gap-2 my-2" });
      (p.options ?? []).forEach((opt, idx) => {
        const isRec = p.recommended === idx;
        const optBtn = btn(
          `${isRec ? "★ " : ""}${opt.label}${opt.description ? ` — ${opt.description}` : ""}`,
          isRec ? "btn btn-sm btn-primary text-start" : "btn btn-sm btn-outline-light text-start",
          () => {
            void rpc
              .respondInteraction({
                sessionId,
                interactionId: p.interactionId,
                answer: { index: idx, text: opt.label },
              })
              .catch((e) => this.showToast(formatError(e), true));
          },
        );
        optionsWrap.appendChild(optBtn);
      });

      const customId = `ask-custom-${p.interactionId}`;
      const customLabel = el("label", {
        className: "visually-hidden",
        text: "Custom answer",
        attrs: { for: customId },
      });
      const customInput = el("input", {
        id: customId,
        className: "form-control form-control-sm bg-dark text-light border-secondary",
        attrs: { type: "text", placeholder: "Or type a custom answer..." },
      });
      const sendCustom = (): void => {
        const txt = customInput.value.trim();
        if (!txt) return;
        void rpc
          .respondInteraction({
            sessionId,
            interactionId: p.interactionId,
            answer: { index: -1, text: txt },
          })
          .catch((e) => this.showToast(formatError(e), true));
      };
      customInput.addEventListener("keydown", (ev) => {
        if (ev.key === "Enter") {
          ev.preventDefault();
          sendCustom();
        }
      });

      return el("section", { className: "sag-interaction-card" }, [
        el("h3", {
          className: "h6 fw-semibold text-warning mb-1",
          text: "Question from Sagittarius",
        }),
        el("p", { className: "mb-2", text: p.question || p.text || "" }),
        optionsWrap,
        el("div", { className: "d-flex gap-2 mt-2" }, [
          customLabel,
          customInput,
          btn("Reply", "btn btn-sm btn-outline-info", sendCustom),
        ]),
      ]);
    }

    const respond = (decision: "once" | "session" | "deny"): void => {
      void rpc
        .respondInteraction({
          sessionId,
          interactionId: p.interactionId,
          decision,
        })
        .catch((e) => this.showToast(formatError(e), true));
    };

    const children: HTMLElement[] = [
      el("div", { className: "d-flex justify-content-between align-items-center mb-1" }, [
        el("h3", {
          className: "h6 fw-semibold text-warning mb-0",
          text: `Approval Required: ${p.toolName || "tool"}`,
        }),
        el("span", {
          className: "text-secondary small font-monospace",
          text: p.deadline ? `Expires ${new Date(p.deadline).toLocaleTimeString()}` : "",
        }),
      ]),
    ];
    if (p.text) {
      children.push(
        el("pre", {
          className: "small font-monospace bg-dark p-2 rounded border border-secondary mb-2",
          text: p.text,
        }),
      );
    }
    if (p.diff) {
      children.push(renderUnifiedDiff(p.diff));
    }
    children.push(
      el("div", { className: "d-flex flex-wrap gap-2 mt-2" }, [
        btn("Allow Once", "btn btn-sm btn-success", () => respond("once")),
        btn("Allow for Session", "btn btn-sm btn-outline-success", () =>
          respond("session"),
        ),
        btn("Deny", "btn btn-sm btn-outline-danger", () => respond("deny")),
      ]),
    );
    return el("section", { className: "sag-interaction-card" }, children);
  }

  private renderComposerControls(): void {
    const cur = this.getActiveSession();
    const busy = Boolean(cur?.activeTurnId);
    this.cancelBtn.hidden = !busy;
    this.sendBtn.disabled = !cur;

    clearNode(this.attachmentsEl);
    if (this.attachedImages.length === 0) {
      this.attachmentsEl.hidden = true;
    } else {
      this.attachmentsEl.hidden = false;
      this.attachedImages.forEach((img, idx) => {
        const chip = el(
          "div",
          {
            className:
              "d-flex align-items-center gap-2 bg-dark border border-secondary rounded p-1 pe-2",
          },
          [
            el("img", {
              className: "sag-attach-thumb",
              attrs: {
                src: `data:${img.mimeType ?? "image/png"};base64,${img.data ?? ""}`,
                alt: img.text || `Attached image ${idx + 1}`,
                width: "48",
                height: "48",
              },
            }),
            el("span", {
              className: "small text-truncate",
              text: img.text || `image-${idx + 1}`,
            }),
            btn(
              "×",
              "btn btn-sm btn-link text-danger text-decoration-none p-0",
              () => {
                this.attachedImages.splice(idx, 1);
                this.renderComposerControls();
              },
              { "aria-label": "Remove attached image" },
            ),
          ],
        );
        this.attachmentsEl.appendChild(chip);
      });
    }

    clearNode(this.statusFooterEl);
    if (cur) {
      const st = cur.handle.status;
      const leftText = [st.left, st.detail].filter(Boolean).join(" · ");
      const rightText = [
        st.right,
        this.initInfo?.credentialBackend
          ? `keys: ${this.initInfo.credentialBackend}`
          : "",
      ]
        .filter(Boolean)
        .join(" · ");
      this.statusFooterEl.append(
        el("span", { text: leftText || `mode: ${cur.handle.mode}` }),
        el("span", { text: rightText }),
      );
    }
  }

  private onComposerInput(): void {
    const cur = this.getActiveSession();
    if (!cur) {
      this.hideCompletions();
      return;
    }
    const val = this.composerInput.value;
    const cursor = this.composerInput.selectionStart ?? val.length;
    const trimmed = val.trimStart();
    const beforeCursor = val.slice(0, cursor);
    const hasAtMention = /(?:^|\s)@[^\s]*$/.test(beforeCursor);
    const isSlash = trimmed.startsWith("/") && !trimmed.includes("\n");

    if (!isSlash && !hasAtMention) {
      this.hideCompletions();
      return;
    }

    const reqSeq = ++this.completeSeq;
    void rpc
      .complete(cur.handle.sessionId, val, cursor)
      .then((res) => {
        if (reqSeq !== this.completeSeq) return;
        this.completions = res.items ?? [];
        this.completionReplaceFrom = res.replaceFrom ?? 0;
        this.completionIndex = 0;
        this.renderCompletions();
      })
      .catch(() => {
        this.hideCompletions();
      });
  }

  private renderCompletions(): void {
    clearNode(this.completionsEl);
    if (this.completions.length === 0) {
      this.completionsEl.hidden = true;
      return;
    }
    this.completionsEl.hidden = false;
    this.completions.slice(0, 14).forEach((item, idx) => {
      const b = el(
        "button",
        {
          className:
            "sag-completion-item d-flex justify-content-between align-items-center gap-3",
          attrs: {
            type: "button",
            role: "option",
            "aria-selected": idx === this.completionIndex ? "true" : "false",
          },
        },
        [
          el("code", { className: "text-info", text: item.label }),
          el("span", {
            className: "small text-secondary text-truncate",
            text: item.description ?? "",
          }),
        ],
      );
      b.addEventListener("click", () => {
        this.acceptCompletion(idx);
      });
      this.completionsEl.appendChild(b);
    });
  }

  private hideCompletions(): void {
    this.completions = [];
    this.completionsEl.hidden = true;
  }

  private acceptCompletion(idx: number): void {
    const item = this.completions[idx];
    if (!item) return;
    const val = this.composerInput.value;
    const cursor = this.composerInput.selectionStart ?? val.length;
    const prefix = val.slice(0, this.completionReplaceFrom);
    const suffix = val.slice(cursor);
    const insert = item.insert + (item.appendSpace ? " " : "");
    this.composerInput.value = prefix + insert + suffix;
    const newPos = (prefix + insert).length;
    this.composerInput.setSelectionRange(newPos, newPos);
    this.composerInput.focus();
    this.hideCompletions();
  }

  private onComposerKeyDown(ev: KeyboardEvent): void {
    if (!this.completionsEl.hidden && this.completions.length > 0) {
      const visibleCount = Math.min(14, this.completions.length);
      if (ev.key === "ArrowDown") {
        ev.preventDefault();
        this.completionIndex = (this.completionIndex + 1) % visibleCount;
        this.renderCompletions();
        return;
      }
      if (ev.key === "ArrowUp") {
        ev.preventDefault();
        this.completionIndex =
          (this.completionIndex - 1 + visibleCount) % visibleCount;
        this.renderCompletions();
        return;
      }
      if (ev.key === "Tab" || (ev.key === "Enter" && !ev.shiftKey)) {
        ev.preventDefault();
        this.acceptCompletion(this.completionIndex);
        return;
      }
      if (ev.key === "Escape") {
        ev.preventDefault();
        this.hideCompletions();
        return;
      }
    }

    if (ev.key === "Enter" && !ev.shiftKey) {
      ev.preventDefault();
      void this.submitComposer();
    }
  }

  private async onPickImages(): Promise<void> {
    try {
      const picked = await rpc.pickPromptImages();
      if (picked && picked.length > 0) {
        this.attachedImages.push(...picked);
        this.renderComposerControls();
      }
    } catch (err) {
      this.showToast(formatError(err), true);
    }
  }

  private onComposerPaste(ev: ClipboardEvent): void {
    const items = ev.clipboardData?.items;
    if (!items) return;
    const imageFiles: File[] = [];
    for (let i = 0; i < items.length; i++) {
      const item = items[i];
      if (item && item.type.startsWith("image/")) {
        const f = item.getAsFile();
        if (f) imageFiles.push(f);
      }
    }
    if (imageFiles.length > 0) {
      ev.preventDefault();
      void this.attachBrowserFiles(imageFiles);
    }
  }

  private async attachBrowserFiles(files: FileList | File[]): Promise<void> {
    const allowed = new Set([
      "image/png",
      "image/jpeg",
      "image/webp",
      "image/gif",
    ]);
    for (const f of Array.from(files)) {
      if (!allowed.has(f.type)) {
        this.showToast(`Unsupported attachment type: ${f.type || f.name}`, true);
        continue;
      }
      if (f.size > MAX_IMAGE_BYTES) {
        this.showToast(`${f.name} exceeds the 5 MiB image limit.`, true);
        continue;
      }
      const b64 = await readFileAsBase64(f);
      this.attachedImages.push({
        type: "image",
        mimeType: f.type,
        data: b64,
        text: f.name || "pasted-image",
      });
    }
    this.renderComposerControls();
  }

  private async submitComposer(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;

    const raw = this.composerInput.value;
    const trimmed = raw.trim();
    if (!trimmed && this.attachedImages.length === 0) return;

    this.hideCompletions();

    // Slash commands without attached images route through ops/invoke!
    if (trimmed.startsWith("/") && this.attachedImages.length === 0) {
      this.composerInput.value = "";
      const withoutSlash = trimmed.slice(1).trim();
      if (!withoutSlash) return;

      // Match longest operation path from ops/list, falling back to first token.
      let matchedOp = "";
      let matchedArgs = "";
      const sortedOps = [...this.operations].sort(
        (a, b) => b.op.length - a.op.length,
      );
      for (const op of sortedOps) {
        if (
          withoutSlash === op.op ||
          withoutSlash.startsWith(`${op.op} `)
        ) {
          matchedOp = op.op;
          matchedArgs = withoutSlash.slice(op.op.length).trim();
          break;
        }
      }
      if (!matchedOp) {
        const sp = withoutSlash.indexOf(" ");
        if (sp >= 0) {
          matchedOp = withoutSlash.slice(0, sp);
          matchedArgs = withoutSlash.slice(sp + 1).trim();
        } else {
          matchedOp = withoutSlash;
        }
      }
      await this.invokeSlashOp(matchedOp, matchedArgs);
      return;
    }

    if (cur.activeTurnId) {
      this.showToast("A turn is already in progress. Cancel or wait for it to finish.", true);
      return;
    }

    const blocks: ContentBlock[] = [];
    if (trimmed) {
      blocks.push({ type: "text", text: trimmed });
    }
    const imgs = [...this.attachedImages];
    blocks.push(...imgs);

    this.composerInput.value = "";
    this.attachedImages = [];
    this.renderComposerControls();

    try {
      const turnId = await rpc.prompt(cur.handle.sessionId, blocks);
      appendLocalUserTurn(cur, trimmed || "(image)", imgs.length, turnId);
      this.scheduleRender();
    } catch (err) {
      this.composerInput.value = raw;
      this.attachedImages = imgs;
      this.renderComposerControls();
      this.showToast(`Prompt failed: ${formatError(err)}`, true);
    }
  }
}

function readFileAsBase64(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      const res = typeof reader.result === "string" ? reader.result : "";
      const comma = res.indexOf(",");
      resolve(comma >= 0 ? res.slice(comma + 1) : res);
    };
    reader.onerror = () => reject(reader.error ?? new Error("file read failed"));
    reader.readAsDataURL(file);
  });
}
