/**
 * ChangesTab — right-panel review surface for session agent edits (by file or
 * by turn) and read-only git worktree diffs. Implements PanelBodyTab and
 * strictly defers all RPCs while the panel is collapsed or inactive.
 */
import { btn, clearNode, el, formatError } from "./dom.ts";
import { confirmAction } from "./confirm.ts";
import { rpc } from "./rpc.ts";
import {
  ChangesClient,
  ChangesHostUpgradeError,
  type ChangesRPCTransport,
} from "./changes_client.ts";
import {
  filterChangeFiles,
  filterWorktreeFiles,
  groupFilesByTurn,
  isChangesConflictError,
  isChangesStaleError,
  isTurnActiveError,
  reconcileSelectedPath,
  resolveFileForCallId,
  stepHunkIndex,
  type ChangesGroupBy,
  type ChangesSource,
  type DiffViewMode,
} from "./changes_model.ts";
import { DiffView } from "./diff_view.ts";
import type { ExpandedGapMap } from "./diff_rows.ts";
import type { PanelBodyTab } from "./right_panel.ts";
import { CHANGES_TAB_ID } from "./panel_tabs.ts";
import type {
  ChangeFile,
  ChangeTurn,
  ChangesDiffResult,
  FSGitDiffFile,
  FSRef,
} from "./types.ts";

export interface ChangesOpenTarget {
  path?: string | undefined;
  callId?: string | undefined;
  turn?: number | undefined;
  hunkId?: string | undefined;
  source?: ChangesSource | undefined;
}

export interface ChangesTabCallbacks {
  isPanelOpen: () => boolean;
  isFileDirty: (relPath: string) => boolean;
  onOpenFile: (relPath: string, line?: number) => void;
  onBadgeCountChange: (count: number) => void;
  onShowToast: (message: string, isError?: boolean) => void;
  transport?: ChangesRPCTransport;
}

interface RejectUndoEntry {
  seq: number;
  count: number;
  paths: string[];
  label: string;
}

const MAX_EXPAND_READ_BYTES = 1024 * 1024;

export class ChangesTab implements PanelBodyTab {
  public readonly id = CHANGES_TAB_ID;
  public readonly title = "Changes";

  private readonly client: ChangesClient;
  private readonly cb: ChangesTabCallbacks;
  private readonly diffView: DiffView;

  private rootEl: HTMLElement | null = null;
  private headerRowEl: HTMLElement | null = null;
  private listEl: HTMLElement | null = null;
  private detailHeaderEl: HTMLElement | null = null;
  private bannerEl: HTMLElement | null = null;
  private diffHostEl: HTMLElement | null = null;
  private toastStackEl: HTMLElement | null = null;
  private filterInput: HTMLInputElement | null = null;

  private mounted = false;
  private active = false;
  private dirtyData = true;
  private loadingList = false;
  private loadingDiff = false;
  private listSeq = 0;
  private diffSeq = 0;
  private expandSeq = 0;

  private source: ChangesSource = "session";
  private loadedSource: ChangesSource | null = null;
  private activeDiffKey: string | null = null;
  private groupBy: ChangesGroupBy = "file";
  private viewMode: DiffViewMode = "unified";
  private filterText = "";

  private snapshotsEnabled = true;
  private hostUpgradeMessage: string | null = null;
  private listError: string | null = null;
  private files: ChangeFile[] = [];
  private turns: ChangeTurn[] = [];
  private worktreeIsRepo = true;
  private worktreeFiles: FSGitDiffFile[] = [];
  private worktreeTruncated = false;

  private selectedPath: string | null = null;
  private selectedTurn: number | null = null;
  private activeDiff: ChangesDiffResult | null = null;
  private activeWorktreeFile: FSGitDiffFile | null = null;
  private activeHunkIndex = -1;
  private expandedGaps: ExpandedGapMap = {};
  private conflictPath: string | null = null;
  private inlineNotice: string | null = null;

  private undoStack: RejectUndoEntry[] = [];
  private readonly undoingSeqs = new Set<number>();
  private pendingTarget: ChangesOpenTarget | null = null;

  constructor(cb: ChangesTabCallbacks) {
    this.cb = cb;
    this.client = new ChangesClient(cb.transport);
    this.diffView = new DiffView({
      onAcceptHunk: (hunkId) => void this.handleAcceptHunk(hunkId),
      onRejectHunk: (hunkId) => void this.handleRejectHunk(hunkId),
      onExpandGap: (gapId, oldStart, newStart, count) =>
        this.handleExpandGap(gapId, oldStart, newStart, count),
      onOpenAtLine: (line) => {
        if (this.selectedPath) this.cb.onOpenFile(this.selectedPath, line);
      },
      onSelectHunk: (idx) => {
        this.activeHunkIndex = idx;
        this.diffView.setActiveHunk(idx, false);
      },
    });
  }

  /** Binds the tab to the active session/workspace; never issues RPCs while collapsed. */
  public setContext(
    sessionId: string | null,
    ref: FSRef | null,
    hostLabel?: string,
  ): void {
    const prevEpoch = this.client.getEpoch();
    const nextEpoch = this.client.setContext(sessionId, ref, hostLabel);
    if (nextEpoch === prevEpoch) return;

    this.files = [];
    this.turns = [];
    this.worktreeFiles = [];
    this.worktreeIsRepo = true;
    this.worktreeTruncated = false;
    this.selectedPath = null;
    this.selectedTurn = null;
    this.loadedSource = null;
    this.activeDiff = null;
    this.activeDiffKey = null;
    this.activeWorktreeFile = null;
    this.activeHunkIndex = -1;
    this.expandedGaps = {};
    this.conflictPath = null;
    this.inlineNotice = null;
    this.hostUpgradeMessage = null;
    this.listError = null;
    this.undoStack = [];
    this.dirtyData = true;
    this.listSeq++;
    this.diffSeq++;
    this.expandSeq++;

    if (this.shouldFetchNow()) {
      void this.reloadAll();
    } else if (this.mounted) {
      this.renderAll();
    }
  }

  /** Handles daemon `changes_updated` events without issuing RPCs while collapsed. */
  public onChangesUpdated(pendingFiles?: number): void {
    if (typeof pendingFiles === "number") {
      this.cb.onBadgeCountChange(pendingFiles);
    }
    this.dirtyData = true;
    if (this.shouldFetchNow() && this.source === "session") {
      void this.reloadAll();
    }
  }

  /** Navigates to a specific file, tool call, turn, or hunk when opened. */
  public navigateTo(target: ChangesOpenTarget): void {
    this.source = target.source ?? "session";
    if (this.source === "session") {
      if (target.turn !== undefined) {
        this.groupBy = "turn";
        this.selectedTurn = target.turn;
      } else {
        this.groupBy = "file";
        this.selectedTurn = null;
      }
    }
    this.pendingTarget = target;
    if (this.shouldFetchNow()) {
      void this.reloadAll();
    }
  }

  public render(container: HTMLElement): void {
    this.mounted = true;
    this.active = true;
    this.diffView.attach();
    clearNode(container);

    this.headerRowEl = el("div", { className: "sag-changes-header-row" });
    const filter = el("input", {
      className: "sag-changes-filter",
      attrs: {
        type: "search",
        placeholder: "Filter files…",
        "aria-label": "Filter changed files",
      },
    }) as HTMLInputElement;
    filter.value = this.filterText;
    filter.addEventListener("input", () => {
      this.filterText = filter.value;
      this.renderList();
    });
    this.filterInput = filter;
    const headerEl = el("div", { className: "sag-changes-header" }, [
      this.headerRowEl,
      el("div", { className: "sag-changes-filter-row" }, [this.filterInput]),
    ]);

    this.listEl = el("div", {
      className: "sag-changes-list",
      attrs: { role: "listbox", "aria-label": "Changed files" },
    });
    this.detailHeaderEl = el("div", { className: "sag-changes-detail-header" });
    this.bannerEl = el("div", { className: "sag-changes-banner", attrs: { hidden: "" } });
    this.diffHostEl = el("div", { className: "sag-changes-diff-host" }, [this.diffView.root]);
    this.toastStackEl = el("div", {
      className: "sag-changes-toast-stack",
      attrs: { role: "status", "aria-live": "polite" },
    });

    const detailPane = el("div", { className: "sag-changes-detail" }, [
      this.detailHeaderEl,
      this.bannerEl,
      this.diffHostEl,
    ]);
    const splitBody = el("div", { className: "sag-changes-body" }, [
      this.listEl,
      detailPane,
    ]);
    this.rootEl = el(
      "div",
      {
        className: "sag-changes-tab",
        attrs: { tabindex: "-1" },
      },
      [headerEl, splitBody, this.toastStackEl],
    );
    this.rootEl.addEventListener("keydown", (ev) => this.handleKeyDown(ev));
    container.appendChild(this.rootEl);

    this.renderAll();
    if (this.shouldFetchNow() && (this.dirtyData || this.pendingTarget !== null)) {
      void this.reloadAll();
    }
  }

  public onActivate(): void {
    this.active = true;
    if (this.shouldFetchNow() && (this.dirtyData || this.pendingTarget !== null)) {
      void this.reloadAll();
    }
  }

  public onDeactivate(): void {
    this.active = false;
  }

  /** Moves keyboard focus to the Changes container so j/k/a/r work immediately. */
  public focus(): void {
    this.rootEl?.focus({ preventScroll: true });
  }

  public refresh(): void {
    this.dirtyData = true;
    if (this.shouldFetchNow()) {
      void this.reloadAll();
    }
  }

  /** Handles Cmd/Ctrl+Z when the Changes tab has focus (reverts latest reject toast). */
  public handleUndoShortcut(): boolean {
    const top = this.undoStack[this.undoStack.length - 1];
    if (!top) return false;
    void this.performUndoReject(top);
    return true;
  }

  public isFocused(): boolean {
    if (!this.rootEl) return false;
    const activeEl = document.activeElement;
    if (!activeEl || !this.rootEl.contains(activeEl)) return false;
    if (
      activeEl instanceof HTMLInputElement ||
      activeEl instanceof HTMLTextAreaElement ||
      (activeEl instanceof HTMLElement && activeEl.isContentEditable)
    ) {
      return false;
    }
    return true;
  }

  public dispose(): void {
    this.mounted = false;
    this.active = false;
    this.dirtyData = true;
    this.diffView.dispose();
    this.rootEl = null;
  }

  private shouldFetchNow(): boolean {
    return this.mounted && this.active && this.cb.isPanelOpen();
  }

  private async reloadAll(): Promise<void> {
    if (!this.shouldFetchNow()) return;
    const myListSeq = ++this.listSeq;
    const mySource = this.source;
    const capturedTarget = this.pendingTarget;
    this.pendingTarget = null;

    const hasPriorList = this.loadedSource === mySource;
    const prevSelectedPath = this.selectedPath;

    this.dirtyData = false;
    this.listError = null;
    this.hostUpgradeMessage = null;
    if (!hasPriorList) {
      this.loadingList = true;
      this.renderHeader();
      this.renderList();
    }

    try {
      if (mySource === "session") {
        const res = await this.client.list();
        if (!res || myListSeq !== this.listSeq || this.source !== "session") return;
        this.loadedSource = "session";
        this.snapshotsEnabled = res.enabled;
        this.files = res.files ?? [];
        this.turns = res.turns ?? [];
        this.cb.onBadgeCountChange(this.files.length);
        this.applyTarget(capturedTarget);
        this.reconcileSelection();

        this.loadingList = false;
        this.renderHeader();
        this.renderList();
        await this.loadSelectedSessionDiff(capturedTarget?.hunkId);
      } else {
        const res = await this.client.gitDiff();
        if (!res || myListSeq !== this.listSeq || this.source !== "worktree") return;
        this.loadedSource = "worktree";
        this.worktreeIsRepo = res.isRepo;
        this.worktreeFiles = res.files ?? [];
        this.worktreeTruncated = Boolean(res.truncated);
        this.applyTarget(capturedTarget);

        const visible = filterWorktreeFiles(this.worktreeFiles, this.filterText).map(
          (f) => f.path,
        );
        this.selectedPath = reconcileSelectedPath(this.selectedPath, visible);
        this.activeWorktreeFile =
          this.worktreeFiles.find((f) => f.path === this.selectedPath) ?? null;
        const sameFile =
          hasPriorList && this.selectedPath !== null && this.selectedPath === prevSelectedPath;
        const hunkCount = this.activeWorktreeFile?.hunks?.length ?? 0;
        if (!sameFile) {
          this.expandedGaps = {};
          this.activeHunkIndex = hunkCount > 0 ? 0 : -1;
        } else if (hunkCount === 0) {
          this.activeHunkIndex = -1;
        } else if (this.activeHunkIndex < 0) {
          this.activeHunkIndex = 0;
        } else if (this.activeHunkIndex >= hunkCount) {
          this.activeHunkIndex = hunkCount - 1;
        }
        this.loadingList = false;
        this.renderAll();
      }
    } catch (err) {
      if (myListSeq !== this.listSeq) return;
      this.loadingList = false;
      if (err instanceof ChangesHostUpgradeError) {
        this.hostUpgradeMessage = err.message;
      } else {
        this.listError = formatError(err);
      }
      this.renderAll();
    }
  }

  private applyTarget(target: ChangesOpenTarget | null): void {
    if (!target) return;
    if (this.source === "session") {
      if (target.turn !== undefined) {
        this.groupBy = "turn";
        this.selectedTurn = target.turn;
      }
      if (target.callId) {
        const matched = resolveFileForCallId(this.files, target.callId);
        if (matched) {
          this.selectedPath = matched.path;
        }
      }
      if (target.path) {
        this.selectedPath = target.path;
      }
    } else if (target.path) {
      this.selectedPath = target.path;
    }
  }

  /** Ensures (selectedTurn, selectedPath) is always a valid pair in the current view. */
  private reconcileSelection(): void {
    if (this.groupBy === "turn") {
      const groups = groupFilesByTurn(this.turns, this.files, this.filterText);
      if (groups.length === 0) {
        this.selectedTurn = null;
        this.selectedPath = null;
        return;
      }
      const exactGroup = groups.find(
        (g) =>
          g.turn.turn === this.selectedTurn &&
          this.selectedPath !== null &&
          g.files.some((f) => f.path === this.selectedPath),
      );
      if (exactGroup) return;

      const byPathGroup =
        this.selectedPath !== null
          ? groups.find((g) => g.files.some((f) => f.path === this.selectedPath))
          : undefined;
      if (byPathGroup) {
        this.selectedTurn = byPathGroup.turn.turn;
        return;
      }

      const byTurnGroup = groups.find((g) => g.turn.turn === this.selectedTurn) ?? groups[0];
      if (byTurnGroup) {
        this.selectedTurn = byTurnGroup.turn.turn;
        this.selectedPath = byTurnGroup.files[0]?.path ?? null;
      }
      return;
    }
    const visiblePaths = filterChangeFiles(this.files, this.filterText).map((f) => f.path);
    this.selectedPath = reconcileSelectedPath(this.selectedPath, visiblePaths);
  }

  private async loadSelectedSessionDiff(targetHunkId?: string): Promise<void> {
    const myDiffSeq = ++this.diffSeq;
    const reqPath = this.selectedPath;
    if (!reqPath || !this.snapshotsEnabled) {
      this.activeDiff = null;
      this.activeDiffKey = null;
      this.activeHunkIndex = -1;
      this.expandedGaps = {};
      this.loadingDiff = false;
      this.renderDetail();
      return;
    }

    const mode =
      this.groupBy === "turn" && this.selectedTurn !== null ? "turn" : "session";
    const turn = mode === "turn" && this.selectedTurn !== null ? this.selectedTurn : undefined;
    const diffKey = `${reqPath}\x1f${mode}\x1f${turn ?? ""}`;
    const isSameDiff = this.activeDiff !== null && this.activeDiffKey === diffKey;

    if (!isSameDiff) {
      // Clear stale diff immediately so wrong-file hunks and actions are never shown.
      this.activeDiff = null;
      this.activeDiffKey = null;
      this.activeHunkIndex = -1;
      this.expandedGaps = {};
      this.loadingDiff = true;
      this.conflictPath = null;
      this.renderDetail();
    }

    try {
      const diffRes = await this.client.diff(reqPath, mode, turn);
      if (!diffRes || myDiffSeq !== this.diffSeq || this.source !== "session" || this.selectedPath !== reqPath) {
        return;
      }
      const preserveView = isSameDiff && this.activeDiff?.path === diffRes.path;
      this.activeDiff = diffRes;
      this.activeDiffKey = diffKey;
      const hunkCount = diffRes.hunks?.length ?? 0;
      if (!preserveView) {
        this.expandedGaps = {};
        this.activeHunkIndex = hunkCount > 0 ? 0 : -1;
      } else if (hunkCount === 0) {
        this.activeHunkIndex = -1;
      } else if (this.activeHunkIndex < 0) {
        this.activeHunkIndex = 0;
      } else if (this.activeHunkIndex >= hunkCount) {
        this.activeHunkIndex = hunkCount - 1;
      }
      this.loadingDiff = false;
      this.renderDetail();

      if (targetHunkId) {
        const idx = this.diffView.scrollToHunkId(targetHunkId);
        if (idx >= 0) this.activeHunkIndex = idx;
      }
    } catch (err) {
      if (myDiffSeq !== this.diffSeq) return;
      this.loadingDiff = false;
      this.activeDiff = null;
      this.activeDiffKey = null;
      if (err instanceof ChangesHostUpgradeError) {
        this.hostUpgradeMessage = err.message;
      } else {
        this.inlineNotice = formatError(err);
      }
      this.renderDetail();
    }
  }

  private async guardCleanEditors(paths: readonly string[]): Promise<boolean> {
    const dirty = paths.filter((p) => this.cb.isFileDirty(p));
    if (dirty.length === 0) return true;
    const list = dirty.slice(0, 5).join(", ");
    const suffix = dirty.length > 5 ? ` (+${dirty.length - 5} more)` : "";
    await confirmAction({
      title: "Unsaved edits open",
      body: `Save or discard your edits in ${list}${suffix} before rejecting agent changes.`,
      confirmLabel: "OK",
    });
    return false;
  }

  private async handleAcceptHunk(hunkId: string): Promise<void> {
    const path = this.selectedPath;
    if (!path || this.activeDiff?.path !== path) return;
    try {
      const res = await this.client.accept(path, [hunkId]);
      if (!res) return;
      this.inlineNotice = null;
      await this.reloadAll();
    } catch (err) {
      await this.handleMutationError(err, path);
    }
  }

  private async handleAcceptFile(relPath: string): Promise<void> {
    if (this.activeDiff?.path !== relPath) return;
    try {
      const res = await this.client.accept(relPath);
      if (!res) return;
      this.inlineNotice = null;
      await this.reloadAll();
    } catch (err) {
      await this.handleMutationError(err, relPath);
    }
  }

  private async handleAcceptAll(): Promise<void> {
    if (this.files.length === 0) return;
    try {
      const res = await this.client.accept();
      if (!res) return;
      this.inlineNotice = null;
      this.cb.onShowToast("Accepted all pending changes");
      await this.reloadAll();
    } catch (err) {
      this.cb.onShowToast(formatError(err), true);
    }
  }

  private async handleRejectHunk(hunkId: string): Promise<void> {
    const path = this.selectedPath;
    if (!path || this.activeDiff?.path !== path) return;
    // Capture before any await: a session switch during the dirty-editor
    // prompt must not send this hunk's reject to the newly active session.
    const epoch = this.client.getEpoch();
    const expectedHash = this.activeDiff.newHash;
    if (!(await this.guardCleanEditors([path]))) return;
    if (this.client.getEpoch() !== epoch) return;
    try {
      const res = await this.client.reject(path, [hunkId], expectedHash);
      if (!res || this.client.getEpoch() !== epoch) return;
      this.pushUndoToast({
        seq: res.seq,
        count: res.count,
        paths: res.paths,
        label: `Rejected hunk in ${path}`,
      });
      await this.reloadAll();
    } catch (err) {
      await this.handleMutationError(err, path);
    }
  }

  private async handleRejectFile(relPath: string): Promise<void> {
    if (this.activeDiff?.path !== relPath) return;
    const epoch = this.client.getEpoch();
    const expectedHash = this.activeDiff.newHash;
    if (!(await this.guardCleanEditors([relPath]))) return;
    if (this.client.getEpoch() !== epoch) return;
    const ok = await confirmAction({
      title: `Reject changes in ${relPath}?`,
      body: `This reverts all pending agent edits in ${relPath}. You can undo it immediately afterward.`,
      confirmLabel: "Reject file",
      danger: true,
    });
    if (!ok || this.client.getEpoch() !== epoch) return;
    try {
      const res = await this.client.reject(relPath, undefined, expectedHash);
      if (!res || this.client.getEpoch() !== epoch) return;
      this.pushUndoToast({
        seq: res.seq,
        count: res.count,
        paths: res.paths,
        label: `Rejected ${relPath}`,
      });
      await this.reloadAll();
    } catch (err) {
      await this.handleMutationError(err, relPath);
    }
  }

  private async handleRejectTurn(turn: ChangeTurn): Promise<void> {
    if (!turn.canReject) return;
    const epoch = this.client.getEpoch();
    if (!(await this.guardCleanEditors(turn.files))) return;
    if (this.client.getEpoch() !== epoch) return;
    const preview = turn.files.slice(0, 6).join("\n");
    const extra = turn.files.length > 6 ? `\n…and ${turn.files.length - 6} more` : "";
    const ok = await confirmAction({
      title: `Reject Turn ${turn.turn}?`,
      body: `Reverts ${turn.files.length} file${turn.files.length === 1 ? "" : "s"}:\n${preview}${extra}`,
      confirmLabel: "Reject turn",
      danger: true,
    });
    if (!ok || this.client.getEpoch() !== epoch) return;
    try {
      const res = await this.client.rejectTurn(turn.turn);
      if (!res || this.client.getEpoch() !== epoch) return;
      this.pushUndoToast({
        seq: res.seq,
        count: res.count,
        paths: res.paths,
        label: `Rejected Turn ${turn.turn} (${res.paths.length} file${res.paths.length === 1 ? "" : "s"})`,
      });
      await this.reloadAll();
    } catch (err) {
      await this.handleMutationError(err, turn.files[0] ?? "");
    }
  }

  private async handleMutationError(err: unknown, path: string): Promise<void> {
    if (isChangesConflictError(err)) {
      this.conflictPath = path;
      this.inlineNotice = null;
      this.renderBanner();
      return;
    }
    if (isChangesStaleError(err)) {
      this.inlineNotice = "Changes updated while you were reviewing; refreshed diff.";
      await this.reloadAll();
      return;
    }
    if (isTurnActiveError(err)) {
      this.inlineNotice = "This file is being edited by an active turn. Try again when the edit finishes.";
      this.renderBanner();
      return;
    }
    this.cb.onShowToast(formatError(err), true);
  }

  private pushUndoToast(entry: RejectUndoEntry): void {
    this.undoStack.push(entry);
    if (this.undoStack.length > 6) {
      this.undoStack.shift();
    }
    this.renderToasts();
  }

  private async performUndoReject(entry: RejectUndoEntry): Promise<void> {
    if (this.undoStack[this.undoStack.length - 1]?.seq !== entry.seq) {
      this.cb.onShowToast("Undo the most recent rejection first.", true);
      return;
    }
    // Undo seqs are session-scoped; setContext clears undoStack, so abort if
    // the session changed while the dirty-editor prompt was open.
    const epoch = this.client.getEpoch();
    if (!(await this.guardCleanEditors(entry.paths))) return;
    if (this.client.getEpoch() !== epoch) return;
    if (this.undoingSeqs.has(entry.seq)) return;
    if (this.undoStack[this.undoStack.length - 1]?.seq !== entry.seq) {
      this.cb.onShowToast("Undo the most recent rejection first.", true);
      return;
    }
    this.undoingSeqs.add(entry.seq);
    try {
      const res = await this.client.undo(entry.seq, entry.count);
      if (!res || this.client.getEpoch() !== epoch) return;
      this.undoStack = this.undoStack.filter((item) => item.seq !== entry.seq);
      this.renderToasts();
      this.cb.onShowToast(`Restored ${res.paths.join(", ")}`);
      await this.reloadAll();
    } catch (err) {
      if (isTurnActiveError(err)) {
        this.inlineNotice = "Cannot undo while an active turn is editing this file; try again shortly.";
        this.renderBanner();
        return;
      }
      this.undoStack = this.undoStack.filter((item) => item.seq !== entry.seq);
      this.renderToasts();
      this.cb.onShowToast(formatError(err), true);
    } finally {
      this.undoingSeqs.delete(entry.seq);
    }
  }

  private async handleExpandGap(
    gapId: string,
    _oldStart: number,
    newStart: number,
    count: number,
  ): Promise<void> {
    const ref = this.client.getRef();
    const path = this.selectedPath;
    if (!ref || !path) return;
    const myEpoch = this.client.getEpoch();
    const myExpandSeq = ++this.expandSeq;
    try {
      const rd = await rpc.fsRead({ ref, path, offset: 0, length: MAX_EXPAND_READ_BYTES });
      if (myEpoch !== this.client.getEpoch() || myExpandSeq !== this.expandSeq || this.selectedPath !== path) {
        return;
      }
      if (rd.binary || rd.encoding !== "utf-8") {
        this.syncDiffView();
        return;
      }
      const allLines = (rd.text ?? "").split("\n");
      const slice = allLines.slice(Math.max(0, newStart - 1), Math.max(0, newStart - 1) + count);
      this.expandedGaps = { ...this.expandedGaps, [gapId]: slice };
      this.syncDiffView();
    } catch (err) {
      if (myEpoch === this.client.getEpoch() && this.selectedPath === path) {
        this.syncDiffView();
      }
      this.cb.onShowToast(formatError(err), true);
    }
  }

  private handleKeyDown(ev: KeyboardEvent): void {
    const target = ev.target as HTMLElement | null;
    if (target && (target.tagName === "INPUT" || target.tagName === "TEXTAREA" || target.tagName === "SELECT")) {
      return;
    }
    const onInteractiveEl = Boolean(
      target && (target.tagName === "BUTTON" || target.tagName === "A" || target.closest("button, a")),
    );
    const hunks = this.getCurrentHunks();
    if (ev.key === "j" && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
      ev.preventDefault();
      this.activeHunkIndex = stepHunkIndex(this.activeHunkIndex, 1, hunks.length);
      this.diffView.setActiveHunk(this.activeHunkIndex, true);
    } else if (ev.key === "k" && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
      ev.preventDefault();
      this.activeHunkIndex = stepHunkIndex(this.activeHunkIndex, -1, hunks.length);
      this.diffView.setActiveHunk(this.activeHunkIndex, true);
    } else if (ev.key === "a" && !ev.metaKey && !ev.ctrlKey && !ev.altKey && this.areHunkActionsEnabled()) {
      const h = hunks[this.activeHunkIndex];
      if (h?.id) {
        ev.preventDefault();
        void this.handleAcceptHunk(h.id);
      }
    } else if (ev.key === "r" && !ev.metaKey && !ev.ctrlKey && !ev.altKey && this.areHunkActionsEnabled()) {
      const h = hunks[this.activeHunkIndex];
      if (h?.id) {
        ev.preventDefault();
        void this.handleRejectHunk(h.id);
      }
    } else if (ev.key === "Enter" && !onInteractiveEl && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
      const h = hunks[this.activeHunkIndex];
      if (this.selectedPath) {
        ev.preventDefault();
        this.cb.onOpenFile(this.selectedPath, h ? Math.max(1, h.newStart) : undefined);
      }
    }
  }

  private getCurrentHunks() {
    if (this.source === "worktree") {
      return this.activeWorktreeFile?.hunks ?? [];
    }
    return this.activeDiff?.hunks ?? [];
  }

  private areHunkActionsEnabled(): boolean {
    return (
      this.source === "session" &&
      this.groupBy === "file" &&
      Boolean(this.activeDiff?.pending) &&
      !this.activeDiff?.binary &&
      !this.activeDiff?.tooLarge
    );
  }

  /**
   * Runs a DOM re-render while keeping keyboard focus inside the Changes tab
   * if `clearNode` detaches or hides the currently focused control. Never
   * steals focus from the filter input or from elements outside the Changes tab.
   */
  private preserveFocusAcrossRender(
    renderFn: () => void,
    preferredTarget?: () => HTMLElement | null,
  ): void {
    const root = this.rootEl;
    const activeEl = document.activeElement;
    const hadFocus = Boolean(
      root && activeEl && activeEl !== this.filterInput && root.contains(activeEl),
    );
    renderFn();
    if (!hadFocus || !root) return;
    const nextActive = document.activeElement;
    const trappedInHiddenDiff = Boolean(
      nextActive && this.diffView.root.hidden && this.diffView.root.contains(nextActive),
    );
    if (nextActive && root.contains(nextActive) && !trappedInHiddenDiff) return;
    const target =
      preferredTarget?.() ??
      root.querySelector<HTMLElement>(".sag-changes-file-row.is-selected") ??
      root.querySelector<HTMLElement>(".sag-changes-seg-btn.is-active") ??
      root;
    target.focus({ preventScroll: true });
  }

  private renderAll(): void {
    this.renderHeader();
    this.renderList();
    this.renderDetail();
    this.renderToasts();
  }

  private renderHeader(): void {
    if (!this.headerRowEl) return;
    const headerRowEl = this.headerRowEl;
    this.preserveFocusAcrossRender(
      () => {
        clearNode(headerRowEl);

        const seg = el("div", { className: "sag-changes-seg", attrs: { role: "tablist" } }, [
          btn(
            `Session (${this.files.length})`,
            `sag-changes-seg-btn${this.source === "session" ? " is-active" : ""}`,
            () => {
              if (this.source === "session") return;
              this.source = "session";
              this.selectedPath = null;
              this.inlineNotice = null;
              void this.reloadAll();
            },
          ),
          btn(
            "Worktree",
            `sag-changes-seg-btn${this.source === "worktree" ? " is-active" : ""}`,
            () => {
              if (this.source === "worktree") return;
              this.source = "worktree";
              this.selectedPath = null;
              this.inlineNotice = null;
              void this.reloadAll();
            },
            { title: "Read-only git diff HEAD plus untracked files" },
          ),
        ]);

        const controls = el("div", { className: "sag-changes-controls" });
        if (this.source === "session") {
          controls.appendChild(
            btn(
              this.groupBy === "file" ? "By file" : "By turn",
              "sag-changes-ctrl-btn",
              () => {
                this.groupBy = this.groupBy === "file" ? "turn" : "file";
                this.reconcileSelection();
                this.renderHeader();
                this.renderList();
                void this.loadSelectedSessionDiff();
              },
              { title: "Toggle grouping by file or by turn" },
            ),
          );
        } else {
          controls.appendChild(
            btn(
              "Refresh",
              "sag-changes-ctrl-btn",
              () => void this.reloadAll(),
              { title: "Re-run git diff HEAD" },
            ),
          );
        }

        controls.appendChild(
          btn(
            this.viewMode === "unified" ? "Unified" : "Split",
            "sag-changes-ctrl-btn",
            () => {
              this.viewMode = this.viewMode === "unified" ? "split" : "unified";
              this.renderHeader();
              this.syncDiffView();
            },
            { title: "Toggle unified or side-by-side split diff" },
          ),
        );

        if (this.source === "session" && this.files.length > 0) {
          controls.appendChild(
            btn(
              "Accept all",
              "sag-changes-ctrl-btn sag-diff-accept-btn",
              () => void this.handleAcceptAll(),
              { title: "Mark all pending session changes reviewed without touching disk" },
            ),
          );
        }

        headerRowEl.append(seg, controls);
      },
      () => headerRowEl.querySelector<HTMLElement>(".sag-changes-seg-btn.is-active"),
    );
  }

  private renderList(): void {
    if (!this.listEl) return;
    const listEl = this.listEl;
    this.preserveFocusAcrossRender(
      () => {
        this.renderListBody(listEl);
      },
      () => listEl.querySelector<HTMLElement>(".sag-changes-file-row.is-selected"),
    );
  }

  private renderListBody(listEl: HTMLElement): void {
    clearNode(listEl);

    if (this.loadingList) {
      listEl.appendChild(
        el("div", { className: "sag-changes-empty small text-secondary", text: "Loading changes…" }),
      );
      return;
    }
    if (this.hostUpgradeMessage) {
      listEl.appendChild(
        el("div", { className: "sag-changes-empty small text-warning", text: this.hostUpgradeMessage }),
      );
      return;
    }
    if (this.listError) {
      listEl.appendChild(
        el("div", { className: "sag-changes-empty small text-danger", text: this.listError }),
      );
      return;
    }

    if (this.source === "worktree") {
      if (!this.worktreeIsRepo) {
        listEl.appendChild(
          el("div", {
            className: "sag-changes-empty small text-secondary",
            text: "Not a Git repository.",
          }),
        );
        return;
      }
      const list = filterWorktreeFiles(this.worktreeFiles, this.filterText);
      if (list.length === 0) {
        listEl.appendChild(
          el("div", {
            className: "sag-changes-empty small text-secondary",
            text: this.worktreeFiles.length === 0 ? "Working tree is clean." : "No files match filter.",
          }),
        );
        return;
      }
      if (this.worktreeTruncated) {
        listEl.appendChild(
          el("div", {
            className: "sag-changes-trunc-note small text-warning",
            text: "Diff truncated to wire budget.",
          }),
        );
      }
      for (const wf of list) {
        listEl.appendChild(
          this.renderFileRow(
            wf.path,
            wf.status,
            wf.additions,
            wf.deletions,
            wf.path === this.selectedPath,
            () => {
              this.selectedPath = wf.path;
              this.activeWorktreeFile = wf;
              this.expandedGaps = {};
              this.activeHunkIndex = wf.hunks && wf.hunks.length > 0 ? 0 : -1;
              this.renderList();
              this.renderDetail();
            },
          ),
        );
      }
      return;
    }

    if (!this.snapshotsEnabled) {
      listEl.appendChild(
        el("div", {
          className: "sag-changes-empty small text-secondary",
          text: "Snapshots are disabled in settings. Enable sagittarius.snapshots.enabled to review agent edits.",
        }),
      );
      return;
    }

    if (this.groupBy === "turn") {
      const groups = groupFilesByTurn(this.turns, this.files, this.filterText);
      if (groups.length === 0) {
        listEl.appendChild(
          el("div", {
            className: "sag-changes-empty small text-secondary",
            text: "No file edits recorded in this chat yet.",
          }),
        );
        return;
      }
      for (const g of groups) {
        const rejectTurnBtn = btn(
          "Reject turn",
          "sag-diff-action-btn sag-diff-reject-btn",
          (ev) => {
            ev.stopPropagation();
            void this.handleRejectTurn(g.turn);
          },
          {
            title: g.turn.canReject
              ? `Revert all ${g.turn.files.length} file(s) changed in Turn ${g.turn.turn}`
              : "A later turn also changed these files; reject per hunk instead",
          },
        );
        rejectTurnBtn.disabled = !g.turn.canReject;

        const turnHdr = el("div", { className: "sag-changes-turn-hdr" }, [
          el("div", { className: "sag-changes-turn-title" }, [
            el("span", { className: "fw-semibold", text: `Turn ${g.turn.turn}` }),
            el("span", {
              className: "sag-changes-turn-label text-secondary",
              text: g.turn.label || "(prompt)",
              title: g.turn.label,
            }),
          ]),
          rejectTurnBtn,
        ]);
        listEl.appendChild(turnHdr);

        for (const f of g.files) {
          const isSel =
            this.selectedPath === f.path && this.selectedTurn === g.turn.turn;
          listEl.appendChild(
            this.renderFileRow(
              f.path,
              f.status,
              f.additions,
              f.deletions,
              isSel,
              () => {
                this.selectedPath = f.path;
                this.selectedTurn = g.turn.turn;
                this.renderList();
                void this.loadSelectedSessionDiff();
              },
            ),
          );
        }
      }
      return;
    }

    const filtered = filterChangeFiles(this.files, this.filterText);
    if (filtered.length === 0) {
      listEl.appendChild(
        el("div", {
          className: "sag-changes-empty small text-secondary",
          text:
            this.files.length === 0
              ? "No pending agent changes in this chat."
              : "No files match filter.",
        }),
      );
      return;
    }
    for (const f of filtered) {
      listEl.appendChild(
        this.renderFileRow(
          f.path,
          f.status,
          f.additions,
          f.deletions,
          f.path === this.selectedPath,
          () => {
            this.selectedPath = f.path;
            this.selectedTurn = null;
            this.renderList();
            void this.loadSelectedSessionDiff();
          },
        ),
      );
    }
  }

  private renderFileRow(
    relPath: string,
    status: string,
    additions: number,
    deletions: number,
    selected: boolean,
    onSelect: () => void,
  ): HTMLElement {
    const code =
      status === "added"
        ? "A"
        : status === "deleted"
          ? "D"
          : status === "renamed"
            ? "R"
            : "M";
    const row = el(
      "button",
      {
        className: `sag-changes-file-row${selected ? " is-selected" : ""}`,
        attrs: {
          type: "button",
          role: "option",
          "aria-selected": String(selected),
          title: relPath,
        },
      },
      [
        el("span", {
          className: `sag-changes-status sag-changes-status-${status}`,
          text: code,
        }),
        el("span", { className: "sag-changes-file-path font-monospace", text: relPath }),
        el("span", { className: "sag-changes-file-stat font-monospace" }, [
          el("span", { className: "sag-stat-add", text: `+${additions}` }),
          el("span", { className: "sag-stat-del", text: ` −${deletions}` }),
        ]),
      ],
    );
    row.addEventListener("click", onSelect);
    return row;
  }

  private renderDetail(): void {
    this.renderDetailHeader();
    this.renderBanner();
    this.syncDiffView();
  }

  private renderDetailHeader(): void {
    if (!this.detailHeaderEl) return;
    const detailHeaderEl = this.detailHeaderEl;
    this.preserveFocusAcrossRender(() => {
      clearNode(detailHeaderEl);
      if (!this.selectedPath) return;

      const path = this.selectedPath;
      const rightBtns = el("div", { className: "sag-changes-detail-actions" });
      rightBtns.appendChild(
        btn(
          "Open file",
          "sag-diff-action-btn",
          () => this.cb.onOpenFile(path),
          { title: `Open ${path} in editor` },
        ),
      );
      if (this.source === "session" && this.groupBy === "file" && this.activeDiff?.pending) {
        rightBtns.appendChild(
          btn(
            "Accept file",
            "sag-diff-action-btn sag-diff-accept-btn",
            () => void this.handleAcceptFile(path),
            { title: `Mark ${path} reviewed without touching disk` },
          ),
        );
        if (!this.activeDiff.tooLarge) {
          rightBtns.appendChild(
            btn(
              "Reject file",
              "sag-diff-action-btn sag-diff-reject-btn",
              () => void this.handleRejectFile(path),
              { title: `Revert all pending edits in ${path}` },
            ),
          );
        }
      } else if (this.source === "worktree") {
        rightBtns.appendChild(
          el("span", {
            className: "badge text-bg-secondary",
            text: "Read-only",
            title: "Git worktree diff is read-only",
          }),
        );
      }

      detailHeaderEl.append(
        el("span", { className: "sag-changes-detail-path font-monospace", text: path, title: path }),
        rightBtns,
      );
    });
  }

  private renderBanner(): void {
    if (!this.bannerEl) return;
    const bannerEl = this.bannerEl;
    this.preserveFocusAcrossRender(() => {
      clearNode(bannerEl);
      if (this.conflictPath) {
        const cPath = this.conflictPath;
        bannerEl.hidden = false;
        bannerEl.append(
          el("span", {
            text: `This file (${cPath}) changed on disk since the agent wrote it.`,
          }),
          el("span", { className: "d-inline-flex gap-2 ms-2" }, [
            btn("Reload diff", "sag-diff-action-btn", () => {
              this.conflictPath = null;
              void this.reloadAll();
            }),
            btn("Open file", "sag-diff-action-btn", () => this.cb.onOpenFile(cPath)),
          ]),
        );
        return;
      }
      if (this.inlineNotice) {
        bannerEl.hidden = false;
        bannerEl.append(
          el("span", { text: this.inlineNotice }),
          btn("Dismiss", "sag-diff-action-btn ms-2", () => {
            this.inlineNotice = null;
            this.renderBanner();
          }),
        );
        return;
      }
      bannerEl.hidden = true;
    });
  }

  private syncDiffView(): void {
    if (!this.diffHostEl) return;
    const diffHostEl = this.diffHostEl;
    this.preserveFocusAcrossRender(() => {
      this.syncDiffViewBody(diffHostEl);
    });
  }

  private syncDiffViewBody(diffHostEl: HTMLElement): void {
    const existingPlaceholder = diffHostEl.querySelector(".sag-changes-placeholder");
    if (existingPlaceholder) existingPlaceholder.remove();

    const showPlaceholder = (msg: string): void => {
      this.diffView.root.hidden = true;
      diffHostEl.appendChild(
        el("div", { className: "sag-changes-placeholder small text-secondary", text: msg }),
      );
    };

    if (this.loadingDiff) {
      showPlaceholder("Loading diff…");
      return;
    }
    if (!this.selectedPath) {
      showPlaceholder(
        this.source === "worktree"
          ? "Select a file to inspect its git worktree diff."
          : "Select a changed file to review hunks.",
      );
      return;
    }

    if (this.source === "worktree") {
      const wf = this.activeWorktreeFile;
      if (!wf) {
        showPlaceholder("No diff available.");
        return;
      }
      if (wf.binary) {
        showPlaceholder("Binary file changed. Line diff unavailable.");
        return;
      }
      if (wf.tooLarge) {
        showPlaceholder("Diff too large to render. Open the file directly.");
        return;
      }
      const hunks = wf.hunks ?? [];
      if (hunks.length === 0) {
        showPlaceholder("No line changes.");
        return;
      }
      this.diffView.root.hidden = false;
      this.diffView.setData({
        path: wf.path,
        hunks,
        viewMode: this.viewMode,
        actionsEnabled: false,
        activeHunkIndex: this.activeHunkIndex,
        expandedGaps: this.expandedGaps,
      });
      return;
    }

    const d = this.activeDiff;
    if (!d) {
      showPlaceholder("No diff available.");
      return;
    }
    if (d.tooLarge) {
      showPlaceholder("File exceeds the snapshot size limit, so diff and reject are unavailable. Use Open file to inspect.");
      return;
    }
    if (d.binary) {
      showPlaceholder("Binary file changed. Line diff unavailable. Use Reject file to restore prior bytes.");
      return;
    }
    const hunks = d.hunks ?? [];
    if (hunks.length === 0) {
      showPlaceholder("No pending line changes for this file.");
      return;
    }

    this.diffView.root.hidden = false;
    this.diffView.setData({
      path: d.path,
      hunks,
      viewMode: this.viewMode,
      actionsEnabled: this.areHunkActionsEnabled(),
      activeHunkIndex: this.activeHunkIndex,
      expandedGaps: this.expandedGaps,
    });
  }

  private renderToasts(): void {
    if (!this.toastStackEl) return;
    const toastStackEl = this.toastStackEl;
    this.preserveFocusAcrossRender(() => {
      clearNode(toastStackEl);
      for (const item of this.undoStack) {
        const toast = el("div", { className: "sag-changes-toast" }, [
          el("span", { text: item.label }),
          btn(
            "Undo",
            "sag-diff-action-btn",
            () => void this.performUndoReject(item),
            { title: "Revert this rejection (Cmd/Ctrl+Z)" },
          ),
          btn("×", "sag-diff-action-btn", () => {
            this.undoStack = this.undoStack.filter((e) => e.seq !== item.seq);
            this.renderToasts();
          }),
        ]);
        toastStackEl.appendChild(toast);
      }
    });
  }
}
