import {
  DEFAULT_PANE_PX,
  PANE_KEYBOARD_STEP_PX,
  clampPaneWidth,
  paneDisplayMode,
  type PaneDisplayMode,
} from "./doc_pane_layout";
import { btn, clearNode, el } from "./dom";

const WIDTH_STORAGE_KEY = "sag.docPane.width";

export interface DocTab {
  id: string;
  title: string;
  render(body: HTMLElement): void;
  refresh?(): void;
  dispose?(): void;
}

export interface DocPaneOptions {
  shell: HTMLElement;
  onStateChange?: (open: boolean, activeTabId: string | null) => void;
}

function readStoredWidth(): number {
  try {
    const raw = window.localStorage.getItem(WIDTH_STORAGE_KEY);
    if (!raw) return DEFAULT_PANE_PX;
    const parsed = Number.parseInt(raw, 10);
    return Number.isFinite(parsed) && parsed > 0 ? parsed : DEFAULT_PANE_PX;
  } catch {
    return DEFAULT_PANE_PX;
  }
}

function writeStoredWidth(widthPx: number): void {
  try {
    window.localStorage.setItem(WIDTH_STORAGE_KEY, String(Math.round(widthPx)));
  } catch {
    // Ignore storage quota or private-mode failures.
  }
}

/**
 * Generic right-side document pane mounted alongside the transcript in
 * `.sag-shell`. Supports multiple tabs, pointer + keyboard drag resizing,
 * maximize toggle, and automatic overlay drawer mode below 1100 px.
 */
export class DocPane {
  private readonly shell: HTMLElement;
  private readonly onStateChange: ((open: boolean, activeTabId: string | null) => void) | undefined;

  private readonly splitter: HTMLDivElement;
  private readonly backdrop: HTMLDivElement;
  private readonly aside: HTMLElement;
  private readonly tabStrip: HTMLDivElement;
  private readonly refreshBtn: HTMLButtonElement;
  private readonly maxBtn: HTMLButtonElement;
  private readonly body: HTMLDivElement;

  private tabs: DocTab[] = [];
  private activeId: string | null = null;
  private maximized = false;
  private desiredWidth: number;
  private opener: HTMLElement | null = null;
  private mode: PaneDisplayMode = "closed";

  constructor(opts: DocPaneOptions) {
    this.shell = opts.shell;
    this.onStateChange = opts.onStateChange;
    this.desiredWidth = readStoredWidth();

    this.backdrop = el("div", {
      className: "sag-doc-backdrop",
      attrs: { hidden: "" },
    });
    this.backdrop.addEventListener("click", () => this.closeAll());

    this.splitter = el("div", {
      className: "sag-pane-splitter",
      attrs: {
        role: "separator",
        "aria-orientation": "vertical",
        "aria-label": "Resize document pane",
        tabindex: "0",
        hidden: "",
      },
    });
    this.wireSplitter();

    this.tabStrip = el("div", {
      className: "sag-doc-tabs",
      attrs: { role: "tablist", "aria-label": "Open documents" },
    });

    this.refreshBtn = btn(
      "↻",
      "sag-doc-action-btn",
      () => {
        const cur = this.activeTab();
        cur?.refresh?.();
      },
      { title: "Reload document", "aria-label": "Reload document" },
    );

    this.maxBtn = btn(
      "⤢",
      "sag-doc-action-btn",
      () => this.toggleMaximize(),
      { title: "Toggle full width", "aria-label": "Toggle full width" },
    );

    const closeBtn = btn(
      "×",
      "sag-doc-action-btn",
      () => this.closeAll(),
      { title: "Close document pane (Esc)", "aria-label": "Close document pane" },
    );

    const header = el("header", { className: "sag-doc-pane-header sag-titlebar-drag" }, [
      this.tabStrip,
      el("div", { className: "sag-doc-actions sag-no-drag" }, [
        this.refreshBtn,
        this.maxBtn,
        closeBtn,
      ]),
    ]);

    this.body = el("div", { className: "sag-doc-pane-body" });

    this.aside = el(
      "aside",
      {
        className: "sag-doc-pane",
        attrs: {
          role: "complementary",
          "aria-label": "Document viewer",
          tabindex: "-1",
          hidden: "",
        },
      },
      [header, this.body],
    );

    this.shell.appendChild(this.backdrop);
    this.shell.appendChild(this.splitter);
    this.shell.appendChild(this.aside);

    window.addEventListener("resize", () => this.syncLayout());
    this.syncLayout();
  }

  public isOpen(): boolean {
    return this.activeId !== null && this.tabs.length > 0;
  }

  public getActiveTabId(): string | null {
    return this.activeId;
  }

  public getTabs(): readonly DocTab[] {
    return this.tabs;
  }

  /**
   * Opens tab (or focuses + replaces it if a tab with the same id already
   * exists) and moves keyboard focus into the pane.
   */
  public open(tab: DocTab, focusPane = true): void {
    const wasOpen = this.isOpen();
    if (!wasOpen && document.activeElement instanceof HTMLElement) {
      this.opener = document.activeElement;
    }
    const existingIdx = this.tabs.findIndex((t) => t.id === tab.id);
    if (this.activeId && this.activeId !== tab.id) {
      this.activeTab()?.dispose?.();
    }
    if (existingIdx >= 0) {
      this.tabs[existingIdx]?.dispose?.();
      this.tabs[existingIdx] = tab;
    } else {
      this.tabs.push(tab);
    }
    this.activeId = tab.id;
    this.renderHeaderAndBody();
    this.syncLayout();
    this.onStateChange?.(this.isOpen(), this.activeId);
    if (focusPane && !wasOpen) {
      this.aside.focus({ preventScroll: true });
    }
  }

  /**
   * Replaces the current set of tabs when switching sessions, disposing any
   * previously mounted tab cleanly.
   */
  public replaceTabs(tabs: DocTab[], activeId: string | null): void {
    for (const t of this.tabs) {
      t.dispose?.();
    }
    this.tabs = [...tabs];
    if (activeId && this.tabs.some((t) => t.id === activeId)) {
      this.activeId = activeId;
    } else {
      this.activeId = this.tabs[this.tabs.length - 1]?.id ?? null;
    }
    if (this.tabs.length === 0) {
      this.maximized = false;
    }
    this.renderHeaderAndBody();
    this.syncLayout();
    this.onStateChange?.(this.isOpen(), this.activeId);
  }

  /** Closes a single tab by id, or the active tab when id is omitted. */
  public close(id?: string): void {
    const target = id ?? this.activeId;
    if (!target) return;
    const idx = this.tabs.findIndex((t) => t.id === target);
    if (idx < 0) return;
    this.tabs[idx]?.dispose?.();
    this.tabs.splice(idx, 1);
    if (this.activeId === target) {
      const next = this.tabs[Math.min(idx, this.tabs.length - 1)];
      this.activeId = next ? next.id : null;
    }
    if (this.tabs.length === 0) {
      this.maximized = false;
      this.restoreOpenerFocus();
    }
    this.renderHeaderAndBody();
    this.syncLayout();
    this.onStateChange?.(this.isOpen(), this.activeId);
  }

  /** Closes every tab and hides the document pane. */
  public closeAll(): void {
    if (!this.isOpen()) return;
    for (const t of this.tabs) {
      t.dispose?.();
    }
    this.tabs = [];
    this.activeId = null;
    this.maximized = false;
    clearNode(this.body);
    this.renderHeaderAndBody();
    this.syncLayout();
    this.restoreOpenerFocus();
    this.onStateChange?.(false, null);
  }

  public toggleMaximize(): void {
    if (!this.isOpen()) return;
    this.maximized = !this.maximized;
    this.syncLayout();
  }

  public setWidth(px: number): void {
    const shellWidth = this.shell.clientWidth || window.innerWidth;
    this.desiredWidth = clampPaneWidth(px, shellWidth);
    writeStoredWidth(this.desiredWidth);
    this.syncLayout();
  }

  /** Closes the pane on Escape if open and returns true when handled. */
  public handleEscape(): boolean {
    if (!this.isOpen()) {
      return false;
    }
    this.closeAll();
    return true;
  }

  private activeTab(): DocTab | null {
    if (!this.activeId) return null;
    return this.tabs.find((t) => t.id === this.activeId) ?? null;
  }

  private restoreOpenerFocus(): void {
    const target = this.opener;
    this.opener = null;
    if (target && target.isConnected) {
      target.focus({ preventScroll: true });
    }
  }

  private renderHeaderAndBody(): void {
    clearNode(this.tabStrip);
    for (const tab of this.tabs) {
      const isActive = tab.id === this.activeId;
      const selectBtn = btn(
        tab.title,
        "sag-doc-tab-title",
        () => {
          if (this.activeId !== tab.id) {
            this.activeTab()?.dispose?.();
            this.activeId = tab.id;
            this.renderHeaderAndBody();
            this.onStateChange?.(this.isOpen(), this.activeId);
          }
        },
        {
          role: "tab",
          "aria-selected": isActive ? "true" : "false",
          title: tab.title,
        },
      );
      const closeTabBtn = btn(
        "×",
        "sag-doc-tab-close",
        () => this.close(tab.id),
        { "aria-label": `Close ${tab.title}` },
      );
      this.tabStrip.appendChild(
        el(
          "div",
          {
            className: `sag-doc-tab sag-no-drag${isActive ? " is-active" : ""}`,
          },
          [selectBtn, closeTabBtn],
        ),
      );
    }

    const active = this.activeTab();
    this.refreshBtn.hidden = !active?.refresh;
    clearNode(this.body);
    if (active) {
      active.render(this.body);
    }
  }

  private syncLayout(): void {
    const shellWidth = this.shell.clientWidth || window.innerWidth;
    const width = clampPaneWidth(this.desiredWidth, shellWidth);
    const nextMode = paneDisplayMode(this.isOpen(), this.maximized, window.innerWidth);
    this.mode = nextMode;

    this.shell.style.setProperty("--sag-pane-w", `${width}px`);
    this.shell.setAttribute("data-pane", nextMode);

    const open = nextMode !== "closed";
    this.aside.hidden = !open;
    this.splitter.hidden = nextMode !== "open";
    this.backdrop.hidden = nextMode !== "drawer";
    this.maxBtn.textContent = this.maximized ? "⤡" : "⤢";
    this.maxBtn.setAttribute(
      "aria-label",
      this.maximized ? "Restore split view" : "Expand document pane",
    );
    this.maxBtn.title = this.maximized ? "Restore split view" : "Expand document pane";
    this.splitter.setAttribute("aria-valuenow", String(width));
  }

  private wireSplitter(): void {
    let dragging = false;
    let startX = 0;
    let startW = 0;

    this.splitter.addEventListener("pointerdown", (ev: PointerEvent) => {
      if (this.mode !== "open") return;
      dragging = true;
      startX = ev.clientX;
      startW = this.aside.getBoundingClientRect().width || this.desiredWidth;
      this.splitter.classList.add("is-dragging");
      this.shell.classList.add("sag-is-resizing");
      try {
        this.splitter.setPointerCapture(ev.pointerId);
      } catch {
        // Ignore in headless environments without pointer capture.
      }
      ev.preventDefault();
    });

    this.splitter.addEventListener("pointermove", (ev: PointerEvent) => {
      if (!dragging) return;
      const delta = startX - ev.clientX;
      const shellWidth = this.shell.clientWidth || window.innerWidth;
      this.desiredWidth = clampPaneWidth(startW + delta, shellWidth);
      this.shell.style.setProperty("--sag-pane-w", `${this.desiredWidth}px`);
      this.splitter.setAttribute("aria-valuenow", String(this.desiredWidth));
    });

    const finishDrag = (ev: PointerEvent) => {
      if (!dragging) return;
      dragging = false;
      this.splitter.classList.remove("is-dragging");
      this.shell.classList.remove("sag-is-resizing");
      try {
        this.splitter.releasePointerCapture(ev.pointerId);
      } catch {
        // Ignore release errors.
      }
      writeStoredWidth(this.desiredWidth);
    };

    this.splitter.addEventListener("pointerup", finishDrag);
    this.splitter.addEventListener("pointercancel", finishDrag);

    this.splitter.addEventListener("keydown", (ev: KeyboardEvent) => {
      if (this.mode !== "open") return;
      if (ev.key === "ArrowLeft") {
        ev.preventDefault();
        this.setWidth(this.desiredWidth + PANE_KEYBOARD_STEP_PX);
      } else if (ev.key === "ArrowRight") {
        ev.preventDefault();
        this.setWidth(this.desiredWidth - PANE_KEYBOARD_STEP_PX);
      }
    });
  }
}
