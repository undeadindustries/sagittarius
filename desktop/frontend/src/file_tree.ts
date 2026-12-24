import { clearNode, el, formatError, isIMEComposing, setTextIfChanged } from "./dom.ts";
import { renderEntryIcon, renderPanelIcon } from "./file_icons.ts";
import { joinRelPath, parentDirRel, splitBaseAndExt, validateEntryName } from "./file_naming.ts";
import type { WorkspaceFSClient } from "./fs_client.ts";
import {
  TREE_ROW_HEIGHT_PX,
  TreeModel,
  computeVirtualSlice,
  type VisibleTreeRow,
} from "./tree_model.ts";

const LOADING_INDICATOR_DELAY_MS = 150;
const TYPEAHEAD_RESET_MS = 700;
const DRAG_HOVER_EXPAND_MS = 800;
export const INTERNAL_TREE_DND_MIME = "application/x-sagittarius-tree";

export interface FileTreeCallbacks {
  isMac: boolean;
  onOpenFile(relPath: string, pin: boolean): void;
  onExpandedChange?(expandedPaths: string[]): void;
  onContextMenu?(ev: MouseEvent, targetPath: string, selectedRoots: string[]): void;
  onRequestNewItem?(parentDirRel: string, kind: "file" | "dir"): void;
  onRequestRename?(relPath: string): void;
  onRequestDelete?(selectedRoots: string[]): void;
  onInternalDrop?(sourcePaths: string[], destDirRel: string, copy: boolean): void;
  onClipboardAction?(action: "cut" | "copy" | "paste", targetDirRel: string, selectedRoots: string[]): void;
  onCopyPathShortcut?(relative: boolean): void;
  onRevealShortcut?(): void;
  onDirsRefreshed?(): void;
}

interface StatusRowRefs {
  textEl: HTMLSpanElement;
  retryBtn: HTMLButtonElement | null;
  rowPath: string;
}

interface EntryRowRefs {
  chevronSlot: HTMLSpanElement;
  iconSlot: HTMLSpanElement;
  nameEl: HTMLSpanElement;
  hoverActions: HTMLSpanElement;
  newFileBtn: HTMLButtonElement;
  newFolderBtn: HTMLButtonElement;
  badgeEl: HTMLSpanElement;
  lastChevronKey: string;
  lastIconKey: string;
}

/**
 * Virtualized, keyboard-navigable WAI-ARIA `role="tree"` component supporting
 * 100k+ entries at 60fps, lazy per-folder loading, git decorations, multi-select,
 * hover folder actions, internal drag-and-drop (`application/x-sagittarius-tree`),
 * and OS drop target attributes (`data-file-drop-target`).
 */
export class FileTree {
  public readonly model = new TreeModel();

  private readonly hostEl: HTMLElement;
  private readonly fsClient: WorkspaceFSClient;
  private readonly cb: FileTreeCallbacks;

  private readonly rootTitleEl: HTMLSpanElement;
  private readonly scrollEl: HTMLDivElement;
  private readonly topSpacerEl: HTMLDivElement;
  private readonly rowsHostEl: HTMLDivElement;
  private readonly bottomSpacerEl: HTMLDivElement;
  private readonly rowDomCache = new Map<string, HTMLElement>();
  private readonly statusRowRefs = new WeakMap<HTMLElement, StatusRowRefs>();
  private readonly entryRowRefs = new WeakMap<HTMLElement, EntryRowRefs>();

  private workspaceLabel = "Workspace";
  private workspaceFullTitle = "";
  private inlineEditor: {
    mode: "create" | "rename";
    parentRel: string;
    renameTarget: string | null;
    rowEl: HTMLElement;
    inputEl: HTMLInputElement;
    cancelFn: () => void;
  } | null = null;

  private typeaheadBuf = "";
  private typeaheadTimer: ReturnType<typeof setTimeout> | null = null;
  private dragHoverTimer: ReturnType<typeof setTimeout> | null = null;
  private dragHoverDir: string | null = null;
  private rafScheduled = false;
  private repositioningInline = false;

  constructor(hostEl: HTMLElement, fsClient: WorkspaceFSClient, cb: FileTreeCallbacks) {
    this.hostEl = hostEl;
    this.fsClient = fsClient;
    this.cb = cb;

    clearNode(this.hostEl);

    this.rootTitleEl = el("span", {
      className: "sag-tree-root-label",
      text: this.workspaceLabel,
    });

    const refreshBtn = this.makeHeaderBtn("refresh", "Refresh Explorer", () => {
      void this.refreshAllExpanded();
    });
    const newFileBtn = this.makeHeaderBtn("new-file", "New File…", () => {
      this.cb.onRequestNewItem?.(this.activeTargetFolder(), "file");
    });
    const newFolderBtn = this.makeHeaderBtn("new-folder", "New Folder…", () => {
      this.cb.onRequestNewItem?.(this.activeTargetFolder(), "dir");
    });
    const collapseBtn = this.makeHeaderBtn("collapse-all", "Collapse Folders", () => {
      this.model.collapseAll();
      this.cb.onExpandedChange?.([]);
      this.scheduleRender();
    });

    const rootHeader = el(
      "div",
      {
        className: "sag-tree-root-header",
        attrs: {
          "data-file-drop-target": "",
          "data-fs-path": "",
        },
      },
      [
        this.rootTitleEl,
        el("div", { className: "sag-tree-root-actions" }, [
          refreshBtn,
          newFileBtn,
          newFolderBtn,
          collapseBtn,
        ]),
      ],
    );
    this.wireRootDropZone(rootHeader);

    this.topSpacerEl = el("div", { className: "sag-tree-spacer", attrs: { "aria-hidden": "true" } });
    this.rowsHostEl = el("div", { className: "sag-tree-rows" });
    this.bottomSpacerEl = el("div", { className: "sag-tree-spacer", attrs: { "aria-hidden": "true" } });

    this.scrollEl = el(
      "div",
      {
        className: "sag-tree-scroll",
        attrs: {
          role: "tree",
          "aria-label": "Project files",
          "aria-multiselectable": "true",
          tabindex: "0",
          "data-file-drop-target": "",
          "data-fs-path": "",
        },
      },
      [this.topSpacerEl, this.rowsHostEl, this.bottomSpacerEl],
    );
    this.wireRootDropZone(this.scrollEl);

    this.scrollEl.addEventListener("scroll", () => {
      this.scheduleRender();
    }, { passive: true });

    this.scrollEl.addEventListener("contextmenu", (ev) => {
      if (ev.target === this.scrollEl || ev.target === this.bottomSpacerEl) {
        ev.preventDefault();
        this.cb.onContextMenu?.(ev, "", []);
      }
    });

    this.wireKeyboard();
    this.hostEl.append(rootHeader, this.scrollEl);
  }

  public hasFocus(): boolean {
    const active = document.activeElement;
    return active instanceof Node && this.scrollEl.contains(active) && !this.inlineEditor;
  }

  public focus(): void {
    this.scrollEl.focus({ preventScroll: true });
  }

  public setWorkspaceHeader(label: string, fullPath: string): void {
    this.workspaceLabel = label || "Workspace";
    this.workspaceFullTitle = fullPath;
    this.rootTitleEl.textContent = this.workspaceLabel;
    this.rootTitleEl.title = this.workspaceFullTitle;
  }

  /** Resets tree state for a newly activated workspace and loads root + persisted expanded folders. */
  public async loadWorkspace(expandedDirs: readonly string[]): Promise<void> {
    this.cancelInlineEdit();
    this.model.reset();
    this.model.setExpandedPaths(expandedDirs);
    this.clearRowDomCache();
    this.scheduleRender();

    const reqEpoch = this.fsClient.epoch();
    const rootOk = await this.loadDirectory("", true);
    if (!rootOk || reqEpoch !== this.fsClient.epoch()) {
      return;
    }
    // Load persisted expanded folders concurrently with bounded fan-out (4).
    const queue = [...expandedDirs];
    const workers = Array.from({ length: Math.min(4, queue.length) }, async () => {
      while (queue.length > 0 && reqEpoch === this.fsClient.epoch()) {
        const next = queue.shift();
        if (next !== undefined) {
          await this.loadDirectory(next, true);
        }
      }
    });
    await Promise.all(workers);
    if (reqEpoch === this.fsClient.epoch()) {
      void this.refreshGitDecorations();
    }
  }

  public async refreshAllExpanded(): Promise<void> {
    const dirs = ["", ...this.model.getExpandedPaths()];
    const queue = [...dirs];
    const workers = Array.from({ length: Math.min(4, queue.length) }, async () => {
      while (queue.length > 0) {
        const d = queue.shift();
        if (d !== undefined) {
          await this.loadDirectory(d, true);
        }
      }
    });
    await Promise.all(workers);
    this.cb.onDirsRefreshed?.();
    void this.refreshGitDecorations();
  }

  public async refreshDirsForPaths(changedRelPaths: readonly string[]): Promise<void> {
    const dirs = new Set<string>([""]);
    for (const rel of changedRelPaths) {
      const idx = rel.lastIndexOf("/");
      const parent = idx > 0 ? rel.slice(0, idx) : "";
      if (parent === "" || this.model.isExpanded(parent)) {
        dirs.add(parent);
      }
    }
    for (const d of dirs) {
      await this.loadDirectory(d, true);
    }
    this.cb.onDirsRefreshed?.();
    void this.refreshGitDecorations();
  }

  public async refreshGitDecorations(): Promise<void> {
    try {
      const gs = await this.fsClient.gitStatus();
      if (!gs) return;
      this.model.setGitStatus(!gs.isRepo ? [] : gs.entries ?? []);
      this.scheduleRender();
    } catch {
      // Non-fatal: leave tree usable even if git status fails.
    }
  }

  private findVisibleEntryRow(relPath: string): VisibleTreeRow | undefined {
    const rows = this.model.visibleRows();
    return (
      rows.find((r) => r.rowKind === "entry" && r.path === relPath) ??
      rows.find((r) => r.rowKind === "entry" && Boolean(r.compactChain?.includes(relPath)))
    );
  }

  /** Expands every ancestor folder of `relPath`, scrolls it into view, and selects it. */
  public async revealPath(relPath: string): Promise<void> {
    const clean = relPath.replace(/^\/+|\/+$/g, "");
    if (!clean) {
      this.scrollEl.scrollTop = 0;
      this.focus();
      return;
    }
    const parts = clean.split("/");
    let cur = "";
    for (let i = 0; i < parts.length - 1; i++) {
      const seg = parts[i];
      if (!seg) continue;
      cur = cur ? `${cur}/${seg}` : seg;
      this.model.setExpanded(cur, true);
      if (!this.model.hasLoadedDir(cur)) {
        await this.loadDirectory(cur, true);
      }
    }
    this.cb.onExpandedChange?.(this.model.getExpandedPaths());
    const matched = this.findVisibleEntryRow(clean);
    const selectTarget = matched?.path ?? clean;
    this.model.selectSingle(selectTarget);
    this.renderNow();
    this.scrollPathIntoView(selectTarget);
  }

  public activeTargetFolder(): string {
    const focused = this.model.getFocusedPath();
    if (!focused) return "";
    const row = this.model.visibleRows().find((r) => r.path === focused);
    if (!row) return "";
    if (row.isExpandable) return row.path;
    return row.parentPath;
  }

  public hasActiveInlineEdit(): boolean {
    return this.inlineEditor !== null;
  }

  public cancelInlineEdit(): boolean {
    if (!this.inlineEditor) return false;
    const fn = this.inlineEditor.cancelFn;
    fn();
    return true;
  }

  /**
   * Opens an inline input row inside `parentDirRel` to create a new file or
   * folder (supporting nested paths like `sub/file.ts`), validating live.
   */
  public async beginInlineCreate(
    parentDirRelInput: string,
    kind: "file" | "dir",
    isWindowsHost: boolean,
    onCommit: (createdRelPath: string) => Promise<boolean>,
  ): Promise<void> {
    this.cancelInlineEdit();
    const cleanParent = parentDirRelInput.replace(/^\/+|\/+$/g, "");
    if (cleanParent) {
      this.model.setUncompactTemporarily(cleanParent, true);
      await this.revealPath(cleanParent);
      this.model.setExpanded(cleanParent, true);
      if (!this.model.hasLoadedDir(cleanParent)) {
        await this.loadDirectory(cleanParent, true);
      }
      this.cb.onExpandedChange?.(this.model.getExpandedPaths());
    }
    this.renderNow();

    const parentRow = cleanParent ? this.findVisibleEntryRow(cleanParent) : undefined;
    const anchorParentKey = parentRow ? `row:${parentRow.path}` : "";
    const depth = parentRow ? parentRow.depth + 1 : 1;
    const siblings = this.model.getSiblingNames(cleanParent);
    const input = el("input", {
      className: "sag-tree-inline-input",
      attrs: {
        type: "text",
        placeholder: kind === "dir" ? "folder-name" : "filename.ext",
        "aria-label": kind === "dir" ? "New folder name" : "New file name",
        spellcheck: "false",
        autocomplete: "off",
      },
    });
    const errTip = el("span", { className: "sag-tree-inline-error" });
    const inlineRow = el(
      "div",
      { className: "sag-tree-inline-row" },
      [
        renderEntryIcon("", kind === "dir" ? "dir" : "file"),
        input,
        errTip,
      ],
    );
    inlineRow.style.paddingLeft = `${(depth - 1) * 12 + 20}px`;

    // Insert right after parent folder row (or at top of root).
    const parentNode = anchorParentKey ? this.rowDomCache.get(anchorParentKey) : null;
    if (parentNode && parentNode.parentNode === this.rowsHostEl) {
      parentNode.after(inlineRow);
    } else {
      this.rowsHostEl.prepend(inlineRow);
    }

    let settled = false;
    let editorRef: typeof this.inlineEditor = null;
    const cleanup = () => {
      if (settled) return;
      settled = true;
      inlineRow.remove();
      if (cleanParent) {
        this.model.setUncompactTemporarily(cleanParent, false);
      }
      const isCurrent = this.inlineEditor === editorRef;
      if (isCurrent) {
        this.inlineEditor = null;
      }
      this.scheduleRender();
      if (isCurrent) {
        this.focus();
      }
    };

    const tryCommit = async () => {
      if (settled) return;
      const val = input.value.trim();
      if (!val) {
        cleanup();
        return;
      }
      const vErr = validateEntryName(val, {
        allowSlashes: true,
        isWindowsHost,
        existingSiblings: siblings,
      });
      if (vErr) {
        errTip.textContent = vErr;
        input.classList.add("is-invalid");
        return;
      }
      settled = true;
      input.disabled = true;
      const fullRel = joinRelPath(cleanParent, val);
      const ok = await onCommit(fullRel);
      inlineRow.remove();
      if (cleanParent) {
        this.model.setUncompactTemporarily(cleanParent, false);
      }
      const isCurrent = this.inlineEditor === editorRef;
      if (isCurrent) {
        this.inlineEditor = null;
      }
      this.scheduleRender();
      if (!ok && isCurrent) {
        this.focus();
      }
    };

    input.addEventListener("input", () => {
      const val = input.value.trim();
      if (!val) {
        errTip.textContent = "";
        input.classList.remove("is-invalid");
        return;
      }
      const vErr = validateEntryName(val, {
        allowSlashes: true,
        isWindowsHost,
        existingSiblings: siblings,
      });
      errTip.textContent = vErr ?? "";
      input.classList.toggle("is-invalid", Boolean(vErr));
    });

    input.addEventListener("keydown", (ev) => {
      ev.stopPropagation();
      if (isIMEComposing(ev)) return;
      if (ev.key === "Enter") {
        ev.preventDefault();
        void tryCommit();
      } else if (ev.key === "Escape") {
        ev.preventDefault();
        cleanup();
      }
    });
    input.addEventListener("blur", () => {
      if (this.repositioningInline) return;
      void tryCommit();
    });

    editorRef = {
      mode: "create",
      parentRel: cleanParent,
      renameTarget: null,
      rowEl: inlineRow,
      inputEl: input,
      cancelFn: cleanup,
    };
    this.inlineEditor = editorRef;
    input.focus();
  }

  /**
   * Opens an inline rename editor on `relPath`, pre-selecting the base name
   * without the file extension.
   */
  public async beginInlineRename(
    relPath: string,
    isWindowsHost: boolean,
    onCommit: (newRelPath: string) => Promise<boolean>,
  ): Promise<void> {
    this.cancelInlineEdit();
    const clean = relPath.replace(/^\/+|\/+$/g, "");
    if (!clean) return;
    this.model.setUncompactTemporarily(clean, true);
    await this.revealPath(clean);

    const parent = parentDirRel(clean);
    const currentName = clean.includes("/") ? clean.slice(clean.lastIndexOf("/") + 1) : clean;
    const siblings = this.model.getSiblingNames(parent);
    const targetRow = this.model.visibleRows().find((r) => r.path === clean && r.rowKind === "entry");
    const targetNode = this.rowDomCache.get(`row:${clean}`);
    if (!targetNode) {
      this.model.setUncompactTemporarily(clean, false);
      this.scheduleRender();
      return;
    }

    const depth = targetRow?.depth ?? clean.split("/").length;
    const entryKind = this.model.getEntryKind(clean) ?? "file";
    const input = el("input", {
      className: "sag-tree-inline-input",
      attrs: {
        type: "text",
        value: currentName,
        "aria-label": `Rename ${currentName}`,
        spellcheck: "false",
        autocomplete: "off",
      },
    });
    input.value = currentName;
    const errTip = el("span", { className: "sag-tree-inline-error" });
    const inlineRow = el(
      "div",
      { className: "sag-tree-inline-row" },
      [renderEntryIcon(currentName, entryKind), input, errTip],
    );
    inlineRow.style.paddingLeft = `${(depth - 1) * 12 + 20}px`;

    targetNode.hidden = true;
    targetNode.after(inlineRow);

    let settled = false;
    let editorRef: typeof this.inlineEditor = null;
    const cleanup = () => {
      if (settled) return;
      settled = true;
      inlineRow.remove();
      targetNode.hidden = false;
      this.model.setUncompactTemporarily(clean, false);
      const isCurrent = this.inlineEditor === editorRef;
      if (isCurrent) {
        this.inlineEditor = null;
      }
      this.scheduleRender();
      if (isCurrent) {
        this.focus();
      }
    };

    const tryCommit = async () => {
      if (settled) return;
      const val = input.value.trim();
      if (!val || val === currentName) {
        cleanup();
        return;
      }
      const vErr = validateEntryName(val, {
        allowSlashes: false,
        isWindowsHost,
        existingSiblings: siblings,
        currentName,
      });
      if (vErr) {
        errTip.textContent = vErr;
        input.classList.add("is-invalid");
        return;
      }
      settled = true;
      input.disabled = true;
      const nextRel = joinRelPath(parent, val);
      const ok = await onCommit(nextRel);
      inlineRow.remove();
      targetNode.hidden = false;
      this.model.setUncompactTemporarily(clean, false);
      const isCurrent = this.inlineEditor === editorRef;
      if (isCurrent) {
        this.inlineEditor = null;
      }
      this.scheduleRender();
      if (isCurrent && (ok || !ok)) {
        this.focus();
      }
    };

    input.addEventListener("input", () => {
      const val = input.value.trim();
      const vErr = validateEntryName(val, {
        allowSlashes: false,
        isWindowsHost,
        existingSiblings: siblings,
        currentName,
      });
      errTip.textContent = vErr ?? "";
      input.classList.toggle("is-invalid", Boolean(vErr));
    });

    input.addEventListener("keydown", (ev) => {
      ev.stopPropagation();
      if (isIMEComposing(ev)) return;
      if (ev.key === "Enter") {
        ev.preventDefault();
        void tryCommit();
      } else if (ev.key === "Escape") {
        ev.preventDefault();
        cleanup();
      }
    });
    input.addEventListener("blur", () => {
      if (this.repositioningInline) return;
      void tryCommit();
    });

    editorRef = {
      mode: "rename",
      parentRel: parent,
      renameTarget: clean,
      rowEl: inlineRow,
      inputEl: input,
      cancelFn: cleanup,
    };
    this.inlineEditor = editorRef;
    input.focus();
    const { stem } = entryKind === "dir" ? { stem: currentName } : splitBaseAndExt(currentName);
    input.setSelectionRange(0, stem.length);
  }

  private async toggleDirectory(row: VisibleTreeRow): Promise<void> {
    if (!row.isExpandable) return;
    const nextOpen = !row.expanded;
    const chainRoot = row.compactChain?.[0];
    if (!nextOpen && row.compactChain && row.compactChain.length > 1 && chainRoot) {
      this.model.setExpanded(chainRoot, false);
      if (this.model.getFocusedPath() === row.path || this.model.isSelected(row.path)) {
        this.model.selectSingle(chainRoot);
      }
      this.cb.onExpandedChange?.(this.model.getExpandedPaths());
      this.scheduleRender();
      return;
    }

    const reqEpoch = this.fsClient.epoch();
    this.model.setExpanded(row.path, nextOpen);
    this.scheduleRender();
    if (nextOpen) {
      let cur = row.path;
      if (!this.model.hasLoadedDir(cur)) {
        await this.loadDirectory(cur, false);
      }
      if (reqEpoch !== this.fsClient.epoch()) return;
      // Auto-expand single-child folder chains (up to 5 hops) for compact folders.
      for (let hop = 0; hop < 5; hop++) {
        const singleSub = this.model.getSingleChildSubdir(cur);
        if (!singleSub) break;
        this.model.setExpanded(singleSub, true);
        if (!this.model.hasLoadedDir(singleSub)) {
          await this.loadDirectory(singleSub, true);
        }
        if (reqEpoch !== this.fsClient.epoch()) return;
        cur = singleSub;
      }
      if (
        cur !== row.path &&
        (this.model.getFocusedPath() === row.path || this.model.isSelected(row.path))
      ) {
        const targetPath = this.findVisibleEntryRow(cur)?.path ?? cur;
        this.model.selectSingle(targetPath);
      }
    }
    this.cb.onExpandedChange?.(this.model.getExpandedPaths());
    this.scheduleRender();
  }

  private async loadDirectory(dirRel: string, silentSpinner: boolean): Promise<boolean> {
    const reqEpoch = this.fsClient.epoch();
    let timer: ReturnType<typeof setTimeout> | null = null;
    if (!silentSpinner) {
      timer = setTimeout(() => {
        if (reqEpoch !== this.fsClient.epoch()) return;
        this.model.markDirLoading(dirRel);
        this.scheduleRender();
      }, LOADING_INDICATOR_DELAY_MS);
    }
    try {
      const out = await this.fsClient.list(dirRel);
      if (timer !== null) clearTimeout(timer);
      if (!out || reqEpoch !== this.fsClient.epoch()) return false;
      this.model.setDirEntries(dirRel, out.res.entries ?? [], out.res.total, Boolean(out.res.truncated));
      this.scheduleRender();
      return true;
    } catch (err) {
      if (timer !== null) clearTimeout(timer);
      if (reqEpoch !== this.fsClient.epoch()) return false;
      this.model.setDirError(dirRel, formatError(err));
      this.scheduleRender();
      return false;
    }
  }

  public scheduleRender(): void {
    if (this.rafScheduled) return;
    this.rafScheduled = true;
    requestAnimationFrame(() => {
      this.rafScheduled = false;
      this.renderNow();
    });
  }

  public renderNow(): void {
    const rows = this.model.visibleRows();
    const slice = computeVirtualSlice(
      rows.length,
      this.scrollEl.scrollTop,
      this.scrollEl.clientHeight || 600,
    );

    this.topSpacerEl.style.height = `${slice.topSpacerPx}px`;
    this.bottomSpacerEl.style.height = `${slice.bottomSpacerPx}px`;

    const visibleSlice = rows.slice(slice.startIndex, slice.endIndex);
    const keepKeys = new Set(visibleSlice.map((r) => r.key));
    for (const [k, node] of this.rowDomCache) {
      if (!keepKeys.has(k)) {
        node.remove();
        this.rowDomCache.delete(k);
      }
    }

    // Reorder and patch visible rows in exact tree order.
    let cursor: ChildNode | null = this.rowsHostEl.firstChild;
    for (const row of visibleSlice) {
      let node = this.rowDomCache.get(row.key);
      if (!node) {
        node = this.createRowElement(row);
        this.rowDomCache.set(row.key, node);
      }
      this.patchRowElement(node, row);
      if (node !== cursor) {
        this.rowsHostEl.insertBefore(node, cursor);
      } else {
        cursor = cursor.nextSibling;
      }
    }

    // Keep any active inline Create / Rename editor anchored at its parent/target row.
    if (this.inlineEditor) {
      const ed = this.inlineEditor;
      const hadFocus = document.activeElement === ed.inputEl;
      const selStart = ed.inputEl.selectionStart;
      const selEnd = ed.inputEl.selectionEnd;
      this.repositioningInline = true;
      try {
        if (ed.mode === "rename" && ed.renameTarget) {
          const targetNode = this.rowDomCache.get(`row:${ed.renameTarget}`);
          if (targetNode && targetNode.parentNode === this.rowsHostEl) {
            targetNode.hidden = true;
            if (targetNode.nextSibling !== ed.rowEl) {
              targetNode.after(ed.rowEl);
            }
          }
        } else if (ed.mode === "create") {
          if (ed.parentRel) {
            const parentRow = this.findVisibleEntryRow(ed.parentRel);
            const parentNode = parentRow ? this.rowDomCache.get(`row:${parentRow.path}`) : null;
            if (parentNode && parentNode.parentNode === this.rowsHostEl && parentNode.nextSibling !== ed.rowEl) {
              parentNode.after(ed.rowEl);
            }
          } else if (this.rowsHostEl.firstChild !== ed.rowEl) {
            this.rowsHostEl.prepend(ed.rowEl);
          }
        }
      } finally {
        this.repositioningInline = false;
      }
      if (hadFocus && document.activeElement !== ed.inputEl) {
        ed.inputEl.focus({ preventScroll: true });
        if (selStart !== null && selEnd !== null) {
          ed.inputEl.setSelectionRange(selStart, selEnd);
        }
      }
    }

    // Sync WAI-ARIA aria-activedescendant on role="tree" to the focused treeitem.
    const focusedPath = this.model.getFocusedPath();
    const focusedNode = focusedPath ? this.rowDomCache.get(`row:${focusedPath}`) : undefined;
    if (focusedNode && focusedNode.id) {
      this.scrollEl.setAttribute("aria-activedescendant", focusedNode.id);
    } else {
      this.scrollEl.removeAttribute("aria-activedescendant");
    }
  }

  private clearRowDomCache(): void {
    clearNode(this.rowsHostEl);
    this.rowDomCache.clear();
  }

  private createRowElement(row: VisibleTreeRow): HTMLElement {
    if (row.rowKind !== "entry") {
      const textEl = el("span", { text: row.name });
      let retryBtn: HTMLButtonElement | null = null;
      const children: HTMLElement[] = [textEl];
      const refs: StatusRowRefs = {
        textEl,
        retryBtn: null,
        rowPath: row.path,
      };
      if (row.rowKind === "error") {
        retryBtn = el("button", {
          className: "sag-tree-retry-btn",
          text: "Retry",
          attrs: { type: "button" },
        });
        retryBtn.addEventListener("click", () => {
          void this.loadDirectory(refs.rowPath, false);
        });
        refs.retryBtn = retryBtn;
        children.push(retryBtn);
      }
      const statusEl = el(
        "div",
        {
          className: `sag-tree-status-row is-${row.rowKind}`,
          attrs: { role: "treeitem", "aria-level": String(row.depth) },
        },
        children,
      );
      this.statusRowRefs.set(statusEl, refs);
      return statusEl;
    }

    const chevronSlot = el("span", { className: "sag-tree-chevron", attrs: { "aria-hidden": "true" } });
    const iconSlot = el("span", { className: "sag-tree-icon-slot" });
    const nameEl = el("span", { className: "sag-tree-name" });
    const hoverActions = el("span", { className: "sag-tree-hover-actions" });
    const badgeEl = el("span", { className: "sag-tree-git-badge" });

    const item = el(
      "div",
      {
        className: "sag-tree-row",
        attrs: {
          role: "treeitem",
          draggable: "true",
        },
      },
      [chevronSlot, iconSlot, nameEl, hoverActions, badgeEl],
    );

    const newFileBtn = this.makeHeaderBtn(
      "new-file",
      "New File",
      (ev) => {
        ev.stopPropagation();
        const rowPath = item.getAttribute("data-rel-path") ?? "";
        if (rowPath) {
          this.cb.onRequestNewItem?.(rowPath, "file");
        }
      },
      12,
    );
    const newFolderBtn = this.makeHeaderBtn(
      "new-folder",
      "New Folder",
      (ev) => {
        ev.stopPropagation();
        const rowPath = item.getAttribute("data-rel-path") ?? "";
        if (rowPath) {
          this.cb.onRequestNewItem?.(rowPath, "dir");
        }
      },
      12,
    );
    hoverActions.append(newFileBtn, newFolderBtn);
    hoverActions.hidden = !row.isExpandable;

    this.entryRowRefs.set(item, {
      chevronSlot,
      iconSlot,
      nameEl,
      hoverActions,
      newFileBtn,
      newFolderBtn,
      badgeEl,
      lastChevronKey: "",
      lastIconKey: "",
    });

    item.addEventListener("click", (ev) => {
      const rowPath = item.getAttribute("data-rel-path") ?? "";
      if (!rowPath) return;
      const curRow = this.model.visibleRows().find((r) => r.path === rowPath && r.rowKind === "entry");
      if (!curRow) return;

      const toggleMod = this.cb.isMac ? ev.metaKey : ev.ctrlKey;
      if (ev.shiftKey) {
        this.model.selectRangeTo(rowPath);
        this.renderNow();
        return;
      }
      if (toggleMod) {
        this.model.toggleSelect(rowPath);
        this.renderNow();
        return;
      }
      this.model.selectSingle(rowPath);
      this.renderNow();

      if (curRow.isExpandable) {
        void this.toggleDirectory(curRow);
      } else if (!curRow.outsideWorkspace) {
        this.cb.onOpenFile(rowPath, false);
      }
    });

    item.addEventListener("dblclick", (ev) => {
      ev.stopPropagation();
      const rowPath = item.getAttribute("data-rel-path") ?? "";
      const curRow = this.model.visibleRows().find((r) => r.path === rowPath && r.rowKind === "entry");
      if (!curRow || curRow.isExpandable || curRow.outsideWorkspace) return;
      this.cb.onOpenFile(rowPath, true);
    });

    item.addEventListener("contextmenu", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      const rowPath = item.getAttribute("data-rel-path") ?? "";
      if (!rowPath) return;
      if (!this.model.isSelected(rowPath)) {
        this.model.selectSingle(rowPath);
        this.renderNow();
      }
      this.cb.onContextMenu?.(ev, rowPath, this.model.getNormalizedSelectedRoots());
    });

    this.wireRowDragAndDrop(item);
    return item;
  }

  private patchRowElement(node: HTMLElement, row: VisibleTreeRow): void {
    node.id = `sag-tree-${row.key.replace(/[^a-zA-Z0-9_-]/g, "_")}`;
    node.style.paddingLeft = `${(row.depth - 1) * 12 + 6}px`;
    node.setAttribute("aria-level", String(row.depth));
    node.setAttribute("aria-posinset", String(row.posInSet));
    node.setAttribute("aria-setsize", String(row.setSize));

    if (row.rowKind !== "entry") {
      const nextStatusClass = `sag-tree-status-row is-${row.rowKind}`;
      if (node.className !== nextStatusClass) {
        node.className = nextStatusClass;
      }
      const refs = this.statusRowRefs.get(node);
      if (refs) {
        refs.rowPath = row.path;
        setTextIfChanged(refs.textEl, row.name);
        if (row.rowKind === "error") {
          if (!refs.retryBtn) {
            const retry = el("button", {
              className: "sag-tree-retry-btn",
              text: "Retry",
              attrs: { type: "button" },
            });
            retry.addEventListener("click", () => {
              void this.loadDirectory(refs.rowPath, false);
            });
            refs.retryBtn = retry;
            node.appendChild(retry);
          } else {
            refs.retryBtn.hidden = false;
          }
        } else if (refs.retryBtn) {
          refs.retryBtn.hidden = true;
        }
      }
      return;
    }

    node.setAttribute("data-rel-path", row.path);
    const dropDir = row.isExpandable ? row.path : row.parentPath;
    node.setAttribute("data-file-drop-target", "");
    node.setAttribute("data-fs-path", dropDir);

    const selected = this.model.isSelected(row.path);
    const focused = this.model.getFocusedPath() === row.path;
    node.setAttribute("aria-selected", selected ? "true" : "false");
    if (row.isExpandable) {
      node.setAttribute("aria-expanded", row.expanded ? "true" : "false");
    } else {
      node.removeAttribute("aria-expanded");
    }

    node.className = [
      "sag-tree-row",
      selected ? "is-selected" : "",
      focused ? "is-focused" : "",
      row.ignored ? "is-ignored" : "",
      row.outsideWorkspace ? "is-outside" : "",
      row.gitBadge ? `git-${row.gitBadge.toLowerCase()}` : "",
    ]
      .filter(Boolean)
      .join(" ");

    node.title = row.outsideWorkspace
      ? `${row.path} — Points outside the workspace`
      : row.path;

    const refs = this.entryRowRefs.get(node);
    if (!refs) return;

    const chevronKey = row.isExpandable ? (row.expanded ? "down" : "right") : "none";
    if (refs.lastChevronKey !== chevronKey) {
      refs.lastChevronKey = chevronKey;
      clearNode(refs.chevronSlot);
      if (row.isExpandable) {
        refs.chevronSlot.appendChild(
          renderPanelIcon(row.expanded ? "chevron-down" : "chevron-right", 11),
        );
      }
    }

    const iconKey = `${row.name}\x1f${row.entryKind}\x1f${row.expanded ? "1" : "0"}\x1f${row.symlinkTarget ?? ""}`;
    if (refs.lastIconKey !== iconKey) {
      refs.lastIconKey = iconKey;
      clearNode(refs.iconSlot);
      refs.iconSlot.appendChild(
        renderEntryIcon(row.name, row.entryKind, row.expanded, row.symlinkTarget),
      );
    }

    setTextIfChanged(refs.nameEl, row.name);

    refs.hoverActions.hidden = !row.isExpandable;
    if (row.isExpandable) {
      const nfLabel = `New File in ${row.name}`;
      if (refs.newFileBtn.title !== nfLabel) {
        refs.newFileBtn.title = nfLabel;
        refs.newFileBtn.setAttribute("aria-label", nfLabel);
      }
      const ndLabel = `New Folder in ${row.name}`;
      if (refs.newFolderBtn.title !== ndLabel) {
        refs.newFolderBtn.title = ndLabel;
        refs.newFolderBtn.setAttribute("aria-label", ndLabel);
      }
    }

    setTextIfChanged(refs.badgeEl, row.gitBadge ?? "");
  }

  private wireRowDragAndDrop(item: HTMLElement): void {
    item.addEventListener("dragstart", (ev) => {
      const rowPath = item.getAttribute("data-rel-path") ?? "";
      if (!rowPath || !ev.dataTransfer) return;
      if (!this.model.isSelected(rowPath)) {
        this.model.selectSingle(rowPath);
        this.renderNow();
      }
      const roots = this.model.getNormalizedSelectedRoots();
      // Never set text/uri-list so OS file-drop hooks ignore internal tree drags.
      ev.dataTransfer.setData(INTERNAL_TREE_DND_MIME, JSON.stringify(roots));
      ev.dataTransfer.effectAllowed = "copyMove";
    });

    item.addEventListener("dragover", (ev) => {
      if (!ev.dataTransfer?.types.includes(INTERNAL_TREE_DND_MIME)) return;
      ev.preventDefault();
      ev.stopPropagation();
      const copy = this.cb.isMac ? ev.altKey : ev.ctrlKey;
      ev.dataTransfer.dropEffect = copy ? "copy" : "move";
      item.classList.add("is-drop-target");

      const rowPath = item.getAttribute("data-rel-path") ?? "";
      const row = this.model.visibleRows().find((r) => r.path === rowPath && r.rowKind === "entry");
      if (row?.isExpandable && !row.expanded && this.dragHoverDir !== row.path) {
        this.clearDragHoverTimer();
        this.dragHoverDir = row.path;
        this.dragHoverTimer = setTimeout(() => {
          void this.toggleDirectory(row);
        }, DRAG_HOVER_EXPAND_MS);
      }
    });

    item.addEventListener("dragleave", () => {
      item.classList.remove("is-drop-target");
      this.clearDragHoverTimer();
    });

    item.addEventListener("drop", (ev) => {
      item.classList.remove("is-drop-target");
      this.clearDragHoverTimer();
      const raw = ev.dataTransfer?.getData(INTERNAL_TREE_DND_MIME);
      if (!raw) return;
      ev.preventDefault();
      ev.stopPropagation();
      try {
        const parsed: unknown = JSON.parse(raw);
        if (!Array.isArray(parsed)) return;
        const sources = parsed.filter((x): x is string => typeof x === "string" && x.length > 0);
        const destDir = item.getAttribute("data-fs-path") ?? "";
        const copy = this.cb.isMac ? ev.altKey : ev.ctrlKey;
        this.cb.onInternalDrop?.(sources, destDir, copy);
      } catch {
        // Ignore malformed drag payload.
      }
    });
  }

  private wireRootDropZone(zone: HTMLElement): void {
    zone.addEventListener("dragover", (ev) => {
      if (!ev.dataTransfer?.types.includes(INTERNAL_TREE_DND_MIME)) return;
      ev.preventDefault();
      const copy = this.cb.isMac ? ev.altKey : ev.ctrlKey;
      ev.dataTransfer.dropEffect = copy ? "copy" : "move";
      zone.classList.add("is-drop-target");
    });
    zone.addEventListener("dragleave", () => {
      zone.classList.remove("is-drop-target");
    });
    zone.addEventListener("drop", (ev) => {
      zone.classList.remove("is-drop-target");
      const raw = ev.dataTransfer?.getData(INTERNAL_TREE_DND_MIME);
      if (!raw) return;
      ev.preventDefault();
      try {
        const parsed: unknown = JSON.parse(raw);
        if (!Array.isArray(parsed)) return;
        const sources = parsed.filter((x): x is string => typeof x === "string" && x.length > 0);
        const copy = this.cb.isMac ? ev.altKey : ev.ctrlKey;
        this.cb.onInternalDrop?.(sources, "", copy);
      } catch {
        // Ignore malformed payload.
      }
    });
  }

  private clearDragHoverTimer(): void {
    if (this.dragHoverTimer !== null) {
      clearTimeout(this.dragHoverTimer);
      this.dragHoverTimer = null;
    }
    this.dragHoverDir = null;
  }

  private wireKeyboard(): void {
    this.scrollEl.addEventListener("keydown", (ev) => {
      if (this.inlineEditor) return;
      if (
        ev.target instanceof HTMLElement &&
        ev.target !== this.scrollEl &&
        ev.target.closest("button, input, textarea, select, a")
      ) {
        return;
      }
      const rows = this.model.visibleRows().filter((r) => r.rowKind === "entry");
      if (rows.length === 0) return;

      const focused = this.model.getFocusedPath();
      const curIdx = focused ? rows.findIndex((r) => r.path === focused) : -1;
      const curRow = curIdx >= 0 ? rows[curIdx] : rows[0];

      if (ev.key === "ArrowDown") {
        ev.preventDefault();
        const next = rows[Math.min(rows.length - 1, curIdx + 1)] ?? rows[0];
        if (next) {
          if (ev.shiftKey) this.model.selectRangeTo(next.path);
          else this.model.selectSingle(next.path);
          this.renderNow();
          this.scrollPathIntoView(next.path);
        }
        return;
      }

      if (ev.key === "ArrowUp") {
        ev.preventDefault();
        const prev = rows[Math.max(0, curIdx <= 0 ? 0 : curIdx - 1)];
        if (prev) {
          if (ev.shiftKey) this.model.selectRangeTo(prev.path);
          else this.model.selectSingle(prev.path);
          this.renderNow();
          this.scrollPathIntoView(prev.path);
        }
        return;
      }

      if (ev.key === "Home") {
        ev.preventDefault();
        const first = rows[0];
        if (first) {
          this.model.selectSingle(first.path);
          this.renderNow();
          this.scrollPathIntoView(first.path);
        }
        return;
      }

      if (ev.key === "End") {
        ev.preventDefault();
        const last = rows[rows.length - 1];
        if (last) {
          this.model.selectSingle(last.path);
          this.renderNow();
          this.scrollPathIntoView(last.path);
        }
        return;
      }

      if (ev.key === "ArrowRight" && curRow) {
        ev.preventDefault();
        if (curRow.isExpandable) {
          if (!curRow.expanded) {
            void this.toggleDirectory(curRow);
          } else {
            const next = rows[curIdx + 1];
            if (next && next.parentPath === curRow.path) {
              this.model.selectSingle(next.path);
              this.renderNow();
              this.scrollPathIntoView(next.path);
            }
          }
        }
        return;
      }

      if (ev.key === "ArrowLeft" && curRow) {
        ev.preventDefault();
        if (curRow.isExpandable && curRow.expanded) {
          void this.toggleDirectory(curRow);
        } else if (curRow.parentPath) {
          this.model.selectSingle(curRow.parentPath);
          this.renderNow();
          this.scrollPathIntoView(curRow.parentPath);
        }
        return;
      }

      if ((ev.key === "Enter" || ev.key === " ") && curRow && !ev.metaKey && !ev.ctrlKey) {
        ev.preventDefault();
        if (curRow.isExpandable) {
          void this.toggleDirectory(curRow);
        } else if (!curRow.outsideWorkspace) {
          this.cb.onOpenFile(curRow.path, ev.key === "Enter");
        }
        return;
      }

      if (ev.key === "F2" && curRow) {
        ev.preventDefault();
        this.cb.onRequestRename?.(curRow.path);
        return;
      }

      const deletePressed =
        (this.cb.isMac && ev.metaKey && ev.key === "Backspace") ||
        (!this.cb.isMac && ev.key === "Delete");
      if (deletePressed) {
        const roots = this.model.getNormalizedSelectedRoots();
        if (roots.length > 0) {
          ev.preventDefault();
          this.cb.onRequestDelete?.(roots);
        }
        return;
      }

      const primaryMod = this.cb.isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey;
      if (this.cb.isMac && primaryMod && ev.altKey && ev.code === "KeyR" && !ev.shiftKey) {
        ev.preventDefault();
        this.cb.onRevealShortcut?.();
        return;
      }
      if (!this.cb.isMac && ev.altKey && ev.shiftKey && !ev.ctrlKey && !ev.metaKey && ev.code === "KeyR") {
        ev.preventDefault();
        this.cb.onRevealShortcut?.();
        return;
      }
      if (this.cb.isMac && primaryMod && ev.altKey && ev.code === "KeyC") {
        ev.preventDefault();
        this.cb.onCopyPathShortcut?.(ev.shiftKey);
        return;
      }
      if (!this.cb.isMac && ev.altKey && ev.shiftKey && !ev.ctrlKey && !ev.metaKey && ev.code === "KeyC") {
        ev.preventDefault();
        this.cb.onCopyPathShortcut?.(false);
        return;
      }
      if (primaryMod && !ev.altKey && !ev.shiftKey) {
        const k = ev.key.toLowerCase();
        if (k === "x" || k === "c" || k === "v") {
          ev.preventDefault();
          const act = k === "x" ? "cut" : k === "c" ? "copy" : "paste";
          this.cb.onClipboardAction?.(
            act,
            this.activeTargetFolder(),
            this.model.getNormalizedSelectedRoots(),
          );
          return;
        }
      }

      // Printable type-ahead search.
      if (ev.key.length === 1 && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
        this.typeaheadBuf += ev.key;
        if (this.typeaheadTimer !== null) clearTimeout(this.typeaheadTimer);
        this.typeaheadTimer = setTimeout(() => {
          this.typeaheadBuf = "";
          this.typeaheadTimer = null;
        }, TYPEAHEAD_RESET_MS);

        const match = this.model.findTypeaheadMatch(
          this.typeaheadBuf,
          this.typeaheadBuf.length === 1 ? curIdx + 1 : Math.max(0, curIdx),
        );
        if (match) {
          this.model.selectSingle(match.path);
          this.renderNow();
          this.scrollPathIntoView(match.path);
        }
      }
    });
  }

  private scrollPathIntoView(relPath: string): void {
    const allRows = this.model.visibleRows();
    const idx = allRows.findIndex(
      (r) => r.rowKind === "entry" && (r.path === relPath || Boolean(r.compactChain?.includes(relPath))),
    );
    if (idx < 0) return;
    const rowTop = idx * TREE_ROW_HEIGHT_PX;
    const rowBottom = rowTop + TREE_ROW_HEIGHT_PX;
    const viewH = this.scrollEl.clientHeight || 400;
    if (rowTop < this.scrollEl.scrollTop) {
      this.scrollEl.scrollTop = rowTop;
    } else if (rowBottom > this.scrollEl.scrollTop + viewH) {
      this.scrollEl.scrollTop = rowBottom - viewH;
    }
    this.renderNow();
  }

  private makeHeaderBtn(
    icon: "refresh" | "new-file" | "new-folder" | "collapse-all",
    label: string,
    onClick: (ev: MouseEvent) => void,
    size = 13,
  ): HTMLButtonElement {
    const b = el(
      "button",
      {
        className: "sag-tree-action-btn",
        title: label,
        attrs: { type: "button", "aria-label": label },
      },
      [renderPanelIcon(icon, size)],
    );
    b.addEventListener("click", onClick);
    return b;
  }
}
