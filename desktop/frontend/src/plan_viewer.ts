import type { DocTab } from "./doc_pane.ts";
import { btn, clearNode, el, formatError, setTextIfChanged } from "./dom.ts";
import { parseMarkdownBlocks, renderMarkdownBlock } from "./markdown.ts";
import type { ResolvedPlanExecModel } from "./plan_card.ts";
import {
  MAX_COMMENTS,
  MAX_COMMENT_RUNES,
  anchorsFor,
  reanchor,
  selectionQuote,
  type DraftComment,
  type PlanAnchor,
} from "./plan_comments.ts";
import { rpc } from "./rpc.ts";
import type { PlanGetResult } from "./types.ts";

export interface PlanViewerOptions {
  sessionId: string;
  path: string;
  initialTitle: string;
  isMac: boolean;
  readOnlyLabel: string | null;
  busy: boolean;
  getDrafts: () => DraftComment[];
  setDrafts: (next: DraftComment[]) => void;
  getExecModel: () => ResolvedPlanExecModel;
  onOpenExecModelMenu: (anchor: HTMLElement) => void;
  onRespond: (action: "proceed" | "feedback") => Promise<void>;
  onCopyCode: (code: string) => void;
  onOpenInEditor?: () => void;
  onSaved?: (path: string) => void;
}

/**
 * Interactive Markdown plan viewer mounted inside DocPane. Renders each
 * anchorable section and individual list item with a hover/focus '+' button,
 * supports text-selection + 'C' quoting, persists draft comments via callbacks,
 * and exposes sticky Send feedback / Proceed actions.
 */
export class PlanViewerTab implements DocTab {
  public readonly id: string;
  public title: string;
  public readonly path: string;
  public readonly sessionId: string;

  private readonly isMac: boolean;
  private readonly getDrafts: () => DraftComment[];
  private readonly setDrafts: (next: DraftComment[]) => void;
  private readonly getExecModel: () => ResolvedPlanExecModel;
  private readonly onOpenExecModelMenu: (anchor: HTMLElement) => void;
  private readonly onRespond: (action: "proceed" | "feedback") => Promise<void>;
  private readonly onCopyCode: (code: string) => void;
  private readonly onOpenInEditor: (() => void) | undefined;
  private readonly onSaved: ((path: string) => void) | undefined;

  private readOnlyLabel: string | null;
  private busy: boolean;

  private container: HTMLElement | null = null;
  private scrollEl: HTMLDivElement | null = null;
  private footerEl: HTMLDivElement | null = null;
  private footerReadOnlyEl: HTMLSpanElement | null = null;
  private footerCountEl: HTMLSpanElement | null = null;
  private footerExecBarEl: HTMLDivElement | null = null;
  private feedbackBtnEl: HTMLButtonElement | null = null;
  private modelBtnEl: HTMLButtonElement | null = null;
  private modelLabelEl: HTMLSpanElement | null = null;
  private modelTagEl: HTMLSpanElement | null = null;
  private proceedBtnEl: HTMLButtonElement | null = null;

  private loaded: PlanGetResult | null = null;
  private stale = false;
  private loadError = "";
  private loading = false;
  private editingFile = false;
  private editDraftContent = "";
  private savingFile = false;
  private saveError = "";
  private anchors: PlanAnchor[] = [];
  private hoveredOrdinal: number | null = null;
  private activeEditor:
    | {
        mode: "new";
        anchor: PlanAnchor | null;
        fallbackAnchor: {
          blockKey: string;
          ordinal: number;
          headingTrail: string;
        };
        quote: string;
        initialBody: string;
      }
    | {
        mode: "edit";
        commentId: string;
        anchor: PlanAnchor | null;
        quote: string;
        initialBody: string;
      }
    | null = null;

  private readonly keydownHandler: (ev: KeyboardEvent) => void;

  constructor(opts: PlanViewerOptions) {
    this.id = `plan:${opts.path}`;
    this.title = opts.initialTitle || opts.path;
    this.path = opts.path;
    this.sessionId = opts.sessionId;
    this.isMac = opts.isMac;
    this.readOnlyLabel = opts.readOnlyLabel;
    this.busy = opts.busy;
    this.getDrafts = opts.getDrafts;
    this.setDrafts = opts.setDrafts;
    this.getExecModel = opts.getExecModel;
    this.onOpenExecModelMenu = opts.onOpenExecModelMenu;
    this.onRespond = opts.onRespond;
    this.onCopyCode = opts.onCopyCode;
    this.onOpenInEditor = opts.onOpenInEditor;
    this.onSaved = opts.onSaved;

    this.keydownHandler = (ev: KeyboardEvent) => this.onKeydown(ev);
  }

  public render(body: HTMLElement): void {
    this.container = body;
    clearNode(body);

    const root = el("div", { className: "sag-plan-viewer" });
    this.scrollEl = el("div", { className: "sag-plan-viewer-scroll" });
    this.footerEl = el("div", { className: "sag-plan-footer" });
    root.appendChild(this.scrollEl);
    root.appendChild(this.footerEl);
    body.appendChild(root);

    body.addEventListener("keydown", this.keydownHandler);

    if (this.loaded && !this.stale) {
      this.renderDocument();
      this.renderFooter();
    } else {
      const preserve = this.loaded !== null;
      this.stale = false;
      void this.reload(preserve);
    }
  }

  public isMounted(): boolean {
    return this.container !== null;
  }

  /** Marks cached content stale so the next mount re-fetches and re-anchors. */
  public markStale(): void {
    this.stale = true;
  }

  public refresh(): void {
    void this.reload(true);
  }

  /** Re-renders the sticky footer (e.g. after execution model selection changes). */
  public refreshFooter(): void {
    this.renderFooter();
  }

  public dispose(): void {
    if (this.container) {
      this.container.removeEventListener("keydown", this.keydownHandler);
    }
    this.container = null;
    this.scrollEl = null;
    this.footerEl = null;
    this.footerReadOnlyEl = null;
    this.footerCountEl = null;
    this.footerExecBarEl = null;
    this.feedbackBtnEl = null;
    this.modelBtnEl = null;
    this.modelLabelEl = null;
    this.modelTagEl = null;
    this.proceedBtnEl = null;
  }

  /** Updates read-only / busy footer state without refetching the file. */
  public setSessionStatus(readOnlyLabel: string | null, busy: boolean): void {
    const readOnlyChanged = this.readOnlyLabel !== readOnlyLabel;
    const busyChanged = this.busy !== busy;
    this.readOnlyLabel = readOnlyLabel;
    this.busy = busy;
    if (readOnlyLabel && this.activeEditor) {
      this.activeEditor = null;
    }
    if (readOnlyLabel && this.editingFile) {
      this.editingFile = false;
      this.saveError = "";
    }
    if (!this.container) return;
    if (readOnlyChanged) {
      this.renderDocument();
      this.renderFooter();
    } else if (busyChanged) {
      this.renderFooter();
    }
  }

  /** Cancels an open inline comment or file editor on Escape; returns true if handled. */
  public cancelOpenEditor(): boolean {
    if (this.editingFile && !this.savingFile) {
      this.editingFile = false;
      this.saveError = "";
      this.renderDocument();
      this.renderFooter();
      return true;
    }
    if (!this.activeEditor) return false;
    this.activeEditor = null;
    this.renderDocument();
    this.renderFooter();
    return true;
  }

  /** Re-fetches the plan file via plan/get and re-anchors existing draft comments. */
  public async reload(preserveScroll: boolean): Promise<void> {
    const prevScrollTop = preserveScroll && this.scrollEl ? this.scrollEl.scrollTop : 0;
    this.loading = true;
    this.loadError = "";
    this.renderDocument();
    this.renderFooter();

    try {
      const res = await rpc.planGet(this.sessionId, this.path);
      this.loaded = res;
      this.stale = false;
      this.title = res.title || this.title;
      const blocks = parseMarkdownBlocks(res.content);
      this.anchors = anchorsFor(blocks);
      const existing = this.getDrafts();
      const reanchored = existing.length > 0 ? reanchor(existing, this.anchors) : existing;
      if (existing.length > 0) {
        this.setDrafts(reanchored);
      }
      this.reanchorActiveEditor(reanchored);
    } catch (err) {
      this.loadError = formatError(err);
    } finally {
      this.loading = false;
      this.renderDocument();
      this.renderFooter();
      if (preserveScroll && this.scrollEl) {
        this.scrollEl.scrollTop = prevScrollTop;
      }
    }
  }

  private isReadOnly(): boolean {
    return this.readOnlyLabel !== null;
  }

  private onKeydown(ev: KeyboardEvent): void {
    if (this.isReadOnly()) return;
    const target = ev.target;
    const inTextField =
      target instanceof HTMLTextAreaElement ||
      target instanceof HTMLInputElement ||
      (target instanceof HTMLElement && target.isContentEditable);
    if (inTextField) return;
    if (ev.metaKey || ev.ctrlKey || ev.altKey) return;
    if (ev.key.toLowerCase() !== "c") return;

    const picked = this.resolveBlockForShortcut();
    if (!picked) return;
    ev.preventDefault();
    this.openNewComment(picked.anchor, picked.selected);
  }

  private resolveBlockForShortcut(): { anchor: PlanAnchor; selected: string } | null {
    // 1. Check current text selection inside the viewer first.
    const sel = window.getSelection();
    if (sel && !sel.isCollapsed && this.scrollEl) {
      const text = sel.toString().trim();
      const node = sel.anchorNode;
      const hostEl =
        node instanceof HTMLElement
          ? node
          : node?.parentElement ?? null;
      const blockEl = hostEl?.closest<HTMLElement>("[data-anchor-ordinal]");
      if (blockEl && this.scrollEl.contains(blockEl) && text) {
        const ord = Number.parseInt(blockEl.dataset.anchorOrdinal ?? "", 10);
        const anchor = this.anchors.find((a) => a.ordinal === ord);
        if (anchor) return { anchor, selected: text };
      }
    }

    // 2. Check focused block inside the viewer.
    if (document.activeElement instanceof HTMLElement && this.scrollEl) {
      const blockEl = document.activeElement.closest<HTMLElement>("[data-anchor-ordinal]");
      if (blockEl && this.scrollEl.contains(blockEl)) {
        const ord = Number.parseInt(blockEl.dataset.anchorOrdinal ?? "", 10);
        const anchor = this.anchors.find((a) => a.ordinal === ord);
        if (anchor) return { anchor, selected: "" };
      }
    }

    // 3. Fall back to the currently hovered block.
    if (this.hoveredOrdinal !== null) {
      const anchor = this.anchors.find((a) => a.ordinal === this.hoveredOrdinal);
      if (anchor) return { anchor, selected: "" };
    }
    return null;
  }

  private getActiveEditorText(): string {
    if (!this.activeEditor) return "";
    const ta = this.scrollEl?.querySelector<HTMLTextAreaElement>(".sag-plan-comment-textarea");
    return ta ? ta.value : this.activeEditor.initialBody;
  }

  private commitActiveEditorIfNonEmpty(rerender: boolean): boolean {
    if (!this.activeEditor) return false;
    const trimmed = this.getActiveEditorText().trim();
    if (!trimmed) return false;
    this.commitEditorText(trimmed, rerender);
    return true;
  }

  private openNewComment(anchor: PlanAnchor, selectedText = ""): void {
    if (this.isReadOnly()) return;
    const committed = this.commitActiveEditorIfNonEmpty(false);
    if (this.getDrafts().length >= MAX_COMMENTS) {
      if (committed) {
        this.renderDocument();
        this.renderFooter();
      }
      return;
    }
    const quote = selectionQuote(anchor.fullText, selectedText);
    this.activeEditor = {
      mode: "new",
      anchor,
      fallbackAnchor: {
        blockKey: anchor.blockKey,
        ordinal: anchor.ordinal,
        headingTrail: anchor.headingTrail,
      },
      quote,
      initialBody: "",
    };
    this.renderDocument();
    this.renderFooter();
    this.focusEditorTextarea();
  }

  private reanchorActiveEditor(reanchoredDrafts: readonly DraftComment[]): void {
    const editor = this.activeEditor;
    if (!editor) return;
    if (editor.mode === "edit") {
      const matched = reanchoredDrafts.find((d) => d.id === editor.commentId);
      editor.anchor =
        matched && !matched.outdated
          ? (this.anchors.find((a) => a.ordinal === matched.anchor.ordinal) ?? null)
          : null;
      return;
    }
    const [probed] = reanchor(
      [
        {
          id: "__editor__",
          anchor: {
            blockKey: editor.fallbackAnchor.blockKey,
            ordinal: editor.fallbackAnchor.ordinal,
            headingTrail: editor.fallbackAnchor.headingTrail,
            quote: editor.quote,
          },
          body: editor.initialBody,
          outdated: false,
        },
      ],
      this.anchors,
    );
    if (probed && !probed.outdated) {
      const next = this.anchors.find((a) => a.ordinal === probed.anchor.ordinal) ?? null;
      editor.anchor = next;
      if (next) {
        editor.fallbackAnchor = {
          blockKey: next.blockKey,
          ordinal: next.ordinal,
          headingTrail: next.headingTrail,
        };
      }
    } else {
      editor.anchor = null;
    }
  }

  private openEditComment(comment: DraftComment): void {
    if (this.isReadOnly()) return;
    this.commitActiveEditorIfNonEmpty(false);
    const latest = this.getDrafts().find((d) => d.id === comment.id) ?? comment;
    const anchor =
      this.anchors.find((a) => a.ordinal === latest.anchor.ordinal && !latest.outdated) ?? null;
    this.activeEditor = {
      mode: "edit",
      commentId: latest.id,
      anchor,
      quote: latest.anchor.quote,
      initialBody: latest.body,
    };
    this.renderDocument();
    this.renderFooter();
    this.focusEditorTextarea();
  }

  private focusEditorTextarea(): void {
    window.requestAnimationFrame(() => {
      const ta = this.scrollEl?.querySelector<HTMLTextAreaElement>(".sag-plan-comment-textarea");
      if (ta) {
        ta.focus();
        ta.setSelectionRange(ta.value.length, ta.value.length);
      }
    });
  }

  private saveEditor(bodyText: string): void {
    const trimmed = bodyText.trim();
    if (!trimmed) return;
    this.commitEditorText(trimmed, true);
  }

  private commitEditorText(trimmed: string, rerender: boolean): void {
    const editor = this.activeEditor;
    if (!trimmed || !editor) return;
    const drafts = [...this.getDrafts()];
    if (editor.mode === "new") {
      if (drafts.length >= MAX_COMMENTS) {
        this.activeEditor = null;
        return;
      }
      const a = editor.anchor;
      drafts.push({
        id: `c-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
        anchor: {
          blockKey: a ? a.blockKey : editor.fallbackAnchor.blockKey,
          ordinal: a ? a.ordinal : editor.fallbackAnchor.ordinal,
          headingTrail: a ? a.headingTrail : editor.fallbackAnchor.headingTrail,
          quote: editor.quote,
        },
        body: trimmed,
        outdated: a === null,
      });
    } else {
      const idx = drafts.findIndex((d) => d.id === editor.commentId);
      if (idx >= 0) {
        const cur = drafts[idx];
        if (cur) {
          drafts[idx] = { ...cur, body: trimmed };
        }
      }
    }
    this.activeEditor = null;
    this.setDrafts(drafts);
    if (rerender) {
      this.renderDocument();
      this.renderFooter();
    }
  }

  private deleteComment(commentId: string): void {
    if (this.activeEditor?.mode === "edit" && this.activeEditor.commentId === commentId) {
      this.activeEditor = null;
    }
    const next = this.getDrafts().filter((d) => d.id !== commentId);
    this.setDrafts(next);
    this.renderDocument();
    this.renderFooter();
  }

  private startFileEdit(): void {
    if (this.isReadOnly() || !this.loaded || this.loaded.truncated) return;
    this.activeEditor = null;
    this.editingFile = true;
    this.editDraftContent = this.loaded.content;
    this.saveError = "";
    this.renderDocument();
    this.renderFooter();
    const ta = this.scrollEl?.querySelector<HTMLTextAreaElement>(".sag-plan-file-editor");
    ta?.focus();
  }

  private cancelFileEdit(): void {
    if (this.savingFile) return;
    this.editingFile = false;
    this.saveError = "";
    this.renderDocument();
    this.renderFooter();
  }

  private async saveFileEdit(): Promise<void> {
    if (this.savingFile || !this.editingFile) return;
    const ta = this.scrollEl?.querySelector<HTMLTextAreaElement>(".sag-plan-file-editor");
    const nextContent = ta ? ta.value : this.editDraftContent;
    this.editDraftContent = nextContent;
    this.savingFile = true;
    this.saveError = "";
    this.renderDocument();
    this.renderFooter();

    try {
      const saved = await rpc.planSave({
        sessionId: this.sessionId,
        path: this.path,
        content: nextContent,
      });
      this.loaded = {
        path: saved.path || this.path,
        title: saved.title || this.title,
        content: nextContent,
        truncated: false,
      };
      this.title = this.loaded.title || this.title;
      const blocks = parseMarkdownBlocks(nextContent);
      this.anchors = anchorsFor(blocks);
      const existing = this.getDrafts();
      if (existing.length > 0) {
        this.setDrafts(reanchor(existing, this.anchors));
      }
      this.editingFile = false;
      this.saveError = "";
      this.onSaved?.(this.loaded.path);
    } catch (err) {
      this.saveError = formatError(err);
    } finally {
      this.savingFile = false;
      this.renderDocument();
      this.renderFooter();
    }
  }

  private renderDocument(): void {
    if (!this.scrollEl) return;
    const prevTa = this.scrollEl.querySelector<HTMLTextAreaElement>(".sag-plan-comment-textarea");
    const hadEditorFocus = prevTa !== null && document.activeElement === prevTa;
    const selStart = prevTa ? prevTa.selectionStart : null;
    const selEnd = prevTa ? prevTa.selectionEnd : null;
    if (prevTa && this.activeEditor) {
      this.activeEditor.initialBody = prevTa.value;
    }
    const prevFileTa = this.scrollEl.querySelector<HTMLTextAreaElement>(".sag-plan-file-editor");
    if (prevFileTa && this.editingFile) {
      this.editDraftContent = prevFileTa.value;
    }
    clearNode(this.scrollEl);

    // Path & status subheader
    const metaRight: HTMLElement[] = [];
    if (this.readOnlyLabel) {
      metaRight.push(
        el("span", { className: "badge text-bg-secondary", text: this.readOnlyLabel }),
      );
    }
    if (this.editingFile) {
      const cancelBtn = btn(
        "Cancel",
        "btn btn-sm btn-outline-secondary py-0 px-2 sag-plan-edit-cancel-btn",
        () => this.cancelFileEdit(),
      );
      cancelBtn.disabled = this.savingFile;
      const saveBtn = btn(
        this.savingFile ? "Saving…" : "Save",
        "btn btn-sm btn-primary py-0 px-2 sag-plan-edit-save-btn",
        () => {
          void this.saveFileEdit();
        },
      );
      saveBtn.disabled = this.savingFile;
      metaRight.push(cancelBtn, saveBtn);
    } else if (!this.isReadOnly() && this.loaded && !this.loaded.truncated) {
      const editBtn = btn(
        "Edit File",
        "btn btn-sm btn-outline-secondary py-0 px-2 sag-plan-edit-file-btn",
        () => {
          if (this.onOpenInEditor) {
            this.onOpenInEditor();
          } else {
            this.startFileEdit();
          }
        },
      );
      editBtn.title = `Edit ${this.path}`;
      metaRight.push(editBtn);
    }
    const metaRow = el("div", { className: "sag-plan-meta" }, [
      el("span", { className: "sag-plan-meta-path font-monospace", text: this.path }),
      ...(metaRight.length > 0
        ? [el("div", { className: "sag-plan-meta-actions" }, metaRight)]
        : []),
    ]);
    this.scrollEl.appendChild(metaRow);

    if (this.loading && !this.loaded) {
      this.scrollEl.appendChild(
        el("div", { className: "text-body-secondary small py-4", text: "Loading plan…" }),
      );
      return;
    }
    if (this.loadError) {
      this.scrollEl.appendChild(
        el("div", {
          className: "alert alert-danger py-2 px-3 small my-2",
          text: `Could not load plan: ${this.loadError}`,
        }),
      );
      return;
    }
    if (!this.loaded) return;

    if (this.editingFile) {
      if (this.saveError) {
        this.scrollEl.appendChild(
          el("div", {
            className: "alert alert-danger py-2 px-3 small my-2",
            text: `Could not save plan: ${this.saveError}`,
          }),
        );
      }
      const editorTa = el("textarea", {
        className: "form-control font-monospace sag-plan-file-editor",
      });
      editorTa.value = this.editDraftContent;
      editorTa.disabled = this.savingFile;
      editorTa.setAttribute("aria-label", `Edit plan ${this.path}`);
      editorTa.addEventListener("input", () => {
        this.editDraftContent = editorTa.value;
      });
      editorTa.addEventListener("keydown", (ev) => {
        if ((this.isMac ? ev.metaKey : ev.ctrlKey) && ev.key.toLowerCase() === "s") {
          ev.preventDefault();
          void this.saveFileEdit();
        } else if (ev.key === "Escape") {
          ev.preventDefault();
          this.cancelFileEdit();
        }
      });
      this.scrollEl.appendChild(editorTa);
      return;
    }

    if (this.loaded.truncated) {
      this.scrollEl.appendChild(
        el("div", {
          className: "alert alert-warning py-2 px-3 small my-2",
          text: "This plan exceeds 512 KiB and was truncated for display.",
        }),
      );
    }

    const blocks = parseMarkdownBlocks(this.loaded.content);
    const drafts = this.getDrafts();
    const docBody = el("article", { className: "sag-plan-doc sag-md" });

    // Build lookup by (blockIndex, listItemIndex) -> PlanAnchor.
    const anchorLookup = new Map<string, PlanAnchor>();
    for (const a of this.anchors) {
      const k =
        a.listItemIndex !== undefined
          ? `${a.blockIndex}:${a.listItemIndex}`
          : String(a.blockIndex);
      anchorLookup.set(k, a);
    }

    for (let blockIndex = 0; blockIndex < blocks.length; blockIndex++) {
      const block = blocks[blockIndex];
      if (!block) continue;

      if (block.kind === "hr") {
        docBody.appendChild(renderMarkdownBlock(block, this.onCopyCode));
        continue;
      }

      if (block.kind === "list") {
        const listEl = renderMarkdownBlock(block, this.onCopyCode, {
          headingLevelOffset: 0,
          decorateListItem: (li, itemIndex) => {
            const anchor = anchorLookup.get(`${blockIndex}:${itemIndex}`);
            if (!anchor) return;
            this.decorateAnchorableElement(li, anchor, drafts);
          },
        });
        docBody.appendChild(listEl);
        continue;
      }

      const anchor = anchorLookup.get(String(blockIndex));
      const rendered = renderMarkdownBlock(block, this.onCopyCode, {
        headingLevelOffset: 0,
      });
      if (!anchor) {
        docBody.appendChild(rendered);
        continue;
      }
      const wrapper = el("div", { className: "sag-plan-block" }, [rendered]);
      this.decorateAnchorableElement(wrapper, anchor, drafts);
      docBody.appendChild(wrapper);
    }

    this.scrollEl.appendChild(docBody);

    // Outdated comments section at the bottom.
    const outdated = drafts.filter((d) => d.outdated);
    const hasUnanchoredNewEditor =
      this.activeEditor?.mode === "new" && this.activeEditor.anchor === null;
    if (outdated.length > 0 || hasUnanchoredNewEditor) {
      const section = el("section", { className: "sag-plan-outdated" }, [
        el("h4", {
          className: "sag-plan-outdated-title",
          text: `Outdated comments (${outdated.length})`,
        }),
        el("p", {
          className: "small text-body-secondary mb-2",
          text: "These comments pointed to text that changed when the plan was revised. They are still included unless you delete them.",
        }),
      ]);
      for (const c of outdated) {
        if (this.activeEditor?.mode === "edit" && this.activeEditor.commentId === c.id) {
          section.appendChild(this.buildCommentEditor(this.activeEditor.quote, this.activeEditor.initialBody));
        } else {
          section.appendChild(this.buildCommentCard(c, true));
        }
      }
      if (hasUnanchoredNewEditor && this.activeEditor) {
        section.appendChild(
          this.buildCommentEditor(this.activeEditor.quote, this.activeEditor.initialBody),
        );
      }
      this.scrollEl.appendChild(section);
    }

    if (hadEditorFocus) {
      const nextTa = this.scrollEl.querySelector<HTMLTextAreaElement>(".sag-plan-comment-textarea");
      if (nextTa) {
        nextTa.focus({ preventScroll: true });
        const end = nextTa.value.length;
        nextTa.setSelectionRange(
          Math.min(selStart ?? end, end),
          Math.min(selEnd ?? end, end),
        );
      }
    }
  }

  private decorateAnchorableElement(
    host: HTMLElement,
    anchor: PlanAnchor,
    drafts: readonly DraftComment[],
  ): void {
    host.classList.add("sag-plan-block");
    host.dataset.anchorOrdinal = String(anchor.ordinal);

    const matchingComments = drafts.filter(
      (d) => !d.outdated && d.anchor.ordinal === anchor.ordinal,
    );
    if (matchingComments.length > 0) {
      host.classList.add("has-comments");
    }

    host.addEventListener("pointerenter", () => {
      this.hoveredOrdinal = anchor.ordinal;
    });
    host.addEventListener("pointerleave", () => {
      if (this.hoveredOrdinal === anchor.ordinal) {
        this.hoveredOrdinal = null;
      }
    });

    if (!this.isReadOnly()) {
      const gutter = el("div", { className: "sag-plan-gutter" }, [
        el("span", { className: "sag-plan-gutter-tip", text: "Comment (C)" }),
        btn(
          "+",
          "sag-plan-add-btn",
          (ev) => {
            ev.stopPropagation();
            const sel = window.getSelection();
            let selected = "";
            if (sel && !sel.isCollapsed && sel.anchorNode && host.contains(sel.anchorNode)) {
              selected = sel.toString().trim();
            }
            this.openNewComment(anchor, selected);
          },
          {
            title: "Comment (C)",
            "aria-label": "Comment on this section",
          },
        ),
      ]);
      host.appendChild(gutter);
    }

    // Render existing comments + optional inline editor under this block.
    const showingNewHere =
      this.activeEditor?.mode === "new" &&
      this.activeEditor.anchor?.ordinal === anchor.ordinal;
    const showingEditHere =
      this.activeEditor?.mode === "edit" &&
      this.activeEditor.anchor?.ordinal === anchor.ordinal;

    if (matchingComments.length > 0 || showingNewHere || showingEditHere) {
      const thread = el("div", { className: "sag-plan-comment-thread" });
      for (const c of matchingComments) {
        if (this.activeEditor?.mode === "edit" && this.activeEditor.commentId === c.id) {
          thread.appendChild(
            this.buildCommentEditor(this.activeEditor.quote, this.activeEditor.initialBody),
          );
        } else {
          thread.appendChild(this.buildCommentCard(c, false));
        }
      }
      if (showingNewHere && this.activeEditor) {
        thread.appendChild(
          this.buildCommentEditor(this.activeEditor.quote, this.activeEditor.initialBody),
        );
      }
      host.appendChild(thread);
    }
  }

  private buildCommentCard(comment: DraftComment, outdated: boolean): HTMLElement {
    const actions: HTMLElement[] = [];
    if (!this.isReadOnly()) {
      actions.push(
        btn(
          "Edit",
          "btn btn-sm btn-link text-secondary p-0 px-1 text-decoration-none",
          () => this.openEditComment(comment),
        ),
        btn(
          "Delete",
          "btn btn-sm btn-link text-danger p-0 px-1 text-decoration-none",
          () => this.deleteComment(comment.id),
        ),
      );
    }

    const headerChildren: HTMLElement[] = [
      el("span", {
        className: "sag-plan-comment-section",
        text: comment.anchor.headingTrail || "Document",
      }),
    ];
    if (outdated) {
      headerChildren.push(
        el("span", { className: "badge text-bg-warning ms-1", text: "Section changed" }),
      );
    }
    const header = el("div", { className: "sag-plan-comment-header" }, [
      el("div", { className: "d-flex align-items-center min-w-0" }, headerChildren),
      el("div", { className: "d-flex align-items-center gap-1 flex-shrink-0" }, actions),
    ]);

    const children: HTMLElement[] = [header];
    if (comment.anchor.quote) {
      children.push(
        el("blockquote", {
          className: "sag-plan-comment-quote",
          text: comment.anchor.quote,
        }),
      );
    }
    children.push(el("div", { className: "sag-plan-comment-body", text: comment.body }));
    return el("div", { className: "sag-plan-comment" }, children);
  }

  private buildCommentEditor(quote: string, initialBody: string): HTMLElement {
    const shortcutLabel = this.isMac ? "⌘↵" : "Ctrl+↵";
    const textarea = el("textarea", {
      className: "form-control form-control-sm sag-plan-comment-textarea",
      attrs: {
        rows: "3",
        placeholder: "Write a review comment for this section…",
        maxlength: String(MAX_COMMENT_RUNES),
        "aria-label": "Plan review comment",
      },
    }) as HTMLTextAreaElement;
    textarea.value = initialBody;

    const saveBtn = btn(
      `Save ${shortcutLabel}`,
      "btn btn-sm btn-primary",
      () => this.saveEditor(textarea.value),
    );
    saveBtn.disabled = initialBody.trim() === "";

    const cancelBtn = btn(
      "Cancel",
      "btn btn-sm btn-outline-secondary",
      () => {
        this.activeEditor = null;
        this.renderDocument();
        this.renderFooter();
      },
    );

    textarea.addEventListener("input", () => {
      if (this.activeEditor) {
        this.activeEditor.initialBody = textarea.value;
      }
      saveBtn.disabled = textarea.value.trim() === "";
      this.renderFooter();
    });
    textarea.addEventListener("keydown", (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        this.activeEditor = null;
        this.renderDocument();
        this.renderFooter();
        return;
      }
      const primary = this.isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey;
      if (primary && ev.key === "Enter" && !ev.altKey && !ev.shiftKey) {
        ev.preventDefault();
        ev.stopPropagation();
        if (textarea.value.trim() !== "") {
          this.saveEditor(textarea.value);
        }
      }
    });

    const children: HTMLElement[] = [];
    if (quote) {
      children.push(el("blockquote", { className: "sag-plan-comment-quote", text: quote }));
    }
    children.push(
      textarea,
      el("div", { className: "d-flex justify-content-end gap-2 mt-2" }, [cancelBtn, saveBtn]),
    );
    return el("div", { className: "sag-plan-comment-editor" }, children);
  }

  private ensureFooterMounted(): void {
    if (!this.footerEl) return;
    if (this.footerExecBarEl && this.footerEl.contains(this.footerExecBarEl)) {
      return;
    }

    this.footerReadOnlyEl = el("span", {
      className: "small text-body-secondary",
    });
    this.footerCountEl = el("span", {
      className: "small text-body-secondary sag-plan-footer-count",
    });

    this.feedbackBtnEl = btn(
      "Send feedback",
      "btn btn-sm btn-outline-light",
      () => {
        this.commitActiveEditorIfNonEmpty(true);
        if (this.getDrafts().length === 0) return;
        void this.onRespond("feedback");
      },
      {
        title: "Stay in plan mode and revise the plan from your comments",
      },
    );

    this.modelLabelEl = el("span", { className: "sag-plan-model-label text-truncate" });
    this.modelTagEl = el("span", { className: "sag-plan-model-tag" });
    this.modelTagEl.hidden = true;
    const caretEl = el("span", { className: "sag-plan-model-caret", text: "▾" });
    const modelBtn = el(
      "button",
      {
        className: "btn btn-sm btn-outline-secondary sag-plan-model-btn",
        attrs: {
          type: "button",
          "aria-haspopup": "menu",
        },
      },
      [this.modelLabelEl, this.modelTagEl, caretEl],
    ) as HTMLButtonElement;
    modelBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.onOpenExecModelMenu(modelBtn);
    });
    this.modelBtnEl = modelBtn;

    const proceedLabel = this.isMac ? "Proceed ⌘↵" : "Proceed Ctrl+↵";
    this.proceedBtnEl = btn(
      proceedLabel,
      "btn btn-sm btn-primary sag-plan-proceed-btn",
      () => {
        this.commitActiveEditorIfNonEmpty(true);
        void this.onRespond("proceed");
      },
    );

    this.footerExecBarEl = el(
      "div",
      { className: "d-flex align-items-center gap-2 flex-shrink-0 sag-plan-exec-bar" },
      [this.feedbackBtnEl, this.modelBtnEl, this.proceedBtnEl],
    );

    this.footerEl.appendChild(this.footerReadOnlyEl);
    this.footerEl.appendChild(this.footerCountEl);
    this.footerEl.appendChild(this.footerExecBarEl);
  }

  private renderFooter(): void {
    if (!this.footerEl) return;
    this.ensureFooterMounted();
    if (
      !this.footerReadOnlyEl ||
      !this.footerCountEl ||
      !this.footerExecBarEl ||
      !this.feedbackBtnEl ||
      !this.modelBtnEl ||
      !this.modelLabelEl ||
      !this.modelTagEl ||
      !this.proceedBtnEl
    ) {
      return;
    }

    if (this.isReadOnly()) {
      this.footerReadOnlyEl.hidden = false;
      setTextIfChanged(this.footerReadOnlyEl, `Read-only (${this.readOnlyLabel})`);
      this.footerCountEl.hidden = true;
      this.footerExecBarEl.hidden = true;
      return;
    }

    this.footerReadOnlyEl.hidden = true;
    this.footerCountEl.hidden = false;
    this.footerExecBarEl.hidden = false;

    const savedCount = this.getDrafts().length;
    const activeEditorTrimmed = this.getActiveEditorText().trim();
    const hasFeedback = savedCount > 0 || activeEditorTrimmed.length > 0;
    const effectiveCount =
      savedCount + (this.activeEditor?.mode === "new" && activeEditorTrimmed.length > 0 ? 1 : 0);
    const countLabel =
      effectiveCount === 0
        ? "Hover a section or press C to comment"
        : `${effectiveCount} ${effectiveCount === 1 ? "comment" : "comments"}`;

    setTextIfChanged(this.footerCountEl, countLabel);
    this.feedbackBtnEl.disabled = this.busy || !hasFeedback;

    const execModel = this.getExecModel();
    setTextIfChanged(this.modelLabelEl, execModel.label);
    if (execModel.isAgentModeOverride) {
      this.modelTagEl.hidden = false;
      if (this.modelTagEl.className !== "sag-plan-model-tag") {
        this.modelTagEl.className = "sag-plan-model-tag";
      }
      setTextIfChanged(this.modelTagEl, "agent mode");
    } else if (!execModel.toolsEnabled) {
      this.modelTagEl.hidden = false;
      if (this.modelTagEl.className !== "sag-plan-model-tag is-warn") {
        this.modelTagEl.className = "sag-plan-model-tag is-warn";
      }
      setTextIfChanged(this.modelTagEl, "Tools off");
    } else {
      this.modelTagEl.hidden = true;
    }

    const nextModelBtnClass = `btn btn-sm btn-outline-secondary sag-plan-model-btn${execModel.toolsEnabled ? "" : " is-warn"}`;
    if (this.modelBtnEl.className !== nextModelBtnClass) {
      this.modelBtnEl.className = nextModelBtnClass;
    }
    const nextModelTitle = execModel.toolsEnabled
      ? `Execute plan with ${execModel.label} (click to change)`
      : `${execModel.label} has tools disabled; choose a tool-enabled model to execute`;
    if (this.modelBtnEl.title !== nextModelTitle) {
      this.modelBtnEl.title = nextModelTitle;
    }
    this.modelBtnEl.disabled = this.busy;

    const nextProceedTitle =
      effectiveCount > 0
        ? `Switch to agent mode (${execModel.label}) and implement with your comments as binding notes`
        : `Switch to agent mode (${execModel.label}) and implement this plan`;
    if (this.proceedBtnEl.title !== nextProceedTitle) {
      this.proceedBtnEl.title = nextProceedTitle;
    }
    this.proceedBtnEl.disabled = this.busy;
  }
}
