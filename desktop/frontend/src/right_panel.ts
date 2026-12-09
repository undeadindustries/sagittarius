import { clearNode, el } from "./dom.ts";
import { renderEntryIcon, renderPanelIcon, type PanelIconName } from "./file_icons.ts";
import {
  DEFAULT_COMPACT_PANE_PX,
  DEFAULT_TREE_COL_PX,
  MIN_COMPACT_PANE_PX,
  MIN_EDITOR_PANE_PX,
  MIN_TREE_COL_PX,
  PANE_KEYBOARD_STEP_PX,
  clampPanelWidthForTier,
  clampTreeColumnWidth,
  maxDockedPaneWidth,
  panelDisplayMode,
  rightPanelGridColumns,
  shouldShowContentColumn,
  type PanelDisplayMode,
} from "./panel_layout.ts";
import {
  CHANGES_TAB_ID,
  FILES_TAB_ID,
  PanelTabStore,
  TERMINAL_TAB_ID,
  baseNameOfRel,
  buildBreadcrumbs,
  fileTabId,
  type PanelTabDescriptor,
} from "./panel_tabs.ts";
import { openRowMenu, type RowMenuItem } from "./rowmenu.ts";

/** Body controller mounted inside a kept-alive right-panel tab panel. */
export interface PanelBodyTab {
  id: string;
  title: string;
  render(container: HTMLElement): void;
  refresh?(): void;
  onActivate?(): void;
  onDeactivate?(): void;
  /** Optional guard called before user-initiated tab close (e.g. unsaved buffer prompt). */
  canClose?(): Promise<boolean>;
  dispose?(): void;
}

export interface RightPanelPersistedSlice {
  collapsed: boolean;
  compactWidth: number;
  editorWidth: number;
  treeWidth: number;
  treeHidden: boolean;
}

export interface RightPanelCallbacks {
  isMac: boolean;
  onGeometryChange?: ((slice: RightPanelPersistedSlice) => void) | undefined;
  onVisibilityChange?: ((open: boolean) => void) | undefined;
  onTabsChange?: ((openFilePaths: string[], activeTabId: string) => void) | undefined;
  onTabDisposed?: ((id: string, ctrl: PanelBodyTab | undefined) => void) | undefined;
  onPlanTabsChange?: ((openPlanIds: readonly string[], activePlanId: string | null) => void) | undefined;
  onRequestQuickOpen?: (() => void) | undefined;
  onRequestNewFile?: ((parentDirRel: string) => void) | undefined;
  onOpenRecentFile?: ((relPath: string, pin: boolean) => void) | undefined;
  onRevealInTree?: ((relPath: string) => void) | undefined;
  onCopyActivePath?: ((relative: boolean) => void) | undefined;
  onToggleWordWrap?: (() => void) | undefined;
  onOpenRecentlyDeleted?: (() => void) | undefined;
  onRefreshWorkspace?: (() => void) | undefined;
}

function safeDomId(raw: string): string {
  return raw.replace(/[^a-zA-Z0-9_-]/g, "_");
}

function iconBtn(
  icon: PanelIconName,
  className: string,
  label: string,
  onClick: (ev: MouseEvent) => void,
  iconSize = 15,
): HTMLButtonElement {
  const b = el(
    "button",
    {
      className,
      title: label,
      attrs: { type: "button", "aria-label": label },
    },
    [renderPanelIcon(icon, iconSize)],
  );
  b.addEventListener("click", onClick);
  return b;
}

/**
 * Cursor-style collapsible right panel housing the Files explorer, kept-alive
 * file/plan tabs, navigation bar, and Changes/Terminal surfaces.
 */
export class RightPanel {
  private readonly shell: HTMLElement;
  private readonly cb: RightPanelCallbacks;
  private readonly tabStore = new PanelTabStore();
  private readonly controllers = new Map<string, PanelBodyTab>();
  private readonly bodyContainers = new Map<string, HTMLDivElement>();
  private changesController: PanelBodyTab | null = null;
  private terminalController: PanelBodyTab | null = null;
  private lastActivatedTabId: string | null = null;

  private readonly railEl: HTMLElement;
  private readonly railPlanSlot: HTMLDivElement;
  private readonly railChangesBadge: HTMLSpanElement;
  private readonly backdropEl: HTMLDivElement;
  private readonly outerSplitterEl: HTMLDivElement;
  private readonly panelEl: HTMLElement;
  private readonly tabListEl: HTMLDivElement;
  private readonly maxBtn: HTMLButtonElement;
  private readonly backBtn: HTMLButtonElement;
  private readonly forwardBtn: HTMLButtonElement;
  private readonly breadcrumbEl: HTMLElement;
  private readonly treeToggleBtn: HTMLButtonElement;
  private readonly moreBtn: HTMLButtonElement;
  private readonly contentHostEl: HTMLDivElement;
  private readonly innerSplitterEl: HTMLDivElement;
  private readonly treeColumnEl: HTMLDivElement;
  private readonly liveAnnounceEl: HTMLDivElement;

  private readonly filesHomeEl: HTMLDivElement;
  private readonly recentsListEl: HTMLDivElement;

  private collapsed = true;
  private lastReportedOpen = false;
  private maximized = false;
  private compactWidth = DEFAULT_COMPACT_PANE_PX;
  private editorWidth = 0;
  private treeWidth = DEFAULT_TREE_COL_PX;
  private treeHidden = false;
  private displayMode: PanelDisplayMode = "rail";

  private workspaceLabel = "Files";
  private recents: string[] = [];
  private fsSupported = true;

  constructor(
    shell: HTMLElement,
    cb: RightPanelCallbacks,
    initial?: { [K in keyof RightPanelPersistedSlice]?: RightPanelPersistedSlice[K] | undefined },
  ) {
    this.shell = shell;
    this.cb = cb;

    if (initial) {
      if (typeof initial.collapsed === "boolean") this.collapsed = initial.collapsed;
      if (initial.compactWidth && initial.compactWidth > 0) this.compactWidth = initial.compactWidth;
      if (initial.editorWidth && initial.editorWidth > 0) this.editorWidth = initial.editorWidth;
      if (initial.treeWidth && initial.treeWidth > 0) this.treeWidth = initial.treeWidth;
      if (typeof initial.treeHidden === "boolean") this.treeHidden = initial.treeHidden;
    }

    const modToggle = cb.isMac ? "⌥⌘B" : "Ctrl+Alt+B";
    const modFiles = cb.isMac ? "⇧⌘E" : "Ctrl+Shift+E";
    const modChanges = cb.isMac ? "⇧⌘G" : "Ctrl+Shift+G";
    const modQuick = cb.isMac ? "⌘P" : "Ctrl+P";

    // 1. Collapsed right rail (44px).
    this.railPlanSlot = el("div", { className: "sag-rail-plan-slot" });
    this.railChangesBadge = el("span", {
      className: "sag-rail-badge",
      attrs: { hidden: "", "aria-hidden": "true" },
    });
    const changesRailBtn = iconBtn("changes", "sag-rail-btn sag-rail-changes-btn", `Changes (${modChanges})`, () => {
      this.openSurfaceTab(CHANGES_TAB_ID);
    });
    changesRailBtn.appendChild(this.railChangesBadge);
    const railPill = el("div", { className: "sag-right-rail-pill sag-no-drag" }, [
      iconBtn("expand-left", "sag-rail-btn", `Expand Right Panel (${modToggle})`, () => {
        this.setCollapsed(false);
      }),
      iconBtn("files", "sag-rail-btn", `Files (${modFiles})`, () => {
        this.openSurfaceTab(FILES_TAB_ID);
      }),
      changesRailBtn,
      iconBtn("terminal", "sag-rail-btn", "Terminal (Ctrl+`)", () => {
        this.openSurfaceTab(TERMINAL_TAB_ID);
      }),
      this.railPlanSlot,
    ]);
    this.railEl = el(
      "aside",
      {
        className: "sag-right-rail sag-titlebar-drag",
        attrs: { "aria-label": "Right panel rail" },
      },
      [railPill],
    );

    // 2. Drawer backdrop + outer splitter.
    this.backdropEl = el("div", {
      className: "sag-doc-backdrop",
      attrs: { hidden: "" },
    });
    this.backdropEl.addEventListener("click", () => this.setCollapsed(true));

    this.outerSplitterEl = el("div", {
      className: "sag-pane-splitter",
      attrs: {
        role: "separator",
        "aria-orientation": "vertical",
        "aria-label": "Resize right panel",
        tabindex: "0",
        hidden: "",
      },
    });
    this.wireOuterSplitter();

    // 3. Expanded panel header (tab strip + + button + maximize + collapse).
    this.tabListEl = el("div", {
      className: "sag-rpanel-tabs sag-no-drag",
      attrs: { role: "tablist", "aria-label": "Right panel tabs" },
    });
    this.wireTabListKeyboard();

    const plusBtn = iconBtn("plus", "sag-rpanel-icon-btn sag-no-drag", "Open panel tab", (ev) => {
      ev.stopPropagation();
      const items: RowMenuItem[] = [
        { label: "Files", onSelect: () => this.openSurfaceTab(FILES_TAB_ID) },
        { label: `Quick Open (${modQuick})`, onSelect: () => this.cb.onRequestQuickOpen?.() },
        { label: "Changes", onSelect: () => this.openSurfaceTab(CHANGES_TAB_ID) },
        { label: "Terminal", onSelect: () => this.openSurfaceTab(TERMINAL_TAB_ID) },
      ];
      openRowMenu(plusBtn, items);
    }, 14);

    this.maxBtn = iconBtn("maximize", "sag-rpanel-icon-btn", "Maximize panel", () => {
      this.toggleMaximize();
    }, 14);
    const collapseBtn = iconBtn(
      "collapse-right",
      "sag-rpanel-icon-btn",
      `Collapse Right Panel (${modToggle})`,
      () => this.setCollapsed(true),
      15,
    );

    const headerRow = el("header", { className: "sag-rpanel-header sag-titlebar-drag" }, [
      el("div", { className: "sag-rpanel-tabs-wrap" }, [this.tabListEl, plusBtn]),
      el("div", { className: "sag-rpanel-window-actions sag-no-drag" }, [
        this.maxBtn,
        collapseBtn,
      ]),
    ]);
    headerRow.addEventListener("dblclick", (ev) => {
      if (ev.target === headerRow) {
        this.toggleMaximize();
      }
    });

    // 4. Navigation & breadcrumb bar.
    this.backBtn = iconBtn("arrow-left", "sag-rpanel-icon-btn", "Navigate back", () => {
      const id = this.tabStore.goBack();
      if (id) this.afterTabStoreMutation();
    }, 14);
    this.forwardBtn = iconBtn("arrow-right", "sag-rpanel-icon-btn", "Navigate forward", () => {
      const id = this.tabStore.goForward();
      if (id) this.afterTabStoreMutation();
    }, 14);

    this.breadcrumbEl = el("nav", {
      className: "sag-rpanel-breadcrumbs",
      attrs: { "aria-label": "File path" },
    });

    const refreshBtn = iconBtn("refresh", "sag-rpanel-icon-btn", "Refresh", () => {
      const cur = this.controllers.get(this.tabStore.getActiveId());
      cur?.refresh?.();
      this.cb.onRefreshWorkspace?.();
    }, 14);

    this.moreBtn = iconBtn("more", "sag-rpanel-icon-btn", "Panel options", (ev) => {
      ev.stopPropagation();
      this.openMoreMenu();
    }, 14);

    const searchBtn = iconBtn(
      "search",
      "sag-rpanel-icon-btn",
      `Quick Open (${modQuick})`,
      () => this.cb.onRequestQuickOpen?.(),
      14,
    );

    this.treeToggleBtn = iconBtn(
      "toggle-tree",
      "sag-rpanel-icon-btn",
      "Toggle file tree sidebar",
      () => {
        this.treeHidden = !this.treeHidden;
        this.syncLayout();
        this.emitGeometry();
      },
      14,
    );

    const navBar = el("div", { className: "sag-rpanel-navbar" }, [
      el("div", { className: "sag-rpanel-nav-left" }, [
        this.backBtn,
        this.forwardBtn,
        this.breadcrumbEl,
      ]),
      el("div", { className: "sag-rpanel-nav-right" }, [
        refreshBtn,
        this.moreBtn,
        searchBtn,
        this.treeToggleBtn,
      ]),
    ]);

    // 5. Split body: [contentHostEl] [innerSplitterEl] [treeColumnEl].
    this.contentHostEl = el("div", { className: "sag-rpanel-content-host" });
    this.innerSplitterEl = el("div", {
      className: "sag-rpanel-tree-splitter",
      attrs: {
        role: "separator",
        "aria-orientation": "vertical",
        "aria-label": "Resize file tree column",
        tabindex: "0",
      },
    });
    this.wireInnerSplitter();

    this.treeColumnEl = el("div", { className: "sag-rpanel-tree-col" });
    this.renderInitialTreePlaceholder();

    this.recentsListEl = el("div", { className: "sag-files-home-recents-list" });
    this.filesHomeEl = this.buildFilesHomeElement(modQuick);
    this.mountBuiltInHomeController();

    this.liveAnnounceEl = el("div", {
      className: "visually-hidden",
      attrs: { role: "status", "aria-live": "polite" },
    });

    const bodySplit = el("div", { className: "sag-rpanel-body" }, [
      this.contentHostEl,
      this.innerSplitterEl,
      this.treeColumnEl,
    ]);

    this.panelEl = el(
      "aside",
      {
        className: "sag-right-panel",
        attrs: {
          role: "complementary",
          "aria-label": "Workspace files and tools",
          tabindex: "-1",
          hidden: "",
        },
      },
      [headerRow, navBar, bodySplit, this.liveAnnounceEl],
    );

    this.shell.append(this.railEl, this.backdropEl, this.outerSplitterEl, this.panelEl);
    window.addEventListener("resize", () => this.syncLayout());

    this.lastReportedOpen = !this.collapsed;
    this.renderTabsAndActiveBody();
    this.syncLayout();
  }

  public getElement(): HTMLElement {
    return this.panelEl;
  }

  public getTreeSlot(): HTMLDivElement {
    return this.treeColumnEl;
  }

  public isCollapsed(): boolean {
    return this.collapsed;
  }

  public isOpen(): boolean {
    return !this.collapsed;
  }

  public containsFocus(): boolean {
    const active = document.activeElement;
    return active instanceof Node && this.panelEl.contains(active);
  }

  public announce(message: string): void {
    this.liveAnnounceEl.textContent = message;
  }

  public getPersistedSlice(): RightPanelPersistedSlice {
    return {
      collapsed: this.collapsed,
      compactWidth: this.compactWidth,
      editorWidth: this.editorWidth,
      treeWidth: this.treeWidth,
      treeHidden: this.treeHidden,
    };
  }

  public applyPersistedSlice(
    slice: { [K in keyof RightPanelPersistedSlice]?: RightPanelPersistedSlice[K] | undefined },
  ): void {
    if (typeof slice.collapsed === "boolean") this.collapsed = slice.collapsed;
    if (slice.compactWidth && slice.compactWidth > 0) this.compactWidth = slice.compactWidth;
    if (slice.editorWidth && slice.editorWidth > 0) this.editorWidth = slice.editorWidth;
    if (slice.treeWidth && slice.treeWidth > 0) this.treeWidth = slice.treeWidth;
    if (typeof slice.treeHidden === "boolean") this.treeHidden = slice.treeHidden;
    this.syncLayout();
  }

  public setWorkspaceMeta(label: string, recents: readonly string[], fsSupported: boolean): void {
    this.workspaceLabel = label || "Files";
    this.recents = [...recents];
    this.fsSupported = fsSupported;
    this.renderRecentsList();
    this.renderBreadcrumbs();
  }

  public setCollapsed(next: boolean, focusPanel = false): void {
    if (this.collapsed === next) {
      if (!next && focusPanel) {
        this.panelEl.focus({ preventScroll: true });
      }
      return;
    }
    this.collapsed = next;
    if (next) {
      this.maximized = false;
      if (this.lastActivatedTabId) {
        this.controllers.get(this.lastActivatedTabId)?.onDeactivate?.();
        this.lastActivatedTabId = null;
      }
      this.syncLayout();
    } else {
      // Un-hide panel and content host before rendering/activating tabs so
      // controllers (e.g. xterm FitAddon / focus) observe live dimensions.
      this.syncLayout();
      this.renderTabsAndActiveBody();
    }
    this.emitGeometry();
    if (!next && focusPanel && !this.panelEl.contains(document.activeElement)) {
      this.panelEl.focus({ preventScroll: true });
    }
  }

  public setTreeHidden(hidden: boolean): void {
    if (this.treeHidden === hidden) return;
    this.treeHidden = hidden;
    this.syncLayout();
    this.emitGeometry();
  }

  public toggleCollapsed(): void {
    this.setCollapsed(!this.collapsed, this.collapsed);
  }

  public toggleMaximize(): void {
    if (this.collapsed) {
      this.collapsed = false;
      this.maximized = true;
    } else {
      this.maximized = !this.maximized;
    }
    this.syncLayout();
  }

  /** Registers the live Changes tab controller. */
  public setChangesController(ctrl: PanelBodyTab): void {
    this.changesController = ctrl;
    this.controllers.set(CHANGES_TAB_ID, ctrl);
  }

  /** Registers the live Terminal tab controller. */
  public setTerminalController(ctrl: PanelBodyTab): void {
    this.terminalController = ctrl;
    this.controllers.set(TERMINAL_TAB_ID, ctrl);
  }

  /** Updates the pending-file badge on the collapsed rail's Changes icon. */
  public setChangesBadgeCount(count: number): void {
    if (count > 0) {
      this.railChangesBadge.textContent = count > 99 ? "99+" : String(count);
      this.railChangesBadge.hidden = false;
    } else {
      this.railChangesBadge.textContent = "";
      this.railChangesBadge.hidden = true;
    }
  }

  /** Expands the panel and activates `Files`, `Changes`, or `Terminal`. */
  public openSurfaceTab(tabId: typeof FILES_TAB_ID | typeof CHANGES_TAB_ID | typeof TERMINAL_TAB_ID): void {
    if (tabId === CHANGES_TAB_ID && !this.tabStore.findTab(CHANGES_TAB_ID)) {
      if (!this.changesController) return;
      this.controllers.set(CHANGES_TAB_ID, this.changesController);
      this.tabStore.openTab({
        id: CHANGES_TAB_ID,
        kind: "changes",
        title: "Changes",
        closable: true,
      });
    } else if (tabId === TERMINAL_TAB_ID && !this.tabStore.findTab(TERMINAL_TAB_ID)) {
      if (!this.terminalController) return;
      this.controllers.set(TERMINAL_TAB_ID, this.terminalController);
      this.tabStore.openTab({
        id: TERMINAL_TAB_ID,
        kind: "terminal",
        title: "Terminal",
        closable: true,
      });
    } else {
      this.tabStore.activate(tabId);
    }
    this.collapsed = false;
    this.afterTabStoreMutation();
  }

  /**
   * Opens or focuses a custom body tab (such as `PlanViewerTab` or a file
   * viewer/editor tab), keeping existing tab DOM containers alive.
   */
  public openBodyTab(
    desc: PanelTabDescriptor,
    controller: PanelBodyTab,
    focusPanel = true,
  ): void {
    const existing = this.controllers.get(desc.id);
    if (existing && existing !== controller) {
      existing.dispose?.();
      this.removeBodyContainer(desc.id);
    }
    this.controllers.set(desc.id, controller);
    const { evictedTabId } = this.tabStore.openTab(desc);
    if (evictedTabId && evictedTabId !== desc.id) {
      this.disposeTabController(evictedTabId);
    }
    this.collapsed = false;
    this.afterTabStoreMutation();
    if (focusPanel) {
      this.panelEl.focus({ preventScroll: true });
    }
  }

  public pinTab(id: string): void {
    if (this.tabStore.pinTab(id)) {
      this.renderTabsAndActiveBody();
      this.emitTabs();
    }
  }

  public setTabDirty(id: string, dirty: boolean): void {
    if (this.tabStore.setTabDirty(id, dirty)) {
      this.renderTabsAndActiveBody();
      this.emitTabs();
    }
  }

  public setTabRestored(id: string, restored: boolean): void {
    if (this.tabStore.setTabRestored(id, restored)) {
      this.renderTabsAndActiveBody();
    }
  }

  /** Closes a tab immediately without prompting canClose() (used after explicit Discard). */
  public forceCloseTab(id: string): void {
    const desc = this.tabStore.findTab(id);
    if (!desc || !desc.closable) return;
    this.disposeTabController(id);
    this.tabStore.closeTab(id);
    this.afterTabStoreMutation();
  }

  public setTabDeleted(id: string, deleted: boolean): void {
    if (this.tabStore.setTabDeleted(id, deleted)) {
      this.renderTabsAndActiveBody();
    }
  }

  public getActiveTabId(): string {
    return this.tabStore.getActiveId();
  }

  public getActiveTab(): PanelTabDescriptor {
    return this.tabStore.getActiveTab();
  }

  public getController(id: string): PanelBodyTab | undefined {
    return this.controllers.get(id);
  }

  public getControllers(): ReadonlyMap<string, PanelBodyTab> {
    return this.controllers;
  }

  public navigateBack(): void {
    if (this.tabStore.goBack()) {
      this.afterTabStoreMutation();
    }
  }

  public navigateForward(): void {
    if (this.tabStore.goForward()) {
      this.afterTabStoreMutation();
    }
  }

  /** Closes a tab after running its optional `canClose()` unsaved-changes guard. */
  public async requestCloseTab(id?: string): Promise<boolean> {
    const targetId = id ?? this.tabStore.getActiveId();
    const desc = this.tabStore.findTab(targetId);
    if (!desc || !desc.closable) return false;

    const ctrl = this.controllers.get(targetId);
    if (ctrl?.canClose) {
      const ok = await ctrl.canClose();
      if (!ok) return false;
    }
    this.disposeTabController(targetId);
    this.tabStore.closeTab(targetId);
    this.afterTabStoreMutation();
    return true;
  }

  /**
   * Swaps session-scoped `plan:*` tabs when activating a different chat session
   * while preserving open `file:*` tabs in the same workspace.
   */
  public replacePlanTabs(
    planControllers: readonly (PanelBodyTab & { path: string })[],
    preferredActiveId: string | null,
    autoExpandIfActivePlan: boolean,
  ): void {
    const descriptors: PanelTabDescriptor[] = planControllers.map((pc) => ({
      id: pc.id,
      kind: "plan",
      title: pc.title,
      path: pc.path,
      closable: true,
    }));
    const removed = this.tabStore.replacePlanTabs(descriptors, preferredActiveId);
    for (const oldId of removed) {
      // Do not call pc.dispose() on session swap if workspace.ts retains PlanViewerTab
      // in sessionDocTabs, only detach its wrapper container cleanly.
      const ctrl = this.controllers.get(oldId);
      ctrl?.dispose?.();
      this.controllers.delete(oldId);
      this.removeBodyContainer(oldId);
    }
    for (const pc of planControllers) {
      const prev = this.controllers.get(pc.id);
      if (prev && prev !== pc) {
        prev.dispose?.();
        this.removeBodyContainer(pc.id);
      }
      this.controllers.set(pc.id, pc);
    }
    if (autoExpandIfActivePlan && preferredActiveId?.startsWith("plan:")) {
      this.collapsed = false;
    }
    this.renderRailPlanIcons();
    this.renderTabsAndActiveBody();
    this.syncLayout();
  }

  /**
   * Replaces workspace-scoped `file:*` tabs on workspace switch, delegating
   * controller creation for restored paths to `buildFileController`.
   */
  public replaceWorkspaceFileTabs(
    filePaths: readonly string[],
    preferredActiveTab: string | undefined,
    buildFileController?: ((relPath: string) => PanelBodyTab) | undefined,
    options?: { disposeRemoved?: boolean },
  ): void {
    const disposeRemoved = options?.disposeRemoved ?? true;
    const removed = this.tabStore.replaceWorkspaceFileTabs(filePaths, preferredActiveTab);
    for (const id of removed) {
      if (disposeRemoved) {
        this.disposeTabController(id);
      } else {
        this.controllers.delete(id);
        this.removeBodyContainer(id);
      }
    }
    if (buildFileController) {
      for (const rel of filePaths) {
        const id = fileTabId(rel);
        const nextCtrl = buildFileController(rel);
        const prev = this.controllers.get(id);
        if (prev && prev !== nextCtrl) {
          if (disposeRemoved) {
            prev.dispose?.();
          }
          this.removeBodyContainer(id);
        }
        this.controllers.set(id, nextCtrl);
      }
    }
    this.renderTabsAndActiveBody();
    this.syncLayout();
  }

  /** Remaps open `file:*` tabs and kept-alive containers when a path is renamed/moved. */
  public remapPaths(fromRel: string, toRel: string): void {
    const prefix = `${fromRel}/`;
    const movingSourceIds = new Set<string>();
    const targetDestIds = new Set<string>();
    for (const tab of this.tabStore.getTabs()) {
      if (tab.kind !== "file" || !tab.path) continue;
      if (tab.path === fromRel) {
        movingSourceIds.add(tab.id);
        targetDestIds.add(fileTabId(toRel));
      } else if (tab.path.startsWith(prefix)) {
        movingSourceIds.add(tab.id);
        targetDestIds.add(fileTabId(`${toRel}/${tab.path.slice(prefix.length)}`));
      }
    }
    for (const destId of targetDestIds) {
      if (!movingSourceIds.has(destId) && this.controllers.has(destId)) {
        const destTab = this.tabStore.getTabs().find((t) => t.id === destId);
        if (!destTab?.dirty) {
          this.disposeTabController(destId);
        }
      }
    }

    const remapped = this.tabStore.remapPaths(fromRel, toRel);
    if (remapped.length === 0) return;
    for (const { oldId, newId, newPath } of remapped) {
      const ctrl = this.controllers.get(oldId);
      if (ctrl) {
        ctrl.id = newId;
        ctrl.title = baseNameOfRel(newPath);
        if (oldId !== newId) {
          this.controllers.delete(oldId);
        }
        this.controllers.set(newId, ctrl);
      }
      const box = this.bodyContainers.get(oldId);
      if (box) {
        if (oldId !== newId) {
          this.bodyContainers.delete(oldId);
        }
        box.id = `rpanel-body-${safeDomId(newId)}`;
        box.setAttribute("aria-labelledby", `rpanel-tab-${safeDomId(newId)}`);
        this.bodyContainers.set(newId, box);
      }
    }
    this.renderTabsAndActiveBody();
    this.emitTabs();
  }

  /** Handles Escape: un-maximizes first, or closes the slide-over drawer. */
  public handleEscape(): boolean {
    if (this.collapsed) return false;
    if (this.maximized) {
      this.maximized = false;
      this.syncLayout();
      return true;
    }
    if (this.displayMode === "drawer") {
      this.setCollapsed(true);
      return true;
    }
    return false;
  }

  private afterTabStoreMutation(): void {
    this.renderRailPlanIcons();
    this.syncLayout();
    this.renderTabsAndActiveBody();
    this.emitTabs();
    const active = this.tabStore.getActiveTab();
    const openPlanIds = this.tabStore
      .getTabs()
      .filter((t) => t.kind === "plan")
      .map((t) => t.id);
    this.cb.onPlanTabsChange?.(openPlanIds, active.kind === "plan" ? active.id : null);
  }

  private emitGeometry(): void {
    this.cb.onGeometryChange?.(this.getPersistedSlice());
  }

  private emitTabs(): void {
    this.cb.onTabsChange?.(
      this.tabStore.persistedOpenFilePaths(),
      this.tabStore.getActiveId(),
    );
  }

  private disposeTabController(id: string): void {
    const ctrl = this.controllers.get(id);
    if (ctrl) {
      ctrl.dispose?.();
      this.controllers.delete(id);
    }
    this.removeBodyContainer(id);
    this.cb.onTabDisposed?.(id, ctrl);
  }

  private removeBodyContainer(id: string): void {
    const box = this.bodyContainers.get(id);
    if (box) {
      box.remove();
      this.bodyContainers.delete(id);
    }
  }

  private renderRailPlanIcons(): void {
    clearNode(this.railPlanSlot);
    const planTabs = this.tabStore.getTabs().filter((t) => t.kind === "plan");
    for (const pt of planTabs) {
      const b = iconBtn("plan", "sag-rail-btn sag-rail-plan-btn", `Open plan: ${pt.title}`, () => {
        this.tabStore.activate(pt.id);
        this.collapsed = false;
        this.afterTabStoreMutation();
      });
      this.railPlanSlot.appendChild(b);
    }
  }

  private renderTabsAndActiveBody(): void {
    clearNode(this.tabListEl);
    const tabs = this.tabStore.getTabs();
    const activeId = this.tabStore.getActiveId();

    for (const tab of tabs) {
      const isActive = tab.id === activeId;
      const domId = safeDomId(tab.id);
      const tabBtn = el(
        "button",
        {
          id: `rpanel-tab-${domId}`,
          className: [
            "sag-rpanel-tab-btn",
            tab.preview ? "is-preview" : "",
            tab.deleted ? "is-deleted" : "",
          ]
            .filter(Boolean)
            .join(" "),
          title:
            tab.restored && tab.dirty
              ? `${tab.path ?? tab.title} (Restored unsaved changes)`
              : (tab.path ?? tab.title),
          attrs: {
            type: "button",
            role: "tab",
            "aria-selected": isActive ? "true" : "false",
            "aria-controls": `rpanel-body-${domId}`,
            tabindex: isActive ? "0" : "-1",
            "data-tab-id": tab.id,
          },
        },
        [
          this.renderTabIcon(tab),
          el("span", {
            className: "sag-rpanel-tab-label",
            text: tab.deleted ? `${tab.title} (deleted)` : tab.title,
          }),
        ],
      );
      tabBtn.addEventListener("click", () => {
        if (this.tabStore.activate(tab.id)) {
          this.afterTabStoreMutation();
        }
      });
      tabBtn.addEventListener("dblclick", () => {
        if (tab.preview) {
          this.pinTab(tab.id);
        }
      });
      tabBtn.addEventListener("auxclick", (ev) => {
        if (ev.button === 1 && tab.closable) {
          ev.preventDefault();
          void this.requestCloseTab(tab.id);
        }
      });

      const children: HTMLElement[] = [tabBtn];
      if (tab.dirty) {
        const dirtyLabel = tab.restored ? "Restored unsaved changes" : "Unsaved changes";
        children.push(
          el("span", {
            className: "sag-rpanel-dirty-dot",
            title: dirtyLabel,
            attrs: { "aria-label": dirtyLabel },
          }),
        );
      }
      if (tab.closable) {
        const closeBtn = el(
          "button",
          {
            className: "sag-rpanel-tab-close",
            text: "×",
            title: `Close ${tab.title}`,
            attrs: { type: "button", "aria-label": `Close ${tab.title}`, tabindex: "-1" },
          },
        );
        closeBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          void this.requestCloseTab(tab.id);
        });
        children.push(closeBtn);
      }

      const wrap = el(
        "div",
        { className: `sag-rpanel-tab${isActive ? " is-active" : ""}` },
        children,
      );
      this.tabListEl.appendChild(wrap);
    }

    // Mount active tab's body container if needed and hide inactive containers.
    const activeCtrl = this.controllers.get(activeId);
    if (this.collapsed) {
      if (this.lastActivatedTabId) {
        this.controllers.get(this.lastActivatedTabId)?.onDeactivate?.();
        this.lastActivatedTabId = null;
      }
    } else {
      if (this.lastActivatedTabId && this.lastActivatedTabId !== activeId) {
        this.controllers.get(this.lastActivatedTabId)?.onDeactivate?.();
      }
      let justRendered = false;
      if (activeCtrl && !this.bodyContainers.has(activeId)) {
        const domId = safeDomId(activeId);
        const panelBox = el("div", {
          id: `rpanel-body-${domId}`,
          className: "sag-rpanel-tabpanel",
          attrs: {
            role: "tabpanel",
            "aria-labelledby": `rpanel-tab-${domId}`,
          },
        });
        this.bodyContainers.set(activeId, panelBox);
        this.contentHostEl.appendChild(panelBox);
        activeCtrl.render(panelBox);
        justRendered = true;
      }
      for (const [id, box] of this.bodyContainers) {
        box.hidden = id !== activeId;
      }
      if (!justRendered) {
        activeCtrl?.onActivate?.();
      }
      this.lastActivatedTabId = activeId;
    }

    this.backBtn.disabled = !this.tabStore.canGoBack();
    this.forwardBtn.disabled = !this.tabStore.canGoForward();
    this.renderBreadcrumbs();
  }

  private renderTabIcon(tab: PanelTabDescriptor): Node {
    switch (tab.kind) {
      case "file":
        return renderEntryIcon(tab.title, "file");
      case "plan":
        return renderPanelIcon("plan", 13);
      case "changes":
        return renderPanelIcon("changes", 13);
      case "terminal":
        return renderPanelIcon("terminal", 13);
      case "files":
      default:
        return renderPanelIcon("files", 13);
    }
  }

  private renderBreadcrumbs(): void {
    clearNode(this.breadcrumbEl);
    const active = this.tabStore.getActiveTab();
    const segs = buildBreadcrumbs(active, this.workspaceLabel);
    segs.forEach((seg, idx) => {
      if (idx > 0) {
        this.breadcrumbEl.appendChild(
          el("span", { className: "sag-breadcrumb-sep", text: "›", attrs: { "aria-hidden": "true" } }),
        );
      }
      if (seg.dirPath !== undefined && !seg.isCurrent) {
        const dirPath = seg.dirPath;
        const crumbBtn = el("button", {
          className: "sag-breadcrumb-btn",
          text: seg.label,
          title: dirPath || this.workspaceLabel,
          attrs: { type: "button" },
        });
        crumbBtn.addEventListener("click", () => {
          this.cb.onRevealInTree?.(dirPath);
        });
        this.breadcrumbEl.appendChild(crumbBtn);
      } else {
        this.breadcrumbEl.appendChild(
          el("span", {
            className: "sag-breadcrumb-current",
            text: seg.label,
            attrs: seg.isCurrent ? { "aria-current": "page" } : {},
          }),
        );
      }
    });
  }

  private measureSidebarWidth(): number {
    const nav = this.shell.firstElementChild;
    if (nav instanceof HTMLElement) {
      const w = nav.getBoundingClientRect().width;
      if (w > 0) return Math.ceil(w);
    }
    return 296;
  }

  public syncLayout(): void {
    const shellW = this.shell.clientWidth || window.innerWidth;
    const sidebarW = this.measureSidebarWidth();
    const tier = this.tabStore.isEditorTierActive() ? "editor" : "compact";
    const desired = tier === "editor" ? this.editorWidth : this.compactWidth;
    const minPx = tier === "editor" ? MIN_EDITOR_PANE_PX : MIN_COMPACT_PANE_PX;
    const maxPx = maxDockedPaneWidth(shellW, minPx, sidebarW);
    const clampedPaneW = clampPanelWidthForTier(desired, shellW, tier, sidebarW);

    const mode = panelDisplayMode(this.collapsed, this.maximized, shellW, minPx, sidebarW);
    this.displayMode = mode;

    this.shell.style.setProperty("--sag-pane-w", `${clampedPaneW}px`);
    this.shell.style.gridTemplateColumns = rightPanelGridColumns(mode, clampedPaneW);
    this.shell.setAttribute("data-pane", mode);

    const panelVisible = mode !== "rail";
    // Keep rail visible in rail mode and underneath drawer mode so layout stays steady.
    this.railEl.hidden = mode === "open" || mode === "max";
    this.panelEl.hidden = !panelVisible;
    this.outerSplitterEl.hidden = mode !== "open";
    this.backdropEl.hidden = mode !== "drawer";

    this.outerSplitterEl.setAttribute("aria-valuemin", String(minPx));
    this.outerSplitterEl.setAttribute("aria-valuemax", String(maxPx));
    this.outerSplitterEl.setAttribute("aria-valuenow", String(clampedPaneW));

    clearNode(this.maxBtn);
    this.maxBtn.appendChild(renderPanelIcon(this.maximized ? "restore" : "maximize", 14));
    const maxLabel = this.maximized ? "Restore split view" : "Maximize panel";
    this.maxBtn.title = maxLabel;
    this.maxBtn.setAttribute("aria-label", maxLabel);

    // Split content vs right-hand tree column inside the panel.
    const activeKind = this.tabStore.getActiveTab().kind;
    const effectiveW = this.maximized
      ? Math.max(clampedPaneW, shellW - 296)
      : clampedPaneW;
    const showContent = shouldShowContentColumn(activeKind, effectiveW, this.maximized);
    const showTree = !showContent || !this.treeHidden;

    this.contentHostEl.hidden = !showContent;
    this.treeColumnEl.hidden = !showTree;
    this.innerSplitterEl.hidden = !(showContent && showTree);
    this.treeToggleBtn.hidden = !showContent;
    this.treeToggleBtn.classList.toggle("is-active", showTree);

    if (showContent && showTree) {
      const clampedTree = clampTreeColumnWidth(this.treeWidth, effectiveW);
      this.treeColumnEl.style.width = `${clampedTree}px`;
      this.treeColumnEl.style.flex = `0 0 ${clampedTree}px`;
      this.innerSplitterEl.setAttribute("aria-valuemin", String(MIN_TREE_COL_PX));
      this.innerSplitterEl.setAttribute(
        "aria-valuemax",
        String(Math.max(MIN_TREE_COL_PX, Math.floor(effectiveW * 0.55))),
      );
      this.innerSplitterEl.setAttribute("aria-valuenow", String(clampedTree));
    } else if (showTree) {
      this.treeColumnEl.style.width = "100%";
      this.treeColumnEl.style.flex = "1 1 auto";
    }

    if (panelVisible !== this.lastReportedOpen) {
      this.lastReportedOpen = panelVisible;
      this.cb.onVisibilityChange?.(panelVisible);
    }
  }

  private wireOuterSplitter(): void {
    let dragging = false;
    let startX = 0;
    let startW = 0;

    this.outerSplitterEl.addEventListener("pointerdown", (ev: PointerEvent) => {
      if (this.displayMode !== "open") return;
      dragging = true;
      startX = ev.clientX;
      startW = this.panelEl.getBoundingClientRect().width || DEFAULT_COMPACT_PANE_PX;
      this.outerSplitterEl.classList.add("is-dragging");
      this.shell.classList.add("sag-is-resizing");
      try {
        this.outerSplitterEl.setPointerCapture(ev.pointerId);
      } catch {
        // Ignore headless environments without pointer capture.
      }
      ev.preventDefault();
    });

    this.outerSplitterEl.addEventListener("pointermove", (ev: PointerEvent) => {
      if (!dragging) return;
      const delta = startX - ev.clientX;
      this.applyUserWidth(startW + delta, false);
    });

    const finish = (ev: PointerEvent) => {
      if (!dragging) return;
      dragging = false;
      this.outerSplitterEl.classList.remove("is-dragging");
      this.shell.classList.remove("sag-is-resizing");
      try {
        this.outerSplitterEl.releasePointerCapture(ev.pointerId);
      } catch {
        // Ignore release errors.
      }
      this.emitGeometry();
    };
    this.outerSplitterEl.addEventListener("pointerup", finish);
    this.outerSplitterEl.addEventListener("pointercancel", finish);

    this.outerSplitterEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      if (this.displayMode !== "open") return;
      const curW = this.panelEl.getBoundingClientRect().width || DEFAULT_COMPACT_PANE_PX;
      if (ev.key === "ArrowLeft") {
        ev.preventDefault();
        this.applyUserWidth(curW + PANE_KEYBOARD_STEP_PX, true);
      } else if (ev.key === "ArrowRight") {
        ev.preventDefault();
        this.applyUserWidth(curW - PANE_KEYBOARD_STEP_PX, true);
      }
    });
  }

  private applyUserWidth(rawPx: number, persist: boolean): void {
    const shellW = this.shell.clientWidth || window.innerWidth;
    const sidebarW = this.measureSidebarWidth();
    const tier = this.tabStore.isEditorTierActive() ? "editor" : "compact";
    const clamped = clampPanelWidthForTier(rawPx, shellW, tier, sidebarW);
    if (tier === "editor") {
      this.editorWidth = clamped;
    } else {
      this.compactWidth = clamped;
    }
    this.syncLayout();
    if (persist) {
      this.emitGeometry();
    }
  }

  private wireInnerSplitter(): void {
    let dragging = false;
    let startX = 0;
    let startTreeW = 0;

    this.innerSplitterEl.addEventListener("pointerdown", (ev: PointerEvent) => {
      dragging = true;
      startX = ev.clientX;
      startTreeW = this.treeColumnEl.getBoundingClientRect().width || this.treeWidth;
      this.innerSplitterEl.classList.add("is-dragging");
      this.shell.classList.add("sag-is-resizing");
      try {
        this.innerSplitterEl.setPointerCapture(ev.pointerId);
      } catch {
        // Ignore headless environments.
      }
      ev.preventDefault();
    });

    this.innerSplitterEl.addEventListener("pointermove", (ev: PointerEvent) => {
      if (!dragging) return;
      // Tree sits to the right of innerSplitterEl, so dragging left widens tree.
      const delta = startX - ev.clientX;
      const panelW = this.panelEl.getBoundingClientRect().width || 600;
      this.treeWidth = clampTreeColumnWidth(startTreeW + delta, panelW);
      this.syncLayout();
    });

    const finish = (ev: PointerEvent) => {
      if (!dragging) return;
      dragging = false;
      this.innerSplitterEl.classList.remove("is-dragging");
      this.shell.classList.remove("sag-is-resizing");
      try {
        this.innerSplitterEl.releasePointerCapture(ev.pointerId);
      } catch {
        // Ignore release errors.
      }
      this.emitGeometry();
    };
    this.innerSplitterEl.addEventListener("pointerup", finish);
    this.innerSplitterEl.addEventListener("pointercancel", finish);

    this.innerSplitterEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      const panelW = this.panelEl.getBoundingClientRect().width || 600;
      if (ev.key === "ArrowLeft") {
        ev.preventDefault();
        this.treeWidth = clampTreeColumnWidth(this.treeWidth + PANE_KEYBOARD_STEP_PX, panelW);
        this.syncLayout();
        this.emitGeometry();
      } else if (ev.key === "ArrowRight") {
        ev.preventDefault();
        this.treeWidth = clampTreeColumnWidth(this.treeWidth - PANE_KEYBOARD_STEP_PX, panelW);
        this.syncLayout();
        this.emitGeometry();
      }
    });
  }

  private wireTabListKeyboard(): void {
    this.tabListEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      const tabs = this.tabStore.getTabs();
      if (tabs.length === 0) return;
      const curIdx = tabs.findIndex((t) => t.id === this.tabStore.getActiveId());
      if (curIdx < 0) return;

      let nextIdx = -1;
      if (ev.key === "ArrowRight") {
        nextIdx = (curIdx + 1) % tabs.length;
      } else if (ev.key === "ArrowLeft") {
        nextIdx = (curIdx - 1 + tabs.length) % tabs.length;
      } else if (ev.key === "Home") {
        nextIdx = 0;
      } else if (ev.key === "End") {
        nextIdx = tabs.length - 1;
      } else if (ev.key === "Delete" || ev.key === "Backspace") {
        const cur = tabs[curIdx];
        if (cur?.closable) {
          ev.preventDefault();
          void this.requestCloseTab(cur.id);
        }
        return;
      }
      if (nextIdx >= 0) {
        const target = tabs[nextIdx];
        if (target) {
          ev.preventDefault();
          this.tabStore.activate(target.id);
          this.afterTabStoreMutation();
          const btnEl = this.tabListEl.querySelector<HTMLElement>(
            `[data-tab-id="${CSS.escape(target.id)}"]`,
          );
          btnEl?.focus({ preventScroll: true });
        }
      }
    });
  }

  private openMoreMenu(): void {
    const active = this.tabStore.getActiveTab();
    const items: RowMenuItem[] = [];
    if (active.path) {
      items.push({
        label: "Reveal in Tree",
        onSelect: () => {
          if (active.path) this.cb.onRevealInTree?.(active.path);
        },
      });
      items.push({
        label: "Copy Path",
        onSelect: () => this.cb.onCopyActivePath?.(false),
      });
      items.push({
        label: "Copy Relative Path",
        onSelect: () => this.cb.onCopyActivePath?.(true),
      });
    }
    items.push({
      label: "Toggle Word Wrap",
      onSelect: () => this.cb.onToggleWordWrap?.(),
    });
    items.push({
      label: "Recently Deleted…",
      onSelect: () => this.cb.onOpenRecentlyDeleted?.(),
    });
    items.push({
      label: "Refresh",
      onSelect: () => {
        const ctrl = this.controllers.get(active.id);
        ctrl?.refresh?.();
        this.cb.onRefreshWorkspace?.();
      },
    });
    openRowMenu(this.moreBtn, items);
  }

  private buildFilesHomeElement(modQuick: string): HTMLDivElement {
    const searchBtn = el(
      "button",
      {
        className: "sag-files-home-search",
        attrs: { type: "button", "aria-label": `Search files and folders (${modQuick})` },
      },
      [
        renderPanelIcon("search", 14),
        el("span", { className: "sag-files-home-search-placeholder", text: "Files, Folders…" }),
        el("kbd", { className: "sag-files-home-kbd", text: modQuick }),
      ],
    );
    searchBtn.addEventListener("click", () => this.cb.onRequestQuickOpen?.());

    const newFileBtn = el(
      "button",
      {
        className: "sag-files-home-action",
        attrs: { type: "button" },
      },
      [renderPanelIcon("new-file", 15), el("span", { text: "New File" })],
    );
    newFileBtn.addEventListener("click", () => this.cb.onRequestNewFile?.(""));

    return el(
      "div",
      {
        className: "sag-files-home",
        attrs: {
          "data-file-drop-target": "",
          "data-fs-path": "",
        },
      },
      [
        el("div", { className: "sag-files-home-inner" }, [
          searchBtn,
          newFileBtn,
          el("div", { className: "sag-files-home-recents" }, [
            el("div", { className: "sag-files-home-section-title", text: "Recents" }),
            this.recentsListEl,
          ]),
        ]),
      ],
    );
  }

  private renderRecentsList(): void {
    clearNode(this.recentsListEl);
    if (!this.fsSupported) {
      this.recentsListEl.appendChild(
        el("p", {
          className: "sag-files-home-empty",
          text: "Update Sagittarius on this host to browse files.",
        }),
      );
      return;
    }
    if (this.recents.length === 0) {
      this.recentsListEl.appendChild(
        el("p", {
          className: "sag-files-home-empty",
          text: "Recently opened files in this workspace appear here.",
        }),
      );
      return;
    }
    for (const rel of this.recents) {
      const name = baseNameOfRel(rel);
      const dir = rel.includes("/") ? rel.slice(0, rel.lastIndexOf("/")) : "";
      const row = el(
        "button",
        {
          className: "sag-files-home-recent-row",
          title: rel,
          attrs: { type: "button" },
        },
        [
          renderEntryIcon(name, "file"),
          el("span", { className: "sag-files-home-recent-name", text: name }),
          ...(dir ? [el("span", { className: "sag-files-home-recent-dir", text: dir })] : []),
        ],
      );
      row.addEventListener("click", () => this.cb.onOpenRecentFile?.(rel, false));
      row.addEventListener("dblclick", () => this.cb.onOpenRecentFile?.(rel, true));
      this.recentsListEl.appendChild(row);
    }
  }

  private mountBuiltInHomeController(): void {
    this.controllers.set(FILES_TAB_ID, {
      id: FILES_TAB_ID,
      title: "Files",
      render: (container) => {
        container.appendChild(this.filesHomeEl);
        this.renderRecentsList();
      },
    });
  }

  private renderInitialTreePlaceholder(): void {
    clearNode(this.treeColumnEl);
    this.treeColumnEl.appendChild(
      el("div", { className: "sag-tree-empty-hint", text: "Open a project to browse files." }),
    );
  }
}
