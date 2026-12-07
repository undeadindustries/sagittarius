import assert from "node:assert/strict";
import test from "node:test";
import {
  applyDirSuggestion,
  expandLeadingTilde,
  filterDirSuggestions,
  splitPathForCompletion,
} from "../src/path_autocomplete.ts";

const dir = (name, isDir = true) => ({ name, path: `/x/${name}`, isDir });

test("splitPathForCompletion handles absolute, tilde, and uncompletable paths", () => {
  assert.deepEqual(splitPathForCompletion("/Users/rob/sr"), { dir: "/Users/rob/", prefix: "sr" });
  assert.deepEqual(splitPathForCompletion("/"), { dir: "/", prefix: "" });
  assert.deepEqual(splitPathForCompletion("~"), { dir: "~/", prefix: "" });
  assert.deepEqual(splitPathForCompletion("~/src/sa"), { dir: "~/src/", prefix: "sa" });
  assert.equal(splitPathForCompletion("relative/pa"), null);
  assert.equal(splitPathForCompletion("plain"), null);
  assert.equal(splitPathForCompletion(""), null);
});

test("splitPathForCompletion treats backslash as a separator only on Windows", () => {
  assert.deepEqual(splitPathForCompletion("C:\\Users\\ro", true), {
    dir: "C:\\Users\\",
    prefix: "ro",
  });
  assert.equal(splitPathForCompletion("C:\\Users\\ro", false), null);
  assert.deepEqual(splitPathForCompletion("/a\\b", false), { dir: "/", prefix: "a\\b" });
});

test("filterDirSuggestions ranks prefix matches first and hides files and dot-folders", () => {
  const entries = [
    dir(".git"),
    dir("Alpha"),
    dir("mysrc"),
    dir("src"),
    dir("srv"),
    dir("source.txt", false),
  ];
  const names = (xs) => xs.map((e) => e.name);
  assert.deepEqual(names(filterDirSuggestions(entries, "sr")), ["src", "srv", "mysrc"]);
  assert.deepEqual(names(filterDirSuggestions(entries, "")), ["Alpha", "mysrc", "src", "srv"]);
  assert.deepEqual(names(filterDirSuggestions(entries, ".")), [".git"]);
  assert.deepEqual(names(filterDirSuggestions(entries, "AL")), ["Alpha"]);
  assert.equal(filterDirSuggestions(entries, "", 2).length, 2);
});

test("applyDirSuggestion appends the separator so the next level lists", () => {
  assert.equal(applyDirSuggestion("/Users/rob/", "src"), "/Users/rob/src/");
  assert.equal(applyDirSuggestion("C:\\Users\\", "rob", "\\"), "C:\\Users\\rob\\");
});

test("expandLeadingTilde makes home-relative paths absolute", () => {
  assert.equal(expandLeadingTilde("~", "/home/rob"), "/home/rob");
  assert.equal(expandLeadingTilde("~/src/x", "/home/rob/"), "/home/rob/src/x");
  assert.equal(expandLeadingTilde("/abs", "/home/rob"), "/abs");
  assert.equal(expandLeadingTilde("~other/x", "/home/rob"), "~other/x");
  assert.equal(expandLeadingTilde("~/x", ""), "~/x");
  assert.equal(expandLeadingTilde("~\\x", "C:\\Users\\rob", "\\"), "C:\\Users\\rob\\x");
});

test("attachPathAutocomplete drops stale warm() home after setSource and scopes homeFor", async () => {
  const { attachPathAutocomplete } = await import("../src/path_autocomplete.ts");

  const makeEl = (tag) => ({
    tagName: tag.toUpperCase(),
    className: "",
    id: "",
    hidden: false,
    value: "",
    parentNode: null,
    firstChild: null,
    children: [],
    attrs: new Map(),
    listeners: new Map(),
    setAttribute(k, v) {
      this.attrs.set(k, v);
    },
    removeAttribute(k) {
      this.attrs.delete(k);
    },
    appendChild(child) {
      this.children.push(child);
      child.parentNode = this;
      this.firstChild = this.children[0] ?? null;
      return child;
    },
    removeChild(child) {
      this.children = this.children.filter((c) => c !== child);
      this.firstChild = this.children[0] ?? null;
      return child;
    },
    addEventListener(type, fn) {
      this.listeners.set(type, fn);
    },
  });

  const prevDoc = globalThis.document;
  globalThis.document = { createElement: makeEl, activeElement: null };
  try {
    let resolveHostA;
    const hostAPromise = new Promise((r) => {
      resolveHostA = r;
    });
    const hostA = {
      key: "host-a",
      listDirs: () => hostAPromise,
      separator: "/",
      windows: false,
      debounceMs: 10,
    };
    const hostB = {
      key: "host-b",
      listDirs: () => Promise.resolve({ path: "/home/b", home: "/home/b", entries: [] }),
      separator: "/",
      windows: false,
      debounceMs: 10,
    };

    const inp = makeEl("input");
    inp.value = "/home/a/";
    const ac = attachPathAutocomplete(inp, hostA);

    // Switch to host B before host A's warm() listing settles.
    inp.value = "";
    ac.setSource(hostB);
    resolveHostA({ path: "/home/a", home: "/home/a", entries: [] });
    await hostAPromise;
    await new Promise((r) => setTimeout(r, 0));

    assert.equal(ac.home(), "", "stale warm() result from host A must be discarded");
    assert.equal(ac.homeFor("host-a"), "");
    assert.equal(ac.homeFor("host-b"), "");

    // Now warm host B and confirm homeFor scopes to host-b only.
    inp.value = "/home/b/";
    ac.setSource(hostB);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(ac.home(), "/home/b");
    assert.equal(ac.homeFor("host-b"), "/home/b");
    assert.equal(ac.homeFor("host-a"), "");
  } finally {
    globalThis.document = prevDoc;
  }
});
