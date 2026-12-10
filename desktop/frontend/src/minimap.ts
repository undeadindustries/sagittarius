/**
 * CodeMirror 6 custom canvas minimap extension.
 * Renders syntax-colored document overview blocks with click-to-jump,
 * shift-click selection extension, and smooth pointer-captured slider dragging.
 *
 * CSP contract: never writes inline style attributes; dynamic slider geometry
 * uses CSSOM properties only (transform and height).
 */

import { highlightingFor, syntaxTree } from "@codemirror/language";
import { Facet, StateEffect, type EditorState, type Extension } from "@codemirror/state";
import { EditorView, ViewPlugin, type PluginValue, type ViewUpdate } from "@codemirror/view";
import { highlightTree, type Highlighter } from "@lezer/highlight";
import {
  MINIMAP_LINE_HEIGHT_PX,
  MINIMAP_WIDTH_PX,
  computeMinimapMetrics,
  lineToMinimapY,
  minimapYToLine,
  type MinimapMetrics,
  type MinimapMode,
  shouldShowMinimap,
} from "./minimap_model.ts";

export {
  MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX,
  MINIMAP_LINE_GAP_PX,
  MINIMAP_LINE_HEIGHT_PX,
  MINIMAP_MIN_SLIDER_HEIGHT_PX,
  MINIMAP_SCALE_THRESHOLD_LINES,
  MINIMAP_WIDTH_PX,
  parseMinimapMode,
  type MinimapMode,
} from "./minimap_model.ts";

export interface MinimapConfig {
  readonly mode: MinimapMode;
  readonly isEditorTier: () => boolean;
}

const DEFAULT_MINIMAP_CONFIG: MinimapConfig = {
  mode: "auto",
  isEditorTier: () => false,
};

const minimapConfigFacet = Facet.define<MinimapConfig, MinimapConfig>({
  combine: (values) => values[values.length - 1] ?? DEFAULT_MINIMAP_CONFIG,
});

/**
 * Dispatches a lightweight refresh so the minimap re-evaluates visibility
 * (for example when the right panel switches between compact and editor tier)
 * without needing to reconfigure the entire compartment.
 */
export const refreshMinimapEffect = StateEffect.define<void>();

const HORIZONTAL_PADDING_PX = 6;
const CHAR_WIDTH_PX = 1.25;
const TAB_WIDTH_COLS = 2;
const TOKEN_ALPHA = 0.72;
const MAX_DPR = 2;
const FALLBACK_TEXT_COLOR = "#cbd5e1";

interface ColorSpan {
  readonly from: number;
  readonly to: number;
  readonly color: string;
}

class MinimapPlugin implements PluginValue {
  private readonly view: EditorView;
  private readonly root: HTMLDivElement;
  private readonly canvas: HTMLCanvasElement;
  private readonly slider: HTMLDivElement;
  private readonly probe: HTMLSpanElement;
  private readonly ctx: CanvasRenderingContext2D | null;

  private readonly colorCache = new Map<string, string>();
  private lastBaseColor = "";
  private lastMetrics: MinimapMetrics | null = null;
  private rafId: number | null = null;
  private resizeObserver: ResizeObserver | null = null;

  private draggingPointerId: number | null = null;
  private dragOffsetY = 0;

  private readonly onScroll = (): void => {
    this.scheduleDraw();
  };

  private readonly onPointerDown = (ev: PointerEvent): void => {
    if (ev.button !== 0 || this.lastMetrics === null) {
      return;
    }
    const rootRect = this.root.getBoundingClientRect();
    const yPx = ev.clientY - rootRect.top;

    if (ev.shiftKey) {
      ev.preventDefault();
      this.jumpToY(yPx, true);
      return;
    }

    const sliderTop = this.lastMetrics.sliderTopPx;
    const sliderBottom = sliderTop + this.lastMetrics.sliderHeightPx;
    const hitSlider = ev.target === this.slider || (yPx >= sliderTop && yPx <= sliderBottom);

    ev.preventDefault();
    if (hitSlider) {
      this.dragOffsetY = yPx - sliderTop;
    } else {
      this.jumpToY(yPx, false);
      this.dragOffsetY = this.lastMetrics.sliderHeightPx / 2;
    }

    this.draggingPointerId = ev.pointerId;
    try {
      this.root.setPointerCapture(ev.pointerId);
    } catch {
      // Synthetic pointer events may not support capture; drag still updates on move.
    }
  };

  private readonly onPointerMove = (ev: PointerEvent): void => {
    if (this.draggingPointerId === null || ev.pointerId !== this.draggingPointerId) {
      return;
    }
    if (this.lastMetrics === null) {
      return;
    }
    ev.preventDefault();
    const rootRect = this.root.getBoundingClientRect();
    const containerHeight = rootRect.height;
    const maxSliderTop = Math.max(0, containerHeight - this.lastMetrics.sliderHeightPx);
    if (maxSliderTop <= 0) {
      return;
    }
    const desiredTop = Math.min(
      maxSliderTop,
      Math.max(0, ev.clientY - rootRect.top - this.dragOffsetY),
    );
    const fraction = desiredTop / maxSliderTop;
    const scrollDOM = this.view.scrollDOM;
    const maxEditorScroll = Math.max(0, scrollDOM.scrollHeight - scrollDOM.clientHeight);
    scrollDOM.scrollTop = fraction * maxEditorScroll;
    this.scheduleDraw();
  };

  private readonly onPointerEnd = (ev: PointerEvent): void => {
    if (this.draggingPointerId === null || ev.pointerId !== this.draggingPointerId) {
      return;
    }
    this.draggingPointerId = null;
    try {
      if (this.root.hasPointerCapture(ev.pointerId)) {
        this.root.releasePointerCapture(ev.pointerId);
      }
    } catch {
      // Ignore capture release errors on detached nodes or synthetic events.
    }
  };

  constructor(view: EditorView) {
    this.view = view;

    this.root = document.createElement("div");
    this.root.className = "sag-editor-minimap sag-editor-minimap-hidden";
    this.root.setAttribute("aria-hidden", "true");

    this.canvas = document.createElement("canvas");
    this.canvas.className = "sag-editor-minimap-canvas";

    this.slider = document.createElement("div");
    this.slider.className = "sag-editor-minimap-slider";

    this.probe = document.createElement("span");
    this.probe.className = "sag-editor-minimap-probe";
    this.probe.setAttribute("aria-hidden", "true");

    this.root.append(this.canvas, this.slider, this.probe);
    this.view.dom.append(this.root);

    this.ctx = this.canvas.getContext("2d");

    this.view.scrollDOM.addEventListener("scroll", this.onScroll, { passive: true });
    this.root.addEventListener("pointerdown", this.onPointerDown);
    this.root.addEventListener("pointermove", this.onPointerMove);
    this.root.addEventListener("pointerup", this.onPointerEnd);
    this.root.addEventListener("pointercancel", this.onPointerEnd);

    if (typeof ResizeObserver !== "undefined") {
      this.resizeObserver = new ResizeObserver(() => {
        this.scheduleDraw();
      });
      this.resizeObserver.observe(this.view.dom);
    }

    this.scheduleDraw();
  }

  public update(update: ViewUpdate): void {
    const configChanged =
      update.state.facet(minimapConfigFacet) !== update.startState.facet(minimapConfigFacet);
    const refreshRequested = update.transactions.some((tr) =>
      tr.effects.some((effect) => effect.is(refreshMinimapEffect)),
    );
    const treeChanged = syntaxTree(update.state) !== syntaxTree(update.startState);

    if (
      update.docChanged ||
      update.viewportChanged ||
      update.geometryChanged ||
      configChanged ||
      refreshRequested ||
      treeChanged
    ) {
      this.scheduleDraw();
    }
  }

  public destroy(): void {
    if (this.rafId !== null) {
      cancelAnimationFrame(this.rafId);
      this.rafId = null;
    }
    this.resizeObserver?.disconnect();
    this.resizeObserver = null;

    this.view.scrollDOM.removeEventListener("scroll", this.onScroll);
    this.root.removeEventListener("pointerdown", this.onPointerDown);
    this.root.removeEventListener("pointermove", this.onPointerMove);
    this.root.removeEventListener("pointerup", this.onPointerEnd);
    this.root.removeEventListener("pointercancel", this.onPointerEnd);

    this.root.remove();
    this.colorCache.clear();
  }

  private scheduleDraw(): void {
    if (this.rafId !== null) {
      return;
    }
    this.rafId = requestAnimationFrame(() => {
      this.rafId = null;
      this.draw();
    });
  }

  private jumpToY(yPx: number, extendSelection: boolean): void {
    if (this.lastMetrics === null) {
      return;
    }
    const doc = this.view.state.doc;
    const targetLineNumber = minimapYToLine(yPx, doc.lines, this.lastMetrics);
    const line = doc.line(targetLineNumber);

    if (extendSelection) {
      const anchor = this.view.state.selection.main.anchor;
      this.view.dispatch({
        selection: { anchor, head: line.from },
        effects: EditorView.scrollIntoView(line.from, { y: "center" }),
      });
    } else {
      this.view.dispatch({
        effects: EditorView.scrollIntoView(line.from, { y: "center" }),
      });
    }
  }

  private resolveBaseColor(): string {
    const computed = getComputedStyle(this.view.contentDOM).color;
    return computed !== "" ? computed : FALLBACK_TEXT_COLOR;
  }

  private resolveClassColor(classes: string, baseColor: string): string {
    const cached = this.colorCache.get(classes);
    if (cached !== undefined) {
      return cached;
    }
    this.probe.className = `sag-editor-minimap-probe ${classes}`;
    const resolved = getComputedStyle(this.probe).color || baseColor;
    this.colorCache.set(classes, resolved);
    return resolved;
  }

  private draw(): void {
    const config = this.view.state.facet(minimapConfigFacet);
    const scrollDOM = this.view.scrollDOM;
    const editorWidthPx = this.view.dom.clientWidth;
    const viewportHeightPx = scrollDOM.clientHeight;
    const contentHeightPx = Math.max(this.view.contentHeight, scrollDOM.scrollHeight);

    const visible = shouldShowMinimap({
      mode: config.mode,
      isEditorTier: config.isEditorTier(),
      editorWidthPx,
      contentHeightPx,
      viewportHeightPx,
    });

    this.root.classList.toggle("sag-editor-minimap-hidden", !visible);
    if (!visible) {
      return;
    }

    const containerHeightPx = this.root.clientHeight || viewportHeightPx;
    if (containerHeightPx <= 0) {
      return;
    }

    const state = this.view.state;
    const doc = state.doc;
    const scrollTop = scrollDOM.scrollTop;
    const firstBlock = this.view.lineBlockAtHeight(scrollTop);
    const lastBlock = this.view.lineBlockAtHeight(scrollTop + Math.max(0, viewportHeightPx - 1));
    const firstVisibleLine = doc.lineAt(firstBlock.from).number;
    const lastVisibleLine = doc.lineAt(lastBlock.to).number;

    const metrics = computeMinimapMetrics({
      totalLines: doc.lines,
      containerHeightPx,
      firstVisibleLine,
      lastVisibleLine,
    });
    this.lastMetrics = metrics;

    // CSSOM-only positioning so desktop CSP style-src remains satisfied.
    this.slider.style.transform = `translateY(${metrics.sliderTopPx}px)`;
    this.slider.style.height = `${metrics.sliderHeightPx}px`;

    const ctx = this.ctx;
    if (ctx === null) {
      return;
    }

    const widthCss = this.root.clientWidth || MINIMAP_WIDTH_PX;
    const dpr = Math.min(window.devicePixelRatio || 1, MAX_DPR);
    const targetW = Math.max(1, Math.round(widthCss * dpr));
    const targetH = Math.max(1, Math.round(containerHeightPx * dpr));
    if (this.canvas.width !== targetW || this.canvas.height !== targetH) {
      this.canvas.width = targetW;
      this.canvas.height = targetH;
    }

    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, widthCss, containerHeightPx);

    const baseColor = this.resolveBaseColor();
    if (baseColor !== this.lastBaseColor) {
      this.colorCache.clear();
      this.lastBaseColor = baseColor;
    }

    const startLine = minimapYToLine(0, doc.lines, metrics);
    const endLine = minimapYToLine(containerHeightPx, doc.lines, metrics);
    const maxCols = Math.max(1, Math.floor((widthCss - HORIZONTAL_PADDING_PX * 2) / CHAR_WIDTH_PX));
    const lineStep =
      metrics.scaled && metrics.linePitchPx > 0
        ? Math.max(1, Math.floor(1 / metrics.linePitchPx))
        : 1;
    const drawHeight = metrics.scaled
      ? Math.max(1, Math.min(MINIMAP_LINE_HEIGHT_PX, Math.ceil(metrics.linePitchPx * lineStep)))
      : MINIMAP_LINE_HEIGHT_PX;

    const highlighter: Highlighter = {
      style: (tagList) => highlightingFor(state, tagList),
    };

    ctx.globalAlpha = TOKEN_ALPHA;

    if (lineStep === 1) {
      const rangeFrom = doc.line(startLine).from;
      const rangeTo = doc.line(endLine).to;
      const spans = this.collectColorSpans(state, highlighter, rangeFrom, rangeTo, baseColor);
      let spanCursor = 0;

      for (let lineNo = startLine; lineNo <= endLine; lineNo++) {
        const line = doc.line(lineNo);
        const y = lineToMinimapY(lineNo, metrics);
        if (y + drawHeight < 0 || y > containerHeightPx) {
          continue;
        }
        while (spanCursor < spans.length) {
          const span = spans[spanCursor];
          if (span === undefined || span.to > line.from) {
            break;
          }
          spanCursor++;
        }
        this.drawLine(ctx, line.text, line.from, y, drawHeight, maxCols, spans, spanCursor, baseColor);
      }
    } else {
      for (let lineNo = startLine; lineNo <= endLine; lineNo += lineStep) {
        const line = doc.line(lineNo);
        const y = lineToMinimapY(lineNo, metrics);
        if (y + drawHeight < 0 || y > containerHeightPx) {
          continue;
        }
        const spans = this.collectColorSpans(state, highlighter, line.from, line.to, baseColor);
        this.drawLine(ctx, line.text, line.from, y, drawHeight, maxCols, spans, 0, baseColor);
      }
    }

    ctx.globalAlpha = 1;
  }

  private collectColorSpans(
    state: EditorState,
    highlighter: Highlighter,
    from: number,
    to: number,
    baseColor: string,
  ): ColorSpan[] {
    if (to <= from) {
      return [];
    }
    const tree = syntaxTree(state);
    if (tree.length <= from) {
      return [];
    }
    const spans: ColorSpan[] = [];
    highlightTree(
      tree,
      highlighter,
      (spanFrom, spanTo, classes) => {
        if (spanTo <= spanFrom || classes === "") {
          return;
        }
        spans.push({
          from: spanFrom,
          to: spanTo,
          color: this.resolveClassColor(classes, baseColor),
        });
      },
      from,
      Math.min(to, tree.length),
    );
    return spans;
  }

  private drawLine(
    ctx: CanvasRenderingContext2D,
    text: string,
    lineFrom: number,
    y: number,
    height: number,
    maxCols: number,
    spans: readonly ColorSpan[],
    startSpanIdx: number,
    baseColor: string,
  ): void {
    if (text.length === 0) {
      return;
    }

    let col = 0;
    let spanIdx = startSpanIdx;
    let runStartCol = -1;
    let runColor = baseColor;

    const flushRun = (endCol: number): void => {
      if (runStartCol < 0 || endCol <= runStartCol) {
        return;
      }
      ctx.fillStyle = runColor;
      ctx.fillRect(
        HORIZONTAL_PADDING_PX + runStartCol * CHAR_WIDTH_PX,
        y,
        (endCol - runStartCol) * CHAR_WIDTH_PX,
        height,
      );
      runStartCol = -1;
    };

    for (let i = 0; i < text.length && col < maxCols; i++) {
      const ch = text.charCodeAt(i);
      if (ch === 32) {
        flushRun(col);
        col += 1;
        continue;
      }
      if (ch === 9) {
        flushRun(col);
        col += TAB_WIDTH_COLS;
        continue;
      }

      const pos = lineFrom + i;
      while (spanIdx < spans.length) {
        const current = spans[spanIdx];
        if (current === undefined || current.to > pos) {
          break;
        }
        spanIdx++;
      }

      const activeSpan = spans[spanIdx];
      const color =
        activeSpan !== undefined && activeSpan.from <= pos && pos < activeSpan.to
          ? activeSpan.color
          : baseColor;

      if (runStartCol < 0) {
        runStartCol = col;
        runColor = color;
      } else if (color !== runColor) {
        flushRun(col);
        runStartCol = col;
        runColor = color;
      }
      col += 1;
    }

    flushRun(Math.min(col, maxCols));
  }
}

const minimapViewPlugin = ViewPlugin.fromClass(MinimapPlugin);

/**
 * Creates a Compartment-friendly CodeMirror 6 extension that mounts the custom
 * canvas minimap. Reconfiguring a Compartment with a new call updates the
 * facet in place without destroying the minimap DOM.
 */
export function createMinimapExtension(config: MinimapConfig): Extension {
  return [minimapConfigFacet.of(config), minimapViewPlugin];
}
