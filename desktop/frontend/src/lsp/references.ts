/**
 * LSP Find References with previews for both open and unopened workspace files.
 *
 * Replaces @codemirror/lsp-client's built-in findReferencesKeymap, which only
 * shows references in already-open tabs. Pure grouping and preview extraction
 * helpers are DOM-free for Node unit tests.
 */

import { StateEffect, StateField, type Extension } from "@codemirror/state";
import { EditorView, showPanel, type KeyBinding, type Panel } from "@codemirror/view";
import { LSPPlugin } from "@codemirror/lsp-client";
import { clampLspPositionToOffset, type LspPosition, type LspRange } from "./format.ts";
import { sameFileUri, uriToRelPath } from "./uri.ts";

/** Maximum bytes read per unopened file for reference line previews. */
export const REFERENCES_PREVIEW_MAX_BYTES = 256 * 1024;
/** Maximum concurrent fs/read calls when populating unopened file previews. */
export const REFERENCES_READ_CONCURRENCY = 4;
const DEFAULT_PREVIEW_MAX_LEN = 160;

export interface LspLocation {
  uri: string;
  range: LspRange;
}

export interface ReferenceEntry {
  uri: string;
  relPath: string;
  range: LspRange;
  preview: string;
}

export interface ReferenceFileGroup {
  uri: string;
  relPath: string;
  items: ReferenceEntry[];
}

export interface LspReferencesHost {
  readonly rootUri: string;
  /** Returns the live EditorView if `relPath` is already open, or null. */
  getOpenView(relPath: string): EditorView | null;
  /** Reads bounded UTF-8 text from an unopened workspace file, or null on binary/error. */
  readFilePreview(relPath: string, maxBytes: number): Promise<string | null>;
  /** Shows a brief user-facing status/toast message. */
  showNotice(message: string, isError?: boolean): void;
}

function compareStrings(a: string, b: string): number {
  if (a < b) return -1;
  if (a > b) return 1;
  return 0;
}

/**
 * Confines LSP reference locations to `rootUri`, deduplicates identical
 * `(relPath, line, character)` entries, and groups them sorted by `relPath`
 * and position.
 */
export function groupReferencesByFile(
  locations: readonly LspLocation[],
  rootUri: string,
): ReferenceFileGroup[] {
  const byRel = new Map<string, ReferenceFileGroup>();
  const seen = new Set<string>();

  for (const loc of locations) {
    if (!loc || typeof loc.uri !== "string" || !loc.range || !loc.range.start || !loc.range.end) {
      continue;
    }
    const relPath = uriToRelPath(rootUri, loc.uri);
    if (relPath === null) continue;

    const dedupeKey = `${relPath}\u0000${loc.range.start.line}\u0000${loc.range.start.character}`;
    if (seen.has(dedupeKey)) continue;
    seen.add(dedupeKey);

    let group = byRel.get(relPath);
    if (!group) {
      group = { uri: loc.uri, relPath, items: [] };
      byRel.set(relPath, group);
    }
    group.items.push({
      uri: loc.uri,
      relPath,
      range: loc.range,
      preview: "",
    });
  }

  const groups = Array.from(byRel.values());
  groups.sort((a, b) => compareStrings(a.relPath, b.relPath));
  for (const group of groups) {
    group.items.sort((a, b) => {
      if (a.range.start.line !== b.range.start.line) {
        return a.range.start.line - b.range.start.line;
      }
      return a.range.start.character - b.range.start.character;
    });
  }
  return groups;
}

/**
 * Extracts and trims a single 0-based line from `text` without splitting the
 * entire file into an array, truncating with an ellipsis past `maxLen`.
 */
export function extractLinePreview(
  text: string,
  zeroBasedLine: number,
  maxLen = DEFAULT_PREVIEW_MAX_LEN,
): string {
  if (zeroBasedLine < 0 || !Number.isFinite(zeroBasedLine)) return "";
  const targetLine = Math.floor(zeroBasedLine);
  let line = 0;
  let start = 0;
  const len = text.length;

  while (line < targetLine && start < len) {
    const nl = text.indexOf("\n", start);
    const cr = text.indexOf("\r", start);
    let breakAt: number;
    if (nl === -1 && cr === -1) return "";
    if (cr !== -1 && (nl === -1 || cr < nl)) {
      breakAt = cr;
      start = cr + 1 < len && text.charCodeAt(cr + 1) === 0x0a ? cr + 2 : cr + 1;
    } else {
      breakAt = nl;
      start = nl + 1;
    }
    if (breakAt < 0) return "";
    line++;
  }

  if (line !== targetLine || start > len) return "";
  if (start === len && targetLine > 0 && len > 0) {
    // Trailing newline produced an empty final line.
    return "";
  }

  let end = start;
  while (end < len) {
    const ch = text.charCodeAt(end);
    if (ch === 0x0a || ch === 0x0d) break;
    end++;
  }

  const trimmed = text.slice(start, end).trim();
  if (maxLen <= 0 || trimmed.length <= maxLen) return trimmed;
  if (maxLen === 1) return "…";
  return `${trimmed.slice(0, maxLen - 1)}…`;
}

async function runWithConcurrency<T>(
  items: readonly T[],
  concurrency: number,
  worker: (item: T) => Promise<void>,
): Promise<void> {
  if (items.length === 0) return;
  let nextIndex = 0;
  const count = Math.min(Math.max(1, concurrency), items.length);
  const runners = Array.from({ length: count }, async () => {
    while (nextIndex < items.length) {
      const idx = nextIndex++;
      const item = items[idx];
      if (item === undefined) return;
      await worker(item);
    }
  });
  await Promise.all(runners);
}

interface ReferencesPanelData {
  groups: readonly ReferenceFileGroup[];
  totalCount: number;
  onJump: (entry: ReferenceEntry) => void;
}

const setReferencesPanelEffect = StateEffect.define<ReferencesPanelData | null>();

/** Per-view monotonic generation counter to discard overlapping async reference requests. */
const refRequestGen = new WeakMap<EditorView, number>();

function nextRefRequestGen(view: EditorView): number {
  const next = (refRequestGen.get(view) ?? 0) + 1;
  refRequestGen.set(view, next);
  return next;
}

const referencesPanelField = StateField.define<ReferencesPanelData | null>({
  create: () => null,
  update(value, tr) {
    for (const effect of tr.effects) {
      if (effect.is(setReferencesPanelEffect)) {
        return effect.value;
      }
    }
    return value;
  },
  provide: (field) =>
    showPanel.from(field, (data) => (data ? (view) => buildReferencesPanel(view, data) : null)),
});

/** Extension providing the CodeMirror bottom panel for LSP references. */
export const lspReferencesPanelExtension: Extension = referencesPanelField;

/** Closes the LSP references panel if open and invalidates any in-flight request. */
export function closeReferencesPanel(view: EditorView): boolean {
  nextRefRequestGen(view);
  const current = view.state.field(referencesPanelField, false);
  if (!current) return false;
  view.dispatch({ effects: setReferencesPanelEffect.of(null) });
  view.focus();
  return true;
}

function buildReferencesPanel(view: EditorView, data: ReferencesPanelData): Panel {
  const dom = document.createElement("div");
  dom.className = "sag-lsp-refs-panel";
  dom.tabIndex = 0;
  dom.setAttribute("role", "region");
  dom.setAttribute("aria-label", "Symbol references");

  const header = document.createElement("div");
  header.className = "sag-lsp-refs-header";

  const title = document.createElement("span");
  title.className = "sag-lsp-refs-title";
  const refWord = data.totalCount === 1 ? "reference" : "references";
  const fileWord = data.groups.length === 1 ? "file" : "files";
  title.textContent = `${data.totalCount} ${refWord} in ${data.groups.length} ${fileWord}`;

  const closeBtn = document.createElement("button");
  closeBtn.type = "button";
  closeBtn.className = "sag-lsp-refs-close";
  closeBtn.textContent = "×";
  closeBtn.setAttribute("aria-label", "Close references");
  closeBtn.addEventListener("click", () => {
    closeReferencesPanel(view);
  });

  header.append(title, closeBtn);

  const list = document.createElement("div");
  list.className = "sag-lsp-refs-list";
  list.setAttribute("role", "listbox");

  const rows: Array<{ el: HTMLButtonElement; entry: ReferenceEntry }> = [];
  let activeIndex = 0;

  const setActive = (next: number): void => {
    if (rows.length === 0) return;
    const clamped = Math.max(0, Math.min(next, rows.length - 1));
    const prev = rows[activeIndex];
    if (prev) {
      prev.el.classList.remove("sag-lsp-refs-row-active");
      prev.el.setAttribute("aria-selected", "false");
    }
    activeIndex = clamped;
    const curr = rows[activeIndex];
    if (curr) {
      curr.el.classList.add("sag-lsp-refs-row-active");
      curr.el.setAttribute("aria-selected", "true");
      curr.el.scrollIntoView({ block: "nearest" });
    }
  };

  for (const group of data.groups) {
    const groupHeader = document.createElement("div");
    groupHeader.className = "sag-lsp-refs-group-header";

    const pathSpan = document.createElement("span");
    pathSpan.className = "sag-lsp-refs-group-path";
    pathSpan.textContent = group.relPath;

    const countSpan = document.createElement("span");
    countSpan.className = "sag-lsp-refs-group-count";
    countSpan.textContent = String(group.items.length);

    groupHeader.append(pathSpan, countSpan);
    list.appendChild(groupHeader);

    for (const entry of group.items) {
      const idx = rows.length;
      const row = document.createElement("button");
      row.type = "button";
      row.className = "sag-lsp-refs-row";
      row.setAttribute("role", "option");
      row.setAttribute("aria-selected", "false");

      const locSpan = document.createElement("span");
      locSpan.className = "sag-lsp-refs-loc";
      locSpan.textContent = `${entry.range.start.line + 1}:${entry.range.start.character + 1}`;

      const previewSpan = document.createElement("span");
      previewSpan.className = "sag-lsp-refs-preview";
      previewSpan.textContent = entry.preview;

      row.append(locSpan, previewSpan);
      row.addEventListener("click", () => {
        setActive(idx);
        data.onJump(entry);
      });
      row.addEventListener("focus", () => {
        if (activeIndex !== idx) {
          setActive(idx);
        }
      });
      rows.push({ el: row, entry });
      list.appendChild(row);
    }
  }

  if (rows.length > 0) {
    setActive(0);
  }

  dom.addEventListener("keydown", (ev) => {
    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      setActive(activeIndex + 1);
    } else if (ev.key === "ArrowUp") {
      ev.preventDefault();
      setActive(activeIndex - 1);
    } else if (ev.key === "Enter") {
      if (ev.target === closeBtn) return;
      ev.preventDefault();
      const curr = rows[activeIndex];
      if (curr) data.onJump(curr.entry);
    } else if (ev.key === "Escape") {
      ev.preventDefault();
      closeReferencesPanel(view);
    }
  });

  dom.append(header, list);

  return {
    dom,
    top: false,
    mount() {
      dom.focus();
    },
  };
}

function selectRangeInView(targetView: EditorView, range: LspRange): void {
  const doc = targetView.state.doc;
  const from = clampLspPositionToOffset(doc, range.start);
  const to = Math.max(from, clampLspPositionToOffset(doc, range.end));
  targetView.dispatch({
    selection: { anchor: from, head: to },
    effects: EditorView.scrollIntoView(from, { y: "center" }),
    userEvent: "select.references",
  });
  targetView.focus();
}

async function populatePreviews(
  groups: readonly ReferenceFileGroup[],
  plugin: LSPPlugin,
  host: LspReferencesHost,
): Promise<void> {
  const unopenedGroups: ReferenceFileGroup[] = [];

  for (const group of groups) {
    const wsFile = plugin.client.workspace.getFile(group.uri);
    const openView = wsFile?.getView() ?? host.getOpenView(group.relPath);
    if (openView) {
      const doc = openView.state.doc;
      for (const item of group.items) {
        const oneBased = item.range.start.line + 1;
        if (oneBased >= 1 && oneBased <= doc.lines) {
          const lineText = doc.line(oneBased).text.trim();
          item.preview =
            lineText.length > DEFAULT_PREVIEW_MAX_LEN
              ? `${lineText.slice(0, DEFAULT_PREVIEW_MAX_LEN - 1)}…`
              : lineText;
        }
      }
    } else {
      unopenedGroups.push(group);
    }
  }

  await runWithConcurrency(unopenedGroups, REFERENCES_READ_CONCURRENCY, async (group) => {
    let text: string | null;
    try {
      text = await host.readFilePreview(group.relPath, REFERENCES_PREVIEW_MAX_BYTES);
    } catch {
      return;
    }
    if (text === null) return;
    for (const item of group.items) {
      item.preview = extractLinePreview(text, item.range.start.line, DEFAULT_PREVIEW_MAX_LEN);
    }
  });
}

async function runFindReferences(
  view: EditorView,
  plugin: LSPPlugin,
  host: LspReferencesHost,
): Promise<void> {
  const gen = nextRefRequestGen(view);
  const isCurrent = (): boolean =>
    refRequestGen.get(view) === gen && LSPPlugin.get(view) === plugin && view.dom.isConnected;

  plugin.client.sync();

  let locations: LspLocation[] | null;
  try {
    locations = await plugin.client.request<
      {
        textDocument: { uri: string };
        position: LspPosition;
        context: { includeDeclaration: boolean };
      },
      LspLocation[] | null
    >("textDocument/references", {
      textDocument: { uri: plugin.uri },
      position: plugin.toPosition(view.state.selection.main.head),
      context: { includeDeclaration: true },
    });
  } catch (err: unknown) {
    if (!isCurrent()) return;
    plugin.reportError("Finding references failed", err);
    return;
  }

  if (!isCurrent()) return;

  const groups = locations ? groupReferencesByFile(locations, host.rootUri) : [];
  if (groups.length === 0) {
    closeReferencesPanel(view);
    host.showNotice("No references found.");
    return;
  }

  await populatePreviews(groups, plugin, host);

  if (!isCurrent()) return;

  let totalCount = 0;
  for (const group of groups) totalCount += group.items.length;

  const onJump = (entry: ReferenceEntry): void => {
    if (sameFileUri(entry.uri, plugin.uri)) {
      selectRangeInView(view, entry.range);
      return;
    }
    void plugin.client.workspace
      .displayFile(entry.uri)
      .then((targetView) => {
        if (!targetView) return;
        selectRangeInView(targetView, entry.range);
      })
      .catch((err: unknown) => {
        plugin.reportError("Opening reference failed", err);
      });
  };

  view.dispatch({
    effects: setReferencesPanelEffect.of({ groups, totalCount, onJump }),
  });
}

/** Triggers LSP Find References for the symbol under the cursor. */
export function lspFindReferences(view: EditorView, host: LspReferencesHost): boolean {
  const plugin = LSPPlugin.get(view);
  if (!plugin || !plugin.client.serverCapabilities?.referencesProvider) return false;
  void runFindReferences(view, plugin, host).catch((err: unknown) => {
    plugin.reportError("Finding references failed", err);
  });
  return true;
}

/** Keymap binding Shift-F12 to find references and Escape to close the panel. */
export function lspFindReferencesKeymap(host: LspReferencesHost): readonly KeyBinding[] {
  return [
    { key: "Shift-F12", run: (view) => lspFindReferences(view, host), preventDefault: true },
    { key: "Escape", run: closeReferencesPanel },
  ];
}
