/**
 * Pure geometry and state-transition math for the collapsible right panel.
 * DOM-free so every clamp, auto-grow/shrink, and grid rule is unit-tested in Node.
 */

export const SIDEBAR_WIDTH_PX = 296;
export const RAIL_WIDTH_PX = 44;
export const SPLITTER_WIDTH_PX = 6;
export const MIN_TRANSCRIPT_PX = 480;

export const MIN_COMPACT_PANE_PX = 220;
export const DEFAULT_COMPACT_PANE_PX = 280;

export const MIN_EDITOR_PANE_PX = 420;
export const DEFAULT_EDITOR_RATIO = 0.5;
export const FILES_HOME_SPLIT_MIN_PX = 480;

export const MIN_TREE_COL_PX = 180;
export const DEFAULT_TREE_COL_PX = 240;
export const MAX_TREE_COL_RATIO = 0.55;

export const DRAWER_BREAKPOINT_PX = 1100;
export const PANE_KEYBOARD_STEP_PX = 16;

export const MIN_SPLIT_GROUP_WIDTH_PX = 300;
export const SPLIT_DIVIDER_WIDTH_PX = 4;
export const MIN_SPLIT_RATIO = 0.2;
export const MAX_SPLIT_RATIO = 0.8;
export const DEFAULT_SPLIT_RATIO = 0.5;

export type PanelDisplayMode = "rail" | "open" | "max" | "drawer";
export type PanelWidthTier = "compact" | "editor";
export type PanelTier = PanelWidthTier;
export type EditorGroupIndex = 0 | 1;

function normalizeSidebarWidth(sidebarWidthPx: number): number {
  return Number.isFinite(sidebarWidthPx) && sidebarWidthPx >= 0
    ? sidebarWidthPx
    : SIDEBAR_WIDTH_PX;
}

/** Returns true when the viewport is narrower than the docked side-by-side breakpoint. */
export function isDrawerWidth(windowWidth: number, sidebarWidthPx = SIDEBAR_WIDTH_PX): boolean {
  if (!Number.isFinite(windowWidth) || windowWidth <= 0) {
    return false;
  }
  const safeSidebar = normalizeSidebarWidth(sidebarWidthPx);
  const minWorkspaceWidth = DRAWER_BREAKPOINT_PX - SIDEBAR_WIDTH_PX;
  return windowWidth < safeSidebar + minWorkspaceWidth;
}

/** Computes the default editor-tier width (~50% of workspace area right of sidebar). */
export function defaultEditorWidth(
  shellWidthPx: number,
  sidebarWidthPx = SIDEBAR_WIDTH_PX,
): number {
  if (!Number.isFinite(shellWidthPx) || shellWidthPx <= 0) {
    return 560;
  }
  const available = Math.max(
    MIN_EDITOR_PANE_PX,
    shellWidthPx - normalizeSidebarWidth(sidebarWidthPx),
  );
  return Math.max(MIN_EDITOR_PANE_PX, Math.round(available * DEFAULT_EDITOR_RATIO));
}

/** Maximum docked right-panel width that still preserves MIN_TRANSCRIPT_PX. */
export function maxDockedPaneWidth(
  shellWidthPx: number,
  minPanePx: number,
  sidebarWidthPx = SIDEBAR_WIDTH_PX,
): number {
  if (!Number.isFinite(shellWidthPx) || shellWidthPx <= 0) {
    return Math.max(minPanePx, 560);
  }
  const safeSidebar = normalizeSidebarWidth(sidebarWidthPx);
  return Math.max(
    minPanePx,
    Math.floor(shellWidthPx - safeSidebar - SPLITTER_WIDTH_PX - MIN_TRANSCRIPT_PX),
  );
}

/** Clamps desiredPx for the given tier ("compact" tree-only vs "editor" content+tree). */
export function clampPanelWidthForTier(
  desiredPx: number,
  shellWidthPx: number,
  tier: PanelWidthTier,
  sidebarWidthPx = SIDEBAR_WIDTH_PX,
): number {
  const minPx = tier === "editor" ? MIN_EDITOR_PANE_PX : MIN_COMPACT_PANE_PX;
  const fallback =
    tier === "editor"
      ? defaultEditorWidth(shellWidthPx, sidebarWidthPx)
      : DEFAULT_COMPACT_PANE_PX;
  const safeDesired = Number.isFinite(desiredPx) && desiredPx > 0 ? desiredPx : fallback;
  const maxPx = maxDockedPaneWidth(shellWidthPx, minPx, sidebarWidthPx);
  return Math.max(minPx, Math.min(maxPx, Math.round(safeDesired)));
}

/** Clamps the inner right-hand file-tree column width within an expanded editor panel. */
export function clampTreeColumnWidth(desiredTreePx: number, panelWidthPx: number): number {
  const safeDesired =
    Number.isFinite(desiredTreePx) && desiredTreePx > 0 ? desiredTreePx : DEFAULT_TREE_COL_PX;
  const maxTree = Math.max(MIN_TREE_COL_PX, Math.floor(panelWidthPx * MAX_TREE_COL_RATIO));
  return Math.max(MIN_TREE_COL_PX, Math.min(maxTree, Math.round(safeDesired)));
}

/** Computes the active display mode of the right panel. */
export function panelDisplayMode(
  collapsed: boolean,
  maximized: boolean,
  windowWidth: number,
  minPaneWidthPx = MIN_COMPACT_PANE_PX,
  sidebarWidthPx = SIDEBAR_WIDTH_PX,
): PanelDisplayMode {
  if (collapsed) {
    return "rail";
  }
  if (maximized) {
    return "max";
  }
  const safeSidebar = normalizeSidebarWidth(sidebarWidthPx);
  if (isDrawerWidth(windowWidth, safeSidebar)) {
    return "drawer";
  }
  const safeMinPane =
    Number.isFinite(minPaneWidthPx) && minPaneWidthPx > 0 ? minPaneWidthPx : MIN_COMPACT_PANE_PX;
  if (
    Number.isFinite(windowWidth) &&
    windowWidth > 0 &&
    windowWidth < safeSidebar + MIN_TRANSCRIPT_PX + SPLITTER_WIDTH_PX + safeMinPane
  ) {
    return "drawer";
  }
  return "open";
}

/**
 * Returns the authoritative CSS `grid-template-columns` value for `.sag-shell`
 * across all four panel modes so JS and CSS never drift.
 */
export function rightPanelGridColumns(
  mode: PanelDisplayMode,
  paneWidthPx: number,
  hasSidebar = true,
): string {
  const prefix = hasSidebar ? "18.5rem " : "";
  switch (mode) {
    case "open":
      return `${prefix}minmax(${MIN_TRANSCRIPT_PX}px, 1fr) ${SPLITTER_WIDTH_PX}px ${Math.round(paneWidthPx)}px`;
    case "max":
      return `${prefix}minmax(0, 1fr)`;
    case "drawer":
    case "rail":
    default:
      return `${prefix}minmax(0, 1fr) ${RAIL_WIDTH_PX}px`;
  }
}

/**
 * Determines whether the expanded panel should show the left content pane
 * alongside the tree column. On the "files" home tab at compact widths, only
 * the tree column is shown so the panel opens at minimum width; widening past
 * FILES_HOME_SPLIT_MIN_PX or switching to any file/plan/changes/terminal tab
 * shows the split content pane.
 */
export function shouldShowContentColumn(
  activeTabKind: "files" | "file" | "untitled" | "plan" | "changes" | "terminal" | "btw",
  effectivePanelWidthPx: number,
  maximized: boolean,
): boolean {
  if (activeTabKind !== "files") {
    return true;
  }
  if (maximized) {
    return true;
  }
  return effectivePanelWidthPx >= FILES_HOME_SPLIT_MIN_PX;
}

/**
 * Determines whether the right-hand File Explorer tree column should be shown
 * inside the expanded panel. Always shown when the content column is hidden
 * (compact Files view) or when the active tab itself is the Files tab;
 * otherwise controlled by the companion sidebar `treeHidden` toggle.
 */
export function shouldShowTreeColumn(
  activeTabKind: "files" | "file" | "untitled" | "plan" | "changes" | "terminal" | "btw",
  showContent: boolean,
  treeHidden: boolean,
): boolean {
  if (!showContent) {
    return true;
  }
  if (activeTabKind === "files") {
    return true;
  }
  return !treeHidden;
}

/** Clamps a persisted or dragged split ratio into [0.2, 0.8], defaulting 0/invalid to 0.5. */
export function clampSplitRatio(ratio: number): number {
  if (!Number.isFinite(ratio) || ratio <= 0) {
    return DEFAULT_SPLIT_RATIO;
  }
  return Math.max(MIN_SPLIT_RATIO, Math.min(MAX_SPLIT_RATIO, ratio));
}

export interface CanDisplaySplitInput {
  tier: PanelTier;
  contentWidthPx: number;
  group1TabCount: number;
  displayMode?: PanelDisplayMode | undefined;
}

/**
 * Returns true when two editor groups can be rendered side-by-side without
 * crowding either pane below MIN_SPLIT_GROUP_WIDTH_PX (604 px minimum total).
 * Always false in drawer or compact mode so narrow layouts auto-collapse
 * cleanly without disposing group 1's tabs.
 */
export function canDisplaySplit(input: CanDisplaySplitInput): boolean {
  if (input.displayMode === "drawer") {
    return false;
  }
  if (input.tier !== "editor") {
    return false;
  }
  if (!Number.isFinite(input.group1TabCount) || input.group1TabCount <= 0) {
    return false;
  }
  const minRequired = 2 * MIN_SPLIT_GROUP_WIDTH_PX + SPLIT_DIVIDER_WIDTH_PX;
  return Number.isFinite(input.contentWidthPx) && input.contentWidthPx >= minRequired;
}

/** Returns the CSS grid-template-columns track list for a 2-group horizontal split. */
export function splitGridColumns(splitRatio: number): string {
  const left = Number(clampSplitRatio(splitRatio).toFixed(4));
  const right = Number((1 - left).toFixed(4));
  return `minmax(0, ${left}fr) ${SPLIT_DIVIDER_WIDTH_PX}px minmax(0, ${right}fr)`;
}

export interface PersistedGroupLike {
  openTabs?: readonly string[] | undefined;
  activeTab?: string | undefined;
}

export interface PersistedWorkspaceGroupsLike {
  openTabs?: readonly string[] | undefined;
  activeTab?: string | undefined;
  groups?: readonly PersistedGroupLike[] | undefined;
  splitRatio?: number | undefined;
  focusedGroup?: number | undefined;
}

export interface NormalizedWorkspaceGroups {
  groups: [
    { openTabs: string[]; activeTab: string },
    { openTabs: string[]; activeTab: string },
  ];
  splitRatio: number;
  focusedGroup: EditorGroupIndex;
}

/**
 * Normalizes persisted workspace panel state into a canonical 2-group tuple.
 * Legacy state lacking `groups` migrates cleanly into group 0 with an empty
 * group 1, default split ratio 0.5, and focusedGroup 0.
 */
export function normalizePersistedGroups(
  wsState: PersistedWorkspaceGroupsLike | undefined,
): NormalizedWorkspaceGroups {
  const hasGroups = Array.isArray(wsState?.groups) && wsState.groups.length > 0;
  const g0Raw = hasGroups ? wsState.groups?.[0] : undefined;
  const g1Raw = hasGroups ? wsState.groups?.[1] : undefined;

  const g0Tabs = hasGroups ? [...(g0Raw?.openTabs ?? [])] : [...(wsState?.openTabs ?? [])];
  const g0Active = hasGroups ? (g0Raw?.activeTab ?? "") : (wsState?.activeTab ?? "");

  const g1Tabs = hasGroups ? [...(g1Raw?.openTabs ?? [])] : [];
  const g1Active = hasGroups ? (g1Raw?.activeTab ?? "") : "";

  const splitRatio = clampSplitRatio(wsState?.splitRatio ?? 0);
  const group1HasState = g1Tabs.length > 0 || g1Active.length > 0;
  const focusedGroup: EditorGroupIndex = wsState?.focusedGroup === 1 && group1HasState ? 1 : 0;

  return {
    groups: [
      { openTabs: g0Tabs, activeTab: g0Active },
      { openTabs: g1Tabs, activeTab: g1Active },
    ],
    splitRatio,
    focusedGroup,
  };
}
