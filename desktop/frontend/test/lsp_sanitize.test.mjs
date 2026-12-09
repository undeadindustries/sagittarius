// Tests for the language-server documentation sanitizer (src/lsp/sanitize.ts).
//
// Node has no DOMParser, so these tests drive the sanitizer core
// (sanitizeTree) with a small HTML tree builder defined below. It is not a
// full HTML5 parser; the security property under test does not depend on
// parser fidelity: whatever tree the parser produces, the sanitizer must emit
// only allowlisted tags and attributes with every text node escaped, so
// re-parsing the output yields exactly the same output (no mutation XSS).
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  escapeHtmlAttr,
  escapeHtmlText,
  safeLinkHref,
  sanitizeLspHtml,
  sanitizeTree,
} from "../src/lsp/sanitize.ts";

// ---- Minimal HTML tree builder (test only) ----

const VOID = new Set([
  "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta",
  "source", "track", "wbr",
]);
const RAW_TEXT = new Set([
  "script", "style", "textarea", "title", "xmp", "iframe", "noembed", "noframes",
  "noscript", "plaintext",
]);
const NAMED_ENTITIES = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: "\u00a0" };

function decodeEntities(s) {
  return s.replace(/&(#x[0-9a-f]+|#[0-9]+|[a-z]+);?/gi, (whole, body) => {
    if (body[0] === "#") {
      const code = body[1] === "x" || body[1] === "X" ? parseInt(body.slice(2), 16) : parseInt(body.slice(1), 10);
      return Number.isFinite(code) && code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : whole;
    }
    return NAMED_ENTITIES[body.toLowerCase()] ?? whole;
  });
}

function textNode(value) {
  return { nodeType: 3, nodeName: "#text", nodeValue: value, childNodes: [] };
}

function elementNode(name, attrs) {
  return {
    nodeType: 1,
    nodeName: name.toUpperCase(),
    nodeValue: null,
    childNodes: [],
    attrs,
    getAttribute(n) {
      const hit = attrs.find(([k]) => k === n.toLowerCase());
      return hit ? hit[1] : null;
    },
  };
}

/** Parses attributes from the inside of a start tag; returns [attrs, selfClosing]. */
function parseAttrs(src) {
  const attrs = [];
  const re = /([^\s"'>\/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
  let m;
  while ((m = re.exec(src)) !== null) {
    const name = m[1].toLowerCase();
    const value = decodeEntities(m[2] ?? m[3] ?? m[4] ?? "");
    // Like the DOM, the first occurrence of a duplicated attribute wins.
    if (!attrs.some(([k]) => k === name)) attrs.push([name, value]);
  }
  return attrs;
}

/** Builds a document-fragment-like root node from an HTML string. */
function parseHtml(html) {
  const root = elementNode("body", []);
  const stack = [root];
  const top = () => stack[stack.length - 1];
  let i = 0;
  let text = "";
  const flushText = () => {
    if (text) top().childNodes.push(textNode(decodeEntities(text)));
    text = "";
  };
  while (i < html.length) {
    const ch = html[i];
    if (ch !== "<") {
      text += ch;
      i++;
      continue;
    }
    if (html.startsWith("<!--", i)) {
      flushText();
      const end = html.indexOf("-->", i + 4);
      top().childNodes.push({ nodeType: 8, nodeName: "#comment", nodeValue: html.slice(i + 4, end < 0 ? html.length : end), childNodes: [] });
      i = end < 0 ? html.length : end + 3;
      continue;
    }
    if (html[i + 1] === "!" || html[i + 1] === "?") {
      flushText();
      const end = html.indexOf(">", i);
      top().childNodes.push({ nodeType: 8, nodeName: "#comment", nodeValue: "", childNodes: [] });
      i = end < 0 ? html.length : end + 1;
      continue;
    }
    const endTag = /^<\/([a-zA-Z][^\s\/>]*)[^>]*>?/.exec(html.slice(i));
    if (endTag) {
      flushText();
      const name = endTag[1].toLowerCase();
      for (let s = stack.length - 1; s > 0; s--) {
        if (stack[s].nodeName.toLowerCase() === name) {
          stack.length = s;
          break;
        }
      }
      i += endTag[0].length;
      continue;
    }
    const startTag = /^<([a-zA-Z][^\s\/>]*)((?:[^>"']|"[^"]*"|'[^']*')*)>/.exec(html.slice(i));
    if (!startTag) {
      text += ch;
      i++;
      continue;
    }
    flushText();
    const name = startTag[1].toLowerCase();
    const el = elementNode(name, parseAttrs(startTag[2]));
    top().childNodes.push(el);
    i += startTag[0].length;
    if (RAW_TEXT.has(name)) {
      const close = html.toLowerCase().indexOf(`</${name}`, i);
      const stop = close < 0 ? html.length : close;
      if (stop > i) el.childNodes.push(textNode(html.slice(i, stop)));
      i = stop;
      if (close >= 0) {
        const gt = html.indexOf(">", close);
        i = gt < 0 ? html.length : gt + 1;
      }
      continue;
    }
    if (!VOID.has(name) && !startTag[2].trimEnd().endsWith("/")) stack.push(el);
  }
  flushText();
  return root;
}

function sanitize(html) {
  return sanitizeTree(parseHtml(html));
}

// What the output may contain, restated independently of the implementation.
const ALLOWED_TAGS = new Set([
  "p", "pre", "code", "span", "em", "strong", "b", "i", "a", "ul", "ol", "li",
  "h1", "h2", "h3", "h4", "h5", "h6", "hr", "br", "blockquote",
  "table", "thead", "tbody", "tr", "th", "td", "del",
]);
const ALLOWED_ATTRS = {
  span: new Set(["class"]),
  code: new Set(["class"]),
  a: new Set(["href", "target", "rel"]),
};

/** Walks the re-parsed output and fails on anything outside the allowlist. */
function assertOnlyAllowlisted(out) {
  const walk = (node) => {
    for (const child of node.childNodes) {
      assert.notEqual(child.nodeType, 8, `comment survived in ${JSON.stringify(out)}`);
      if (child.nodeType !== 1) continue;
      const tag = child.nodeName.toLowerCase();
      assert.ok(ALLOWED_TAGS.has(tag), `tag <${tag}> survived in ${JSON.stringify(out)}`);
      for (const [attr, value] of child.attrs) {
        assert.ok(ALLOWED_ATTRS[tag]?.has(attr), `attribute ${attr} on <${tag}> survived in ${JSON.stringify(out)}`);
        if (attr === "href") assert.ok(value.startsWith("https://"), `unsafe href ${value}`);
      }
      walk(child);
    }
  };
  walk(parseHtml(out));
}

/** Core security property: allowlisted output that is stable under re-parsing. */
function assertSafe(input) {
  const out = sanitize(input);
  assertOnlyAllowlisted(out);
  assert.equal(sanitize(out), out, `not idempotent for ${JSON.stringify(input)}`);
  return out;
}

// ---- Tests ----

describe("lsp sanitize: dangerous elements", () => {
  const dropped = [
    ["script", "<p>hi<script>alert(1)</script></p>", "<p>hi</p>"],
    ["uppercase script", "<SCRIPT>alert(1)</SCRIPT>ok", "ok"],
    ["mixed-case script", "<ScRiPt>alert(1)</sCrIpT>ok", "ok"],
    ["style element", "<style>body{display:none}</style><p>a</p>", "<p>a</p>"],
    ["img", "<img src=x onerror=alert(1)>after", "after"],
    ["form", '<form action="https://evil.example"><input name=a><button>go</button></form>tail', "tail"],
    ["iframe", '<iframe src="https://evil.example"></iframe>ok', "ok"],
    ["svg", '<svg><script>alert(1)</script><a href="https://x.example">y</a></svg>z', "z"],
    ["math", "<math><mtext><img src=x onerror=1></mtext></math>z", "z"],
    ["template", "<template><img src=x onerror=1></template>ok", "ok"],
    ["object and embed", '<object data="x"></object><embed src="x">ok', "ok"],
    ["meta refresh", '<meta http-equiv="refresh" content="0;url=https://evil.example">ok', "ok"],
    ["link stylesheet", '<link rel="stylesheet" href="https://evil.example/x.css">ok', "ok"],
    ["base", '<base href="https://evil.example/">ok', "ok"],
    ["textarea", "<textarea><img src=x onerror=1></textarea>ok", "ok"],
  ];
  for (const [name, input, want] of dropped) {
    it(`drops ${name} with its content`, () => {
      assert.equal(assertSafe(input), want);
    });
  }

  it("unwraps unknown containers to their text", () => {
    assert.equal(assertSafe("<div><custom-el>text</custom-el><section>more</section></div>"), "textmore");
  });

  it("drops comments, including markup hidden inside them", () => {
    assert.equal(assertSafe("<p>a<!-- <img src=x onerror=1> -->b</p>"), "<p>ab</p>");
    assert.equal(assertSafe("<p>a<!DOCTYPE html><?xml x?>b</p>"), "<p>ab</p>");
  });
});

describe("lsp sanitize: attributes", () => {
  it("strips event handlers", () => {
    assert.equal(assertSafe('<p onclick="x()" onmouseover=y>t</p>'), "<p>t</p>");
    assert.equal(assertSafe('<b onfocus="x" autofocus tabindex=0>t</b>'), "<b>t</b>");
  });

  it("strips style attributes everywhere", () => {
    assert.equal(assertSafe('<p style="position:fixed;inset:0">t</p>'), "<p>t</p>");
    assert.equal(assertSafe('<span style="background:url(https://x.example)">t</span>'), "<span>t</span>");
  });

  it("keeps only highlighter class tokens, and only on span and code", () => {
    assert.equal(
      assertSafe('<span class="ͼ1a tok-keyword position-fixed modal">k</span>'),
      '<span class="ͼ1a tok-keyword">k</span>',
    );
    assert.equal(assertSafe('<code class="language-go">x</code>'), '<code class="language-go">x</code>');
    assert.equal(assertSafe('<p class="tok-keyword">a</p>'), "<p>a</p>");
    assert.equal(assertSafe('<span class="btn btn-danger">a</span>'), "<span>a</span>");
  });

  it("drops id, name, and data attributes that could clobber globals", () => {
    assert.equal(assertSafe('<code id="config" name="x" data-x="1">c</code>'), "<code>c</code>");
  });
});

describe("lsp sanitize: links", () => {
  it("keeps https links and forces a new browsing context without opener", () => {
    assert.equal(
      assertSafe('<a href="https://pkg.go.dev/fmt" title="t" onclick="z" target="_self">fmt</a>'),
      '<a href="https://pkg.go.dev/fmt" target="_blank" rel="noopener noreferrer">fmt</a>',
    );
  });

  const unsafe = [
    ["javascript:", '<a href="javascript:alert(1)">x</a>'],
    ["mixed-case javascript:", '<a href="JaVaScRiPt:alert(1)">x</a>'],
    ["leading-space javascript:", '<a href=" javascript:alert(1)">x</a>'],
    ["entity-split javascript:", '<a href="java&#x09;script:alert(1)">x</a>'],
    ["data:", '<a href="data:text/html,<script>alert(1)</script>">x</a>'],
    ["vbscript:", '<a href="vbscript:msgbox(1)">x</a>'],
    ["http:", '<a href="http://example.com">x</a>'],
    ["file:", '<a href="file:///etc/passwd">x</a>'],
    ["relative", '<a href="/settings">x</a>'],
    ["protocol-relative", '<a href="//evil.example">x</a>'],
    ["missing href", "<a>x</a>"],
  ];
  for (const [name, input] of unsafe) {
    it(`unwraps a ${name} link to text`, () => {
      assert.equal(assertSafe(input), "x");
    });
  }

  it("escapes quotes and brackets inside a kept href", () => {
    const out = assertSafe(`<a href='https://x.example/?q="><script>alert(1)</script>'>q</a>`);
    assert.ok(!out.includes("<script"), out);
    assert.match(out, /^<a href="https:\/\/x\.example\/\?q=[^"]*" target="_blank" rel="noopener noreferrer">q<\/a>$/);
  });
});

describe("lsp sanitize: mutation XSS round trips", () => {
  const payloads = [
    "<svg><style><img src=x onerror=alert(1)></style></svg>",
    '<noscript><p title="</noscript><img src=x onerror=alert(1)>">',
    "<math><mi><mglyph><style><img src=x onerror=alert(1)></style></mglyph></mi></math>",
    '<a href="https://ok.example"><a href="javascript:alert(1)">nested</a></a>',
    "<p>&lt;img src=x onerror=alert(1)&gt;</p>",
    "<xmp><img src=x onerror=1></xmp>",
    "<table><td><img src=x onerror=1></td></table>",
    "<form><math><mtext></form><form><mglyph><style></math><img src onerror=alert(1)>",
    "<<script>script>alert(1)<</script>/script>",
    "<p>a</p\n><img src=x onerror=1>",
    '<span class="ͼ1&quot; onclick=&quot;x">t</span>',
    "<p>\u0000<script>alert(1)</script></p>",
  ];
  for (const payload of payloads) {
    it(`neutralizes ${JSON.stringify(payload).slice(0, 60)}`, () => {
      const out = assertSafe(payload);
      assert.ok(!/<(img|script|style|svg|math|form|iframe)/i.test(out), out);
    });
  }

  it("keeps escaped markup as visible text, never as tags", () => {
    assert.equal(
      assertSafe("<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>"),
      "<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>",
    );
  });
});

describe("lsp sanitize: structure", () => {
  it("passes typical rendered hover markdown through unchanged", () => {
    const hover =
      '<pre><code class="language-go">func Println(a ...any) (n int, err error)</code></pre>' +
      '<p>Println formats using the <em>default</em> formats. See <a href="https://pkg.go.dev/fmt" target="_blank" rel="noopener noreferrer">fmt</a>.</p>' +
      "<ul><li>one</li><li><strong>two</strong></li></ul><hr><blockquote>q</blockquote>" +
      "<table><thead><tr><th>h</th></tr></thead><tbody><tr><td><del>d</del></td></tr></tbody></table>";
    assert.equal(assertSafe(hover), hover);
  });

  it("normalizes void elements", () => {
    assert.equal(assertSafe("<p>a<br>b<hr/></p>"), "<p>a<br>b<hr></p>");
  });

  it("escapes text content", () => {
    assert.equal(assertSafe("a < b && c > d"), "a &lt; b &amp;&amp; c &gt; d");
  });

  it("bounds nesting depth", () => {
    const depth = 100;
    const out = sanitize(`${"<span>".repeat(depth)}deep${"</span>".repeat(depth)}`);
    assert.ok(!out.includes("deep"));
    assert.equal(out.split("<span>").length - 1, 48);
    assertOnlyAllowlisted(out);
  });
});

describe("lsp sanitize: helpers", () => {
  it("safeLinkHref accepts only absolute https URLs", () => {
    assert.equal(safeLinkHref("https://example.com/a b"), "https://example.com/a%20b");
    assert.equal(safeLinkHref("  https://example.com  "), "https://example.com/");
    assert.equal(safeLinkHref("http://example.com"), null);
    assert.equal(safeLinkHref("javascript:alert(1)"), null);
    assert.equal(safeLinkHref("relative/path"), null);
    assert.equal(safeLinkHref(""), null);
    assert.equal(safeLinkHref(null), null);
    assert.equal(safeLinkHref(undefined), null);
  });

  it("escapeHtmlText and escapeHtmlAttr", () => {
    assert.equal(escapeHtmlText(`<a href="x">&'`), `&lt;a href="x"&gt;&amp;'`);
    assert.equal(escapeHtmlAttr(`<a href="x">&'`), "&lt;a href=&quot;x&quot;&gt;&amp;&#39;");
  });

  it("sanitizeLspHtml falls back to escaped text when DOMParser is missing", () => {
    assert.equal(typeof globalThis.DOMParser, "undefined");
    assert.equal(sanitizeLspHtml("<img src=x onerror=alert(1)>"), "&lt;img src=x onerror=alert(1)&gt;");
  });

  it("sanitizeLspHtml uses DOMParser when present and escapes on parser failure", () => {
    const saved = globalThis.DOMParser;
    try {
      globalThis.DOMParser = class {
        parseFromString(html) {
          return { body: parseHtml(html) };
        }
      };
      assert.equal(sanitizeLspHtml("<p>a<script>x</script></p>"), "<p>a</p>");
      globalThis.DOMParser = class {
        parseFromString() {
          throw new Error("boom");
        }
      };
      assert.equal(sanitizeLspHtml("<b>x</b>"), "&lt;b&gt;x&lt;/b&gt;");
    } finally {
      if (saved === undefined) delete globalThis.DOMParser;
      else globalThis.DOMParser = saved;
    }
  });
});
