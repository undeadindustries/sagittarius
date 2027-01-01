import assert from "node:assert/strict";
import test from "node:test";
import {
  DEFAULT_COMPACT_PANE_PX,
  DEFAULT_SPLIT_RATIO,
  DRAWER_BREAKPOINT_PX,
  FILES_HOME_SPLIT_MIN_PX,
  MAX_SPLIT_RATIO,
  MIN_COMPACT_PANE_PX,
  MIN_EDITOR_PANE_PX,
  MIN_SPLIT_GROUP_WIDTH_PX,
  MIN_SPLIT_RATIO,
  MIN_TRANSCRIPT_PX,
  MIN_TREE_COL_PX,
  RAIL_WIDTH_PX,
  SIDEBAR_WIDTH_PX,
  SPLIT_DIVIDER_WIDTH_PX,
  SPLITTER_WIDTH_PX,
  canDisplaySplit,
  clampPanelWidthForTier,
  clampSplitRatio,
  clampTreeColumnWidth,
  defaultEditorWidth,
  maxDockedPaneWidth,
  normalizePersistedGroups,
  panelDisplayMode,
  rightPanelGridColumns,
  shouldShowContentColumn,
  shouldShowTreeColumn,
  splitGridColumns,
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

  // Dedicated chat windows hide the left sidebar and omit the 18.5rem column track.
  assert.equal(rightPanelGridColumns("rail", 280, false), `minmax(0, 1fr) ${RAIL_WIDTH_PX}px`);
  assert.equal(rightPanelGridColumns("drawer", 280, false), `minmax(0, 1fr) ${RAIL_WIDTH_PX}px`);
  assert.equal(rightPanelGridColumns("max", 640, false), "minmax(0, 1fr)");
  assert.equal(
    rightPanelGridColumns("open", 280, false),
    `minmax(${MIN_TRANSCRIPT_PX}px, 1fr) ${SPLITTER_WIDTH_PX}px 280px`,
  );
});

test("chat window geometry honors sidebarWidthPx = 0 instead of reserving a phantom 296px sidebar", () => {
  // Default chat window width (980px) has full width for transcript + right panel.
  assert.equal(panelDisplayMode(false, false, 980, MIN_COMPACT_PANE_PX, 0), "open");
  assert.equal(panelDisplayMode(false, false, 980, MIN_EDITOR_PANE_PX, 0), "open");
  // Below 480 + 6 + 420 = 906px, editor tier switches cleanly to drawer.
  assert.equal(panelDisplayMode(false, false, 905, MIN_EDITOR_PANE_PX, 0), "drawer");
  // Below 1100 - 296 = 804px workspace minimum, even compact tier switches to drawer.
  assert.equal(panelDisplayMode(false, false, 803, MIN_COMPACT_PANE_PX, 0), "drawer");

  assert.equal(defaultEditorWidth(980, 0), 490);
  assert.equal(maxDockedPaneWidth(980, MIN_EDITOR_PANE_PX, 0), 980 - SPLITTER_WIDTH_PX - MIN_TRANSCRIPT_PX);
  assert.equal(clampPanelWidthForTier(0, 980, "editor", 0), 490);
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

test("shouldShowTreeColumn keeps Files tree visible while respecting treeHidden on Terminal and content tabs", () => {
  // Compact Files view (content hidden) always shows the tree.
  assert.equal(shouldShowTreeColumn("files", false, true), true);
  assert.equal(shouldShowTreeColumn("files", false, false), true);
  // Wide/maximized Files tab still keeps the tree visible even if companion treeHidden is true.
  assert.equal(shouldShowTreeColumn("files", true, true), true);
  assert.equal(shouldShowTreeColumn("files", true, false), true);
  // Terminal, Changes, Side Question, File, and Plan respect treeHidden.
  for (const kind of ["terminal", "changes", "btw", "file", "untitled", "plan"]) {
    assert.equal(shouldShowTreeColumn(kind, true, true), false, `${kind} should hide tree when treeHidden=true`);
    assert.equal(shouldShowTreeColumn(kind, true, false), true, `${kind} should show tree when treeHidden=false`);
  }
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

test("canDisplaySplit, clampSplitRatio, and splitGridColumns enforce 604px threshold and auto-collapse", () => {
  const minWidth = 2 * MIN_SPLIT_GROUP_WIDTH_PX + SPLIT_DIVIDER_WIDTH_PX;
  assert.equal(minWidth, 604);

  assert.equal(
    canDisplaySplit({ tier: "editor", contentWidthPx: minWidth, group1TabCount: 1 }),
    true,
  );
  // Narrowing below 604px auto-collapses split; widening back restores it.
  assert.equal(
    canDisplaySplit({ tier: "editor", contentWidthPx: minWidth - 1, group1TabCount: 1 }),
    false,
  );
  assert.equal(
    canDisplaySplit({ tier: "compact", contentWidthPx: 900, group1TabCount: 1 }),
    false,
  );
  assert.equal(
    canDisplaySplit({ tier: "editor", contentWidthPx: 900, group1TabCount: 0 }),
    false,
  );
  assert.equal(
    canDisplaySplit({ tier: "editor", contentWidthPx: 900, group1TabCount: 1, displayMode: "drawer" }),
    false,
  );

  assert.equal(clampSplitRatio(0), DEFAULT_SPLIT_RATIO);
  assert.equal(clampSplitRatio(Number.NaN), DEFAULT_SPLIT_RATIO);
  assert.equal(clampSplitRatio(-0.5), DEFAULT_SPLIT_RATIO);
  assert.equal(clampSplitRatio(0.05), MIN_SPLIT_RATIO);
  assert.equal(clampSplitRatio(0.95), MAX_SPLIT_RATIO);
  assert.equal(clampSplitRatio(0.35), 0.35);

  assert.equal(splitGridColumns(0.35), "minmax(0, 0.35fr) 4px minmax(0, 0.65fr)");
});

test("normalizePersistedGroups migrates legacy openTabs/activeTab and clamps 2-group state", () => {
  // Legacy state without groups migrates to group 0.
  const migrated = normalizePersistedGroups({
    openTabs: ["src/a.ts", "src/b.ts"],
    activeTab: "file:src/b.ts",
  });
  assert.deepEqual(migrated, {
    groups: [
      { openTabs: ["src/a.ts", "src/b.ts"], activeTab: "file:src/b.ts" },
      { openTabs: [], activeTab: "" },
    ],
    splitRatio: DEFAULT_SPLIT_RATIO,
    focusedGroup: 0,
  });

  // Full 2-group roundtrip with valid splitRatio and focusedGroup.
  const twoGroup = normalizePersistedGroups({
    groups: [
      { openTabs: ["a.ts"], activeTab: "file:a.ts" },
      { openTabs: ["b.ts", "c.ts"], activeTab: "file:c.ts" },
    ],
    splitRatio: 0.6,
    focusedGroup: 1,
  });
  assert.deepEqual(twoGroup, {
    groups: [
      { openTabs: ["a.ts"], activeTab: "file:a.ts" },
      { openTabs: ["b.ts", "c.ts"], activeTab: "file:c.ts" },
    ],
    splitRatio: 0.6,
    focusedGroup: 1,
  });

  // Out-of-range splitRatio and focusedGroup pointing to empty group 1 are clamped.
  const clamped = normalizePersistedGroups({
    groups: [{ openTabs: ["a.ts"], activeTab: "file:a.ts" }],
    splitRatio: 0.99,
    focusedGroup: 1,
  });
  assert.equal(clamped.splitRatio, MAX_SPLIT_RATIO);
  assert.equal(clamped.focusedGroup, 0);

  const lowClamped = normalizePersistedGroups({
    groups: [
      { openTabs: ["a.ts"], activeTab: "file:a.ts" },
      { openTabs: ["b.ts"], activeTab: "file:b.ts" },
    ],
    splitRatio: 0.05,
    focusedGroup: 9,
  });
  assert.equal(lowClamped.splitRatio, MIN_SPLIT_RATIO);
  assert.equal(lowClamped.focusedGroup, 0);
});

test("split-editor and group-focus shortcuts map Cmd/Ctrl+\\, Cmd/Ctrl+Shift+\\, and Cmd/Ctrl+1..9", () => {
  assert.equal(
    shortcutAction(
      { key: "\\", code: "Backslash", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false },
      true,
    ),
    "view:split-editor",
  );
  assert.equal(
    shortcutAction(
      { key: "\\", code: "Backslash", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false },
      false,
    ),
    "view:split-editor",
  );
  assert.equal(
    shortcutAction(
      { key: "|", code: "Backslash", metaKey: true, ctrlKey: false, altKey: false, shiftKey: true },
      true,
    ),
    "view:split-editor-down",
  );
  assert.equal(
    shortcutAction(
      { key: "|", code: "Backslash", metaKey: false, ctrlKey: true, altKey: false, shiftKey: true },
      false,
    ),
    "view:split-editor-down",
  );
  for (let i = 1; i <= 9; i++) {
    assert.equal(
      shortcutAction(
        { key: String(i), code: `Digit${i}`, metaKey: true, ctrlKey: false, altKey: false, shiftKey: false },
        true,
      ),
      `focus-group-${i - 1}`,
    );
    assert.equal(
      shortcutAction(
        { key: String(i), code: `Digit${i}`, metaKey: false, ctrlKey: true, altKey: false, shiftKey: false },
        false,
      ),
      `focus-group-${i - 1}`,
    );
  }
});
