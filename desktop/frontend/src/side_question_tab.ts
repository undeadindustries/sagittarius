// Dedicated Right Panel tab controller for Desktop Side Questions (/btw).
// Supports both draft state (before first prompt send) and live daemon-backed
// forked sessions, streaming tool steps and answers without interfering with
// the main conversation turn.

import {
  composerHeightPx,
  escapeAtSymbols,
  forceStopAvailable,
} from "./composer.ts";
import { confirmAction } from "./confirm.ts";
import {
  bindImmediatePress,
  btn,
  clearNode,
  el,
  isIMEComposing,
  setTextIfChanged,
} from "./dom.ts";
import {
  brailleSpinnerFrame,
  formatToolDisplay,
  spinnerColorHex,
} from "./format.ts";
import { buildInteractionCardDom } from "./interaction_card.ts";
import { patchMarkdownInto, renderMarkdownInto } from "./markdown.ts";
import { btwTabId } from "./panel_tabs.ts";
import type { PanelBodyTab } from "./right_panel.ts";
import {
  DEFAULT_SIDE_QUESTION_TITLE,
  formatQuotedSelectionForBtw,
  formatWorkedForSummary,
  groupSideQuestionTurns,
  type SideQuestionTurnGroup,
} from "./side_question_model.ts";
import type { SessionViewState } from "./state.ts";
import { TranscriptReconciler, type TranscriptEntry } from "./transcript.ts";

const SVG_NS = "http://www.w3.org/2000/svg";
const SPINNER_INTERVAL_MS = 80;
const MAX_TITLE_LENGTH = 80;
const NEAR_BOTTOM_THRESHOLD_PX = 48;

/** Read-only state snapshot supplied by WorkspaceController for a SideQuestionTab. */
export interface SideQuestionTabSnapshot {
  /** Forked daemon session ID, or "" while in draft state before first send. */
  sessionId: string;
  title: string;
  branchedDuringTurn: boolean;
  branchedFromPreview: string;
  originItemId?: string | undefined;
  quotedSnippet?: string | undefined;
  sessionView: SessionViewState | null;
  running: boolean;
  stopping: boolean;
  startedAtMs: number;
  cancelRequestedAtMs?: number | undefined;
  escapeAtOnPaste?: boolean | undefined;
  greyscaleSpinner?: boolean | undefined;
}

/** Callbacks wiring SideQuestionTab actions into WorkspaceController. */
export interface SideQuestionTabOptions {
  /** Explicit tab key (without or with "btw:" prefix). Defaults to sessionId or "draft". */
  key?: string | undefined;
  getState: () => SideQuestionTabSnapshot;
  onSend: (text: string) => Promise<boolean>;
  onStop: (force: boolean) => Promise<void>;
  onRename: (newTitle: string) => Promise<void>;
  onPromote: () => Promise<void>;
  onDelete: () => Promise<void>;
  onRespondInteraction: (
    interactionId: string,
    decision: string,
    answer?: string,
  ) => Promise<void>;
  onScrollToOrigin?: ((itemId: string) => void) | undefined;
  onCopyText: (text: string) => Promise<void>;
  onClearQuote?: (() => void) | undefined;
}

function createPencilIcon(): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "13");
  svg.setAttribute("height", "13");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.35");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  const p = document.createElementNS(SVG_NS, "path");
  p.setAttribute("d", "M11.2 2.4a1.4 1.4 0 0 1 2 2L5.5 12.1 2.5 13l.9-3 7.8-7.6Z");
  svg.appendChild(p);
  return svg;
}

function toolStatusGlyph(state: "running" | "done" | "error"): string {
  switch (state) {
    case "done":
      return "✓";
    case "error":
      return "✗";
    case "running":
      return "⋯";
  }
}

/**
 * Stops `Escape` keydown events inside a docked Side Question tab from bubbling
 * to the main workspace handler (which cancels the active main turn) unless a
 * modal `<dialog open>` is currently open.
 */
export function handleSideQuestionRootKeydown(
  ev: Pick<KeyboardEvent, "key" | "preventDefault" | "stopPropagation"> &
    Partial<Pick<KeyboardEvent, "isComposing" | "keyCode">>,
  hasOpenDialog: boolean,
): boolean {
  if (isIMEComposing({ isComposing: Boolean(ev.isComposing), keyCode: ev.keyCode ?? 0 })) {
    return false;
  }
  if (ev.key === "Escape" && !hasOpenDialog) {
    ev.preventDefault();
    ev.stopPropagation();
    return true;
  }
  return false;
}

/**
 * Right-panel tab controller for an isolated Side Question (/btw) thread.
 * Calling `dispose()` detaches only DOM and timers; it never cancels or deletes
 * the underlying forked session.
 */
export class SideQuestionTab implements PanelBodyTab {
  public id: string;
  public title: string;

  private readonly opts: SideQuestionTabOptions;

  private rootEl: HTMLElement | null = null;
  private titleWrapEl: HTMLDivElement | null = null;
  private titleSpanEl: HTMLSpanElement | null = null;
  private renameBtnEl: HTMLButtonElement | null = null;
  private titleInputEl: HTMLInputElement | null = null;
  private stopBtnEl: HTMLButtonElement | null = null;
  private promoteBtnEl: HTMLButtonElement | null = null;
  private deleteBtnEl: HTMLButtonElement | null = null;
  private originEl: HTMLDivElement | null = null;
  private scrollEl: HTMLDivElement | null = null;
  private threadEl: HTMLDivElement | null = null;
  private interactionsEl: HTMLDivElement | null = null;
  private quoteWrapEl: HTMLDivElement | null = null;
  private composerInputEl: HTMLTextAreaElement | null = null;
  private sendBtnEl: HTMLButtonElement | null = null;

  private reconciler: TranscriptReconciler<HTMLElement> | null = null;
  private interactionReconciler: TranscriptReconciler<HTMLElement> | null = null;

  private mounted = false;
  private active = true;
  private editingTitle = false;
  private sending = false;
  private promoting = false;
  private syncingDetails = false;
  private spinnerTimerId: number | null = null;
  private localCancelRequestedAtMs = 0;
  private lastOriginKey: string | null = null;
  private lastQuoteKey: string | null = null;

  /** Tracks explicit user expand/collapse toggles on `<details class="sag-btw-steps">`. */
  private readonly manualStepsOpen = new Map<string, boolean>();
  /** Frozen elapsed duration (ms) captured when a running turn completes. */
  private readonly turnElapsedMs = new Map<string, number>();
  /** Latest assistant markdown per turn group so in-place patched Copy buttons copy current text. */
  private readonly latestAssistantText = new Map<string, string>();
  /** Live references to the currently running turn's spinner & summary elements. */
  private liveSpinnerEl: HTMLSpanElement | null = null;
  private liveSummaryTextEl: HTMLSpanElement | null = null;
  private liveSummaryToolNames: string[] = [];
  private activeRunningGroupId = "";

  constructor(opts: SideQuestionTabOptions) {
    this.opts = opts;
    const snap = opts.getState();
    const rawKey = opts.key || snap.sessionId || "draft";
    this.id = btwTabId(rawKey);
    this.title = snap.title.trim() || DEFAULT_SIDE_QUESTION_TITLE;
  }

  public render(container: HTMLElement): void {
    clearNode(container);
    this.mounted = true;
    this.active = true;
    this.lastOriginKey = null;
    this.lastQuoteKey = null;

    this.titleSpanEl = el("span", {
      className: "sag-btw-title",
      text: this.title,
      title: "Double-click to rename",
    });
    this.titleSpanEl.addEventListener("dblclick", () => {
      this.enterRenameMode();
    });

    this.renameBtnEl = el(
      "button",
      {
        className: "btn btn-sm btn-link sag-btw-rename-btn",
        title: "Rename side question",
        attrs: { type: "button", "aria-label": "Rename side question" },
      },
      [createPencilIcon()],
    );
    this.renameBtnEl.addEventListener("click", () => {
      this.enterRenameMode();
    });

    this.titleInputEl = el("input", {
      className: "form-control form-control-sm sag-btw-title-input",
      attrs: {
        type: "text",
        maxlength: String(MAX_TITLE_LENGTH),
        "aria-label": "Side question title",
        hidden: "",
      },
    });
    this.titleInputEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      if (isIMEComposing(ev)) return;
      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        this.exitRenameMode();
      } else if (ev.key === "Enter") {
        ev.preventDefault();
        ev.stopPropagation();
        void this.commitRename();
      }
    });
    this.titleInputEl.addEventListener("blur", () => {
      if (this.editingTitle) {
        void this.commitRename();
      }
    });

    this.titleWrapEl = el("div", { className: "sag-btw-title-wrap" }, [
      this.titleSpanEl,
      this.renameBtnEl,
      this.titleInputEl,
    ]);

    this.stopBtnEl = el("button", {
      className: "btn btn-sm btn-outline-warning sag-btw-stop-btn",
      text: "Stop",
      attrs: { type: "button" },
    });
    bindImmediatePress(this.stopBtnEl, () => {
      const snap = this.opts.getState();
      const cancelAt = snap.cancelRequestedAtMs || this.localCancelRequestedAtMs;
      const force = snap.stopping && forceStopAvailable(cancelAt, Date.now());
      if (!snap.stopping) {
        this.localCancelRequestedAtMs = Date.now();
      }
      void this.opts.onStop(force);
      this.syncStopButton(this.opts.getState(), Date.now());
    });
    this.stopBtnEl.hidden = true;

    this.promoteBtnEl = btn(
      "Continue as New Conversation",
      "btn btn-sm btn-outline-light sag-btw-promote-btn",
      () => {
        void this.handlePromoteClick();
      },
    );
    this.promoteBtnEl.hidden = true;

    this.deleteBtnEl = btn(
      "Delete",
      "btn btn-sm btn-outline-danger sag-btw-delete-btn",
      () => {
        void this.handleDeleteClick();
      },
    );
    this.deleteBtnEl.hidden = true;

    const headerEl = el("header", { className: "sag-btw-header" }, [
      this.titleWrapEl,
      el("div", { className: "sag-btw-header-actions" }, [
        this.stopBtnEl,
        this.promoteBtnEl,
        this.deleteBtnEl,
      ]),
    ]);

    this.originEl = el("div", {
      className: "sag-btw-origin",
      attrs: { hidden: "" },
    });

    this.threadEl = el("div", {
      className: "sag-btw-thread",
      attrs: { role: "log", "aria-live": "polite" },
    });
    this.interactionsEl = el("div", { className: "sag-btw-interactions" });
    this.scrollEl = el("div", { className: "sag-btw-scroll" }, [
      this.threadEl,
      this.interactionsEl,
    ]);

    this.reconciler = new TranscriptReconciler<HTMLElement>(this.threadEl, () => {
      if (this.threadEl) clearNode(this.threadEl);
    });
    this.interactionReconciler = new TranscriptReconciler<HTMLElement>(
      this.interactionsEl,
      () => {
        if (this.interactionsEl) clearNode(this.interactionsEl);
      },
    );

    this.quoteWrapEl = el("div", {
      className: "sag-btw-quote-wrap",
      attrs: { hidden: "" },
    });

    this.composerInputEl = el("textarea", {
      className: "form-control form-control-sm sag-btw-input",
      attrs: {
        rows: "2",
        placeholder: "Ask a side question...",
        "aria-label": "Side question prompt",
      },
    });
    this.composerInputEl.addEventListener("input", () => {
      this.resizeComposer();
      this.syncSendButton(this.opts.getState());
    });
    this.composerInputEl.addEventListener("paste", (ev: ClipboardEvent) => {
      if (!this.opts.getState().escapeAtOnPaste) return;
      const raw = ev.clipboardData?.getData("text/plain") ?? "";
      if (!raw.includes("@")) return;
      const escaped = escapeAtSymbols(raw);
      if (escaped === raw) return;
      ev.preventDefault();
      this.insertTextAtSelection(escaped);
    });
    this.composerInputEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      if (isIMEComposing(ev)) return;
      if (handleSideQuestionRootKeydown(ev, Boolean(document.querySelector("dialog[open]")))) {
        return;
      }
      if (ev.key === "Enter" && !ev.shiftKey) {
        ev.preventDefault();
        ev.stopPropagation();
        void this.submitComposer();
      }
    });

    this.sendBtnEl = btn(
      "Send",
      "btn btn-sm btn-primary sag-btw-send-btn",
      () => {
        void this.submitComposer();
      },
    );

    const composerRow = el("div", { className: "sag-btw-composer-row" }, [
      this.composerInputEl,
      this.sendBtnEl,
    ]);

    const footerEl = el("footer", { className: "sag-btw-footer" }, [
      this.quoteWrapEl,
      composerRow,
    ]);

    const rootEl = el("section", {
      className: "sag-btw-tab",
      attrs: { "aria-label": "Side Question" },
    }, [headerEl, this.originEl, this.scrollEl, footerEl]);
    rootEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      handleSideQuestionRootKeydown(ev, Boolean(document.querySelector("dialog[open]")));
    });
    this.rootEl = rootEl;

    container.appendChild(rootEl);
    this.refresh();
  }

  public refresh(): void {
    if (!this.mounted) return;
    const snap = this.opts.getState();
    const now = Date.now();

    const nextTitle = snap.title.trim() || DEFAULT_SIDE_QUESTION_TITLE;
    this.title = nextTitle;
    if (this.titleSpanEl && !this.editingTitle) {
      setTextIfChanged(this.titleSpanEl, nextTitle);
    }

    if (!snap.running && !snap.stopping) {
      this.localCancelRequestedAtMs = 0;
    }

    this.syncHeaderButtons(snap, now);
    this.syncOriginBanner(snap);
    this.syncQuotePill(snap);
    this.syncComposerPlaceholder(snap);
    this.syncSendButton(snap);
    this.reconcileThread(snap, now);
    this.reconcileInteractions(snap, now);
    this.syncSpinnerTimer(snap.running);
  }

  public focusComposer(): void {
    this.composerInputEl?.focus({ preventScroll: true });
  }

  public onActivate(): void {
    this.active = true;
    this.refresh();
  }

  public onDeactivate(): void {
    this.active = false;
    this.stopSpinnerTimer();
  }

  /**
   * Detaches DOM references and timers only. Never cancels or deletes the
   * underlying forked Side Question session.
   */
  public dispose(): void {
    this.stopSpinnerTimer();
    this.mounted = false;
    this.active = false;
    this.editingTitle = false;
    this.promoting = false;
    this.lastOriginKey = null;
    this.lastQuoteKey = null;
    this.latestAssistantText.clear();
    this.liveSpinnerEl = null;
    this.liveSummaryTextEl = null;
    this.liveSummaryToolNames = [];
    this.reconciler?.reset();
    this.interactionReconciler?.reset();
    this.reconciler = null;
    this.interactionReconciler = null;
    this.rootEl?.remove();
    this.rootEl = null;
    this.titleWrapEl = null;
    this.titleSpanEl = null;
    this.renameBtnEl = null;
    this.titleInputEl = null;
    this.stopBtnEl = null;
    this.promoteBtnEl = null;
    this.deleteBtnEl = null;
    this.originEl = null;
    this.scrollEl = null;
    this.threadEl = null;
    this.interactionsEl = null;
    this.quoteWrapEl = null;
    this.composerInputEl = null;
    this.sendBtnEl = null;
  }

  private enterRenameMode(): void {
    if (!this.titleInputEl || !this.titleSpanEl || !this.renameBtnEl) return;
    const snap = this.opts.getState();
    if (!snap.sessionId) return;
    this.editingTitle = true;
    this.titleSpanEl.hidden = true;
    this.renameBtnEl.hidden = true;
    this.titleInputEl.hidden = false;
    this.titleInputEl.value = this.title;
    this.titleInputEl.focus();
    this.titleInputEl.select();
  }

  private exitRenameMode(): void {
    this.editingTitle = false;
    if (this.titleInputEl) this.titleInputEl.hidden = true;
    if (this.titleSpanEl) {
      this.titleSpanEl.textContent = this.title;
      this.titleSpanEl.hidden = false;
    }
    if (this.renameBtnEl) {
      this.renameBtnEl.hidden = !this.opts.getState().sessionId;
    }
  }

  private async commitRename(): Promise<void> {
    if (!this.editingTitle || !this.titleInputEl) return;
    const next = this.titleInputEl.value.trim();
    const prev = this.title;
    this.exitRenameMode();
    if (!next || next === prev) return;
    this.title = next;
    if (this.titleSpanEl) {
      this.titleSpanEl.textContent = next;
    }
    await this.opts.onRename(next);
  }

  private async handlePromoteClick(): Promise<void> {
    if (this.promoting) return;
    this.promoting = true;
    if (this.promoteBtnEl) {
      this.promoteBtnEl.disabled = true;
    }
    try {
      await this.opts.onPromote();
    } finally {
      this.promoting = false;
      if (this.promoteBtnEl) {
        this.promoteBtnEl.disabled = false;
      }
    }
  }

  private async handleDeleteClick(): Promise<void> {
    const ok = await confirmAction({
      title: "Delete Side Question",
      body: "Delete this side question and its history? This cannot be undone.",
      confirmLabel: "Delete",
      danger: true,
    });
    if (!ok) return;
    await this.opts.onDelete();
  }

  private async submitComposer(): Promise<void> {
    if (!this.composerInputEl || this.sending) return;
    const snap = this.opts.getState();
    if (snap.running) return;
    const text = this.composerInputEl.value.trim();
    if (!text) return;

    this.sending = true;
    this.composerInputEl.value = "";
    this.resizeComposer();
    this.syncSendButton(snap);
    let sent = false;
    try {
      sent = await this.opts.onSend(text);
    } catch {
      sent = false;
    } finally {
      this.sending = false;
      if (!sent && this.composerInputEl) {
        const current = this.composerInputEl.value;
        this.composerInputEl.value = current.trim() ? `${text}\n\n${current}` : text;
        this.resizeComposer();
      }
      if (this.mounted) {
        this.refresh();
      }
    }
  }

  private insertTextAtSelection(text: string): void {
    const input = this.composerInputEl;
    if (!input) return;
    const start = input.selectionStart ?? input.value.length;
    const end = input.selectionEnd ?? input.value.length;
    input.value = input.value.slice(0, start) + text + input.value.slice(end);
    const nextPos = start + text.length;
    input.setSelectionRange(nextPos, nextPos);
    this.resizeComposer();
    this.syncSendButton(this.opts.getState());
  }

  private resizeComposer(): void {
    const input = this.composerInputEl;
    if (!input) return;
    const wrap = input.parentElement;
    const prevWrapH = wrap ? wrap.offsetHeight : 0;
    const scroll = this.scrollEl;
    const pinnedBottom =
      scroll !== null &&
      scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < 90;
    if (wrap && prevWrapH > 0) {
      wrap.style.minHeight = `${prevWrapH}px`;
    }
    try {
      input.style.height = "auto";
      const computed = window.getComputedStyle(input);
      const lineHeight = Number.parseFloat(computed.lineHeight) || 20;
      const padTop = Number.parseFloat(computed.paddingTop) || 0;
      const padBottom = Number.parseFloat(computed.paddingBottom) || 0;
      const h = composerHeightPx(input.scrollHeight, lineHeight, padTop + padBottom);
      input.style.height = `${h}px`;
    } finally {
      if (wrap && prevWrapH > 0) {
        wrap.style.minHeight = "";
      }
    }
    if (pinnedBottom && this.scrollEl) {
      this.scrollEl.scrollTop = this.scrollEl.scrollHeight;
    }
  }

  private syncHeaderButtons(snap: SideQuestionTabSnapshot, nowMs: number): void {
    const hasSession = snap.sessionId.length > 0;
    if (this.renameBtnEl && !this.editingTitle) {
      this.renameBtnEl.hidden = !hasSession;
    }
    this.syncStopButton(snap, nowMs);
    if (this.promoteBtnEl) {
      this.promoteBtnEl.hidden = !hasSession || snap.running;
      this.promoteBtnEl.disabled = this.promoting;
    }
    if (this.deleteBtnEl) {
      this.deleteBtnEl.hidden = !hasSession;
    }
  }

  private syncStopButton(snap: SideQuestionTabSnapshot, nowMs: number): void {
    if (!this.stopBtnEl) return;
    if (!snap.running) {
      if (!this.stopBtnEl.hidden) this.stopBtnEl.hidden = true;
      if (this.stopBtnEl.disabled) this.stopBtnEl.disabled = false;
      setTextIfChanged(this.stopBtnEl, "Stop");
      const nextCls = "btn btn-sm btn-outline-warning sag-btw-stop-btn";
      if (this.stopBtnEl.className !== nextCls) this.stopBtnEl.className = nextCls;
      return;
    }
    if (this.stopBtnEl.hidden) this.stopBtnEl.hidden = false;
    const cancelAt = snap.cancelRequestedAtMs || this.localCancelRequestedAtMs;
    let nextText = "Stop";
    let nextDisabled = false;
    let nextClass = "btn btn-sm btn-outline-warning sag-btw-stop-btn";
    if (snap.stopping && forceStopAvailable(cancelAt, nowMs)) {
      nextText = "Force Stop";
      nextDisabled = false;
      nextClass = "btn btn-sm btn-danger sag-btw-stop-btn";
    } else if (snap.stopping) {
      nextText = "Stopping...";
      nextDisabled = true;
    }
    setTextIfChanged(this.stopBtnEl, nextText);
    if (this.stopBtnEl.disabled !== nextDisabled) {
      this.stopBtnEl.disabled = nextDisabled;
    }
    if (this.stopBtnEl.className !== nextClass) {
      this.stopBtnEl.className = nextClass;
    }
  }

  private syncOriginBanner(snap: SideQuestionTabSnapshot): void {
    if (!this.originEl) return;
    const preview = snap.branchedFromPreview.trim();
    const originItemId = snap.originItemId ?? "";
    const hasScrollCb = Boolean(originItemId && this.opts.onScrollToOrigin);
    const key = `${snap.branchedDuringTurn ? "1" : "0"}\x1f${preview}\x1f${hasScrollCb ? originItemId : ""}`;
    if (key === this.lastOriginKey) return;
    this.lastOriginKey = key;

    if (!preview && !snap.branchedDuringTurn) {
      this.originEl.hidden = true;
      clearNode(this.originEl);
      return;
    }
    this.originEl.hidden = false;
    clearNode(this.originEl);

    const labelText = snap.branchedDuringTurn ? "Started during" : "Started from";
    this.originEl.appendChild(
      el("span", { className: "sag-btw-origin-label", text: labelText }),
    );
    if (preview) {
      if (originItemId && this.opts.onScrollToOrigin) {
        const scrollCb = this.opts.onScrollToOrigin;
        const linkBtn = el("button", {
          className: "sag-btw-origin-preview sag-btw-origin-link",
          text: preview,
          title: "Jump to origin message",
          attrs: { type: "button" },
        });
        linkBtn.addEventListener("click", () => {
          scrollCb(originItemId);
        });
        this.originEl.appendChild(linkBtn);
      } else {
        this.originEl.appendChild(
          el("span", { className: "sag-btw-origin-preview", text: preview }),
        );
      }
    }
  }

  private syncQuotePill(snap: SideQuestionTabSnapshot): void {
    if (!this.quoteWrapEl) return;
    const formatted = formatQuotedSelectionForBtw(snap.quotedSnippet ?? "");
    if (formatted === this.lastQuoteKey) return;
    this.lastQuoteKey = formatted;

    if (!formatted) {
      this.quoteWrapEl.hidden = true;
      clearNode(this.quoteWrapEl);
      return;
    }
    this.quoteWrapEl.hidden = false;
    clearNode(this.quoteWrapEl);

    const textEl = el("span", {
      className: "sag-btw-quote-text",
      text: formatted,
      title: formatted,
    });
    const clearBtn = el("button", {
      className: "sag-btw-quote-clear",
      text: "×",
      title: "Remove quoted selection",
      attrs: { type: "button", "aria-label": "Remove quoted selection" },
    });
    clearBtn.addEventListener("click", () => {
      this.opts.onClearQuote?.();
    });
    this.quoteWrapEl.appendChild(
      el("div", { className: "sag-btw-quote-pill" }, [textEl, clearBtn]),
    );
  }

  private syncComposerPlaceholder(snap: SideQuestionTabSnapshot): void {
    if (!this.composerInputEl) return;
    this.composerInputEl.placeholder = snap.sessionId
      ? "Ask a follow-up..."
      : "Ask a side question...";
  }

  private syncSendButton(snap: SideQuestionTabSnapshot): void {
    if (!this.sendBtnEl) return;
    const hasText = (this.composerInputEl?.value.trim().length ?? 0) > 0;
    this.sendBtnEl.disabled = snap.running || this.sending || !hasText;
  }

  private isNearBottom(): boolean {
    if (!this.scrollEl) return true;
    const remaining =
      this.scrollEl.scrollHeight - this.scrollEl.scrollTop - this.scrollEl.clientHeight;
    return remaining <= NEAR_BOTTOM_THRESHOLD_PX;
  }

  private scrollToBottom(): void {
    if (!this.scrollEl) return;
    this.scrollEl.scrollTop = this.scrollEl.scrollHeight;
  }

  private reconcileThread(snap: SideQuestionTabSnapshot, nowMs: number): void {
    if (!this.reconciler) return;
    const stickBottom = this.isNearBottom();
    const items = snap.sessionView?.items ?? [];
    const groups = groupSideQuestionTurns(items);
    const reconcileKey = snap.sessionId || "draft";

    // Freeze elapsed duration when a running turn finishes.
    if (this.activeRunningGroupId && !snap.running) {
      if (!this.turnElapsedMs.has(this.activeRunningGroupId) && snap.startedAtMs > 0) {
        this.turnElapsedMs.set(
          this.activeRunningGroupId,
          Math.max(0, nowMs - snap.startedAtMs),
        );
      }
      this.activeRunningGroupId = "";
    }

    if (!snap.running) {
      this.liveSpinnerEl = null;
      this.liveSummaryTextEl = null;
      this.liveSummaryToolNames = [];
    }

    const entries: TranscriptEntry<HTMLElement>[] = [];

    if (groups.length === 0 && !snap.running) {
      entries.push({
        id: "btw-empty",
        signature: "btw-empty",
        build: () =>
          el("div", {
            className: "sag-btw-empty",
            text: "Ask a quick side question without interrupting the main conversation.",
          }),
      });
    } else {
      for (let i = 0; i < groups.length; i++) {
        const group = groups[i];
        if (!group) continue;
        const isLast = i === groups.length - 1;
        const isTurnRunning = isLast && snap.running;
        if (isTurnRunning) {
          this.activeRunningGroupId = group.id;
        }
        const toolNames = group.tools.map((t) => t.tool.displayName || t.tool.toolName);
        const elapsedMs = isTurnRunning
          ? Math.max(0, snap.startedAtMs > 0 ? nowMs - snap.startedAtMs : 0)
          : (this.turnElapsedMs.get(group.id) ?? 0);

        entries.push(
          this.buildTurnEntry(group, isTurnRunning, elapsedMs, toolNames, snap, nowMs),
        );
      }

      // If running before the first user/assistant item arrives in sessionView.items.
      if (groups.length === 0 && snap.running) {
        const elapsedMs = snap.startedAtMs > 0 ? Math.max(0, nowMs - snap.startedAtMs) : 0;
        entries.push(this.buildPendingStartEntry(elapsedMs, snap, nowMs));
      }
    }

    this.reconciler.reconcile(reconcileKey, entries);
    if (snap.running && (!this.liveSpinnerEl || !this.liveSpinnerEl.isConnected)) {
      this.liveSpinnerEl =
        this.threadEl?.querySelector<HTMLSpanElement>(".sag-btw-spinner") ?? null;
      this.liveSummaryTextEl =
        this.threadEl?.querySelector<HTMLSpanElement>(".sag-btw-steps-label") ?? null;
    }
    if (stickBottom) {
      this.scrollToBottom();
    }
  }

  private buildPendingStartEntry(
    elapsedMs: number,
    snap: SideQuestionTabSnapshot,
    nowMs: number,
  ): TranscriptEntry<HTMLElement> {
    return {
      id: "btw-starting",
      signature: "btw-starting",
      liveKey: String(Math.floor(elapsedMs / 1000)),
      build: () => {
        const spinner = el("span", {
          className: "sag-btw-spinner",
          text: brailleSpinnerFrame(nowMs),
          attrs: { "aria-hidden": "true" },
        });
        spinner.style.color = spinnerColorHex(nowMs, Boolean(snap.greyscaleSpinner));
        const label = el("span", {
          className: "sag-btw-steps-label",
          text: formatWorkedForSummary(elapsedMs, []),
        });
        this.liveSpinnerEl = spinner;
        this.liveSummaryTextEl = label;
        this.liveSummaryToolNames = [];
        return el("div", { className: "sag-btw-turn sag-btw-turn-starting" }, [
          el("div", { className: "sag-btw-steps-summary" }, [spinner, label]),
        ]);
      },
      patch: (node) => {
        const spinner = node.querySelector<HTMLSpanElement>(".sag-btw-spinner");
        const label = node.querySelector<HTMLSpanElement>(".sag-btw-steps-label");
        if (spinner) {
          setTextIfChanged(spinner, brailleSpinnerFrame(nowMs));
          spinner.style.color = spinnerColorHex(nowMs, Boolean(snap.greyscaleSpinner));
          this.liveSpinnerEl = spinner;
        }
        if (label) {
          setTextIfChanged(label, formatWorkedForSummary(elapsedMs, []));
          this.liveSummaryTextEl = label;
          this.liveSummaryToolNames = [];
        }
      },
    };
  }

  private buildTurnEntry(
    group: SideQuestionTurnGroup,
    isTurnRunning: boolean,
    elapsedMs: number,
    toolNames: string[],
    snap: SideQuestionTabSnapshot,
    nowMs: number,
  ): TranscriptEntry<HTMLElement> {
    const toolSig = group.tools
      .map((t) => `${t.id}:${t.tool.state}:${t.tool.summary}:${t.tool.liveStatus}`)
      .join("|");
    const notesSig = group.notes.map((n) => `${n.id}:${n.kind}:${n.text}`).join("|");
    const assistantText = group.assistant?.text ?? "";
    const sig = [
      group.user?.text ?? "",
      isTurnRunning ? "run" : "done",
      toolSig,
      notesSig,
      isTurnRunning
        ? "live"
        : `${group.reasoning}\x1e${assistantText}\x1e${String(Math.round(elapsedMs / 1000))}`,
    ].join("\x1f");

    return {
      id: `btw-turn-${group.id}`,
      signature: sig,
      liveKey: isTurnRunning
        ? `${Math.floor(elapsedMs / 1000)}\x1f${group.reasoning}\x1f${assistantText}`
        : "static",
      build: () =>
        this.buildTurnDom(group, isTurnRunning, elapsedMs, toolNames, snap, nowMs),
      patch: (node) => {
        if (!isTurnRunning) return;
        const spinner = node.querySelector<HTMLSpanElement>(".sag-btw-spinner");
        const label = node.querySelector<HTMLSpanElement>(".sag-btw-steps-label");
        if (spinner) {
          setTextIfChanged(spinner, brailleSpinnerFrame(nowMs));
          spinner.style.color = spinnerColorHex(nowMs, Boolean(snap.greyscaleSpinner));
          this.liveSpinnerEl = spinner;
        }
        if (label) {
          setTextIfChanged(label, formatWorkedForSummary(elapsedMs, toolNames));
          this.liveSummaryTextEl = label;
          this.liveSummaryToolNames = toolNames;
        }

        const details = node.querySelector<HTMLDetailsElement>(".sag-btw-steps");
        if (details) {
          const existingReasoning =
            details.querySelector<HTMLDivElement>(".sag-btw-reasoning");
          if (group.reasoning) {
            if (existingReasoning) {
              setTextIfChanged(existingReasoning, group.reasoning);
            } else {
              const reasoningEl = el("div", {
                className: "sag-btw-reasoning",
                text: group.reasoning,
              });
              const toolList = details.querySelector(".sag-btw-tool-list");
              if (toolList) {
                details.insertBefore(reasoningEl, toolList);
              } else {
                details.appendChild(reasoningEl);
              }
            }
          } else if (existingReasoning) {
            existingReasoning.remove();
          }
        }

        const prevAssistantText = this.latestAssistantText.get(group.id);
        const existingAssistant =
          node.querySelector<HTMLDivElement>(".sag-btw-assistant-msg");
        if (assistantText.length > 0) {
          if (!existingAssistant) {
            node.appendChild(this.buildAssistantMessageEl(group.id, assistantText));
          } else {
            this.latestAssistantText.set(group.id, assistantText);
            if (prevAssistantText !== assistantText) {
              const mdContainer = existingAssistant.querySelector<HTMLDivElement>(
                ".sag-btw-assistant-body",
              );
              if (mdContainer) {
                patchMarkdownInto(mdContainer, assistantText, (code) =>
                  this.opts.onCopyText(code).then(
                    () => true,
                    () => false,
                  ),
                );
              }
            }
          }
        } else if (existingAssistant) {
          existingAssistant.remove();
          this.latestAssistantText.delete(group.id);
        }
      },
    };
  }

  private buildTurnDom(
    group: SideQuestionTurnGroup,
    isTurnRunning: boolean,
    elapsedMs: number,
    toolNames: string[],
    snap: SideQuestionTabSnapshot,
    nowMs: number,
  ): HTMLElement {
    const children: HTMLElement[] = [];

    if (group.user) {
      children.push(
        el("div", {
          className: "sag-btw-user-msg",
          text: group.user.text,
        }),
      );
    }

    const hasSteps =
      group.tools.length > 0 || group.reasoning.length > 0 || isTurnRunning;
    if (hasSteps) {
      const details = document.createElement("details");
      details.className = "sag-btw-steps";
      const manual = this.manualStepsOpen.get(group.id);
      const shouldOpen = manual !== undefined ? manual : isTurnRunning;
      this.syncingDetails = true;
      details.open = shouldOpen;
      this.syncingDetails = false;

      details.addEventListener("toggle", () => {
        if (this.syncingDetails) return;
        this.manualStepsOpen.set(group.id, details.open);
      });

      const summaryChildren: HTMLElement[] = [];
      if (isTurnRunning) {
        const spinner = el("span", {
          className: "sag-btw-spinner",
          text: brailleSpinnerFrame(nowMs),
          attrs: { "aria-hidden": "true" },
        });
        spinner.style.color = spinnerColorHex(nowMs, Boolean(snap.greyscaleSpinner));
        summaryChildren.push(spinner);
        this.liveSpinnerEl = spinner;
      }
      const summaryLabel = el("span", {
        className: "sag-btw-steps-label",
        text: formatWorkedForSummary(elapsedMs, toolNames),
      });
      summaryChildren.push(summaryLabel);
      if (isTurnRunning) {
        this.liveSummaryTextEl = summaryLabel;
        this.liveSummaryToolNames = toolNames;
      }

      details.appendChild(
        el("summary", { className: "sag-btw-steps-summary" }, summaryChildren),
      );

      if (group.reasoning) {
        details.appendChild(
          el("div", {
            className: "sag-btw-reasoning",
            text: group.reasoning,
          }),
        );
      }

      if (group.tools.length > 0) {
        const listEl = el("ul", { className: "sag-btw-tool-list" });
        for (const item of group.tools) {
          const t = item.tool;
          const displayName = t.displayName || formatToolDisplay(t.toolName).displayName;
          const detail = t.summary || t.liveStatus || "";
          const rowChildren: HTMLElement[] = [
            el("span", {
              className: `sag-btw-tool-glyph is-${t.state}`,
              text: toolStatusGlyph(t.state),
              attrs: { "aria-hidden": "true" },
            }),
            el("span", { className: "sag-btw-tool-name", text: displayName }),
          ];
          if (detail) {
            rowChildren.push(
              el("span", { className: "sag-btw-tool-summary", text: detail }),
            );
          }
          listEl.appendChild(el("li", { className: "sag-btw-tool-row" }, rowChildren));
        }
        details.appendChild(listEl);
      }

      children.push(details);
    }

    for (const note of group.notes) {
      children.push(
        el("div", {
          className: `sag-btw-note is-${note.kind}`,
          text: note.text,
        }),
      );
    }

    if (group.assistant && group.assistant.text.length > 0) {
      children.push(this.buildAssistantMessageEl(group.id, group.assistant.text));
    } else {
      this.latestAssistantText.delete(group.id);
    }

    return el("article", { className: "sag-btw-turn" }, children);
  }

  private buildAssistantMessageEl(groupId: string, answerMarkdown: string): HTMLDivElement {
    this.latestAssistantText.set(groupId, answerMarkdown);
    const mdContainer = el("div", { className: "sag-btw-assistant-body" });
    renderMarkdownInto(mdContainer, answerMarkdown, (code) => {
      void this.opts.onCopyText(code);
    });

    const copyBtn = btn(
      "Copy all",
      "btn btn-sm btn-link sag-btw-copy-btn",
      () => {
        const currentText = this.latestAssistantText.get(groupId) ?? answerMarkdown;
        void this.opts.onCopyText(currentText).then(() => {
          setTextIfChanged(copyBtn, "Copied");
          window.setTimeout(() => {
            if (copyBtn.isConnected) {
              setTextIfChanged(copyBtn, "Copy all");
            }
          }, 1400);
        });
      },
      {
        "aria-label": "Copy full response",
        title: "Copy entire response as Markdown",
      },
    );

    return el("div", { className: "sag-btw-assistant-msg" }, [
      mdContainer,
      el("div", { className: "sag-btw-assistant-actions" }, [copyBtn]),
    ]);
  }

  private reconcileInteractions(snap: SideQuestionTabSnapshot, nowMs: number): void {
    if (!this.interactionReconciler) return;
    const pending = snap.sessionView?.pendingInteractions ?? [];
    const reconcileKey = snap.sessionId || "draft";
    const entries: TranscriptEntry<HTMLElement>[] = pending.map((p) => ({
      id: `btw-ix-${p.interactionId}`,
      signature: `${p.interactionId}:${p.kind}:${p.toolName ?? ""}:${p.text ?? ""}:${p.question ?? ""}`,
      build: () =>
        buildInteractionCardDom(
          p,
          {
            onConfirm: (decision) => {
              void this.opts.onRespondInteraction(p.interactionId, decision);
            },
            onAsk: (answer) => {
              const decision = answer.index >= 0 ? String(answer.index) : "custom";
              void this.opts.onRespondInteraction(
                p.interactionId,
                decision,
                answer.text,
              );
            },
          },
          nowMs,
        ),
    }));
    this.interactionReconciler.reconcile(reconcileKey, entries);
  }

  private syncSpinnerTimer(running: boolean): void {
    if (running && this.mounted && this.active) {
      if (this.spinnerTimerId === null) {
        this.spinnerTimerId = window.setInterval(() => {
          this.onSpinnerTick();
        }, SPINNER_INTERVAL_MS);
      }
    } else {
      this.stopSpinnerTimer();
    }
  }

  private stopSpinnerTimer(): void {
    if (this.spinnerTimerId !== null) {
      window.clearInterval(this.spinnerTimerId);
      this.spinnerTimerId = null;
    }
  }

  private onSpinnerTick(): void {
    if (!this.mounted || !this.active) {
      this.stopSpinnerTimer();
      return;
    }
    const snap = this.opts.getState();
    if (!snap.running) {
      this.stopSpinnerTimer();
      return;
    }
    const now = Date.now();
    if (this.liveSpinnerEl && this.liveSpinnerEl.isConnected) {
      setTextIfChanged(this.liveSpinnerEl, brailleSpinnerFrame(now));
      this.liveSpinnerEl.style.color = spinnerColorHex(
        now,
        Boolean(snap.greyscaleSpinner),
      );
    }
    if (this.liveSummaryTextEl && this.liveSummaryTextEl.isConnected) {
      const elapsedMs = snap.startedAtMs > 0 ? Math.max(0, now - snap.startedAtMs) : 0;
      setTextIfChanged(
        this.liveSummaryTextEl,
        formatWorkedForSummary(elapsedMs, this.liveSummaryToolNames),
      );
    }
    if (snap.stopping) {
      this.syncStopButton(snap, now);
    }
  }
}
