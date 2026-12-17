import { history, redo, undo } from "@codemirror/commands";
import { setDiagnostics, setDiagnosticsEffect, type Diagnostic } from "@codemirror/lint";
import {
  Annotation,
  type EditorState,
  type Extension,
  type Transaction,
  type TransactionSpec,
} from "@codemirror/state";
import { formatError } from "./dom.ts";
import type { LspStatus } from "./lsp/facade.ts";
import type { DiffHunk, FSReadResult, HotExitRecord } from "./types.ts";

export const MAX_EDITABLE_BYTES = 4 * 1024 * 1024;
export const MAX_READONLY_TEXT_BYTES = 50 * 1024 * 1024;
export const MAX_IMAGE_PREVIEW_BYTES = 5 * 1024 * 1024;

export const PROMOTED_UNDO_RESET_NOTICE =
  "Undo history reset after closing primary split view";
const PROMOTED_NOTICE_DURATION_MS = 5000;

/**
 * Marks transactions forwarded between split views of the same FileDocument so
 * receiving views apply the ChangeSet without re-broadcasting (preventing
 * infinite ping-pong) and without double-firing document change callbacks.
 */
export const syncAnnotation = Annotation.define<boolean>();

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

export function imageMimeForPath(relPath: string): string | null {
  const dot = relPath.lastIndexOf(".");
  if (dot < 0 || dot === relPath.length - 1) return null;
  const ext = relPath.slice(dot + 1).toLowerCase();
  return IMAGE_MIME_BY_EXT[ext] ?? null;
}

export function formatBytesHuman(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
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

/**
 * Minimal CodeMirror target satisfied by both EditorView (browser) and
 * headless EditorState-backed test views (Node).
 */
export interface SplitViewTarget {
  readonly state: EditorState;
  dispatch(...specs: readonly (Transaction | TransactionSpec)[]): void;
}

export type FileDocumentContent =
  | {
      kind: "text";
      text: string;
      readOnly: boolean;
      preserveViewport: boolean;
    }
  | {
      kind: "image";
      mime: string;
      sizeBytes: number;
      dataUrl: string;
    }
  | {
      kind: "binary";
      sizeBytes: number;
      customCopy?: string | undefined;
    }
  | {
      kind: "oversize";
      sizeBytes: number;
    }
  | {
      kind: "placeholder";
      heading: string;
      detail: string;
      showActions: boolean;
    };

export type FileDocumentBanner =
  | { kind: "conflict"; message: string }
  | { kind: "restored-deleted" }
  | { kind: "restored-offline" }
  | { kind: "large-readonly"; totalBytes: number; loadedBytes: number; loadingAll?: boolean }
  | { kind: "large-readonly-full"; totalBytes: number }
  | { kind: "svg-toggle"; showingSource: boolean };

export interface FileDocumentStatusNotice {
  text: string;
  isError: boolean;
}

export interface FileDocumentSnapshot {
  relPath: string;
  untitled?: boolean | undefined;
  title?: string | undefined;
  text: string;
  eol: string;
  bom: boolean;
  baseHash: string;
  baseMtimeNano: number;
}

/**
 * View contract implemented by FileEditorTab (DOM) and headless test views.
 * Every view attached to a FileDocument receives document-wide broadcasts.
 */
export interface FileDocumentView {
  /** Returns the active CodeMirror view/state target when a text editor is mounted. */
  getEditorTarget(): SplitViewTarget | null;
  /** Called when the document's content changes (initial load, reload, hot-exit, error). */
  onContentChange(content: FileDocumentContent): void;
  /** Appends additional read-only text when loading remaining chunks of a large file. */
  onAppendReadOnlyText?(chunk: string): void;
  /** Called when the active document banner changes (conflict, restored, large file, SVG). */
  onBannerChange(banner: FileDocumentBanner | null): void;
  /** Called for transient info flashes such as "Updated on disk". */
  onTransientFlash?(message: string): void;
  /** Called when the document's status bar notice changes. */
  onStatusNoticeChange(notice: FileDocumentStatusNotice | null): void;
  /** Called when the document's LSP status indicator changes. */
  onLspStatusChange?(status: LspStatus | null): void;
  /** Called when pending git diff gutter hunks update. */
  onPendingHunksChange(hunks: readonly DiffHunk[]): void;
  /** Called when the document's workspace-relative path is remapped (rename/move). */
  onRelPathChange(nextRel: string): void;
  /** Called when a secondary view is promoted to primary after the old primary closes. */
  onPromoteToPrimary(currentText: string): void;
  /** Called on the primary view when LSP suspension or deletion state changes. */
  onLspStateChange?(): void;
  /** Called on the primary view after a user edit so it can re-check LSP size limits and touch the session. */
  onPrimaryDocEdited?(state: EditorState): void;
}

export interface FileDocumentOptions {
  relPath: string;
  editable: boolean;
  untitled?: boolean | undefined;
  untitledTitle?: string | undefined;
  readFile(relPath: string, offset?: number, length?: number): Promise<FSReadResult | null>;
  statFile(
    relPath: string,
    includeHash?: boolean,
  ): Promise<{ size: number; mtimeNano: number; hash?: string | undefined } | null>;
  saveFile?(params: {
    relPath: string;
    text: string;
    eol: string;
    bom: boolean;
    ifHash?: string | undefined;
  }): Promise<{ hash: string; mtimeNano: number } | null>;
  onSaveUntitledAs?(doc: FileDocument): Promise<boolean>;
  onDirtyChange?(dirty: boolean): void;
  onDocChanged?(snap: FileDocumentSnapshot & { dirty: boolean }): void;
  onEditorBlur?(): void;
  onRestoredStateChange?(restored: boolean): void;
  onDiscardRestored?(): void;
  onExternalDelete?(): void;
  onExternalRestore?(): void;
  onConfirmCloseDirty?(relPath: string): Promise<"save" | "discard" | "cancel">;
  onToast?(message: string, isError?: boolean, err?: unknown): void;
  /** Optional timer injection for deterministic unit tests. */
  setTimer?(fn: () => void, ms: number): ReturnType<typeof setTimeout>;
  clearTimer?(id: ReturnType<typeof setTimeout>): void;
}

/**
 * Returns the CodeMirror history extension for a view based on its role.
 * Only the primary view owns history(); secondary views route undo/redo to
 * the primary view via FileDocument.runUndo() / runRedo().
 */
export function historyExtensionForRole(isPrimary: boolean): Extension {
  return isPrimary ? history() : [];
}

/**
 * Clamps diagnostic ranges to the target document length so mirroring never
 * throws even if a secondary view is transiently shorter.
 */
function clampDiagnostics(
  diagnostics: readonly Diagnostic[],
  docLength: number,
): readonly Diagnostic[] {
  return diagnostics.map((d) => {
    const from = Math.max(0, Math.min(d.from, docLength));
    const to = Math.max(from, Math.min(d.to, docLength));
    return from === d.from && to === d.to ? d : { ...d, from, to };
  });
}

/**
 * Shared document model owned per `(workspace, relPath)`.
 *
 * Holds file metadata, dirty/conflict/hot-exit state, single-flight save and
 * disk reload logic, diff gutter hunks, and the registry of attached views.
 * Coordinates CodeMirror split-view synchronization (`syncAnnotation`),
 * primary-owned undo history, diagnostic mirroring, primary promotion on close,
 * and last-view dirty close prompts.
 */
export class FileDocument {
  public relPath: string;

  private readonly opts: FileDocumentOptions;
  private readonly views: FileDocumentView[] = [];
  private readonly setTimerFn: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
  private readonly clearTimerFn: (id: ReturnType<typeof setTimeout>) => void;

  private loaded = false;
  private loading = false;
  private loadGen = 0;
  private disposed = false;
  private activeSavePromise: Promise<boolean> | null = null;
  private syncing = false;

  private baseText: string | null = "";
  private currentText: string | null = null;
  private baseHash = "";
  private baseMtimeNano = 0;
  private baseEOL = "lf";
  private baseBOM = false;
  private fileSize = 0;

  private isDirty = false;
  private diskConflictDetected = false;
  private restoredUnconfirmed = false;
  private pendingRestoredRecord: HotExitRecord | null = null;
  private pendingRestoredBanner: {
    kind: "deleted" | "offline" | "conflict";
    detail?: string;
  } | null = null;

  private isReadOnly = false;
  private isTruncated = false;
  private isBinary = false;
  private preferSvgSource = false;
  private untitled = false;
  private untitledTitle = "Untitled";

  private lspEligible = false;
  private lspDeleted = false;
  private lspSuspended = false;
  private lspStatus: LspStatus | null = null;

  private content: FileDocumentContent | null = null;
  private banner: FileDocumentBanner | null = null;
  private statusNotice: FileDocumentStatusNotice | null = null;
  private pendingHunks: readonly DiffHunk[] = [];
  private mirroredDiagnostics: readonly Diagnostic[] = [];
  private promotedNoticeTimer: ReturnType<typeof setTimeout> | null = null;

  constructor(opts: FileDocumentOptions) {
    this.opts = opts;
    this.relPath = opts.relPath;
    this.setTimerFn = opts.setTimer ?? ((fn, ms) => setTimeout(fn, ms));
    this.clearTimerFn = opts.clearTimer ?? ((id) => clearTimeout(id));
    this.untitled = Boolean(opts.untitled);
    this.untitledTitle = opts.untitledTitle || "Untitled";
    if (this.untitled) {
      this.loaded = true;
      this.baseText = "";
      this.currentText = "";
      this.isReadOnly = !opts.editable;
      this.lspEligible = false;
      this.content = {
        kind: "text",
        text: "",
        readOnly: !opts.editable,
        preserveViewport: false,
      };
    }
  }

  public isUntitled(): boolean {
    return this.untitled;
  }

  public getUntitledTitle(): string {
    return this.untitledTitle;
  }

  public isEditableOption(): boolean {
    return this.opts.editable;
  }

  public isLoaded(): boolean {
    return this.loaded;
  }

  public isLoading(): boolean {
    return this.loading;
  }

  public isDisposed(): boolean {
    return this.disposed;
  }

  public viewCount(): number {
    return this.views.length;
  }

  public getPrimaryView(): FileDocumentView | null {
    return this.views[0] ?? null;
  }

  public isPrimaryView(view: FileDocumentView): boolean {
    return this.views[0] === view;
  }

  public getViews(): readonly FileDocumentView[] {
    return this.views;
  }

  public getContent(): FileDocumentContent | null {
    return this.content;
  }

  public getBanner(): FileDocumentBanner | null {
    return this.banner;
  }

  public getStatusNotice(): FileDocumentStatusNotice | null {
    return this.statusNotice;
  }

  public getLspStatus(): LspStatus | null {
    return this.lspStatus;
  }

  public getPendingHunks(): readonly DiffHunk[] {
    return this.pendingHunks;
  }

  public getMirroredDiagnostics(): readonly Diagnostic[] {
    return this.mirroredDiagnostics;
  }

  public isLspEligible(): boolean {
    return this.lspEligible;
  }

  public isLspDeleted(): boolean {
    return this.lspDeleted;
  }

  public isLspSuspended(): boolean {
    return this.lspSuspended;
  }

  public getFileSize(): number {
    return this.fileSize;
  }

  public getBaseEOL(): string {
    return this.baseEOL;
  }

  public getBaseBOM(): boolean {
    return this.baseBOM;
  }

  public getBaseHash(): string {
    return this.baseHash;
  }

  public getLastKnownMtime(): number {
    return this.baseMtimeNano;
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

  /**
   * Attaches a view to this document. The first attached view becomes the
   * primary view (owns history() and LSP); subsequent views are secondary.
   * Returns true if the attached view is primary.
   */
  public attachView(view: FileDocumentView): boolean {
    const existing = this.views.indexOf(view);
    if (existing >= 0) {
      return existing === 0;
    }
    this.views.push(view);
    return this.views.length === 1;
  }

  /**
   * Ensures `view` becomes the primary view when the current primary is an
   * unmounted background tab (`getEditorTarget() === null`). Swaps `view` to
   * index 0 without emitting the undo-reset notice (the old primary had no
   * mounted editor history) and returns whether `view` is now primary.
   */
  public ensureMountedPrimary(view: FileDocumentView): boolean {
    const idx = this.views.indexOf(view);
    if (idx < 0) return false;
    if (idx === 0) return true;
    const currentPrimary = this.views[0];
    if (currentPrimary && currentPrimary.getEditorTarget() === null) {
      this.views.splice(idx, 1);
      this.views.unshift(view);
      return true;
    }
    return false;
  }

  /**
   * Detaches a view from this document. If the primary view detaches while at
   * least one secondary view remains open, the next view is promoted to
   * primary (rebuilt with history() and LSP, with a brief status notice).
   */
  public detachView(view: FileDocumentView): void {
    const idx = this.views.indexOf(view);
    if (idx < 0) return;

    // Capture live text before removing the primary view so promotion keeps latest edits.
    const liveText = this.getLiveText();
    if (liveText !== null) {
      this.currentText = liveText;
    }

    const wasPrimary = idx === 0;
    this.views.splice(idx, 1);

    if (this.views.length === 0) {
      this.clearPromotedNoticeTimer();
      return;
    }

    if (wasPrimary) {
      const promoted = this.views[0];
      if (!promoted) return;
      if (this.content?.kind === "text") {
        this.setPromotedStatusNotice();
        promoted.onPromoteToPrimary(this.currentText ?? "");
      }
    }
  }

  /**
   * Returns the current live text of the document from the primary view (or
   * any mounted view), falling back to the cached text or pending hot-exit record.
   */
  public getLiveText(): string | null {
    for (const view of this.views) {
      const target = view.getEditorTarget();
      if (target) {
        return target.state.doc.toString();
      }
    }
    if (this.currentText !== null) {
      return this.currentText;
    }
    if (this.pendingRestoredRecord) {
      return this.pendingRestoredRecord.text;
    }
    return null;
  }

  public getBufferSnapshot(): FileDocumentSnapshot | null {
    const text = this.getLiveText();
    if (text === null) return null;
    return {
      relPath: this.relPath,
      ...(this.untitled ? { untitled: true, title: this.untitledTitle } : {}),
      text,
      eol: this.baseEOL,
      bom: this.baseBOM,
      baseHash: this.baseHash,
      baseMtimeNano: this.baseMtimeNano,
    };
  }

  /**
   * Processes transactions dispatched on any attached view.
   *
   * 1. Doc-changing transactions without `syncAnnotation` are forwarded to all
   *    other attached views with `syncAnnotation.of(true)` (preventing loops),
   *    and update dirty state + `onDocChanged` once per document.
   * 2. Diagnostics published on the primary view (`setDiagnosticsEffect`) are
   *    mirrored to all secondary views via `@codemirror/lint` `setDiagnostics`.
   */
  public handleViewTransactions(
    sourceView: FileDocumentView,
    trs: readonly Transaction[],
  ): void {
    if (this.disposed || this.syncing) return;

    const docChangeTrs: Transaction[] = [];
    let latestDiagnostics: readonly Diagnostic[] | null = null;
    const isPrimary = this.isPrimaryView(sourceView);

    for (const tr of trs) {
      if (tr.docChanged && !tr.annotation(syncAnnotation)) {
        docChangeTrs.push(tr);
      }
      if (isPrimary) {
        for (const eff of tr.effects) {
          if (eff.is(setDiagnosticsEffect)) {
            latestDiagnostics = eff.value;
          }
        }
      }
    }

    if (docChangeTrs.length > 0) {
      this.syncing = true;
      try {
        for (const other of this.views) {
          if (other === sourceView) continue;
          const target = other.getEditorTarget();
          if (!target) continue;
          for (const tr of docChangeTrs) {
            target.dispatch({
              changes: tr.changes,
              annotations: syncAnnotation.of(true),
            });
          }
        }
      } finally {
        this.syncing = false;
      }

      const sourceTarget = sourceView.getEditorTarget();
      if (sourceTarget) {
        const current = sourceTarget.state.doc.toString();
        this.currentText = current;
        if (this.content && this.content.kind === "text") {
          this.content = { ...this.content, text: current };
        }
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
          ...(this.untitled ? { untitled: true, title: this.untitledTitle } : {}),
          text: current,
          eol: this.baseEOL,
          bom: this.baseBOM,
          baseHash: this.baseHash,
          baseMtimeNano: this.baseMtimeNano,
          dirty,
        });
        const primaryTarget = this.views[0]?.getEditorTarget();
        if (primaryTarget) {
          this.views[0]?.onPrimaryDocEdited?.(primaryTarget.state);
        }
      }
    }

    if (latestDiagnostics !== null) {
      this.mirrorDiagnosticsToSecondaries(latestDiagnostics);
    }
  }

  /** Mirrors diagnostics from the primary view's LSP to all secondary views. */
  public mirrorDiagnosticsToSecondaries(diagnostics: readonly Diagnostic[]): void {
    this.mirroredDiagnostics = diagnostics;
    if (this.views.length <= 1) return;
    this.syncing = true;
    try {
      for (let i = 1; i < this.views.length; i++) {
        const sec = this.views[i];
        const target = sec?.getEditorTarget();
        if (!target) continue;
        const clamped = clampDiagnostics(diagnostics, target.state.doc.length);
        const spec = setDiagnostics(target.state, clamped);
        target.dispatch({
          ...spec,
          annotations: syncAnnotation.of(true),
        });
      }
    } finally {
      this.syncing = false;
    }
  }

  /**
   * Routes undo to the primary view (which owns CodeMirror's history()).
   * The resulting transaction automatically syncs back to all secondary views.
   */
  public runUndo(): boolean {
    const target = this.views[0]?.getEditorTarget();
    if (!target) return false;
    return undo(target);
  }

  /**
   * Routes redo to the primary view (which owns CodeMirror's history()).
   * The resulting transaction automatically syncs back to all secondary views.
   */
  public runRedo(): boolean {
    const target = this.views[0]?.getEditorTarget();
    if (!target) return false;
    return redo(target);
  }

  /**
   * Returns true if closing a view should prompt the user to save/discard.
   * Only the LAST open view of a dirty document prompts.
   */
  public shouldPromptOnClose(): boolean {
    return this.isDirty && this.views.length <= 1;
  }

  /**
   * Guards closing an individual view. Closing one of multiple views of a
   * dirty document succeeds immediately without prompting or losing edits.
   */
  public async canCloseView(_view: FileDocumentView): Promise<boolean> {
    if (!this.shouldPromptOnClose() || !this.opts.onConfirmCloseDirty) {
      return true;
    }
    const choice = await this.opts.onConfirmCloseDirty(this.relPath);
    if (choice === "cancel") return false;
    if (choice === "save") {
      return this.save(false);
    }
    return true;
  }

  /**
   * Promotes an untitled buffer to a disk-backed file after Save As succeeds.
   * Updates path/hash/mtime, clears dirty state, enables LSP, and notifies all
   * attached views so syntax highlighting and language servers rebind.
   */
  public promoteFromUntitled(targetRel: string, hash: string, mtimeNano: number): void {
    const savedText = this.getLiveText() ?? this.currentText ?? "";
    this.untitled = false;
    this.relPath = targetRel;
    this.baseText = savedText;
    this.currentText = savedText;
    this.baseHash = hash;
    this.baseMtimeNano = mtimeNano;
    this.diskConflictDetected = false;
    this.pendingRestoredBanner = null;
    this.pendingRestoredRecord = null;
    this.lspEligible = true;
    this.setRestoredUnconfirmed(false);
    this.setStatusNotice(null);
    this.setDirtyState(false);
    this.setBanner(null);
    for (const view of this.views) {
      view.onRelPathChange(targetRel);
    }
  }

  public updateRelPath(nextRel: string): void {
    if (this.relPath === nextRel) return;
    this.relPath = nextRel;
    for (const view of this.views) {
      view.onRelPathChange(nextRel);
    }
  }

  public setLspSuspended(suspended: boolean): void {
    if (this.lspSuspended === suspended) return;
    this.lspSuspended = suspended;
    this.views[0]?.onLspStateChange?.();
  }

  public setLspStatus(status: LspStatus | null): void {
    this.lspStatus = status;
    for (const view of this.views) {
      view.onLspStatusChange?.(status);
    }
  }

  public setStatusNotice(text: string | null, isError = false): void {
    this.clearPromotedNoticeTimer();
    this.statusNotice = text ? { text, isError } : null;
    for (const view of this.views) {
      view.onStatusNoticeChange(this.statusNotice);
    }
  }

  public setPendingHunks(hunks: readonly DiffHunk[]): void {
    this.pendingHunks = hunks;
    for (const view of this.views) {
      view.onPendingHunksChange(hunks);
    }
  }

  public notifyViewBlur(): void {
    this.opts.onEditorBlur?.();
  }

  public dismissBanner(): void {
    this.pendingRestoredBanner = null;
    this.setBanner(null);
  }

  public discardRestored(): void {
    this.pendingRestoredBanner = null;
    this.setBanner(null);
    this.opts.onDiscardRestored?.();
  }

  public setPreferSvgSource(prefer: boolean): void {
    this.preferSvgSource = prefer;
    if (this.isDirty && this.currentText !== null) {
      if (!prefer) {
        const sizeBytes = new TextEncoder().encode(this.currentText).byteLength;
        this.setBanner({ kind: "svg-toggle", showingSource: false });
        this.setContentAndBroadcast({
          kind: "image",
          mime: "image/svg+xml",
          sizeBytes,
          dataUrl: `data:image/svg+xml;utf8,${encodeURIComponent(this.currentText)}`,
        });
        return;
      }
      this.setBanner({ kind: "svg-toggle", showingSource: true });
      this.setContentAndBroadcast({
        kind: "text",
        text: this.currentText,
        readOnly: false,
        preserveViewport: false,
      });
      return;
    }
    void this.loadFromDisk(false);
  }

  public retryRestoredVerification(): void {
    void this.verifyRestoredAgainstDisk();
  }

  /**
   * Hydrates this document from a persisted Hot Exit backup record and
   * verifies the file on disk via statFile(relPath, true).
   */
  public hydrateFromHotExit(rec: HotExitRecord): void {
    this.loadGen += 1;
    this.loaded = true;
    this.loading = false;
    if (rec.untitled) {
      this.untitled = true;
      this.untitledTitle = rec.title || this.untitledTitle || "Untitled";
    }
    this.baseText = this.untitled ? "" : null;
    this.baseHash = rec.baseHash;
    this.baseMtimeNano = rec.baseMtimeNano;
    this.baseEOL = rec.eol === "crlf" ? "crlf" : "lf";
    this.baseBOM = Boolean(rec.bom);
    this.diskConflictDetected = false;
    this.pendingRestoredBanner = null;
    this.isBinary = false;
    this.isTruncated = false;
    this.isReadOnly = !this.opts.editable;
    this.lspEligible = !this.untitled;
    this.pendingRestoredRecord = rec;

    const normalizedDoc = rec.text.replace(/\r\n?/g, "\n");
    this.currentText = normalizedDoc;
    this.content = {
      kind: "text",
      text: normalizedDoc,
      readOnly: !this.opts.editable,
      preserveViewport: false,
    };

    const dirty = this.untitled ? normalizedDoc.length > 0 : true;
    this.setDirtyState(dirty);
    this.setRestoredUnconfirmed(true);
    this.setStatusNotice(dirty ? "Restored unsaved changes" : null, false);
    this.setBanner(null);
    this.broadcastContent(this.content);
    if (!this.untitled) {
      void this.verifyRestoredAgainstDisk();
    }
  }

  /** Saves the current buffer when editable, honoring optimistic `ifHash` unless `forceOverwrite` is true. */
  public async save(forceOverwrite = false, options?: { quiet?: boolean }): Promise<boolean> {
    if (this.untitled) {
      if (!this.opts.editable || !this.opts.onSaveUntitledAs) {
        return false;
      }
      if (this.activeSavePromise) {
        return this.activeSavePromise;
      }
      const run = this.opts.onSaveUntitledAs(this);
      this.activeSavePromise = run;
      try {
        return await run;
      } finally {
        if (this.activeSavePromise === run) {
          this.activeSavePromise = null;
        }
      }
    }
    if (!this.opts.editable || !this.opts.saveFile) {
      return false;
    }
    const text = this.getLiveText();
    if (text === null) {
      return false;
    }
    if (this.activeSavePromise) {
      const prevOk = await this.activeSavePromise;
      if (!prevOk && !forceOverwrite) {
        return false;
      }
      if (this.getLiveText() === null || (!this.isDirty && !forceOverwrite)) {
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
    if (!this.opts.editable || !this.opts.saveFile) {
      return false;
    }
    const savedText = this.getLiveText();
    if (savedText === null) {
      return false;
    }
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
      this.pendingRestoredRecord = null;
      this.setRestoredUnconfirmed(false);
      this.setStatusNotice(null);
      const currentText = this.getLiveText() ?? savedText;
      this.currentText = currentText;
      this.setDirtyState(currentText !== this.baseText);
      this.setBanner(null);
      return true;
    } catch (err) {
      const msg = formatError(err);
      if (msg.includes("-32016") || msg.toLowerCase().includes("conflict")) {
        this.diskConflictDetected = true;
        this.setBanner({
          kind: "conflict",
          message: "Save blocked: this file changed on disk since you opened it.",
        });
        return false;
      }
      if (quiet) {
        this.setStatusNotice(`Autosave failed: ${msg}`, true);
      } else {
        this.opts.onToast?.(`Save failed: ${msg}`, true, err);
      }
      return false;
    }
  }

  /**
   * Called when `tool_result`, `files_changed`, or `statBatch` notices on-disk
   * modification: silently reloads clean buffers while preserving each view's
   * cursor/scroll, or broadcasts a non-destructive conflict banner on dirty buffers.
   */
  public async notifyExternalChange(observedMtimeNano?: number | undefined): Promise<void> {
    if (this.untitled || !this.loaded || this.loading || this.activeSavePromise !== null || this.disposed) return;
    try {
      if (
        observedMtimeNano !== undefined &&
        this.baseMtimeNano > 0 &&
        observedMtimeNano === this.baseMtimeNano
      ) {
        return;
      }
      const st = await this.opts.statFile(this.relPath, Boolean(this.baseHash));
      if (this.disposed) return;
      if (!st) {
        this.markLspDeleted();
        this.opts.onExternalDelete?.();
        return;
      }
      this.opts.onExternalRestore?.();
      if (this.lspDeleted) {
        this.lspDeleted = false;
        this.views[0]?.onLspStateChange?.();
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
          this.setBanner({
            kind: "conflict",
            message: "This file changed on disk while you have unsaved edits.",
          });
        }
        return;
      }
      await this.loadFromDisk(true, true);
    } catch (err) {
      if (this.disposed) return;
      const msg = formatError(err).toLowerCase();
      if (
        msg.includes("no such file") ||
        msg.includes("not exist") ||
        msg.includes("enoent") ||
        msg.includes("cannot find the file")
      ) {
        this.markLspDeleted();
        this.opts.onExternalDelete?.();
      }
    }
  }

  public async loadFromDisk(preserveViewport: boolean, flashUpdated = false): Promise<void> {
    if (this.untitled || this.disposed) return;
    const gen = ++this.loadGen;
    this.loading = true;
    try {
      const st = await this.opts.statFile(this.relPath, false);
      if (gen !== this.loadGen || this.disposed) return;
      if (!st) {
        this.setContentAndBroadcast({
          kind: "placeholder",
          heading: "File unavailable",
          detail: "Unable to inspect this file.",
          showActions: false,
        });
        return;
      }
      this.fileSize = st.size;
      if (st.size > MAX_READONLY_TEXT_BYTES) {
        this.loaded = true;
        this.baseMtimeNano = st.mtimeNano;
        this.pendingRestoredBanner = null;
        this.lspEligible = false;
        this.setBanner(null);
        this.setContentAndBroadcast({ kind: "oversize", sizeBytes: st.size });
        return;
      }

      const imgMime = imageMimeForPath(this.relPath);
      if (
        imgMime &&
        st.size <= MAX_IMAGE_PREVIEW_BYTES &&
        !(imgMime === "image/svg+xml" && this.preferSvgSource)
      ) {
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
          if (
            offset === 0 &&
            st.size <= MAX_EDITABLE_BYTES &&
            part.text !== undefined &&
            imgMime === "image/svg+xml"
          ) {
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
        this.lspEligible = false;
        this.setBanner(
          imgMime === "image/svg+xml" ? { kind: "svg-toggle", showingSource: false } : null,
        );
        if (svgText !== undefined) {
          this.setContentAndBroadcast({
            kind: "image",
            mime: imgMime,
            sizeBytes: st.size,
            dataUrl: `data:image/svg+xml;utf8,${encodeURIComponent(svgText)}`,
          });
          return;
        }
        const totalLen = chunks.reduce((acc, c) => acc + c.byteLength, 0);
        const merged = new Uint8Array(totalLen);
        let pos = 0;
        for (const c of chunks) {
          merged.set(c, pos);
          pos += c.byteLength;
        }
        this.setContentAndBroadcast({
          kind: "image",
          mime: imgMime,
          sizeBytes: st.size,
          dataUrl: `data:${imgMime};base64,${encodeBase64Bytes(merged)}`,
        });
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
      this.fileSize = res.size;
      this.diskConflictDetected = false;
      this.pendingRestoredBanner = null;
      this.pendingRestoredRecord = null;
      this.isBinary = Boolean(res.binary || res.encoding === "non-utf8");
      this.isTruncated = Boolean(res.truncated);
      this.setRestoredUnconfirmed(false);
      this.setStatusNotice(null);

      if (res.binary) {
        this.lspEligible = false;
        this.setBanner(null);
        this.setContentAndBroadcast({ kind: "binary", sizeBytes: res.size });
        return;
      }
      if (res.encoding === "non-utf8") {
        this.lspEligible = false;
        this.setBanner(null);
        this.setContentAndBroadcast({
          kind: "binary",
          sizeBytes: res.size,
          customCopy: "This file is not valid UTF-8 and cannot be edited safely.",
        });
        return;
      }

      const text = res.text ?? "";
      const normalizedDoc = text.replace(/\r\n?/g, "\n");
      const readOnly =
        !this.opts.editable || Boolean(res.truncated) || res.size > MAX_EDITABLE_BYTES;
      this.isReadOnly = readOnly;

      if (imgMime === "image/svg+xml" && this.preferSvgSource) {
        this.setBanner({ kind: "svg-toggle", showingSource: true });
      } else if (res.truncated) {
        const initialBytes = new TextEncoder().encode(text).byteLength + (this.baseBOM ? 3 : 0);
        this.setBanner({
          kind: "large-readonly",
          totalBytes: res.size,
          loadedBytes: initialBytes,
        });
      } else {
        this.setBanner(null);
      }

      this.baseText = normalizedDoc;
      this.currentText = normalizedDoc;
      this.setDirtyState(false);
      // A partial (truncated) buffer would give the server a wrong document.
      this.lspEligible = !res.truncated;

      this.setContentAndBroadcast({
        kind: "text",
        text: normalizedDoc,
        readOnly,
        preserveViewport,
      });

      if (!res.truncated && flashUpdated) {
        for (const view of this.views) {
          view.onTransientFlash?.("Updated on disk");
        }
      }
    } catch (err) {
      if (gen !== this.loadGen || this.disposed) return;
      this.setContentAndBroadcast({
        kind: "placeholder",
        heading: "Failed to open file",
        detail: formatError(err),
        showActions: false,
      });
    } finally {
      if (gen === this.loadGen) {
        this.loading = false;
      }
    }
  }

  public async loadRemainingReadOnlyChunks(
    startOffset: number,
    totalBytes: number,
  ): Promise<void> {
    if (this.disposed) return;
    this.setBanner({
      kind: "large-readonly",
      totalBytes,
      loadedBytes: startOffset,
      loadingAll: true,
    });
    const enc = new TextEncoder();
    let offset = startOffset;
    try {
      while (offset < totalBytes && offset < MAX_READONLY_TEXT_BYTES && !this.disposed) {
        const res = await this.opts.readFile(this.relPath, offset, MAX_EDITABLE_BYTES);
        if (!res || res.binary || res.encoding === "non-utf8" || this.disposed) break;
        const chunkText = res.text ?? "";
        const consumed = enc.encode(chunkText).byteLength;
        if (consumed <= 0) break;
        offset += consumed;
        const insertDoc = this.baseEOL === "crlf" ? chunkText.replace(/\r\n/g, "\n") : chunkText;
        this.currentText = (this.currentText ?? "") + insertDoc;
        if (this.content && this.content.kind === "text") {
          this.content = { ...this.content, text: this.currentText };
        }
        this.syncing = true;
        try {
          for (const view of this.views) {
            view.onAppendReadOnlyText?.(insertDoc);
          }
        } finally {
          this.syncing = false;
        }
        if (!res.truncated) break;
      }
      if (!this.disposed) {
        this.setBanner({ kind: "large-readonly-full", totalBytes });
      }
    } catch (err) {
      if (!this.disposed) {
        this.setBanner({
          kind: "large-readonly",
          totalBytes,
          loadedBytes: offset,
          loadingAll: false,
        });
      }
      this.opts.onToast?.(`Failed loading remaining file chunks: ${formatError(err)}`, true);
    }
  }

  public dispose(): void {
    this.disposed = true;
    this.loadGen += 1;
    this.clearPromotedNoticeTimer();
    this.views.length = 0;
  }

  private async verifyRestoredAgainstDisk(): Promise<void> {
    const gen = ++this.loadGen;
    try {
      const st = await this.opts.statFile(this.relPath, true);
      if (gen !== this.loadGen || this.disposed) return;
      if (!st) {
        this.diskConflictDetected = true;
        this.pendingRestoredBanner = { kind: "deleted" };
        this.setBanner({ kind: "restored-deleted" });
        return;
      }
      const hashMatches = this.baseHash
        ? Boolean(st.hash && st.hash === this.baseHash)
        : st.mtimeNano === this.baseMtimeNano;
      if (hashMatches) {
        this.diskConflictDetected = false;
        this.pendingRestoredBanner = null;
        this.setBanner(null);
        if (this.restoredUnconfirmed) {
          this.setStatusNotice("Restored unsaved changes", false);
        }
        return;
      }
      const detail = "This file changed on disk while Sagittarius was closed.";
      this.diskConflictDetected = true;
      this.pendingRestoredBanner = { kind: "conflict", detail };
      this.setBanner({ kind: "conflict", message: detail });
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
        this.setBanner({ kind: "restored-deleted" });
        return;
      }
      this.pendingRestoredBanner = { kind: "offline" };
      this.setBanner({ kind: "restored-offline" });
    }
  }

  private markLspDeleted(): void {
    this.lspDeleted = true;
    this.views[0]?.onLspStateChange?.();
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

  private setBanner(next: FileDocumentBanner | null): void {
    this.banner = next;
    for (const view of this.views) {
      view.onBannerChange(next);
    }
  }

  private setContentAndBroadcast(content: FileDocumentContent): void {
    this.content = content;
    this.broadcastContent(content);
  }

  private broadcastContent(content: FileDocumentContent): void {
    this.syncing = true;
    try {
      for (const view of this.views) {
        view.onContentChange(content);
      }
    } finally {
      this.syncing = false;
    }
  }

  private setPromotedStatusNotice(): void {
    this.clearPromotedNoticeTimer();
    this.statusNotice = { text: PROMOTED_UNDO_RESET_NOTICE, isError: false };
    for (const view of this.views) {
      view.onStatusNoticeChange(this.statusNotice);
    }
    this.promotedNoticeTimer = this.setTimerFn(() => {
      this.promotedNoticeTimer = null;
      if (this.statusNotice?.text === PROMOTED_UNDO_RESET_NOTICE) {
        this.statusNotice = null;
        for (const view of this.views) {
          view.onStatusNoticeChange(null);
        }
      }
    }, PROMOTED_NOTICE_DURATION_MS);
  }

  private clearPromotedNoticeTimer(): void {
    if (this.promotedNoticeTimer !== null) {
      this.clearTimerFn(this.promotedNoticeTimer);
      this.promotedNoticeTimer = null;
    }
  }
}
