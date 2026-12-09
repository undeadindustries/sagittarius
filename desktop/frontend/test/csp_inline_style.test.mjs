// Guards the desktop CSP contract: desktop/assets.go serves style-src 'self'
// plus a per-process nonce and no 'unsafe-inline', so inline style attributes
// (dom.ts el() attrs: { style }, setAttribute("style"), or style="..." markup)
// are silently dropped by WebKit. Layout must come from styles.css classes.
// CSSOM writes (el.style.display = ...) are not governed by style-src and stay allowed.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import test from "node:test";

const SRC_DIR = new URL("../src/", import.meta.url);

/** Inline-style patterns WebKit blocks under the desktop CSP. */
const INLINE_STYLE_PATTERNS = [
  { name: "attrs { style: ... }", re: /attrs\s*:\s*\{[^}]*?["']?\bstyle["']?\s*:/s },
  { name: "setAttribute(\"style\")", re: /setAttribute\(\s*["'`]style["'`]/ },
  { name: "style=\"...\" markup", re: /\bstyle\s*=\s*\\?["'`]/ },
];

/** Utility classes that replaced the former inline style attributes. */
const REQUIRED_UTILITY_CLASSES = [
  ".sag-scroll-75vh",
  ".sag-scroll-14rem",
  ".sag-scroll-12rem",
  ".sag-scroll-10rem",
  ".sag-maxw-7_5rem",
];

/** Every .ts/.html under src/, including subdirectories such as src/lsp/. */
function sourceFiles() {
  return readdirSync(SRC_DIR, { recursive: true })
    .map((name) => String(name).split("\\").join("/"))
    .filter((name) => name.endsWith(".ts") || name.endsWith(".html"));
}

/**
 * Blanks block comments, full-line // comments, and HTML comments so prose
 * that documents the CSP (e.g. terminal_xterm.ts's shim notes) is not flagged.
 * Newlines are kept so reported line numbers stay accurate.
 */
function stripComments(text) {
  const blank = (m) => m.replace(/[^\n]/g, " ");
  return text
    .replace(/\/\*[\s\S]*?\*\//g, blank)
    .replace(/<!--[\s\S]*?-->/g, blank)
    .replace(/^\s*\/\/.*$/gm, blank);
}

test("frontend sources set no inline style attributes blocked by the CSP", () => {
  const files = sourceFiles();
  assert.ok(files.length > 0, "expected frontend sources under src/");
  assert.ok(
    files.some((name) => name.startsWith("lsp/")),
    "expected the scan to cover src/lsp/",
  );
  const violations = [];
  for (const name of files) {
    const text = stripComments(readFileSync(new URL(name, SRC_DIR), "utf8"));
    for (const { name: pattern, re } of INLINE_STYLE_PATTERNS) {
      const match = re.exec(text);
      if (match) {
        const line = text.slice(0, match.index).split("\n").length;
        violations.push(`${name}:${line} ${pattern}`);
      }
    }
  }
  assert.deepEqual(violations, []);
});

test("styles.css defines the utility classes that replaced inline styles", () => {
  const css = readFileSync(new URL("styles.css", SRC_DIR), "utf8");
  for (const cls of REQUIRED_UTILITY_CLASSES) {
    assert.ok(css.includes(`${cls} {`), `missing ${cls} in styles.css`);
  }
});
