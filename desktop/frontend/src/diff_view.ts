/**
 * Virtualized unified/split diff viewport for the Changes tab.
 * Renders structured DiffHunks at 60fps using fixed-height row windowing,
 * lazy @codemirror/language-data + @lezer/highlight syntax highlighting,
 * expandable unchanged-line gaps, intra-line word highlights, per-hunk
 * Accept/Reject controls, and accessible screen-reader semantics.
 */
import { LanguageDescription, type Language } from "@codemirror/language";
import { languages } from "@codemirror/language-data";
import { classHighlighter, highlightCode } from "@lezer/highlight";
import { clearNode, el, btn } from "./dom.ts";
import type { DiffViewMode } from "./changes_model.ts";
import {
  buildSplitRows,
  buildUnifiedRows,
  computeVirtualWindow,
  type ExpandedGapMap,
  type SplitCell,
  type SplitDiffRow,
  type UnifiedDiffRow,
  type WordSpan,
} from "./diff_rows.ts";
import type { DiffHunk } from "./types.ts";

const ROW_HEIGHT_PX = 22;
const HIGHLIGHT_CACHE_CAP = 600;

export interface DiffViewCallbacks {
  onAcceptHunk?: (hunkId: string) => void;
  onRejectHunk?: (hunkId: string) => void;
  onExpandGap?: (gapId: string, oldStart: number, newStart: number, count: number) => Promise<void>;
  onOpenAtLine?: (line: number) => void;
  onSelectHunk?: (hunkIndex: number) => void;
}

export interface DiffViewState {
  path: string;
  hunks: readonly DiffHunk[];
  viewMode: DiffViewMode;
  actionsEnabled: boolean;
  activeHunkIndex: number;
  expandedGaps: ExpandedGapMap;
}

/** Lazy cache of Lezer Languages keyed by filename extension/basename. */
const languageCache = new Map<string, Language | null>();
const languageInflight = new Map<string, Promise<Language | null>>();

function langCacheKey(relPath: string): string {
  const base = relPath.split("/").pop() ?? relPath;
  const dot = base.lastIndexOf(".");
  if (dot > 0) return base.slice(dot).toLowerCase();
  return base.toLowerCase();
}

async function resolveLanguage(relPath: string): Promise<Language | null> {
  const key = langCacheKey(relPath);
  if (languageCache.has(key)) {
    return languageCache.get(key) ?? null;
  }
  const existing = languageInflight.get(key);
  if (existing) return existing;

  const base = relPath.split("/").pop() ?? relPath;
  const match = LanguageDescription.matchFilename(languages, base);
  if (!match) {
    languageCache.set(key, null);
    return null;
  }
  const p = match
    .load()
    .then((support) => {
      languageCache.set(key, support.language);
      languageInflight.delete(key);
      return support.language;
    })
    .catch(() => {
      languageCache.set(key, null);
      languageInflight.delete(key);
      return null;
    });
  languageInflight.set(key, p);
  return p;
}

export class DiffView {
  public readonly root: HTMLElement;
  private readonly scroller: HTMLElement;
  private readonly topSpacer: HTMLElement;
  private readonly rowsHost: HTMLElement;
  private readonly bottomSpacer: HTMLElement;
  private readonly cb: DiffViewCallbacks;

  private state: DiffViewState = {
    path: "",
    hunks: [],
    viewMode: "unified",
    actionsEnabled: false,
    activeHunkIndex: -1,
    expandedGaps: {},
  };
  private unifiedRows: UnifiedDiffRow[] = [];
  private splitRows: SplitDiffRow[] = [];
  private activeLanguage: Language | null = null;
  private langEpoch = 0;
  private rafId: number | null = null;
  private lastWindowKey = "";
  private tokenCache = new Map<string, Array<{ text: string; cls: string }>>();
  private resizeObserver: ResizeObserver | null = null;

  constructor(cb: DiffViewCallbacks) {
    this.cb = cb;
    this.topSpacer = el("div", { className: "sag-diff-spacer" });
    this.rowsHost = el("div", { className: "sag-diff-rows" });
    this.bottomSpacer = el("div", { className: "sag-diff-spacer" });
    this.scroller = el(
      "div",
      {
        className: "sag-diff-scroller",
        attrs: { role: "region", "aria-label": "File diff", tabindex: "-1" },
      },
      [this.topSpacer, this.rowsHost, this.bottomSpacer],
    );
    this.root = el("div", { className: "sag-diff-view" }, [this.scroller]);

    this.scroller.addEventListener("scroll", () => this.schedulePaint(), {
      passive: true,
    });
    this.attach();
  }

  /** Attaches (or re-attaches after dispose/reopen) the ResizeObserver. */
  public attach(): void {
    if (!this.resizeObserver && typeof ResizeObserver !== "undefined") {
      this.resizeObserver = new ResizeObserver(() => {
        this.lastWindowKey = "";
        this.schedulePaint();
      });
      this.resizeObserver.observe(this.scroller);
    }
  }

  public setData(next: DiffViewState): void {
    const pathChanged = next.path !== this.state.path;
    this.state = next;
    if (next.viewMode === "split") {
      this.splitRows = buildSplitRows(next.hunks, next.expandedGaps);
      this.unifiedRows = [];
    } else {
      this.unifiedRows = buildUnifiedRows(next.hunks, next.expandedGaps);
      this.splitRows = [];
    }
    this.root.classList.toggle("sag-diff-split", next.viewMode === "split");
    this.lastWindowKey = "";
    if (pathChanged) {
      this.scroller.scrollTop = 0;
      this.tokenCache.clear();
      this.activeLanguage = null;
      const ep = ++this.langEpoch;
      if (next.path) {
        void resolveLanguage(next.path).then((lang) => {
          if (ep !== this.langEpoch) return;
          this.activeLanguage = lang;
          if (lang) {
            this.tokenCache.clear();
            this.lastWindowKey = "";
            this.paintVisible();
          }
        });
      }
    }
    this.paintVisible();
  }

  public setActiveHunk(hunkIndex: number, scrollIntoView = true): void {
    if (hunkIndex === this.state.activeHunkIndex && !scrollIntoView) return;
    this.state = { ...this.state, activeHunkIndex: hunkIndex };
    if (scrollIntoView && hunkIndex >= 0) {
      const rowIdx = this.findHunkRowIndex(hunkIndex);
      if (rowIdx >= 0) {
        const targetTop = Math.max(0, rowIdx * ROW_HEIGHT_PX - ROW_HEIGHT_PX * 2);
        this.scroller.scrollTop = targetTop;
      }
    }
    this.lastWindowKey = "";
    this.paintVisible();
  }

  public scrollToHunkId(hunkId: string): number {
    const idx = this.state.hunks.findIndex((h) => h.id === hunkId);
    if (idx >= 0) {
      this.setActiveHunk(idx, true);
    }
    return idx;
  }

  public dispose(): void {
    if (this.rafId !== null) {
      cancelAnimationFrame(this.rafId);
      this.rafId = null;
    }
    this.resizeObserver?.disconnect();
    this.resizeObserver = null;
    this.tokenCache.clear();
  }

  private findHunkRowIndex(hunkIndex: number): number {
    if (this.state.viewMode === "split") {
      return this.splitRows.findIndex(
        (r) => r.kind === "hunk" && r.hunkIndex === hunkIndex,
      );
    }
    return this.unifiedRows.findIndex(
      (r) => r.kind === "hunk" && r.hunkIndex === hunkIndex,
    );
  }

  private schedulePaint(): void {
    if (this.rafId !== null) return;
    this.rafId = requestAnimationFrame(() => {
      this.rafId = null;
      this.paintVisible();
    });
  }

  private paintVisible(): void {
    const total =
      this.state.viewMode === "split"
        ? this.splitRows.length
        : this.unifiedRows.length;
    const vh = this.scroller.clientHeight || 480;
    const maxScroll = Math.max(0, total * ROW_HEIGHT_PX - vh);
    if (this.scroller.scrollTop > maxScroll) {
      this.scroller.scrollTop = maxScroll;
    }
    const win = computeVirtualWindow(
      total,
      this.scroller.scrollTop,
      vh,
      ROW_HEIGHT_PX,
      20,
    );
    const key = `${this.state.viewMode}:${win.start}:${win.end}:${this.state.activeHunkIndex}:${this.state.actionsEnabled}`;
    if (key === this.lastWindowKey) return;
    this.lastWindowKey = key;

    this.topSpacer.style.height = `${win.topPadPx}px`;
    this.bottomSpacer.style.height = `${win.bottomPadPx}px`;

    const activeEl = document.activeElement;
    const hadFocus = Boolean(activeEl && this.rowsHost.contains(activeEl));

    clearNode(this.rowsHost);
    const frag = document.createDocumentFragment();
    if (this.state.viewMode === "split") {
      for (let i = win.start; i < win.end; i++) {
        const row = this.splitRows[i];
        if (row) frag.appendChild(this.renderSplitRow(row));
      }
    } else {
      for (let i = win.start; i < win.end; i++) {
        const row = this.unifiedRows[i];
        if (row) frag.appendChild(this.renderUnifiedRow(row));
      }
    }
    this.rowsHost.appendChild(frag);

    if (hadFocus && (!document.activeElement || !this.root.contains(document.activeElement))) {
      this.scroller.focus({ preventScroll: true });
    }
  }

  private renderGapRow(
    gapId: string,
    oldStart: number,
    newStart: number,
    count: number,
  ): HTMLElement {
    const label =
      count === 1 ? "Show 1 unchanged line" : `Show ${count} unchanged lines`;
    const expandBtn = btn(
      label,
      "sag-diff-gap-btn",
      () => {
        expandBtn.disabled = true;
        expandBtn.textContent = "Loading context…";
        void this.cb.onExpandGap?.(gapId, oldStart, newStart, count);
      },
      { title: "Load unchanged lines around this hunk" },
    );
    return el("div", { className: "sag-diff-row sag-diff-gap-row" }, [expandBtn]);
  }

  private renderHunkHeader(
    hunkIndex: number,
    hunkCount: number,
    hunkId: string,
    header: string,
    newStart: number,
    newLines: number,
    adds: number,
    dels: number,
  ): HTMLElement {
    const isActive = hunkIndex === this.state.activeHunkIndex;
    const endLine = newLines > 0 ? newStart + newLines - 1 : newStart;
    const ariaLabel = `Hunk ${hunkIndex + 1} of ${hunkCount}, lines ${newStart}–${endLine}`;
    const children: HTMLElement[] = [
      el("span", { className: "sag-diff-hunk-range font-monospace", text: header }),
      el("span", {
        className: "sag-diff-hunk-stats font-monospace",
        text: `+${adds} −${dels}`,
      }),
    ];

    const actions = el("span", { className: "sag-diff-hunk-actions" });
    if (this.cb.onOpenAtLine) {
      actions.appendChild(
        btn(
          "Open",
          "sag-diff-action-btn",
          (ev) => {
            ev.stopPropagation();
            this.cb.onOpenAtLine?.(Math.max(1, newStart));
          },
          { title: `Open file at line ${Math.max(1, newStart)}` },
        ),
      );
    }
    if (this.state.actionsEnabled) {
      if (this.cb.onAcceptHunk) {
        actions.appendChild(
          btn(
            "Accept",
            "sag-diff-action-btn sag-diff-accept-btn",
            (ev) => {
              ev.stopPropagation();
              this.cb.onAcceptHunk?.(hunkId);
            },
            { title: "Mark this hunk reviewed (a)" },
          ),
        );
      }
      if (this.cb.onRejectHunk) {
        actions.appendChild(
          btn(
            "Reject",
            "sag-diff-action-btn sag-diff-reject-btn",
            (ev) => {
              ev.stopPropagation();
              this.cb.onRejectHunk?.(hunkId);
            },
            { title: "Revert this hunk on disk (r)" },
          ),
        );
      }
    }
    children.push(actions);

    const row = el(
      "div",
      {
        className: `sag-diff-row sag-diff-hunk-row${isActive ? " is-active" : ""}`,
        attrs: {
          role: "group",
          "aria-label": ariaLabel,
          "data-hunk-id": hunkId,
        },
      },
      children,
    );
    row.addEventListener("click", () => this.cb.onSelectHunk?.(hunkIndex));
    return row;
  }

  private renderUnifiedRow(row: UnifiedDiffRow): HTMLElement {
    if (row.kind === "gap") {
      return this.renderGapRow(row.gapId, row.oldStart, row.newStart, row.count);
    }
    if (row.kind === "hunk") {
      return this.renderHunkHeader(
        row.hunkIndex,
        row.hunkCount,
        row.hunkId,
        row.header,
        row.newStart,
        row.newLines,
        row.adds,
        row.dels,
      );
    }
    const opClass =
      row.op === "+"
        ? "sag-diff-line-add"
        : row.op === "-"
          ? "sag-diff-line-del"
          : "sag-diff-line-ctx";
    const glyph = row.op === "+" ? "+" : row.op === "-" ? "−" : " ";
    const srPrefix =
      row.op === "+" ? "Added: " : row.op === "-" ? "Removed: " : "";
    const codeEl = el("span", { className: "sag-diff-code font-monospace" });
    if (srPrefix) {
      codeEl.appendChild(el("span", { className: "visually-hidden", text: srPrefix }));
    }
    this.appendHighlightedText(
      codeEl,
      row.text,
      row.wordSpans,
      row.op === "+" ? "sag-diff-word-add" : row.op === "-" ? "sag-diff-word-del" : "",
    );
    if (row.noNewline) {
      codeEl.appendChild(
        el("span", {
          className: "sag-diff-noeolf",
          text: " ↵ no newline",
          title: "No newline at end of file",
        }),
      );
    }
    return el(
      "div",
      { className: `sag-diff-row sag-diff-line ${opClass}` },
      [
        el("span", {
          className: "sag-diff-ln font-monospace",
          text: row.oldLine !== null ? String(row.oldLine) : "",
          attrs: { "aria-hidden": "true" },
        }),
        el("span", {
          className: "sag-diff-ln font-monospace",
          text: row.newLine !== null ? String(row.newLine) : "",
          attrs: { "aria-hidden": "true" },
        }),
        el("span", {
          className: "sag-diff-glyph font-monospace",
          text: glyph,
          attrs: { "aria-hidden": "true" },
        }),
        codeEl,
      ],
    );
  }

  private renderSplitRow(row: SplitDiffRow): HTMLElement {
    if (row.kind === "gap") {
      return this.renderGapRow(row.gapId, row.oldStart, row.newStart, row.count);
    }
    if (row.kind === "hunk") {
      return this.renderHunkHeader(
        row.hunkIndex,
        row.hunkCount,
        row.hunkId,
        row.header,
        row.newStart,
        row.newLines,
        row.adds,
        row.dels,
      );
    }
    return el("div", { className: "sag-diff-row sag-diff-split-pair" }, [
      this.renderSplitCell(row.left),
      this.renderSplitCell(row.right),
    ]);
  }

  private renderSplitCell(cell: SplitCell): HTMLElement {
    const cls =
      cell.op === "+"
        ? "sag-diff-line-add"
        : cell.op === "-"
          ? "sag-diff-line-del"
          : cell.op === "empty"
            ? "sag-diff-line-empty"
            : "sag-diff-line-ctx";
    const glyph = cell.op === "+" ? "+" : cell.op === "-" ? "−" : " ";
    const codeEl = el("span", { className: "sag-diff-code font-monospace" });
    if (cell.op === "+" || cell.op === "-") {
      codeEl.appendChild(
        el("span", {
          className: "visually-hidden",
          text: cell.op === "+" ? "Added: " : "Removed: ",
        }),
      );
    }
    if (cell.op !== "empty") {
      this.appendHighlightedText(
        codeEl,
        cell.text,
        cell.wordSpans,
        cell.op === "+" ? "sag-diff-word-add" : cell.op === "-" ? "sag-diff-word-del" : "",
      );
    }
    return el("div", { className: `sag-diff-split-cell ${cls}` }, [
      el("span", {
        className: "sag-diff-ln font-monospace",
        text: cell.lineNum !== null ? String(cell.lineNum) : "",
        attrs: { "aria-hidden": "true" },
      }),
      el("span", {
        className: "sag-diff-glyph font-monospace",
        text: glyph,
        attrs: { "aria-hidden": "true" },
      }),
      codeEl,
    ]);
  }

  private tokenizeLine(text: string): Array<{ text: string; cls: string }> {
    const lang = this.activeLanguage;
    if (!lang || text.length === 0 || text.length > 2000) {
      return [{ text, cls: "" }];
    }
    const cached = this.tokenCache.get(text);
    if (cached) return cached;

    const tokens: Array<{ text: string; cls: string }> = [];
    try {
      const tree = lang.parser.parse(text);
      highlightCode(
        text,
        tree,
        classHighlighter,
        (tok, classes) => {
          tokens.push({ text: tok, cls: classes });
        },
        () => {
          // Single-line highlight: no breaks expected.
        },
      );
    } catch {
      return [{ text, cls: "" }];
    }
    if (this.tokenCache.size >= HIGHLIGHT_CACHE_CAP) {
      this.tokenCache.clear();
    }
    this.tokenCache.set(text, tokens);
    return tokens;
  }

  private appendHighlightedText(
    parent: HTMLElement,
    text: string,
    wordSpans: readonly WordSpan[] | undefined,
    markClass: string,
  ): void {
    const tokens = this.tokenizeLine(text);
    if (!wordSpans || wordSpans.length === 0 || !markClass) {
      for (const tok of tokens) {
        if (tok.cls) {
          parent.appendChild(el("span", { className: tok.cls, text: tok.text }));
        } else {
          parent.appendChild(document.createTextNode(tok.text));
        }
      }
      return;
    }

    // Intersect syntax tokens with intra-line word-diff spans so both syntax
    // coloring and changed-word backgrounds render cleanly together.
    let offset = 0;
    for (const tok of tokens) {
      const tokStart = offset;
      const tokEnd = offset + tok.text.length;
      offset = tokEnd;

      let cur = tokStart;
      for (const span of wordSpans) {
        if (span.end <= cur || span.start >= tokEnd) continue;
        if (span.start > cur) {
          this.appendTokenSlice(parent, tok.text.slice(cur - tokStart, span.start - tokStart), tok.cls, "");
        }
        const hiStart = Math.max(cur, span.start);
        const hiEnd = Math.min(tokEnd, span.end);
        this.appendTokenSlice(parent, tok.text.slice(hiStart - tokStart, hiEnd - tokStart), tok.cls, markClass);
        cur = hiEnd;
      }
      if (cur < tokEnd) {
        this.appendTokenSlice(parent, tok.text.slice(cur - tokStart), tok.cls, "");
      }
    }
  }

  private appendTokenSlice(
    parent: HTMLElement,
    slice: string,
    tokClass: string,
    markClass: string,
  ): void {
    if (!slice) return;
    if (markClass) {
      const m = el("mark", {
        className: tokClass ? `${markClass} ${tokClass}` : markClass,
        text: slice,
      });
      parent.appendChild(m);
    } else if (tokClass) {
      parent.appendChild(el("span", { className: tokClass, text: slice }));
    } else {
      parent.appendChild(document.createTextNode(slice));
    }
  }
}
