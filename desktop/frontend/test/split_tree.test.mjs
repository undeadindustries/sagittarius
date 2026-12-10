import assert from "node:assert/strict";
import test from "node:test";
import {
  DEFAULT_SPLIT_RATIO,
  MAX_EDITOR_GROUPS,
  MAX_LAYOUT_TREE_DEPTH,
  MIN_SPLIT_GROUP_HEIGHT_PX,
  MIN_SPLIT_GROUP_WIDTH_PX,
  MIN_SPLIT_RATIO,
  MAX_SPLIT_RATIO,
  SPLIT_DIVIDER_SIZE_PX,
  allocateNextGroupId,
  allocateNextSplitId,
  canDisplayLayoutTree,
  findSplitRatio,
  layoutTreeDepth,
  listLeaves,
  minSizeOfNode,
  normalizePersistedLayout,
  removeLeaf,
  splitLeaf,
  splitTrackTemplate,
  updateSplitRatio,
} from "../src/split_tree.ts";

test("splitLeaf supports nested row and col splits with deterministic in-order DFS leaves", () => {
  const root = { kind: "leaf", groupId: "g0" };
  // Split g0 right -> (g0 | g1)
  const t1 = splitLeaf(root, "g0", "g1", "s0", "row", 0.5);
  assert.deepEqual(listLeaves(t1), ["g0", "g1"]);
  assert.equal(layoutTreeDepth(t1), 2);

  // Split g1 down -> (g0 | (g1 / g2))
  const t2 = splitLeaf(t1, "g1", "g2", "s1", "col", 0.4);
  assert.deepEqual(listLeaves(t2), ["g0", "g1", "g2"]);
  assert.equal(layoutTreeDepth(t2), 3);

  // Split g0 down -> ((g0 / g3) | (g1 / g2))
  const t3 = splitLeaf(t2, "g0", "g3", "s2", "col", 0.6);
  assert.deepEqual(listLeaves(t3), ["g0", "g3", "g1", "g2"]);
  assert.equal(layoutTreeDepth(t3), 3);

  // Duplicate groupId or missing target leaves tree unchanged by reference.
  assert.equal(splitLeaf(t3, "g0", "g2", "s9", "row"), t3);
  assert.equal(splitLeaf(t3, "missing", "g4", "s9", "row"), t3);
});

test("removeLeaf promotes sibling into parent slot and returns null only for sole root leaf", () => {
  const root = { kind: "leaf", groupId: "g0" };
  assert.equal(removeLeaf(root, "g0"), null);
  assert.equal(removeLeaf(root, "nope"), root);

  const t1 = splitLeaf(root, "g0", "g1", "s0", "row");
  const t2 = splitLeaf(t1, "g1", "g2", "s1", "col");
  assert.deepEqual(listLeaves(t2), ["g0", "g1", "g2"]);

  // Removing g1 promotes g2 into s1's slot under s0.
  const afterG1 = removeLeaf(t2, "g1");
  assert.ok(afterG1);
  assert.equal(afterG1.kind, "split");
  assert.deepEqual(listLeaves(afterG1), ["g0", "g2"]);
  assert.equal(layoutTreeDepth(afterG1), 2);

  // Removing g0 promotes g2 to sole root leaf.
  const afterG0 = removeLeaf(afterG1, "g0");
  assert.deepEqual(afterG0, { kind: "leaf", groupId: "g2" });
});

test("splitLeaf enforces MAX_EDITOR_GROUPS (9) and MAX_LAYOUT_TREE_DEPTH (8)", () => {
  // Depth cap: splitting the deepest leaf repeatedly stops at depth 8 (8 leaves in a chain).
  let chain = { kind: "leaf", groupId: "g0" };
  for (let i = 1; i <= 12; i++) {
    const deepest = `g${i - 1}`;
    const next = splitLeaf(chain, deepest, `g${i}`, `s${i - 1}`, "row");
    if (next === chain) break;
    chain = next;
  }
  assert.equal(layoutTreeDepth(chain), MAX_LAYOUT_TREE_DEPTH);
  assert.equal(listLeaves(chain).length, MAX_LAYOUT_TREE_DEPTH);

  // Splitting a shallower leaf in that chain can still add the 9th group, then hits MAX_EDITOR_GROUPS.
  const with9 = splitLeaf(chain, "g0", "g8", "s8", "col");
  assert.equal(listLeaves(with9).length, MAX_EDITOR_GROUPS);
  assert.equal(layoutTreeDepth(with9), MAX_LAYOUT_TREE_DEPTH);

  // 10th group must be rejected regardless of target depth.
  const tenth = splitLeaf(with9, "g0", "g9", "s9", "row");
  assert.equal(tenth, with9);
});

test("updateSplitRatio clamps ratios to [0.2, 0.8] and splitTrackTemplate formats CSS Grid tracks", () => {
  let tree = { kind: "leaf", groupId: "g0" };
  tree = splitLeaf(tree, "g0", "g1", "s0", "row", 0.5);
  tree = splitLeaf(tree, "g1", "g2", "s1", "col", 0.5);

  const high = updateSplitRatio(tree, "s0", 0.99);
  assert.equal(findSplitRatio(high, "s0"), MAX_SPLIT_RATIO);
  assert.equal(findSplitRatio(high, "s1"), DEFAULT_SPLIT_RATIO);

  const low = updateSplitRatio(high, "s1", 0.01);
  assert.equal(findSplitRatio(low, "s1"), MIN_SPLIT_RATIO);

  const fallback = updateSplitRatio(low, "s1", Number.NaN);
  assert.equal(findSplitRatio(fallback, "s1"), DEFAULT_SPLIT_RATIO);

  assert.equal(splitTrackTemplate(0.35), "minmax(0, 0.35fr) 4px minmax(0, 0.65fr)");
  assert.equal(splitTrackTemplate(0.95), "minmax(0, 0.8fr) 4px minmax(0, 0.2fr)");
});

test("minSizeOfNode and canDisplayLayoutTree compute nested min width/height accurately", () => {
  const leaf = { kind: "leaf", groupId: "g0" };
  assert.deepEqual(minSizeOfNode(leaf), {
    minWidth: MIN_SPLIT_GROUP_WIDTH_PX,
    minHeight: MIN_SPLIT_GROUP_HEIGHT_PX,
  });

  // Single leaf never counts as multi-group split display.
  assert.equal(
    canDisplayLayoutTree({
      tier: "editor",
      displayMode: "open",
      contentWidthPx: 1200,
      contentHeightPx: 900,
      tree: leaf,
    }),
    false,
  );

  // 2x2 grid: ((g0 / g3) | (g1 / g2))
  let grid = splitLeaf(leaf, "g0", "g1", "s0", "row");
  grid = splitLeaf(grid, "g0", "g3", "s1", "col");
  grid = splitLeaf(grid, "g1", "g2", "s2", "col");

  const expectedW = 2 * MIN_SPLIT_GROUP_WIDTH_PX + SPLIT_DIVIDER_SIZE_PX;
  const expectedH = 2 * MIN_SPLIT_GROUP_HEIGHT_PX + SPLIT_DIVIDER_SIZE_PX;
  assert.deepEqual(minSizeOfNode(grid), { minWidth: expectedW, minHeight: expectedH });

  assert.equal(
    canDisplayLayoutTree({
      tier: "editor",
      displayMode: "open",
      contentWidthPx: expectedW,
      contentHeightPx: expectedH,
      tree: grid,
    }),
    true,
  );
  assert.equal(
    canDisplayLayoutTree({
      tier: "editor",
      displayMode: "open",
      contentWidthPx: expectedW - 1,
      contentHeightPx: expectedH,
      tree: grid,
    }),
    false,
  );
  assert.equal(
    canDisplayLayoutTree({
      tier: "editor",
      displayMode: "open",
      contentWidthPx: expectedW,
      contentHeightPx: expectedH - 1,
      tree: grid,
    }),
    false,
  );
  assert.equal(
    canDisplayLayoutTree({
      tier: "editor",
      displayMode: "drawer",
      contentWidthPx: 2000,
      contentHeightPx: 2000,
      tree: grid,
    }),
    false,
  );
  assert.equal(
    canDisplayLayoutTree({
      tier: "compact",
      displayMode: "open",
      contentWidthPx: 2000,
      contentHeightPx: 2000,
      tree: grid,
    }),
    false,
  );
});

test("normalizePersistedLayout migrates v0 openTabs, v1 2-group state, and v2 layout trees", () => {
  // v0 legacy openTabs/activeTab
  const v0 = normalizePersistedLayout({
    openTabs: ["src/a.ts", "src/b.ts"],
    activeTab: "file:src/b.ts",
  });
  assert.deepEqual(v0, {
    tree: { kind: "leaf", groupId: "g0" },
    groups: [{ id: "g0", openTabs: ["src/a.ts", "src/b.ts"], activeTab: "file:src/b.ts" }],
    focusedGroupId: "g0",
    focusedGroupIndex: 0,
  });

  // v1 2-group groups[] + splitRatio
  const v1 = normalizePersistedLayout({
    groups: [
      { openTabs: ["a.ts"], activeTab: "file:a.ts" },
      { openTabs: ["b.ts"], activeTab: "file:b.ts" },
    ],
    splitRatio: 0.65,
    focusedGroup: 1,
  });
  assert.deepEqual(v1.tree, {
    kind: "split",
    id: "s0",
    dir: "row",
    ratio: 0.65,
    a: { kind: "leaf", groupId: "g0" },
    b: { kind: "leaf", groupId: "g1" },
  });
  assert.deepEqual(v1.groups, [
    { id: "g0", openTabs: ["a.ts"], activeTab: "file:a.ts" },
    { id: "g1", openTabs: ["b.ts"], activeTab: "file:b.ts" },
  ]);
  assert.equal(v1.focusedGroupId, "g1");
  assert.equal(v1.focusedGroupIndex, 1);

  // v2 nested tree with vertical split and out-of-range ratio
  const v2 = normalizePersistedLayout({
    layout: {
      kind: "split",
      id: "s0",
      dir: "row",
      ratio: 0.95,
      a: { kind: "leaf", groupId: "g0" },
      b: {
        kind: "split",
        id: "s1",
        dir: "col",
        ratio: 0.1,
        a: { kind: "leaf", groupId: "g1" },
        b: { kind: "leaf", groupId: "g2" },
      },
    },
    groups: [
      { id: "g2", openTabs: ["c.ts"], activeTab: "file:c.ts" },
      { id: "g0", openTabs: ["a.ts"], activeTab: "file:a.ts" },
      { id: "g1", openTabs: ["b.ts"], activeTab: "file:b.ts" },
    ],
    focusedGroup: 2,
  });
  assert.deepEqual(listLeaves(v2.tree), ["g0", "g1", "g2"]);
  assert.equal(findSplitRatio(v2.tree, "s0"), MAX_SPLIT_RATIO);
  assert.equal(findSplitRatio(v2.tree, "s1"), MIN_SPLIT_RATIO);
  // Groups are reordered into DFS leaf order!
  assert.deepEqual(
    v2.groups.map((g) => g.id),
    ["g0", "g1", "g2"],
  );
  assert.equal(v2.focusedGroupId, "g2");
  assert.equal(v2.focusedGroupIndex, 2);

  // Malformed layout falls back gracefully to v1 groups[].
  const malformed = normalizePersistedLayout({
    layout: { kind: "split", id: "s0", dir: "diagonal", ratio: 0.5, a: null, b: null },
    groups: [{ openTabs: ["fallback.ts"], activeTab: "file:fallback.ts" }],
    focusedGroup: 5,
  });
  assert.deepEqual(malformed.tree, { kind: "leaf", groupId: "g0" });
  assert.deepEqual(malformed.groups, [
    { id: "g0", openTabs: ["fallback.ts"], activeTab: "file:fallback.ts" },
  ]);
  assert.equal(malformed.focusedGroupIndex, 0);
});

test("allocateNextGroupId and allocateNextSplitId pick lowest unused IDs", () => {
  assert.equal(allocateNextGroupId(["g0", "g2"]), "g1");
  let tree = { kind: "leaf", groupId: "g0" };
  tree = splitLeaf(tree, "g0", "g1", "s0", "row");
  tree = splitLeaf(tree, "g1", "g2", "s2", "col");
  assert.equal(allocateNextSplitId(tree), "s1");
});
