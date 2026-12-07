import { confirmAction } from "./confirm.ts";
import { formatError } from "./dom.ts";
import { FileEditorTab } from "./editor.ts";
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
  type FileOpsDriver,
} from "./file_ops.ts";
import type { FileTree } from "./file_tree.ts";
import type { WorkspaceFSClient } from "./fs_client.ts";
import { baseNameOfRel } from "./panel_tabs.ts";
import { UndoToastStack, openRecentlyDeletedDialog } from "./recently_deleted_dialog.ts";
import type { RightPanel } from "./right_panel.ts";
import { openRowMenu, type RowMenuItem } from "./rowmenu.ts";
import { rpc } from "./rpc.ts";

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
  onDownloadPaths?(relPaths: string[]): void;
  onToast(msg: string, isError?: boolean): void;
}

interface InternalFileClipboard {
  wsKey: string;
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
    } else if (hasSelection && !isLocal) {
      items.push({
        label: "Download…",
        separatorBefore: items.length > 0,
        disabled: !this.deps.onDownloadPaths,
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

    const canPaste = Boolean(this.clipboard && this.clipboard.wsKey === wsKey && this.clipboard.paths.length > 0);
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
        label: "Paste",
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
    if (!this.deps.getWorkspaceKey()) return;
    this.deps.rightPanel.setCollapsed(false);
    await this.deps.fileTree.beginInlineCreate(
      parentDirRel,
      kind,
      this.deps.isWindowsTargetHost(),
      async (createdRel) => {
        try {
          const res = await this.deps.fsClient.create(createdRel, kind);
          if (!res) return false;
          const wsKey = this.deps.getWorkspaceKey();
          const op = { kind: "create" as const, createdPath: res.entry.path, entryKind: kind };
          this.history.record(wsKey, op);
          await this.deps.fileTree.refreshDirsForPaths([res.entry.path]);
          await this.deps.fileTree.revealPath(res.entry.path);
          if (kind === "file") {
            this.deps.openFile(res.entry.path, true);
          }
          this.notifyUndoableOp(describeFileOp(op, "do"));
          return true;
        } catch (err) {
          this.deps.onToast(`Create failed: ${formatError(err)}`, true);
          return false;
        }
      },
    );
  }

  public async requestRename(relPath: string): Promise<void> {
    if (!this.deps.getWorkspaceKey()) return;
    await this.deps.fileTree.beginInlineRename(
      relPath,
      this.deps.isWindowsTargetHost(),
      async (nextRel) => {
        try {
          const res = await this.deps.fsClient.rename(relPath, nextRel, false);
          if (!res) return false;
          this.applyPathRemap(relPath, res.entry.path);
          const wsKey = this.deps.getWorkspaceKey();
          const op = { kind: "rename" as const, moves: [{ from: relPath, to: res.entry.path }] };
          this.history.record(wsKey, op);
          await this.deps.fileTree.refreshDirsForPaths([relPath, res.entry.path]);
          this.deps.fileTree.model.selectSingle(res.entry.path);
          this.deps.fileTree.renderNow();
          this.notifyUndoableOp(describeFileOp(op, "do"));
          return true;
        } catch (err) {
          this.deps.onToast(`Rename failed: ${formatError(err)}`, true);
          return false;
        }
      },
    );
  }

  public async requestDelete(roots: readonly string[]): Promise<void> {
    if (roots.length === 0 || !this.deps.getWorkspaceKey()) return;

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
      const res = await this.deps.fsClient.trash([...roots], false);
      if (!res) return;
      const trashed = res.items
        .filter((it): it is { trashId: string; path: string; kind: string; bytes: number } => Boolean(it.trashId))
        .map((it) => ({ path: it.path, trashId: it.trashId }));
      this.markTabsUnderPathsDeleted(roots, true);
      await this.deps.fileTree.refreshDirsForPaths(roots);
      if (trashed.length > 0) {
        const op = { kind: "trash" as const, trashed };
        this.history.record(this.deps.getWorkspaceKey(), op);
        this.notifyUndoableOp(describeFileOp(op, "do"));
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
          await this.deps.fsClient.trash([...roots], true);
          this.markTabsUnderPathsDeleted(roots, true);
          await this.deps.fileTree.refreshDirsForPaths(roots);
          this.deps.onToast(`Permanently deleted ${noun}.`);
        } catch (permErr) {
          this.deps.onToast(`Permanent delete failed: ${formatError(permErr)}`, true);
        }
        return;
      }
      this.deps.onToast(`Delete failed: ${msg}`, true);
    }
  }

  public async duplicatePaths(roots: readonly string[]): Promise<void> {
    const wsKey = this.deps.getWorkspaceKey();
    if (!wsKey || roots.length === 0) return;

    const copies: Array<{ from: string; to: string }> = [];
    const touched: string[] = [];
    try {
      for (const src of roots) {
        const parent = parentDirRel(src);
        const siblings = await this.fetchSiblingNames(parent);
        const dupName = nextDuplicateName(baseNameOfRel(src), siblings);
        const dst = joinRelPath(parent, dupName);
        const res = await this.deps.fsClient.copy(src, dst);
        if (res) {
          copies.push({ from: src, to: res.entry.path });
          touched.push(res.entry.path);
          siblings.add(dupName);
        }
      }
      if (copies.length > 0) {
        const op = { kind: "copy" as const, copies };
        this.history.record(wsKey, op);
        await this.deps.fileTree.refreshDirsForPaths(touched);
        const last = touched[touched.length - 1];
        if (last) {
          this.deps.fileTree.model.selectSingle(last);
          this.deps.fileTree.renderNow();
        }
        this.notifyUndoableOp(describeFileOp(op, "do"));
      }
    } catch (err) {
      this.deps.onToast(`Duplicate failed: ${formatError(err)}`, true);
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
      if (selectedRoots.length === 0) return;
      this.clipboard = { wsKey, mode: action, paths: [...selectedRoots] };
      this.deps.rightPanel.announce(
        `${action === "cut" ? "Cut" : "Copied"} ${selectedRoots.length} ${selectedRoots.length === 1 ? "item" : "items"}.`,
      );
      return;
    }

    if (!this.clipboard || this.clipboard.wsKey !== wsKey || this.clipboard.paths.length === 0) {
      return;
    }
    const { mode, paths } = this.clipboard;
    if (mode === "cut") {
      this.clipboard = null;
      void this.moveOrCopyBatch(paths, targetDirRel, false);
    } else {
      void this.moveOrCopyBatch(paths, targetDirRel, true);
    }
  }

  public handleInternalDrop(sources: readonly string[], destDirRel: string, copy: boolean): void {
    void this.moveOrCopyBatch(sources, destDirRel, copy);
  }

  public openRecentlyDeleted(): void {
    if (!this.deps.getWorkspaceKey()) return;
    openRecentlyDeletedDialog({
      workspaceLabel: this.deps.getWorkspaceLabel(),
      listTrash: async () => {
        const res = await this.deps.fsClient.trashList();
        return res?.items ?? [];
      },
      restoreItems: async (trashIds, overwrite) => {
        const res = await this.deps.fsClient.restore(trashIds, overwrite);
        return {
          restoredPaths: (res?.restored ?? []).map((r) => r.path),
          conflicts: res?.conflicts ?? [],
        };
      },
      purgeItems: async (trashIds) => {
        await this.deps.fsClient.trashPurge(trashIds);
      },
      onRestored: (restoredPaths) => {
        this.markTabsUnderPathsDeleted(restoredPaths, false);
        void this.deps.fileTree.refreshDirsForPaths(restoredPaths);
      },
      onToast: (msg, isErr) => this.deps.onToast(msg, isErr),
    });
  }

  public async runUndo(): Promise<boolean> {
    const wsKey = this.deps.getWorkspaceKey();
    if (!wsKey || !this.history.canUndo(wsKey)) return false;

    const top = this.history.peekUndo(wsKey);
    if (top?.kind === "create") {
      const dirty = this.findDirtyTabsUnderPaths([top.createdPath]);
      if (dirty.length > 0) {
        const ok = await confirmAction({
          title: `Undo creating "${baseNameOfRel(top.createdPath)}"?`,
          body: `"${top.createdPath}" has unsaved edits in the editor. Undoing create will move it to project trash.`,
          confirmLabel: "Move to Trash",
          danger: true,
        });
        if (!ok) return true;
      }
    }

    try {
      const undone = await this.history.undo(wsKey, this.buildDriver());
      if (!undone) return false;
      await this.deps.fileTree.refreshAllExpanded();
      const msg = describeFileOp(undone, "undo");
      this.deps.rightPanel.announce(msg);
      this.undoToasts.show(msg);
      return true;
    } catch (err) {
      this.deps.onToast(formatError(err), true);
      return true;
    }
  }

  public async runRedo(): Promise<boolean> {
    const wsKey = this.deps.getWorkspaceKey();
    if (!wsKey || !this.history.canRedo(wsKey)) return false;

    try {
      const redone = await this.history.redo(wsKey, this.buildDriver());
      if (!redone) return false;
      await this.deps.fileTree.refreshAllExpanded();
      const msg = describeFileOp(redone, "redo");
      this.deps.rightPanel.announce(msg);
      this.undoToasts.show(msg);
      return true;
    } catch (err) {
      this.deps.onToast(formatError(err), true);
      return true;
    }
  }

  private async moveOrCopyBatch(
    sources: readonly string[],
    destDirRel: string,
    copy: boolean,
  ): Promise<void> {
    const wsKey = this.deps.getWorkspaceKey();
    if (!wsKey || sources.length === 0) return;

    const cleanDest = destDirRel.replace(/^\/+|\/+$/g, "");
    try {
      const siblings = await this.fetchSiblingNames(cleanDest);
      if (copy) {
        const copies: Array<{ from: string; to: string }> = [];
        const touched: string[] = [];
        for (const src of sources) {
          if (cleanDest === src || cleanDest.startsWith(`${src}/`)) {
            this.deps.onToast(`Cannot copy "${src}" into itself.`, true);
            continue;
          }
          const name = nextPasteCopyName(baseNameOfRel(src), siblings);
          const dst = joinRelPath(cleanDest, name);
          const res = await this.deps.fsClient.copy(src, dst);
          if (res) {
            copies.push({ from: src, to: res.entry.path });
            touched.push(res.entry.path);
            siblings.add(name);
          }
        }
        if (copies.length > 0) {
          const op = { kind: "copy" as const, copies };
          this.history.record(wsKey, op);
          await this.deps.fileTree.refreshDirsForPaths(touched);
          this.notifyUndoableOp(describeFileOp(op, "do"));
        }
        return;
      }

      const moves: Array<{ from: string; to: string }> = [];
      const touched: string[] = [];
      for (const src of sources) {
        const base = baseNameOfRel(src);
        const dst = joinRelPath(cleanDest, base);
        if (dst === src) continue;
        if (cleanDest === src || cleanDest.startsWith(`${src}/`)) {
          this.deps.onToast(`Cannot move "${src}" into itself.`, true);
          continue;
        }
        const res = await this.deps.fsClient.rename(src, dst, false);
        if (res) {
          this.applyPathRemap(src, res.entry.path);
          moves.push({ from: src, to: res.entry.path });
          touched.push(src, res.entry.path);
          siblings.add(base);
        }
      }
      if (moves.length > 0) {
        const op = { kind: "rename" as const, moves };
        this.history.record(wsKey, op);
        await this.deps.fileTree.refreshDirsForPaths(touched);
        this.notifyUndoableOp(describeFileOp(op, "do"));
      }
    } catch (err) {
      this.deps.onToast(`${copy ? "Copy" : "Move"} failed: ${formatError(err)}`, true);
    }
  }

  private buildDriver(): FileOpsDriver {
    return {
      create: async (relPath, kind) => {
        await this.deps.fsClient.create(relPath, kind);
      },
      rename: async (from, to) => {
        await this.deps.fsClient.rename(from, to, false);
        this.applyPathRemap(from, to);
      },
      copy: async (from, to) => {
        await this.deps.fsClient.copy(from, to);
      },
      trash: async (paths) => {
        const res = await this.deps.fsClient.trash(paths, false);
        this.markTabsUnderPaths(paths, true);
        return (res?.items ?? [])
          .filter((it): it is { trashId: string; path: string; kind: string; bytes: number } => Boolean(it.trashId))
          .map((it) => ({ path: it.path, trashId: it.trashId }));
      },
      restore: async (trashIds) => {
        const res = await this.deps.fsClient.restore(trashIds, false);
        const restoredPaths = (res?.restored ?? []).map((r) => r.path);
        this.markTabsUnderPaths(restoredPaths, false);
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

  private applyPathRemap(fromRel: string, toRel: string): void {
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
    for (const [id, ctrl] of this.deps.rightPanel.getControllers()) {
      if (!(ctrl instanceof FileEditorTab)) continue;
      if (roots.some((r) => ctrl.relPath === r || ctrl.relPath.startsWith(`${r}/`))) {
        this.deps.rightPanel.setTabDeleted(id, deleted);
      }
    }
  }

  private async fetchSiblingNames(dirRel: string): Promise<Set<string>> {
    if (!this.deps.fileTree.model.hasLoadedDir(dirRel)) {
      const out = await this.deps.fsClient.list(dirRel);
      if (out) {
        this.deps.fileTree.model.setDirEntries(
          dirRel,
          out.res.entries ?? [],
          out.res.total,
          Boolean(out.res.truncated),
        );
      }
    }
    return this.deps.fileTree.model.getSiblingNames(dirRel);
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

  private notifyUndoableOp(summary: string): void {
    const shortcut = this.deps.isMac ? "⌘Z" : "Ctrl+Z";
    this.deps.rightPanel.announce(`${summary}. Press ${shortcut} to undo.`);
    this.undoToasts.show(summary, () => {
      void this.runUndo();
    });
  }
}
