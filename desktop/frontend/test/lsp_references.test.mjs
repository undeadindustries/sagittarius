// Unit tests for pure LSP references grouping and line preview extraction
// (src/lsp/references.ts).
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { extractLinePreview, groupReferencesByFile } from "../src/lsp/references.ts";

describe("groupReferencesByFile", () => {
  const ROOT_URI = "file:///workspace/app";

  it("confines URIs to root, deduplicates identical positions, and sorts deterministically", () => {
    const groups = groupReferencesByFile(
      [
        {
          uri: "file:///workspace/app/src/z.ts",
          range: { start: { line: 10, character: 4 }, end: { line: 10, character: 9 } },
        },
        {
          uri: "file:///workspace/app/src/a.ts",
          range: { start: { line: 5, character: 8 }, end: { line: 5, character: 12 } },
        },
        // Duplicate of (src/a.ts, 5, 8)
        {
          uri: "file:///workspace/app/src/a.ts",
          range: { start: { line: 5, character: 8 }, end: { line: 5, character: 12 } },
        },
        {
          uri: "file:///workspace/app/src/a.ts",
          range: { start: { line: 2, character: 1 }, end: { line: 2, character: 5 } },
        },
        {
          uri: "file:///workspace/app/src/a.ts",
          range: { start: { line: 5, character: 2 }, end: { line: 5, character: 6 } },
        },
        // Outside root: must be dropped
        {
          uri: "file:///usr/local/go/src/fmt/print.go",
          range: { start: { line: 1, character: 0 }, end: { line: 1, character: 5 } },
        },
      ],
      ROOT_URI,
    );

    assert.equal(groups.length, 2);
    assert.equal(groups[0]?.relPath, "src/a.ts");
    assert.deepEqual(
      groups[0]?.items.map((i) => [i.range.start.line, i.range.start.character]),
      [
        [2, 1],
        [5, 2],
        [5, 8],
      ],
    );
    assert.equal(groups[1]?.relPath, "src/z.ts");
    assert.equal(groups[1]?.items.length, 1);
  });

  it("returns empty list when all references are outside workspace root", () => {
    const groups = groupReferencesByFile(
      [
        {
          uri: "file:///outside/foo.ts",
          range: { start: { line: 0, character: 0 }, end: { line: 0, character: 3 } },
        },
      ],
      ROOT_URI,
    );
    assert.deepEqual(groups, []);
  });
});

describe("extractLinePreview", () => {
  it("extracts trimmed lines across LF and CRLF line endings", () => {
    const text = "  const alpha = 1;\r\n\tfunction beta() {\n  return alpha;\n";
    assert.equal(extractLinePreview(text, 0), "const alpha = 1;");
    assert.equal(extractLinePreview(text, 1), "function beta() {");
    assert.equal(extractLinePreview(text, 2), "return alpha;");
  });

  it("returns empty string for negative or out-of-range line numbers", () => {
    const text = "one\ntwo";
    assert.equal(extractLinePreview(text, -1), "");
    assert.equal(extractLinePreview(text, 2), "");
    assert.equal(extractLinePreview(text, 99), "");
  });

  it("truncates long lines with an ellipsis", () => {
    const text = "   " + "x".repeat(40) + "   ";
    const preview = extractLinePreview(text, 0, 10);
    assert.equal(preview.length, 10);
    assert.equal(preview, "xxxxxxxxx…");
  });
});
