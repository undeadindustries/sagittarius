import { confirmAction } from "./confirm.ts";
import { btn, el, formatError } from "./dom.ts";
import { FileEditorTab, formatBytesHuman } from "./editor.ts";
import {
  formatConfirmPathList,
  joinRelPath,
  nextDuplicateName,
  nextPasteCopyName,
  parentDirRel,
} from "./file_naming.ts";
import {
  WorkspaceFileOpsHistory,
  describeFileOp,
  type FileOpRecord,
  type FileOpsDriver,
} from "./file_ops.ts";
import type { FileTree } from "./file_tree.ts";
import type { WorkspaceFSClient } from "./fs_client.ts";
import { baseNameOfRel } from "./panel_tabs.ts";
import { UndoToastStack, openRecentlyDeletedDialog } from "./recently_deleted_dialog.ts";
import type { RightPanel } from "./right_panel.ts";
import { openRowMenu, type RowMenuItem } from "./rowmenu.ts";
import { rpc } from "./rpc.ts";
import type { FSRef, FilesDroppedEvent, UploadProgressEvent } from "./types.ts";

const LARGE_DROP_CONFIRM_BYTES = 500 * 1024 * 1024;

export interface ExplorerActionsDeps {
  rootEl: HTMLElement;
  isMac: boolean;
  clientOS: "mac" | "windows" | "linux";
  rightPanel: RightPanel;
  fileTree: FileTree;
  fsClient: WorkspaceFSClient;
  getWorkspaceKey(): string;
  getWorkspaceLabel(): string;
  isWindowsTargetHost(): boolean;
  openFile(relPath: string, pin: boolean): void;
  insertPathsIntoChat(relPaths: string[]): void;
  onRevealLocal?(relPath: string): void;
  onOpenExternalLocal?(relPath: string): void;
  onOpenInTerminal?(dirRel: string): void;
  onDownloadPaths?(relPaths: string[]): void;
  onRemapWorkspacePaths?(wsKey: string, fromRel: string, toRel: string): void;
  onToast(msg: string, isError?: boolean, err?: unknown): void;
}

interface InternalFileClipboard {
  wsKey: string;
  projectLabel: string;
  ref: FSRef;
  mode: "cut" | "copy";
  paths: string[];
}

/**
 * Coordinates file-tree context menus, inline create/rename, confirmed trash
 * deletion, internal Cut/Copy/Paste/Duplicate, internal drag-and-drop, stacked
 * Undo toasts, and the Recently Deleted dialog.
 */
export class ExplorerActionsController {
  public readonly history = new WorkspaceFileOpsHistory();
  private readonly deps: ExplorerActionsDeps;
  private readonly undoToasts: UndoToastStack;
  private clipboard: InternalFileClipboard | null = null;
  private readonly activeUploadBanners = new Map<
    string,
    { box: HTMLElement; labelEl: HTMLElement; verb: string }
  >();

  constructor(deps: ExplorerActionsDeps) {
    this.deps = deps;
    this.undoToasts = new UndoToastStack(deps.rootEl);
  }

  public openContextMenu(ev: MouseEvent, targetPath: string, selectedRoots: string[]): void {
    const wsKey = this.deps.getWorkspaceKey();
    if (!wsKey) return;

    const isLocal = !this.deps.fsClient.isRemote();
    const hasSelection = Boolean(targetPath) && selectedRoots.length > 0;
    const singleTarget = selectedRoots.length === 1 ? selectedRoots[0] : targetPath || "";
    const targetEntryKind = targetPath ? this.deps.fileTree.model.getEntryKind(targetPath) : "dir";
    const targetFolder = !targetPath
      ? ""
      : targetEntryKind === "dir"
        ? targetPath
        : parentDirRel(targetPath);

    const revealLabel =
      this.deps.clientOS === "mac"
        ? "Reveal in Finder"
        : this.deps.clientOS === "windows"
          ? "Reveal in File Explorer"
          : "Open Containing Folder";
    const revealShortcut = this.deps.isMac ? "⌥⌘R" : "Shift+Alt+R";
    const copyPathShortcut = this.deps.isMac ? "⌥⌘C" : "Shift+Alt+C";
    const copyRelShortcut = this.deps.isMac ? "⌥⇧⌘C" : "Ctrl+K Ctrl+Shift+C";

    const items: RowMenuItem[] = [];

    if (hasSelection) {
      items.push({
        label: "Add to Chat",
        onSelect: () => {
          const formatted = selectedRoots.map((r) =>
            this.deps.fileTree.model.getEntryKind(r) === "dir" ? `${r}/` : r,
          );
          this.deps.insertPathsIntoChat(formatted);
        },
      });
    }

    if (this.deps.onOpenInTerminal) {
      items.push({
        label: "Open in Terminal",
        onSelect: () => {
          this.deps.onOpenInTerminal?.(targetFolder);
        },
      });
    }

    if (hasSelection && isLocal) {
      items.push({
        label: revealLabel,
        shortcut: revealShortcut,
        separatorBefore: items.length > 0,
        disabled: !this.deps.onRevealLocal || !singleTarget,
        onSelect: () => {
          if (singleTarget) this.deps.onRevealLocal?.(singleTarget);
        },
      });
      if (targetEntryKind !== "dir" && singleTarget) {
        items.push({
          label: "Open in Default App",
          disabled: !this.deps.onOpenExternalLocal,
          onSelect: () => {
            this.deps.onOpenExternalLocal?.(singleTarget);
          },
        });
      }
    }
    if (hasSelection && !isLocal && this.deps.onDownloadPaths) {
      items.push({
        label: "Download…",
        separatorBefore: !isLocal && items.length > 0,
        onSelect: () => {
          this.deps.onDownloadPaths?.(selectedRoots);
        },
      });
    }

    items.push(
      {
        label: "New File…",
        separatorBefore: items.length > 0,
        onSelect: () => {
          void this.requestNewItem(targetFolder, "file");
        },
      },
      {
        label: "New Folder…",
        onSelect: () => {
          void this.requestNewItem(targetFolder, "dir");
        },
      },
    );

    if (singleTarget || !targetPath) {
      items.push(
        {
          label: "Copy Path",
          shortcut: copyPathShortcut,
          separatorBefore: true,
          onSelect: () => {
            void this.copyAbsolutePath(singleTarget ?? "");
          },
        },
        {
          label: "Copy Relative Path",
          shortcut: copyRelShortcut,
          disabled: !singleTarget,
          onSelect: () => {
            if (singleTarget) {
              void rpc.copyText(singleTarget).then(() => {
                this.deps.onToast("Copied relative path.");
              });
            }
          },
        },
      );
    }

    const canPaste = Boolean(this.clipboard && this.clipboard.paths.length > 0);
    const isCrossWorkspace = Boolean(this.clipboard && this.clipboard.wsKey !== wsKey);
    const pasteLabel =
      isCrossWorkspace && this.clipboard
        ? `Paste from ${this.clipboard.projectLabel}`
        : "Paste";
    items.push(
      {
        label: "Cut",
        shortcut: this.deps.isMac ? "⌘X" : "Ctrl+X",
        separatorBefore: true,
        disabled: !hasSelection,
        onSelect: () => this.handleClipboard("cut", targetFolder, selectedRoots),
      },
      {
        label: "Copy",
        shortcut: this.deps.isMac ? "⌘C" : "Ctrl+C",
        disabled: !hasSelection,
        onSelect: () => this.handleClipboard("copy", targetFolder, selectedRoots),
      },
      {
        label: pasteLabel,
        shortcut: this.deps.isMac ? "⌘V" : "Ctrl+V",
        disabled: !canPaste,
        onSelect: () => this.handleClipboard("paste", targetFolder, selectedRoots),
      },
    );

    if (hasSelection) {
      items.push(
        {
          label: "Duplicate",
          separatorBefore: true,
          onSelect: () => {
            void this.duplicatePaths(selectedRoots);
          },
        },
        {
          label: "Rename…",
          shortcut: "F2",
          disabled: selectedRoots.length !== 1,
          onSelect: () => {
            const first = selectedRoots[0];
            if (first) void this.requestRename(first);
          },
        },
      );
      if (isLocal) {
        items.push({
          label: "Download…",
          disabled: !this.deps.onDownloadPaths,
          onSelect: () => {
            this.deps.onDownloadPaths?.(selectedRoots);
          },
        });
      }
      items.push({
        label: "Delete",
        shortcut: this.deps.isMac ? "⌘⌫" : "Delete",
        separatorBefore: true,
        danger: true,
        onSelect: () => {
          void this.requestDelete(selectedRoots);
        },
      });
    }

    const anchor = ev.target instanceof HTMLElement ? ev.target : this.deps.rightPanel.getElement();
    openRowMenu(anchor, items, { x: ev.clientX, y: ev.clientY });
  }

  public async requestNewItem(parentDirRel: string, kind: "file" | "dir"): Promise<void> {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (!wsKey || !ref) return;
    const pinnedRef: FSRef = { ...ref };
    this.deps.rightPanel.setCollapsed(false);
    this.deps.rightPanel.setTreeHidden(false);
    await this.deps.fileTree.beginInlineCreate(
      parentDirRel,
      kind,
      this.deps.isWindowsTargetHost(),
      async (createdRel) => {
        try {
          const res = await this.deps.fsClient.create(createdRel, kind, pinnedRef);
          if (!res) return false;
          const op: FileOpRecord = { kind: "create", createdPath: res.entry.path, entryKind: kind };
          this.history.record(wsKey, op);
          if (this.deps.getWorkspaceKey() === wsKey) {
            await this.deps.fileTree.refreshDirsForPaths([res.entry.path]);
            await this.deps.fileTree.revealPath(res.entry.path);
            if (kind === "file") {
              this.deps.openFile(res.entry.path, true);
            }
          }
          this.notifyUndoableOp(wsKey, pinnedRef, op, describeFileOp(op, "do"));
          return true;
        } catch (err) {
          this.deps.onToast(`Create failed: ${formatError(err)}`, true, err);
          return false;
        }
      },
    );
  }

  public async requestRename(relPath: string): Promise<void> {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (!wsKey || !ref) return;
    const pinnedRef: FSRef = { ...ref };
    this.deps.rightPanel.setTreeHidden(false);
    await this.deps.fileTree.beginInlineRename(
      relPath,
      this.deps.isWindowsTargetHost(),
      async (nextRel) => {
        try {
          const res = await this.deps.fsClient.rename(relPath, nextRel, false, pinnedRef);
          if (!res) return false;
          this.applyPathRemap(wsKey, relPath, res.entry.path);
          const op: FileOpRecord = { kind: "rename", moves: [{ from: relPath, to: res.entry.path }] };
          this.history.record(wsKey, op);
          if (this.deps.getWorkspaceKey() === wsKey) {
            await this.deps.fileTree.refreshDirsForPaths([relPath, res.entry.path]);
            this.deps.fileTree.model.selectSingle(res.entry.path);
            this.deps.fileTree.renderNow();
          }
          this.notifyUndoableOp(wsKey, pinnedRef, op, describeFileOp(op, "do"));
          return true;
        } catch (err) {
          this.deps.onToast(`Rename failed: ${formatError(err)}`, true, err);
          return false;
        }
      },
    );
  }

  public async requestDelete(roots: readonly string[]): Promise<void> {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (roots.length === 0 || !wsKey || !ref) return;
    const pinnedRef: FSRef = { ...ref };

    const dirtyOpen = this.findDirtyTabsUnderPaths(roots);
    const listText = formatConfirmPathList(roots, 10);
    const dirtyNote =
      dirtyOpen.length > 0
        ? `\n\nWarning: ${dirtyOpen.length} open ${dirtyOpen.length === 1 ? "file has" : "files have"} unsaved changes in the editor.`
        : "";
    const noun = roots.length === 1 ? `"${baseNameOfRel(roots[0] ?? "")}"` : `${roots.length} items`;

    const confirmed = await confirmAction({
      title: `Move ${noun} to Project Trash?`,
      body: `${listText}\n\nYou can undo this with ${this.deps.isMac ? "⌘Z" : "Ctrl+Z"} or restore from Recently Deleted.${dirtyNote}`,
      confirmLabel: "Delete",
      danger: true,
    });
    if (!confirmed) return;

    try {
      const res = await this.deps.fsClient.trash([...roots], false, pinnedRef);
      if (!res) return;
      const trashed = res.items
        .filter((it): it is { trashId: string; path: string; kind: string; bytes: number } => Boolean(it.trashId))
        .map((it) => ({ path: it.path, trashId: it.trashId }));
      if (this.deps.getWorkspaceKey() === wsKey) {
        this.markTabsUnderPathsDeleted(roots, true);
        await this.deps.fileTree.refreshDirsForPaths(roots);
      }
      if (trashed.length > 0) {
        const op: FileOpRecord = { kind: "trash", trashed };
        this.history.record(wsKey, op);
        this.notifyUndoableOp(wsKey, pinnedRef, op, describeFileOp(op, "do"));
      }
    } catch (err) {
      const msg = formatError(err);
      if (msg.includes("-32019") || msg.toLowerCase().includes("separate filesystem")) {
        const permOk = await confirmAction({
          title: `Delete ${noun} permanently?`,
          body: `${listText}\n\nProject trash is unavailable across filesystem boundaries. Permanent deletion cannot be undone.`,
          confirmLabel: "Delete Permanently",
          danger: true,
        });
        if (!permOk) return;
        try {
          await this.deps.fsClient.trash([...roots], true, pinnedRef);
          if (this.deps.getWorkspaceKey() === wsKey) {
            this.markTabsUnderPathsDeleted(roots, true);
            await this.deps.fileTree.refreshDirsForPaths(roots);
          }
          this.deps.onToast(`Permanently deleted ${noun}.`);
        } catch (permErr) {
          this.deps.onToast(`Permanent delete failed: ${formatError(permErr)}`, true, permErr);
        }
        return;
      }
      this.deps.onToast(`Delete failed: ${msg}`, true, err);
    }
  }

  public async duplicatePaths(roots: readonly string[]): Promise<void> {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (!wsKey || !ref || roots.length === 0) return;
    const pinnedRef: FSRef = { ...ref };

    const copies: Array<{ from: string; to: string }> = [];
    const touched: string[] = [];
    try {
      for (const src of roots) {
        const parent = parentDirRel(src);
        const siblings = await this.fetchSiblingNames(parent, pinnedRef, wsKey);
        const dupName = nextDuplicateName(baseNameOfRel(src), siblings);
        const dst = joinRelPath(parent, dupName);
        const res = await this.deps.fsClient.copy(src, dst, pinnedRef);
        if (res) {
          copies.push({ from: src, to: res.entry.path });
          touched.push(res.entry.path);
          siblings.add(dupName);
        }
      }
      if (copies.length > 0) {
        const op: FileOpRecord = { kind: "copy", copies };
        this.history.record(wsKey, op);
        if (this.deps.getWorkspaceKey() === wsKey) {
          await this.deps.fileTree.refreshDirsForPaths(touched);
          const last = touched[touched.length - 1];
          if (last) {
            this.deps.fileTree.model.selectSingle(last);
            this.deps.fileTree.renderNow();
          }
        }
        this.notifyUndoableOp(wsKey, pinnedRef, op, describeFileOp(op, "do"));
      }
    } catch (err) {
      if (copies.length > 0) {
        const op: FileOpRecord = { kind: "copy", copies };
        this.history.record(wsKey, op);
        if (this.deps.getWorkspaceKey() === wsKey) {
          void this.deps.fileTree.refreshDirsForPaths(touched);
        }
      }
      this.deps.onToast(`Duplicate failed: ${formatError(err)}`, true, err);
    }
  }

  public handleClipboard(
    action: "cut" | "copy" | "paste",
    targetDirRel: string,
    selectedRoots: readonly string[],
  ): void {
    const wsKey = this.deps.getWorkspaceKey();
    if (!wsKey) return;

    if (action === "cut" || action === "copy") {
      const ref = this.deps.fsClient.getRef();
      if (selectedRoots.length === 0 || !ref) return;
      this.clipboard = {
        wsKey,
        projectLabel: this.deps.getWorkspaceLabel(),
        ref: { ...ref },
        mode: action,
        paths: [...selectedRoots],
      };
      this.deps.rightPanel.announce(
        `${action === "cut" ? "Cut" : "Copied"} ${selectedRoots.length} ${selectedRoots.length === 1 ? "item" : "items"}.`,
      );
      return;
    }

    if (!this.clipboard || this.clipboard.paths.length === 0) {
      return;
    }
    if (this.clipboard.wsKey !== wsKey) {
      void this.pasteCrossWorkspace(this.clipboard, targetDirRel);
      return;
    }
    const { mode, paths } = this.clipboard;
    if (mode === "cut") {
      const snap = this.clipboard;
      void this.moveOrCopyBatch(paths, targetDirRel, false).then((allOk) => {
        if (allOk && this.clipboard === snap) {
          this.clipboard = null;
        }
      });
    } else {
      void this.moveOrCopyBatch(paths, targetDirRel, true);
    }
  }

  public handleInternalDrop(sources: readonly string[], destDirRel: string, copy: boolean): void {
    void this.moveOrCopyBatch(sources, destDirRel, copy);
  }

  public openRecentlyDeleted(): void {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (!wsKey || !ref) return;
    const pinnedRef: FSRef = { ...ref };
    openRecentlyDeletedDialog({
      workspaceLabel: this.deps.getWorkspaceLabel(),
      listTrash: async () => {
        const res = await this.deps.fsClient.trashList(pinnedRef);
        return res?.items ?? [];
      },
      restoreItems: async (trashIds, overwrite) => {
        const res = await this.deps.fsClient.restore(trashIds, overwrite, pinnedRef);
        return {
          restoredPaths: (res?.restored ?? []).map((r) => r.path),
          conflicts: res?.conflicts ?? [],
        };
      },
      trashExistingPath: async (relPath) => {
        await this.deps.fsClient.trash([relPath], false, pinnedRef);
      },
      purgeItems: async (trashIds) => {
        await this.deps.fsClient.trashPurge(trashIds, pinnedRef);
      },
      onRestored: (restoredPaths) => {
        if (this.deps.getWorkspaceKey() === wsKey) {
          this.markTabsUnderPathsDeleted(restoredPaths, false);
          void this.deps.fileTree.refreshDirsForPaths(restoredPaths);
        }
      },
      onToast: (msg, isErr) => this.deps.onToast(msg, isErr),
    });
  }

  private async confirmDirtyCreateUndo(op: FileOpRecord | undefined): Promise<boolean> {
    if (op?.kind !== "create") return true;
    const dirty = this.findDirtyTabsUnderPaths([op.createdPath]);
    if (dirty.length === 0) return true;
    return confirmAction({
      title: `Undo creating "${baseNameOfRel(op.createdPath)}"?`,
      body: `"${op.createdPath}" has unsaved edits in the editor. Undoing create will move it to project trash.`,
      confirmLabel: "Move to Trash",
      danger: true,
    });
  }

  public async runUndo(): Promise<boolean> {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (!wsKey || !ref || !this.history.canUndo(wsKey)) return false;
    const pinnedRef: FSRef = { ...ref };

    if (!(await this.confirmDirtyCreateUndo(this.history.peekUndo(wsKey)))) {
      return true;
    }

    try {
      const undone = await this.history.undo(wsKey, this.buildDriver(wsKey, pinnedRef));
      if (!undone) return false;
      if (this.deps.getWorkspaceKey() === wsKey) {
        await this.deps.fileTree.refreshAllExpanded();
      }
      const msg = describeFileOp(undone, "undo");
      this.deps.rightPanel.announce(msg);
      this.undoToasts.show(msg);
      return true;
    } catch (err) {
      if (this.deps.getWorkspaceKey() === wsKey) {
        void this.deps.fileTree.refreshAllExpanded();
      }
      this.deps.onToast(formatError(err), true, err);
      return true;
    }
  }

  private async runSpecificUndo(wsKey: string, pinnedRef: FSRef, expectedOp: FileOpRecord): Promise<void> {
    if (this.history.peekUndo(wsKey) !== expectedOp) {
      this.deps.onToast("A newer file change was made; undo the latest change first.");
      return;
    }
    if (this.deps.getWorkspaceKey() === wsKey && !(await this.confirmDirtyCreateUndo(expectedOp))) {
      return;
    }
    try {
      const undone = await this.history.undoSpecific(wsKey, expectedOp, this.buildDriver(wsKey, pinnedRef));
      if (!undone) return;
      if (this.deps.getWorkspaceKey() === wsKey) {
        await this.deps.fileTree.refreshAllExpanded();
      }
      const msg = describeFileOp(undone, "undo");
      this.deps.rightPanel.announce(msg);
      this.undoToasts.show(msg);
    } catch (err) {
      if (this.deps.getWorkspaceKey() === wsKey) {
        void this.deps.fileTree.refreshAllExpanded();
      }
      this.deps.onToast(formatError(err), true, err);
    }
  }

  public async runRedo(): Promise<boolean> {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (!wsKey || !ref || !this.history.canRedo(wsKey)) return false;
    const pinnedRef: FSRef = { ...ref };

    try {
      const redone = await this.history.redo(wsKey, this.buildDriver(wsKey, pinnedRef));
      if (!redone) return false;
      if (this.deps.getWorkspaceKey() === wsKey) {
        await this.deps.fileTree.refreshAllExpanded();
      }
      const msg = describeFileOp(redone, "redo");
      this.deps.rightPanel.announce(msg);
      this.undoToasts.show(msg);
      return true;
    } catch (err) {
      if (this.deps.getWorkspaceKey() === wsKey) {
        void this.deps.fileTree.refreshAllExpanded();
      }
      this.deps.onToast(formatError(err), true, err);
      return true;
    }
  }

  private async moveOrCopyBatch(
    sources: readonly string[],
    destDirRel: string,
    copy: boolean,
  ): Promise<boolean> {
    const wsKey = this.deps.getWorkspaceKey();
    const ref = this.deps.fsClient.getRef();
    if (!wsKey || !ref || sources.length === 0) return false;
    const pinnedRef: FSRef = { ...ref };

    const cleanDest = destDirRel.replace(/^\/+|\/+$/g, "");
    const copies: Array<{ from: string; to: string }> = [];
    const moves: Array<{ from: string; to: string }> = [];
    const touched: string[] = [];
    try {
      const siblings = await this.fetchSiblingNames(cleanDest, pinnedRef, wsKey);
      if (copy) {
        for (const src of sources) {
          if (cleanDest === src || cleanDest.startsWith(`${src}/`)) {
            this.deps.onToast(`Cannot copy "${src}" into itself.`, true);
            continue;
          }
          const name = nextPasteCopyName(baseNameOfRel(src), siblings);
          const dst = joinRelPath(cleanDest, name);
          const res = await this.deps.fsClient.copy(src, dst, pinnedRef);
          if (res) {
            copies.push({ from: src, to: res.entry.path });
            touched.push(res.entry.path);
            siblings.add(name);
          }
        }
        if (copies.length > 0) {
          const op: FileOpRecord = { kind: "copy", copies };
          this.history.record(wsKey, op);
          if (this.deps.getWorkspaceKey() === wsKey) {
            await this.deps.fileTree.refreshDirsForPaths(touched);
          }
          this.notifyUndoableOp(wsKey, pinnedRef, op, describeFileOp(op, "do"));
        }
        return true;
      }

      for (const src of sources) {
        const base = baseNameOfRel(src);
        const dst = joinRelPath(cleanDest, base);
        if (dst === src) continue;
        if (cleanDest === src || cleanDest.startsWith(`${src}/`)) {
          this.deps.onToast(`Cannot move "${src}" into itself.`, true);
          continue;
        }
        const res = await this.deps.fsClient.rename(src, dst, false, pinnedRef);
        if (res) {
          this.applyPathRemap(wsKey, src, res.entry.path);
          moves.push({ from: src, to: res.entry.path });
          touched.push(src, res.entry.path);
          siblings.add(base);
        }
      }
      if (moves.length > 0) {
        const op: FileOpRecord = { kind: "rename", moves };
        this.history.record(wsKey, op);
        if (this.deps.getWorkspaceKey() === wsKey) {
          await this.deps.fileTree.refreshDirsForPaths(touched);
        }
        this.notifyUndoableOp(wsKey, pinnedRef, op, describeFileOp(op, "do"));
      }
      return true;
    } catch (err) {
      if (copy && copies.length > 0) {
        const op: FileOpRecord = { kind: "copy", copies };
        this.history.record(wsKey, op);
      } else if (!copy && moves.length > 0) {
        const op: FileOpRecord = { kind: "rename", moves };
        this.history.record(wsKey, op);
      }
      if (this.deps.getWorkspaceKey() === wsKey) {
        void this.deps.fileTree.refreshAllExpanded();
      }
      this.deps.onToast(`${copy ? "Copy" : "Move"} failed: ${formatError(err)}`, true, err);
      return false;
    }
  }

  private buildDriver(wsKey: string, pinnedRef: FSRef): FileOpsDriver {
    return {
      create: async (relPath, kind) => {
        await this.deps.fsClient.create(relPath, kind, pinnedRef);
      },
      rename: async (from, to) => {
        await this.deps.fsClient.rename(from, to, false, pinnedRef);
        this.applyPathRemap(wsKey, from, to);
      },
      copy: async (from, to) => {
        await this.deps.fsClient.copy(from, to, pinnedRef);
      },
      trash: async (paths) => {
        const res = await this.deps.fsClient.trash(paths, false, pinnedRef);
        if (this.deps.getWorkspaceKey() === wsKey) {
          this.markTabsUnderPaths(paths, true);
        }
        return (res?.items ?? [])
          .filter((it): it is { trashId: string; path: string; kind: string; bytes: number } => Boolean(it.trashId))
          .map((it) => ({ path: it.path, trashId: it.trashId }));
      },
      restore: async (trashIds) => {
        const res = await this.deps.fsClient.restore(trashIds, false, pinnedRef);
        const restoredPaths = (res?.restored ?? []).map((r) => r.path);
        if (this.deps.getWorkspaceKey() === wsKey) {
          this.markTabsUnderPaths(restoredPaths, false);
        }
        return {
          restoredPaths,
          conflicts: res?.conflicts ?? [],
        };
      },
    };
  }

  private markTabsUnderPaths(paths: readonly string[], deleted: boolean): void {
    this.markTabsUnderPathsDeleted(paths, deleted);
  }

  private applyPathRemap(wsKey: string, fromRel: string, toRel: string): void {
    if (this.deps.onRemapWorkspacePaths) {
      this.deps.onRemapWorkspacePaths(wsKey, fromRel, toRel);
      return;
    }
    if (this.deps.getWorkspaceKey() !== wsKey) return;
    for (const [, ctrl] of this.deps.rightPanel.getControllers()) {
      if (ctrl instanceof FileEditorTab) {
        if (ctrl.relPath === fromRel) {
          ctrl.updateRelPath(toRel);
        } else if (ctrl.relPath.startsWith(`${fromRel}/`)) {
          ctrl.updateRelPath(`${toRel}${ctrl.relPath.slice(fromRel.length)}`);
        }
      }
    }
    this.deps.rightPanel.remapPaths(fromRel, toRel);
  }

  private findDirtyTabsUnderPaths(roots: readonly string[]): string[] {
    const dirty: string[] = [];
    for (const [, ctrl] of this.deps.rightPanel.getControllers()) {
      if (!(ctrl instanceof FileEditorTab) || !ctrl.isDirtyBuffer()) continue;
      if (roots.some((r) => ctrl.relPath === r || ctrl.relPath.startsWith(`${r}/`))) {
        dirty.push(ctrl.relPath);
      }
    }
    return dirty;
  }

  private markTabsUnderPathsDeleted(roots: readonly string[], deleted: boolean): void {
    for (const [, ctrl] of this.deps.rightPanel.getControllers()) {
      if (!(ctrl instanceof FileEditorTab)) continue;
      if (roots.some((r) => ctrl.relPath === r || ctrl.relPath.startsWith(`${r}/`))) {
        this.deps.rightPanel.setTabDeleted(ctrl.id, deleted);
      }
    }
  }

  private async fetchSiblingNames(
    dirRel: string,
    pinnedRef: FSRef,
    wsKey: string,
  ): Promise<Set<string>> {
    if (this.deps.getWorkspaceKey() === wsKey && this.deps.fileTree.model.hasLoadedDir(dirRel)) {
      return this.deps.fileTree.model.getSiblingNames(dirRel);
    }
    const out = await this.deps.fsClient.list(dirRel, 0, 5000, pinnedRef);
    const names = new Set<string>();
    for (const e of out?.res.entries ?? []) {
      names.add(e.name);
    }
    if (out && this.deps.getWorkspaceKey() === wsKey) {
      this.deps.fileTree.model.setDirEntries(
        dirRel,
        out.res.entries ?? [],
        out.res.total,
        Boolean(out.res.truncated),
      );
    }
    return names;
  }

  private async copyAbsolutePath(relPath: string): Promise<void> {
    try {
      const st = await this.deps.fsClient.stat(relPath, false);
      if (st?.absPath) {
        await rpc.copyText(st.absPath);
        this.deps.onToast("Copied path.");
      }
    } catch (err) {
      this.deps.onToast(`Copy path failed: ${formatError(err)}`, true);
    }
  }

  public copySelectedPath(relative: boolean): void {
    const roots = this.deps.fileTree.model.getNormalizedSelectedRoots();
    const target = roots[0] ?? this.deps.fileTree.model.getFocusedPath() ?? "";
    if (relative) {
      if (!target) return;
      void rpc.copyText(target).then(() => {
        this.deps.onToast("Copied relative path.");
      });
      return;
    }
    void this.copyAbsolutePath(target);
  }

  public revealSelectedLocal(): void {
    if (this.deps.fsClient.isRemote()) return;
    const roots = this.deps.fileTree.model.getNormalizedSelectedRoots();
    const target = roots[0] ?? this.deps.fileTree.model.getFocusedPath() ?? "";
    if (target) {
      this.deps.onRevealLocal?.(target);
    }
  }

  public handleUploadProgress(ev: UploadProgressEvent): void {
    const ui = this.activeUploadBanners.get(ev.jobId);
    if (!ui) return;
    const pct =
      ev.totalBytes > 0 ? Math.min(100, Math.round((ev.bytesSent / ev.totalBytes) * 100)) : 100;
    const name = ev.currentPath ? baseNameOfRel(ev.currentPath) : "files";
    ui.labelEl.textContent = `${ui.verb} ${name} (${formatBytesHuman(ev.bytesSent)} / ${formatBytesHuman(ev.totalBytes)} · ${pct}%)`;
  }

  private async pasteCrossWorkspace(
    clip: InternalFileClipboard,
    destDirRel: string,
  ): Promise<void> {
    const dstWsKey = this.deps.getWorkspaceKey();
    const rawDstRef = this.deps.fsClient.getRef();
    if (!dstWsKey || !rawDstRef || clip.paths.length === 0) return;
    const dstRef: FSRef = { ...rawDstRef };
    const cleanDest = destDirRel.replace(/^\/+|\/+$/g, "");
    const verb = clip.mode === "cut" ? "Moving" : "Copying";
    const firstLabel = baseNameOfRel(clip.paths[0] ?? "files");

    let confirmedLarge = false;
    let conflictPolicy: "" | "ask" | "skip" | "keep_both" | "replace" = "ask";

    try {
      let res = null;
      for (let attempt = 0; attempt < 3; attempt++) {
        const jobId = `xpaste-${Date.now()}-${Math.random().toString(16).slice(2, 8)}`;
        const dismissBanner = this.mountUploadProgressBanner(jobId, firstLabel, verb);
        try {
          res = await rpc.fsCopyAcross({
            jobId,
            srcRef: clip.ref,
            srcPaths: clip.paths,
            dstRef,
            dstDir: cleanDest,
            mode: clip.mode,
            conflictPolicy,
            confirmedLarge,
          });
        } finally {
          dismissBanner();
        }

        if (res.needsConfirm && !confirmedLarge) {
          const destLabel = cleanDest || this.deps.getWorkspaceLabel();
          const ok = await confirmAction({
            title: `${clip.mode === "cut" ? "Move" : "Copy"} ${formatBytesHuman(res.totalBytes)}?`,
            body: `Transfer ${res.totalFiles} file(s) (${formatBytesHuman(res.totalBytes)}) from "${clip.projectLabel}" into "${destLabel}"?`,
            confirmLabel: clip.mode === "cut" ? "Move" : "Copy",
          });
          if (!ok) return;
          confirmedLarge = true;
          continue;
        }

        if (res.conflicts && res.conflicts.length > 0 && conflictPolicy === "ask") {
          const chosen = await promptCrossWorkspaceConflict(res.conflicts);
          if (!chosen) return;
          conflictPolicy = chosen;
          continue;
        }

        break;
      }

      if (!res) return;

      const createdPaths = res.createdPaths ?? [];
      const replaced = res.replacedItems ?? [];
      const trashedSources = res.trashedSources ?? [];

      const { dstOp } = this.history.recordCrossWorkspacePaste({
        srcWsKey: clip.wsKey,
        dstWsKey,
        mode: clip.mode,
        createdPaths,
        replaced,
        trashedSources,
      });

      if (clip.mode === "cut" && (res.trashedSources?.length ?? 0) > 0 && this.clipboard === clip) {
        this.clipboard = null;
      }

      if (this.deps.getWorkspaceKey() === dstWsKey && createdPaths.length > 0) {
        await this.deps.fileTree.refreshDirsForPaths(createdPaths);
      } else if (
        clip.mode === "cut" &&
        this.deps.getWorkspaceKey() === clip.wsKey &&
        trashedSources.length > 0
      ) {
        await this.deps.fileTree.refreshDirsForPaths(trashedSources.map((t) => t.path));
      }

      if (res.cancelled) {
        this.deps.onToast("Transfer cancelled.");
        if (this.deps.getWorkspaceKey() === dstWsKey) {
          await this.deps.fileTree.refreshAllExpanded();
        }
        return;
      }

      if (dstOp) {
        this.notifyUndoableOp(dstWsKey, dstRef, dstOp, describeFileOp(dstOp, "do"));
      }

      const notes: string[] = [];
      const skippedSym = res.skippedSymlinks?.length ?? 0;
      const skippedConf = res.skippedConflicts?.length ?? 0;
      const errCount = res.errors?.length ?? 0;
      if (skippedSym > 0) {
        notes.push(`skipped ${skippedSym} symlink(s)`);
      }
      if (skippedConf > 0) {
        notes.push(`skipped ${skippedConf} conflict(s)`);
      }
      if (errCount > 0) {
        notes.push(`${errCount} error(s): ${res.errors?.[0] ?? ""}`);
      }
      if (notes.length > 0) {
        this.deps.onToast(`Cross-workspace paste: ${notes.join("; ")}.`, errCount > 0);
      } else if (!dstOp && skippedConf === 0) {
        this.deps.onToast("Nothing was pasted.");
      }
    } catch (err) {
      const msg = formatError(err);
      if (msg.toLowerCase().includes("canceled") || msg.toLowerCase().includes("cancelled")) {
        this.deps.onToast("Transfer cancelled.");
        if (this.deps.getWorkspaceKey() === dstWsKey) {
          await this.deps.fileTree.refreshAllExpanded();
        }
        return;
      }
      this.deps.onToast(`Paste failed: ${msg}`, true);
    }
  }

  public async handleNativeFilesDropped(ev: FilesDroppedEvent): Promise<void> {
    const rawRef = this.deps.fsClient.getRef();
    const wsKey = this.deps.getWorkspaceKey();
    if (!rawRef || !wsKey) {
      await rpc.fsDiscardDrop(ev.token).catch(() => undefined);
      this.deps.onToast("Open a project before dropping files into the explorer.", true);
      return;
    }
    const ref: FSRef = { ...rawRef };
    if (ev.tooManyEntries) {
      await rpc.fsDiscardDrop(ev.token).catch(() => undefined);
      this.deps.onToast("Drop exceeds the 10,000-entry safety limit.", true);
      return;
    }

    try {
      const prep = await rpc.fsPrepareDrop({
        token: ev.token,
        ref,
        targetRel: ev.targetRel,
      });
      if (prep.tooManyEntries) {
        await rpc.fsDiscardDrop(ev.token).catch(() => undefined);
        this.deps.onToast("Drop exceeds the 10,000-entry safety limit.", true);
        return;
      }

      if (prep.totalBytes >= LARGE_DROP_CONFIRM_BYTES) {
        const destLabel = ev.targetRel || this.deps.getWorkspaceLabel();
        const ok = await confirmAction({
          title: `Upload ${formatBytesHuman(prep.totalBytes)}?`,
          body: `Copy ${prep.entryCount} item(s) (${formatBytesHuman(prep.totalBytes)}) into "${destLabel}"?`,
          confirmLabel: "Upload",
        });
        if (!ok) {
          await rpc.fsDiscardDrop(ev.token).catch(() => undefined);
          return;
        }
      }

      const conflicts = prep.conflicts ?? [];
      const resolutions: Record<string, "replace" | "keepBoth" | "skip"> = {};
      let applyAllPolicy: "replace" | "keepBoth" | "skip" | null = null;
      for (let i = 0; i < conflicts.length; i++) {
        const conflictPath = conflicts[i];
        if (!conflictPath) continue;
        if (applyAllPolicy) {
          resolutions[conflictPath] = applyAllPolicy;
          continue;
        }
        const decision = await promptDropConflict(conflictPath, conflicts.length - i - 1);
        if (!decision) {
          await rpc.fsDiscardDrop(ev.token).catch(() => undefined);
          return;
        }
        resolutions[conflictPath] = decision.policy;
        if (decision.applyToAll) {
          applyAllPolicy = decision.policy;
        }
      }

      const jobId = `up-${Date.now()}-${Math.random().toString(16).slice(2, 8)}`;
      const dismissBanner = this.mountUploadProgressBanner(jobId, ev.names[0] ?? "files");
      let res;
      try {
        res = await rpc.fsUploadDropped({
          token: ev.token,
          jobId,
          ref,
          targetRel: ev.targetRel,
          resolutions,
        });
      } finally {
        dismissBanner();
      }

      if (res.uploadedTopPaths.length > 0) {
        const op: FileOpRecord = {
          kind: "upload",
          uploadedPaths: res.uploadedTopPaths,
          replaced: (res.replaced ?? []).map((r) => ({ path: r.path, trashId: r.trashId })),
        };
        this.history.record(wsKey, op);
        if (this.deps.getWorkspaceKey() === wsKey) {
          await this.deps.fileTree.refreshDirsForPaths(res.uploadedTopPaths);
        }
        this.notifyUndoableOp(wsKey, ref, op, describeFileOp(op, "do"));
      } else if ((res.skipped ?? 0) > 0) {
        this.deps.onToast(`Skipped ${res.skipped} item(s).`);
      }
    } catch (err) {
      const msg = formatError(err);
      if (msg.toLowerCase().includes("canceled") || msg.toLowerCase().includes("cancelled")) {
        this.deps.onToast("Upload cancelled.");
        if (this.deps.getWorkspaceKey() === wsKey) {
          await this.deps.fileTree.refreshAllExpanded();
        }
        return;
      }
      this.deps.onToast(`Upload failed: ${msg}`, true);
    }
  }

  private mountUploadProgressBanner(
    jobId: string,
    firstItem: string,
    verb = "Uploading",
  ): () => void {
    const labelEl = el("span", {
      className: "sag-undo-toast-text",
      text: `${verb} ${firstItem}…`,
    });
    const cancelBtn = btn("Cancel", "sag-undo-toast-btn", () => {
      cancelBtn.disabled = true;
      void rpc.fsCancelUpload(jobId);
    });
    const box = el(
      "div",
      {
        className: "sag-undo-toast sag-upload-progress-toast",
        attrs: { role: "status", "aria-live": "polite" },
      },
      [labelEl, el("div", { className: "sag-undo-toast-actions" }, [cancelBtn])],
    );
    this.deps.rootEl.appendChild(box);
    this.activeUploadBanners.set(jobId, { box, labelEl, verb });
    return () => {
      this.activeUploadBanners.delete(jobId);
      box.remove();
    };
  }

  private notifyUndoableOp(wsKey: string, pinnedRef: FSRef, op: FileOpRecord, summary: string): void {
    const shortcut = this.deps.isMac ? "⌘Z" : "Ctrl+Z";
    this.deps.rightPanel.announce(`${summary}. Press ${shortcut} to undo.`);
    this.undoToasts.show(summary, () => {
      void this.runSpecificUndo(wsKey, pinnedRef, op);
    });
  }
}

function promptDropConflict(
  conflictRel: string,
  remainingCount: number,
): Promise<{ policy: "replace" | "keepBoth" | "skip"; applyToAll: boolean } | null> {
  return new Promise((resolve) => {
    let chosen: "replace" | "keepBoth" | "skip" | null = null;
    const applyAllCheckbox = el("input", {
      id: "sag-drop-apply-all",
      className: "form-check-input",
      attrs: { type: "checkbox" },
    });
    const applyAllRow =
      remainingCount > 0
        ? el("div", { className: "form-check mb-3" }, [
            applyAllCheckbox,
            el("label", {
              className: "form-check-label small text-secondary",
              text: `Apply to all ${remainingCount + 1} conflicting items`,
              attrs: { for: "sag-drop-apply-all" },
            }),
          ])
        : null;

    const finish = (policy: "replace" | "keepBoth" | "skip"): void => {
      chosen = policy;
      dialog.close();
    };
    const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => dialog.close());
    const skipBtn = btn("Skip", "btn btn-sm btn-outline-light", () => finish("skip"));
    const keepBothBtn = btn("Keep Both", "btn btn-sm btn-outline-primary", () => finish("keepBoth"));
    const replaceBtn = btn("Replace", "btn btn-sm btn-danger", () => finish("replace"));

    const dialog = el(
      "dialog",
      {
        className: "sag-dialog sag-confirm-dialog shadow-lg",
        attrs: { "aria-labelledby": "sag-drop-conflict-title", role: "alertdialog" },
      },
      [
        el("div", { className: "px-3 py-3" }, [
          el("h2", {
            id: "sag-drop-conflict-title",
            className: "h6 fw-semibold mb-2",
            text: `"${baseNameOfRel(conflictRel)}" already exists`,
          }),
          el("p", {
            className: "small mb-3 pre-wrap",
            text: `An item named "${conflictRel}" already exists in this location. Replacing moves the existing item to the project trash so you can undo.`,
          }),
          ...(applyAllRow ? [applyAllRow] : []),
          el("div", { className: "d-flex justify-content-end gap-2 flex-wrap" }, [
            cancelBtn,
            skipBtn,
            keepBothBtn,
            replaceBtn,
          ]),
        ]),
      ],
    );
    dialog.addEventListener("close", () => {
      dialog.remove();
      if (!chosen) {
        resolve(null);
        return;
      }
      resolve({
        policy: chosen,
        applyToAll: remainingCount > 0 && applyAllCheckbox.checked,
      });
    });
    document.body.appendChild(dialog);
    dialog.showModal();
    keepBothBtn.focus();
  });
}

function promptCrossWorkspaceConflict(
  conflicts: readonly string[],
): Promise<"skip" | "keep_both" | "replace" | null> {
  return new Promise((resolve) => {
    let chosen: "skip" | "keep_both" | "replace" | null = null;
    const finish = (policy: "skip" | "keep_both" | "replace"): void => {
      chosen = policy;
      dialog.close();
    };
    const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => dialog.close());
    const skipBtn = btn("Skip", "btn btn-sm btn-outline-light", () => finish("skip"));
    const keepBothBtn = btn("Keep Both", "btn btn-sm btn-outline-primary", () =>
      finish("keep_both"),
    );
    const replaceBtn = btn("Replace", "btn btn-sm btn-danger", () => finish("replace"));

    const title =
      conflicts.length === 1
        ? `"${baseNameOfRel(conflicts[0] ?? "")}" already exists`
        : `${conflicts.length} items already exist`;
    const listText = formatConfirmPathList(conflicts, 8);

    const dialog = el(
      "dialog",
      {
        className: "sag-dialog sag-confirm-dialog shadow-lg",
        attrs: { "aria-labelledby": "sag-xpaste-conflict-title", role: "alertdialog" },
      },
      [
        el("div", { className: "px-3 py-3" }, [
          el("h2", {
            id: "sag-xpaste-conflict-title",
            className: "h6 fw-semibold mb-2",
            text: title,
          }),
          el("p", {
            className: "small mb-3 pre-wrap",
            text: `${listText}\n\nChoose how to handle existing items in the destination workspace. Replacing moves existing items to project trash so you can undo.`,
          }),
          el("div", { className: "d-flex justify-content-end gap-2 flex-wrap" }, [
            cancelBtn,
            skipBtn,
            keepBothBtn,
            replaceBtn,
          ]),
        ]),
      ],
    );
    dialog.addEventListener("close", () => {
      dialog.remove();
      resolve(chosen);
    });
    document.body.appendChild(dialog);
    dialog.showModal();
    keepBothBtn.focus();
  });
}
