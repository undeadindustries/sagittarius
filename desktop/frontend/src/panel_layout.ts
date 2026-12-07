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

export type PanelDisplayMode = "rail" | "open" | "max" | "drawer";
export type PanelWidthTier = "compact" | "editor";

/** Returns true when the viewport is narrower than the docked side-by-side breakpoint. */
export function isDrawerWidth(windowWidth: number): boolean {
  if (!Number.isFinite(windowWidth) || windowWidth <= 0) {
    return false;
  }
  return windowWidth < DRAWER_BREAKPOINT_PX;
}

/** Computes the default editor-tier width (~50% of workspace area right of sidebar). */
export function defaultEditorWidth(shellWidthPx: number): number {
  if (!Number.isFinite(shellWidthPx) || shellWidthPx <= 0) {
    return 560;
  }
  const available = Math.max(MIN_EDITOR_PANE_PX, shellWidthPx - SIDEBAR_WIDTH_PX);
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
  const safeSidebar =
    Number.isFinite(sidebarWidthPx) && sidebarWidthPx > 0 ? sidebarWidthPx : SIDEBAR_WIDTH_PX;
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
  const fallback = tier === "editor" ? defaultEditorWidth(shellWidthPx) : DEFAULT_COMPACT_PANE_PX;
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
  if (isDrawerWidth(windowWidth)) {
    return "drawer";
  }
  const safeSidebar =
    Number.isFinite(sidebarWidthPx) && sidebarWidthPx > 0 ? sidebarWidthPx : SIDEBAR_WIDTH_PX;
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
export function rightPanelGridColumns(mode: PanelDisplayMode, paneWidthPx: number): string {
  switch (mode) {
    case "open":
      return `18.5rem minmax(${MIN_TRANSCRIPT_PX}px, 1fr) ${SPLITTER_WIDTH_PX}px ${Math.round(paneWidthPx)}px`;
    case "max":
      return "18.5rem minmax(0, 1fr)";
    case "drawer":
    case "rail":
    default:
      return `18.5rem minmax(0, 1fr) ${RAIL_WIDTH_PX}px`;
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
  activeTabKind: "files" | "file" | "plan" | "changes" | "terminal",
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
