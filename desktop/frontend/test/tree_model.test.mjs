import assert from "node:assert/strict";
import test from "node:test";
import { CompareFSEntriesClient, naturalCompareFold } from "../src/file_naming_sort.ts";
import {
  TREE_ROW_HEIGHT_PX,
  TreeModel,
  classifyGitXY,
  computeVirtualSlice,
  matchesExcludePattern,
  normalizeSelectionRoots,
} from "../src/tree_model.ts";

test("naturalCompareFold and CompareFSEntriesClient sort directories first then natural case-insensitive", () => {
  assert.ok(naturalCompareFold("file2.ts", "file10.ts") < 0);
  assert.ok(naturalCompareFold("File2.ts", "file10.ts") < 0);
  assert.ok(naturalCompareFold("02.txt", "002.txt") < 0);

  const raw = [
    { name: "z.ts", path: "z.ts", kind: "file", size: 1, mtimeNano: 1 },
    { name: "file10.ts", path: "file10.ts", kind: "file", size: 1, mtimeNano: 1 },
    { name: "src", path: "src", kind: "dir", size: 0, mtimeNano: 1 },
    { name: "file2.ts", path: "file2.ts", kind: "file", size: 1, mtimeNano: 1 },
    { name: "docs-link", path: "docs-link", kind: "symlink", target: "dir", size: 0, mtimeNano: 1 },
  ];
  const sorted = [...raw].sort(CompareFSEntriesClient);
  assert.deepEqual(
    sorted.map((e) => e.name),
    ["docs-link", "src", "file2.ts", "file10.ts", "z.ts"],
  );
});

test("computeVirtualSlice bounds 100k rows in O(1) with exact pixel spacers", () => {
  const slice = computeVirtualSlice(100_000, 22_000, 440, TREE_ROW_HEIGHT_PX, 10);
  // First visible row = 22000 / 22 = 1000; visible count = 440 / 22 = 20.
  assert.equal(slice.startIndex, 990);
  assert.equal(slice.endIndex, 1030);
  assert.equal(slice.topSpacerPx, 990 * 22);
  assert.equal(slice.bottomSpacerPx, (100_000 - 1030) * 22);
  assert.equal(
    slice.topSpacerPx + (slice.endIndex - slice.startIndex) * 22 + slice.bottomSpacerPx,
    100_000 * 22,
  );
});

test("classifyGitXY and TreeModel propagate strongest git badge and ignored ancestors", () => {
  assert.equal(classifyGitXY("??"), "U");
  assert.equal(classifyGitXY(" M"), "M");
  assert.equal(classifyGitXY("A "), "A");
  assert.equal(classifyGitXY(" D"), "D");
  assert.equal(classifyGitXY("UU"), "C");
  assert.equal(classifyGitXY("R "), "R");

  const model = new TreeModel();
  model.setDirEntries(
    "",
    [
      { name: ".git", path: ".git", kind: "dir", size: 0, mtimeNano: 1 },
      { name: "node_modules", path: "node_modules", kind: "dir", size: 0, mtimeNano: 1 },
      { name: "src", path: "src", kind: "dir", size: 0, mtimeNano: 1 },
      { name: "escape", path: "escape", kind: "symlink", target: "outside", size: 0, mtimeNano: 1 },
    ],
    4,
    false,
  );
  model.setDirEntries(
    "src",
    [
      { name: "a.ts", path: "src/a.ts", kind: "file", size: 10, mtimeNano: 1 },
      { name: "b.ts", path: "src/b.ts", kind: "file", size: 10, mtimeNano: 1 },
    ],
    2,
    false,
  );
  model.setExpanded("src", true);
  model.setGitStatus([
    { path: "node_modules", ignored: true },
    { path: "src/a.ts", xy: " M" },
    { path: "src/b.ts", xy: "UU" },
  ]);

  const rows = model.visibleRows();
  // .git is hidden by default files.exclude.
  assert.ok(!rows.some((r) => r.path === ".git"));

  const nm = rows.find((r) => r.path === "node_modules");
  assert.equal(nm?.ignored, true);

  // src folder takes strongest descendant state ('C' > 'M').
  const srcRow = rows.find((r) => r.path === "src");
  assert.equal(srcRow?.gitBadge, "C");
  assert.equal(srcRow?.expanded, true);

  // Outside symlink is shown but not expandable.
  const esc = rows.find((r) => r.path === "escape");
  assert.equal(esc?.outsideWorkspace, true);
  assert.equal(esc?.isExpandable, false);
});

test("matchesExcludePattern, normalizeSelectionRoots, range selection, and typeahead", () => {
  assert.equal(matchesExcludePattern(".DS_Store", ".DS_Store", ".DS_Store"), true);
  assert.equal(matchesExcludePattern("a/b/foo.pyc", "foo.pyc", "*.pyc"), true);
  assert.equal(matchesExcludePattern("dist/assets/app.js", "app.js", "dist/**"), true);
  assert.equal(matchesExcludePattern("src/dist.ts", "dist.ts", "dist/**"), false);

  assert.deepEqual(
    normalizeSelectionRoots(["src/a.ts", "src", "src/sub/b.ts", "README.md"]),
    ["README.md", "src"],
  );

  const model = new TreeModel();
  model.setDirEntries(
    "",
    [
      { name: "alpha.go", path: "alpha.go", kind: "file", size: 1, mtimeNano: 1 },
      { name: "beta.go", path: "beta.go", kind: "file", size: 1, mtimeNano: 1 },
      { name: "gamma.go", path: "gamma.go", kind: "file", size: 1, mtimeNano: 1 },
    ],
    3,
    false,
  );
  model.selectSingle("alpha.go");
  model.selectRangeTo("gamma.go");
  assert.deepEqual(model.getNormalizedSelectedRoots(), ["alpha.go", "beta.go", "gamma.go"]);

  const hit = model.findTypeaheadMatch("gam", 0);
  assert.equal(hit?.path, "gamma.go");
});

test("TreeModel compacts single-child directory chains onto one row and uncompacts on demand", () => {
  const model = new TreeModel();
  model.setDirEntries("", [{ name: "src", path: "src", kind: "dir", size: 0, mtimeNano: 1 }], 1, false);
  model.setDirEntries("src", [{ name: "main", path: "src/main", kind: "dir", size: 0, mtimeNano: 1 }], 1, false);
  model.setDirEntries("src/main", [{ name: "go", path: "src/main/go", kind: "dir", size: 0, mtimeNano: 1 }], 1, false);
  model.setDirEntries(
    "src/main/go",
    [
      { name: "app.go", path: "src/main/go/app.go", kind: "file", size: 12, mtimeNano: 1 },
      { name: "util.go", path: "src/main/go/util.go", kind: "file", size: 12, mtimeNano: 1 },
    ],
    2,
    false,
  );
  model.setExpandedPaths(["src", "src/main", "src/main/go"]);

  const rows = model.visibleRows();
  assert.equal(rows.length, 3);
  assert.equal(rows[0]?.name, "src/main/go");
  assert.equal(rows[0]?.path, "src/main/go");
  assert.deepEqual(rows[0]?.compactChain, ["src", "src/main", "src/main/go"]);
  assert.equal(rows[1]?.depth, 2);
  assert.equal(rows[1]?.path, "src/main/go/app.go");

  // Uncompacting temporarily during inline rename splits the chain cleanly.
  model.setUncompactTemporarily("src/main", true);
  const splitRows = model.visibleRows();
  assert.equal(splitRows[0]?.name, "src");
  assert.equal(splitRows[1]?.name, "main");
  model.setUncompactTemporarily("src/main", false);
  assert.equal(model.visibleRows()[0]?.name, "src/main/go");
});
