import { autocompletion, closeBrackets, closeBracketsKeymap, completionKeymap } from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap, indentWithTab, redo, undo } from "@codemirror/commands";
import {
  HighlightStyle,
  LanguageDescription,
  bracketMatching,
  foldGutter,
  foldKeymap,
  indentOnInput,
  syntaxHighlighting,
} from "@codemirror/language";
import { languages } from "@codemirror/language-data";
import { gotoLine, highlightSelectionMatches, searchKeymap } from "@codemirror/search";
import {
  Compartment,
  EditorState,
  RangeSet,
  RangeSetBuilder,
  StateEffect,
  StateField,
  type Extension,
  type Text,
} from "@codemirror/state";
import {
  EditorView,
  GutterMarker,
  crosshairCursor,
  drawSelection,
  dropCursor,
  gutter,
  highlightActiveLine,
  highlightActiveLineGutter,
  highlightSpecialChars,
  keymap,
  lineNumbers,
  rectangularSelection,
} from "@codemirror/view";
import { tags } from "@lezer/highlight";
import { btn, clearNode, el, formatError } from "./dom.ts";
import { computeDiffGutterLines, type DiffGutterMarkerInfo } from "./diff_rows.ts";
import {
  editorLsp,
  type EditorLspHost,
  type EditorLspManager,
  type LspDocBinding,
  type LspStatus,
} from "./lsp/facade.ts";
import { LSP_TOO_LARGE_STATUS, lspDocFits, lspLanguageIdForPath } from "./lsp/languages.ts";
import { baseNameOfRel, fileTabId } from "./panel_tabs.ts";
import type { PanelBodyTab } from "./right_panel.ts";
import type { DiffHunk, FSReadResult, HotExitRecord } from "./types.ts";

export const MAX_EDITABLE_BYTES = 4 * 1024 * 1024;
export const MAX_READONLY_TEXT_BYTES = 50 * 1024 * 1024;
export const MAX_IMAGE_PREVIEW_BYTES = 5 * 1024 * 1024;

/** Empty LSP compartment content; detaching with it also clears diagnostics. */
const LSP_NO_EXTENSION: Extension = [];

const IMAGE_MIME_BY_EXT: Record<string, string> = {
  png: "image/png",
  jpg: "image/jpeg",
  jpeg: "image/jpeg",
  gif: "image/gif",
  webp: "image/webp",
  svg: "image/svg+xml",
  ico: "image/x-icon",
  bmp: "image/bmp",
  avif: "image/avif",
};

function readStyleNonce(): string {
  const meta = document.querySelector('meta[name="sag-csp-nonce"]');
  return meta?.getAttribute("content") ?? "";
}

export function imageMimeForPath(relPath: string): string | null {
  const dot = relPath.lastIndexOf(".");
  if (dot < 0 || dot === relPath.length - 1) return null;
  const ext = relPath.slice(dot + 1).toLowerCase();
  return IMAGE_MIME_BY_EXT[ext] ?? null;
}

function decodeChunkBytes(res: FSReadResult): Uint8Array {
  if (res.data) {
    const bin = atob(res.data);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) {
      out[i] = bin.charCodeAt(i);
    }
    return out;
  }
  return new TextEncoder().encode(res.text ?? "");
}

function encodeBase64Bytes(bytes: Uint8Array): string {
  const CHUNK = 0x8000;
  const parts: string[] = [];
  for (let i = 0; i < bytes.length; i += CHUNK) {
    parts.push(String.fromCharCode(...bytes.subarray(i, i + CHUNK)));
  }
  return btoa(parts.join(""));
}

export function formatBytesHuman(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

const sagEditorTheme = EditorView.theme(
  {
    "&": {
      height: "100%",
      backgroundColor: "var(--sag-bg-main)",
      color: "var(--bs-body-color)",
      fontSize: "var(--sag-code-font-size, 12px)",
    },
    ".cm-scroller": {
      overflow: "auto",
      overscrollBehavior: "contain",
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace",
      lineHeight: "1.55",
    },
    ".cm-gutters": {
      backgroundColor: "var(--sag-bg-main)",
      color: "var(--bs-secondary-color)",
      borderRight: "1px solid var(--sag-border)",
      minWidth: "2.6rem",
    },
    ".cm-activeLineGutter": {
      backgroundColor: "transparent",
      color: "var(--bs-body-color)",
    },
    ".cm-activeLine": {
      backgroundColor: "rgba(255, 255, 255, 0.04)",
    },
    "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection": {
      backgroundColor: "rgba(168, 85, 247, 0.28)",
    },
    ".cm-cursor, .cm-dropCursor": {
      borderLeftColor: "var(--sag-accent)",
    },
    ".cm-panels": {
      backgroundColor: "var(--sag-bg-sidebar)",
      color: "var(--bs-body-color)",
      borderBottom: "1px solid var(--sag-border)",
    },
    ".cm-searchMatch": {
      backgroundColor: "rgba(250, 204, 21, 0.22)",
    },
    ".cm-searchMatch.cm-searchMatch-selected": {
      backgroundColor: "rgba(250, 204, 21, 0.45)",
    },
    ".cm-tooltip": {
      backgroundColor: "var(--sag-bg-elevated)",
      border: "1px solid var(--sag-border)",
      color: "var(--bs-body-color)",
      zIndex: "calc(var(--z-popup) + 25)",
    },
  },
  { dark: true },
);

const sagHighlightStyle = HighlightStyle.define([
  { tag: tags.keyword, color: "#c084fc" },
  { tag: [tags.name, tags.deleted, tags.character, tags.macroName], color: "#e2e8f0" },
  { tag: [tags.function(tags.variableName), tags.labelName], color: "#60a5fa" },
  { tag: [tags.color, tags.constant(tags.name), tags.standard(tags.name)], color: "#fbbf24" },
  { tag: [tags.definition(tags.name), tags.separator], color: "#f8fafc" },
  { tag: [tags.typeName, tags.className, tags.number, tags.changed, tags.annotation], color: "#38bdf8" },
  { tag: [tags.operator, tags.operatorKeyword, tags.url, tags.escape, tags.regexp], color: "#94a3b8" },
  { tag: [tags.meta, tags.comment], color: "#64748b", fontStyle: "italic" },
  { tag: tags.strong, fontWeight: "bold" },
  { tag: tags.emphasis, fontStyle: "italic" },
  { tag: tags.heading, fontWeight: "bold", color: "#c084fc" },
  { tag: [tags.atom, tags.bool, tags.special(tags.variableName)], color: "#fb923c" },
  { tag: [tags.processingInstruction, tags.string, tags.inserted], color: "#4ade80" },
  { tag: tags.invalid, color: "#f87171" },
]);

export interface FileEditorTabOptions {
  relPath: string;
  editable: boolean;
  isLocalWorkspace: boolean;
  readFile(relPath: string, offset?: number, length?: number): Promise<FSReadResult | null>;
  statFile(relPath: string, includeHash?: boolean): Promise<{ size: number; mtimeNano: number; hash?: string | undefined } | null>;
  saveFile?(params: {
    relPath: string;
    text: string;
    eol: string;
    bom: boolean;
    ifHash?: string | undefined;
  }): Promise<{ hash: string; mtimeNano: number } | null>;
  onDirtyChange?(dirty: boolean): void;
  onDocChanged?(snap: {
    relPath: string;
    text: string;
    eol: string;
    bom: boolean;
    baseHash: string;
    baseMtimeNano: number;
    dirty: boolean;
  }): void;
  onEditorBlur?(): void;
  onRestoredStateChange?(restored: boolean): void;
  onDiscardRestored?(): void;
  onExternalDelete?(): void;
  onExternalRestore?(): void;
  onConfirmCloseDirty?(relPath: string): Promise<"save" | "discard" | "cancel">;
  onDownload?(relPath: string): void;
  onReveal?(relPath: string): void;
  onOpenExternal?(relPath: string): void;
  onOpenChangesAt?(relPath: string, hunkId?: string): void;
  onToast?(message: string, isError?: boolean): void;
  /** Language-server host; omitted for editors outside a workspace. */
  lsp?: EditorLspHost | undefined;
}

class DiffLineGutterMarker extends GutterMarker {
  public readonly info: DiffGutterMarkerInfo;
  private readonly onClick: (hunkId: string) => void;

  constructor(info: DiffGutterMarkerInfo, onClick: (hunkId: string) => void) {
    super();
    this.info = info;
    this.onClick = onClick;
  }

  public override toDOM(): HTMLElement {
    const label =
      this.info.kind === "add"
        ? "Added line. Click to review in Changes."
        : this.info.kind === "mod"
          ? "Modified line. Click to review in Changes."
          : "Deleted lines. Click to review in Changes.";
    const marker = document.createElement("div");
    marker.className = `sag-cm-diff-marker sag-cm-diff-marker-${this.info.kind}`;
    marker.title = label;
    marker.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.onClick(this.info.hunkId);
    });
    return marker;
  }
}

const setDiffGutterEffect = StateEffect.define<RangeSet<GutterMarker>>();

const diffGutterField = StateField.define<RangeSet<GutterMarker>>({
  create: () => RangeSet.empty,
  update(markers, tr) {
    for (const e of tr.effects) {
      if (e.is(setDiffGutterEffect)) {
        return e.value;
      }
    }
    return tr.docChanged ? markers.map(tr.changes) : markers;
  },
});

/**
 * CodeMirror 6 file viewer/editor tab body with lazy grammar loading, strict
 * CSP nonce support, image preview, binary/oversize placeholders, and disk
 * drift / conflict banners.
 */
export class FileEditorTab implements PanelBodyTab {
  public id: string;
  public title: string;
  public relPath: string;

  private readonly opts: FileEditorTabOptions;
  private bannerSlot: HTMLDivElement | null = null;
  private viewHost: HTMLDivElement | null = null;
  private view: EditorView | null = null;

  private readonly langCompartment = new Compartment();
  private pendingHunks: readonly DiffHunk[] = [];
  private pendingScrollLine: number | null = null;
  private readonly wrapCompartment = new Compartment();
  private readonly readOnlyCompartment = new Compartment();

  // Language-server state (Right Panel L2). The binding is rebuilt whenever
  // the view, path, or eligibility changes; lspGen invalidates rebinds still
  // waiting on the lazy manager chunk.
  private readonly lspCompartment = new Compartment();
  private lspBar: HTMLDivElement | null = null;
  private statusBar: HTMLDivElement | null = null;
  private statusNotice: { text: string; isError: boolean } | null = null;
  private lspManager: EditorLspManager | null = null;
  private lspBinding: LspDocBinding | null = null;
  private lspEligible = false;
  private lspDeleted = false;
  // The buffer is too big for one LSP message. Re-evaluated on every edit so
  // a file that grows past the limit unbinds and one that shrinks rebinds.
  private lspTooLarge = false;
  // Set when the transport itself refused the document (a backstop for the
  // size check). Language features stay off until the buffer is shorter
  // than this many UTF-16 units, so the tab does not rebind on every edit.
  private lspRefusedAtLength = 0;
  // The tab belongs to a workspace that is not shown; see setLspSuspended.
  private lspSuspended = false;
  private lspGen = 0;
  private viewWaiters: Array<(view: EditorView | null) => void> = [];

  private loaded = false;
  private loading = false;
  private loadGen = 0;
  private disposed = false;
  private activeSavePromise: Promise<boolean> | null = null;
  private wordWrap = false;
  private isDirty = false;
  private suppressDirtyEvent = false;

  private baseText: string | null = "";
  private baseHash = "";
  private baseMtimeNano = 0;
  private baseEOL = "lf";
  private baseBOM = false;
  private diskConflictDetected = false;
  private restoredUnconfirmed = false;
  private pendingRestoredRecord: HotExitRecord | null = null;
  private pendingRestoredBanner: { kind: "deleted" | "offline" | "conflict"; detail?: string } | null = null;
  private isReadOnly = false;
  private isTruncated = false;
  private isBinary = false;
  private preferSvgSource = false;

  constructor(opts: FileEditorTabOptions) {
    this.opts = opts;
    this.relPath = opts.relPath;
    this.id = fileTabId(opts.relPath);
    this.title = baseNameOfRel(opts.relPath);
  }

  public updateRelPath(nextRel: string): void {
    this.relPath = nextRel;
    this.id = fileTabId(nextRel);
    this.title = baseNameOfRel(nextRel);
    void this.loadLanguageExtension();
    void this.lspRebind();
  }

  /**
   * Releases (true) or re-acquires (false) this tab's language session. The
   * workspace suspends tabs of background projects so their servers can idle
   * out and free the daemon's limited server slots.
   */
  public setLspSuspended(suspended: boolean): void {
    if (this.lspSuspended === suspended) return;
    this.lspSuspended = suspended;
    void this.lspRebind();
  }

  public isDirtyBuffer(): boolean {
    return this.isDirty;
  }

  public isRestoredUnconfirmed(): boolean {
    return this.restoredUnconfirmed;
  }

  public hasDiskConflict(): boolean {
    return this.diskConflictDetected;
  }

  public isReadOnlyBuffer(): boolean {
    return this.isReadOnly || !this.opts.editable;
  }

  public isTruncatedBuffer(): boolean {
    return this.isTruncated;
  }

  public isBinaryBuffer(): boolean {
    return this.isBinary;
  }

  public getBufferSnapshot(): {
    relPath: string;
    text: string;
    eol: string;
    bom: boolean;
    baseHash: string;
    baseMtimeNano: number;
  } | null {
    const text = this.view
      ? this.view.state.doc.toString()
      : this.pendingRestoredRecord
        ? this.pendingRestoredRecord.text
        : null;
    if (text === null) return null;
    return {
      relPath: this.relPath,
      text,
      eol: this.baseEOL,
      bom: this.baseBOM,
      baseHash: this.baseHash,
      baseMtimeNano: this.baseMtimeNano,
    };
  }

  public setStatusNotice(text: string | null, isError = false): void {
    this.statusNotice = text ? { text, isError } : null;
    this.renderStatusBar();
  }

  /**
   * Hydrates this tab from a persisted Hot Exit backup record and verifies
   * the file on disk via fs/stat (includeHash: true).
   */
  public hydrateFromHotExit(rec: HotExitRecord): void {
    this.loadGen += 1;
    this.loaded = true;
    this.loading = false;
    this.baseText = null;
    this.baseHash = rec.baseHash;
    this.baseMtimeNano = rec.baseMtimeNano;
    this.baseEOL = rec.eol === "crlf" ? "crlf" : "lf";
    this.baseBOM = Boolean(rec.bom);
    this.diskConflictDetected = false;
    this.pendingRestoredBanner = null;
    this.isBinary = false;
    this.isTruncated = false;
    this.isReadOnly = !this.opts.editable;
    this.setDirtyState(true);
    this.setRestoredUnconfirmed(true);
    this.setStatusNotice("Restored unsaved changes", false);

    if (this.viewHost) {
      this.pendingRestoredRecord = null;
      this.mountRestoredRecord(rec);
    } else {
      this.pendingRestoredRecord = rec;
    }
    void this.verifyRestoredAgainstDisk();
  }

  private mountRestoredRecord(rec: HotExitRecord): void {
    const normalizedDoc = rec.text.replace(/\r\n?/g, "\n");
    this.lspEligible = true;
    this.lspRefusedAtLength = 0;
    this.lspTooLarge = !lspDocFits(normalizedDoc.length, [normalizedDoc]);
    this.mountOrUpdateCodeMirror(normalizedDoc, !this.opts.editable, false);
  }

  private async verifyRestoredAgainstDisk(): Promise<void> {
    const gen = ++this.loadGen;
    try {
      const st = await this.opts.statFile(this.relPath, true);
      if (gen !== this.loadGen || this.disposed) return;
      if (!st) {
        this.diskConflictDetected = true;
        this.pendingRestoredBanner = { kind: "deleted" };
        this.renderRestoredDeletedBanner();
        return;
      }
      const hashMatches = this.baseHash
        ? Boolean(st.hash && st.hash === this.baseHash)
        : st.mtimeNano === this.baseMtimeNano;
      if (hashMatches) {
        this.diskConflictDetected = false;
        this.pendingRestoredBanner = null;
        this.clearBanners();
        if (this.restoredUnconfirmed) {
          this.setStatusNotice("Restored unsaved changes", false);
        }
        return;
      }
      const detail = "This file changed on disk while Sagittarius was closed.";
      this.diskConflictDetected = true;
      this.pendingRestoredBanner = { kind: "conflict", detail };
      this.renderConflictBanner(detail);
    } catch (err) {
      if (gen !== this.loadGen || this.disposed) return;
      const msg = formatError(err).toLowerCase();
      if (
        msg.includes("no such file") ||
        msg.includes("not exist") ||
        msg.includes("enoent") ||
        msg.includes("cannot find the file") ||
        msg.includes("-32014") ||
        msg.includes("not found")
      ) {
        this.diskConflictDetected = true;
        this.pendingRestoredBanner = { kind: "deleted" };
        this.renderRestoredDeletedBanner();
        return;
      }
      this.pendingRestoredBanner = { kind: "offline" };
      this.renderRestoredOfflineBanner();
    }
  }

  public getLastKnownMtime(): number {
    return this.baseMtimeNano;
  }

  public hasFocus(): boolean {
    return Boolean(this.view?.hasFocus);
  }

  public focusEditor(): void {
    this.view?.focus();
  }

  public runUndo(): boolean {
    if (!this.view) return false;
    return undo(this.view);
  }

  public runRedo(): boolean {
    if (!this.view) return false;
    return redo(this.view);
  }

  public toggleWordWrap(): void {
    this.wordWrap = !this.wordWrap;
    if (this.view) {
      this.view.dispatch({
        effects: this.wrapCompartment.reconfigure(this.wordWrap ? EditorView.lineWrapping : []),
      });
    }
  }

  public render(container: HTMLElement): void {
    clearNode(container);
    if (this.lspBar && this.statusBar && this.bannerSlot && this.viewHost) {
      container.append(this.lspBar, this.statusBar, this.bannerSlot, this.viewHost);
      return;
    }
    this.lspBar = el("div", {
      className: "sag-editor-lsp-bar",
      attrs: { role: "status", "aria-live": "polite" },
    });
    this.lspBar.hidden = true;
    this.statusBar = el("div", {
      className: "sag-editor-status-bar",
      attrs: { role: "status", "aria-live": "polite" },
    });
    this.statusBar.hidden = true;
    this.bannerSlot = el("div", { className: "sag-editor-banners" });
    this.viewHost = el("div", { className: "sag-editor-host" });
    container.append(this.lspBar, this.statusBar, this.bannerSlot, this.viewHost);
    this.renderStatusBar();
    if (this.pendingRestoredBanner) {
      this.renderPendingRestoredBanner();
    }

    if (this.pendingRestoredRecord) {
      const rec = this.pendingRestoredRecord;
      this.pendingRestoredRecord = null;
      this.mountRestoredRecord(rec);
      return;
    }

    if (!this.loaded && !this.loading) {
      void this.loadFromDisk(false);
    }
  }

  public onActivate(): void {
    if (this.view) {
      this.view.requestMeasure();
    }
    if (this.lspBinding) {
      this.lspManager?.touch(this.lspBinding);
    } else if (this.view && this.lspEligible && editorLsp.isSupported()) {
      // Covers tabs opened before the daemon reported the capability.
      void this.lspRebind();
    }
  }

  public refresh(): void {
    void this.loadFromDisk(true);
  }

  public async canClose(): Promise<boolean> {
    if (!this.isDirty || !this.opts.onConfirmCloseDirty) {
      return true;
    }
    const choice = await this.opts.onConfirmCloseDirty(this.relPath);
    if (choice === "cancel") return false;
    if (choice === "save") {
      return this.save(false);
    }
    return true;
  }

  public dispose(): void {
    this.disposed = true;
    this.loadGen += 1;
    this.destroyView();
    this.flushViewWaiters(null);
    this.bannerSlot = null;
    this.viewHost = null;
    this.lspBar = null;
    this.statusBar = null;
  }

  /**
   * Resolves once this tab has a CodeMirror view with the file loaded (or
   * null on timeout/dispose). Cross-file go to definition opens a tab and
   * needs the loaded document before it can place the cursor.
   */
  public waitForView(timeoutMs: number): Promise<EditorView | null> {
    if (this.view) return Promise.resolve(this.view);
    return new Promise((resolve) => {
      const waiter = (view: EditorView | null): void => {
        clearTimeout(timer);
        resolve(view);
      };
      const timer = setTimeout(() => {
        this.viewWaiters = this.viewWaiters.filter((w) => w !== waiter);
        resolve(this.view);
      }, timeoutMs);
      this.viewWaiters.push(waiter);
    });
  }

  private flushViewWaiters(view: EditorView | null): void {
    const waiters = this.viewWaiters;
    this.viewWaiters = [];
    for (const waiter of waiters) waiter(view);
  }

  /** Single teardown path so the language-server binding never outlives its view. */
  private destroyView(): void {
    this.lspUnbind();
    if (this.view) {
      this.view.destroy();
      this.view = null;
    }
  }

  /** Saves the current buffer when editable, honoring optimistic `ifHash` unless `forceOverwrite` is true. */
  public async save(forceOverwrite = false, options?: { quiet?: boolean }): Promise<boolean> {
    if (!this.opts.editable || !this.opts.saveFile || !this.view) {
      return false;
    }
    if (this.activeSavePromise) {
      const prevOk = await this.activeSavePromise;
      if (!prevOk && !forceOverwrite) {
        return false;
      }
      if (!this.view || (!this.isDirty && !forceOverwrite)) {
        return prevOk;
      }
    }
    const run = this.executeSave(forceOverwrite, Boolean(options?.quiet));
    this.activeSavePromise = run;
    try {
      return await run;
    } finally {
      if (this.activeSavePromise === run) {
        this.activeSavePromise = null;
      }
    }
  }

  private async executeSave(forceOverwrite: boolean, quiet: boolean): Promise<boolean> {
    if (!this.opts.editable || !this.opts.saveFile || !this.view) {
      return false;
    }
    const savedText = this.view.state.doc.toString();
    try {
      const res = await this.opts.saveFile({
        relPath: this.relPath,
        text: savedText,
        eol: this.baseEOL,
        bom: this.baseBOM,
        ifHash:
          forceOverwrite || this.pendingRestoredBanner?.kind === "deleted" || !this.baseHash
            ? undefined
            : this.baseHash,
      });
      if (!res) return false;
      this.baseText = savedText;
      this.baseHash = res.hash;
      this.baseMtimeNano = res.mtimeNano;
      this.diskConflictDetected = false;
      this.pendingRestoredBanner = null;
      this.setRestoredUnconfirmed(false);
      this.setStatusNotice(null);
      const currentText = this.view ? this.view.state.doc.toString() : savedText;
      this.setDirtyState(currentText !== this.baseText);
      this.clearBanners();
      return true;
    } catch (err) {
      const msg = formatError(err);
      if (msg.includes("-32016") || msg.toLowerCase().includes("conflict")) {
        this.diskConflictDetected = true;
        this.renderConflictBanner("Save blocked: this file changed on disk since you opened it.");
        return false;
      }
      if (quiet) {
        this.setStatusNotice(`Autosave failed: ${msg}`, true);
      } else {
        this.opts.onToast?.(`Save failed: ${msg}`, true);
      }
      return false;
    }
  }

  /**
   * Called when `tool_result`, `files_changed`, or `statBatch` notices on-disk
   * modification: silently reloads clean buffers while preserving cursor/scroll,
   * or shows a non-destructive conflict banner on dirty buffers.
   */
  public async notifyExternalChange(observedMtimeNano?: number | undefined): Promise<void> {
    if (!this.loaded || this.loading || this.activeSavePromise !== null) return;
    try {
      if (
        observedMtimeNano !== undefined &&
        this.baseMtimeNano > 0 &&
        observedMtimeNano === this.baseMtimeNano
      ) {
        return;
      }
      const st = await this.opts.statFile(this.relPath, Boolean(this.baseHash));
      if (!st) {
        this.lspMarkDeleted();
        this.opts.onExternalDelete?.();
        return;
      }
      this.opts.onExternalRestore?.();
      if (this.lspDeleted) {
        this.lspDeleted = false;
        void this.lspRebind();
      }
      if (this.baseMtimeNano > 0 && st.mtimeNano === this.baseMtimeNano) {
        return;
      }
      if (this.baseHash && st.hash && st.hash === this.baseHash) {
        this.baseMtimeNano = st.mtimeNano;
        return;
      }
      if (this.isDirty) {
        if (!this.diskConflictDetected) {
          this.diskConflictDetected = true;
          this.renderConflictBanner("This file changed on disk while you have unsaved edits.");
        }
        return;
      }
      await this.loadFromDisk(true, true);
    } catch (err) {
      const msg = formatError(err).toLowerCase();
      if (
        msg.includes("no such file") ||
        msg.includes("not exist") ||
        msg.includes("enoent") ||
        msg.includes("cannot find the file")
      ) {
        this.lspMarkDeleted();
        this.opts.onExternalDelete?.();
      }
    }
  }

  private async loadFromDisk(preserveViewport: boolean, flashUpdated = false): Promise<void> {
    if (!this.viewHost || this.disposed) return;
    const gen = ++this.loadGen;
    this.loading = true;
    try {
      const st = await this.opts.statFile(this.relPath, false);
      if (gen !== this.loadGen || this.disposed) return;
      if (!st) {
        this.renderPlaceholderCard("File unavailable", "Unable to inspect this file.");
        return;
      }
      if (st.size > MAX_READONLY_TEXT_BYTES) {
        this.loaded = true;
        this.baseMtimeNano = st.mtimeNano;
        this.pendingRestoredBanner = null;
        this.renderOversizeCard(st.size);
        return;
      }

      const imgMime = imageMimeForPath(this.relPath);
      if (imgMime && st.size <= MAX_IMAGE_PREVIEW_BYTES && !(imgMime === "image/svg+xml" && this.preferSvgSource)) {
        const chunks: Uint8Array[] = [];
        let offset = 0;
        let mtime = st.mtimeNano;
        let svgText: string | undefined;
        while (offset < st.size || (st.size === 0 && offset === 0)) {
          const want = Math.min(MAX_EDITABLE_BYTES, Math.max(1, st.size - offset));
          const part = await this.opts.readFile(this.relPath, offset, want);
          if (gen !== this.loadGen || this.disposed) return;
          if (!part) break;
          mtime = part.mtimeNano;
          if (offset === 0 && st.size <= MAX_EDITABLE_BYTES && part.text !== undefined && imgMime === "image/svg+xml") {
            svgText = part.text;
            break;
          }
          const raw = decodeChunkBytes(part);
          if (raw.byteLength === 0) break;
          chunks.push(raw);
          offset += raw.byteLength;
          if (!part.truncated) break;
        }
        this.loaded = true;
        this.baseMtimeNano = mtime;
        this.pendingRestoredBanner = null;
        this.clearBanners();
        if (imgMime === "image/svg+xml") {
          this.renderSvgToggleBanner(false);
        }
        if (svgText !== undefined) {
          this.renderImagePreview(imgMime, st.size, `data:image/svg+xml;utf8,${encodeURIComponent(svgText)}`);
          return;
        }
        const totalLen = chunks.reduce((acc, c) => acc + c.byteLength, 0);
        const merged = new Uint8Array(totalLen);
        let pos = 0;
        for (const c of chunks) {
          merged.set(c, pos);
          pos += c.byteLength;
        }
        this.renderImagePreview(imgMime, st.size, `data:${imgMime};base64,${encodeBase64Bytes(merged)}`);
        return;
      }

      const res = await this.opts.readFile(this.relPath, 0, MAX_EDITABLE_BYTES);
      if (gen !== this.loadGen || this.disposed) return;
      if (!res) return;

      this.loaded = true;
      this.baseMtimeNano = res.mtimeNano;
      this.baseHash = res.hash ?? "";
      this.baseEOL = res.eol === "crlf" ? "crlf" : "lf";
      this.baseBOM = Boolean(res.bom);
      this.diskConflictDetected = false;
      this.pendingRestoredBanner = null;
      this.isBinary = Boolean(res.binary || res.encoding === "non-utf8");
      this.isTruncated = Boolean(res.truncated);
      this.setRestoredUnconfirmed(false);
      this.setStatusNotice(null);

      if (res.binary) {
        this.renderBinaryCard(res.size);
        return;
      }
      if (res.encoding === "non-utf8") {
        this.renderBinaryCard(res.size, "This file is not valid UTF-8 and cannot be edited safely.");
        return;
      }

      const text = res.text ?? "";
      const normalizedDoc = text.replace(/\r\n?/g, "\n");
      const readOnly = !this.opts.editable || Boolean(res.truncated) || res.size > MAX_EDITABLE_BYTES;
      this.isReadOnly = readOnly;

      this.clearBanners();
      if (imgMime === "image/svg+xml" && this.preferSvgSource) {
        this.renderSvgToggleBanner(true);
      }
      if (res.truncated) {
        const initialBytes = new TextEncoder().encode(text).byteLength + (this.baseBOM ? 3 : 0);
        this.renderLargeReadOnlyBanner(res.size, initialBytes);
      } else if (flashUpdated) {
        this.renderTransientFlash("Updated on disk");
      }

      this.baseText = normalizedDoc;
      this.setDirtyState(false);
      // A partial (truncated) buffer would give the server a wrong document.
      this.lspEligible = !res.truncated;
      this.lspRefusedAtLength = 0;
      this.lspTooLarge = !lspDocFits(normalizedDoc.length, [normalizedDoc]);
      this.mountOrUpdateCodeMirror(normalizedDoc, readOnly, preserveViewport);
    } catch (err) {
      if (gen !== this.loadGen || this.disposed) return;
      this.renderPlaceholderCard("Failed to open file", formatError(err));
    } finally {
      if (gen === this.loadGen) {
        this.loading = false;
      }
    }
  }

  private mountOrUpdateCodeMirror(docText: string, readOnly: boolean, preserveViewport: boolean): void {
    if (!this.viewHost) return;

    if (this.view && preserveViewport) {
      const prevSel = this.view.state.selection.main;
      const scrollDOM = this.view.scrollDOM;
      const prevTop = scrollDOM.scrollTop;
      const prevLeft = scrollDOM.scrollLeft;

      this.suppressDirtyEvent = true;
      try {
        const clampedAnchor = Math.min(prevSel.anchor, docText.length);
        const clampedHead = Math.min(prevSel.head, docText.length);
        this.view.dispatch({
          changes: { from: 0, to: this.view.state.doc.length, insert: docText },
          selection: { anchor: clampedAnchor, head: clampedHead },
          effects: this.readOnlyCompartment.reconfigure([
            EditorState.readOnly.of(readOnly),
            EditorView.editable.of(!readOnly),
          ]),
        });
      } finally {
        this.suppressDirtyEvent = false;
      }
      scrollDOM.scrollTop = prevTop;
      scrollDOM.scrollLeft = prevLeft;
      // The full-buffer replace above reaches the server as a didChange; push
      // it now rather than waiting for the next sync tick.
      if (!this.lspEligible || this.lspDeleted || this.lspTooLarge) {
        void this.lspRebind(); // Unbinds and shows why, if anything.
      } else if (this.lspBinding) {
        this.lspManager?.sync(this.lspBinding);
      } else {
        void this.lspRebind();
      }
      return;
    }

    this.destroyView();
    clearNode(this.viewHost);

    const nonce = readStyleNonce();
    const extensions: Extension[] = [
      ...(nonce ? [EditorView.cspNonce.of(nonce)] : []),
      diffGutterField,
      gutter({
        class: "sag-cm-diff-gutter",
        markers: (v) => v.state.field(diffGutterField),
      }),
      lineNumbers(),
      highlightActiveLineGutter(),
      highlightSpecialChars(),
      history(),
      foldGutter(),
      drawSelection(),
      dropCursor(),
      EditorState.allowMultipleSelections.of(true),
      indentOnInput(),
      syntaxHighlighting(sagHighlightStyle, { fallback: true }),
      bracketMatching(),
      closeBrackets(),
      autocompletion(),
      rectangularSelection(),
      crosshairCursor(),
      highlightActiveLine(),
      highlightSelectionMatches(),
      sagEditorTheme,
      this.langCompartment.of([]),
      this.lspCompartment.of([]),
      this.wrapCompartment.of(this.wordWrap ? EditorView.lineWrapping : []),
      this.readOnlyCompartment.of([
        EditorState.readOnly.of(readOnly),
        EditorView.editable.of(!readOnly),
      ]),
      keymap.of([
        {
          key: "Ctrl-g",
          run: (v) => gotoLine(v),
        },
        ...closeBracketsKeymap,
        ...defaultKeymap,
        ...searchKeymap,
        ...historyKeymap,
        ...foldKeymap,
        ...completionKeymap,
        indentWithTab,
      ]),
      EditorView.domEventHandlers({
        blur: () => {
          this.opts.onEditorBlur?.();
        },
      }),
      EditorView.updateListener.of((update) => {
        if (!update.docChanged || this.suppressDirtyEvent) return;
        const current = update.state.doc.toString();
        if (this.restoredUnconfirmed) {
          this.setRestoredUnconfirmed(false);
          if (this.statusNotice?.text === "Restored unsaved changes") {
            this.setStatusNotice(null);
          }
        }
        const dirty = this.baseText === null || current !== this.baseText;
        this.setDirtyState(dirty);
        this.opts.onDocChanged?.({
          relPath: this.relPath,
          text: current,
          eol: this.baseEOL,
          bom: this.baseBOM,
          baseHash: this.baseHash,
          baseMtimeNano: this.baseMtimeNano,
          dirty,
        });
        this.lspCheckSize(update.state.doc);
        // A user edit lazily restarts a stopped language server.
        if (this.lspBinding && !this.lspTooLarge) this.lspManager?.touch(this.lspBinding);
      }),
    ];

    this.view = new EditorView({
      state: EditorState.create({ doc: docText, extensions }),
      parent: this.viewHost,
    });

    if (this.pendingHunks.length > 0) {
      this.applyDiffGutterMarkers(this.pendingHunks);
    }
    if (this.pendingScrollLine !== null) {
      const targetLine = this.pendingScrollLine;
      this.pendingScrollLine = null;
      this.scrollToLine(targetLine);
    }

    if (docText.length <= 1024 * 1024) {
      void this.loadLanguageExtension();
    }
    void this.lspRebind();
    this.flushViewWaiters(this.view);
  }

  /**
   * Binds this tab to its language session: drops any previous binding, then
   * (when the file is eligible and the daemon supports it) loads the manager
   * chunk and registers a binding tied to the current view.
   */
  private async lspRebind(): Promise<void> {
    this.lspUnbind();
    const host = this.opts.lsp;
    const view = this.view;
    if (!host || !view || !this.lspEligible || this.lspDeleted || this.lspSuspended) return;
    const languageId = lspLanguageIdForPath(this.relPath);
    if (!languageId || !editorLsp.isSupported()) return;
    if (this.lspTooLarge) {
      this.setLspStatus(LSP_TOO_LARGE_STATUS);
      return;
    }
    const gen = this.lspGen;
    const mgr = await editorLsp.load();
    if (!mgr || gen !== this.lspGen || this.view !== view) return;
    const relPath = this.relPath;
    const binding: LspDocBinding = {
      ref: host.ref,
      languageId,
      relPath: () => relPath,
      // session.ts is CodeMirror-free, so extensions cross it as unknown.
      attach: (ext) => this.lspReconfigure(binding, view, ext as Extension),
      detach: () => this.lspReconfigure(binding, view, LSP_NO_EXTENSION),
      setStatus: (status) => {
        if (this.lspBinding === binding) this.setLspStatus(status);
      },
      hasFocus: () => view.hasFocus,
      openFile: (rel) => host.openFile(rel),
      onTooLarge: () => {
        if (this.lspBinding !== binding || this.view !== view) return;
        this.lspTooLarge = true;
        this.lspRefusedAtLength = view.state.doc.length;
        void this.lspRebind(); // Unbinds and shows the too-large status.
      },
    };
    this.lspManager = mgr;
    this.lspBinding = binding;
    mgr.open(binding);
  }

  /** Releases the current binding and strips the client extension from the view. */
  private lspUnbind(): void {
    this.lspGen++;
    const binding = this.lspBinding;
    if (!binding) return;
    this.lspBinding = null;
    this.lspManager?.close(binding);
    // Removing the plugin sends didClose for this document.
    const view = this.view;
    view?.dispatch({ effects: [this.lspCompartment.reconfigure([]), ...editorLsp.clearDiagnosticsEffects(view.state)] });
    this.setLspStatus(null);
  }

  /**
   * Re-checks the document size after a user edit. Crossing the limit in
   * either direction rebinds in a microtask: dispatching from inside an
   * update listener is not allowed, and the client's own sync runs on a
   * 500 ms timer, so the oversized change is never sent.
   */
  private lspCheckSize(doc: Text): void {
    // Only files that could ever bind are worth measuring.
    if (!this.opts.lsp || !this.lspEligible || !lspLanguageIdForPath(this.relPath)) return;
    const fits = lspDocFits(doc.length, doc) && (this.lspRefusedAtLength === 0 || doc.length < this.lspRefusedAtLength);
    if (fits === !this.lspTooLarge) return;
    this.lspTooLarge = !fits;
    if (fits) this.lspRefusedAtLength = 0;
    const view = this.view;
    queueMicrotask(() => {
      if (this.view !== view || this.lspTooLarge === fits) return;
      void this.lspRebind();
    });
  }

  private lspMarkDeleted(): void {
    this.lspDeleted = true;
    this.lspUnbind();
  }

  private lspReconfigure(binding: LspDocBinding, view: EditorView, ext: Extension): void {
    if (this.lspBinding !== binding || this.view !== view) return;
    const clear = ext === LSP_NO_EXTENSION ? editorLsp.clearDiagnosticsEffects(view.state) : [];
    view.dispatch({ effects: [this.lspCompartment.reconfigure(ext), ...clear] });
  }

  private setLspStatus(status: LspStatus | null): void {
    const bar = this.lspBar;
    if (!bar) return;
    if (!status) {
      bar.hidden = true;
      bar.textContent = "";
      bar.className = "sag-editor-lsp-bar";
      bar.removeAttribute("title");
      return;
    }
    bar.textContent = status.text;
    bar.title = status.text;
    bar.className = `sag-editor-lsp-bar sag-editor-lsp-${status.kind}`;
    bar.hidden = false;
  }

  /** Updates inline diff gutter markers from the active session's pending hunks. */
  public setPendingHunks(hunks: readonly DiffHunk[]): void {
    this.pendingHunks = hunks;
    this.applyDiffGutterMarkers(hunks);
  }

  /** Scrolls the CodeMirror view to a 1-based line number (deferred if still loading). */
  public scrollToLine(line: number): void {
    const safeLine = Math.max(1, Math.floor(line));
    if (!this.view) {
      this.pendingScrollLine = safeLine;
      return;
    }
    const clamped = Math.min(safeLine, this.view.state.doc.lines);
    const lineObj = this.view.state.doc.line(clamped);
    this.view.dispatch({
      selection: { anchor: lineObj.from },
      effects: EditorView.scrollIntoView(lineObj.from, { y: "center" }),
    });
    this.view.focus();
  }

  private applyDiffGutterMarkers(hunks: readonly DiffHunk[]): void {
    if (!this.view) return;
    const lineMap = computeDiffGutterLines(hunks);
    const builder = new RangeSetBuilder<GutterMarker>();
    const totalLines = this.view.state.doc.lines;
    const sortedLines = Array.from(lineMap.keys()).sort((a, b) => a - b);
    const placed = new Set<number>();
    for (const rawLn of sortedLines) {
      const info = lineMap.get(rawLn);
      if (!info || totalLines === 0) continue;
      let ln = rawLn;
      if (ln > totalLines && info.kind === "del") {
        ln = totalLines;
      }
      if (ln < 1 || ln > totalLines || placed.has(ln)) continue;
      placed.add(ln);
      const pos = this.view.state.doc.line(ln).from;
      builder.add(
        pos,
        pos,
        new DiffLineGutterMarker(info, (hunkId) => {
          this.opts.onOpenChangesAt?.(this.relPath, hunkId);
        }),
      );
    }
    this.view.dispatch({
      effects: setDiffGutterEffect.of(builder.finish()),
    });
  }

  private async loadLanguageExtension(): Promise<void> {
    if (!this.view) return;
    const match = LanguageDescription.matchFilename(languages, this.title);
    if (!match) return;
    try {
      const support = await match.load();
      if (this.view) {
        this.view.dispatch({
          effects: this.langCompartment.reconfigure(support),
        });
      }
    } catch {
      // Fall back cleanly to plain text if grammar chunk fails to load.
    }
  }

  private setDirtyState(next: boolean): void {
    if (this.isDirty === next) return;
    this.isDirty = next;
    this.opts.onDirtyChange?.(next);
  }

  private setRestoredUnconfirmed(next: boolean): void {
    if (this.restoredUnconfirmed === next) return;
    this.restoredUnconfirmed = next;
    this.opts.onRestoredStateChange?.(next);
  }

  private renderStatusBar(): void {
    const bar = this.statusBar;
    if (!bar) return;
    if (!this.statusNotice) {
      bar.hidden = true;
      bar.textContent = "";
      bar.className = "sag-editor-status-bar";
      bar.removeAttribute("title");
      return;
    }
    bar.textContent = this.statusNotice.text;
    bar.title = this.statusNotice.text;
    bar.className = this.statusNotice.isError
      ? "sag-editor-status-bar sag-editor-status-error"
      : "sag-editor-status-bar";
    bar.hidden = false;
  }

  private clearBanners(): void {
    if (this.bannerSlot) clearNode(this.bannerSlot);
  }

  private renderSvgToggleBanner(showingSource: boolean): void {
    if (!this.bannerSlot) return;
    const toggleBtn = btn(
      showingSource ? "Preview SVG" : "View SVG Source",
      "btn btn-sm btn-outline-secondary",
      () => {
        this.preferSvgSource = !showingSource;
        void this.loadFromDisk(false);
      },
    );
    this.bannerSlot.appendChild(
      el("div", { className: "sag-editor-banner sag-editor-banner-info" }, [
        el("span", {
          className: "sag-editor-banner-text",
          text: showingSource ? "Viewing SVG XML source." : "Previewing rendered SVG.",
        }),
        el("div", { className: "sag-editor-banner-actions" }, [toggleBtn]),
      ]),
    );
  }

  private renderLargeReadOnlyBanner(totalBytes: number, loadedBytes: number): void {
    if (!this.bannerSlot) return;
    const loadAllBtn = btn("Load Full File", "btn btn-sm btn-outline-light", () => {
      loadAllBtn.disabled = true;
      loadAllBtn.textContent = "Loading…";
      void this.loadRemainingReadOnlyChunks(loadedBytes, totalBytes);
    });
    this.bannerSlot.appendChild(
      el("div", { className: "sag-editor-banner sag-editor-banner-info" }, [
        el("span", {
          className: "sag-editor-banner-text",
          text: `Large file (${formatBytesHuman(totalBytes)}): showing first 4 MB in read-only mode (syntax highlighting off).`,
        }),
        el("div", { className: "sag-editor-banner-actions" }, [loadAllBtn]),
      ]),
    );
  }

  private async loadRemainingReadOnlyChunks(startOffset: number, totalBytes: number): Promise<void> {
    if (!this.view) return;
    const enc = new TextEncoder();
    let offset = startOffset;
    try {
      while (offset < totalBytes && offset < MAX_READONLY_TEXT_BYTES) {
        const res = await this.opts.readFile(this.relPath, offset, MAX_EDITABLE_BYTES);
        if (!res || res.binary || res.encoding === "non-utf8") break;
        const chunkText = res.text ?? "";
        const consumed = enc.encode(chunkText).byteLength;
        if (consumed <= 0) break;
        offset += consumed;
        const insertDoc = this.baseEOL === "crlf" ? chunkText.replace(/\r\n/g, "\n") : chunkText;
        if (this.view) {
          this.suppressDirtyEvent = true;
          try {
            const end = this.view.state.doc.length;
            this.view.dispatch({ changes: { from: end, to: end, insert: insertDoc } });
          } finally {
            this.suppressDirtyEvent = false;
          }
        }
        if (!res.truncated) break;
      }
      this.clearBanners();
      if (this.bannerSlot) {
        this.bannerSlot.appendChild(
          el("div", {
            className: "sag-editor-banner sag-editor-banner-info",
            text: `Read-only large file (${formatBytesHuman(totalBytes)}).`,
          }),
        );
      }
    } catch (err) {
      this.opts.onToast?.(`Failed loading remaining file chunks: ${formatError(err)}`, true);
    }
  }

  private renderTransientFlash(message: string): void {
    if (!this.bannerSlot) return;
    const note = el("div", { className: "sag-editor-banner sag-editor-banner-flash", text: message });
    this.bannerSlot.appendChild(note);
    setTimeout(() => {
      note.remove();
    }, 2200);
  }

  private renderPendingRestoredBanner(): void {
    const b = this.pendingRestoredBanner;
    if (!b) return;
    switch (b.kind) {
      case "deleted":
        this.renderRestoredDeletedBanner();
        break;
      case "offline":
        this.renderRestoredOfflineBanner();
        break;
      case "conflict":
        this.renderConflictBanner(
          b.detail ?? "This file changed on disk while Sagittarius was closed.",
        );
        break;
    }
  }

  private renderConflictBanner(message: string): void {
    if (!this.bannerSlot) return;
    clearNode(this.bannerSlot);
    const reloadBtn = btn("Reload from Disk", "btn btn-sm btn-outline-light", () => {
      void this.loadFromDisk(true, false);
    });
    const overwriteBtn = btn("Overwrite Disk", "btn btn-sm btn-danger", () => {
      void this.save(true);
    });
    const keepBtn = btn("Keep Mine", "btn btn-sm btn-outline-secondary", () => {
      this.pendingRestoredBanner = null;
      this.clearBanners();
    });
    this.bannerSlot.appendChild(
      el("div", { className: "sag-editor-banner sag-editor-banner-conflict" }, [
        el("span", { className: "sag-editor-banner-text", text: message }),
        el("div", { className: "sag-editor-banner-actions" }, [reloadBtn, overwriteBtn, keepBtn]),
      ]),
    );
  }

  private renderRestoredDeletedBanner(): void {
    if (!this.bannerSlot) return;
    clearNode(this.bannerSlot);
    const saveBtn = btn("Save", "btn btn-sm btn-primary", () => {
      void this.save(true);
    });
    const discardBtn = btn("Discard", "btn btn-sm btn-outline-danger", () => {
      this.pendingRestoredBanner = null;
      this.opts.onDiscardRestored?.();
    });
    this.bannerSlot.appendChild(
      el("div", { className: "sag-editor-banner sag-editor-banner-conflict" }, [
        el("span", {
          className: "sag-editor-banner-text",
          text: "This file was deleted on disk while Sagittarius was closed.",
        }),
        el("div", { className: "sag-editor-banner-actions" }, [saveBtn, discardBtn]),
      ]),
    );
  }

  private renderRestoredOfflineBanner(): void {
    if (!this.bannerSlot) return;
    clearNode(this.bannerSlot);
    const retryBtn = btn("Retry", "btn btn-sm btn-outline-light", () => {
      void this.verifyRestoredAgainstDisk();
    });
    const discardBtn = btn("Discard", "btn btn-sm btn-outline-danger", () => {
      this.pendingRestoredBanner = null;
      this.opts.onDiscardRestored?.();
    });
    this.bannerSlot.appendChild(
      el("div", { className: "sag-editor-banner sag-editor-banner-info" }, [
        el("span", {
          className: "sag-editor-banner-text",
          text: "Host is unreachable. Restored unsaved changes are preserved until you reconnect.",
        }),
        el("div", { className: "sag-editor-banner-actions" }, [retryBtn, discardBtn]),
      ]),
    );
  }

  private renderImagePreview(mime: string, sizeBytes: number, dataUrl: string): void {
    if (!this.viewHost) return;
    this.destroyView();
    clearNode(this.viewHost);

    if (!dataUrl) {
      this.renderBinaryCard(sizeBytes);
      return;
    }

    const metaEl = el("div", {
      className: "sag-image-preview-meta",
      text: `${this.title} · ${mime} · ${formatBytesHuman(sizeBytes)}`,
    });
    const img = el("img", {
      className: "sag-image-preview-img",
      attrs: { src: dataUrl, alt: this.title },
    });
    img.addEventListener("load", () => {
      if (img.naturalWidth > 0 && img.naturalHeight > 0) {
        metaEl.textContent = `${this.title} · ${img.naturalWidth} × ${img.naturalHeight} px · ${formatBytesHuman(sizeBytes)}`;
      }
    });
    this.viewHost.appendChild(
      el("div", { className: "sag-image-preview-wrap" }, [img, metaEl]),
    );
  }

  private renderBinaryCard(size: number, customCopy?: string | undefined): void {
    this.renderPlaceholderCard(
      "Binary or non-UTF-8 file",
      customCopy ??
        `${this.title} (${formatBytesHuman(size)}) is binary and isn't displayed as text.`,
      true,
    );
  }

  private renderOversizeCard(size: number): void {
    this.renderPlaceholderCard(
      "File exceeds 50 MB editor limit",
      `${this.title} is ${formatBytesHuman(size)}. Download or open it in an external tool.`,
      true,
    );
  }

  private renderPlaceholderCard(heading: string, detail: string, showActions = false): void {
    if (!this.viewHost) return;
    this.destroyView();
    clearNode(this.viewHost);

    const actions: HTMLElement[] = [];
    if (showActions) {
      if (this.opts.onDownload) {
        actions.push(
          btn("Download…", "btn btn-sm btn-outline-light", () => {
            this.opts.onDownload?.(this.relPath);
          }),
        );
      }
      if (this.opts.isLocalWorkspace && this.opts.onReveal) {
        actions.push(
          btn("Reveal", "btn btn-sm btn-outline-secondary", () => {
            this.opts.onReveal?.(this.relPath);
          }),
        );
      }
      if (this.opts.isLocalWorkspace && this.opts.onOpenExternal) {
        actions.push(
          btn("Open in Default App", "btn btn-sm btn-outline-secondary", () => {
            this.opts.onOpenExternal?.(this.relPath);
          }),
        );
      }
    }

    this.viewHost.appendChild(
      el("div", { className: "sag-rpanel-stub" }, [
        el("h3", { className: "sag-rpanel-stub-title", text: heading }),
        el("p", { className: "sag-rpanel-stub-copy", text: detail }),
        ...(actions.length > 0
          ? [el("div", { className: "sag-editor-banner-actions mt-2" }, actions)]
          : []),
      ]),
    );
  }
}
