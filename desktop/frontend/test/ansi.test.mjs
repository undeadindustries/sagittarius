import assert from "node:assert/strict";
import test from "node:test";
import { parseAnsiSegments, renderAnsiInto } from "../src/ansi.ts";

test("parseAnsiSegments handles plain text cleanly", () => {
  assert.deepEqual(parseAnsiSegments("hello\r\nworld"), [
    { text: "hello\nworld", className: "" },
  ]);
  assert.deepEqual(parseAnsiSegments(""), []);
});

test("parseAnsiSegments parses jq-style SGR colors and bold/22 reset sequences", () => {
  // Exact pattern emitted by jq over PTY:
  // \x1b[1m  \x1b[34m"role"\x1b[39m\x1b[1m: \x1b[32;22m"roles/viewer"\x1b[39;1m,\x1b[m
  const sample =
    '\x1b[1m  \x1b[34m"role"\x1b[39m\x1b[1m: \x1b[32;22m"roles/viewer"\x1b[39;1m,\x1b[m';
  const segs = parseAnsiSegments(sample);
  assert.deepEqual(segs, [
    { text: "  ", className: "sag-ansi-bold" },
    { text: '"role"', className: "sag-ansi-bold sag-ansi-fg-4" },
    { text: ": ", className: "sag-ansi-bold" },
    { text: '"roles/viewer"', className: "sag-ansi-fg-2" },
    { text: ",", className: "sag-ansi-bold" },
  ]);
});

test("parseAnsiSegments maps 256-color and RGB SGR sequences cleanly without leaking digits", () => {
  const segs = parseAnsiSegments("\x1b[38;5;196mERR\x1b[48;2;0;120;255m OK \x1b[0mdone");
  assert.equal(segs.map((s) => s.text).join(""), "ERR OK done");
  assert.ok(segs[0].className.includes("sag-ansi-fg-"));
  assert.ok(segs[1].className.includes("sag-ansi-bg-"));
  assert.equal(segs[2].className, "");
});

test("parseAnsiSegments strips OSC titles, cursor movement, and raw control characters", () => {
  const dirty = "\x1b]0;Window Title\x07\x1b[2K\x1b[?25lrunning\x00\x07\x1b[1G";
  assert.deepEqual(parseAnsiSegments(dirty), [{ text: "running", className: "" }]);
});

test("parseAnsiSegments strips full ECMA-48 CSI sequences with private params and intermediate bytes", () => {
  const sample = "\x1b[>4;2m\x1b[=0u\x1b[<u\x1b[2 q\x1b[32mok\x1b[0m\x1b[0 q";
  assert.deepEqual(parseAnsiSegments(sample), [{ text: "ok", className: "sag-ansi-fg-2" }]);
});

test("parseAnsiSegments normalizes CR + CSI + LF without emitting double newlines or losing SGR", () => {
  const sample = "\x1b[31mred\r\x1b[0m\nplain\r\x1b[K\x1b[32m\ngreen";
  assert.deepEqual(parseAnsiSegments(sample), [
    { text: "red", className: "sag-ansi-fg-1" },
    { text: "\nplain", className: "" },
    { text: "\ngreen", className: "sag-ansi-fg-2" },
  ]);
});

test("renderAnsiInto skips DOM replacement when raw text is unchanged", (t) => {
  class MiniNode {
    constructor(tag) {
      this.tagName = tag.toUpperCase();
      this.className = "";
      this.textContent = "";
      this.childNodes = [];
    }
    get firstChild() {
      return this.childNodes[0] ?? null;
    }
    appendChild(child) {
      if (child.isFragment) {
        this.childNodes.push(...child.childNodes);
      } else {
        this.childNodes.push(child);
      }
      return child;
    }
    removeChild(child) {
      const idx = this.childNodes.indexOf(child);
      if (idx >= 0) this.childNodes.splice(idx, 1);
      return child;
    }
    setAttribute() {}
  }

  const prevDoc = globalThis.document;
  let createCount = 0;
  globalThis.document = {
    createElement: (tag) => {
      createCount++;
      return new MiniNode(tag);
    },
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
    createDocumentFragment: () => ({
      isFragment: true,
      childNodes: [],
      appendChild(c) {
        this.childNodes.push(c);
        return c;
      },
    }),
  };
  t.after(() => {
    globalThis.document = prevDoc;
  });

  const target = new MiniNode("pre");
  renderAnsiInto(target, "\x1b[32mhello\x1b[0m");
  assert.equal(createCount, 1);
  const firstSpan = target.childNodes[0];

  // Repeating the same string must keep the exact same span node mounted.
  renderAnsiInto(target, "\x1b[32mhello\x1b[0m");
  assert.equal(createCount, 1);
  assert.equal(target.childNodes[0], firstSpan);

  // Changing the text re-renders cleanly.
  renderAnsiInto(target, "\x1b[31mbye\x1b[0m");
  assert.equal(createCount, 2);
  assert.notEqual(target.childNodes[0], firstSpan);
  assert.equal(target.childNodes[0].textContent, "bye");
});
