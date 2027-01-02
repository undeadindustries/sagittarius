// CodeMirror 6 inline-chip composer adapter for the Desktop chat input.
// Renders slash command and skill chips as atomic inline widgets inside a
// plain-text backing document so wrapped lines flow full-width from the left
// edge, copy/paste stays readable, and undo/redo restores chips atomically.

import {
  history,
  historyKeymap,
  insertNewline,
  invertedEffects,
  isolateHistory,
  redo,
  standardKeymap,
  undo,
} from "@codemirror/commands";
import {
  Compartment,
  EditorSelection,
  EditorState,
  RangeSetBuilder,
  StateEffect,
  StateField,
  type Extension,
  type Range,
} from "@codemirror/state";
import {
  Decoration,
  EditorView,
  WidgetType,
  drawSelection,
  dropCursor,
  keymap,
  placeholder,
  type DecorationSet,
} from "@codemirror/view";
import { escapeAtSymbols } from "./composer.ts";
import {
  chipDocToken,
  hasOnlyChipsAndWhitespace,
  normalizeInlineChipSpans,
  planInlineChipInsert,
  planInlineChipRemoval,
  planProgrammaticChipInsert,
  type InlineChipSpan,
  type InlineComposerSnapshot,
} from "./composer_inline_model.ts";
import { extractClipboardFiles } from "./attach_modal.ts";
import { el, isIMEComposing } from "./dom.ts";
import type { ComposerSlashChip, SlashTrigger } from "./slash_chips_model.ts";
import { createSlashIconSvg } from "./slash_icons.ts";

export interface ComposerEditorCallbacks {
  onChange: () => void;
  onSelectionChange: () => void;
  /** Return true when the key event was handled and should not reach CM6. */
  onKeyDown: (ev: KeyboardEvent) => boolean;
  onPasteFiles: (files: File[]) => void;
  onBlur: (ev: FocusEvent) => void;
  onGeometryChange?: () => void;
  getEscapeAtOnPaste: () => boolean;
}

export interface ComposerEditorOptions {
  placeholderText: string;
  readOnly?: boolean;
  callbacks: ComposerEditorCallbacks;
}

function readStyleNonce(): string {
  if (typeof document === "undefined") return "";
  const meta = document.querySelector('meta[name="sag-csp-nonce"]');
  return meta?.getAttribute("content") ?? "";
}

/**
 * Atomic inline pill widget rendered in place of a committed command or skill
 * token (`/${op}` or `@skill:${escapedName}`). CSP-clean: zero inline styles.
 */
class InlineChipWidget extends WidgetType {
  readonly chip: ComposerSlashChip;

  constructor(chip: ComposerSlashChip) {
    super();
    this.chip = chip;
  }

  override eq(other: WidgetType): boolean {
    if (!(other instanceof InlineChipWidget)) return false;
    return (
      other.chip.id === this.chip.id &&
      other.chip.kind === this.chip.kind &&
      other.chip.op === this.chip.op &&
      other.chip.label === this.chip.label &&
      other.chip.icon === this.chip.icon &&
      other.chip.modeTarget === this.chip.modeTarget &&
      Boolean(other.chip.isBang) === Boolean(this.chip.isBang)
    );
  }

  override toDOM(view: EditorView): HTMLElement {
    const removeBtn = el("button", {
      className: "sag-slash-chip-remove",
      text: "×",
      attrs: {
        type: "button",
        tabindex: "-1",
        "aria-label": `Remove ${this.chip.label}`,
        title: `Remove ${this.chip.label}`,
      },
    });
    removeBtn.addEventListener("mousedown", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
    });
    removeBtn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      if (view.state.readOnly) return;
      const docText = view.state.doc.toString();
      const spans = extractChipSpansFromState(view.state);
      const plan = planInlineChipRemoval(docText, spans, this.chip.id);
      if (!plan) return;
      view.dispatch({
        changes: plan.changes,
        selection: { anchor: plan.nextCursor },
        effects: setChipSpansEffect.of(plan.nextSpans),
        annotations: isolateHistory.of("full"),
      });
      view.focus();
    });

    const modeCls = this.chip.modeTarget ? ` is-mode-${this.chip.modeTarget}` : "";
    return el(
      "span",
      {
        className: `sag-slash-chip is-${this.chip.kind}${modeCls}`,
        attrs: {
          "data-chip-id": this.chip.id,
          "data-chip-kind": this.chip.kind,
        },
      },
      [
        createSlashIconSvg(this.chip.icon, "sag-slash-chip-icon"),
        el("span", { className: "sag-slash-chip-label", text: this.chip.label }),
        removeBtn,
      ],
    );
  }

  override ignoreEvent(ev: Event): boolean {
    const target = ev.target;
    return target instanceof Element && target.closest(".sag-slash-chip-remove") !== null;
  }
}

/**
 * Trailing contextual placeholder hint rendered when the composer holds chips
 * with no prose yet (since CM6's built-in placeholder hides on non-empty docs).
 */
class InlineHintWidget extends WidgetType {
  private readonly text: string;

  constructor(text: string) {
    super();
    this.text = text;
  }

  override eq(other: WidgetType): boolean {
    return other instanceof InlineHintWidget && other.text === this.text;
  }

  override toDOM(): HTMLElement {
    return el("span", {
      className: "sag-composer-inline-hint",
      text: this.text,
      attrs: { "aria-hidden": "true" },
    });
  }

  override ignoreEvent(): boolean {
    return false;
  }
}

function buildChipDecorationSet(
  docText: string,
  spans: readonly InlineChipSpan[],
): DecorationSet {
  const normalized = normalizeInlineChipSpans(docText, spans);
  if (normalized.length === 0) return Decoration.none;
  const builder = new RangeSetBuilder<Decoration>();
  for (const s of normalized) {
    builder.add(
      s.from,
      s.to,
      Decoration.replace({ widget: new InlineChipWidget(s.chip) }),
    );
  }
  return builder.finish();
}

function spansFromDecorationSet(deco: DecorationSet): InlineChipSpan[] {
  const out: InlineChipSpan[] = [];
  const iter = deco.iter();
  while (iter.value !== null) {
    const widget: unknown = iter.value.spec.widget;
    if (widget instanceof InlineChipWidget) {
      out.push({ from: iter.from, to: iter.to, chip: widget.chip });
    }
    iter.next();
  }
  return out;
}

function spansEqual(
  a: readonly InlineChipSpan[],
  b: readonly InlineChipSpan[],
): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const sa = a[i];
    const sb = b[i];
    if (!sa || !sb) return false;
    if (sa.from !== sb.from || sa.to !== sb.to || sa.chip.id !== sb.chip.id) {
      return false;
    }
  }
  return true;
}

/** Replaces the full set of committed chip spans (in post-change doc coords). */
export const setChipSpansEffect = StateEffect.define<readonly InlineChipSpan[]>({
  map(spans, change) {
    const mapped: InlineChipSpan[] = [];
    for (const s of spans) {
      const from = change.mapPos(s.from, 1);
      const to = change.mapPos(s.to, -1);
      if (to > from) {
        mapped.push({ from, to, chip: s.chip });
      }
    }
    return mapped;
  },
});

/** Adds specific chip spans into `chipField` (used by undo/redo inversion). */
export const addChipSpansEffect = StateEffect.define<readonly InlineChipSpan[]>({
  map(spans, change) {
    const mapped: InlineChipSpan[] = [];
    for (const s of spans) {
      const from = change.mapPos(s.from, 1);
      const to = change.mapPos(s.to, -1);
      if (to > from) {
        mapped.push({ from, to, chip: s.chip });
      }
    }
    return mapped;
  },
});

/** Removes chip spans by chip id (used by undo/redo inversion). */
export const removeChipIdsEffect = StateEffect.define<readonly string[]>();

/** Updates the contextual hint shown when only chips + whitespace are present. */
const setInlineHintEffect = StateEffect.define<string>();

/**
 * Tracks all committed inline chip `Decoration.replace` ranges inside the
 * composer document, validating each surviving span against its backing token
 * on every transaction so partial edits never leave corrupt widgets behind.
 */
export const chipField = StateField.define<DecorationSet>({
  create() {
    return Decoration.none;
  },
  update(deco, tr) {
    const docText = tr.state.doc.toString();
    let explicitSpans: readonly InlineChipSpan[] | null = null;
    const added: InlineChipSpan[] = [];
    const removedIds = new Set<string>();

    for (const eff of tr.effects) {
      if (eff.is(setChipSpansEffect)) {
        explicitSpans = eff.value;
      } else if (eff.is(addChipSpansEffect)) {
        added.push(...eff.value);
      } else if (eff.is(removeChipIdsEffect)) {
        for (const id of eff.value) removedIds.add(id);
      }
    }

    if (explicitSpans !== null) {
      return buildChipDecorationSet(docText, explicitSpans);
    }

    if (!tr.docChanged && added.length === 0 && removedIds.size === 0) {
      return deco;
    }

    const mappedDeco = tr.docChanged ? deco.map(tr.changes) : deco;
    const surviving: InlineChipSpan[] = [];
    for (const s of spansFromDecorationSet(mappedDeco)) {
      if (removedIds.has(s.chip.id)) continue;
      if (s.to > s.from && docText.slice(s.from, s.to) === chipDocToken(s.chip)) {
        surviving.push(s);
      }
    }
    if (added.length > 0) {
      surviving.push(...added);
    }
    return buildChipDecorationSet(docText, surviving);
  },
  provide(field) {
    return [
      EditorView.decorations.from(field),
      EditorView.atomicRanges.of((view) => view.state.field(field)),
    ];
  },
});

/**
 * Pairs `chipField` with CodeMirror's `history()` so pressing Undo after
 * deleting a chip restores the styled atomic widget (and Redo removes it),
 * and Undo after inserting a chip removes the widget cleanly.
 */
const chipHistoryInversion = invertedEffects.of((tr) => {
  const prevSpans = spansFromDecorationSet(tr.startState.field(chipField));
  const nextSpans = spansFromDecorationSet(tr.state.field(chipField));

  // Fast path: when no chips existed before or after, nothing to invert.
  if (prevSpans.length === 0 && nextSpans.length === 0) {
    return [];
  }

  // Determine whether any chip was added or removed by comparing prevSpans
  // mapped through tr.changes against nextSpans.
  const mappedPrev: InlineChipSpan[] = [];
  for (const s of prevSpans) {
    const from = tr.changes.mapPos(s.from, 1);
    const to = tr.changes.mapPos(s.to, -1);
    if (to > from && tr.state.doc.sliceString(from, to) === chipDocToken(s.chip)) {
      mappedPrev.push({ from, to, chip: s.chip });
    }
  }
  if (mappedPrev.length === prevSpans.length && spansEqual(mappedPrev, nextSpans)) {
    return [];
  }

  // Compute exact diff in startState coordinates (the post-change coordinates
  // of the undo transaction): chips missing from nextSpans must be re-added
  // when undone; chips newly added in nextSpans must be removed when undone.
  const nextIds = new Set(nextSpans.map((s) => s.chip.id));
  const prevIds = new Set(prevSpans.map((s) => s.chip.id));
  const removedByTr = prevSpans.filter((s) => !nextIds.has(s.chip.id));
  const addedByTr = nextSpans.filter((s) => !prevIds.has(s.chip.id));

  const out: StateEffect<unknown>[] = [];
  if (addedByTr.length > 0) {
    out.push(removeChipIdsEffect.of(addedByTr.map((s) => s.chip.id)));
  }
  if (removedByTr.length > 0) {
    out.push(addChipSpansEffect.of(removedByTr));
  }
  // Fallback for same-id repositioned spans (e.g. setChipSpansEffect swap).
  if (out.length === 0) {
    out.push(setChipSpansEffect.of(prevSpans));
  }
  return out;
});

const inlineHintTextField = StateField.define<string>({
  create() {
    return "";
  },
  update(val, tr) {
    for (const eff of tr.effects) {
      if (eff.is(setInlineHintEffect)) return eff.value;
    }
    return val;
  },
});

const inlineHintDecorations = EditorView.decorations.compute(
  [chipField, inlineHintTextField],
  (state) => {
    const hint = state.field(inlineHintTextField);
    if (!hint) return Decoration.none;
    const spans = extractChipSpansFromState(state);
    if (!hasOnlyChipsAndWhitespace(state.doc.toString(), spans)) {
      return Decoration.none;
    }
    const widget: Range<Decoration> = Decoration.widget({
      widget: new InlineHintWidget(hint),
      side: 1,
    }).range(state.doc.length);
    return Decoration.set([widget]);
  },
);

/** Reads all currently committed inline chip spans from a CodeMirror state. */
export function extractChipSpansFromState(state: EditorState): InlineChipSpan[] {
  const deco = state.field(chipField, false);
  if (!deco) return [];
  return spansFromDecorationSet(deco);
}

/**
 * Pure CodeMirror state extensions for the inline chip model + undo/redo
 * inversion. Exported so headless `EditorState.create` tests can exercise
 * chip mapping and history inversion without a browser DOM.
 */
export function createComposerChipExtensions(): Extension[] {
  return [chipField, chipHistoryInversion, history()];
}

/** Curated prose keymap: OS text navigation & history, no Enter auto-indent. */
const COMPOSER_PROSE_KEYMAP = [
  ...historyKeymap,
  { key: "Shift-Enter", run: insertNewline },
  ...standardKeymap.filter((b) => b.key !== "Enter"),
];

/**
 * Thin CodeMirror 6 wrapper powering the Desktop chat composer with atomic
 * inline slash command and skill chips.
 */
export class ComposerEditor {
  readonly dom: HTMLElement;
  private readonly view: EditorView;
  private readonly placeholderCompartment = new Compartment();
  private readonly readOnlyCompartment = new Compartment();
  private readonly callbacks: ComposerEditorCallbacks;
  private currentPlaceholder: string;
  private currentReadOnly: boolean;

  constructor(options: ComposerEditorOptions) {
    this.callbacks = options.callbacks;
    this.currentPlaceholder = options.placeholderText;
    this.currentReadOnly = Boolean(options.readOnly);

    const state = this.buildState("", []);
    this.view = new EditorView({ state });
    this.dom = this.view.dom;
    this.dom.classList.add("sag-composer-editor");
  }

  private buildState(
    docText: string,
    spans: readonly InlineChipSpan[],
  ): EditorState {
    const nonce = readStyleNonce();
    const normalizedSpans = normalizeInlineChipSpans(docText, spans);
    const baseState = EditorState.create({
      doc: docText,
      extensions: [
        ...createComposerChipExtensions(),
        inlineHintTextField,
        inlineHintDecorations,
        EditorView.lineWrapping,
        drawSelection(),
        dropCursor(),
        keymap.of(COMPOSER_PROSE_KEYMAP),
        ...(nonce ? [EditorView.cspNonce.of(nonce)] : []),
        this.placeholderCompartment.of(placeholder(this.currentPlaceholder)),
        this.readOnlyCompartment.of([
          EditorState.readOnly.of(this.currentReadOnly),
          EditorView.editable.of(!this.currentReadOnly),
        ]),
        EditorView.contentAttributes.of({
          id: "composer-input",
          role: "textbox",
          "aria-multiline": "true",
          "aria-labelledby": "composer-input-label",
        }),
        EditorView.domEventHandlers({
          keydown: (ev, view) => {
            if (isIMEComposing(ev) || view.composing) {
              return false;
            }
            const handled = this.callbacks.onKeyDown(ev);
            if (handled) {
              ev.preventDefault();
            }
            return handled;
          },
          paste: (ev, view) => {
            if (view.state.readOnly) {
              ev.preventDefault();
              return true;
            }
            const pastedFiles = extractClipboardFiles(ev.clipboardData);
            if (pastedFiles.length > 0) {
              ev.preventDefault();
              this.callbacks.onPasteFiles(pastedFiles);
              return true;
            }
            const text = ev.clipboardData?.getData("text/plain") ?? "";
            if (this.callbacks.getEscapeAtOnPaste() && text.includes("@")) {
              ev.preventDefault();
              const escaped = escapeAtSymbols(text);
              view.dispatch(view.state.replaceSelection(escaped));
              return true;
            }
            return false;
          },
          blur: (ev) => {
            this.callbacks.onBlur(ev);
            return false;
          },
        }),
        EditorView.updateListener.of((update) => {
          const prevChips = spansFromDecorationSet(update.startState.field(chipField));
          const nextChips = spansFromDecorationSet(update.state.field(chipField));
          const chipsChanged = !spansEqual(prevChips, nextChips);
          if (update.docChanged || chipsChanged) {
            this.callbacks.onChange();
          } else if (update.selectionSet) {
            this.callbacks.onSelectionChange();
          }
          if (update.geometryChanged) {
            this.callbacks.onGeometryChange?.();
          }
        }),
      ],
    });

    const initEffects: StateEffect<unknown>[] = [
      setInlineHintEffect.of(this.currentPlaceholder),
    ];
    if (normalizedSpans.length > 0) {
      initEffects.push(setChipSpansEffect.of(normalizedSpans));
    }
    return baseState.update({ effects: initEffects }).state;
  }

  /** Returns the raw backing document text (including chip backing tokens). */
  getValue(): string {
    return this.view.state.doc.toString();
  }

  /** Returns all currently committed inline chip spans sorted by offset. */
  getSpans(): InlineChipSpan[] {
    return extractChipSpansFromState(this.view.state);
  }

  /** Returns all currently committed chips in document order. */
  getChips(): ComposerSlashChip[] {
    return this.getSpans().map((s) => s.chip);
  }

  /** Returns a serializable snapshot of the current text and inline chips. */
  getSnapshot(): InlineComposerSnapshot {
    return {
      text: this.getValue(),
      spans: this.getSpans(),
    };
  }

  /** Returns the current primary selection `[from, to]`. */
  getSelection(): { from: number; to: number } {
    const main = this.view.state.selection.main;
    return { from: main.from, to: main.to };
  }

  /** Sets the primary selection/caret range, clamped to document bounds. */
  setSelection(from: number, to = from): void {
    const len = this.view.state.doc.length;
    const clampedFrom = Math.max(0, Math.min(from, len));
    const clampedTo = Math.max(0, Math.min(to, len));
    this.view.dispatch({
      selection: EditorSelection.range(clampedFrom, clampedTo),
      scrollIntoView: true,
    });
  }

  /**
   * Replaces the full editor state (used on session switch and draft restore)
   * so undo history never bleeds across conversations.
   */
  setSnapshot(
    text: string,
    spans: readonly InlineChipSpan[],
    opts?: { cursor?: number },
  ): void {
    let nextState = this.buildState(text, spans);
    if (opts?.cursor !== undefined) {
      const pos = Math.max(0, Math.min(opts.cursor, nextState.doc.length));
      nextState = nextState.update({
        selection: { anchor: pos },
      }).state;
    }
    this.view.setState(nextState);
  }

  /**
   * Replaces document contents with plain text (clearing chips). When
   * `resetHistory` is true, creates a fresh state with empty undo stack.
   */
  setValue(
    text: string,
    opts?: { cursor?: number; resetHistory?: boolean; notify?: boolean },
  ): void {
    const pos =
      opts?.cursor !== undefined
        ? Math.max(0, Math.min(opts.cursor, text.length))
        : text.length;
    if (opts?.resetHistory) {
      this.setSnapshot(text, [], { cursor: pos });
      if (opts.notify) {
        this.callbacks.onChange();
      }
      return;
    }
    this.view.dispatch({
      changes: { from: 0, to: this.view.state.doc.length, insert: text },
      selection: { anchor: pos },
      effects: setChipSpansEffect.of([]),
      scrollIntoView: true,
    });
  }

  /** Clears document text and chips cleanly. */
  clear(opts?: { resetHistory?: boolean }): void {
    if (opts?.resetHistory) {
      this.setSnapshot("", [], { cursor: 0 });
      return;
    }
    if (this.view.state.doc.length === 0 && this.getSpans().length === 0) return;
    this.view.dispatch({
      changes: { from: 0, to: this.view.state.doc.length, insert: "" },
      selection: { anchor: 0 },
      effects: setChipSpansEffect.of([]),
      annotations: isolateHistory.of("full"),
    });
  }

  /** Replaces `[from, to)` with plain text and places caret at `nextCaret`. */
  replaceRange(from: number, to: number, insert: string, nextCaret?: number): void {
    const len = this.view.state.doc.length;
    const clampedFrom = Math.max(0, Math.min(from, len));
    const clampedTo = Math.max(clampedFrom, Math.min(to, len));
    const anchor =
      nextCaret !== undefined
        ? Math.max(0, Math.min(nextCaret, len - (clampedTo - clampedFrom) + insert.length))
        : clampedFrom + insert.length;
    this.view.dispatch({
      changes: { from: clampedFrom, to: clampedTo, insert },
      selection: { anchor },
      scrollIntoView: true,
    });
  }

  /**
   * Atomically replaces `[trigger.start, trigger.end)` with an inline chip
   * widget (enforcing 3-slot compatibility and isolated undo history).
   */
  insertChipAt(
    trigger: Pick<SlashTrigger, "start" | "end">,
    chip: ComposerSlashChip,
  ): void {
    const docText = this.getValue();
    const spans = this.getSpans();
    const plan = planInlineChipInsert(docText, spans, trigger, chip);
    this.view.dispatch({
      changes: plan.changes,
      selection: { anchor: plan.nextCursor },
      effects: setChipSpansEffect.of(plan.nextSpans),
      annotations: isolateHistory.of("full"),
      scrollIntoView: true,
    });
  }

  /** Programmatically inserts a chip at offset 0 (e.g. "Ask /btw" button). */
  insertChipProgrammatically(chip: ComposerSlashChip): void {
    const docText = this.getValue();
    const spans = this.getSpans();
    const plan = planProgrammaticChipInsert(docText, spans, chip);
    if (plan.changes.length === 0) return;
    this.view.dispatch({
      changes: plan.changes,
      selection: { anchor: plan.nextCursor },
      effects: setChipSpansEffect.of(plan.nextSpans),
      annotations: isolateHistory.of("full"),
      scrollIntoView: true,
    });
  }

  /** Removes a single chip by id atomically (preserving undo support). */
  removeChipById(chipId: string): boolean {
    const docText = this.getValue();
    const spans = this.getSpans();
    const plan = planInlineChipRemoval(docText, spans, chipId);
    if (!plan) return false;
    this.view.dispatch({
      changes: plan.changes,
      selection: { anchor: plan.nextCursor },
      effects: setChipSpansEffect.of(plan.nextSpans),
      annotations: isolateHistory.of("full"),
      scrollIntoView: true,
    });
    return true;
  }

  /**
   * Checks whether moving the caret vertically in `direction` (`up` or `down`)
   * is already at the first/last visual line, and if so snaps cleanly to the
   * document boundary (offset 0 or doc.length) on Windows/Linux WebViews.
   */
  snapToVerticalBoundaryIfAtEdge(direction: "up" | "down"): boolean {
    const main = this.view.state.selection.main;
    if (!main.empty) return false;
    const moved = this.view.moveVertically(main, direction === "down");
    if (moved.head !== main.head) return false;
    const target = direction === "up" ? 0 : this.view.state.doc.length;
    if (main.head === target) return false;
    this.setSelection(target, target);
    return true;
  }

  /** Updates both empty-doc placeholder and chip-only trailing hint text. */
  setPlaceholder(text: string): void {
    if (text === this.currentPlaceholder) return;
    this.currentPlaceholder = text;
    this.view.dispatch({
      effects: [
        this.placeholderCompartment.reconfigure(placeholder(text)),
        setInlineHintEffect.of(text),
      ],
    });
  }

  /** Toggles read-only mode (e.g. while Team Lead is busy on a leased chat). */
  setReadOnly(locked: boolean): void {
    if (locked === this.currentReadOnly) return;
    this.currentReadOnly = locked;
    this.view.dispatch({
      effects: this.readOnlyCompartment.reconfigure([
        EditorState.readOnly.of(locked),
        EditorView.editable.of(!locked),
      ]),
    });
  }

  isReadOnly(): boolean {
    return this.currentReadOnly;
  }

  focus(opts?: { preventScroll?: boolean }): void {
    if (opts?.preventScroll) {
      this.view.contentDOM.focus({ preventScroll: true });
      return;
    }
    this.view.focus();
  }

  hasFocus(): boolean {
    return this.view.hasFocus;
  }

  undo(): boolean {
    return undo(this.view);
  }

  redo(): boolean {
    return redo(this.view);
  }

  destroy(): void {
    this.view.destroy();
  }
}
