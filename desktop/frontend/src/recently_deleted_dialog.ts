import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError } from "./dom.ts";
import { formatBytesHuman } from "./editor.ts";
import { renderEntryIcon } from "./file_icons.ts";
import { baseNameOfRel } from "./panel_tabs.ts";
import type { FSTrashEntry } from "./types.ts";

const MAX_STACKED_TOASTS = 3;
const UNDO_TOAST_TTL_MS = 6500;

/**
 * Stacked bottom-right toast tray supporting inline `Undo` actions so rapid
 * file operations never overwrite each other's undo prompt.
 */
export class UndoToastStack {
  private readonly hostEl: HTMLDivElement;

  constructor(parent: HTMLElement) {
    this.hostEl = el("div", {
      className: "sag-undo-toast-stack",
      attrs: { role: "region", "aria-label": "File operation notifications" },
    });
    parent.appendChild(this.hostEl);
  }

  public show(message: string, onUndo?: (() => void) | undefined): void {
    while (this.hostEl.children.length >= MAX_STACKED_TOASTS) {
      this.hostEl.firstElementChild?.remove();
    }

    let timer: ReturnType<typeof setTimeout> | null = null;
    const dismiss = () => {
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
      card.remove();
    };

    const actions: HTMLElement[] = [];
    if (onUndo) {
      const undoBtn = btn("Undo", "btn btn-sm btn-link sag-undo-toast-btn", () => {
        dismiss();
        onUndo();
      });
      actions.push(undoBtn);
    }
    const closeBtn = el("button", {
      className: "sag-undo-toast-close",
      text: "×",
      attrs: { type: "button", "aria-label": "Dismiss notification" },
    });
    closeBtn.addEventListener("click", dismiss);
    actions.push(closeBtn);

    const card = el("div", { className: "sag-undo-toast", attrs: { role: "status" } }, [
      el("span", { className: "sag-undo-toast-text", text: message }),
      el("div", { className: "sag-undo-toast-actions" }, actions),
    ]);

    this.hostEl.appendChild(card);
    timer = setTimeout(dismiss, UNDO_TOAST_TTL_MS);
  }
}

export interface RecentlyDeletedDialogDeps {
  workspaceLabel: string;
  listTrash(): Promise<FSTrashEntry[]>;
  restoreItems(trashIds: string[], overwrite: boolean): Promise<{ restoredPaths: string[]; conflicts: string[] }>;
  trashExistingPath(relPath: string): Promise<void>;
  purgeItems(trashIds: string[]): Promise<void>;
  onRestored(restoredPaths: string[]): void;
  onToast(msg: string, isError?: boolean): void;
}

/**
 * Opens the accessible native `<dialog>` listing items in `<root>/.sagittarius/trash`
 * (surviving restarts within `files.trashRetentionDays`) with Restore and
 * confirmed Delete Permanently controls.
 */
export function openRecentlyDeletedDialog(deps: RecentlyDeletedDialogDeps): void {
  const listEl = el("div", { className: "sag-trash-list" });
  const emptyAllBtn = btn("Empty Trash…", "btn btn-sm btn-outline-danger", () => {
    void handleEmptyAll();
  });
  const closeBtn = btn("Close", "btn btn-sm btn-outline-secondary", () => {
    dialog.close();
  });

  const dialog = el(
    "dialog",
    {
      className: "sag-dialog sag-trash-dialog shadow-lg",
      attrs: { "aria-labelledby": "sag-trash-dialog-title" },
    },
    [
      el("div", { className: "d-flex flex-column gap-3 p-3" }, [
        el("div", { className: "d-flex align-items-center justify-content-between gap-2" }, [
          el("div", {}, [
            el("h2", {
              id: "sag-trash-dialog-title",
              className: "h6 fw-semibold mb-0",
              text: "Recently Deleted",
            }),
            el("div", {
              className: "text-secondary small",
              text: `${deps.workspaceLabel} · Recoverable within project trash retention`,
            }),
          ]),
          closeBtn,
        ]),
        listEl,
        el("div", { className: "d-flex justify-content-between align-items-center" }, [
          emptyAllBtn,
          el("span", {
            className: "text-secondary small",
            text: "Restored items return to their original workspace path.",
          }),
        ]),
      ]),
    ],
  );

  let currentItems: FSTrashEntry[] = [];
  let inFlight = false;
  let actionButtons: HTMLButtonElement[] = [];

  const syncButtonsDisabled = () => {
    emptyAllBtn.disabled = inFlight || currentItems.length === 0;
    for (const button of actionButtons) {
      button.disabled = inFlight;
    }
  };

  const renderItems = (items: FSTrashEntry[]) => {
    currentItems = items;
    actionButtons = [];
    clearNode(listEl);
    if (items.length === 0) {
      syncButtonsDisabled();
      listEl.appendChild(
        el("div", {
          className: "text-secondary small py-4 text-center",
          text: "Project trash is empty.",
        }),
      );
      return;
    }

    for (const item of items) {
      const name = baseNameOfRel(item.path);
      const entryKind = item.kind === "dir" ? "dir" : "file";
      const dateStr = formatDeletedTimestamp(item.deletedAt);
      const meta = `${item.path} · ${formatBytesHuman(item.bytes)} · ${dateStr}`;

      const restoreBtn = btn("Restore", "btn btn-sm btn-outline-light", () => {
        void handleRestore(item);
      });
      const purgeBtn = btn("Delete Permanently", "btn btn-sm btn-outline-danger", () => {
        void handlePurgeSingle(item);
      });
      actionButtons.push(restoreBtn, purgeBtn);

      listEl.appendChild(
        el("div", { className: "sag-trash-row" }, [
          renderEntryIcon(name, entryKind),
          el("div", { className: "sag-trash-row-meta min-w-0 flex-grow-1" }, [
            el("div", { className: "small fw-medium text-truncate", text: name }),
            el("div", { className: "text-secondary sag-trash-sub text-truncate", text: meta }),
          ]),
          el("div", { className: "d-flex align-items-center gap-1 flex-shrink-0" }, [
            restoreBtn,
            purgeBtn,
          ]),
        ]),
      );
    }
    syncButtonsDisabled();
  };

  const reload = async () => {
    currentItems = [];
    clearNode(listEl);
    actionButtons = [];
    emptyAllBtn.disabled = true;
    listEl.appendChild(
      el("div", { className: "text-secondary small py-3 text-center", text: "Loading…" }),
    );
    try {
      const items = await deps.listTrash();
      renderItems(items);
    } catch (err) {
      currentItems = [];
      clearNode(listEl);
      syncButtonsDisabled();
      listEl.appendChild(
        el("div", {
          className: "text-danger small py-3",
          text: `Failed to load project trash: ${formatError(err)}`,
        }),
      );
    }
  };

  const handleRestore = async (item: FSTrashEntry) => {
    if (inFlight) return;
    inFlight = true;
    syncButtonsDisabled();
    try {
      const res = await deps.restoreItems([item.trashId], false);
      if (res.conflicts.length > 0) {
        const overwrite = await confirmAction({
          title: `Replace existing "${item.path}"?`,
          body: `A file or folder now exists at "${item.path}". The current item will be moved to project trash before restoring.`,
          confirmLabel: "Replace",
          danger: true,
        });
        if (!overwrite) return;
        await deps.trashExistingPath(item.path);
        const restored = await deps.restoreItems([item.trashId], false);
        deps.onRestored(restored.restoredPaths);
      } else {
        deps.onRestored(res.restoredPaths);
      }
      await reload();
    } catch (err) {
      deps.onToast(`Restore failed: ${formatError(err)}`, true);
    } finally {
      inFlight = false;
      syncButtonsDisabled();
    }
  };

  const handlePurgeSingle = async (item: FSTrashEntry) => {
    if (inFlight) return;
    inFlight = true;
    syncButtonsDisabled();
    try {
      const ok = await confirmAction({
        title: `Permanently delete "${baseNameOfRel(item.path)}"?`,
        body: `This permanently deletes "${item.path}" from project trash and cannot be undone.`,
        confirmLabel: "Delete Permanently",
        danger: true,
      });
      if (!ok) return;
      await deps.purgeItems([item.trashId]);
      await reload();
    } catch (err) {
      deps.onToast(`Permanent delete failed: ${formatError(err)}`, true);
    } finally {
      inFlight = false;
      syncButtonsDisabled();
    }
  };

  const handleEmptyAll = async () => {
    if (inFlight || currentItems.length === 0) return;
    inFlight = true;
    syncButtonsDisabled();
    try {
      const ok = await confirmAction({
        title: `Empty project trash (${currentItems.length} ${currentItems.length === 1 ? "item" : "items"})?`,
        body: "All items in Recently Deleted for this workspace will be permanently removed. This cannot be undone.",
        confirmLabel: "Empty Trash",
        danger: true,
      });
      if (!ok) return;
      await deps.purgeItems(currentItems.map((i) => i.trashId));
      await reload();
    } catch (err) {
      deps.onToast(`Empty trash failed: ${formatError(err)}`, true);
    } finally {
      inFlight = false;
      syncButtonsDisabled();
    }
  };

  dialog.addEventListener("close", () => {
    dialog.remove();
  });
  document.body.appendChild(dialog);
  dialog.showModal();
  closeBtn.focus();
  void reload();
}

function formatDeletedTimestamp(iso: string): string {
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return iso;
  const diffSec = Math.max(0, Math.floor((Date.now() - ms) / 1000));
  if (diffSec < 60) return "just now";
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`;
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
  return `${Math.floor(diffSec / 86400)}d ago`;
}
