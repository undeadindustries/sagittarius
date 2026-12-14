import assert from "node:assert/strict";
import test from "node:test";
import { parseAnsiSegments } from "../src/ansi.ts";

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
