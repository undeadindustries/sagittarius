import assert from "node:assert/strict";
import test from "node:test";
import { parseMarkdownBlocks } from "../src/markdown.ts";
import {
  MAX_COMMENTS,
  MAX_QUOTE_RUNES,
  anchorsFor,
  reanchor,
  selectionQuote,
  toPayload,
} from "../src/plan_comments.ts";

test("anchorsFor gives headings, paragraphs, code, tables, and every individual list item its own anchor", () => {
  const md = [
    "# Main Plan",
    "",
    "Intro paragraph.",
    "",
    "## Proposed Changes",
    "",
    "### Daemon",
    "",
    "- First bullet",
    "- Second bullet",
    "- Third bullet",
    "",
    "---",
    "",
    "```go",
    "fmt.Println(1)",
    "```",
  ].join("\n");

  const blocks = parseMarkdownBlocks(md);
  const anchors = anchorsFor(blocks);

  // hr is skipped; list produces 3 individual list-item anchors.
  assert.equal(anchors.length, 8);
  assert.equal(anchors[0]?.headingTrail, "Main Plan");
  assert.equal(anchors[1]?.headingTrail, "Main Plan");
  assert.equal(anchors[3]?.headingTrail, "Main Plan › Proposed Changes › Daemon");
  assert.equal(anchors[4]?.listItemIndex, 0);
  assert.equal(anchors[4]?.fullText, "First bullet");
  assert.equal(anchors[5]?.listItemIndex, 1);
  assert.equal(anchors[5]?.fullText, "Second bullet");
  assert.equal(anchors[6]?.listItemIndex, 2);
  assert.equal(anchors[6]?.headingTrail, "Main Plan › Proposed Changes › Daemon");
  assert.equal(anchors[7]?.fullText, "fmt.Println(1)");
});

test("selectionQuote prefers non-empty selection and enforces MAX_QUOTE_RUNES", () => {
  assert.equal(selectionQuote("Full paragraph text here", "paragraph text"), "paragraph text");
  assert.equal(selectionQuote("Full paragraph text here", "   "), "Full paragraph text here");
  const long = "é".repeat(MAX_QUOTE_RUNES + 50);
  assert.equal(Array.from(selectionQuote("x", long)).length, MAX_QUOTE_RUNES);
});

test("reanchor handles moved, edited (substring match), and deleted blocks", () => {
  const v1 = anchorsFor(
    parseMarkdownBlocks("# Title\n\nAlpha block.\n\nBeta block.\n\nGamma block."),
  );
  const drafts = [
    {
      id: "d1",
      anchor: {
        blockKey: v1[1].blockKey,
        ordinal: v1[1].ordinal,
        headingTrail: v1[1].headingTrail,
        quote: "Alpha block.",
      },
      body: "Comment on moved Alpha",
      outdated: false,
    },
    {
      id: "d2",
      anchor: {
        blockKey: v1[2].blockKey,
        ordinal: v1[2].ordinal,
        headingTrail: v1[2].headingTrail,
        quote: "Beta block",
      },
      body: "Comment on edited Beta",
      outdated: false,
    },
    {
      id: "d3",
      anchor: {
        blockKey: v1[3].blockKey,
        ordinal: v1[3].ordinal,
        headingTrail: v1[3].headingTrail,
        quote: "Gamma block.",
      },
      body: "Comment on deleted Gamma",
      outdated: false,
    },
  ];

  // v2 moves Alpha down, edits Beta while keeping the quote substring, and removes Gamma.
  const v2 = anchorsFor(
    parseMarkdownBlocks("# Title\n\nNew intro.\n\nExpanded Beta block details.\n\nAlpha block."),
  );
  const next = reanchor(drafts, v2);

  assert.equal(next[0]?.outdated, false);
  assert.equal(next[0]?.anchor.ordinal, v2[3].ordinal);

  assert.equal(next[1]?.outdated, false);
  assert.equal(next[1]?.anchor.ordinal, v2[2].ordinal);
  assert.equal(next[1]?.anchor.quote, "Beta block");

  assert.equal(next[2]?.outdated, true);
});

test("toPayload sorts by document ordinal with outdated last and enforces MAX_COMMENTS", () => {
  const drafts = [
    {
      id: "out",
      anchor: { blockKey: "k0", ordinal: 0, headingTrail: "Old", quote: "q0" },
      body: "Outdated note",
      outdated: true,
    },
    {
      id: "late",
      anchor: { blockKey: "k5", ordinal: 5, headingTrail: "Later", quote: "q5" },
      body: "Second in doc",
      outdated: false,
    },
    {
      id: "early",
      anchor: { blockKey: "k1", ordinal: 1, headingTrail: "Earlier", quote: "q1" },
      body: "First in doc",
      outdated: false,
    },
    {
      id: "empty",
      anchor: { blockKey: "k2", ordinal: 2, headingTrail: "Empty", quote: "q2" },
      body: "   ",
      outdated: false,
    },
  ];

  const payload = toPayload(drafts);
  assert.deepEqual(
    payload.map((p) => p.body),
    ["First in doc", "Second in doc", "Outdated note"],
  );
  assert.equal(payload[2]?.outdated, true);

  const many = Array.from({ length: MAX_COMMENTS + 10 }, (_, i) => ({
    id: `m-${i}`,
    anchor: { blockKey: `k${i}`, ordinal: i, headingTrail: "Sec", quote: "q" },
    body: `Note ${i}`,
    outdated: false,
  }));
  assert.equal(toPayload(many).length, MAX_COMMENTS);
});
