/**
 * Workspace-wide symbol rename via LSP (`textDocument/prepareRename` +
 * `textDocument/rename`).
 *
 * Every target URI is confined to the workspace root before any tab is opened
 * or modified. Edits always flow through CodeMirror views so undo history,
 * dirty tracking, hot exit, and split-view sync remain consistent, with zero
 * silent disk writes.
 */

import type { Text } from "@codemirror/state";
import type { EditorView, KeyBinding } from "@codemirror/view";
import { LSPPlugin } from "@codemirror/lsp-client";
import { confirmAction, promptInput } from "../confirm.ts";
import {
  clampLspPositionToOffset,
  lspEditsToChangeSpecs,
  type LspPosition,
  type LspRange,
  type LspTextEdit,
} from "./format.ts";
import { uriToRelPath } from "./uri.ts";

/** Confirm with the user before opening more than this many unopened tabs. */
export const RENAME_UNOPENED_CONFIRM_THRESHOLD = 10;
const MAX_SYMBOL_NAME_LENGTH = 256;

export interface LspTextDocumentEdit {
  textDocument: {
    uri: string;
    version?: number | null | undefined;
  };
  edits: readonly LspTextEdit[];
}

export interface LspResourceOperation {
  kind: "create" | "rename" | "delete" | string;
}

export interface LspWorkspaceEdit {
  changes?: Readonly<Record<string, readonly LspTextEdit[]>> | undefined;
  documentChanges?: readonly (LspTextDocumentEdit | LspResourceOperation)[] | undefined;
}

export interface NormalizedWorkspaceEdit {
  fileEdits: Map<string, LspTextEdit[]>;
  skippedOutOfRoot: number;
  skippedResourceOps: number;
}

export interface OpenWorkspaceFileInfo {
  view: EditorView | null;
  readOnly: boolean;
  lspTooLarge: boolean;
}

export interface LspRenameHost {
  readonly rootUri: string;
  /** Returns info for an already-open workspace tab, or null if not currently open. */
  getOpenFile(relPath: string): OpenWorkspaceFileInfo | null;
  /** Opens a workspace-relative file as a pinned tab and resolves to its EditorView. */
  openFile(relPath: string): Promise<EditorView | null>;
  /** Shows a brief user-facing status/toast message. */
  showNotice(message: string, isError?: boolean): void;
  /** Optional override for prompting the new symbol name (defaults to confirm.ts modal). */
  promptNewName?(initial: string): Promise<string | null>;
  /** Optional override for confirming large multi-file renames (defaults to confirm.ts modal). */
  confirmManyFiles?(unopenedCount: number): Promise<boolean>;
}

function isResourceOperation(
  item: LspTextDocumentEdit | LspResourceOperation,
): item is LspResourceOperation {
  return typeof item === "object" && item !== null && "kind" in item;
}

function appendFileEdits(
  target: Map<string, LspTextEdit[]>,
  relPath: string,
  edits: readonly LspTextEdit[],
): void {
  if (edits.length === 0) return;
  const existing = target.get(relPath);
  if (existing) {
    existing.push(...edits);
  } else {
    target.set(relPath, [...edits]);
  }
}

/**
 * Normalizes an LSP `WorkspaceEdit` into workspace-relative per-file edit lists.
 *
 * Supports both `documentChanges` (preferred when present per LSP 3.17) and
 * `changes`, confines every URI to `rootUri` via `uriToRelPath`, and counts any
 * out-of-root URIs or unsupported resource operations (`create`/`rename`/`delete`).
 */
export function normalizeWorkspaceEdit(
  edit: LspWorkspaceEdit | null | undefined,
  rootUri: string,
): NormalizedWorkspaceEdit {
  const fileEdits = new Map<string, LspTextEdit[]>();
  let skippedOutOfRoot = 0;
  let skippedResourceOps = 0;

  if (!edit) {
    return { fileEdits, skippedOutOfRoot, skippedResourceOps };
  }

  if (Array.isArray(edit.documentChanges)) {
    for (const entry of edit.documentChanges) {
      if (isResourceOperation(entry)) {
        skippedResourceOps++;
        continue;
      }
      const uri = entry.textDocument?.uri;
      if (typeof uri !== "string" || !Array.isArray(entry.edits) || entry.edits.length === 0) {
        continue;
      }
      const rel = uriToRelPath(rootUri, uri);
      if (rel === null) {
        skippedOutOfRoot++;
        continue;
      }
      appendFileEdits(fileEdits, rel, entry.edits);
    }
    return { fileEdits, skippedOutOfRoot, skippedResourceOps };
  }

  if (edit.changes && typeof edit.changes === "object") {
    for (const [uri, edits] of Object.entries(edit.changes)) {
      if (!Array.isArray(edits) || edits.length === 0) continue;
      const rel = uriToRelPath(rootUri, uri);
      if (rel === null) {
        skippedOutOfRoot++;
        continue;
      }
      appendFileEdits(fileEdits, rel, edits);
    }
  }

  return { fileEdits, skippedOutOfRoot, skippedResourceOps };
}

type PrepareRenameResponse =
  | LspRange
  | { range: LspRange; placeholder: string }
  | { defaultBehavior: boolean }
  | null;

function isLspRange(value: unknown): value is LspRange {
  if (!value || typeof value !== "object") return false;
  return "start" in value && "end" in value;
}

function extractPreparePlaceholder(
  view: EditorView,
  plugin: LSPPlugin,
  res: PrepareRenameResponse,
): { placeholder: string; pos: LspPosition } | null {
  if (!res || typeof res !== "object") return null;
  if ("placeholder" in res && typeof res.placeholder === "string" && isLspRange(res.range)) {
    return { placeholder: res.placeholder, pos: res.range.start };
  }
  if (isLspRange(res)) {
    const from = clampLspPositionToOffset(view.state.doc, res.start);
    const to = clampLspPositionToOffset(view.state.doc, res.end);
    const placeholder = view.state.sliceDoc(Math.min(from, to), Math.max(from, to));
    return { placeholder, pos: res.start };
  }
  if ("defaultBehavior" in res && res.defaultBehavior) {
    const head = view.state.selection.main.head;
    const word = view.state.wordAt(head);
    if (!word) return null;
    return {
      placeholder: view.state.sliceDoc(word.from, word.to),
      pos: plugin.toPosition(word.from),
    };
  }
  return null;
}

function isMethodNotFoundError(err: unknown): boolean {
  if (err && typeof err === "object" && "code" in err && err.code === -32601) {
    return true;
  }
  const msg = err instanceof Error ? err.message : String(err);
  return msg.includes("-32601") || /method not found/i.test(msg);
}

function formatRenameSummary(stats: {
  renamedFiles: number;
  renamedOccurrences: number;
  skippedReadOnly: number;
  skippedTooLarge: number;
  skippedOutOfRoot: number;
  skippedResourceOps: number;
  skippedStale: number;
  skippedFailed: number;
}): string {
  const occWord = stats.renamedOccurrences === 1 ? "occurrence" : "occurrences";
  const fileWord = stats.renamedFiles === 1 ? "file" : "files";
  const base =
    stats.renamedFiles > 0
      ? `Renamed ${stats.renamedOccurrences} ${occWord} in ${stats.renamedFiles} ${fileWord}.`
      : "No files were modified by rename.";

  const warnings: string[] = [];
  if (stats.skippedReadOnly > 0) warnings.push(`${stats.skippedReadOnly} read-only`);
  if (stats.skippedTooLarge > 0) warnings.push(`${stats.skippedTooLarge} too large`);
  if (stats.skippedOutOfRoot > 0) warnings.push(`${stats.skippedOutOfRoot} outside workspace`);
  if (stats.skippedResourceOps > 0) warnings.push(`${stats.skippedResourceOps} file ops`);
  if (stats.skippedStale > 0) warnings.push(`${stats.skippedStale} modified during rename`);
  if (stats.skippedFailed > 0) warnings.push(`${stats.skippedFailed} failed`);

  return warnings.length > 0 ? `${base} Skipped: ${warnings.join(", ")}.` : base;
}

async function runRename(view: EditorView, plugin: LSPPlugin, host: LspRenameHost): Promise<void> {
  const head = view.state.selection.main.head;
  const rp = plugin.client.serverCapabilities?.renameProvider;
  const supportsPrepare = typeof rp === "object" && rp !== null && Boolean(rp.prepareProvider);

  plugin.client.sync();

  let initialName = "";
  let renamePos: LspPosition = plugin.toPosition(head);

  if (supportsPrepare) {
    try {
      const prepared = await plugin.client.request<
        { textDocument: { uri: string }; position: LspPosition },
        PrepareRenameResponse
      >("textDocument/prepareRename", {
        textDocument: { uri: plugin.uri },
        position: renamePos,
      });
      if (prepared === null) {
        host.showNotice("Cannot rename symbol at cursor.");
        return;
      }
      const extracted = extractPreparePlaceholder(view, plugin, prepared);
      if (extracted) {
        initialName = extracted.placeholder;
        renamePos = extracted.pos;
      }
    } catch (err: unknown) {
      if (!isMethodNotFoundError(err)) {
        host.showNotice(`Rename unavailable: ${err instanceof Error ? err.message : String(err)}`, true);
        return;
      }
    }
  }

  if (!initialName) {
    const word = view.state.wordAt(head);
    if (!word) {
      host.showNotice("Place cursor on a symbol to rename.");
      return;
    }
    initialName = view.state.sliceDoc(word.from, word.to);
    renamePos = plugin.toPosition(word.from);
  }

  const newName = host.promptNewName
    ? await host.promptNewName(initialName)
    : await promptInput({
        title: "Rename Symbol",
        label: "New symbol name",
        initial: initialName,
        confirmLabel: "Rename",
        maxLength: MAX_SYMBOL_NAME_LENGTH,
      });

  if (newName === null || newName === initialName) return;

  plugin.client.sync();

  // Snapshot open document states before the async rename request so edits are
  // never dispatched against a buffer that mutated mid-flight.
  const triggerStartDoc = view.state.doc;
  const triggerRelPath = uriToRelPath(host.rootUri, plugin.uri);
  const startDocs = new Map<string, Text>();
  for (const wsFile of plugin.client.workspace.files) {
    const rel = uriToRelPath(host.rootUri, wsFile.uri);
    if (rel === null) continue;
    const openView = wsFile.getView();
    startDocs.set(rel, openView ? openView.state.doc : wsFile.doc);
  }
  if (triggerRelPath !== null) {
    startDocs.set(triggerRelPath, triggerStartDoc);
  }

  let workspaceEdit: LspWorkspaceEdit | null;
  try {
    workspaceEdit = await plugin.client.request<
      { textDocument: { uri: string }; position: LspPosition; newName: string },
      LspWorkspaceEdit | null
    >("textDocument/rename", {
      textDocument: { uri: plugin.uri },
      position: renamePos,
      newName,
    });
  } catch (err: unknown) {
    host.showNotice(`Rename failed: ${err instanceof Error ? err.message : String(err)}`, true);
    return;
  }

  const normalized = normalizeWorkspaceEdit(workspaceEdit, host.rootUri);
  if (normalized.fileEdits.size === 0) {
    host.showNotice(
      formatRenameSummary({
        renamedFiles: 0,
        renamedOccurrences: 0,
        skippedReadOnly: 0,
        skippedTooLarge: 0,
        skippedOutOfRoot: normalized.skippedOutOfRoot,
        skippedResourceOps: normalized.skippedResourceOps,
        skippedStale: 0,
        skippedFailed: 0,
      }),
    );
    return;
  }

  let unopenedCount = 0;
  for (const relPath of normalized.fileEdits.keys()) {
    const info = host.getOpenFile(relPath);
    if (info) {
      if (info.view && !startDocs.has(relPath)) {
        startDocs.set(relPath, info.view.state.doc);
      }
    } else {
      unopenedCount++;
    }
  }

  if (unopenedCount > RENAME_UNOPENED_CONFIRM_THRESHOLD) {
    const confirmed = host.confirmManyFiles
      ? await host.confirmManyFiles(unopenedCount)
      : await confirmAction({
          title: "Rename Across Multiple Files",
          body: `Rename will open ${unopenedCount} unopened files as unsaved tabs. Continue?`,
          confirmLabel: "Continue",
        });
    if (!confirmed) return;
  }

  // Re-resolve open vs unopened targets after confirmation so tabs closed or
  // opened while waiting for user confirmation are handled accurately.
  const openTargets: Array<{ relPath: string; edits: LspTextEdit[]; info: OpenWorkspaceFileInfo }> = [];
  const unopenedTargets: Array<{ relPath: string; edits: LspTextEdit[] }> = [];

  for (const [relPath, edits] of normalized.fileEdits) {
    const info = host.getOpenFile(relPath);
    if (info) {
      if (!info.view && !info.readOnly && !info.lspTooLarge) {
        unopenedTargets.push({ relPath, edits });
      } else {
        openTargets.push({ relPath, edits, info });
      }
    } else {
      unopenedTargets.push({ relPath, edits });
    }
  }

  let renamedFiles = 0;
  let renamedOccurrences = 0;
  let skippedReadOnly = 0;
  let skippedTooLarge = 0;
  let skippedStale = 0;
  let skippedFailed = 0;

  for (const { relPath, edits, info } of openTargets) {
    if (info.readOnly || info.view?.state.readOnly) {
      skippedReadOnly++;
      continue;
    }
    if (info.lspTooLarge) {
      skippedTooLarge++;
      continue;
    }
    const targetView = info.view;
    if (!targetView) {
      skippedFailed++;
      continue;
    }
    const expectedDoc = startDocs.get(relPath);
    const isInitiatingFile =
      targetView === view || (triggerRelPath !== null && relPath === triggerRelPath);
    if (
      !targetView.dom.isConnected ||
      (expectedDoc !== undefined && targetView.state.doc !== expectedDoc) ||
      (isInitiatingFile && view.state.doc !== triggerStartDoc)
    ) {
      skippedStale++;
      continue;
    }
    const specs = lspEditsToChangeSpecs(targetView.state.doc.toString(), edits);
    if (specs.length === 0) {
      skippedFailed++;
      continue;
    }
    targetView.dispatch({ changes: specs, userEvent: "rename" });
    renamedFiles++;
    renamedOccurrences += specs.length;
  }

  for (const { relPath, edits } of unopenedTargets) {
    const targetView = await host.openFile(relPath);
    if (!targetView || !targetView.dom.isConnected) {
      skippedFailed++;
      continue;
    }
    if (targetView.state.readOnly) {
      skippedReadOnly++;
      continue;
    }
    const specs = lspEditsToChangeSpecs(targetView.state.doc.toString(), edits);
    if (specs.length === 0) {
      skippedFailed++;
      continue;
    }
    targetView.dispatch({ changes: specs, userEvent: "rename" });
    renamedFiles++;
    renamedOccurrences += specs.length;
  }

  host.showNotice(
    formatRenameSummary({
      renamedFiles,
      renamedOccurrences,
      skippedReadOnly,
      skippedTooLarge,
      skippedOutOfRoot: normalized.skippedOutOfRoot,
      skippedResourceOps: normalized.skippedResourceOps,
      skippedStale,
      skippedFailed,
    }),
    (skippedFailed > 0 || skippedStale > 0) && renamedFiles === 0,
  );
}

/** Triggers LSP symbol rename for the symbol under the cursor. */
export function lspRenameSymbol(view: EditorView, host: LspRenameHost): boolean {
  if (view.state.readOnly) return false;
  const plugin = LSPPlugin.get(view);
  if (!plugin || !plugin.client.serverCapabilities?.renameProvider) return false;
  void runRename(view, plugin, host).catch((err: unknown) => {
    host.showNotice(`Rename failed: ${err instanceof Error ? err.message : String(err)}`, true);
  });
  return true;
}

/** Keymap binding F2 to LSP workspace symbol rename. */
export function lspRenameKeymap(host: LspRenameHost): readonly KeyBinding[] {
  return [{ key: "F2", run: (view) => lspRenameSymbol(view, host), preventDefault: true }];
}
