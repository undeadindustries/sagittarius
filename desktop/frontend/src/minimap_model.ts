/**
 * Pure, DOM-free layout and visibility math for the CodeMirror canvas minimap.
 * Kept separate from DOM/CodeMirror bindings so geometry and policy can be
 * exhaustively unit-tested under Node.
 */

export type MinimapMode = "never" | "auto" | "always";

/** Fixed CSS width of the minimap column in pixels. */
export const MINIMAP_WIDTH_PX = 88;

/** Minimum editor width in pixels before "auto" mode shows the minimap. */
export const MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX = 560;

/** Line count above which lines scale to fit the minimap height instead of 1:1 pitch. */
export const MINIMAP_SCALE_THRESHOLD_LINES = 10_000;

/** Drawn height of a single minimap line in 1:1 mode. */
export const MINIMAP_LINE_HEIGHT_PX = 2;

/** Vertical gap between adjacent minimap lines in 1:1 mode. */
export const MINIMAP_LINE_GAP_PX = 1;

/** Minimum viewport slider height in pixels so the grab handle stays usable. */
export const MINIMAP_MIN_SLIDER_HEIGHT_PX = 18;

const BASE_LINE_PITCH_PX = MINIMAP_LINE_HEIGHT_PX + MINIMAP_LINE_GAP_PX;

export interface MinimapVisibilityInput {
  readonly mode: MinimapMode;
  readonly isEditorTier: boolean;
  readonly editorWidthPx: number;
  readonly contentHeightPx: number;
  readonly viewportHeightPx: number;
}

export interface MinimapMetricsInput {
  readonly totalLines: number;
  readonly containerHeightPx: number;
  readonly firstVisibleLine: number;
  readonly lastVisibleLine: number;
}

export interface MinimapMetrics {
  readonly linePitchPx: number;
  readonly contentHeightPx: number;
  readonly scrollOffsetPx: number;
  readonly sliderTopPx: number;
  readonly sliderHeightPx: number;
  readonly scaled: boolean;
}

function assertNever(value: never): never {
  throw new Error(`Unhandled minimap mode: ${String(value)}`);
}

function clamp(value: number, min: number, max: number): number {
  if (value < min) return min;
  if (value > max) return max;
  return value;
}

function sanitizeLineCount(value: number): number {
  if (!Number.isFinite(value)) return 1;
  return Math.max(1, Math.floor(value));
}

function sanitizeNonNegative(value: number): number {
  if (!Number.isFinite(value)) return 0;
  return Math.max(0, value);
}

/**
 * Parses an untrusted setting value into a valid MinimapMode, defaulting to
 * "auto" for missing or unrecognized values.
 */
export function parseMinimapMode(raw: unknown): MinimapMode {
  if (typeof raw !== "string") {
    return "auto";
  }
  switch (raw.trim().toLowerCase()) {
    case "never":
      return "never";
    case "always":
      return "always";
    case "auto":
      return "auto";
    default:
      return "auto";
  }
}

/**
 * Determines whether the minimap should be visible for the current user mode,
 * right-panel tier, editor width, and vertical overflow state.
 */
export function shouldShowMinimap(input: MinimapVisibilityInput): boolean {
  switch (input.mode) {
    case "never":
      return false;
    case "always":
      return true;
    case "auto":
      return (
        input.isEditorTier &&
        input.editorWidthPx >= MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX &&
        input.contentHeightPx > input.viewportHeightPx
      );
    default:
      return assertNever(input.mode);
  }
}

/**
 * Computes minimap row pitch, virtual content height, scroll offset, and
 * viewport slider geometry for the current document and scroll window.
 */
export function computeMinimapMetrics(input: MinimapMetricsInput): MinimapMetrics {
  const totalLines = sanitizeLineCount(input.totalLines);
  const containerHeightPx = sanitizeNonNegative(input.containerHeightPx);

  const rawFirst = Number.isFinite(input.firstVisibleLine) ? Math.floor(input.firstVisibleLine) : 1;
  const firstVisibleLine = clamp(rawFirst, 1, totalLines);
  const rawLast = Number.isFinite(input.lastVisibleLine)
    ? Math.floor(input.lastVisibleLine)
    : firstVisibleLine;
  const lastVisibleLine = clamp(rawLast, firstVisibleLine, totalLines);

  const scaled = totalLines > MINIMAP_SCALE_THRESHOLD_LINES;
  let linePitchPx: number;
  let contentHeightPx: number;

  if (scaled) {
    linePitchPx = containerHeightPx > 0 ? containerHeightPx / totalLines : 0;
    contentHeightPx = containerHeightPx;
  } else {
    linePitchPx = BASE_LINE_PITCH_PX;
    contentHeightPx = totalLines * linePitchPx;
  }

  const visibleLines = Math.max(1, lastVisibleLine - firstVisibleLine + 1);
  const maxMinimapScroll = Math.max(0, contentHeightPx - containerHeightPx);

  let scrollOffsetPx = 0;
  if (maxMinimapScroll > 0) {
    const scrollableLines = Math.max(0, totalLines - visibleLines);
    const scrollFraction = scrollableLines > 0 ? clamp((firstVisibleLine - 1) / scrollableLines, 0, 1) : 0;
    scrollOffsetPx = scrollFraction * maxMinimapScroll;
  }

  if (containerHeightPx <= 0) {
    return {
      linePitchPx,
      contentHeightPx,
      scrollOffsetPx: 0,
      sliderTopPx: 0,
      sliderHeightPx: 0,
      scaled,
    };
  }

  const minSliderHeight = Math.min(MINIMAP_MIN_SLIDER_HEIGHT_PX, containerHeightPx);
  const rawSliderHeight = visibleLines * linePitchPx;
  const sliderHeightPx = clamp(rawSliderHeight, minSliderHeight, containerHeightPx);
  const rawSliderTop = (firstVisibleLine - 1) * linePitchPx - scrollOffsetPx;
  const maxSliderTop = Math.max(0, containerHeightPx - sliderHeightPx);
  const sliderTopPx = clamp(rawSliderTop, 0, maxSliderTop);

  return {
    linePitchPx,
    contentHeightPx,
    scrollOffsetPx,
    sliderTopPx,
    sliderHeightPx,
    scaled,
  };
}

/**
 * Maps a 1-based document line number to its Y offset in minimap viewport
 * pixels (may be outside [0, containerHeightPx] when scrolled).
 */
export function lineToMinimapY(lineNumber: number, metrics: MinimapMetrics): number {
  const safeLine = Number.isFinite(lineNumber) ? Math.max(1, lineNumber) : 1;
  return (safeLine - 1) * metrics.linePitchPx - metrics.scrollOffsetPx;
}

/**
 * Maps a Y coordinate in minimap viewport pixels back to a 1-based document
 * line number, clamped to [1, totalLines].
 */
export function minimapYToLine(yPx: number, totalLines: number, metrics: MinimapMetrics): number {
  const safeTotal = sanitizeLineCount(totalLines);
  if (!Number.isFinite(yPx) || metrics.linePitchPx <= 0) {
    return 1;
  }
  const contentY = yPx + metrics.scrollOffsetPx;
  const rawLine = Math.floor(contentY / metrics.linePitchPx) + 1;
  return clamp(rawLine, 1, safeTotal);
}
