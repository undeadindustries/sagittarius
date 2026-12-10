import assert from "node:assert/strict";
import test from "node:test";
import {
  MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX,
  MINIMAP_LINE_GAP_PX,
  MINIMAP_LINE_HEIGHT_PX,
  MINIMAP_MIN_SLIDER_HEIGHT_PX,
  MINIMAP_SCALE_THRESHOLD_LINES,
  MINIMAP_WIDTH_PX,
  computeMinimapMetrics,
  lineToMinimapY,
  minimapYToLine,
  parseMinimapMode,
  shouldShowMinimap,
} from "../src/minimap_model.ts";

test("parseMinimapMode accepts valid modes and defaults unknown values to auto", () => {
  const cases = [
    { raw: "never", want: "never" },
    { raw: "auto", want: "auto" },
    { raw: "always", want: "always" },
    { raw: " ALWAYS ", want: "always" },
    { raw: "Never", want: "never" },
    { raw: "", want: "auto" },
    { raw: "sometimes", want: "auto" },
    { raw: null, want: "auto" },
    { raw: undefined, want: "auto" },
    { raw: 42, want: "auto" },
    { raw: true, want: "auto" },
  ];

  for (const tc of cases) {
    assert.equal(parseMinimapMode(tc.raw), tc.want, `parseMinimapMode(${JSON.stringify(tc.raw)})`);
  }
});

test("shouldShowMinimap enforces never, always, and auto criteria", () => {
  assert.equal(MINIMAP_WIDTH_PX, 88);
  assert.equal(MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX, 560);

  const cases = [
    {
      name: "never hides even eligible editor",
      input: {
        mode: "never",
        isEditorTier: true,
        editorWidthPx: 900,
        contentHeightPx: 4000,
        viewportHeightPx: 600,
      },
      want: false,
    },
    {
      name: "always shows even narrow compact non-overflowing editor",
      input: {
        mode: "always",
        isEditorTier: false,
        editorWidthPx: 280,
        contentHeightPx: 200,
        viewportHeightPx: 600,
      },
      want: true,
    },
    {
      name: "auto hides when not in editor tier",
      input: {
        mode: "auto",
        isEditorTier: false,
        editorWidthPx: 700,
        contentHeightPx: 2000,
        viewportHeightPx: 600,
      },
      want: false,
    },
    {
      name: "auto hides when editor is narrower than threshold",
      input: {
        mode: "auto",
        isEditorTier: true,
        editorWidthPx: MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX - 1,
        contentHeightPx: 2000,
        viewportHeightPx: 600,
      },
      want: false,
    },
    {
      name: "auto hides when file fits inside viewport",
      input: {
        mode: "auto",
        isEditorTier: true,
        editorWidthPx: MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX,
        contentHeightPx: 600,
        viewportHeightPx: 600,
      },
      want: false,
    },
    {
      name: "auto shows at exact width threshold when editor tier overflows",
      input: {
        mode: "auto",
        isEditorTier: true,
        editorWidthPx: MINIMAP_AUTO_MIN_EDITOR_WIDTH_PX,
        contentHeightPx: 601,
        viewportHeightPx: 600,
      },
      want: true,
    },
  ];

  for (const tc of cases) {
    assert.equal(shouldShowMinimap(tc.input), tc.want, tc.name);
  }
});

test("computeMinimapMetrics handles short files without scrolling or scaling", () => {
  const pitch = MINIMAP_LINE_HEIGHT_PX + MINIMAP_LINE_GAP_PX;
  const metrics = computeMinimapMetrics({
    totalLines: 40,
    containerHeightPx: 500,
    firstVisibleLine: 1,
    lastVisibleLine: 30,
  });

  assert.equal(metrics.scaled, false);
  assert.equal(metrics.linePitchPx, pitch);
  assert.equal(metrics.contentHeightPx, 40 * pitch);
  assert.equal(metrics.scrollOffsetPx, 0);
  assert.equal(metrics.sliderTopPx, 0);
  assert.equal(metrics.sliderHeightPx, 30 * pitch);

  assert.equal(lineToMinimapY(1, metrics), 0);
  assert.equal(lineToMinimapY(11, metrics), 10 * pitch);
  assert.equal(minimapYToLine(0, 40, metrics), 1);
  assert.equal(minimapYToLine(10 * pitch, 40, metrics), 11);
  assert.equal(minimapYToLine(9999, 40, metrics), 40);
  assert.equal(minimapYToLine(-50, 40, metrics), 1);
});

test("computeMinimapMetrics tracks proportional scroll offset for medium files", () => {
  const pitch = MINIMAP_LINE_HEIGHT_PX + MINIMAP_LINE_GAP_PX;
  // 1000 lines * 3px = 3000px content inside 600px container => maxScroll = 2400px.
  const top = computeMinimapMetrics({
    totalLines: 1000,
    containerHeightPx: 600,
    firstVisibleLine: 1,
    lastVisibleLine: 40,
  });
  assert.equal(top.scaled, false);
  assert.equal(top.contentHeightPx, 1000 * pitch);
  assert.equal(top.scrollOffsetPx, 0);
  assert.equal(top.sliderTopPx, 0);
  assert.equal(top.sliderHeightPx, 40 * pitch);

  const mid = computeMinimapMetrics({
    totalLines: 1000,
    containerHeightPx: 600,
    firstVisibleLine: 481,
    lastVisibleLine: 520,
  });
  // (481 - 1) / (1000 - 40) = 480 / 960 = 0.5 => scrollOffsetPx = 1200.
  assert.equal(mid.scrollOffsetPx, 1200);
  assert.equal(mid.sliderTopPx, 480 * pitch - 1200);
  assert.equal(mid.sliderHeightPx, 40 * pitch);
  // Line 401 should map to y = 400*3 - 1200 = 0, and y = 0 maps back to line 401.
  assert.equal(lineToMinimapY(401, mid), 0);
  assert.equal(minimapYToLine(0, 1000, mid), 401);

  const bottom = computeMinimapMetrics({
    totalLines: 1000,
    containerHeightPx: 600,
    firstVisibleLine: 961,
    lastVisibleLine: 1000,
  });
  assert.equal(bottom.scrollOffsetPx, 2400);
  assert.equal(bottom.sliderTopPx, 600 - bottom.sliderHeightPx);
});

test("computeMinimapMetrics scales files above 10,000 lines and clamps slider height/bounds", () => {
  const totalLines = MINIMAP_SCALE_THRESHOLD_LINES + 10_000; // 20,000 lines
  const containerHeightPx = 500;

  const top = computeMinimapMetrics({
    totalLines,
    containerHeightPx,
    firstVisibleLine: 1,
    lastVisibleLine: 50,
  });

  assert.equal(top.scaled, true);
  assert.equal(top.linePitchPx, containerHeightPx / totalLines);
  assert.equal(top.contentHeightPx, containerHeightPx);
  assert.equal(top.scrollOffsetPx, 0);
  // 50 * 0.025 = 1.25px < 18px => clamped to MINIMAP_MIN_SLIDER_HEIGHT_PX.
  assert.equal(top.sliderHeightPx, MINIMAP_MIN_SLIDER_HEIGHT_PX);
  assert.equal(top.sliderTopPx, 0);

  // Near the very bottom, clamped slider must not overflow containerHeightPx.
  const bottom = computeMinimapMetrics({
    totalLines,
    containerHeightPx,
    firstVisibleLine: totalLines - 49,
    lastVisibleLine: totalLines,
  });
  assert.equal(bottom.scaled, true);
  assert.equal(bottom.sliderHeightPx, MINIMAP_MIN_SLIDER_HEIGHT_PX);
  assert.equal(bottom.sliderTopPx, containerHeightPx - MINIMAP_MIN_SLIDER_HEIGHT_PX);
  assert.ok(bottom.sliderTopPx + bottom.sliderHeightPx <= containerHeightPx);

  // Round-trip coordinate mapping on scaled documents.
  assert.equal(lineToMinimapY(1, top), 0);
  assert.equal(lineToMinimapY(10_001, top), 250);
  assert.equal(minimapYToLine(250, totalLines, top), 10_001);
  assert.equal(minimapYToLine(containerHeightPx, totalLines, top), totalLines);
});

test("computeMinimapMetrics stays safe on tiny or zero container heights", () => {
  const zero = computeMinimapMetrics({
    totalLines: 100,
    containerHeightPx: 0,
    firstVisibleLine: 1,
    lastVisibleLine: 10,
  });
  assert.equal(zero.sliderHeightPx, 0);
  assert.equal(zero.sliderTopPx, 0);

  const tiny = computeMinimapMetrics({
    totalLines: 500,
    containerHeightPx: 10,
    firstVisibleLine: 1,
    lastVisibleLine: 2,
  });
  assert.equal(tiny.sliderHeightPx, 10);
  assert.equal(tiny.sliderTopPx, 0);
});
