import assert from "node:assert/strict";
import test from "node:test";
import {
  buildSplitRows,
  buildUnifiedRows,
  computeDiffGutterLines,
  computeIntraLineHighlight,
  computeVirtualWindow,
} from "../src/diff_rows.ts";

test("computeIntraLineHighlight highlights changed middle span and skips unrelated lines", () => {
  const same = computeIntraLineHighlight("const x = 1;", "const x = 2;");
  assert.deepEqual(same.oldSpans, [{ start: 10, end: 11 }]);
  assert.deepEqual(same.newSpans, [{ start: 10, end: 11 }]);

  const unrelated = computeIntraLineHighlight("aaaaaaaaaa", "bbbbbbbbbb");
  assert.deepEqual(unrelated.oldSpans, []);
  assert.deepEqual(unrelated.newSpans, []);
});

test("buildUnifiedRows and buildSplitRows emit gaps, hunk headers, and 1:1 word spans", () => {
  const hunks = [
    {
      id: "h1",
      oldStart: 10,
      oldLines: 3,
      newStart: 10,
      newLines: 3,
      lines: [
        { op: " ", text: "ctx1" },
        { op: "-", text: "const x = 1;" },
        { op: "+", text: "const x = 2;" },
        { op: " ", text: "ctx2" },
      ],
    },
  ];

  const uni = buildUnifiedRows(hunks);
  assert.equal(uni[0].kind, "gap");
  assert.equal(uni[0].count, 9);
  assert.equal(uni[1].kind, "hunk");
  assert.equal(uni[1].hunkId, "h1");
  const delRow = uni.find((r) => r.kind === "line" && r.op === "-");
  const addRow = uni.find((r) => r.kind === "line" && r.op === "+");
  assert.deepEqual(delRow?.wordSpans, [{ start: 10, end: 11 }]);
  assert.deepEqual(addRow?.wordSpans, [{ start: 10, end: 11 }]);

  // Expanding the gap replaces the gap row with context lines.
  const expanded = buildUnifiedRows(hunks, { [uni[0].gapId]: ["l1", "l2"] });
  assert.equal(expanded[0].kind, "line");
  assert.equal(expanded[0].text, "l1");

  const split = buildSplitRows(hunks);
  const pair = split.find((r) => r.kind === "pair" && r.left.op === "-");
  assert.equal(pair?.right.op, "+");
  assert.deepEqual(pair?.left.wordSpans, [{ start: 10, end: 11 }]);
  assert.deepEqual(pair?.right.wordSpans, [{ start: 10, end: 11 }]);
});

test("computeVirtualWindow handles 5000 hunks cleanly within frame budget", () => {
  const hunks = [];
  for (let i = 0; i < 5000; i++) {
    const line = i * 10 + 1;
    hunks.push({
      id: `h-${i}`,
      oldStart: line,
      oldLines: 1,
      newStart: line,
      newLines: 1,
      lines: [
        { op: "-", text: `old ${i}` },
        { op: "+", text: `new ${i}` },
      ],
    });
  }
  const t0 = performance.now();
  const rows = buildUnifiedRows(hunks);
  const win = computeVirtualWindow(rows.length, 50000, 600, 22, 16);
  const elapsed = performance.now() - t0;
  assert.ok(rows.length > 15000);
  assert.ok(win.end - win.start < 100);
  assert.ok(elapsed < 250, `expected fast row build, took ${elapsed}ms`);
});

test("computeDiffGutterLines classifies added, modified, and deleted lines", () => {
  const markers = computeDiffGutterLines([
    {
      id: "h-add",
      oldStart: 1,
      oldLines: 1,
      newStart: 1,
      newLines: 2,
      lines: [
        { op: " ", text: "a" },
        { op: "+", text: "b" },
      ],
    },
    {
      id: "h-mod",
      oldStart: 5,
      oldLines: 1,
      newStart: 6,
      newLines: 1,
      lines: [
        { op: "-", text: "old" },
        { op: "+", text: "new" },
      ],
    },
    {
      id: "h-del",
      oldStart: 10,
      oldLines: 1,
      newStart: 10,
      newLines: 0,
      lines: [{ op: "-", text: "gone" }],
    },
  ]);

  assert.deepEqual(markers.get(2), { kind: "add", hunkId: "h-add" });
  assert.deepEqual(markers.get(6), { kind: "mod", hunkId: "h-mod" });
  assert.deepEqual(markers.get(10), { kind: "del", hunkId: "h-del" });
});

test("computeVirtualWindow clamps scrollTop when a diff shrinks on the same path", () => {
  const win = computeVirtualWindow(15, 3000, 480, 22, 16);
  assert.equal(win.start, 0);
  assert.equal(win.end, 15);
  assert.equal(win.topPadPx, 0);
  assert.equal(win.bottomPadPx, 0);
});
