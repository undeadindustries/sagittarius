import { clearNode, el, setTextIfChanged } from "./dom.ts";
import { renderEntryIcon, renderPanelIcon, type PanelIconName } from "./file_icons.ts";
import {
  DEFAULT_COMPACT_PANE_PX,
  DEFAULT_TREE_COL_PX,
  MIN_COMPACT_PANE_PX,
  MIN_EDITOR_PANE_PX,
  MIN_TREE_COL_PX,
  PANE_KEYBOARD_STEP_PX,
  SPLITTER_WIDTH_PX,
  clampPanelWidthForTier,
  clampTreeColumnWidth,
  maxDockedPaneWidth,
  panelDisplayMode,
  rightPanelGridColumns,
  shouldShowContentColumn,
  shouldShowTreeColumn,
  type PanelDisplayMode,
} from "./panel_layout.ts";
import {
  CHANGES_TAB_ID,
  FILES_TAB_ID,
  PanelTabStore,
  TERMINAL_TAB_ID,
  baseNameOfRel,
  buildBreadcrumbs,
  createFilesHomeTab,
  fileTabId,
  isSingletonTabKind,
  type PanelTabDescriptor,
} from "./panel_tabs.ts";
import { openRowMenu, type RowMenuItem } from "./rowmenu.ts";
import {
  DEFAULT_SPLIT_RATIO,
  MAX_EDITOR_GROUPS,
  MAX_SPLIT_RATIO,
  MIN_SPLIT_RATIO,
  allocateNextGroupId,
  allocateNextSplitId,
  canDisplayLayoutTree,
  clampTreeSplitRatio,
  findSplitRatio,
  listLeaves,
  listSplitIds,
  removeLeaf,
  splitLeaf,
  splitTrackTemplate,
  updateSplitRatio,
  type EditorGroupId,
  type EditorLayoutNode,
  type SplitDirection,
} from "./split_tree.ts";
import type { SessionSummary, WorkspaceGroupState } from "./types.ts";

/** Body controller mounted inside a kept-alive right-panel tab panel. */
export interface PanelBodyTab {
  id: string;
  title: string;
  render(container: HTMLElement): void;
  refresh?(): void;
  onActivate?(): void;
  onDeactivate?(): void;
  /** Optional keyboard focus hook used when activating or restoring focus to a group. */
  focus?(): void;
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
  layout?: EditorLayoutNode | undefined;
  splitRatio: number;
  focusedGroup: number;
}

export interface WorkspaceGroupMountSpec {
  id: EditorGroupId;
  filePaths: readonly string[];
  activeTab: string | undefined;
}

export interface RightPanelCallbacks {
  isMac: boolean;
  onGeometryChange?: ((slice: RightPanelPersistedSlice) => void) | undefined;
  onVisibilityChange?: ((open: boolean) => void) | undefined;
  onTabsChange?: ((snapshot: RightPanelTabsSnapshot) => void) | undefined;
  onTabDisposed?: ((id: string, ctrl: PanelBodyTab | undefined) => void) | undefined;
  onTabMoved?:
    | ((tabId: string, fromGroupId: EditorGroupId, toGroupId: EditorGroupId, ctrl: PanelBodyTab) => void)
    | undefined;
  onPlanTabsChange?: ((openPlanIds: readonly string[], activePlanId: string | null) => void) | undefined;
  onBtwTabsChange?: ((openBtwIds: readonly string[], activeBtwId: string | null) => void) | undefined;
  onRequestNewSideQuestion?: (() => void) | undefined;
  getSessionSideQuestions?: (() => readonly SessionSummary[]) | undefined;
  onOpenSideQuestion?: ((sessionId: string) => void) | undefined;
  onBuildFileController?: ((relPath: string, groupId: EditorGroupId) => PanelBodyTab | null) | undefined;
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

interface TabDomEntry {
  wrapEl: HTMLDivElement;
  tabBtn: HTMLButtonElement;
  iconSlot: Node;
  iconKey: string;
  labelEl: HTMLSpanElement;
  dirtyDotEl: HTMLSpanElement | null;
  closeBtn: HTMLButtonElement | null;
  tab: PanelTabDescriptor;
}

interface BreadcrumbDomEntry {
  key: string;
  sepEl: HTMLSpanElement | null;
  nodeEl: HTMLElement;
}

interface GroupRecord {
  id: EditorGroupId;
  store: PanelTabStore;
  containerEl: HTMLDivElement;
  headerEl: HTMLDivElement;
  tabListEl: HTMLDivElement;
  tabNodes: Map<string, TabDomEntry>;
  closeGroupBtn: HTMLButtonElement;
  bodyHostEl: HTMLDivElement;
  lastActivatedKey: string | null;
  lastScrolledActiveTabId: string | null;
}

interface SplitDomNode {
  wrapEl: HTMLDivElement;
  dividerEl: HTMLDivElement;
}

/** Builds the composite controller/container key for a tab mounted inside a group. */
export function groupControllerKey(groupId: EditorGroupId, tabId: string): string {
  return `${groupId}:${tabId}`;
}

/** Parses a composite `${groupId}:${tabId}` controller key back into its parts. */
export function parseGroupControllerKey(
  key: string,
): { groupId: EditorGroupId; tabId: string } | null {
  const sep = key.indexOf(":");
  if (sep <= 0) {
    return null;
  }
  return { groupId: key.slice(0, sep), tabId: key.slice(sep + 1) };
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

function layoutStructureKey(node: EditorLayoutNode): string {
  if (node.kind === "leaf") {
    return `L(${node.groupId})`;
  }
  return `S(${node.id},${node.dir},${layoutStructureKey(node.a)},${layoutStructureKey(node.b)})`;
}

/** Reconciles an element's children in-place without detaching already-ordered live subtrees. */
function reconcileChildren(parent: HTMLElement, desired: readonly HTMLElement[]): void {
  const desiredSet = new Set<Node>(desired);
  for (let child = parent.firstChild; child !== null; ) {
    const next = child.nextSibling;
    if (!desiredSet.has(child)) {
      parent.removeChild(child);
    }
    child = next;
  }
  for (let i = 0; i < desired.length; i++) {
    const want = desired[i];
    if (!want) continue;
    const current = parent.children[i] ?? null;
    if (current !== want) {
      parent.insertBefore(want, current);
    }
  }
}

const SPLIT_KEYBOARD_STEP = 0.04;
const TAB_DRAG_MIME = "application/x-sag-rpanel-tab";
const DEFAULT_ROOT_GROUP_ID: EditorGroupId = "g0";

/**
 * Cursor-style collapsible right panel housing the Files explorer, up to nine
 * nested binary split-tree editor groups with kept-alive file/plan tabs,
 * navigation bar, and Changes/Terminal surfaces.
 */
export class RightPanel {
  private readonly shell: HTMLElement;
  private readonly cb: RightPanelCallbacks;
  private readonly groups = new Map<EditorGroupId, GroupRecord>();
  private readonly splitNodes = new Map<string, SplitDomNode>();
  private layoutTree: EditorLayoutNode = { kind: "leaf", groupId: DEFAULT_ROOT_GROUP_ID };
  private homeGroupId: EditorGroupId = DEFAULT_ROOT_GROUP_ID;
  private focusedGroupId: EditorGroupId = DEFAULT_ROOT_GROUP_ID;

  /** Keyed by `${groupId}:${tabId}` so the same file can mount in multiple groups. */
  private readonly controllers = new Map<string, PanelBodyTab>();
  private readonly bodyContainers = new Map<string, HTMLDivElement>();
  private changesController: PanelBodyTab | null = null;
  private terminalController: PanelBodyTab | null = null;

  private readonly railEl: HTMLElement;
  private readonly railPlanSlot: HTMLDivElement;
  private readonly railBtwSlot: HTMLDivElement;
  private readonly railChangesBadge: HTMLSpanElement;
  private readonly backdropEl: HTMLDivElement;
  private readonly outerSplitterEl: HTMLDivElement;
  private readonly panelEl: HTMLElement;
  private readonly headerTabsWrapEl: HTMLDivElement;
  private readonly plusBtn: HTMLButtonElement;
  private readonly maxBtn: HTMLButtonElement;
  private readonly backBtn: HTMLButtonElement;
  private readonly forwardBtn: HTMLButtonElement;
  private readonly breadcrumbEl: HTMLElement;
  private breadcrumbEntries: BreadcrumbDomEntry[] = [];
  private lastBreadcrumbSig = "";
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
  private treeHidden = true;
  private displayMode: PanelDisplayMode = "rail";

  private splitVisible = false;
  private lastDomStructureKey = "";
  private draggingTab: { groupId: EditorGroupId; tabId: string } | null = null;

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
    const modSplitDown = cb.isMac ? "⇧⌘\\" : "Ctrl+Shift+\\";
    const modUntitled = cb.isMac ? "⌥⌘N" : "Ctrl+Alt+N";

    // 1. Collapsed right rail (44px).
    this.railPlanSlot = el("div", { className: "sag-rail-plan-slot" });
    this.railBtwSlot = el("div", { className: "sag-rail-btw-slot" });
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
      this.railBtwSlot,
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

    // 3. Expanded panel header (single-pane tab strip + + button + maximize + collapse).
    const rootGroup = this.createGroupRecord(DEFAULT_ROOT_GROUP_ID);
    this.groups.set(DEFAULT_ROOT_GROUP_ID, rootGroup);

    this.plusBtn = iconBtn("plus", "sag-rpanel-icon-btn sag-no-drag", "Open panel tab", (ev) => {
      ev.stopPropagation();
      const items: RowMenuItem[] = [
        { label: "New Untitled File", shortcut: modUntitled, onSelect: () => this.cb.onRequestNewUntitledFile?.() },
        ...(this.cb.onRequestNewSideQuestion
          ? [{ label: "New Side Question", onSelect: () => this.cb.onRequestNewSideQuestion?.() }]
          : []),
        { label: "Files", separatorBefore: true, onSelect: () => this.openSurfaceTab(FILES_TAB_ID) },
        { label: `Quick Open (${modQuick})`, onSelect: () => this.cb.onRequestQuickOpen?.() },
        { label: "Changes", onSelect: () => this.openSurfaceTab(CHANGES_TAB_ID) },
        { label: "Terminal", onSelect: () => this.openSurfaceTab(TERMINAL_TAB_ID) },
      ];
      this.appendSideQuestionMenuItems(items);
      openRowMenu(this.plusBtn, items);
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

    this.headerTabsWrapEl = el("div", { className: "sag-rpanel-tabs-wrap" }, [
      rootGroup.tabListEl,
      this.plusBtn,
    ]);

    const headerRow = el("header", { className: "sag-rpanel-header sag-titlebar-drag" }, [
      this.headerTabsWrapEl,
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
      this.openMoreMenu(modSplit, modSplitDown, modUntitled);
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

    // 5. Split body: [contentHostEl (reconciled binary split tree)] [innerSplitterEl] [treeColumnEl].
    this.contentHostEl = el("div", { className: "sag-rpanel-content-host" }, [
      rootGroup.containerEl,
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
    return listLeaves(this.layoutTree).length > 1;
  }

  public isSplitVisible(): boolean {
    return this.splitVisible;
  }

  /** Returns true when any editor group holds an editor-tier tab. */
  public isEditorTier(): boolean {
    for (const group of this.groups.values()) {
      if (group.store.isEditorTierActive()) {
        return true;
      }
    }
    return false;
  }

  public getFocusedGroup(): EditorGroupId {
    return this.effectiveFocusedGroupId();
  }

  public getLayoutTree(): EditorLayoutNode {
    return this.layoutTree;
  }

  public getGroupIds(): EditorGroupId[] {
    return listLeaves(this.layoutTree);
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
    if (!this.collapsed) {
      this.renderTabsAndActiveBody();
    }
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
    let openedDefaultFiles = false;
    if (!next && !this.hasAnyTabs()) {
      const targetId = this.effectiveFocusedGroupId();
      this.ensureFilesTabInGroup(targetId);
      this.focusedGroupId = targetId;
      this.treeHidden = false;
      openedDefaultFiles = true;
    }
    this.collapsed = next;
    if (next) {
      this.maximized = false;
      for (const groupId of this.groups.keys()) {
        this.deactivateGroup(groupId);
      }
      this.syncLayout();
    } else {
      // Un-hide panel and content host before rendering/activating tabs so
      // controllers (e.g. xterm FitAddon / focus) observe live dimensions.
      this.syncLayout();
      this.renderTabsAndActiveBody();
      if (openedDefaultFiles) {
        this.emitTabs();
      }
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
    const wasCollapsed = this.collapsed;
    let openedDefaultFiles = false;
    if (this.collapsed) {
      if (!this.hasAnyTabs()) {
        const targetId = this.effectiveFocusedGroupId();
        this.ensureFilesTabInGroup(targetId);
        this.focusedGroupId = targetId;
        this.treeHidden = false;
        openedDefaultFiles = true;
      }
      this.collapsed = false;
      this.maximized = true;
    } else {
      this.maximized = !this.maximized;
    }
    this.syncLayout();
    if (wasCollapsed) {
      this.renderTabsAndActiveBody();
      if (openedDefaultFiles) {
        this.emitTabs();
      }
      this.emitGeometry();
    }
  }

  /**
   * Focuses the editor group at 0-based visual DFS index (`Cmd/Ctrl+1..9`).
   * When auto-collapsed in narrow/drawer mode, switches which leaf is displayed
   * in the single slot so every group remains reachable without losing layout.
   */
  public focusGroupByIndex(index: number): boolean {
    if (this.collapsed) return false;
    const leaves = listLeaves(this.layoutTree);
    const targetId = leaves[index];
    if (!targetId) return false;
    return this.focusGroupById(targetId);
  }

  /** Focuses a specific editor group by its stable ID. */
  public focusGroupById(groupId: EditorGroupId): boolean {
    if (this.collapsed) return false;
    const group = this.groups.get(groupId);
    if (!group) return false;
    const leaves = listLeaves(this.layoutTree);
    if (!leaves.includes(groupId)) return false;

    const prevFocused = this.focusedGroupId;
    this.focusedGroupId = groupId;

    if (!this.splitVisible && leaves.length > 1) {
      if (prevFocused !== groupId) {
        this.deactivateGroup(prevFocused);
      }
      this.syncLayout();
      this.renderTabsAndActiveBody();
      this.emitTabs();
    } else {
      this.syncFocusClasses();
      if (prevFocused !== groupId) {
        this.syncNavBar();
        this.emitTabs();
      }
    }

    const activeId = group.store.getActiveId();
    const activeKey = groupControllerKey(groupId, activeId);
    const activeCtrl = this.controllers.get(activeKey);
    if (activeCtrl && typeof activeCtrl.focus === "function") {
      activeCtrl.focus();
      if (document.activeElement instanceof Node && this.panelEl.contains(document.activeElement)) {
        return true;
      }
    }
    const box = this.bodyContainers.get(activeKey);
    const focusTarget =
      box?.querySelector<HTMLElement>(".cm-content, textarea, [tabindex='0']") ??
      box?.querySelector<HTMLElement>("[tabindex='-1']") ??
      group.tabNodes.get(activeId)?.tabBtn ??
      group.tabListEl.querySelector<HTMLElement>(
        `[data-tab-id="${CSS.escape(activeId)}"]`,
      ) ??
      this.panelEl;
    focusTarget?.focus({ preventScroll: true });
    return true;
  }

  /**
   * Splits the currently focused editor group along `dir` ("row" = right, "col" = down),
   * duplicating the active file tab (sharing FileDocument) or moving a singleton tab
   * into the new sibling leaf, up to MAX_EDITOR_GROUPS (9).
   */
  public splitFocusedGroup(dir: SplitDirection): void {
    const leaves = listLeaves(this.layoutTree);
    if (leaves.length >= MAX_EDITOR_GROUPS) {
      this.announce(`Maximum of ${MAX_EDITOR_GROUPS} editor groups reached.`);
      return;
    }
    const gId = this.effectiveFocusedGroupId();
    const group = this.groups.get(gId);
    if (!group) return;

    let target = group.store.getActiveTabOrNull();
    if (!target || target.kind === "files") {
      const fallback = group.store.getTabs().find((t) => t.closable && t.kind !== "files");
      if (!fallback) {
        this.announce("Open a file to split the editor.");
        return;
      }
      target = fallback;
    }
    this.splitTab(target.id, gId, dir);
  }

  /** Splits a specific tab from `fromGroupId` into a new sibling leaf along `dir`. */
  public splitTab(tabId: string, fromGroupId: EditorGroupId, dir: SplitDirection): void {
    const fromGroup = this.groups.get(fromGroupId);
    const tab = fromGroup?.store.findTab(tabId);
    if (!fromGroup || !tab || !tab.closable || tab.kind === "files") return;

    const leaves = listLeaves(this.layoutTree);
    if (leaves.length >= MAX_EDITOR_GROUPS) {
      this.announce(`Maximum of ${MAX_EDITOR_GROUPS} editor groups reached.`);
      return;
    }

    const newGroupId = allocateNextGroupId(this.groups.keys());
    const newSplitId = allocateNextSplitId(this.layoutTree);
    const nextTree = splitLeaf(this.layoutTree, fromGroupId, newGroupId, newSplitId, dir);
    if (nextTree === this.layoutTree) {
      this.announce("Maximum split depth reached.");
      return;
    }

    if (tab.kind === "file" && tab.path) {
      const secondCtrl = this.cb.onBuildFileController?.(tab.path, newGroupId) ?? null;
      if (!secondCtrl) return;
      this.setCollapsed(false);
      this.layoutTree = nextTree;
      const nextGroup = this.createGroupRecord(newGroupId);
      this.groups.set(newGroupId, nextGroup);
      this.openBodyTab(
        {
          ...tab,
          preview: false,
        },
        secondCtrl,
        true,
        newGroupId,
      );
      return;
    }

    // Singleton tab: only split if the source group still has another tab to keep alive.
    if (fromGroup.store.tabCount() <= 1) {
      this.announce("Open another tab before splitting this view.");
      return;
    }

    this.setCollapsed(false);
    this.layoutTree = nextTree;
    const nextGroup = this.createGroupRecord(newGroupId);
    this.groups.set(newGroupId, nextGroup);
    this.moveTabToGroup(tab.id, fromGroupId, newGroupId);
  }

  /** Closes the currently focused editor group (if more than one group exists). */
  public closeFocusedGroup(): void {
    this.closeGroup(this.effectiveFocusedGroupId());
  }

  /**
   * Closes `groupId`, merging its remaining tabs into a neighbor leaf and
   * transferring the pinned `Files` home tab cleanly if `groupId` owned it.
   * Never closes the sole remaining group.
   */
  public closeGroup(groupId: EditorGroupId): void {
    const leaves = listLeaves(this.layoutTree);
    if (leaves.length <= 1) return;
    const idx = leaves.indexOf(groupId);
    if (idx < 0) return;

    const group = this.groups.get(groupId);
    if (!group) return;

    const targetId = leaves[idx - 1] ?? leaves[idx + 1];
    if (!targetId) return;
    const targetGroup = this.groups.get(targetId);
    if (!targetGroup) return;

    const wasFocused = this.focusedGroupId === groupId;
    const closingActiveId = group.store.getActiveId();

    if (groupId === this.homeGroupId) {
      this.homeGroupId = targetId;
    }

    const tabs = [...group.store.getTabs()];
    for (const tab of tabs) {
      if (!tab.closable) continue;
      if (targetGroup.store.findTab(tab.id)) {
        this.disposeTabController(groupId, tab.id);
      } else {
        this.relocateControllerAndContainer(tab.id, groupId, targetId);
        targetGroup.store.openTab({ ...tab, preview: false });
      }
      group.store.closeTab(tab.id);
    }

    this.deactivateGroup(groupId);
    const nextTree = removeLeaf(this.layoutTree, groupId);
    if (!nextTree) return;
    this.layoutTree = nextTree;
    group.containerEl.remove();
    this.groups.delete(groupId);

    if (wasFocused) {
      if (closingActiveId && targetGroup.store.findTab(closingActiveId)) {
        targetGroup.store.activate(closingActiveId);
      }
      this.focusedGroupId = targetId;
    }
    this.afterTabStoreMutation();
  }

  /** Merges all editor groups into a single root leaf, deduping duplicate file views cleanly. */
  public joinAllGroups(): void {
    const leaves = listLeaves(this.layoutTree);
    if (leaves.length <= 1) return;

    const targetId = leaves.includes(this.homeGroupId) ? this.homeGroupId : (leaves[0] ?? DEFAULT_ROOT_GROUP_ID);
    const targetGroup = this.groups.get(targetId);
    if (!targetGroup) return;

    const focusedActiveId = this.getActiveTabId(this.focusedGroupId);

    for (const leafId of leaves) {
      if (leafId === targetId) continue;
      const group = this.groups.get(leafId);
      if (!group) continue;
      const tabs = [...group.store.getTabs()];
      for (const tab of tabs) {
        if (!tab.closable) continue;
        if (targetGroup.store.findTab(tab.id)) {
          this.disposeTabController(leafId, tab.id);
        } else {
          this.relocateControllerAndContainer(tab.id, leafId, targetId);
          targetGroup.store.openTab({ ...tab, preview: false });
        }
        group.store.closeTab(tab.id);
      }
      this.deactivateGroup(leafId);
      group.containerEl.remove();
      this.groups.delete(leafId);
    }

    this.layoutTree = { kind: "leaf", groupId: targetId };
    if (focusedActiveId && targetGroup.store.findTab(focusedActiveId)) {
      targetGroup.store.activate(focusedActiveId);
    }
    this.focusedGroupId = targetId;
    this.afterTabStoreMutation();
  }

  /** Moves a closable tab from `fromGroupId` to `toGroupId` without losing controller state. */
  public moveTabToGroup(
    tabId: string,
    fromGroupId: EditorGroupId,
    toGroupId: EditorGroupId,
  ): void {
    if (fromGroupId === toGroupId) return;
    const fromGroup = this.groups.get(fromGroupId);
    const toGroup = this.groups.get(toGroupId);
    if (!fromGroup || !toGroup) return;

    const tab = fromGroup.store.findTab(tabId);
    if (!tab || !tab.closable) return;

    if (tab.kind === "file" && toGroup.store.findTab(tabId)) {
      // Destination group already has this file open: drop the duplicate view cleanly.
      this.disposeTabController(fromGroupId, tabId);
      fromGroup.store.closeTab(tabId);
      toGroup.store.activate(tabId);
    } else {
      this.relocateControllerAndContainer(tabId, fromGroupId, toGroupId);
      fromGroup.store.closeTab(tabId);
      toGroup.store.openTab({ ...tab, preview: false });
    }

    this.focusedGroupId = toGroupId;
    this.pruneIfEmptyGroup(fromGroupId, toGroupId);
    this.collapsed = false;
    this.afterTabStoreMutation();
  }

  /** Moves a closable tab to the next editor group in visual DFS order (wrapping around). */
  public moveTabToNextGroup(tabId: string, fromGroupId: EditorGroupId): void {
    const leaves = listLeaves(this.layoutTree);
    if (leaves.length <= 1) return;
    const idx = leaves.indexOf(fromGroupId);
    if (idx < 0) return;
    const nextGroupId = leaves[(idx + 1) % leaves.length];
    if (!nextGroupId || nextGroupId === fromGroupId) return;
    this.moveTabToGroup(tabId, fromGroupId, nextGroupId);
  }

  /** Registers the live Changes tab controller. */
  public setChangesController(ctrl: PanelBodyTab): void {
    this.changesController = ctrl;
    const groupId = this.findTabGroup(CHANGES_TAB_ID);
    if (groupId !== null) {
      this.controllers.set(groupControllerKey(groupId, CHANGES_TAB_ID), ctrl);
    }
  }

  /** Registers the live Terminal tab controller. */
  public setTerminalController(ctrl: PanelBodyTab): void {
    this.terminalController = ctrl;
    const groupId = this.findTabGroup(TERMINAL_TAB_ID);
    if (groupId !== null) {
      this.controllers.set(groupControllerKey(groupId, TERMINAL_TAB_ID), ctrl);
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
    const wasCollapsed = this.collapsed;
    const prevTreeHidden = this.treeHidden;

    if (tabId === FILES_TAB_ID) {
      const existingGroupId = this.findTabGroup(FILES_TAB_ID);
      const targetGroupId = existingGroupId ?? this.effectiveFocusedGroupId();
      if (!this.groups.has(targetGroupId)) return;
      this.ensureFilesTabInGroup(targetGroupId);
      this.focusedGroupId = targetGroupId;
      this.treeHidden = false;
      this.collapsed = false;
      this.afterTabStoreMutation();
      if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
        this.emitGeometry();
      }
      return;
    }

    // Expanding from collapsed into Terminal or Changes must not drag along a
    // stale companion File Explorer tree column from a prior session or default.
    if (wasCollapsed && this.findTabGroup(FILES_TAB_ID) === null) {
      this.treeHidden = true;
    }

    const existingGroupId = this.findTabGroup(tabId);
    if (existingGroupId !== null) {
      const existingGroup = this.groups.get(existingGroupId);
      if (existingGroup) {
        existingGroup.store.activate(tabId);
        this.focusedGroupId = existingGroupId;
      }
      this.collapsed = false;
      this.afterTabStoreMutation();
      if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
        this.emitGeometry();
      }
      return;
    }

    const targetGroupId = this.effectiveFocusedGroupId();
    const targetGroup = this.groups.get(targetGroupId);
    if (!targetGroup) return;

    if (tabId === CHANGES_TAB_ID) {
      if (!this.changesController) return;
      this.controllers.set(groupControllerKey(targetGroupId, CHANGES_TAB_ID), this.changesController);
      targetGroup.store.openTab({
        id: CHANGES_TAB_ID,
        kind: "changes",
        title: "Changes",
        closable: true,
      });
    } else if (tabId === TERMINAL_TAB_ID) {
      if (!this.terminalController) return;
      this.controllers.set(groupControllerKey(targetGroupId, TERMINAL_TAB_ID), this.terminalController);
      targetGroup.store.openTab({
        id: TERMINAL_TAB_ID,
        kind: "terminal",
        title: "Terminal",
        closable: true,
      });
    }
    this.focusedGroupId = targetGroupId;
    this.collapsed = false;
    this.afterTabStoreMutation();
    if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
      this.emitGeometry();
    }
  }

  /**
   * Opens or focuses a custom body tab (such as `PlanViewerTab` or a file
   * viewer/editor tab), keeping existing tab DOM containers alive.
   */
  public openBodyTab(
    desc: PanelTabDescriptor,
    controller: PanelBodyTab,
    focusPanel = true,
    targetGroupId?: EditorGroupId,
  ): void {
    const wasCollapsed = this.collapsed;
    const prevTreeHidden = this.treeHidden;
    const resolvedId: EditorGroupId =
      targetGroupId && this.groups.has(targetGroupId)
        ? targetGroupId
        : this.effectiveFocusedGroupId();

    const targetGroup = this.groups.get(resolvedId);
    if (!targetGroup) return;

    // Non-file singleton tabs can only live in one group at a time; move cleanly if open elsewhere.
    if (isSingletonTabKind(desc.kind)) {
      for (const [otherId, otherGroup] of this.groups) {
        if (otherId === resolvedId) continue;
        if (otherGroup.store.findTab(desc.id)) {
          const otherKey = groupControllerKey(otherId, desc.id);
          const otherCtrl = this.controllers.get(otherKey);
          if (otherCtrl === controller) {
            this.relocateControllerAndContainer(desc.id, otherId, resolvedId);
          } else {
            this.disposeTabController(otherId, desc.id);
          }
          otherGroup.store.closeTab(desc.id);
          this.pruneIfEmptyGroup(otherId, resolvedId);
        }
      }
    }

    const key = groupControllerKey(resolvedId, desc.id);
    const existing = this.controllers.get(key);
    if (existing && existing !== controller) {
      existing.dispose?.();
      this.removeBodyContainer(key);
    }
    this.controllers.set(key, controller);
    const { evictedTabId } = targetGroup.store.openTab(desc);
    if (evictedTabId && evictedTabId !== desc.id) {
      this.disposeTabController(resolvedId, evictedTabId);
    }
    if (desc.kind === "files") {
      this.treeHidden = false;
    } else if (wasCollapsed && this.findTabGroup(FILES_TAB_ID) === null) {
      this.treeHidden = true;
    }
    this.focusedGroupId = resolvedId;
    this.collapsed = false;
    this.afterTabStoreMutation();
    if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
      this.emitGeometry();
    }
    if (focusPanel) {
      this.panelEl.focus({ preventScroll: true });
    }
  }

  public pinTab(id: string, groupId?: EditorGroupId): void {
    let changed = false;
    const targets: EditorGroupId[] = groupId !== undefined ? [groupId] : [...this.groups.keys()];
    for (const gId of targets) {
      if (this.groups.get(gId)?.store.pinTab(id)) {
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
    for (const group of this.groups.values()) {
      if (group.store.setTabDirty(id, dirty)) {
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
    for (const group of this.groups.values()) {
      if (group.store.setTabRestored(id, restored)) {
        changed = true;
      }
    }
    if (changed) {
      this.renderTabsAndActiveBody();
    }
  }

  /** Closes a tab immediately without prompting canClose() (used after explicit Discard). */
  public forceCloseTab(id: string, groupId?: EditorGroupId): void {
    let closed = false;
    let closedFiles = false;
    const targets: EditorGroupId[] = groupId !== undefined ? [groupId] : [...this.groups.keys()];
    for (const gId of targets) {
      const group = this.groups.get(gId);
      const desc = group?.store.findTab(id);
      if (!group || !desc || !desc.closable) continue;
      if (desc.kind === "files") {
        closedFiles = true;
      }
      this.disposeTabController(gId, id);
      group.store.closeTab(id);
      this.pruneIfEmptyGroup(gId);
      closed = true;
    }
    if (!closed) return;
    let geomChanged = false;
    if (closedFiles && !this.treeHidden) {
      this.treeHidden = true;
      geomChanged = true;
    }
    if (this.collapseIfEmpty()) {
      geomChanged = true;
    }
    this.afterTabStoreMutation();
    if (geomChanged) {
      this.emitGeometry();
    }
  }

  public setTabDeleted(id: string, deleted: boolean): void {
    let changed = false;
    for (const group of this.groups.values()) {
      if (group.store.setTabDeleted(id, deleted)) {
        changed = true;
      }
    }
    if (changed) {
      this.renderTabsAndActiveBody();
    }
  }

  /** Updates the title of an open tab across groups and refreshes tab/rail chrome. */
  public setTabTitle(id: string, title: string): void {
    let changed = false;
    for (const [gId, group] of this.groups) {
      if (group.store.setTabTitle(id, title)) {
        changed = true;
      }
      const ctrl = this.controllers.get(groupControllerKey(gId, id));
      if (ctrl && ctrl.title !== title) {
        ctrl.title = title;
        changed = true;
      }
    }
    if (changed) {
      this.renderRailPlanIcons();
      this.renderRailBtwIcons();
      this.renderTabsAndActiveBody();
    }
  }

  public getActiveTabId(groupId?: EditorGroupId): string {
    const gId = groupId ?? this.effectiveFocusedGroupId();
    return this.groups.get(gId)?.store.getActiveId() ?? "";
  }

  public getActiveTab(groupId?: EditorGroupId): PanelTabDescriptor {
    const gId = groupId ?? this.effectiveFocusedGroupId();
    const group = this.groups.get(gId) ?? this.groups.get(this.homeGroupId);
    return group ? group.store.getActiveTab() : createFilesHomeTab();
  }

  public getActiveTabOrNull(groupId?: EditorGroupId): PanelTabDescriptor | null {
    const gId = groupId ?? this.effectiveFocusedGroupId();
    const group = this.groups.get(gId) ?? this.groups.get(this.homeGroupId);
    return group ? group.store.getActiveTabOrNull() : null;
  }

  public getActiveController(): PanelBodyTab | undefined {
    const gId = this.effectiveFocusedGroupId();
    const id = this.groups.get(gId)?.store.getActiveId();
    if (!id) return undefined;
    return this.controllers.get(groupControllerKey(gId, id));
  }

  public getController(id: string, groupId?: EditorGroupId): PanelBodyTab | undefined {
    if (groupId !== undefined) {
      return this.controllers.get(groupControllerKey(groupId, id));
    }
    const primary = this.effectiveFocusedGroupId();
    const focusedMatch = this.controllers.get(groupControllerKey(primary, id));
    if (focusedMatch) return focusedMatch;
    for (const leafId of listLeaves(this.layoutTree)) {
      if (leafId === primary) continue;
      const found = this.controllers.get(groupControllerKey(leafId, id));
      if (found) return found;
    }
    return undefined;
  }

  public getControllers(): ReadonlyMap<string, PanelBodyTab> {
    return this.controllers;
  }

  public navigateBack(): void {
    const gId = this.effectiveFocusedGroupId();
    if (this.groups.get(gId)?.store.goBack()) {
      this.afterTabStoreMutation();
    }
  }

  public navigateForward(): void {
    const gId = this.effectiveFocusedGroupId();
    if (this.groups.get(gId)?.store.goForward()) {
      this.afterTabStoreMutation();
    }
  }

  /** Closes a tab after running its optional `canClose()` unsaved-changes guard. */
  public async requestCloseTab(id?: string, groupId?: EditorGroupId): Promise<boolean> {
    const gId = groupId ?? this.effectiveFocusedGroupId();
    const group = this.groups.get(gId);
    if (!group) return false;
    const targetId = id ?? group.store.getActiveId();
    const desc = group.store.findTab(targetId);
    if (!desc || !desc.closable) return false;

    const activeBeforeGuard = document.activeElement;
    const wasInTabListBefore = Boolean(
      activeBeforeGuard instanceof Node && group.tabListEl.contains(activeBeforeGuard),
    );
    const wasInPanelBefore = Boolean(
      activeBeforeGuard instanceof Node && this.panelEl.contains(activeBeforeGuard),
    );

    const ctrl = this.controllers.get(groupControllerKey(gId, targetId));
    if (ctrl?.canClose) {
      const ok = await ctrl.canClose();
      if (!ok) return false;
    }

    const activeBeforeDispose = document.activeElement;
    const focusDroppedToBody =
      !activeBeforeDispose || (Boolean(document.body) && activeBeforeDispose === document.body);
    const focusWasInTabList =
      (activeBeforeDispose instanceof Node && group.tabListEl.contains(activeBeforeDispose)) ||
      (wasInTabListBefore && focusDroppedToBody);
    const focusWasInPanel =
      (activeBeforeDispose instanceof Node && this.panelEl.contains(activeBeforeDispose)) ||
      (wasInPanelBefore && focusDroppedToBody);

    const closeId = ctrl?.id || targetId;
    const closedFiles = desc.kind === "files";
    this.disposeTabController(gId, closeId);
    group.store.closeTab(closeId);
    this.pruneIfEmptyGroup(gId);
    let geomChanged = false;
    if (closedFiles && !this.treeHidden) {
      this.treeHidden = true;
      geomChanged = true;
    }
    if (this.collapseIfEmpty()) {
      geomChanged = true;
    }
    this.afterTabStoreMutation();
    if (geomChanged) {
      this.emitGeometry();
    }
    if (!this.collapsed) {
      if (focusWasInTabList) {
        const survivingGroup = this.groups.get(gId);
        const nextActiveId = survivingGroup?.store.getActiveId();
        const nextTabBtn =
          survivingGroup && nextActiveId
            ? survivingGroup.tabNodes.get(nextActiveId)?.tabBtn ??
              survivingGroup.tabListEl.querySelector<HTMLElement>(
                `[data-tab-id="${CSS.escape(nextActiveId)}"]`,
              )
            : null;
        if (nextTabBtn) {
          nextTabBtn.focus({ preventScroll: true });
        } else {
          this.focusGroupById(this.effectiveFocusedGroupId());
        }
      } else if (
        focusWasInPanel &&
        (!(document.activeElement instanceof Node) || !this.panelEl.contains(document.activeElement))
      ) {
        this.focusGroupById(this.effectiveFocusedGroupId());
      }
    }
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

    // Remove stale plan tabs from non-home groups first; restore session plan tabs into homeGroupId.
    for (const [gId, group] of [...this.groups.entries()]) {
      if (gId === this.homeGroupId) continue;
      const removed = group.store.replacePlanTabs([], null);
      for (const oldId of removed) {
        const key = groupControllerKey(gId, oldId);
        const ctrl = this.controllers.get(key);
        ctrl?.dispose?.();
        this.controllers.delete(key);
        this.removeBodyContainer(key);
        if (group.lastActivatedKey === key) {
          group.lastActivatedKey = null;
        }
      }
      this.pruneIfEmptyGroup(gId);
    }

    const homeGroup = this.groups.get(this.homeGroupId);
    if (homeGroup) {
      const removedHome = homeGroup.store.replacePlanTabs(descriptors, preferredActiveId);
      for (const oldId of removedHome) {
        const key = groupControllerKey(this.homeGroupId, oldId);
        const ctrl = this.controllers.get(key);
        ctrl?.dispose?.();
        this.controllers.delete(key);
        this.removeBodyContainer(key);
        if (homeGroup.lastActivatedKey === key) {
          homeGroup.lastActivatedKey = null;
        }
      }
    }

    for (const pc of planControllers) {
      const key = groupControllerKey(this.homeGroupId, pc.id);
      const prev = this.controllers.get(key);
      if (prev && prev !== pc) {
        prev.dispose?.();
        this.removeBodyContainer(key);
      }
      this.controllers.set(key, pc);
    }

    const wasCollapsed = this.collapsed;
    const prevTreeHidden = this.treeHidden;
    if (autoExpandIfActivePlan && preferredActiveId?.startsWith("plan:")) {
      if (wasCollapsed && this.findTabGroup(FILES_TAB_ID) === null) {
        this.treeHidden = true;
      }
      this.collapsed = false;
      this.focusedGroupId = this.homeGroupId;
    } else if (!this.collapsed && !this.hasAnyTabs()) {
      this.collapseIfEmpty();
    }
    this.renderRailPlanIcons();
    this.syncLayout();
    this.renderTabsAndActiveBody();
    if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
      this.emitGeometry();
    }
  }

  /**
   * Swaps session-scoped `btw:*` tabs when activating a different chat session
   * while preserving open `file:*`, `plan:*`, and workspace tabs.
   */
  public replaceBtwTabs(
    btwControllers: readonly PanelBodyTab[],
    preferredActiveId: string | null,
    autoExpandIfActiveBtw = false,
  ): void {
    const descriptors: PanelTabDescriptor[] = btwControllers.map((bc) => ({
      id: bc.id,
      kind: "btw",
      title: bc.title,
      closable: true,
    }));

    // Remove stale btw tabs from non-home groups first; restore session btw tabs into homeGroupId.
    for (const [gId, group] of [...this.groups.entries()]) {
      if (gId === this.homeGroupId) continue;
      const removed = group.store.replaceBtwTabs([], null);
      for (const oldId of removed) {
        const key = groupControllerKey(gId, oldId);
        const ctrl = this.controllers.get(key);
        ctrl?.dispose?.();
        this.controllers.delete(key);
        this.removeBodyContainer(key);
        if (group.lastActivatedKey === key) {
          group.lastActivatedKey = null;
        }
      }
      this.pruneIfEmptyGroup(gId);
    }

    const homeGroup = this.groups.get(this.homeGroupId);
    if (homeGroup) {
      const removedHome = homeGroup.store.replaceBtwTabs(descriptors, preferredActiveId);
      for (const oldId of removedHome) {
        const key = groupControllerKey(this.homeGroupId, oldId);
        const ctrl = this.controllers.get(key);
        ctrl?.dispose?.();
        this.controllers.delete(key);
        this.removeBodyContainer(key);
        if (homeGroup.lastActivatedKey === key) {
          homeGroup.lastActivatedKey = null;
        }
      }
    }

    for (const bc of btwControllers) {
      const key = groupControllerKey(this.homeGroupId, bc.id);
      const prev = this.controllers.get(key);
      if (prev && prev !== bc) {
        prev.dispose?.();
        this.removeBodyContainer(key);
      }
      this.controllers.set(key, bc);
    }

    const wasCollapsed = this.collapsed;
    const prevTreeHidden = this.treeHidden;
    if (autoExpandIfActiveBtw && preferredActiveId?.startsWith("btw:")) {
      if (wasCollapsed && this.findTabGroup(FILES_TAB_ID) === null) {
        this.treeHidden = true;
      }
      this.collapsed = false;
      this.focusedGroupId = this.homeGroupId;
    } else if (!this.collapsed && !this.hasAnyTabs()) {
      this.collapseIfEmpty();
    }
    this.renderRailBtwIcons();
    this.syncLayout();
    this.renderTabsAndActiveBody();
    if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
      this.emitGeometry();
    }
  }

  /**
   * Replaces workspace-scoped `file:*` tabs across an arbitrary N-group layout tree
   * on workspace switch, delegating controller creation to `buildFileController`.
   */
  public replaceWorkspaceFileGroups(
    layout: EditorLayoutNode,
    specs: readonly WorkspaceGroupMountSpec[],
    focusedGroupId: EditorGroupId,
    buildFileController?: ((relPath: string, groupId: EditorGroupId) => PanelBodyTab) | undefined,
    options?: { disposeRemoved?: boolean },
  ): void {
    const disposeRemoved = options?.disposeRemoved ?? true;
    const nextLeaves = listLeaves(layout);
    const nextLeafSet = new Set(nextLeaves);
    const primaryLeafId = nextLeaves[0] ?? DEFAULT_ROOT_GROUP_ID;

    // Preserve any live Files/Changes/Terminal singleton tabs across workspace switch by moving
    // them into the primary leaf if their previous group is going away.
    for (const singletonId of [FILES_TAB_ID, CHANGES_TAB_ID, TERMINAL_TAB_ID] as const) {
      const curGroupId = this.findTabGroup(singletonId);
      if (curGroupId && !nextLeafSet.has(curGroupId)) {
        const curGroup = this.groups.get(curGroupId);
        if (curGroup) {
          if (!this.groups.has(primaryLeafId)) {
            this.groups.set(primaryLeafId, this.createGroupRecord(primaryLeafId));
          }
          const primaryGroup = this.groups.get(primaryLeafId);
          const desc = curGroup.store.findTab(singletonId);
          if (primaryGroup && desc) {
            this.relocateControllerAndContainer(singletonId, curGroupId, primaryLeafId);
            curGroup.store.closeTab(singletonId);
            primaryGroup.store.openTab(desc);
          }
        }
      }
    }

    // Ensure every leaf in the new tree has a GroupRecord.
    for (const leafId of nextLeaves) {
      if (!this.groups.has(leafId)) {
        this.groups.set(leafId, this.createGroupRecord(leafId));
      }
    }

    this.homeGroupId = primaryLeafId;

    // Clean up groups that are no longer in the new tree.
    for (const [oldId, oldGroup] of [...this.groups.entries()]) {
      if (nextLeafSet.has(oldId)) continue;
      for (const tab of [...oldGroup.store.getTabs()]) {
        if (!tab.closable) continue;
        if (disposeRemoved) {
          this.disposeTabController(oldId, tab.id);
        } else {
          const key = groupControllerKey(oldId, tab.id);
          this.controllers.delete(key);
          this.removeBodyContainer(key);
        }
        oldGroup.store.closeTab(tab.id);
      }
      this.deactivateGroup(oldId);
      oldGroup.containerEl.remove();
      this.groups.delete(oldId);
    }

    this.layoutTree = layout;
    const specsById = new Map(specs.map((s) => [s.id, s]));

    for (const leafId of nextLeaves) {
      const group = this.groups.get(leafId);
      if (!group) continue;
      const spec = specsById.get(leafId) ?? { id: leafId, filePaths: [], activeTab: undefined };
      const removed = group.store.replaceWorkspaceFileTabs(spec.filePaths, spec.activeTab);
      for (const id of removed) {
        if (disposeRemoved) {
          this.disposeTabController(leafId, id);
        } else {
          const key = groupControllerKey(leafId, id);
          this.controllers.delete(key);
          this.removeBodyContainer(key);
          if (group.lastActivatedKey === key) {
            group.lastActivatedKey = null;
          }
        }
      }
      if (buildFileController) {
        for (const rel of spec.filePaths) {
          const id = fileTabId(rel);
          const key = groupControllerKey(leafId, id);
          const nextCtrl = buildFileController(rel, leafId);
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

    let geomChanged = false;
    if (!this.collapsed && !this.hasAnyTabs()) {
      const wantsFilesHome = specs.some((s) => s.activeTab === FILES_TAB_ID);
      if (wantsFilesHome) {
        this.ensureFilesTabInGroup(primaryLeafId);
        if (this.treeHidden) {
          this.treeHidden = false;
          geomChanged = true;
        }
      } else if (this.collapseIfEmpty()) {
        geomChanged = true;
      }
    }

    this.focusedGroupId = nextLeafSet.has(focusedGroupId) ? focusedGroupId : primaryLeafId;
    this.syncLayout();
    this.renderTabsAndActiveBody();
    if (geomChanged) {
      this.emitGeometry();
    }
  }

  /** Single-group convenience wrapper for callers resetting to one leaf. */
  public replaceWorkspaceFileTabs(
    filePaths: readonly string[],
    preferredActiveTab: string | undefined,
    buildFileController?: ((relPath: string, groupId: EditorGroupId) => PanelBodyTab) | undefined,
    options?: { disposeRemoved?: boolean },
  ): void {
    this.replaceWorkspaceFileGroups(
      { kind: "leaf", groupId: DEFAULT_ROOT_GROUP_ID },
      [{ id: DEFAULT_ROOT_GROUP_ID, filePaths, activeTab: preferredActiveTab }],
      DEFAULT_ROOT_GROUP_ID,
      buildFileController,
      options,
    );
  }

  /**
   * Prunes any non-home editor group leaf whose tab store is empty (for example,
   * secondary leaves hydrated from persisted state whose only tabs were non-persisted
   * singleton or preview views). Ensures focus resolves to a live non-empty leaf and
   * refreshes layout and tabs when anything changed.
   */
  public pruneEmptyGroups(): void {
    let changed = false;
    for (const leafId of listLeaves(this.layoutTree)) {
      const group = this.groups.get(leafId);
      if (!group || !group.store.isEmpty()) continue;
      const before = this.groups.size;
      this.pruneIfEmptyGroup(leafId, this.homeGroupId);
      if (this.groups.size !== before) {
        changed = true;
      }
    }

    const liveLeaves = listLeaves(this.layoutTree);
    const focusedGroup = this.groups.get(this.focusedGroupId);
    if (!liveLeaves.includes(this.focusedGroupId) || !focusedGroup || focusedGroup.store.isEmpty()) {
      const nextFocus =
        liveLeaves.find((id) => {
          const g = this.groups.get(id);
          return g !== undefined && !g.store.isEmpty();
        }) ?? this.homeGroupId;
      if (nextFocus !== this.focusedGroupId) {
        this.focusedGroupId = nextFocus;
        changed = true;
      }
    }

    if (!changed) return;
    this.syncLayout();
    this.renderTabsAndActiveBody();
    this.emitTabs();
  }

  /**
   * Promotes an `untitled:*` tab to a disk-backed `file:*` tab across all
   * editor groups after Save As succeeds.
   */
  public promoteUntitledTab(oldId: string, nextRel: string): void {
    const newId = fileTabId(nextRel);
    let anyPromoted = false;

    for (const [gId, group] of [...this.groups.entries()]) {
      const store = group.store;
      if (!store.findTab(oldId)) {
        if (oldId !== newId && store.findTab(newId)) {
          this.disposeTabController(gId, newId);
          store.closeTab(newId);
          this.pruneIfEmptyGroup(gId);
          anyPromoted = true;
        }
        continue;
      }

      if (oldId !== newId && store.findTab(newId)) {
        this.disposeTabController(gId, newId);
      }
      if (!store.promoteUntitledTab(oldId, nextRel)) continue;
      anyPromoted = true;

      const oldKey = groupControllerKey(gId, oldId);
      const newKey = groupControllerKey(gId, newId);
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
      if (group.lastActivatedKey === oldKey) {
        group.lastActivatedKey = newKey;
      }
    }

    if (!anyPromoted) return;
    this.syncLayout();
    this.renderTabsAndActiveBody();
    this.emitTabs();
  }

  /** Remaps open `file:*` tabs and kept-alive containers across ALL groups when a path is renamed/moved. */
  public remapPaths(fromRel: string, toRel: string): void {
    let anyRemapped = false;
    const prefix = `${fromRel}/`;

    for (const [gId, group] of this.groups) {
      const store = group.store;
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
        const destKey = groupControllerKey(gId, destId);
        if (!movingSourceIds.has(destId) && this.controllers.has(destKey)) {
          const destTab = store.getTabs().find((t) => t.id === destId);
          if (!destTab?.dirty) {
            this.disposeTabController(gId, destId);
          }
        }
      }

      const remapped = store.remapPaths(fromRel, toRel);
      if (remapped.length === 0) continue;
      anyRemapped = true;

      for (const { oldId, newId, newPath } of remapped) {
        const oldKey = groupControllerKey(gId, oldId);
        const newKey = groupControllerKey(gId, newId);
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
        if (group.lastActivatedKey === oldKey) {
          group.lastActivatedKey = newKey;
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

  private createGroupRecord(groupId: EditorGroupId): GroupRecord {
    const store = new PanelTabStore({ includeFilesHome: false });
    const tabListEl = el("div", {
      className: "sag-rpanel-tabs sag-no-drag",
      attrs: {
        role: "tablist",
        "aria-label": `Editor group ${groupId} tabs`,
        "data-group-id": groupId,
      },
    });
    const closeGroupBtn = el("button", {
      className: "sag-rpanel-icon-btn sag-rpanel-close-split-btn",
      text: "×",
      title: "Close Editor Group",
      attrs: { type: "button", "aria-label": "Close Editor Group" },
    });
    closeGroupBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.closeGroup(groupId);
    });
    const headerEl = el(
      "div",
      { className: "sag-rpanel-group-header", attrs: { hidden: "" } },
      [closeGroupBtn],
    );
    const bodyHostEl = el("div", { className: "sag-rpanel-group-body" });
    const containerEl = el(
      "div",
      {
        className: "sag-rpanel-group",
        attrs: { "data-group-id": groupId },
      },
      [headerEl, bodyHostEl],
    );

    const onFocus = () => this.setFocusedGroup(groupId);
    containerEl.addEventListener("focusin", onFocus);
    containerEl.addEventListener("pointerdown", onFocus);
    tabListEl.addEventListener("focusin", onFocus);
    tabListEl.addEventListener("pointerdown", onFocus);

    const record: GroupRecord = {
      id: groupId,
      store,
      containerEl,
      headerEl,
      tabListEl,
      tabNodes: new Map(),
      closeGroupBtn,
      bodyHostEl,
      lastActivatedKey: null,
      lastScrolledActiveTabId: null,
    };
    this.wireTabListKeyboard(record);
    this.wireTabListDropZone(record);
    return record;
  }

  private getOrCreateSplitDomNode(splitId: string, dir: SplitDirection): SplitDomNode {
    const existing = this.splitNodes.get(splitId);
    if (existing) {
      return existing;
    }
    const wrapEl = el("div", {
      className: "sag-rpanel-split",
      attrs: { "data-split-id": splitId, "data-dir": dir },
    });
    const dividerEl = el("div", {
      className: "sag-rpanel-split-divider",
      attrs: {
        role: "separator",
        "aria-orientation": dir === "row" ? "vertical" : "horizontal",
        "aria-label": "Resize split editor groups",
        "data-dir": dir,
        tabindex: "0",
      },
    });
    const node: SplitDomNode = { wrapEl, dividerEl };
    this.wireSplitNodeDivider(splitId, node);
    this.splitNodes.set(splitId, node);
    return node;
  }

  private hasAnyTabs(): boolean {
    for (const leafId of listLeaves(this.layoutTree)) {
      const group = this.groups.get(leafId);
      if (group && !group.store.isEmpty()) {
        return true;
      }
    }
    return false;
  }

  private ensureFilesTabInGroup(groupId: EditorGroupId): void {
    const group = this.groups.get(groupId);
    if (!group) return;
    const key = groupControllerKey(groupId, FILES_TAB_ID);
    if (!this.controllers.has(key)) {
      this.mountBuiltInHomeController(groupId);
    }
    if (group.store.findTab(FILES_TAB_ID)) {
      group.store.activate(FILES_TAB_ID);
    } else {
      group.store.openTab(createFilesHomeTab());
    }
  }

  private collapseIfEmpty(): boolean {
    if (this.hasAnyTabs()) return false;
    const changed = !this.collapsed || this.maximized || !this.treeHidden;
    this.collapsed = true;
    this.maximized = false;
    this.treeHidden = true;
    for (const groupId of this.groups.keys()) {
      this.deactivateGroup(groupId);
    }
    return changed;
  }

  private pruneIfEmptyGroup(groupId: EditorGroupId, fallbackFocusId?: EditorGroupId): void {
    const group = this.groups.get(groupId);
    if (!group || !group.store.isEmpty()) return;
    const leaves = listLeaves(this.layoutTree);
    if (leaves.length <= 1) return;

    const idx = leaves.indexOf(groupId);
    const nextTree = removeLeaf(this.layoutTree, groupId);
    if (!nextTree) return;

    this.deactivateGroup(groupId);
    group.containerEl.remove();
    this.groups.delete(groupId);
    this.layoutTree = nextTree;

    const remaining = listLeaves(this.layoutTree);
    if (this.homeGroupId === groupId) {
      this.homeGroupId = remaining[0] ?? DEFAULT_ROOT_GROUP_ID;
    }
    if (this.focusedGroupId === groupId) {
      this.focusedGroupId =
        fallbackFocusId && remaining.includes(fallbackFocusId)
          ? fallbackFocusId
          : (remaining[Math.max(0, idx - 1)] ?? remaining[0] ?? this.homeGroupId);
    }
  }

  private effectiveFocusedGroupId(): EditorGroupId {
    const leaves = listLeaves(this.layoutTree);
    if (leaves.includes(this.focusedGroupId) && this.groups.has(this.focusedGroupId)) {
      return this.focusedGroupId;
    }
    return leaves[0] ?? this.homeGroupId;
  }

  private setFocusedGroup(groupId: EditorGroupId): void {
    if (!this.groups.has(groupId)) return;
    const leaves = listLeaves(this.layoutTree);
    if (!leaves.includes(groupId)) return;
    const changed = this.focusedGroupId !== groupId;
    this.focusedGroupId = groupId;
    this.syncFocusClasses();
    if (changed) {
      this.syncNavBar();
      this.emitTabs();
    }
  }

  private syncFocusClasses(): void {
    const eff = this.effectiveFocusedGroupId();
    this.contentHostEl.classList.toggle("is-split", this.splitVisible);
    for (const [gId, group] of this.groups) {
      group.containerEl.classList.toggle("is-focused", gId === eff);
    }
  }

  private findTabGroup(tabId: string): EditorGroupId | null {
    for (const leafId of listLeaves(this.layoutTree)) {
      if (this.groups.get(leafId)?.store.findTab(tabId)) {
        return leafId;
      }
    }
    return null;
  }

  private relocateControllerAndContainer(
    tabId: string,
    fromGroupId: EditorGroupId,
    toGroupId: EditorGroupId,
  ): void {
    const oldKey = groupControllerKey(fromGroupId, tabId);
    const newKey = groupControllerKey(toGroupId, tabId);
    const ctrl = this.controllers.get(oldKey);
    if (ctrl) {
      this.controllers.delete(oldKey);
      this.controllers.set(newKey, ctrl);
      this.cb.onTabMoved?.(tabId, fromGroupId, toGroupId, ctrl);
    }
    const box = this.bodyContainers.get(oldKey);
    const toGroup = this.groups.get(toGroupId);
    if (box && toGroup) {
      this.bodyContainers.delete(oldKey);
      const domId = safeDomId(newKey);
      box.id = `rpanel-body-${domId}`;
      box.setAttribute("aria-labelledby", `rpanel-tab-${domId}`);
      toGroup.bodyHostEl.appendChild(box);
      this.bodyContainers.set(newKey, box);
    }
    const fromGroup = this.groups.get(fromGroupId);
    if (fromGroup && fromGroup.lastActivatedKey === oldKey) {
      fromGroup.lastActivatedKey = null;
    }
  }

  private deactivateGroup(groupId: EditorGroupId): void {
    const group = this.groups.get(groupId);
    if (!group) return;
    const prevKey = group.lastActivatedKey;
    if (prevKey) {
      this.controllers.get(prevKey)?.onDeactivate?.();
      group.lastActivatedKey = null;
    }
  }

  private afterTabStoreMutation(): void {
    this.renderRailPlanIcons();
    this.renderRailBtwIcons();
    this.syncLayout();
    this.renderTabsAndActiveBody();
    this.emitTabs();

    const openPlanIds: string[] = [];
    const openBtwIds: string[] = [];
    for (const leafId of listLeaves(this.layoutTree)) {
      const store = this.groups.get(leafId)?.store;
      if (!store) continue;
      for (const t of store.getTabs()) {
        if (t.kind === "plan") {
          openPlanIds.push(t.id);
        } else if (t.kind === "btw") {
          openBtwIds.push(t.id);
        }
      }
    }
    const active = this.getActiveTabOrNull();
    this.cb.onPlanTabsChange?.(openPlanIds, active?.kind === "plan" ? active.id : null);
    this.cb.onBtwTabsChange?.(openBtwIds, active?.kind === "btw" ? active.id : null);
  }

  private emitGeometry(): void {
    this.cb.onGeometryChange?.(this.getPersistedSlice());
  }

  private emitTabs(): void {
    const leaves = listLeaves(this.layoutTree);
    const groups: WorkspaceGroupState[] = leaves.map((id) => {
      const store = this.groups.get(id)?.store;
      return {
        id,
        openTabs: store?.persistedOpenFilePaths() ?? [],
        activeTab: store?.getActiveId() ?? "",
      };
    });
    const first = groups[0];
    const eff = this.effectiveFocusedGroupId();
    const focusedIdx = Math.max(0, leaves.indexOf(eff));
    const snapshot: RightPanelTabsSnapshot = {
      openFilePaths: first?.openTabs ?? [],
      activeTabId: first?.activeTab ?? "",
      groups,
      splitRatio: this.layoutTree.kind === "split" ? this.layoutTree.ratio : DEFAULT_SPLIT_RATIO,
      focusedGroup: focusedIdx,
      ...(leaves.length > 1 ? { layout: this.layoutTree } : {}),
    };
    this.cb.onTabsChange?.(snapshot);
  }

  private disposeTabController(groupId: EditorGroupId, tabId: string): void {
    const key = groupControllerKey(groupId, tabId);
    const ctrl = this.controllers.get(key);
    if (ctrl) {
      ctrl.dispose?.();
      this.controllers.delete(key);
    }
    const group = this.groups.get(groupId);
    if (group && group.lastActivatedKey === key) {
      group.lastActivatedKey = null;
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
    for (const leafId of listLeaves(this.layoutTree)) {
      const group = this.groups.get(leafId);
      if (!group) continue;
      const planTabs = group.store.getTabs().filter((t) => t.kind === "plan");
      for (const pt of planTabs) {
        const b = iconBtn("plan", "sag-rail-btn sag-rail-plan-btn", `Open plan: ${pt.title}`, () => {
          const wasCollapsed = this.collapsed;
          const prevTreeHidden = this.treeHidden;
          if (wasCollapsed && this.findTabGroup(FILES_TAB_ID) === null) {
            this.treeHidden = true;
          }
          group.store.activate(pt.id);
          this.focusedGroupId = leafId;
          this.collapsed = false;
          this.afterTabStoreMutation();
          if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
            this.emitGeometry();
          }
        });
        this.railPlanSlot.appendChild(b);
      }
    }
  }

  private renderRailBtwIcons(): void {
    clearNode(this.railBtwSlot);
    for (const leafId of listLeaves(this.layoutTree)) {
      const group = this.groups.get(leafId);
      if (!group) continue;
      const btwTabs = group.store.getTabs().filter((t) => t.kind === "btw");
      for (const bt of btwTabs) {
        const b = iconBtn("btw", "sag-rail-btn sag-rail-btw-btn", `Open side question: ${bt.title}`, () => {
          const wasCollapsed = this.collapsed;
          const prevTreeHidden = this.treeHidden;
          if (wasCollapsed && this.findTabGroup(FILES_TAB_ID) === null) {
            this.treeHidden = true;
          }
          group.store.activate(bt.id);
          this.focusedGroupId = leafId;
          this.collapsed = false;
          this.afterTabStoreMutation();
          if (wasCollapsed !== this.collapsed || prevTreeHidden !== this.treeHidden) {
            this.emitGeometry();
          }
        });
        this.railBtwSlot.appendChild(b);
      }
    }
  }

  private appendSideQuestionMenuItems(items: RowMenuItem[]): void {
    const existing = this.cb.getSessionSideQuestions?.() ?? [];
    if (existing.length === 0) return;
    existing.forEach((sq, idx) => {
      const label = sq.title?.trim() || "Side Question";
      items.push({
        label: `Side Question: ${label}`,
        ...(idx === 0 ? { separatorBefore: true } : {}),
        onSelect: () => this.cb.onOpenSideQuestion?.(sq.sessionId),
      });
    });
  }

  private renderTabsAndActiveBody(): void {
    const leaves = listLeaves(this.layoutTree);
    const focused = this.effectiveFocusedGroupId();
    for (const leafId of leaves) {
      this.renderGroupTabs(leafId);
      const isVisible = !this.collapsed && (this.splitVisible || leafId === focused);
      this.renderGroupBody(leafId, isVisible);
    }
    this.syncFocusClasses();
    this.syncNavBar();
  }

  private createTabDomEntry(group: GroupRecord, tab: PanelTabDescriptor): TabDomEntry {
    const groupId = group.id;
    const store = group.store;
    const key = groupControllerKey(groupId, tab.id);
    const domId = safeDomId(key);
    const iconKey = `${tab.kind}:${tab.kind === "file" ? tab.title : ""}`;
    const iconSlot = this.renderTabIcon(tab);
    const labelEl = el("span", {
      className: "sag-rpanel-tab-label",
      text: tab.deleted ? `${tab.title} (deleted)` : tab.title,
    });
    const tabBtn = el(
      "button",
      {
        id: `rpanel-tab-${domId}`,
        className: "sag-rpanel-tab-btn",
        attrs: {
          type: "button",
          role: "tab",
          "aria-selected": "false",
          "aria-controls": `rpanel-body-${domId}`,
          tabindex: "-1",
          "data-tab-id": tab.id,
        },
      },
      [iconSlot, labelEl],
    );

    const wrapEl = el("div", { className: "sag-rpanel-tab" }, [tabBtn]);
    const entry: TabDomEntry = {
      wrapEl,
      tabBtn,
      iconSlot,
      iconKey,
      labelEl,
      dirtyDotEl: null,
      closeBtn: null,
      tab,
    };

    tabBtn.addEventListener("click", () => {
      this.focusedGroupId = groupId;
      if (store.activate(entry.tab.id)) {
        this.afterTabStoreMutation();
      } else {
        this.syncFocusClasses();
        this.syncNavBar();
      }
    });
    tabBtn.addEventListener("dblclick", () => {
      if (entry.tab.preview) {
        this.pinTab(entry.tab.id, groupId);
      }
    });
    tabBtn.addEventListener("auxclick", (ev) => {
      if (ev.button === 1 && entry.tab.closable) {
        ev.preventDefault();
        void this.requestCloseTab(entry.tab.id, groupId);
      }
    });

    wrapEl.addEventListener("dragstart", (ev: DragEvent) => {
      if (!entry.tab.closable) {
        ev.preventDefault();
        return;
      }
      this.draggingTab = { groupId, tabId: entry.tab.id };
      wrapEl.classList.add("is-dragging-tab");
      if (ev.dataTransfer) {
        ev.dataTransfer.effectAllowed = "move";
        ev.dataTransfer.setData(TAB_DRAG_MIME, JSON.stringify({ groupId, tabId: entry.tab.id }));
      }
    });
    wrapEl.addEventListener("dragend", () => {
      this.draggingTab = null;
      wrapEl.classList.remove("is-dragging-tab");
      for (const g of this.groups.values()) {
        g.tabListEl.classList.remove("is-drop-target");
      }
    });
    wrapEl.addEventListener("contextmenu", (ev: MouseEvent) => {
      ev.preventDefault();
      ev.stopPropagation();
      this.openTabContextMenu(wrapEl, entry.tab, groupId, ev);
    });

    return entry;
  }

  private renderGroupTabs(groupId: EditorGroupId): void {
    const group = this.groups.get(groupId);
    if (!group) return;
    const tabListEl = group.tabListEl;
    const store = group.store;
    const tabs = store.getTabs();
    const activeId = store.getActiveId();
    const liveIds = new Set<string>();
    const desiredWraps: HTMLDivElement[] = [];

    for (const tab of tabs) {
      liveIds.add(tab.id);
      const isActive = tab.id === activeId;
      let entry = group.tabNodes.get(tab.id);
      if (!entry) {
        entry = this.createTabDomEntry(group, tab);
        group.tabNodes.set(tab.id, entry);
      } else {
        entry.tab = tab;
      }

      const tabBtnClass = [
        "sag-rpanel-tab-btn",
        tab.preview ? "is-preview" : "",
        tab.deleted ? "is-deleted" : "",
      ]
        .filter(Boolean)
        .join(" ");
      if (entry.tabBtn.className !== tabBtnClass) {
        entry.tabBtn.className = tabBtnClass;
      }

      const tabTitle =
        tab.restored && tab.dirty
          ? `${tab.path ?? tab.title} (Restored unsaved changes)`
          : (tab.path ?? tab.title);
      if (entry.tabBtn.title !== tabTitle) {
        entry.tabBtn.title = tabTitle;
      }

      const ariaSelected = isActive ? "true" : "false";
      if (entry.tabBtn.getAttribute("aria-selected") !== ariaSelected) {
        entry.tabBtn.setAttribute("aria-selected", ariaSelected);
      }
      const tabIndexVal = isActive ? "0" : "-1";
      if (entry.tabBtn.getAttribute("tabindex") !== tabIndexVal) {
        entry.tabBtn.setAttribute("tabindex", tabIndexVal);
      }

      const nextIconKey = `${tab.kind}:${tab.kind === "file" ? tab.title : ""}`;
      if (entry.iconKey !== nextIconKey) {
        const nextIcon = this.renderTabIcon(tab);
        entry.tabBtn.replaceChild(nextIcon, entry.iconSlot);
        entry.iconSlot = nextIcon;
        entry.iconKey = nextIconKey;
      }

      setTextIfChanged(entry.labelEl, tab.deleted ? `${tab.title} (deleted)` : tab.title);

      if (tab.closable) {
        const closeLabel = `Close ${tab.title}`;
        if (!entry.closeBtn) {
          const closeBtn = el("button", {
            className: "sag-rpanel-tab-close",
            text: "×",
            title: closeLabel,
            attrs: { type: "button", "aria-label": closeLabel, tabindex: "-1" },
          });
          const curEntry = entry;
          closeBtn.addEventListener("click", (ev) => {
            ev.stopPropagation();
            void this.requestCloseTab(curEntry.tab.id, groupId);
          });
          entry.closeBtn = closeBtn;
          entry.wrapEl.appendChild(closeBtn);
        } else {
          if (entry.closeBtn.title !== closeLabel) {
            entry.closeBtn.title = closeLabel;
          }
          if (entry.closeBtn.getAttribute("aria-label") !== closeLabel) {
            entry.closeBtn.setAttribute("aria-label", closeLabel);
          }
        }
      } else if (entry.closeBtn) {
        entry.closeBtn.remove();
        entry.closeBtn = null;
      }

      if (tab.dirty) {
        const dirtyLabel = tab.restored ? "Restored unsaved changes" : "Unsaved changes";
        if (!entry.dirtyDotEl) {
          const dot = el("span", {
            className: "sag-rpanel-dirty-dot",
            title: dirtyLabel,
            attrs: { "aria-label": dirtyLabel },
          });
          entry.dirtyDotEl = dot;
          entry.wrapEl.insertBefore(dot, entry.closeBtn);
        } else {
          if (entry.dirtyDotEl.title !== dirtyLabel) {
            entry.dirtyDotEl.title = dirtyLabel;
          }
          if (entry.dirtyDotEl.getAttribute("aria-label") !== dirtyLabel) {
            entry.dirtyDotEl.setAttribute("aria-label", dirtyLabel);
          }
        }
      } else if (entry.dirtyDotEl) {
        entry.dirtyDotEl.remove();
        entry.dirtyDotEl = null;
      }

      entry.wrapEl.classList.toggle("is-active", isActive);
      entry.wrapEl.draggable = tab.closable;
      desiredWraps.push(entry.wrapEl);
    }

    for (const tabId of [...group.tabNodes.keys()]) {
      if (!liveIds.has(tabId)) {
        group.tabNodes.delete(tabId);
      }
    }
    reconcileChildren(tabListEl, desiredWraps);

    const activeEntry = activeId ? group.tabNodes.get(activeId) : undefined;
    if (activeEntry && !this.collapsed && activeId !== group.lastScrolledActiveTabId) {
      if (typeof activeEntry.tabBtn.scrollIntoView === "function") {
        activeEntry.tabBtn.scrollIntoView({ block: "nearest", inline: "nearest" });
      }
      group.lastScrolledActiveTabId = activeId;
    } else if (!activeId) {
      group.lastScrolledActiveTabId = null;
    }
  }

  private renderGroupBody(groupId: EditorGroupId, visible: boolean): void {
    const group = this.groups.get(groupId);
    if (!group) return;
    const activeId = group.store.getActiveId();
    const activeKey = activeId ? groupControllerKey(groupId, activeId) : null;
    const prefix = `${groupId}:`;

    if (!visible || !activeKey) {
      this.deactivateGroup(groupId);
      return;
    }

    const activeCtrl = this.controllers.get(activeKey);
    const prevKey = group.lastActivatedKey;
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
      group.bodyHostEl.appendChild(panelBox);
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
    group.lastActivatedKey = activeKey;
  }

  private syncNavBar(): void {
    const gId = this.effectiveFocusedGroupId();
    const store = this.groups.get(gId)?.store;
    this.backBtn.disabled = !(store?.canGoBack() ?? false);
    this.forwardBtn.disabled = !(store?.canGoForward() ?? false);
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
      case "btw":
        return renderPanelIcon("btw", 13);
      case "files":
      default:
        return renderPanelIcon("files", 13);
    }
  }

  private renderBreadcrumbs(): void {
    const active = this.getActiveTabOrNull();
    const segs = active ? buildBreadcrumbs(active, this.workspaceLabel) : [];
    const sig = `${this.workspaceLabel}\x1d${segs
      .map((s) => `${s.label}\x1e${s.dirPath ?? ""}\x1e${s.isCurrent ? "1" : "0"}`)
      .join("\x1f")}`;
    if (sig === this.lastBreadcrumbSig) {
      return;
    }
    this.lastBreadcrumbSig = sig;

    const nextEntries: BreadcrumbDomEntry[] = [];
    const desiredNodes: HTMLElement[] = [];

    for (let idx = 0; idx < segs.length; idx++) {
      const seg = segs[idx];
      if (!seg) continue;
      const isBtn = seg.dirPath !== undefined && !seg.isCurrent;
      const key = `${idx > 0 ? "1" : "0"}\x1e${isBtn ? "btn" : "cur"}\x1e${seg.label}\x1e${seg.dirPath ?? ""}\x1e${seg.isCurrent ? "1" : "0"}\x1e${this.workspaceLabel}`;
      const existing = this.breadcrumbEntries[idx];
      if (existing && existing.key === key) {
        nextEntries.push(existing);
        if (existing.sepEl) desiredNodes.push(existing.sepEl);
        desiredNodes.push(existing.nodeEl);
        continue;
      }

      const sepEl =
        idx > 0
          ? el("span", {
              className: "sag-breadcrumb-sep",
              text: "›",
              attrs: { "aria-hidden": "true" },
            })
          : null;
      let nodeEl: HTMLElement;
      if (isBtn && seg.dirPath !== undefined) {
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
        nodeEl = crumbBtn;
      } else {
        nodeEl = el("span", {
          className: "sag-breadcrumb-current",
          text: seg.label,
          attrs: seg.isCurrent ? { "aria-current": "page" } : {},
        });
      }
      const entry: BreadcrumbDomEntry = { key, sepEl, nodeEl };
      nextEntries.push(entry);
      if (sepEl) desiredNodes.push(sepEl);
      desiredNodes.push(nodeEl);
    }

    this.breadcrumbEntries = nextEntries;
    reconcileChildren(this.breadcrumbEl, desiredNodes);
  }

  private openTabContextMenu(
    anchor: HTMLElement,
    tab: PanelTabDescriptor,
    groupId: EditorGroupId,
    ev: MouseEvent,
  ): void {
    const items: RowMenuItem[] = [];
    const leafCount = listLeaves(this.layoutTree).length;
    const canSplitMore = leafCount < MAX_EDITOR_GROUPS;

    if (tab.closable && tab.kind !== "files" && canSplitMore) {
      items.push({
        label: "Split Right",
        onSelect: () => this.splitTab(tab.id, groupId, "row"),
      });
      items.push({
        label: "Split Down",
        onSelect: () => this.splitTab(tab.id, groupId, "col"),
      });
    }
    if (tab.closable && leafCount > 1) {
      items.push({
        label: "Move to Next Group",
        onSelect: () => this.moveTabToNextGroup(tab.id, groupId),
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
          void this.requestCloseTab(tab.id, groupId);
        },
      });
    }
    if (items.length > 0) {
      openRowMenu(anchor, items, { x: ev.clientX, y: ev.clientY });
    }
  }

  private hasSidebar(): boolean {
    return this.shell.getAttribute("data-window-mode") !== "chat";
  }

  private measureSidebarWidth(): number {
    if (!this.hasSidebar()) {
      return 0;
    }
    const nav = this.shell.firstElementChild;
    if (nav instanceof HTMLElement) {
      const w = nav.getBoundingClientRect().width;
      if (w > 0) return Math.ceil(w);
    }
    return 296;
  }

  private reconcileSplitTreeDom(): void {
    // Prune stale split wrappers/dividers no longer present in layoutTree before any
    // early return (including single-leaf transitions), while preserving live split DOM
    // nodes during temporary narrow/drawer auto-collapse.
    if (this.splitNodes.size > 0) {
      const liveSplits = new Set(listSplitIds(this.layoutTree));
      for (const [splitId, dom] of [...this.splitNodes.entries()]) {
        if (!liveSplits.has(splitId)) {
          dom.wrapEl.remove();
          this.splitNodes.delete(splitId);
        }
      }
    }

    const leaves = listLeaves(this.layoutTree);
    const focused = this.effectiveFocusedGroupId();
    const nextKey = this.splitVisible
      ? `tree:${layoutStructureKey(this.layoutTree)}`
      : `single:${focused}`;

    if (nextKey === this.lastDomStructureKey) {
      if (this.splitVisible) {
        this.syncSplitRatios(this.layoutTree);
      }
      return;
    }
    this.lastDomStructureKey = nextKey;

    if (!this.splitVisible) {
      const visibleGroup = this.groups.get(focused) ?? this.groups.get(leaves[0] ?? this.homeGroupId);
      if (visibleGroup) {
        visibleGroup.headerEl.hidden = true;
        reconcileChildren(this.headerTabsWrapEl, [visibleGroup.tabListEl, this.plusBtn]);
        reconcileChildren(this.contentHostEl, [visibleGroup.containerEl]);
      }
      this.contentHostEl.style.gridTemplateColumns = "minmax(0, 1fr)";
      this.contentHostEl.style.gridTemplateRows = "minmax(0, 1fr)";
      return;
    }

    // Multi-group split grid: every leaf shows its own header + tab strip; top header holds + button.
    reconcileChildren(this.headerTabsWrapEl, [this.plusBtn]);

    const mountNode = (node: EditorLayoutNode): HTMLElement => {
      if (node.kind === "leaf") {
        const group = this.groups.get(node.groupId);
        if (!group) {
          return el("div", { className: "sag-rpanel-group" });
        }
        group.headerEl.hidden = false;
        reconcileChildren(group.headerEl, [group.tabListEl, group.closeGroupBtn]);
        return group.containerEl;
      }
      const dom = this.getOrCreateSplitDomNode(node.id, node.dir);
      dom.wrapEl.dataset.dir = node.dir;
      dom.dividerEl.dataset.dir = node.dir;
      dom.dividerEl.setAttribute("aria-orientation", node.dir === "row" ? "vertical" : "horizontal");
      this.applySplitTracks(dom, node.dir, node.ratio);
      const childA = mountNode(node.a);
      const childB = mountNode(node.b);
      reconcileChildren(dom.wrapEl, [childA, dom.dividerEl, childB]);
      return dom.wrapEl;
    };

    const rootEl = mountNode(this.layoutTree);
    reconcileChildren(this.contentHostEl, [rootEl]);
    this.contentHostEl.style.gridTemplateColumns = "minmax(0, 1fr)";
    this.contentHostEl.style.gridTemplateRows = "minmax(0, 1fr)";
  }

  private applySplitTracks(dom: SplitDomNode, dir: SplitDirection, ratio: number): void {
    const template = splitTrackTemplate(ratio);
    if (dir === "row") {
      dom.wrapEl.style.gridTemplateColumns = template;
      dom.wrapEl.style.gridTemplateRows = "minmax(0, 1fr)";
    } else {
      dom.wrapEl.style.gridTemplateColumns = "minmax(0, 1fr)";
      dom.wrapEl.style.gridTemplateRows = template;
    }
    dom.dividerEl.setAttribute("aria-valuemin", String(Math.round(MIN_SPLIT_RATIO * 100)));
    dom.dividerEl.setAttribute("aria-valuemax", String(Math.round(MAX_SPLIT_RATIO * 100)));
    dom.dividerEl.setAttribute("aria-valuenow", String(Math.round(clampTreeSplitRatio(ratio) * 100)));
  }

  private syncSplitRatios(node: EditorLayoutNode): void {
    if (node.kind === "leaf") return;
    const dom = this.splitNodes.get(node.id);
    if (dom) {
      this.applySplitTracks(dom, node.dir, node.ratio);
    }
    this.syncSplitRatios(node.a);
    this.syncSplitRatios(node.b);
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

    const hasSidebar = this.hasSidebar();
    this.shell.style.setProperty("--sag-pane-w", `${clampedPaneW}px`);
    this.shell.style.gridTemplateColumns = rightPanelGridColumns(mode, clampedPaneW, hasSidebar);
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
    const focusedTab = this.getActiveTabOrNull();
    const focusedKind = focusedTab?.kind ?? "files";
    const activeKind = editorActive ? "file" : focusedKind;
    const effectiveW = this.maximized
      ? Math.max(clampedPaneW, shellW - sidebarW)
      : clampedPaneW;
    const showContent = shouldShowContentColumn(activeKind, effectiveW, this.maximized);
    const showTree = shouldShowTreeColumn(focusedKind, showContent, this.treeHidden);

    this.contentHostEl.hidden = !showContent;
    this.treeColumnEl.hidden = !showTree;
    this.innerSplitterEl.hidden = !(showContent && showTree);
    this.treeToggleBtn.hidden = !showContent || focusedKind === "files";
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

    // N-group binary split tree inside contentHostEl (auto-collapses non-destructively when narrow/drawer).
    const contentWidthPx = showContent
      ? Math.max(0, effectiveW - (showTree ? clampedTree + SPLITTER_WIDTH_PX : 0))
      : 0;
    const measuredH = this.contentHostEl.clientHeight;
    const contentHeightPx = showContent
      ? measuredH > 0
        ? measuredH
        : Math.max(0, (this.panelEl.clientHeight || this.shell.clientHeight || window.innerHeight) - 72)
      : 0;

    const prevSplitVisible = this.splitVisible;
    const nextSplitVisible =
      showContent &&
      canDisplayLayoutTree({
        tier,
        displayMode: mode,
        contentWidthPx,
        contentHeightPx,
        tree: this.layoutTree,
      });
    this.splitVisible = nextSplitVisible;

    this.reconcileSplitTreeDom();
    this.syncFocusClasses();

    if (prevSplitVisible !== nextSplitVisible && !this.collapsed) {
      const focused = this.effectiveFocusedGroupId();
      for (const leafId of listLeaves(this.layoutTree)) {
        if (leafId === focused) continue;
        this.renderGroupBody(leafId, nextSplitVisible);
      }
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

  private wireSplitNodeDivider(splitId: string, node: SplitDomNode): void {
    let dragging = false;

    node.dividerEl.addEventListener("pointerdown", (ev: PointerEvent) => {
      if (!this.splitVisible) return;
      dragging = true;
      node.dividerEl.classList.add("is-dragging");
      this.shell.classList.add("sag-is-resizing");
      try {
        node.dividerEl.setPointerCapture(ev.pointerId);
      } catch {
        // Ignore headless environments.
      }
      ev.preventDefault();
    });

    node.dividerEl.addEventListener("pointermove", (ev: PointerEvent) => {
      if (!dragging) return;
      const dir: SplitDirection = node.wrapEl.dataset.dir === "col" ? "col" : "row";
      const rect = node.wrapEl.getBoundingClientRect();
      let rawRatio = DEFAULT_SPLIT_RATIO;
      if (dir === "row") {
        if (rect.width <= 0) return;
        rawRatio = (ev.clientX - rect.left) / rect.width;
      } else {
        if (rect.height <= 0) return;
        rawRatio = (ev.clientY - rect.top) / rect.height;
      }
      const clamped = clampTreeSplitRatio(rawRatio);
      this.layoutTree = updateSplitRatio(this.layoutTree, splitId, clamped);
      this.applySplitTracks(node, dir, clamped);
    });

    const finish = (ev: PointerEvent) => {
      if (!dragging) return;
      dragging = false;
      node.dividerEl.classList.remove("is-dragging");
      this.shell.classList.remove("sag-is-resizing");
      try {
        node.dividerEl.releasePointerCapture(ev.pointerId);
      } catch {
        // Ignore release errors.
      }
      this.emitTabs();
    };
    node.dividerEl.addEventListener("pointerup", finish);
    node.dividerEl.addEventListener("pointercancel", finish);

    node.dividerEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      if (!this.splitVisible) return;
      const dir: SplitDirection = node.wrapEl.dataset.dir === "col" ? "col" : "row";
      const current = findSplitRatio(this.layoutTree, splitId);
      if (current === null) return;

      let delta = 0;
      if (dir === "row") {
        if (ev.key === "ArrowLeft") delta = -SPLIT_KEYBOARD_STEP;
        else if (ev.key === "ArrowRight") delta = SPLIT_KEYBOARD_STEP;
      } else {
        if (ev.key === "ArrowUp") delta = -SPLIT_KEYBOARD_STEP;
        else if (ev.key === "ArrowDown") delta = SPLIT_KEYBOARD_STEP;
      }
      if (delta === 0) return;
      ev.preventDefault();
      this.layoutTree = updateSplitRatio(this.layoutTree, splitId, current + delta);
      this.syncLayout();
      this.emitTabs();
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

  private wireTabListDropZone(group: GroupRecord): void {
    const tabListEl = group.tabListEl;
    tabListEl.addEventListener("dragover", (ev: DragEvent) => {
      if (!this.draggingTab || this.draggingTab.groupId === group.id) return;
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
      if (!drag || drag.groupId === group.id) return;
      ev.preventDefault();
      this.draggingTab = null;
      this.moveTabToGroup(drag.tabId, drag.groupId, group.id);
    });
  }

  private wireTabListKeyboard(group: GroupRecord): void {
    const tabListEl = group.tabListEl;
    tabListEl.addEventListener("keydown", (ev: KeyboardEvent) => {
      const store = group.store;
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
          void this.requestCloseTab(cur.id, group.id);
        }
        return;
      }
      if (nextIdx >= 0) {
        const target = tabs[nextIdx];
        if (target) {
          ev.preventDefault();
          this.focusedGroupId = group.id;
          store.activate(target.id);
          this.afterTabStoreMutation();
          const btnEl = tabListEl.querySelector<HTMLElement>(
            `[data-tab-id="${CSS.escape(target.id)}"]`,
          );
          if (btnEl) {
            btnEl.focus({ preventScroll: true });
            if (typeof btnEl.scrollIntoView === "function") {
              btnEl.scrollIntoView({ block: "nearest", inline: "nearest" });
            }
          }
        }
      }
    });
  }

  private openMoreMenu(modSplit: string, modSplitDown: string, modUntitled: string): void {
    const active = this.getActiveTabOrNull();
    const leafCount = listLeaves(this.layoutTree).length;
    const items: RowMenuItem[] = [];
    items.push({
      label: "New Untitled File",
      shortcut: modUntitled,
      onSelect: () => this.cb.onRequestNewUntitledFile?.(),
    });
    if (this.cb.onRequestNewSideQuestion) {
      items.push({
        label: "New Side Question",
        onSelect: () => this.cb.onRequestNewSideQuestion?.(),
      });
    }
    this.appendSideQuestionMenuItems(items);
    if (active?.path) {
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
      label: "Split Editor Right",
      shortcut: modSplit,
      separatorBefore: items.length > 0,
      onSelect: () => this.splitFocusedGroup("row"),
    });
    items.push({
      label: "Split Editor Down",
      shortcut: modSplitDown,
      onSelect: () => this.splitFocusedGroup("col"),
    });
    if (leafCount > 1) {
      items.push({
        label: "Close Editor Group",
        onSelect: () => this.closeFocusedGroup(),
      });
      items.push({
        label: "Join All Editor Groups",
        onSelect: () => this.joinAllGroups(),
      });
    }
    items.push({
      label: "Toggle Word Wrap",
      separatorBefore: true,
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

  private mountBuiltInHomeController(groupId: EditorGroupId): void {
    this.controllers.set(groupControllerKey(groupId, FILES_TAB_ID), {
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
