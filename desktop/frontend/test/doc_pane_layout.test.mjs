import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  DEFAULT_PANE_PX,
  DRAWER_BREAKPOINT_PX,
  MIN_PANE_PX,
  MIN_TRANSCRIPT_PX,
  SIDEBAR_WIDTH_PX,
  SPLITTER_WIDTH_PX,
  clampPaneWidth,
  isDrawerWidth,
  paneDisplayMode,
  shellGridColumns,
} from "../src/doc_pane_layout.ts";

/**
 * Extracts all declaration blocks matching an exact top-level CSS selector so
 * layout containment invariants can be regression-tested without a browser DOM.
 */
function cssDeclarationsFor(css, selector) {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const re = new RegExp(`(?:^|\\n)${escaped}\\s*\\{([^}]*)\\}`, "g");
  const blocks = [];
  let match;
  while ((match = re.exec(css)) !== null) {
    blocks.push(match[1]);
  }
  return blocks.join("\n");
}

test("isDrawerWidth triggers strictly below DRAWER_BREAKPOINT_PX", () => {
  assert.equal(isDrawerWidth(DRAWER_BREAKPOINT_PX - 1), true);
  assert.equal(isDrawerWidth(DRAWER_BREAKPOINT_PX), false);
  assert.equal(isDrawerWidth(1440), false);
  assert.equal(isDrawerWidth(0), false);
  assert.equal(isDrawerWidth(Number.NaN), false);
});

test("clampPaneWidth respects min pane width and min transcript width", () => {
  const shellW = 1440;
  const maxAllowed = shellW - SIDEBAR_WIDTH_PX - SPLITTER_WIDTH_PX - MIN_TRANSCRIPT_PX;
  assert.equal(clampPaneWidth(100, shellW), MIN_PANE_PX);
  assert.equal(clampPaneWidth(500, shellW), 500);
  assert.equal(clampPaneWidth(2000, shellW), maxAllowed);
  assert.equal(clampPaneWidth(Number.NaN, shellW), Math.min(DEFAULT_PANE_PX, maxAllowed));
  // Narrow shell still never goes below MIN_PANE_PX.
  assert.equal(clampPaneWidth(500, 800), MIN_PANE_PX);
});

test("paneDisplayMode and shellGridColumns cover closed, open, max, and drawer", () => {
  assert.equal(paneDisplayMode(false, false, 1440), "closed");
  assert.equal(paneDisplayMode(false, true, 1440), "closed");
  assert.equal(paneDisplayMode(true, false, 1440), "open");
  assert.equal(paneDisplayMode(true, true, 1440), "max");
  assert.equal(paneDisplayMode(true, false, 980), "drawer");
  assert.equal(paneDisplayMode(true, true, 980), "max");

  assert.equal(shellGridColumns("closed", 520), "18.5rem minmax(0, 1fr)");
  assert.equal(shellGridColumns("drawer", 520), "18.5rem minmax(0, 1fr)");
  assert.equal(shellGridColumns("max", 520), "18.5rem minmax(0, 1fr)");
  assert.equal(
    shellGridColumns("open", 520),
    `18.5rem minmax(${MIN_TRANSCRIPT_PX}px, 1fr) ${SPLITTER_WIDTH_PX}px 520px`,
  );
});

test("styles.css locks root viewport scroll and contains absolute labels in scroll panes", () => {
  const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");

  const rootDecls = cssDeclarationsFor(css, "html,\nbody");
  assert.match(rootDecls, /overflow:\s*hidden;/);
  assert.match(rootDecls, /overscroll-behavior:\s*none;/);

  const shellDecls = cssDeclarationsFor(css, ".sag-shell");
  assert.match(shellDecls, /grid-template-rows:\s*minmax\(0,\s*1fr\);/);
  assert.match(shellDecls, /overflow:\s*hidden;/);

  const workspaceDecls = cssDeclarationsFor(css, ".sag-workspace");
  assert.match(workspaceDecls, /overflow-y:\s*clip;/);
  // Must not set overflow: hidden on .sag-workspace, which would clip horizontal
  // cascading popovers (.sag-popover-submenu) when the right-side doc pane is open.
  assert.doesNotMatch(workspaceDecls, /(?:^|[\s;])overflow:\s*hidden;/);

  for (const scrollSelector of [
    ".sag-transcript",
    ".sag-sidebar-scroll",
    ".sag-plan-viewer-scroll",
  ]) {
    const decls = cssDeclarationsFor(css, scrollSelector);
    assert.match(decls, /position:\s*relative;/, `${scrollSelector} must contain absolute children`);
    assert.match(decls, /overscroll-behavior:\s*contain;/, `${scrollSelector} must contain scroll chaining`);
  }

  for (const cardSelector of [".sag-tool-card", ".sag-interaction-card"]) {
    const decls = cssDeclarationsFor(css, cardSelector);
    assert.match(decls, /position:\s*relative;/, `${cardSelector} must contain .visually-hidden labels`);
  }
});
