import assert from "node:assert/strict";
import test from "node:test";
import {
  DEFAULT_COMPACT_PANE_PX,
  DRAWER_BREAKPOINT_PX,
  FILES_HOME_SPLIT_MIN_PX,
  MIN_COMPACT_PANE_PX,
  MIN_EDITOR_PANE_PX,
  MIN_TRANSCRIPT_PX,
  MIN_TREE_COL_PX,
  RAIL_WIDTH_PX,
  SIDEBAR_WIDTH_PX,
  SPLITTER_WIDTH_PX,
  clampPanelWidthForTier,
  clampTreeColumnWidth,
  defaultEditorWidth,
  panelDisplayMode,
  rightPanelGridColumns,
  shouldShowContentColumn,
} from "../src/panel_layout.ts";
import { ShortcutDeduper, shortcutAction } from "../src/shortcuts.ts";

test("panelDisplayMode covers rail, open, max, and drawer (<1100px or insufficient docked budget)", () => {
  assert.equal(panelDisplayMode(true, false, 1440), "rail");
  assert.equal(panelDisplayMode(true, true, 1440), "rail");
  assert.equal(panelDisplayMode(false, false, 1440), "open");
  assert.equal(panelDisplayMode(false, true, 1440), "max");
  assert.equal(panelDisplayMode(false, false, DRAWER_BREAKPOINT_PX - 1), "drawer");
  assert.equal(panelDisplayMode(false, true, DRAWER_BREAKPOINT_PX - 1), "max");
  // Editor tier requires sidebar (296) + transcript (480) + splitter (6) + editor min (420) = 1202px;
  // between 1100px and 1201px it must switch to drawer rather than overflowing .sag-shell!
  assert.equal(panelDisplayMode(false, false, 1140, MIN_EDITOR_PANE_PX, 296), "drawer");
  assert.equal(panelDisplayMode(false, false, 1202, MIN_EDITOR_PANE_PX, 296), "open");
  assert.equal(panelDisplayMode(false, false, 1140, MIN_COMPACT_PANE_PX, 241), "open");
});

test("rightPanelGridColumns allocates 44px rail when collapsed and preserves transcript min when open", () => {
  assert.equal(rightPanelGridColumns("rail", 280), `18.5rem minmax(0, 1fr) ${RAIL_WIDTH_PX}px`);
  assert.equal(rightPanelGridColumns("drawer", 280), `18.5rem minmax(0, 1fr) ${RAIL_WIDTH_PX}px`);
  assert.equal(rightPanelGridColumns("max", 640), "18.5rem minmax(0, 1fr)");
  assert.equal(
    rightPanelGridColumns("open", 280),
    `18.5rem minmax(${MIN_TRANSCRIPT_PX}px, 1fr) ${SPLITTER_WIDTH_PX}px 280px`,
  );
});

test("clampPanelWidthForTier separates compact (280px default) and editor (~50%) tiers", () => {
  const shellW = 1440;
  const maxAllowed = shellW - SIDEBAR_WIDTH_PX - SPLITTER_WIDTH_PX - MIN_TRANSCRIPT_PX;

  assert.equal(clampPanelWidthForTier(0, shellW, "compact"), DEFAULT_COMPACT_PANE_PX);
  assert.equal(clampPanelWidthForTier(120, shellW, "compact"), MIN_COMPACT_PANE_PX);
  assert.equal(clampPanelWidthForTier(5000, shellW, "compact"), maxAllowed);

  assert.equal(clampPanelWidthForTier(0, shellW, "editor"), defaultEditorWidth(shellW));
  assert.equal(clampPanelWidthForTier(200, shellW, "editor"), MIN_EDITOR_PANE_PX);
  assert.equal(clampTreeColumnWidth(50, 600), MIN_TREE_COL_PX);
  assert.equal(clampTreeColumnWidth(999, 600), 330);
});

test("shouldShowContentColumn keeps compact Files tree-only until widened or switched", () => {
  assert.equal(shouldShowContentColumn("files", 280, false), false);
  assert.equal(shouldShowContentColumn("files", FILES_HOME_SPLIT_MIN_PX, false), true);
  assert.equal(shouldShowContentColumn("files", 280, true), true);
  assert.equal(shouldShowContentColumn("file", 280, false), true);
  assert.equal(shouldShowContentColumn("plan", 280, false), true);
  assert.equal(shouldShowContentColumn("changes", 280, false), true);
});

test("right-panel shortcuts map toggle-right-panel, focus-files, quick-open, save, and ignore AltGr", () => {
  assert.equal(
    shortcutAction(
      { key: "∫", code: "KeyB", metaKey: true, ctrlKey: false, altKey: true, shiftKey: false },
      true,
    ),
    "toggle-right-panel",
  );
  assert.equal(
    shortcutAction(
      { key: "b", code: "KeyB", metaKey: false, ctrlKey: true, altKey: true, shiftKey: false, altGraph: true },
      false,
    ),
    null,
  );
  assert.equal(
    shortcutAction(
      { key: "E", code: "KeyE", metaKey: true, ctrlKey: false, altKey: false, shiftKey: true },
      true,
    ),
    "focus-files",
  );
  assert.equal(
    shortcutAction(
      { key: "p", code: "KeyP", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false },
      true,
    ),
    "quick-open",
  );
  assert.equal(
    shortcutAction(
      { key: "s", code: "KeyS", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false },
      false,
    ),
    "file-save",
  );
  assert.equal(
    shortcutAction(
      { key: "`", code: "Backquote", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false },
      true,
    ),
    "focus-terminal",
  );
  assert.equal(
    shortcutAction(
      { key: "`", code: "Backquote", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false },
      false,
    ),
    "focus-terminal",
  );
  assert.equal(
    shortcutAction(
      { key: "~", code: "Backquote", metaKey: false, ctrlKey: true, altKey: false, shiftKey: true },
      true,
    ),
    "new-terminal",
  );
  assert.equal(
    shortcutAction(
      { key: "`", code: "Backquote", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false, altGraph: true },
      false,
    ),
    null,
  );

  const deduper = new ShortcutDeduper();
  assert.equal(deduper.canRunWithoutRecording("edit-undo", 1000), true);
  assert.equal(deduper.shouldRun("edit-undo", 1000), true);
  assert.equal(deduper.canRunWithoutRecording("edit-undo", 1050), false);
  assert.equal(deduper.canRunWithoutRecording("edit-undo", 1200), true);
});
