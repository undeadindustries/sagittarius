/**
 * Document and range formatting via LSP (`textDocument/formatting` and
 * `textDocument/rangeFormatting`).
 *
 * Pure edit-conversion helpers live here with no DOM access so Node unit tests
 * can exercise UTF-16 offset conversion, CRLF handling, sorting, and overlap
 * rejection directly.
 */

import { getIndentUnit, indentUnit } from "@codemirror/language";
import type { ChangeSpec, Text } from "@codemirror/state";
import type { EditorView, KeyBinding } from "@codemirror/view";
import { LSPPlugin } from "@codemirror/lsp-client";

/** Zero-based UTF-16 LSP position. */
export interface LspPosition {
  line: number;
  character: number;
}

/** LSP half-open range `[start, end)`. */
export interface LspRange {
  start: LspPosition;
  end: LspPosition;
}

/** LSP text replacement edit. */
export interface LspTextEdit {
  range: LspRange;
  newText: string;
}

/** Normalized CodeMirror change spec produced from an LSP TextEdit. */
export interface LspChangeSpec {
  from: number;
  to: number;
  insert: string;
}

interface LineBounds {
  start: number;
  end: number;
}

/** Precomputes UTF-16 start/end offsets (excluding line terminators) for every line. */
function computeLineBounds(text: string): LineBounds[] {
  const lines: LineBounds[] = [];
  let lineStart = 0;
  for (let i = 0; i < text.length; i++) {
    const ch = text.charCodeAt(i);
    if (ch === 0x0d /* \r */) {
      lines.push({ start: lineStart, end: i });
      if (i + 1 < text.length && text.charCodeAt(i + 1) === 0x0a /* \n */) {
        i++;
      }
      lineStart = i + 1;
    } else if (ch === 0x0a /* \n */) {
      lines.push({ start: lineStart, end: i });
      lineStart = i + 1;
    }
  }
  lines.push({ start: lineStart, end: text.length });
  return lines;
}

/** Converts a 0-based UTF-16 LSP position to a clamped document offset. */
export function lspPositionToOffset(lines: readonly LineBounds[], docLength: number, pos: LspPosition): number {
  if (pos.line < 0) return 0;
  const bounds = lines[pos.line];
  if (!bounds) return docLength;
  const char = Number.isFinite(pos.character) ? Math.max(0, Math.floor(pos.character)) : 0;
  const lineLen = bounds.end - bounds.start;
  return bounds.start + Math.min(char, lineLen);
}

/**
 * Converts a 0-based UTF-16 LSP position to a clamped CodeMirror document
 * offset without throwing `RangeError` on out-of-range lines or characters.
 */
export function clampLspPositionToOffset(doc: Text, pos: LspPosition): number {
  const rawLine = Number.isFinite(pos.line) ? Math.floor(pos.line) + 1 : 1;
  const lineNum = Math.max(1, Math.min(doc.lines, rawLine));
  const line = doc.line(lineNum);
  const rawChar = Number.isFinite(pos.character) ? Math.floor(pos.character) : 0;
  const ch = Math.max(0, Math.min(line.length, rawChar));
  return line.from + ch;
}

/**
 * Converts LSP `TextEdit[]` into sorted, validated CodeMirror `ChangeSpec`s.
 *
 * Returns an empty array when any edit has an inverted range or when two edits
 * overlap (violating the LSP contract), so callers never corrupt the buffer.
 */
export function lspEditsToChangeSpecs(
  docText: string,
  edits: readonly LspTextEdit[],
): LspChangeSpec[] {
  if (edits.length === 0) return [];
  const lines = computeLineBounds(docText);
  const docLength = docText.length;

  const indexed: Array<{ spec: LspChangeSpec; order: number }> = [];
  for (let i = 0; i < edits.length; i++) {
    const edit = edits[i];
    if (!edit || !edit.range || !edit.range.start || !edit.range.end) return [];
    const from = lspPositionToOffset(lines, docLength, edit.range.start);
    const to = lspPositionToOffset(lines, docLength, edit.range.end);
    if (to < from) return [];
    indexed.push({
      spec: { from, to, insert: edit.newText },
      order: i,
    });
  }

  indexed.sort((a, b) => {
    if (a.spec.from !== b.spec.from) return a.spec.from - b.spec.from;
    if (a.spec.to !== b.spec.to) return a.spec.to - b.spec.to;
    return a.order - b.order;
  });

  const specs: LspChangeSpec[] = [];
  let prevTo = -1;
  for (const item of indexed) {
    if (item.spec.from < prevTo) {
      // Overlapping edits violate LSP; discard the entire batch safely.
      return [];
    }
    prevTo = item.spec.to;
    specs.push(item.spec);
  }
  return specs;
}

/** True when at least one change actually alters the document text. */
function hasEffectiveChange(docText: string, changes: readonly LspChangeSpec[]): boolean {
  for (const c of changes) {
    if (docText.slice(c.from, c.to) !== c.insert) return true;
  }
  return false;
}

/**
 * Formats the active selection (when non-empty and supported by the server) or
 * the entire document via LSP. Discards stale edits if the buffer changes while
 * the formatting request is in flight.
 */
export function formatDocumentOrSelection(view: EditorView): boolean {
  if (view.state.readOnly) return false;
  const plugin = LSPPlugin.get(view);
  if (!plugin) return false;

  const caps = plugin.client.serverCapabilities;
  if (!caps) return false;

  const mainSel = view.state.selection.main;
  const canRange = Boolean(caps.documentRangeFormattingProvider);
  const canFull = Boolean(caps.documentFormattingProvider);
  const useRange = !mainSel.empty && canRange;
  if (!useRange && !canFull) return false;

  const options = {
    tabSize: getIndentUnit(view.state),
    insertSpaces: !view.state.facet(indentUnit).includes("\t"),
  };
  const startDoc = view.state.doc;
  const uri = plugin.uri;

  plugin.client.sync();

  const request = useRange
    ? plugin.client.request<
        {
          textDocument: { uri: string };
          range: LspRange;
          options: { tabSize: number; insertSpaces: boolean };
        },
        LspTextEdit[] | null
      >("textDocument/rangeFormatting", {
        textDocument: { uri },
        range: {
          start: plugin.toPosition(mainSel.from),
          end: plugin.toPosition(mainSel.to),
        },
        options,
      })
    : plugin.client.request<
        {
          textDocument: { uri: string };
          options: { tabSize: number; insertSpaces: boolean };
        },
        LspTextEdit[] | null
      >("textDocument/formatting", {
        textDocument: { uri },
        options,
      });

  void plugin.client
    .withMapping(async (mapping) => {
      const edits = await request;
      if (!edits || edits.length === 0) return;
      // Discard stale formatting results if the document changed or became read-only.
      const changed = mapping.getMapping(uri);
      if ((changed && !changed.empty) || view.state.doc !== startDoc || view.state.readOnly) {
        return;
      }
      const docText = startDoc.toString();
      const specs = lspEditsToChangeSpecs(docText, edits);
      if (specs.length === 0 || !hasEffectiveChange(docText, specs)) return;
      const changes: ChangeSpec = specs;
      view.dispatch({ changes, userEvent: "format" });
    })
    .catch((err: unknown) => {
      plugin.reportError("Formatting request failed", err);
    });

  return true;
}

/** Keymap binding Shift-Alt-f to LSP document/selection formatting. */
export const lspFormatKeymap: readonly KeyBinding[] = [
  { key: "Shift-Alt-f", run: formatDocumentOrSelection, preventDefault: true },
];
