import assert from "node:assert/strict";
import test from "node:test";
import {
  classifyMarkdownHref,
  parseInlineTokens,
  parseMarkdownBlocks,
  patchMarkdownInto,
  renderMarkdownBlock,
  renderMarkdownInto,
  renderMathInProse,
} from "../src/markdown.ts";
import { resolveWorkspaceLinkTarget } from "../src/workspace_helpers.ts";

class FakeText {
  constructor(data) {
    this.nodeType = 3;
    this.textContent = String(data);
  }
}

class FakeElement {
  constructor(tag) {
    this.nodeType = 1;
    this.tagName = tag.toUpperCase();
    this.className = "";
    this.id = "";
    this.title = "";
    this.attrs = new Map();
    this.childNodes = [];
    this.listeners = new Map();
  }
  get firstChild() {
    return this.childNodes[0] ?? null;
  }
  get lastChild() {
    return this.childNodes[this.childNodes.length - 1] ?? null;
  }
  get textContent() {
    return this.childNodes.map((c) => c.textContent).join("");
  }
  set textContent(v) {
    this.childNodes = v === "" ? [] : [new FakeText(v)];
  }
  setAttribute(k, v) {
    this.attrs.set(k, String(v));
  }
  getAttribute(k) {
    return this.attrs.get(k) ?? null;
  }
  appendChild(child) {
    this.childNodes.push(child);
    return child;
  }
  removeChild(child) {
    const idx = this.childNodes.indexOf(child);
    if (idx >= 0) this.childNodes.splice(idx, 1);
    return child;
  }
  addEventListener(type, fn) {
    this.listeners.set(type, fn);
  }
}

function installFakeDom(t) {
  const prevDoc = globalThis.document;
  globalThis.document = {
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (text) => new FakeText(text),
  };
  t.after(() => {
    if (prevDoc === undefined) delete globalThis.document;
    else globalThis.document = prevDoc;
  });
}

test("ordered lists with nested bullets, blockquotes, and blank lines stay one <ol> instead of 1. 1. 1.", (t) => {
  installFakeDom(t);
  const md = [
    "1. **Why you are getting the DMARC emails**",
    "   - `_dmarc.example.com` publishes `p=none`",
    "",
    "2. **What else goes to `postmaster@example.com` (Important!)**",
    "   - Searching mail shows 23 messages",
    "   > Quoted note inside item 2",
    "",
    "3. **Attachment Limitation & DNS Findings**",
    "   - Limitation details",
  ].join("\n");

  const blocks = parseMarkdownBlocks(md);
  assert.equal(blocks.length, 1);
  assert.equal(blocks[0]?.kind, "list");
  assert.equal(blocks[0]?.ordered, true);
  assert.equal(blocks[0]?.start, undefined);
  assert.equal(blocks[0]?.items.length, 3);
  assert.equal(blocks[0]?.itemBlocks?.[0]?.[0]?.kind, "list");
  assert.equal(blocks[0]?.itemBlocks?.[1]?.length, 2);
  assert.equal(blocks[0]?.itemBlocks?.[1]?.[0]?.kind, "list");
  assert.equal(blocks[0]?.itemBlocks?.[1]?.[1]?.kind, "blockquote");

  const ol = renderMarkdownBlock(blocks[0], () => {});
  assert.equal(ol.tagName, "OL");
  assert.equal(ol.getAttribute("start"), null);
  assert.equal(ol.childNodes.length, 3);
  // Item 2 has bold with nested inline <code>, a nested <ul>, and a nested <blockquote>.
  const li2 = ol.childNodes[1];
  const strong2 = li2.childNodes[0];
  assert.equal(strong2.tagName, "STRONG");
  assert.ok(strong2.childNodes.some((n) => n.tagName === "CODE" && n.textContent === "postmaster@example.com"));
  assert.ok(li2.childNodes.some((n) => n.tagName === "UL"));
  assert.ok(li2.childNodes.some((n) => n.tagName === "BLOCKQUOTE"));
});

test("interrupted ordered lists preserve their starting number via <ol start=N>", (t) => {
  installFakeDom(t);
  const md = [
    "1. First step",
    "",
    "### Interlude",
    "",
    "2. Second step",
    "3. Third step",
  ].join("\n");

  const blocks = parseMarkdownBlocks(md);
  assert.equal(blocks.length, 3);
  assert.equal(blocks[0]?.kind, "list");
  assert.equal(blocks[1]?.kind, "heading");
  assert.equal(blocks[2]?.kind, "list");
  assert.equal(blocks[2]?.ordered, true);
  assert.equal(blocks[2]?.start, 2);
  assert.deepEqual(blocks[2]?.items, ["Second step", "Third step"]);

  const ol2 = renderMarkdownBlock(blocks[2], () => {});
  assert.equal(ol2.tagName, "OL");
  assert.equal(ol2.getAttribute("start"), "2");
});

test("patchMarkdownInto updates when nested list item content changes during streaming", (t) => {
  installFakeDom(t);
  const container = new FakeElement("div");
  patchMarkdownInto(container, "1. Parent\n   - child v1", () => {});
  assert.equal(container.childNodes.length, 1);
  assert.match(container.textContent, /child v1/);

  patchMarkdownInto(container, "1. Parent\n   - child v2", () => {});
  assert.equal(container.childNodes.length, 1);
  assert.match(container.textContent, /child v2/);
});

test("nested inline formatting parses bold+italic+code, bold+link, and code inside links", (t) => {
  installFakeDom(t);
  const p1 = parseMarkdownBlocks(
    '**"No complaints for 10+ years" is *because* of `p=none`.**',
  )[0];
  const el1 = renderMarkdownBlock(p1, () => {});
  assert.equal(el1.childNodes.length, 1);
  const strong = el1.childNodes[0];
  assert.equal(strong.tagName, "STRONG");
  assert.ok(strong.childNodes.some((n) => n.tagName === "EM" && n.textContent === "because"));
  assert.ok(strong.childNodes.some((n) => n.tagName === "CODE" && n.textContent === "p=none"));

  const p2 = parseMarkdownBlocks(
    "Read **[`markdown.ts`](https://en.wikipedia.org/wiki/DMARC_(email))** now.",
  )[0];
  const el2 = renderMarkdownBlock(p2, () => {});
  const strong2 = el2.childNodes.find((n) => n.tagName === "STRONG");
  assert.ok(strong2);
  const link = strong2.childNodes.find((n) => n.tagName === "A");
  assert.ok(link);
  assert.equal(link.getAttribute("href"), "https://en.wikipedia.org/wiki/DMARC_(email)");
  assert.equal(link.childNodes[0]?.tagName, "CODE");
  assert.equal(link.childNodes[0]?.textContent, "markdown.ts");
});

test("pipe tables respect inline code pipes, escaped pipes, short dashes, and no-blank-line paragraphs", () => {
  const md = [
    "Summary:",
    "| Type | Command | Notes |",
    "| -- | -- | -- |",
    "| `a | b` | `cmd | grep x` | foo \\| bar |",
    "| only-one-cell |",
    "After table",
    "----",
    "* * *",
  ].join("\n");

  const blocks = parseMarkdownBlocks(md);
  assert.equal(blocks[0]?.kind, "paragraph");
  assert.equal(blocks[0]?.text, "Summary:");
  assert.equal(blocks[1]?.kind, "table");
  assert.deepEqual(blocks[1]?.headers, ["Type", "Command", "Notes"]);
  assert.deepEqual(blocks[1]?.rows[0], ["`a | b`", "`cmd | grep x`", "foo | bar"]);
  assert.deepEqual(blocks[1]?.rows[1], ["only-one-cell", "", ""]);
  assert.equal(blocks[2]?.kind, "paragraph");
  assert.equal(blocks[2]?.text, "After table");
  assert.equal(blocks[3]?.kind, "hr");
  assert.equal(blocks[4]?.kind, "hr");
});

test("inline triple-backtick spans at line start do not open unclosed fenced code blocks", () => {
  const md = [
    "```inline code``` is not a fence",
    "",
    "Next paragraph stays a paragraph.",
  ].join("\n");

  const blocks = parseMarkdownBlocks(md);
  assert.equal(blocks.length, 2);
  assert.equal(blocks[0]?.kind, "paragraph");
  assert.equal(blocks[1]?.kind, "paragraph");
  const tokens = parseInlineTokens("Use `` `foo` `` for literal backticks.");
  assert.ok(tokens.some((tok) => tok.kind === "code" && tok.text === "`foo`"));
});

test("blockquotes recursively render nested lists, headings, and paragraphs", (t) => {
  installFakeDom(t);
  const md = [
    "> ### Note",
    ">",
    "> - First item",
    "> - Second item",
  ].join("\n");

  const blocks = parseMarkdownBlocks(md);
  assert.equal(blocks.length, 1);
  assert.equal(blocks[0]?.kind, "blockquote");
  const bq = renderMarkdownBlock(blocks[0], () => {});
  assert.equal(bq.tagName, "BLOCKQUOTE");
  assert.ok(bq.childNodes.some((n) => n.tagName === "H5" && n.textContent === "Note"));
  assert.ok(bq.childNodes.some((n) => n.tagName === "UL" && n.childNodes.length === 2));
});

test("emphasis flanking rules prevent 2 * 3 * 4 false positives and honor backslash escapes", () => {
  assert.deepEqual(parseInlineTokens("2 * 3 * 4"), [{ kind: "text", text: "2 * 3 * 4" }]);
  assert.deepEqual(parseInlineTokens("\\*not italic\\*"), [{ kind: "text", text: "*not italic*" }]);
});

test("renderMathInProse preserves UNC paths, Windows path segments, and balanced-paren link URLs", () => {
  assert.equal(renderMathInProse("\\\\fileserver\\share\\in\\top"), "\\\\fileserver\\share\\in\\top");
  assert.equal(renderMathInProse("C:\\Users\\in\\top\\div"), "C:\\Users\\in\\top\\div");
  assert.equal(
    renderMathInProse("[DMARC](https://en.wikipedia.org/wiki/DMARC_(email)?a=$x)"),
    "[DMARC](https://en.wikipedia.org/wiki/DMARC_(email)?a=$x)",
  );
  // Standalone LaTeX math and glyphs outside paths still render.
  assert.equal(renderMathInProse("A \\rightarrow B and $x^2 + y^2$"), "A → B and x² + y²");
  // Currency, ($) / $/Visit symbols, escaped \$, digit-prefixed \text{h}, and orphan closing $.
  assert.equal(renderMathInProse("\\$98,100 and $8\\text{h}$"), "$98,100 and 8h");
  assert.equal(
    renderMathInProse("Revenue is $98,100 ($\\text{weekdays} \\times 8\\text{h}$)."),
    "Revenue is $98,100 (weekdays × 8h).",
  );
  assert.equal(
    renderMathInProse("Lost Revenue ($) and P&L $/Visit use ($\\text{weekdays} \\times 8\\text{h}$)."),
    "Lost Revenue ($) and P&L $/Visit use (weekdays × 8h).",
  );
  assert.equal(
    renderMathInProse("weekdays times 8\\text{h}$. A therapist who over-billed"),
    "weekdays times 8h. A therapist who over-billed",
  );
});

test("multi-line inline and display math inside paragraphs renders across line breaks", (t) => {
  installFakeDom(t);
  const md = [
    "Schedule Open = $\\text{weekdays}",
    "\\times 8\\text{h}$. Next sentence.",
    "",
    "$$",
    "\\text{Lost Hours} = \\text{weekdays} \\times 8\\text{h}",
    "$$",
  ].join("\n");
  const blocks = parseMarkdownBlocks(md);
  assert.equal(blocks.length, 2);
  const p1 = renderMarkdownBlock(blocks[0], () => {});
  assert.ok(p1.childNodes.some((n) => n.tagName === "BR"));
  assert.equal(p1.textContent, "Schedule Open = weekdays× 8h. Next sentence.");
  const p2 = renderMarkdownBlock(blocks[1], () => {});
  assert.equal(p2.textContent, "Lost Hours = weekdays × 8h");
});

test("blockquotes and tables attach sub-part copy buttons with clean raw payloads and zero text leakage", (t) => {
  installFakeDom(t);
  const copied = [];
  const onCopy = (text) => {
    copied.push(text);
    return true;
  };

  const bqBlock = parseMarkdownBlocks("> Hi team,\n> Please review the PR.")[0];
  const bqEl = renderMarkdownBlock(bqBlock, onCopy);
  const bqBtn = bqEl.childNodes.find((n) => n.tagName === "BUTTON");
  assert.ok(bqBtn, "blockquote should include a sub-copy button");
  assert.equal(bqBtn.getAttribute("aria-label"), "Copy quote");
  assert.equal(bqBtn.textContent, "");
  bqBtn.listeners.get("click")?.({ stopPropagation() {} });
  assert.equal(copied[0], "Hi team,\nPlease review the PR.");

  const tblBlock = parseMarkdownBlocks("| Name | Score |\n| --- | --- |\n| Mario | 100 |")[0];
  const tblEl = renderMarkdownBlock(tblBlock, onCopy);
  const tblBtn = tblEl.childNodes.find((n) => n.tagName === "BUTTON");
  assert.ok(tblBtn, "table should include a sub-copy button");
  assert.equal(tblBtn.getAttribute("aria-label"), "Copy table");
  assert.equal(tblBtn.textContent, "");
  tblBtn.listeners.get("click")?.({ stopPropagation() {} });
  assert.equal(copied[1], "| Name | Score |\n| --- | --- |\n| Mario | 100 |");
});

test("patchMarkdownInto stays coherent with renderMarkdownInto cache updates", (t) => {
  installFakeDom(t);
  const container = new FakeElement("div");
  patchMarkdownInto(container, "Alpha", () => {});
  assert.equal(container.textContent, "Alpha");
  // Same text hits WeakMap fast path without replacing child node.
  const firstChild = container.childNodes[0];
  patchMarkdownInto(container, "Alpha", () => {});
  assert.equal(container.childNodes[0], firstChild);
  // Interleaving renderMarkdownInto must update renderedMarkdownText so patching
  // back to "Alpha" does not leave "Beta" stuck in the DOM.
  renderMarkdownInto(container, "Beta", () => {});
  assert.equal(container.textContent, "Beta");
  patchMarkdownInto(container, "Alpha", () => {});
  assert.equal(container.textContent, "Alpha");
});

test("classifyMarkdownHref accepts workspace paths & file URLs and rejects unsafe schemes or traversal", () => {
  assert.deepEqual(classifyMarkdownHref("https://example.com/docs"), {
    kind: "external",
    href: "https://example.com/docs",
  });
  assert.deepEqual(classifyMarkdownHref("docs/plans/last-war-pursuit-and-modes.md"), {
    kind: "workspace_rel",
    relPath: "docs/plans/last-war-pursuit-and-modes.md",
  });
  assert.deepEqual(classifyMarkdownHref("./internal/daemon/plan.go#L96-L110"), {
    kind: "workspace_rel",
    relPath: "internal/daemon/plan.go",
    line: 96,
  });
  assert.deepEqual(classifyMarkdownHref("main.go:42:8"), {
    kind: "workspace_rel",
    relPath: "main.go",
    line: 42,
  });
  assert.deepEqual(classifyMarkdownHref("file:///workspace/docs/plans/a.md#L12"), {
    kind: "workspace_abs",
    absPath: "/workspace/docs/plans/a.md",
    line: 12,
  });

  // Security rejections: traversal, dangerous schemes, remote file:// host, bare words.
  for (const bad of [
    "../secret.txt",
    "docs/../../etc/passwd",
    "javascript:alert(1)",
    "javascript:123",
    "data:text/html,<script>alert(1)</script>",
    "mailto:user@example.com",
    "custom.scheme:payload",
    "file://evil.example/share/a.md",
    "//evil.example/a.md",
    "#section-anchor",
    "not-a-file",
  ]) {
    assert.equal(classifyMarkdownHref(bad), null, `expected ${bad} to be rejected`);
  }
});

test("workspace file link with inline code label renders clickable anchor containing <code>", (t) => {
  installFakeDom(t);
  const block = parseMarkdownBlocks(
    "Written [`docs/plans/last-war-pursuit-and-modes.md`](docs/plans/last-war-pursuit-and-modes.md#L15) now.",
  )[0];
  assert.ok(block);
  const p = renderMarkdownBlock(block, () => {});
  const anchor = p.childNodes.find((n) => n.tagName === "A");
  assert.ok(anchor, "expected rendered <a> for workspace file link");
  assert.equal(anchor.getAttribute("href"), "#");
  assert.equal(anchor.getAttribute("data-sag-link-kind"), "rel");
  assert.equal(
    anchor.getAttribute("data-sag-file-path"),
    "docs/plans/last-war-pursuit-and-modes.md",
  );
  assert.equal(anchor.getAttribute("data-sag-file-line"), "15");
  assert.equal(anchor.getAttribute("target"), null);
  const code = anchor.childNodes.find((n) => n.tagName === "CODE");
  assert.ok(code, "expected nested <code> inside workspace link");
  assert.equal(code.textContent, "docs/plans/last-war-pursuit-and-modes.md");
  let prevented = false;
  anchor.listeners.get("click")?.({
    preventDefault() {
      prevented = true;
    },
  });
  assert.equal(prevented, true);
});

test("resolveWorkspaceLinkTarget enforces workspace root containment on POSIX and Windows", () => {
  assert.deepEqual(
    resolveWorkspaceLinkTarget({
      kind: "rel",
      path: "./docs/plans/a.md",
      workspaceRoot: "/repo/dungeon-strafe",
    }),
    { ok: true, relPath: "docs/plans/a.md" },
  );
  assert.deepEqual(
    resolveWorkspaceLinkTarget({
      kind: "abs",
      path: "/repo/dungeon-strafe/docs/plans/a.md",
      workspaceRoot: "/repo/dungeon-strafe",
    }),
    { ok: true, relPath: "docs/plans/a.md" },
  );
  assert.deepEqual(
    resolveWorkspaceLinkTarget({
      kind: "abs",
      path: "/repo/other/docs/plans/a.md",
      workspaceRoot: "/repo/dungeon-strafe",
    }),
    { ok: false, reason: "outside_workspace" },
  );
  assert.deepEqual(
    resolveWorkspaceLinkTarget({
      kind: "abs",
      path: "c:/Users/dev/proj/src/app.ts",
      workspaceRoot: "C:\\Users\\dev\\proj",
    }),
    { ok: true, relPath: "src/app.ts" },
  );
  assert.deepEqual(
    resolveWorkspaceLinkTarget({
      kind: "rel",
      path: "../escape.md",
      workspaceRoot: "/repo/dungeon-strafe",
    }),
    { ok: false, reason: "invalid_path" },
  );
});
