/**
 * Pure layout math for the resizable right-side document pane. Kept DOM-free
 * so it can be unit-tested directly under Node.
 */

export const SIDEBAR_WIDTH_PX = 296;
export const SPLITTER_WIDTH_PX = 6;
export const MIN_PANE_PX = 360;
export const MIN_TRANSCRIPT_PX = 480;
export const DEFAULT_PANE_PX = 520;
export const DRAWER_BREAKPOINT_PX = 1100;
export const PANE_KEYBOARD_STEP_PX = 16;

export type PaneDisplayMode = "closed" | "open" | "max" | "drawer";

/** Returns true when the viewport is too narrow for a docked side-by-side pane. */
export function isDrawerWidth(windowWidth: number): boolean {
  if (!Number.isFinite(windowWidth) || windowWidth <= 0) {
    return false;
  }
  return windowWidth < DRAWER_BREAKPOINT_PX;
}

/**
 * Clamps the desired pane width so neither the pane nor the transcript column
 * collapses below its minimum readable width.
 */
export function clampPaneWidth(desiredPx: number, shellWidthPx: number): number {
  const safeDesired = Number.isFinite(desiredPx) && desiredPx > 0 ? desiredPx : DEFAULT_PANE_PX;
  const maxAvailable = Math.max(
    MIN_PANE_PX,
    Math.floor(shellWidthPx - SIDEBAR_WIDTH_PX - SPLITTER_WIDTH_PX - MIN_TRANSCRIPT_PX),
  );
  return Math.max(MIN_PANE_PX, Math.min(maxAvailable, Math.round(safeDesired)));
}

/** Computes the active display mode of the document pane for the current shell width. */
export function paneDisplayMode(
  open: boolean,
  maximized: boolean,
  windowWidth: number,
): PaneDisplayMode {
  if (!open) {
    return "closed";
  }
  if (maximized) {
    return "max";
  }
  if (isDrawerWidth(windowWidth)) {
    return "drawer";
  }
  return "open";
}

/** Returns the CSS grid-template-columns value for `.sag-shell`. */
export function shellGridColumns(mode: PaneDisplayMode, paneWidthPx: number): string {
  switch (mode) {
    case "open":
      return `18.5rem minmax(${MIN_TRANSCRIPT_PX}px, 1fr) ${SPLITTER_WIDTH_PX}px ${Math.round(paneWidthPx)}px`;
    case "max":
      return "18.5rem minmax(0, 1fr)";
    case "drawer":
    case "closed":
    default:
      return "18.5rem minmax(0, 1fr)";
  }
}
