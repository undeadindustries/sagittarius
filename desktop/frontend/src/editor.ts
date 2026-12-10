import { autocompletion, closeBrackets, closeBracketsKeymap, completionKeymap } from "@codemirror/autocomplete";
import { defaultKeymap, historyKeymap, indentWithTab } from "@codemirror/commands";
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
import { setDiagnostics } from "@codemirror/lint";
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
import { btn, clearNode, el } from "./dom.ts";
import { computeDiffGutterLines, type DiffGutterMarkerInfo } from "./diff_rows.ts";
import {
  FileDocument,
  MAX_EDITABLE_BYTES,
  MAX_IMAGE_PREVIEW_BYTES,
  MAX_READONLY_TEXT_BYTES,
  formatBytesHuman,
  historyExtensionForRole,
  imageMimeForPath,
  syncAnnotation,
  type FileDocumentBanner,
  type FileDocumentContent,
  type FileDocumentSnapshot,
  type FileDocumentStatusNotice,
  type FileDocumentView,
  type SplitViewTarget,
} from "./file_document.ts";
import {
  editorLsp,
  type EditorLspHost,
  type EditorLspManager,
  type LspDocBinding,
  type LspStatus,
} from "./lsp/facade.ts";
import { LSP_TOO_LARGE_STATUS, lspDocFits, lspLanguageIdForPath } from "./lsp/languages.ts";
import { createMinimapExtension, refreshMinimapEffect, type MinimapMode } from "./minimap.ts";
import { baseNameOfRel, fileTabId, untitledTabId } from "./panel_tabs.ts";
import type { PanelBodyTab } from "./right_panel.ts";
import type { DiffHunk, HotExitRecord } from "./types.ts";

export {
  MAX_EDITABLE_BYTES,
  MAX_IMAGE_PREVIEW_BYTES,
  MAX_READONLY_TEXT_BYTES,
  formatBytesHuman,
  imageMimeForPath,
};

/** Empty LSP compartment content; detaching with it also clears diagnostics. */
const LSP_NO_EXTENSION: Extension = [];

function readStyleNonce(): string {
  const meta = document.querySelector('meta[name="sag-csp-nonce"]');
  return meta?.getAttribute("content") ?? "";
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
  doc: FileDocument;
  isLocalWorkspace: boolean;
  onDownload?(relPath: string): void;
  onReveal?(relPath: string): void;
  onOpenExternal?(relPath: string): void;
  onOpenChangesAt?(relPath: string, hunkId?: string): void;
  /** Language-server host; omitted for editors outside a workspace. */
  lsp?: EditorLspHost | undefined;
  /** Minimap visibility mode ("never" | "auto" | "always"); defaults to "auto". */
  minimapMode?: MinimapMode | undefined;
  /** Returns true when the right panel is currently in editor tier; defaults to () => true. */
  isEditorTier?: (() => boolean) | undefined;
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
 * CodeMirror 6 file viewer/editor tab body backed by a shared `FileDocument`.
 * Multiple `FileEditorTab` instances may view the same `FileDocument` in
 * split editor groups without diverging on dirty state, undo, saves, or LSP.
 */
export class FileEditorTab implements PanelBodyTab, FileDocumentView {
  public id: string;
  public title: string;
  public relPath: string;
  public readonly document: FileDocument;

  private readonly opts: FileEditorTabOptions;
  private bannerSlot: HTMLDivElement | null = null;
  private viewHost: HTMLDivElement | null = null;
  private view: EditorView | null = null;

  private readonly langCompartment = new Compartment();
  private pendingScrollLine: number | null = null;
  private readonly wrapCompartment = new Compartment();
  private readonly readOnlyCompartment = new Compartment();
  private readonly minimapCompartment = new Compartment();
  private minimapMode: MinimapMode;
  private readonly isEditorTier: () => boolean;

  // Language-server state (Right Panel L2). Only the primary view of a
  // FileDocument binds to LSP; secondary views receive mirrored diagnostics.
  private readonly lspCompartment = new Compartment();
  private lspBar: HTMLDivElement | null = null;
  private statusBar: HTMLDivElement | null = null;
  private lspManager: EditorLspManager | null = null;
  private lspBinding: LspDocBinding | null = null;
  private lspTooLarge = false;
  private lspRefusedAtLength = 0;
  private lspGen = 0;

  private viewWaiters: Array<(view: EditorView | null) => void> = [];
  private disposed = false;
  private wordWrap = false;

  constructor(opts: FileEditorTabOptions) {
    this.opts = opts;
    this.document = opts.doc;
    this.relPath = opts.doc.relPath;
    this.id = opts.doc.isUntitled() ? untitledTabId(this.relPath) : fileTabId(this.relPath);
    this.title = opts.doc.isUntitled() ? opts.doc.getUntitledTitle() : baseNameOfRel(this.relPath);
    this.minimapMode = opts.minimapMode ?? "auto";
    this.isEditorTier = opts.isEditorTier ?? (() => true);
    this.document.attachView(this);
  }

  public updateRelPath(nextRel: string): void {
    this.document.updateRelPath(nextRel);
  }

  public onRelPathChange(nextRel: string): void {
    this.relPath = nextRel;
    this.id = fileTabId(nextRel);
    this.title = baseNameOfRel(nextRel);
    void this.loadLanguageExtension();
    if (this.document.isPrimaryView(this)) {
      void this.lspRebind();
    }
  }

  public setLspSuspended(suspended: boolean): void {
    this.document.setLspSuspended(suspended);
  }

  public onLspStateChange(): void {
    if (this.document.isPrimaryView(this)) {
      void this.lspRebind();
    }
  }

  public onPrimaryDocEdited(state: EditorState): void {
    this.lspCheckSize(state.doc);
    if (this.lspBinding && !this.lspTooLarge) {
      this.lspManager?.touch(this.lspBinding);
    }
  }

  public isDirtyBuffer(): boolean {
    return this.document.isDirtyBuffer();
  }

  public isRestoredUnconfirmed(): boolean {
    return this.document.isRestoredUnconfirmed();
  }

  public hasDiskConflict(): boolean {
    return this.document.hasDiskConflict();
  }

  public isReadOnlyBuffer(): boolean {
    return this.document.isReadOnlyBuffer();
  }

  public isTruncatedBuffer(): boolean {
    return this.document.isTruncatedBuffer();
  }

  public isBinaryBuffer(): boolean {
    return this.document.isBinaryBuffer();
  }

  public isLspTooLarge(): boolean {
    return this.lspTooLarge;
  }

  public getBufferSnapshot(): FileDocumentSnapshot | null {
    return this.document.getBufferSnapshot();
  }

  public setStatusNotice(text: string | null, isError = false): void {
    this.document.setStatusNotice(text, isError);
  }

  public hydrateFromHotExit(rec: HotExitRecord): void {
    this.document.hydrateFromHotExit(rec);
  }

  public getLastKnownMtime(): number {
    return this.document.getLastKnownMtime();
  }

  public hasFocus(): boolean {
    return Boolean(this.view?.hasFocus);
  }

  public focusEditor(): void {
    this.view?.focus();
  }

  public runUndo(): boolean {
    return this.document.runUndo();
  }

  public runRedo(): boolean {
    return this.document.runRedo();
  }

  public toggleWordWrap(): void {
    this.wordWrap = !this.wordWrap;
    if (this.view) {
      this.view.dispatch({
        effects: this.wrapCompartment.reconfigure(this.wordWrap ? EditorView.lineWrapping : []),
      });
    }
  }

  /** Updates the editor minimap visibility mode and reconfigures the live CodeMirror view. */
  public setMinimapMode(mode: MinimapMode): void {
    this.minimapMode = mode;
    if (this.view) {
      this.view.dispatch({
        effects: this.minimapCompartment.reconfigure(
          createMinimapExtension({ mode: this.minimapMode, isEditorTier: this.isEditorTier }),
        ),
      });
    }
  }

  /** Prompts the minimap plugin to re-evaluate auto visibility after panel tier or size changes. */
  public refreshMinimap(): void {
    if (this.view) {
      this.view.dispatch({
        effects: refreshMinimapEffect.of(undefined),
      });
    }
  }

  public getEditorTarget(): SplitViewTarget | null {
    return this.view;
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

    this.onLspStatusChange(this.document.getLspStatus());
    this.onStatusNoticeChange(this.document.getStatusNotice());
    this.onBannerChange(this.document.getBanner());

    const content = this.document.getContent();
    if (content) {
      if (content.kind === "text") {
        const liveText = this.document.getLiveText() ?? content.text;
        this.onContentChange({
          ...content,
          text: liveText,
          preserveViewport: false,
        });
      } else {
        this.onContentChange(content);
      }
      return;
    }

    if (!this.document.isLoaded() && !this.document.isLoading()) {
      void this.document.loadFromDisk(false);
    }
  }

  public onActivate(): void {
    if (this.view) {
      this.view.requestMeasure();
      this.refreshMinimap();
    }
    if (!this.document.isPrimaryView(this)) return;
    if (this.lspBinding) {
      this.lspManager?.touch(this.lspBinding);
    } else if (this.view && this.document.isLspEligible() && editorLsp.isSupported()) {
      // Covers tabs opened before the daemon reported the capability.
      void this.lspRebind();
    }
  }

  public refresh(): void {
    if (this.document.isUntitled()) return;
    void this.document.loadFromDisk(true);
  }

  public async canClose(): Promise<boolean> {
    return this.document.canCloseView(this);
  }

  public dispose(): void {
    this.disposed = true;
    this.destroyView();
    this.document.detachView(this);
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

  public save(forceOverwrite = false, options?: { quiet?: boolean }): Promise<boolean> {
    return this.document.save(forceOverwrite, options);
  }

  public notifyExternalChange(observedMtimeNano?: number | undefined): Promise<void> {
    return this.document.notifyExternalChange(observedMtimeNano);
  }

  public setPendingHunks(hunks: readonly DiffHunk[]): void {
    this.document.setPendingHunks(hunks);
  }

  public onPendingHunksChange(hunks: readonly DiffHunk[]): void {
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

  public onContentChange(content: FileDocumentContent): void {
    if (!this.viewHost || this.disposed) return;
    switch (content.kind) {
      case "text":
        this.lspRefusedAtLength = 0;
        this.lspTooLarge = !lspDocFits(content.text.length, [content.text]);
        this.mountOrUpdateCodeMirror(content.text, content.readOnly, content.preserveViewport);
        break;
      case "image":
        this.renderImagePreview(content.mime, content.sizeBytes, content.dataUrl);
        break;
      case "binary":
        this.renderBinaryCard(content.sizeBytes, content.customCopy);
        break;
      case "oversize":
        this.renderOversizeCard(content.sizeBytes);
        break;
      case "placeholder":
        this.renderPlaceholderCard(content.heading, content.detail, content.showActions);
        break;
    }
  }

  public onAppendReadOnlyText(chunk: string): void {
    if (!this.view || this.disposed) return;
    const end = this.view.state.doc.length;
    this.view.dispatch({
      changes: { from: end, to: end, insert: chunk },
      annotations: syncAnnotation.of(true),
    });
  }

  public onPromoteToPrimary(currentText: string): void {
    if (!this.viewHost || this.disposed || this.document.getContent()?.kind !== "text") return;
    const prevSel = this.view?.state.selection.main ?? null;
    const prevTop = this.view?.scrollDOM.scrollTop ?? 0;
    const prevLeft = this.view?.scrollDOM.scrollLeft ?? 0;

    this.lspRefusedAtLength = 0;
    this.lspTooLarge = !lspDocFits(currentText.length, [currentText]);
    this.mountOrUpdateCodeMirror(currentText, this.document.isReadOnlyBuffer(), false);

    if (this.view && prevSel) {
      const anchor = Math.min(prevSel.anchor, this.view.state.doc.length);
      const head = Math.min(prevSel.head, this.view.state.doc.length);
      this.view.dispatch({
        selection: { anchor, head },
        annotations: syncAnnotation.of(true),
      });
      this.view.scrollDOM.scrollTop = prevTop;
      this.view.scrollDOM.scrollLeft = prevLeft;
    }
  }

  public onBannerChange(banner: FileDocumentBanner | null): void {
    if (!this.bannerSlot) return;
    clearNode(this.bannerSlot);
    if (!banner) return;
    switch (banner.kind) {
      case "conflict":
        this.renderConflictBanner(banner.message);
        break;
      case "restored-deleted":
        this.renderRestoredDeletedBanner();
        break;
      case "restored-offline":
        this.renderRestoredOfflineBanner();
        break;
      case "large-readonly":
        this.renderLargeReadOnlyBanner(
          banner.totalBytes,
          banner.loadedBytes,
          Boolean(banner.loadingAll),
        );
        break;
      case "large-readonly-full":
        this.bannerSlot.appendChild(
          el("div", {
            className: "sag-editor-banner sag-editor-banner-info",
            text: `Read-only large file (${formatBytesHuman(banner.totalBytes)}).`,
          }),
        );
        break;
      case "svg-toggle":
        this.renderSvgToggleBanner(banner.showingSource);
        break;
    }
  }

  public onTransientFlash(message: string): void {
    if (!this.bannerSlot) return;
    const note = el("div", {
      className: "sag-editor-banner sag-editor-banner-flash",
      text: message,
    });
    this.bannerSlot.appendChild(note);
    setTimeout(() => {
      note.remove();
    }, 2200);
  }

  public onStatusNoticeChange(notice: FileDocumentStatusNotice | null): void {
    const bar = this.statusBar;
    if (!bar) return;
    if (!notice) {
      bar.hidden = true;
      bar.textContent = "";
      bar.className = "sag-editor-status-bar";
      bar.removeAttribute("title");
      return;
    }
    bar.textContent = notice.text;
    bar.title = notice.text;
    bar.className = notice.isError
      ? "sag-editor-status-bar sag-editor-status-error"
      : "sag-editor-status-bar";
    bar.hidden = false;
  }

  public onLspStatusChange(status: LspStatus | null): void {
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

  private mountOrUpdateCodeMirror(
    docText: string,
    readOnly: boolean,
    preserveViewport: boolean,
  ): void {
    if (!this.viewHost) return;
    const isPrimary = this.document.ensureMountedPrimary(this);

    if (this.view && preserveViewport) {
      const prevSel = this.view.state.selection.main;
      const scrollDOM = this.view.scrollDOM;
      const prevTop = scrollDOM.scrollTop;
      const prevLeft = scrollDOM.scrollLeft;

      const clampedAnchor = Math.min(prevSel.anchor, docText.length);
      const clampedHead = Math.min(prevSel.head, docText.length);
      this.view.dispatch({
        changes: { from: 0, to: this.view.state.doc.length, insert: docText },
        selection: { anchor: clampedAnchor, head: clampedHead },
        annotations: syncAnnotation.of(true),
        effects: this.readOnlyCompartment.reconfigure([
          EditorState.readOnly.of(readOnly),
          EditorView.editable.of(!readOnly),
        ]),
      });
      scrollDOM.scrollTop = prevTop;
      scrollDOM.scrollLeft = prevLeft;

      if (isPrimary) {
        if (
          !this.document.isLspEligible() ||
          this.document.isLspDeleted() ||
          this.lspTooLarge
        ) {
          void this.lspRebind();
        } else if (this.lspBinding) {
          this.lspManager?.sync(this.lspBinding);
        } else {
          void this.lspRebind();
        }
      }
      return;
    }

    this.destroyView();
    clearNode(this.viewHost);

    const nonce = readStyleNonce();
    const roleHistoryKeymap = isPrimary
      ? historyKeymap
      : [
          { key: "Mod-z", run: () => this.document.runUndo() },
          { key: "Mod-Shift-z", run: () => this.document.runRedo() },
          { key: "Mod-y", run: () => this.document.runRedo() },
        ];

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
      historyExtensionForRole(isPrimary),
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
      this.minimapCompartment.of(
        createMinimapExtension({ mode: this.minimapMode, isEditorTier: this.isEditorTier }),
      ),
      keymap.of([
        {
          key: "Ctrl-g",
          run: (v) => gotoLine(v),
        },
        ...closeBracketsKeymap,
        ...defaultKeymap,
        ...searchKeymap,
        ...roleHistoryKeymap,
        ...foldKeymap,
        ...completionKeymap,
        indentWithTab,
      ]),
      EditorView.domEventHandlers({
        blur: () => {
          this.document.notifyViewBlur();
        },
      }),
    ];

    this.view = new EditorView({
      state: EditorState.create({ doc: docText, extensions }),
      parent: this.viewHost,
      dispatchTransactions: (trs, view) => {
        view.update(trs);
        this.document.handleViewTransactions(this, trs);
      },
    });

    const pendingHunks = this.document.getPendingHunks();
    if (pendingHunks.length > 0) {
      this.applyDiffGutterMarkers(pendingHunks);
    }
    if (this.pendingScrollLine !== null) {
      const targetLine = this.pendingScrollLine;
      this.pendingScrollLine = null;
      this.scrollToLine(targetLine);
    }

    if (docText.length <= 1024 * 1024) {
      void this.loadLanguageExtension();
    }

    if (isPrimary) {
      void this.lspRebind();
    } else {
      const mirrored = this.document.getMirroredDiagnostics();
      if (mirrored.length > 0) {
        const spec = setDiagnostics(this.view.state, mirrored);
        this.view.dispatch({ ...spec, annotations: syncAnnotation.of(true) });
      }
    }

    this.flushViewWaiters(this.view);
  }

  /**
   * Binds the primary view to its language session: drops any previous binding,
   * then (when the file is eligible and the daemon supports it) loads the
   * manager chunk and registers a binding tied to the current view.
   */
  private async lspRebind(): Promise<void> {
    this.lspUnbind();
    if (!this.document.isPrimaryView(this)) return;
    const host = this.opts.lsp;
    const view = this.view;
    if (
      !host ||
      !view ||
      !this.document.isLspEligible() ||
      this.document.isLspDeleted() ||
      this.document.isLspSuspended()
    ) {
      return;
    }
    const languageId = lspLanguageIdForPath(this.relPath);
    if (!languageId || !editorLsp.isSupported()) return;
    if (this.lspTooLarge) {
      this.document.setLspStatus(LSP_TOO_LARGE_STATUS);
      return;
    }
    const gen = this.lspGen;
    const mgr = await editorLsp.load();
    if (!mgr || gen !== this.lspGen || this.view !== view || !this.document.isPrimaryView(this)) {
      return;
    }
    const relPath = this.relPath;
    const binding: LspDocBinding = {
      ref: host.ref,
      languageId,
      relPath: () => relPath,
      // session.ts is CodeMirror-free, so extensions cross it as unknown.
      attach: (ext) => this.lspReconfigure(binding, view, ext as Extension),
      detach: () => this.lspReconfigure(binding, view, LSP_NO_EXTENSION),
      setStatus: (status) => {
        if (this.lspBinding === binding) this.document.setLspStatus(status);
      },
      hasFocus: () => view.hasFocus,
      openFile: (rel) => host.openFile(rel),
      ...(host.getOpenFile ? { getOpenFile: (rel: string) => host.getOpenFile?.(rel) ?? null } : {}),
      ...(host.showNotice
        ? { showNotice: (message: string, isError?: boolean) => host.showNotice?.(message, isError) }
        : {}),
      onTooLarge: () => {
        if (this.lspBinding !== binding || this.view !== view) return;
        this.lspTooLarge = true;
        this.lspRefusedAtLength = view.state.doc.length;
        void this.lspRebind();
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
    const view = this.view;
    view?.dispatch({
      effects: [
        this.lspCompartment.reconfigure([]),
        ...editorLsp.clearDiagnosticsEffects(view.state),
      ],
    });
    this.document.mirrorDiagnosticsToSecondaries([]);
    this.document.setLspStatus(null);
  }

  private lspCheckSize(doc: Text): void {
    if (
      !this.document.isPrimaryView(this) ||
      !this.opts.lsp ||
      !this.document.isLspEligible() ||
      !lspLanguageIdForPath(this.relPath)
    ) {
      return;
    }
    const fits =
      lspDocFits(doc.length, doc) &&
      (this.lspRefusedAtLength === 0 || doc.length < this.lspRefusedAtLength);
    if (fits === !this.lspTooLarge) return;
    this.lspTooLarge = !fits;
    if (fits) this.lspRefusedAtLength = 0;
    const view = this.view;
    queueMicrotask(() => {
      if (this.view !== view || this.lspTooLarge === fits) return;
      void this.lspRebind();
    });
  }

  private lspReconfigure(binding: LspDocBinding, view: EditorView, ext: Extension): void {
    if (this.lspBinding !== binding || this.view !== view) return;
    const clear = ext === LSP_NO_EXTENSION ? editorLsp.clearDiagnosticsEffects(view.state) : [];
    view.dispatch({ effects: [this.lspCompartment.reconfigure(ext), ...clear] });
    if (ext === LSP_NO_EXTENSION) {
      this.document.mirrorDiagnosticsToSecondaries([]);
    }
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
    if (!this.view || this.document.isUntitled()) return;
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

  private renderSvgToggleBanner(showingSource: boolean): void {
    if (!this.bannerSlot) return;
    const toggleBtn = btn(
      showingSource ? "Preview SVG" : "View SVG Source",
      "btn btn-sm btn-outline-secondary",
      () => {
        this.document.setPreferSvgSource(!showingSource);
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

  private renderLargeReadOnlyBanner(
    totalBytes: number,
    loadedBytes: number,
    loadingAll: boolean,
  ): void {
    if (!this.bannerSlot) return;
    const loadAllBtn = btn(
      loadingAll ? "Loading…" : "Load Full File",
      "btn btn-sm btn-outline-light",
      () => {
        void this.document.loadRemainingReadOnlyChunks(loadedBytes, totalBytes);
      },
    );
    loadAllBtn.disabled = loadingAll;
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

  private renderConflictBanner(message: string): void {
    if (!this.bannerSlot) return;
    const reloadBtn = btn("Reload from Disk", "btn btn-sm btn-outline-light", () => {
      void this.document.loadFromDisk(true, false);
    });
    const overwriteBtn = btn("Overwrite Disk", "btn btn-sm btn-danger", () => {
      void this.document.save(true);
    });
    const keepBtn = btn("Keep Mine", "btn btn-sm btn-outline-secondary", () => {
      this.document.dismissBanner();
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
    const saveBtn = btn("Save", "btn btn-sm btn-primary", () => {
      void this.document.save(true);
    });
    const discardBtn = btn("Discard", "btn btn-sm btn-outline-danger", () => {
      this.document.discardRestored();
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
    const retryBtn = btn("Retry", "btn btn-sm btn-outline-light", () => {
      this.document.retryRestoredVerification();
    });
    const discardBtn = btn("Discard", "btn btn-sm btn-outline-danger", () => {
      this.document.discardRestored();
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
