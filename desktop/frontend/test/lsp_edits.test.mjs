// Unit tests for pure LSP edit conversion (src/lsp/format.ts) and
// WorkspaceEdit normalization & root confinement (src/lsp/rename.ts).
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { Text } from "@codemirror/state";
import { clampLspPositionToOffset, lspEditsToChangeSpecs } from "../src/lsp/format.ts";
import { normalizeWorkspaceEdit } from "../src/lsp/rename.ts";

describe("lspEditsToChangeSpecs", () => {
  it("returns empty array for empty edits", () => {
    assert.deepEqual(lspEditsToChangeSpecs("hello\nworld", []), []);
  });

  it("converts multi-line LF positions and sorts out-of-order edits", () => {
    const doc = "func main() {\n\tfmt.Println(\"hi\")\n}\n";
    const specs = lspEditsToChangeSpecs(doc, [
      {
        range: {
          start: { line: 1, character: 1 },
          end: { line: 1, character: 4 },
        },
        newText: "log",
      },
      {
        range: {
          start: { line: 0, character: 5 },
          end: { line: 0, character: 9 },
        },
        newText: "run",
      },
    ]);
    assert.deepEqual(specs, [
      { from: 5, to: 9, insert: "run" },
      { from: 15, to: 18, insert: "log" },
    ]);
  });

  it("handles CRLF line endings and UTF-16 surrogate pairs accurately", () => {
    // "😀" is 2 UTF-16 code units.
    const doc = "a😀b\r\ncde\r\n";
    const specs = lspEditsToChangeSpecs(doc, [
      {
        range: {
          start: { line: 0, character: 3 }, // 'b' after 'a' (1) + '😀' (2)
          end: { line: 0, character: 4 },
        },
        newText: "B",
      },
      {
        range: {
          start: { line: 1, character: 1 }, // 'd' on line 1 (after \r\n)
          end: { line: 1, character: 2 },
        },
        newText: "D",
      },
    ]);
    assert.deepEqual(specs, [
      { from: 3, to: 4, insert: "B" },
      { from: 7, to: 8, insert: "D" },
    ]);
  });

  it("clamps out-of-bounds line and character offsets to EOF / line end", () => {
    const doc = "abc\ndef";
    const specs = lspEditsToChangeSpecs(doc, [
      {
        range: {
          start: { line: 0, character: 99 },
          end: { line: 0, character: 120 },
        },
        newText: "!",
      },
      {
        range: {
          start: { line: 10, character: 0 },
          end: { line: 10, character: 5 },
        },
        newText: "\n",
      },
    ]);
    assert.deepEqual(specs, [
      { from: 3, to: 3, insert: "!" },
      { from: 7, to: 7, insert: "\n" },
    ]);
  });

  it("rejects overlapping edits to protect buffer integrity", () => {
    const doc = "abcdef";
    const specs = lspEditsToChangeSpecs(doc, [
      {
        range: {
          start: { line: 0, character: 1 },
          end: { line: 0, character: 4 },
        },
        newText: "X",
      },
      {
        range: {
          start: { line: 0, character: 3 },
          end: { line: 0, character: 5 },
        },
        newText: "Y",
      },
    ]);
    assert.deepEqual(specs, []);
  });

  it("rejects inverted ranges where end precedes start", () => {
    const doc = "abcdef";
    const specs = lspEditsToChangeSpecs(doc, [
      {
        range: {
          start: { line: 0, character: 4 },
          end: { line: 0, character: 2 },
        },
        newText: "X",
      },
    ]);
    assert.deepEqual(specs, []);
  });
});

describe("normalizeWorkspaceEdit", () => {
  const ROOT_URI = "file:///workspace/proj";

  it("normalizes edit.changes and drops out-of-root URIs", () => {
    const edit = {
      changes: {
        "file:///workspace/proj/src/a.ts": [
          { range: { start: { line: 0, character: 0 }, end: { line: 0, character: 3 } }, newText: "bar" },
        ],
        "file:///workspace/other/escape.ts": [
          { range: { start: { line: 0, character: 0 }, end: { line: 0, character: 3 } }, newText: "bar" },
        ],
        "file:///workspace/proj/../outside.ts": [
          { range: { start: { line: 0, character: 0 }, end: { line: 0, character: 3 } }, newText: "bar" },
        ],
      },
    };
    const res = normalizeWorkspaceEdit(edit, ROOT_URI);
    assert.equal(res.skippedOutOfRoot, 2);
    assert.equal(res.skippedResourceOps, 0);
    assert.deepEqual([...res.fileEdits.keys()], ["src/a.ts"]);
    assert.equal(res.fileEdits.get("src/a.ts")?.length, 1);
  });

  it("normalizes documentChanges, merges duplicate files, and counts resource ops", () => {
    const edit = {
      documentChanges: [
        { kind: "create", uri: "file:///workspace/proj/new.ts" },
        {
          textDocument: { uri: "file:///workspace/proj/pkg/foo%20bar.go", version: 1 },
          edits: [
            { range: { start: { line: 1, character: 0 }, end: { line: 1, character: 2 } }, newText: "x" },
          ],
        },
        {
          textDocument: { uri: "file:///workspace/proj/pkg/foo%20bar.go", version: 1 },
          edits: [
            { range: { start: { line: 3, character: 0 }, end: { line: 3, character: 2 } }, newText: "y" },
          ],
        },
        {
          textDocument: { uri: "file:///etc/passwd", version: 1 },
          edits: [
            { range: { start: { line: 0, character: 0 }, end: { line: 0, character: 1 } }, newText: "z" },
          ],
        },
        { kind: "delete", uri: "file:///workspace/proj/old.ts" },
      ],
    };
    const res = normalizeWorkspaceEdit(edit, ROOT_URI);
    assert.equal(res.skippedResourceOps, 2);
    assert.equal(res.skippedOutOfRoot, 1);
    assert.deepEqual([...res.fileEdits.keys()], ["pkg/foo bar.go"]);
    assert.equal(res.fileEdits.get("pkg/foo bar.go")?.length, 2);
  });

  it("prefers documentChanges over changes when both are present", () => {
    const edit = {
      changes: {
        "file:///workspace/proj/from-changes.ts": [
          { range: { start: { line: 0, character: 0 }, end: { line: 0, character: 1 } }, newText: "a" },
        ],
      },
      documentChanges: [
        {
          textDocument: { uri: "file:///workspace/proj/from-doc-changes.ts" },
          edits: [
            { range: { start: { line: 0, character: 0 }, end: { line: 0, character: 1 } }, newText: "b" },
          ],
        },
      ],
    };
    const res = normalizeWorkspaceEdit(edit, ROOT_URI);
    assert.deepEqual([...res.fileEdits.keys()], ["from-doc-changes.ts"]);
  });

  it("handles null or empty workspace edits safely", () => {
    const res = normalizeWorkspaceEdit(null, ROOT_URI);
    assert.equal(res.fileEdits.size, 0);
    assert.equal(res.skippedOutOfRoot, 0);
    assert.equal(res.skippedResourceOps, 0);
  });
});

describe("clampLspPositionToOffset", () => {
  const doc = Text.of(["abc", "defg", "hi"]);

  it("maps valid 0-based positions to exact document offsets", () => {
    assert.equal(clampLspPositionToOffset(doc, { line: 0, character: 0 }), 0);
    assert.equal(clampLspPositionToOffset(doc, { line: 0, character: 2 }), 2);
    assert.equal(clampLspPositionToOffset(doc, { line: 1, character: 1 }), 5);
    assert.equal(clampLspPositionToOffset(doc, { line: 2, character: 2 }), doc.length);
  });

  it("clamps negative and past-EOF lines without throwing RangeError", () => {
    assert.equal(clampLspPositionToOffset(doc, { line: -1, character: 0 }), 0);
    assert.equal(clampLspPositionToOffset(doc, { line: -1, character: 2 }), 2);
    assert.equal(clampLspPositionToOffset(doc, { line: 99999, character: 0 }), doc.line(3).from);
    assert.equal(clampLspPositionToOffset(doc, { line: 99999, character: 99999 }), doc.length);
  });

  it("clamps negative and past-line-end characters without throwing", () => {
    assert.equal(clampLspPositionToOffset(doc, { line: 1, character: -5 }), doc.line(2).from);
    assert.equal(clampLspPositionToOffset(doc, { line: 0, character: 99999 }), 3);
    assert.equal(clampLspPositionToOffset(doc, { line: 1, character: 99999 }), doc.line(2).to);
  });

  it("handles non-finite coordinates safely", () => {
    assert.equal(clampLspPositionToOffset(doc, { line: Number.NaN, character: Number.NaN }), 0);
  });
});
