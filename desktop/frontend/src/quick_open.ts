import { clearNode, el, formatError, isIMEComposing } from "./dom.ts";
import { renderEntryIcon, renderPanelIcon } from "./file_icons.ts";
import type { WorkspaceFSClient } from "./fs_client.ts";
import { rankQuickOpenPaths, type FuzzyMatchResult } from "./fuzzy.ts";
import { baseNameOfRel } from "./panel_tabs.ts";

export interface QuickOpenCallbacks {
  fsClient: WorkspaceFSClient;
  isMac: boolean;
  getWorkspaceLabel(): string;
  getRecents(): string[];
  onOpenFile(relPath: string, pin: boolean): void;
  onRevealInTree(relPath: string): void;
  onToast(message: string, isError?: boolean): void;
}

/**
 * Keyboard-first Quick Open (`Cmd/Ctrl+P`) modal palette over a workspace-cached
 * `fs/index` path list, showing recent files first when the query is empty and
 * highlighting matched characters with zero `innerHTML`.
 */
export class QuickOpenController {
  private readonly cb: QuickOpenCallbacks;
  private excludePatterns: string[] = [".git", ".DS_Store", "Thumbs.db"];

  private cachedEpoch = -1;
  private cachedPaths: string[] | null = null;
  private cachedTruncated = false;
  private loadingPromise: Promise<void> | null = null;

  private activeDialog: HTMLDialogElement | null = null;

  constructor(cb: QuickOpenCallbacks) {
    this.cb = cb;
  }

  public setExcludePatterns(patterns: readonly string[]): void {
    this.excludePatterns = [...patterns];
  }

  public invalidateCache(): void {
    this.cachedPaths = null;
    this.cachedEpoch = -1;
  }

  public isOpen(): boolean {
    return Boolean(this.activeDialog?.open);
  }

  public close(): void {
    if (this.activeDialog?.open) {
      this.activeDialog.close();
    }
  }

  public async open(initialQuery = ""): Promise<void> {
    if (this.activeDialog?.open) {
      const inp = this.activeDialog.querySelector<HTMLInputElement>("#sag-quick-open-input");
      if (inp) {
        if (initialQuery) inp.value = initialQuery;
        inp.focus();
        inp.select();
      }
      return;
    }

    if (!this.cb.fsClient.getRef()) {
      this.cb.onToast("Open a project first to search workspace files.");
      return;
    }

    const previouslyFocused =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;

    const wsLabel = this.cb.getWorkspaceLabel();
    const input = el("input", {
      id: "sag-quick-open-input",
      className: "sag-quick-open-input",
      attrs: {
        type: "search",
        placeholder: `Search files by name in ${wsLabel}…`,
        role: "combobox",
        "aria-label": `Quick Open files in ${wsLabel}`,
        "aria-autocomplete": "list",
        "aria-expanded": "true",
        "aria-controls": "sag-quick-open-list",
        autocomplete: "off",
        spellcheck: "false",
      },
    });
    input.value = initialQuery;

    const listEl = el("div", {
      id: "sag-quick-open-list",
      className: "sag-quick-open-list",
      attrs: { role: "listbox", "aria-label": "Matching workspace files" },
    });

    const hintRight = this.cb.isMac
      ? "↵ Open · ⌥↵ Preview · Esc Close"
      : "Enter Open · Alt+Enter Preview · Esc Close";
    const statusLeftEl = el("span", { className: "sag-quick-open-meta", text: "Loading index…" });
    const footerEl = el("div", { className: "sag-quick-open-footer" }, [
      statusLeftEl,
      el("span", { className: "sag-quick-open-hints", text: hintRight }),
    ]);

    const headerEl = el("div", { className: "sag-quick-open-header" }, [
      renderPanelIcon("search", 15),
      input,
    ]);

    const dialog = el(
      "dialog",
      {
        className: "sag-dialog sag-quick-open-dialog shadow-lg",
        attrs: { "aria-label": "Quick Open" },
      },
      [headerEl, listEl, footerEl],
    );

    let results: FuzzyMatchResult[] = [];
    let selectedIdx = 0;
    let accepted = false;

    const syncSelectionDom = (): void => {
      const children = listEl.children;
      for (let i = 0; i < children.length; i++) {
        const node = children[i];
        if (!(node instanceof HTMLElement)) continue;
        const active = i === selectedIdx;
        node.classList.toggle("is-selected", active);
        node.setAttribute("aria-selected", active ? "true" : "false");
        if (active) {
          input.setAttribute("aria-activedescendant", node.id);
          node.scrollIntoView({ block: "nearest" });
        }
      }
    };

    const pickItem = (idx: number, pin: boolean): void => {
      const item = results[idx];
      if (!item) return;
      if (pin) {
        accepted = true;
        dialog.close();
      }
      this.cb.onOpenFile(item.path, pin);
      if (pin) {
        this.cb.onRevealInTree(item.path);
      }
    };

    const renderList = (): void => {
      clearNode(listEl);
      if (this.cachedPaths === null) {
        listEl.appendChild(
          el("div", { className: "sag-quick-open-empty", text: "Indexing workspace files…" }),
        );
        return;
      }

      results = rankQuickOpenPaths({
        paths: this.cachedPaths,
        query: input.value,
        recents: this.cb.getRecents(),
        excludePatterns: this.excludePatterns,
        limit: 60,
      });
      selectedIdx = 0;

      const totalCount = this.cachedPaths.length;
      statusLeftEl.textContent = this.cachedTruncated
        ? `Showing top matches from first ${totalCount.toLocaleString()} files`
        : `${totalCount.toLocaleString()} files indexed`;

      if (results.length === 0) {
        input.removeAttribute("aria-activedescendant");
        listEl.appendChild(
          el("div", {
            className: "sag-quick-open-empty",
            text: input.value.trim() ? "No matching files found." : "Workspace has no indexed files.",
          }),
        );
        return;
      }

      results.forEach((item, idx) => {
        const slashIdx = item.path.lastIndexOf("/");
        const baseStart = slashIdx + 1;
        const baseName = baseNameOfRel(item.path);
        const dirName = slashIdx > 0 ? item.path.slice(0, slashIdx) : "";
        const hitSet = new Set(item.matchIndexes);

        const rowId = `sag-qo-opt-${idx}`;
        const row = el(
          "div",
          {
            id: rowId,
            className: `sag-quick-open-row${idx === 0 ? " is-selected" : ""}`,
            attrs: {
              role: "option",
              "aria-selected": idx === 0 ? "true" : "false",
            },
          },
          [
            renderEntryIcon(baseName, "file"),
            buildHighlightedSpan("sag-quick-open-name", baseName, baseStart, hitSet),
            ...(dirName
              ? [buildHighlightedSpan("sag-quick-open-dir", dirName, 0, hitSet)]
              : []),
            ...(item.recent && !input.value.trim()
              ? [el("span", { className: "sag-quick-open-badge", text: "recent" })]
              : []),
          ],
        );
        row.addEventListener("mouseenter", () => {
          if (selectedIdx !== idx) {
            selectedIdx = idx;
            syncSelectionDom();
          }
        });
        row.addEventListener("mousedown", (ev) => {
          ev.preventDefault();
        });
        row.addEventListener("click", (ev) => {
          pickItem(idx, !ev.altKey);
        });
        listEl.appendChild(row);
      });
      syncSelectionDom();
    };

    input.addEventListener("input", () => {
      renderList();
    });

    input.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (ev.key === "ArrowDown" || (ev.ctrlKey && !ev.metaKey && ev.key.toLowerCase() === "n")) {
        ev.preventDefault();
        if (results.length > 0) {
          selectedIdx = (selectedIdx + 1) % results.length;
          syncSelectionDom();
        }
        return;
      }
      if (ev.key === "ArrowUp" || (ev.ctrlKey && !ev.metaKey && ev.key.toLowerCase() === "p")) {
        ev.preventDefault();
        if (results.length > 0) {
          selectedIdx = (selectedIdx - 1 + results.length) % results.length;
          syncSelectionDom();
        }
        return;
      }
      if (ev.key === "Enter") {
        ev.preventDefault();
        pickItem(selectedIdx, !ev.altKey);
        return;
      }
      if (ev.key === "Escape") {
        ev.preventDefault();
        dialog.close();
      }
    });

    dialog.addEventListener("click", (ev) => {
      if (ev.target === dialog) {
        dialog.close();
      }
    });

    dialog.addEventListener("close", () => {
      dialog.remove();
      if (this.activeDialog === dialog) {
        this.activeDialog = null;
      }
      if (!accepted) {
        previouslyFocused?.focus();
      }
    });

    this.activeDialog = dialog;
    document.body.appendChild(dialog);
    dialog.showModal();
    renderList();
    input.focus();
    if (initialQuery) {
      input.select();
    }

    await this.ensureIndexLoaded();
    if (this.activeDialog === dialog && dialog.open) {
      renderList();
    }
  }

  private async ensureIndexLoaded(): Promise<void> {
    while (true) {
      const curEpoch = this.cb.fsClient.epoch();
      if (this.cachedPaths !== null && this.cachedEpoch === curEpoch) {
        return;
      }
      if (this.loadingPromise) {
        await this.loadingPromise;
        continue;
      }
      let run: Promise<void> | null = null;
      run = (async () => {
        try {
          const res = await this.cb.fsClient.index();
          if (res && this.cb.fsClient.epoch() === curEpoch) {
            this.cachedEpoch = curEpoch;
            this.cachedPaths = res.paths ?? [];
            this.cachedTruncated = Boolean(res.truncated);
          }
        } catch (err) {
          this.cb.onToast(`Quick Open index failed: ${formatError(err)}`, true);
          if (this.cb.fsClient.epoch() === curEpoch && this.cachedPaths === null) {
            this.cachedEpoch = curEpoch;
            this.cachedPaths = [];
          }
        } finally {
          if (this.loadingPromise === run) {
            this.loadingPromise = null;
          }
        }
      })();
      this.loadingPromise = run;
      await run;
      if (this.cb.fsClient.epoch() === curEpoch) {
        return;
      }
    }
  }
}

function buildHighlightedSpan(
  className: string,
  text: string,
  globalOffset: number,
  hitSet: ReadonlySet<number>,
): HTMLSpanElement {
  const wrap = el("span", { className });
  if (hitSet.size === 0) {
    wrap.textContent = text;
    return wrap;
  }
  let runStart = 0;
  let inHit = hitSet.has(globalOffset);
  for (let i = 1; i <= text.length; i++) {
    const nextHit = i < text.length ? hitSet.has(globalOffset + i) : !inHit;
    if (nextHit !== inHit || i === text.length) {
      const slice = text.slice(runStart, i);
      if (slice) {
        if (inHit) {
          wrap.appendChild(el("mark", { className: "sag-fuzzy-hit", text: slice }));
        } else {
          wrap.appendChild(document.createTextNode(slice));
        }
      }
      runStart = i;
      inHit = nextHit;
    }
  }
  return wrap;
}
