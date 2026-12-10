import { clearNode, el } from "./dom.ts";
import { renderEntryIcon, renderPanelIcon, type PanelIconName } from "./file_icons.ts";
import {
  DEFAULT_COMPACT_PANE_PX,
  DEFAULT_SPLIT_RATIO,
  DEFAULT_TREE_COL_PX,
  MAX_SPLIT_RATIO,
  MIN_COMPACT_PANE_PX,
  MIN_EDITOR_PANE_PX,
  MIN_SPLIT_RATIO,
  MIN_TREE_COL_PX,
  PANE_KEYBOARD_STEP_PX,
  SPLITTER_WIDTH_PX,
  canDisplaySplit,
  clampPanelWidthForTier,
  clampSplitRatio,
  clampTreeColumnWidth,
  maxDockedPaneWidth,
  panelDisplayMode,
  rightPanelGridColumns,
  shouldShowContentColumn,
  splitGridColumns,
  type EditorGroupIndex,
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
  isSingletonTabKind,
  type PanelTabDescriptor,
} from "./panel_tabs.ts";
import { openRowMenu, type RowMenuItem } from "./rowmenu.ts";
import type { WorkspaceGroupState } from "./types.ts";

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

export interface RightPanelTabsSnapshot {
  openFilePaths: string[];
  activeTabId: string;
  groups: WorkspaceGroupState[];
  splitRatio: number;
  focusedGroup: EditorGroupIndex;
}

export interface RightPanelCallbacks {
  isMac: boolean;
  onGeometryChange?: ((slice: RightPanelPersistedSlice) => void) | undefined;
  onVisibilityChange?: ((open: boolean) => void) | undefined;
  onTabsChange?: ((snapshot: RightPanelTabsSnapshot) => void) | undefined;
  onTabDisposed?: ((id: string, ctrl: PanelBodyTab | undefined) => void) | undefined;
  onTabMoved?: ((tabId: string, fromGroup: EditorGroupIndex, toGroup: EditorGroupIndex, ctrl: PanelBodyTab) => void) | undefined;
  onPlanTabsChange?: ((openPlanIds: readonly string[], activePlanId: string | null) => void) | undefined;
  onBuildFileController?: ((relPath: string, group: EditorGroupIndex) => PanelBodyTab | null) | undefined;
  onRequestQuickOpen?: (() => void) | undefined;
  onRequestNewFile?: ((parentDirRel: string) => void) | undefined;
  onRequestNewUntitledFile?: (() => void) | undefined;
  onOpenRecentFile?: ((relPath: string, pin: boolean) => void) | undefined;
  onRevealInTree?: ((relPath: string) => void) | undefined;
  onCopyActivePath?: ((relative: boolean) => void) | undefined;
  onToggleWordWrap?: (() => void) | undefined;
  onOpenRecentlyDeleted?: (() => void) | undefined;
  onRefreshWorkspace?: (() => void) | undefined;
}

/** Builds the composite controller/container key for a tab mounted inside a group. */
export function groupControllerKey(group: EditorGroupIndex, tabId: string): string {
  return `${group}:${tabId}`;
}

/** Parses a composite `${group}:${tabId}` controller key back into its parts. */
export function parseGroupControllerKey(
  key: string,
): { group: EditorGroupIndex; tabId: string } | null {
  if (key.startsWith("0:")) {
    return { group: 0, tabId: key.slice(2) };
  }
  if (key.startsWith("1:")) {
    return { group: 1, tabId: key.slice(2) };
  }
  return null;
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

const SPLIT_KEYBOARD_STEP = 0.04;
const TAB_DRAG_MIME = "application/x-sag-rpanel-tab";

/**
 * Cursor-style collapsible right panel housing the Files explorer, up to two
 * side-by-side editor groups with kept-alive file/plan tabs, navigation bar,
 * and Changes/Terminal surfaces.
 */
export class RightPanel {
  private readonly shell: HTMLElement;
  private readonly cb: RightPanelCallbacks;
  private readonly tabStores: [PanelTabStore, PanelTabStore] = [
    new PanelTabStore({ includeFilesHome: true }),
    new PanelTabStore({ includeFilesHome: false }),
  ];
  /** Keyed by `${groupIndex}:${tabId}` so the same file can mount in both groups. */
  private readonly controllers = new Map<string, PanelBodyTab>();
  private readonly bodyContainers = new Map<string, HTMLDivElement>();
  private changesController: PanelBodyTab | null = null;
  private terminalController: PanelBodyTab | null = null;
  private readonly lastActivatedKeys: [string | null, string | null] = [null, null];

  private readonly railEl: HTMLElement;
  private readonly railPlanSlot: HTMLDivElement;
  private readonly railChangesBadge: HTMLSpanElement;
  private readonly backdropEl: HTMLDivElement;
  private readonly outerSplitterEl: HTMLDivElement;
  private readonly panelEl: HTMLElement;
  private readonly groupTabLists: [HTMLDivElement, HTMLDivElement];
  private readonly groupContainers: [HTMLDivElement, HTMLDivElement];
  private readonly groupBodyHosts: [HTMLDivElement, HTMLDivElement];
  private readonly splitDividerEl: HTMLDivElement;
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

  private focusedGroup: EditorGroupIndex = 0;
  private splitRatio = DEFAULT_SPLIT_RATIO;
  private splitVisible = false;
  private draggingTab: { group: EditorGroupIndex; tabId: string } | null = null;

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
    const modSplit = cb.isMac ? "⌘\\" : "Ctrl+\\";
    const modUntitled = cb.isMac ? "⌥⌘N" : "Ctrl+Alt+N";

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

    // 3. Expanded panel header (Group 0 tab strip + + button + maximize + collapse).
    const tabList0 = el("div", {
      className: "sag-rpanel-tabs sag-no-drag",
      attrs: { role: "tablist", "aria-label": "Primary editor group tabs", "data-group-index": "0" },
    });
    const tabList1 = el("div", {
      className: "sag-rpanel-tabs sag-no-drag",
      attrs: { role: "tablist", "aria-label": "Secondary editor group tabs", "data-group-index": "1" },
    });
    this.groupTabLists = [tabList0, tabList1];
    this.wireTabListKeyboard(0);
    this.wireTabListKeyboard(1);
    this.wireTabListDropZone(0);
    this.wireTabListDropZone(1);

    const plusBtn = iconBtn("plus", "sag-rpanel-icon-btn sag-no-drag", "Open panel tab", (ev) => {
      ev.stopPropagation();
      const items: RowMenuItem[] = [
        { label: "New Untitled File", shortcut: modUntitled, onSelect: () => this.cb.onRequestNewUntitledFile?.() },
        { label: "Files", separatorBefore: true, onSelect: () => this.openSurfaceTab(FILES_TAB_ID) },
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
      el("div", { className: "sag-rpanel-tabs-wrap" }, [tabList0, plusBtn]),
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
    tabList0.addEventListener("pointerdown", () => this.setFocusedGroup(0));
    tabList0.addEventListener("focusin", () => this.setFocusedGroup(0));

    // 4. Navigation & breadcrumb bar (targets focused group).
    this.backBtn = iconBtn("arrow-left", "sag-rpanel-icon-btn", "Navigate back", () => {
      this.navigateBack();
    }, 14);
    this.forwardBtn = iconBtn("arrow-right", "sag-rpanel-icon-btn", "Navigate forward", () => {
      this.navigateForward();
    }, 14);

    this.breadcrumbEl = el("nav", {
      className: "sag-rpanel-breadcrumbs",
      attrs: { "aria-label": "File path" },
    });

    const refreshBtn = iconBtn("refresh", "sag-rpanel-icon-btn", "Refresh", () => {
      const cur = this.getActiveController();
      cur?.refresh?.();
      this.cb.onRefreshWorkspace?.();
    }, 14);

    this.moreBtn = iconBtn("more", "sag-rpanel-icon-btn", "Panel options", (ev) => {
      ev.stopPropagation();
      this.openMoreMenu(modSplit, modUntitled);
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

    // 5. Split body: [contentHostEl: [group 0][splitDivider][group 1]] [innerSplitterEl] [treeColumnEl].
    const group0Body = el("div", { className: "sag-rpanel-group-body" });
    const group0El = el(
      "div",
      {
        className: "sag-rpanel-group is-focused",
        attrs: { "data-group-index": "0" },
      },
      [group0Body],
    );

    const closeSplitBtn = el("button", {
      className: "sag-rpanel-icon-btn sag-rpanel-close-split-btn",
      text: "×",
      title: `Close split editor (${modSplit})`,
      attrs: { type: "button", "aria-label": "Close split editor" },
    });
    closeSplitBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.closeSplit();
    });
    const group1Header = el("div", { className: "sag-rpanel-group-header" }, [
      tabList1,
      closeSplitBtn,
    ]);
    const group1Body = el("div", { className: "sag-rpanel-group-body" });
    const group1El = el(
      "div",
      {
        className: "sag-rpanel-group",
        attrs: { "data-group-index": "1", hidden: "" },
      },
      [group1Header, group1Body],
    );

    this.groupContainers = [group0El, group1El];
    this.groupBodyHosts = [group0Body, group1Body];

    group0El.addEventListener("focusin", () => this.setFocusedGroup(0));
    group0El.addEventListener("pointerdown", () => this.setFocusedGroup(0));
    group1El.addEventListener("focusin", () => this.setFocusedGroup(1));
    group1El.addEventListener("pointerdown", () => this.setFocusedGroup(1));

    this.splitDividerEl = el("div", {
      className: "sag-rpanel-split-divider",
      attrs: {
        role: "separator",
        "aria-orientation": "vertical",
        "aria-label": "Resize split editor groups",
        tabindex: "0",
        hidden: "",
      },
    });
    this.wireSplitDivider();

    this.contentHostEl = el("div", { className: "sag-rpanel-content-host" }, [
      group0El,
      this.splitDividerEl,
      group1El,
    ]);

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
    this.syncLayout();
    this.renderTabsAndActiveBody();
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

  public isSplitActive(): boolean {
    return this.tabStores[1].tabCount() > 0;
  }

  public isSplitVisible(): boolean {
    return this.splitVisible;
  }

  /** Returns true when either editor group holds an editor-tier tab. */
  public isEditorTier(): boolean {
    return this.tabStores[0].isEditorTierActive() || this.tabStores[1].isEditorTierActive();
  }

  public getFocusedGroup(): EditorGroupIndex {
    return this.effectiveFocusedGroup();
  }

  public getSplitRatio(): number {
    return this.splitRatio;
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
      this.deactivateGroup(0);
      this.deactivateGroup(1);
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

  /** Focuses editor group 0 or 1 (when panel is open and group is visible). */
  public focusGroup(group: EditorGroupIndex): boolean {
    if (this.collapsed) return false;
    if (group === 1 && !this.splitVisible) return false;
    this.setFocusedGroup(group);
    const activeId = this.tabStores[group].getActiveId();
    const box = this.bodyContainers.get(groupControllerKey(group, activeId));
    const focusTarget =
      box?.querySelector<HTMLElement>(".cm-content, textarea, [tabindex='0']") ??
      this.groupTabLists[group].querySelector<HTMLElement>(
        `[data-tab-id="${CSS.escape(activeId)}"]`,
      ) ??
      this.groupContainers[group];
    focusTarget?.focus({ preventScroll: true });
    return true;
  }

  /**
   * Toggles 2-group split editor (Cmd/Ctrl+\ or View -> Split Editor):
   * - Unsplit: opens the active tab from group 0 in group 1 (creating a second
   *   FileEditorTab view sharing the same FileDocument for file tabs) and focuses group 1.
   * - Split: merges group 1's tabs back into group 0 (deduping file views cleanly)
   *   and focuses group 0.
   */
  public toggleSplitEditor(): void {
    if (this.isSplitActive()) {
      this.closeSplit();
      return;
    }
    this.collapsed = false;
    const store0 = this.tabStores[0];
    let target = store0.getActiveTab();
    if (target.kind === "files") {
      const fallback = store0.getTabs().find((t) => t.closable);
      if (!fallback) {
        this.announce("Open a file to split the editor.");
        this.syncLayout();
        return;
      }
      target = fallback;
    }
    this.splitTabRight(target.id, 0);
  }

  /** Splits a tab from group 0 into group 1 (duplicating file views or moving singletons). */
  public splitTabRight(tabId: string, fromGroup: EditorGroupIndex = 0): void {
    if (fromGroup !== 0) return;
    const tab = this.tabStores[0].findTab(tabId);
    if (!tab || !tab.closable) return;
    this.collapsed = false;

    if (tab.kind === "file" && tab.path) {
      const secondCtrl = this.cb.onBuildFileController?.(tab.path, 1) ?? null;
      if (!secondCtrl) return;
      this.openBodyTab(
        {
          ...tab,
          preview: false,
        },
        secondCtrl,
        true,
        1,
      );
      return;
    }

    this.moveTabToGroup(tab.id, 0, 1);
  }

  /** Merges all tabs from group 1 back into group 0 and closes the split. */
  public closeSplit(): void {
    if (!this.isSplitActive()) return;
    const g1ActiveId = this.tabStores[1].getActiveId();
    const wasGroup1Focused = this.focusedGroup === 1;
    const g1Tabs = [...this.tabStores[1].getTabs()];

    for (const tab of g1Tabs) {
      const key1 = groupControllerKey(1, tab.id);
      if (tab.kind === "file" && this.tabStores[0].findTab(tab.id)) {
        // Group 0 already shows this file; close group 1's view cleanly without losing edits.
        this.disposeTabController(1, tab.id);
      } else {
        // Move controller + DOM container from group 1 to group 0 without disposing.
        this.relocateControllerAndContainer(tab.id, 1, 0);
        this.tabStores[0].openTab({ ...tab, preview: false });
      }
      if (this.lastActivatedKeys[1] === key1) {
        this.lastActivatedKeys[1] = null;
      }
      this.tabStores[1].closeTab(tab.id);
    }

    if (wasGroup1Focused && g1ActiveId && this.tabStores[0].findTab(g1ActiveId)) {
      this.tabStores[0].activate(g1ActiveId);
    }
    this.focusedGroup = 0;
    this.afterTabStoreMutation();
  }

  /** Moves a closable tab from one editor group to the other without losing state. */
  public moveTabToGroup(
    tabId: string,
    fromGroup: EditorGroupIndex,
    toGroup: EditorGroupIndex,
  ): void {
    if (fromGroup === toGroup) return;
    const tab = this.tabStores[fromGroup].findTab(tabId);
    if (!tab || !tab.closable) return;

    if (tab.kind === "file" && this.tabStores[toGroup].findTab(tabId)) {
      // Destination group already has this file open: drop the duplicate view cleanly.
      this.disposeTabController(fromGroup, tabId);
      this.tabStores[fromGroup].closeTab(tabId);
      this.tabStores[toGroup].activate(tabId);
    } else {
      this.relocateControllerAndContainer(tabId, fromGroup, toGroup);
      this.tabStores[fromGroup].closeTab(tabId);
      this.tabStores[toGroup].openTab({ ...tab, preview: false });
    }

    this.focusedGroup = toGroup;
    if (fromGroup === 1 && this.tabStores[1].isEmpty()) {
      this.focusedGroup = 0;
    }
    this.collapsed = false;
    this.afterTabStoreMutation();
  }

  /** Registers the live Changes tab controller. */
  public setChangesController(ctrl: PanelBodyTab): void {
    this.changesController = ctrl;
    const group = this.findTabGroup(CHANGES_TAB_ID);
    if (group !== null) {
      this.controllers.set(groupControllerKey(group, CHANGES_TAB_ID), ctrl);
    }
  }

  /** Registers the live Terminal tab controller. */
  public setTerminalController(ctrl: PanelBodyTab): void {
    this.terminalController = ctrl;
    const group = this.findTabGroup(TERMINAL_TAB_ID);
    if (group !== null) {
      this.controllers.set(groupControllerKey(group, TERMINAL_TAB_ID), ctrl);
    }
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
    if (tabId === FILES_TAB_ID) {
      this.tabStores[0].activate(FILES_TAB_ID);
      this.focusedGroup = 0;
      this.collapsed = false;
      this.afterTabStoreMutation();
      return;
    }

    const existingGroup = this.findTabGroup(tabId);
    if (existingGroup !== null) {
      if (this.collapsed) {
        this.collapsed = false;
        this.syncLayout();
      }
      if (existingGroup === 1 && !this.splitVisible) {
        this.moveTabToGroup(tabId, 1, 0);
        return;
      }
      this.tabStores[existingGroup].activate(tabId);
      this.focusedGroup = existingGroup;
      this.afterTabStoreMutation();
      return;
    }

    const targetGroup = this.effectiveFocusedGroup();
    if (tabId === CHANGES_TAB_ID) {
      if (!this.changesController) return;
      this.controllers.set(groupControllerKey(targetGroup, CHANGES_TAB_ID), this.changesController);
      this.tabStores[targetGroup].openTab({
        id: CHANGES_TAB_ID,
        kind: "changes",
        title: "Changes",
        closable: true,
      });
    } else if (tabId === TERMINAL_TAB_ID) {
      if (!this.terminalController) return;
      this.controllers.set(groupControllerKey(targetGroup, TERMINAL_TAB_ID), this.terminalController);
      this.tabStores[targetGroup].openTab({
        id: TERMINAL_TAB_ID,
        kind: "terminal",
        title: "Terminal",
        closable: true,
      });
    }
    this.focusedGroup = targetGroup;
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
    targetGroup?: EditorGroupIndex,
  ): void {
    const group: EditorGroupIndex =
      desc.id === FILES_TAB_ID ? 0 : (targetGroup ?? this.effectiveFocusedGroup());

    // Non-file singleton tabs can only live in one group at a time; move cleanly if open in the other group.
    if (isSingletonTabKind(desc.kind)) {
      const otherGroup: EditorGroupIndex = group === 0 ? 1 : 0;
      if (this.tabStores[otherGroup].findTab(desc.id)) {
        const otherKey = groupControllerKey(otherGroup, desc.id);
        const otherCtrl = this.controllers.get(otherKey);
        if (otherCtrl === controller) {
          this.relocateControllerAndContainer(desc.id, otherGroup, group);
        } else {
          this.disposeTabController(otherGroup, desc.id);
        }
        this.tabStores[otherGroup].closeTab(desc.id);
      }
    }

    const key = groupControllerKey(group, desc.id);
    const existing = this.controllers.get(key);
    if (existing && existing !== controller) {
      existing.dispose?.();
      this.removeBodyContainer(key);
    }
    this.controllers.set(key, controller);
    const { evictedTabId } = this.tabStores[group].openTab(desc);
    if (evictedTabId && evictedTabId !== desc.id) {
      this.disposeTabController(group, evictedTabId);
    }
    this.focusedGroup = group;
    this.collapsed = false;
    this.afterTabStoreMutation();
    if (focusPanel) {
      this.panelEl.focus({ preventScroll: true });
    }
  }

  public pinTab(id: string, group?: EditorGroupIndex): void {
    let changed = false;
    const targets: EditorGroupIndex[] = group !== undefined ? [group] : [0, 1];
    for (const g of targets) {
      if (this.tabStores[g].pinTab(id)) {
        changed = true;
      }
    }
    if (changed) {
      this.renderTabsAndActiveBody();
      this.emitTabs();
    }
  }

  public setTabDirty(id: string, dirty: boolean): void {
    let changed = false;
    for (const g of [0, 1] as const) {
      if (this.tabStores[g].setTabDirty(id, dirty)) {
        changed = true;
      }
    }
    if (changed) {
      this.renderTabsAndActiveBody();
      this.emitTabs();
    }
  }

  public setTabRestored(id: string, restored: boolean): void {
    let changed = false;
    for (const g of [0, 1] as const) {
      if (this.tabStores[g].setTabRestored(id, restored)) {
        changed = true;
      }
    }
    if (changed) {
      this.renderTabsAndActiveBody();
    }
  }

  /** Closes a tab immediately without prompting canClose() (used after explicit Discard). */
  public forceCloseTab(id: string, group?: EditorGroupIndex): void {
    let closed = false;
    const targets: EditorGroupIndex[] = group !== undefined ? [group] : [0, 1];
    for (const g of targets) {
      const desc = this.tabStores[g].findTab(id);
      if (!desc || !desc.closable) continue;
      this.disposeTabController(g, id);
      this.tabStores[g].closeTab(id);
      closed = true;
    }
    if (!closed) return;
    if (this.tabStores[1].isEmpty()) {
      this.focusedGroup = 0;
    }
    this.afterTabStoreMutation();
  }

  public setTabDeleted(id: string, deleted: boolean): void {
    let changed = false;
    for (const g of [0, 1] as const) {
      if (this.tabStores[g].setTabDeleted(id, deleted)) {
        changed = true;
      }
    }
    if (changed) {
      this.renderTabsAndActiveBody();
    }
  }

  public getActiveTabId(group?: EditorGroupIndex): string {
    const g = group ?? this.effectiveFocusedGroup();
    return this.tabStores[g].getActiveId();
  }

  public getActiveTab(group?: EditorGroupIndex): PanelTabDescriptor {
    const g = group ?? this.effectiveFocusedGroup();
    return this.tabStores[g].getActiveTab();
  }

  public getActiveController(): PanelBodyTab | undefined {
    const g = this.effectiveFocusedGroup();
    const id = this.tabStores[g].getActiveId();
    if (!id) return undefined;
    return this.controllers.get(groupControllerKey(g, id));
  }

  public getController(id: string, group?: EditorGroupIndex): PanelBodyTab | undefined {
    if (group !== undefined) {
      return this.controllers.get(groupControllerKey(group, id));
    }
    const primary = this.effectiveFocusedGroup();
    const other: EditorGroupIndex = primary === 0 ? 1 : 0;
    return (
      this.controllers.get(groupControllerKey(primary, id)) ??
      this.controllers.get(groupControllerKey(other, id))
    );
  }

  public getControllers(): ReadonlyMap<string, PanelBodyTab> {
    return this.controllers;
  }

  public navigateBack(): void {
    const g = this.effectiveFocusedGroup();
    if (this.tabStores[g].goBack()) {
      this.afterTabStoreMutation();
    }
  }

  public navigateForward(): void {
    const g = this.effectiveFocusedGroup();
    if (this.tabStores[g].goForward()) {
      this.afterTabStoreMutation();
    }
  }

  /** Closes a tab after running its optional `canClose()` unsaved-changes guard. */
  public async requestCloseTab(id?: string, group?: EditorGroupIndex): Promise<boolean> {
    const g = group ?? this.effectiveFocusedGroup();
    const targetId = id ?? this.tabStores[g].getActiveId();
    const desc = this.tabStores[g].findTab(targetId);
    if (!desc || !desc.closable) return false;

    const ctrl = this.controllers.get(groupControllerKey(g, targetId));
    if (ctrl?.canClose) {
      const ok = await ctrl.canClose();
      if (!ok) return false;
    }
    const closeId = ctrl?.id || targetId;
    this.disposeTabController(g, closeId);
    this.tabStores[g].closeTab(closeId);
    if (g === 1 && this.tabStores[1].isEmpty()) {
      this.focusedGroup = 0;
    }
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

    // Remove any stale plan tabs from group 1 first; session plan tabs restore into group 0.
    const removed1 = this.tabStores[1].replacePlanTabs([], null);
    for (const oldId of removed1) {
      const key = groupControllerKey(1, oldId);
      const ctrl = this.controllers.get(key);
      ctrl?.dispose?.();
      this.controllers.delete(key);
      this.removeBodyContainer(key);
      if (this.lastActivatedKeys[1] === key) {
        this.lastActivatedKeys[1] = null;
      }
    }

    const removed0 = this.tabStores[0].replacePlanTabs(descriptors, preferredActiveId);
    for (const oldId of removed0) {
      const key = groupControllerKey(0, oldId);
      const ctrl = this.controllers.get(key);
      ctrl?.dispose?.();
      this.controllers.delete(key);
      this.removeBodyContainer(key);
      if (this.lastActivatedKeys[0] === key) {
        this.lastActivatedKeys[0] = null;
      }
    }

    for (const pc of planControllers) {
      const key = groupControllerKey(0, pc.id);
      const prev = this.controllers.get(key);
      if (prev && prev !== pc) {
        prev.dispose?.();
        this.removeBodyContainer(key);
      }
      this.controllers.set(key, pc);
    }

    if (this.tabStores[1].isEmpty()) {
      this.focusedGroup = 0;
    }
    if (autoExpandIfActivePlan && preferredActiveId?.startsWith("plan:")) {
      this.collapsed = false;
      this.focusedGroup = 0;
    }
    this.renderRailPlanIcons();
    this.syncLayout();
    this.renderTabsAndActiveBody();
  }

  /**
   * Replaces workspace-scoped `file:*` tabs across both editor groups on
   * workspace switch, delegating controller creation to `buildFileController`.
   */
  public replaceWorkspaceFileGroups(
    groups: [
      { filePaths: readonly string[]; activeTab: string | undefined },
      { filePaths: readonly string[]; activeTab: string | undefined },
    ],
    splitRatio: number,
    focusedGroup: EditorGroupIndex,
    buildFileController?: ((relPath: string, group: EditorGroupIndex) => PanelBodyTab) | undefined,
    options?: { disposeRemoved?: boolean },
  ): void {
    const disposeRemoved = options?.disposeRemoved ?? true;
    this.splitRatio = clampSplitRatio(splitRatio);

    for (const g of [0, 1] as const) {
      const spec = groups[g];
      const removed = this.tabStores[g].replaceWorkspaceFileTabs(spec.filePaths, spec.activeTab);
      for (const id of removed) {
        if (disposeRemoved) {
          this.disposeTabController(g, id);
        } else {
          const key = groupControllerKey(g, id);
          this.controllers.delete(key);
          this.removeBodyContainer(key);
          if (this.lastActivatedKeys[g] === key) {
            this.lastActivatedKeys[g] = null;
          }
        }
      }
      if (buildFileController) {
        for (const rel of spec.filePaths) {
          const id = fileTabId(rel);
          const key = groupControllerKey(g, id);
          const nextCtrl = buildFileController(rel, g);
          const prev = this.controllers.get(key);
          if (prev && prev !== nextCtrl) {
            if (disposeRemoved) {
              prev.dispose?.();
            }
            this.removeBodyContainer(key);
          }
          this.controllers.set(key, nextCtrl);
        }
      }
    }

    this.focusedGroup = focusedGroup === 1 && !this.tabStores[1].isEmpty() ? 1 : 0;
    this.syncLayout();
    this.renderTabsAndActiveBody();
  }

  /** Single-group convenience wrapper preserved for callers without group 1 state. */
  public replaceWorkspaceFileTabs(
    filePaths: readonly string[],
    preferredActiveTab: string | undefined,
    buildFileController?: ((relPath: string, group: EditorGroupIndex) => PanelBodyTab) | undefined,
    options?: { disposeRemoved?: boolean },
  ): void {
    this.replaceWorkspaceFileGroups(
      [
        { filePaths, activeTab: preferredActiveTab },
        { filePaths: [], activeTab: undefined },
      ],
      DEFAULT_SPLIT_RATIO,
      0,
      buildFileController,
      options,
    );
  }

  /**
   * Promotes an `untitled:*` tab to a disk-backed `file:*` tab across both
   * editor groups after Save As succeeds.
   */
  public promoteUntitledTab(oldId: string, nextRel: string): void {
    const newId = fileTabId(nextRel);
    let anyPromoted = false;

    for (const g of [0, 1] as const) {
      const store = this.tabStores[g];
      if (!store.findTab(oldId)) {
        if (oldId !== newId && store.findTab(newId)) {
          this.disposeTabController(g, newId);
          store.closeTab(newId);
          if (g === 1 && store.isEmpty()) {
            this.focusedGroup = 0;
          }
          anyPromoted = true;
        }
        continue;
      }

      if (oldId !== newId && store.findTab(newId)) {
        this.disposeTabController(g, newId);
      }
      if (!store.promoteUntitledTab(oldId, nextRel)) continue;
      anyPromoted = true;

      const oldKey = groupControllerKey(g, oldId);
      const newKey = groupControllerKey(g, newId);
      const ctrl = this.controllers.get(oldKey);
      if (ctrl) {
        ctrl.id = newId;
        ctrl.title = baseNameOfRel(nextRel);
        if (oldKey !== newKey) {
          this.controllers.delete(oldKey);
        }
        this.controllers.set(newKey, ctrl);
      }
      const box = this.bodyContainers.get(oldKey);
      if (box) {
        if (oldKey !== newKey) {
          this.bodyContainers.delete(oldKey);
        }
        const domId = safeDomId(newKey);
        box.id = `rpanel-body-${domId}`;
        box.setAttribute("aria-labelledby", `rpanel-tab-${domId}`);
        this.bodyContainers.set(newKey, box);
      }
      if (this.lastActivatedKeys[g] === oldKey) {
        this.lastActivatedKeys[g] = newKey;
      }
    }

    if (!anyPromoted) return;
    this.syncLayout();
    this.renderTabsAndActiveBody();
    this.emitTabs();
  }

  /** Remaps open `file:*` tabs and kept-alive containers across BOTH groups when a path is renamed/moved. */
  public remapPaths(fromRel: string, toRel: string): void {
    let anyRemapped = false;
    const prefix = `${fromRel}/`;

    for (const g of [0, 1] as const) {
      const store = this.tabStores[g];
      const movingSourceIds = new Set<string>();
      const targetDestIds = new Set<string>();
      for (const tab of store.getTabs()) {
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
        const destKey = groupControllerKey(g, destId);
        if (!movingSourceIds.has(destId) && this.controllers.has(destKey)) {
          const destTab = store.getTabs().find((t) => t.id === destId);
          if (!destTab?.dirty) {
            this.disposeTabController(g, destId);
          }
        }
      }

      const remapped = store.remapPaths(fromRel, toRel);
      if (remapped.length === 0) continue;
      anyRemapped = true;

      for (const { oldId, newId, newPath } of remapped) {
        const oldKey = groupControllerKey(g, oldId);
        const newKey = groupControllerKey(g, newId);
        const ctrl = this.controllers.get(oldKey);
        if (ctrl) {
          ctrl.id = newId;
          ctrl.title = baseNameOfRel(newPath);
          if (oldKey !== newKey) {
            this.controllers.delete(oldKey);
          }
          this.controllers.set(newKey, ctrl);
        }
        const box = this.bodyContainers.get(oldKey);
        if (box) {
          if (oldKey !== newKey) {
            this.bodyContainers.delete(oldKey);
          }
          const domId = safeDomId(newKey);
          box.id = `rpanel-body-${domId}`;
          box.setAttribute("aria-labelledby", `rpanel-tab-${domId}`);
          this.bodyContainers.set(newKey, box);
        }
        if (this.lastActivatedKeys[g] === oldKey) {
          this.lastActivatedKeys[g] = newKey;
        }
      }
    }

    if (!anyRemapped) return;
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

  private effectiveFocusedGroup(): EditorGroupIndex {
    if (this.focusedGroup === 1 && this.splitVisible && !this.tabStores[1].isEmpty()) {
      return 1;
    }
    return 0;
  }

  private setFocusedGroup(group: EditorGroupIndex): void {
    const next: EditorGroupIndex =
      group === 1 && this.splitVisible && !this.tabStores[1].isEmpty() ? 1 : 0;
    const changed = this.focusedGroup !== next;
    this.focusedGroup = next;
    this.syncFocusClasses();
    if (changed) {
      this.syncNavBar();
      this.emitTabs();
    }
  }

  private syncFocusClasses(): void {
    const eff = this.effectiveFocusedGroup();
    this.contentHostEl.classList.toggle("is-split", this.splitVisible);
    this.groupContainers[0].classList.toggle("is-focused", eff === 0);
    this.groupContainers[1].classList.toggle("is-focused", this.splitVisible && eff === 1);
  }

  private findTabGroup(tabId: string): EditorGroupIndex | null {
    if (this.tabStores[0].findTab(tabId)) return 0;
    if (this.tabStores[1].findTab(tabId)) return 1;
    return null;
  }

  private relocateControllerAndContainer(
    tabId: string,
    fromGroup: EditorGroupIndex,
    toGroup: EditorGroupIndex,
  ): void {
    const oldKey = groupControllerKey(fromGroup, tabId);
    const newKey = groupControllerKey(toGroup, tabId);
    const ctrl = this.controllers.get(oldKey);
    if (ctrl) {
      this.controllers.delete(oldKey);
      this.controllers.set(newKey, ctrl);
      this.cb.onTabMoved?.(tabId, fromGroup, toGroup, ctrl);
    }
    const box = this.bodyContainers.get(oldKey);
    if (box) {
      this.bodyContainers.delete(oldKey);
      const domId = safeDomId(newKey);
      box.id = `rpanel-body-${domId}`;
      box.setAttribute("aria-labelledby", `rpanel-tab-${domId}`);
      this.groupBodyHosts[toGroup].appendChild(box);
      this.bodyContainers.set(newKey, box);
    }
    if (this.lastActivatedKeys[fromGroup] === oldKey) {
      this.lastActivatedKeys[fromGroup] = null;
    }
  }

  private deactivateGroup(group: EditorGroupIndex): void {
    const prevKey = this.lastActivatedKeys[group];
    if (prevKey) {
      this.controllers.get(prevKey)?.onDeactivate?.();
      this.lastActivatedKeys[group] = null;
    }
  }

  private afterTabStoreMutation(): void {
    this.renderRailPlanIcons();
    this.syncLayout();
    this.renderTabsAndActiveBody();
    this.emitTabs();

    const openPlanIds: string[] = [];
    for (const g of [0, 1] as const) {
      for (const t of this.tabStores[g].getTabs()) {
        if (t.kind === "plan") {
          openPlanIds.push(t.id);
        }
      }
    }
    const active = this.getActiveTab();
    this.cb.onPlanTabsChange?.(openPlanIds, active.kind === "plan" ? active.id : null);
  }

  private emitGeometry(): void {
    this.cb.onGeometryChange?.(this.getPersistedSlice());
  }

  private emitTabs(): void {
    const g0Open = this.tabStores[0].persistedOpenFilePaths();
    const g0Active = this.tabStores[0].getActiveId();
    const g1Open = this.tabStores[1].persistedOpenFilePaths();
    const g1Active = this.tabStores[1].getActiveId();
    const groups: WorkspaceGroupState[] = [
      { openTabs: g0Open, activeTab: g0Active },
    ];
    if (!this.tabStores[1].isEmpty()) {
      groups.push({ openTabs: g1Open, activeTab: g1Active });
    }
    this.cb.onTabsChange?.({
      openFilePaths: g0Open,
      activeTabId: g0Active,
      groups,
      splitRatio: this.splitRatio,
      focusedGroup: this.effectiveFocusedGroup(),
    });
  }

  private disposeTabController(group: EditorGroupIndex, tabId: string): void {
    const key = groupControllerKey(group, tabId);
    const ctrl = this.controllers.get(key);
    if (ctrl) {
      ctrl.dispose?.();
      this.controllers.delete(key);
    }
    if (this.lastActivatedKeys[group] === key) {
      this.lastActivatedKeys[group] = null;
    }
    this.removeBodyContainer(key);
    this.cb.onTabDisposed?.(key, ctrl);
  }

  private removeBodyContainer(key: string): void {
    const box = this.bodyContainers.get(key);
    if (box) {
      box.remove();
      this.bodyContainers.delete(key);
    }
  }

  private renderRailPlanIcons(): void {
    clearNode(this.railPlanSlot);
    for (const g of [0, 1] as const) {
      const planTabs = this.tabStores[g].getTabs().filter((t) => t.kind === "plan");
      for (const pt of planTabs) {
        const b = iconBtn("plan", "sag-rail-btn sag-rail-plan-btn", `Open plan: ${pt.title}`, () => {
          this.tabStores[g].activate(pt.id);
          this.focusedGroup = g;
          this.collapsed = false;
          this.afterTabStoreMutation();
        });
        this.railPlanSlot.appendChild(b);
      }
    }
  }

  private renderTabsAndActiveBody(): void {
    this.renderGroupTabs(0);
    this.renderGroupTabs(1);
    this.renderGroupBody(0, !this.collapsed);
    this.renderGroupBody(1, !this.collapsed && this.splitVisible);
    this.syncFocusClasses();
    this.syncNavBar();
  }

  private renderGroupTabs(group: EditorGroupIndex): void {
    const tabListEl = this.groupTabLists[group];
    clearNode(tabListEl);
    const store = this.tabStores[group];
    const tabs = store.getTabs();
    const activeId = store.getActiveId();

    for (const tab of tabs) {
      const isActive = tab.id === activeId;
      const key = groupControllerKey(group, tab.id);
      const domId = safeDomId(key);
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
        this.focusedGroup = group;
        if (store.activate(tab.id)) {
          this.afterTabStoreMutation();
        } else {
          this.syncFocusClasses();
          this.syncNavBar();
        }
      });
      tabBtn.addEventListener("dblclick", () => {
        if (tab.preview) {
          this.pinTab(tab.id, group);
        }
      });
      tabBtn.addEventListener("auxclick", (ev) => {
        if (ev.button === 1 && tab.closable) {
          ev.preventDefault();
          void this.requestCloseTab(tab.id, group);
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
          void this.requestCloseTab(tab.id, group);
        });
        children.push(closeBtn);
      }

      const wrap = el(
        "div",
        { className: `sag-rpanel-tab${isActive ? " is-active" : ""}` },
        children,
      );

      if (tab.closable) {
        wrap.draggable = true;
        wrap.addEventListener("dragstart", (ev: DragEvent) => {
          this.draggingTab = { group, tabId: tab.id };
          wrap.classList.add("is-dragging-tab");
          if (ev.dataTransfer) {
            ev.dataTransfer.effectAllowed = "move";
            ev.dataTransfer.setData(TAB_DRAG_MIME, JSON.stringify({ group, tabId: tab.id }));
          }
        });
        wrap.addEventListener("dragend", () => {
          this.draggingTab = null;
          wrap.classList.remove("is-dragging-tab");
          this.groupTabLists[0].classList.remove("is-drop-target");
          this.groupTabLists[1].classList.remove("is-drop-target");
        });
      }

      wrap.addEventListener("contextmenu", (ev: MouseEvent) => {
        ev.preventDefault();
        ev.stopPropagation();
        this.openTabContextMenu(wrap, tab, group, ev);
      });

      tabListEl.appendChild(wrap);
    }
  }

  private renderGroupBody(group: EditorGroupIndex, visible: boolean): void {
    const store = this.tabStores[group];
    const activeId = store.getActiveId();
    const activeKey = activeId ? groupControllerKey(group, activeId) : null;
    const prefix = `${group}:`;

    if (!visible || !activeKey) {
      this.deactivateGroup(group);
      return;
    }

    const activeCtrl = this.controllers.get(activeKey);
    const prevKey = this.lastActivatedKeys[group];
    if (prevKey && prevKey !== activeKey) {
      this.controllers.get(prevKey)?.onDeactivate?.();
    }

    let justRendered = false;
    if (activeCtrl && !this.bodyContainers.has(activeKey)) {
      const domId = safeDomId(activeKey);
      const panelBox = el("div", {
        id: `rpanel-body-${domId}`,
        className: "sag-rpanel-tabpanel",
        attrs: {
          role: "tabpanel",
          "aria-labelledby": `rpanel-tab-${domId}`,
        },
      });
      this.bodyContainers.set(activeKey, panelBox);
      this.groupBodyHosts[group].appendChild(panelBox);
      activeCtrl.render(panelBox);
      justRendered = true;
    }

    for (const [key, box] of this.bodyContainers) {
      if (key.startsWith(prefix)) {
        box.hidden = key !== activeKey;
      }
    }

    if (!justRendered) {
      activeCtrl?.onActivate?.();
    }
    this.lastActivatedKeys[group] = activeKey;
  }

  private syncNavBar(): void {
    const g = this.effectiveFocusedGroup();
    this.backBtn.disabled = !this.tabStores[g].canGoBack();
    this.forwardBtn.disabled = !this.tabStores[g].canGoForward();
    this.renderBreadcrumbs();
  }

  private renderTabIcon(tab: PanelTabDescriptor): Node {
    switch (tab.kind) {
      case "file":
        return renderEntryIcon(tab.title, "file");
      case "untitled":
        return renderPanelIcon("new-file", 13);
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
    const active = this.getActiveTab();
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

  private openTabContextMenu(
    anchor: HTMLElement,
    tab: PanelTabDescriptor,
    group: EditorGroupIndex,
    ev: MouseEvent,
  ): void {
    const items: RowMenuItem[] = [];
    if (tab.kind === "file" && !this.isSplitActive() && group === 0) {
      items.push({
        label: "Split Right",
        onSelect: () => this.splitTabRight(tab.id, 0),
      });
    }
    if (tab.closable) {
      items.push({
        label: "Move to Other Group",
        onSelect: () => this.moveTabToGroup(tab.id, group, group === 0 ? 1 : 0),
      });
    }
    if (tab.kind === "file" && tab.path) {
      const targetPath = tab.path;
      items.push({
        label: "Reveal in Tree",
        separatorBefore: items.length > 0,
        onSelect: () => this.cb.onRevealInTree?.(targetPath),
      });
    }
    if (tab.closable) {
      items.push({
        label: "Close",
        separatorBefore: items.length > 0,
        onSelect: () => {
          void this.requestCloseTab(tab.id, group);
        },
      });
    }
    if (items.length > 0) {
      openRowMenu(anchor, items, { x: ev.clientX, y: ev.clientY });
    }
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
    const editorActive = this.isEditorTier();
    const tier = editorActive ? "editor" : "compact";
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
    const activeKind = editorActive ? "file" : this.tabStores[0].getActiveTab().kind;
    const effectiveW = this.maximized
      ? Math.max(clampedPaneW, shellW - sidebarW)
      : clampedPaneW;
    const showContent = shouldShowContentColumn(activeKind, effectiveW, this.maximized);
    const showTree = !showContent || !this.treeHidden;

    this.contentHostEl.hidden = !showContent;
    this.treeColumnEl.hidden = !showTree;
    this.innerSplitterEl.hidden = !(showContent && showTree);
    this.treeToggleBtn.hidden = !showContent;
    this.treeToggleBtn.classList.toggle("is-active", showTree);

    let clampedTree = 0;
    if (showContent && showTree) {
      clampedTree = clampTreeColumnWidth(this.treeWidth, effectiveW);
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

    // 2-group horizontal split inside contentHostEl (auto-collapses cleanly without disposing group 1).
    const contentWidthPx = showContent
      ? Math.max(0, effectiveW - (showTree ? clampedTree + SPLITTER_WIDTH_PX : 0))
      : 0;
    const prevSplitVisible = this.splitVisible;
    const nextSplitVisible =
      showContent &&
      canDisplaySplit({
        tier,
        contentWidthPx,
        group1TabCount: this.tabStores[1].tabCount(),
        displayMode: mode,
      });
    this.splitVisible = nextSplitVisible;

    this.splitDividerEl.hidden = !nextSplitVisible;
    this.groupContainers[1].hidden = !nextSplitVisible;
    this.contentHostEl.style.gridTemplateColumns = nextSplitVisible
      ? splitGridColumns(this.splitRatio)
      : "minmax(0, 1fr)";
    this.splitDividerEl.setAttribute("aria-valuemin", String(Math.round(MIN_SPLIT_RATIO * 100)));
    this.splitDividerEl.setAttribute("aria-valuemax", String(Math.round(MAX_SPLIT_RATIO * 100)));
    this.splitDividerEl.setAttribute("aria-valuenow", String(Math.round(this.splitRatio * 100)));

    this.syncFocusClasses();
    if (prevSplitVisible !== nextSplitVisible && !this.collapsed) {
      this.renderGroupBody(1, nextSplitVisible);
      this.syncNavBar();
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
    const editorActive = this.isEditorTier();
    const tier = editorActive ? "editor" : "compact";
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

  private wireSplitDivider(): void {
    let dragging = false;

    this.splitDividerEl.addEventListener("pointerdown", (ev: PointerEvent) => {
      if (!this.splitVisible) return;
      dragging = true;
      this.splitDividerEl.classList.add("is-dragging");
      this.shell.classList.add("sag-is-resizing");
      try {
        this.splitDividerEl.setPointerCapture(ev.pointerId);
      } catch {
        // Ignore headless environments.
      }
      ev.preventDefault();
    });

    this.splitDividerEl.addEventListener("pointermove", (ev: PointerEvent) => {
      if (!dragging) return;
      const rect = this.contentHostEl.getBoundingClientRect();
      if (rect.width <= 0) return;
      const rawRatio = (ev.clientX - rect.left) / rect.width;
      this.splitRatio = clampSplitRatio(rawRatio);
      this.contentHostEl.style.gridTemplateColumns = splitGridColumns(this.splitRatio);
      this.splitDividerEl.setAttribute("aria-valuenow", String(Math.round(this.splitRatio * 100)));
    });

    const finish = (ev: PointerEvent) => {
      if (!dragging) return;
      dragging = false;
      this.splitDividerEl.classList.remove("is-dragging");
      this.shell.classList.remove("sag-is-resizing");
      try {
        this.splitDividerEl.releasePointerCapture(ev.pointerId);
      } catch {
        // Ignore release errors.
      }
      this.emitTabs();
    };
    this.splitDividerEl.addEventListener("pointerup", finish);
    this.splitDividerEl.addEventListener("pointercancel", finish);

    this.splitDividerEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      if (!this.splitVisible) return;
      if (ev.key === "ArrowLeft") {
        ev.preventDefault();
        this.splitRatio = clampSplitRatio(this.splitRatio - SPLIT_KEYBOARD_STEP);
        this.syncLayout();
        this.emitTabs();
      } else if (ev.key === "ArrowRight") {
        ev.preventDefault();
        this.splitRatio = clampSplitRatio(this.splitRatio + SPLIT_KEYBOARD_STEP);
        this.syncLayout();
        this.emitTabs();
      }
    });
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

  private wireTabListDropZone(targetGroup: EditorGroupIndex): void {
    const tabListEl = this.groupTabLists[targetGroup];
    tabListEl.addEventListener("dragover", (ev: DragEvent) => {
      if (!this.draggingTab || this.draggingTab.group === targetGroup) return;
      ev.preventDefault();
      if (ev.dataTransfer) {
        ev.dataTransfer.dropEffect = "move";
      }
      tabListEl.classList.add("is-drop-target");
    });
    tabListEl.addEventListener("dragleave", (ev: DragEvent) => {
      const related = ev.relatedTarget;
      if (related instanceof Node && tabListEl.contains(related)) return;
      tabListEl.classList.remove("is-drop-target");
    });
    tabListEl.addEventListener("drop", (ev: DragEvent) => {
      tabListEl.classList.remove("is-drop-target");
      const drag = this.draggingTab;
      if (!drag || drag.group === targetGroup) return;
      ev.preventDefault();
      this.draggingTab = null;
      this.moveTabToGroup(drag.tabId, drag.group, targetGroup);
    });
  }

  private wireTabListKeyboard(group: EditorGroupIndex): void {
    const tabListEl = this.groupTabLists[group];
    tabListEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      const store = this.tabStores[group];
      const tabs = store.getTabs();
      if (tabs.length === 0) return;
      const curIdx = tabs.findIndex((t) => t.id === store.getActiveId());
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
          void this.requestCloseTab(cur.id, group);
        }
        return;
      }
      if (nextIdx >= 0) {
        const target = tabs[nextIdx];
        if (target) {
          ev.preventDefault();
          this.focusedGroup = group;
          store.activate(target.id);
          this.afterTabStoreMutation();
          const btnEl = tabListEl.querySelector<HTMLElement>(
            `[data-tab-id="${CSS.escape(target.id)}"]`,
          );
          btnEl?.focus({ preventScroll: true });
        }
      }
    });
  }

  private openMoreMenu(modSplit: string, modUntitled: string): void {
    const active = this.getActiveTab();
    const items: RowMenuItem[] = [];
    items.push({
      label: "New Untitled File",
      shortcut: modUntitled,
      onSelect: () => this.cb.onRequestNewUntitledFile?.(),
    });
    if (active.path) {
      const targetPath = active.path;
      items.push({
        label: "Reveal in Tree",
        separatorBefore: true,
        onSelect: () => this.cb.onRevealInTree?.(targetPath),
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
      label: this.isSplitActive() ? "Close Split Editor" : "Split Editor Right",
      shortcut: modSplit,
      separatorBefore: items.length > 0,
      onSelect: () => this.toggleSplitEditor(),
    });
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
        const ctrl = this.getActiveController();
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
    this.controllers.set(groupControllerKey(0, FILES_TAB_ID), {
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
