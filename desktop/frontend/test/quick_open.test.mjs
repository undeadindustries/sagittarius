import assert from "node:assert/strict";
import test from "node:test";
import { QuickOpenController } from "../src/quick_open.ts";

class FakeClassList {
  constructor() {
    this.set = new Set();
  }
  toggle(n, f) {
    const next = f === undefined ? !this.set.has(n) : Boolean(f);
    if (next) this.set.add(n);
    else this.set.delete(n);
    return next;
  }
  contains(n) {
    return this.set.has(n);
  }
  setFromString(raw) {
    this.set.clear();
    for (const p of String(raw || "").split(/\s+/)) if (p) this.set.add(p);
  }
  toString() {
    return [...this.set].join(" ");
  }
}

class FakeNode {
  constructor() {
    this.parentNode = null;
    this.childNodes = [];
  }
  get firstChild() {
    return this.childNodes[0] ?? null;
  }
  appendChild(c) {
    if (c.parentNode) c.parentNode.removeChild(c);
    c.parentNode = this;
    this.childNodes.push(c);
    return c;
  }
  removeChild(c) {
    const i = this.childNodes.indexOf(c);
    if (i >= 0) {
      this.childNodes.splice(i, 1);
      c.parentNode = null;
    }
    return c;
  }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
}

class FakeText extends FakeNode {
  constructor(text) {
    super();
    this.textContent = text;
  }
}

class FakeElement extends FakeNode {
  constructor(tag) {
    super();
    this.tagName = String(tag).toUpperCase();
    this.id = "";
    this.value = "";
    this.open = false;
    this.focusCount = 0;
    this.attributes = new Map();
    this.classList = new FakeClassList();
    this.listeners = new Map();
    this.style = {};
  }
  get className() {
    return this.classList.toString();
  }
  set className(v) {
    this.classList.setFromString(v);
  }
  get textContent() {
    return this.childNodes.map((c) => c.textContent ?? "").join("");
  }
  set textContent(v) {
    this.childNodes = [];
    if (v !== "" && v !== null && v !== undefined) this.appendChild(new FakeText(String(v)));
  }
  get children() {
    return this.childNodes.filter((c) => c instanceof FakeElement);
  }
  setAttribute(k, v) {
    if (k === "id") this.id = String(v);
    this.attributes.set(k, String(v));
  }
  removeAttribute(k) {
    this.attributes.delete(k);
  }
  addEventListener(type, fn) {
    const arr = this.listeners.get(type) ?? [];
    arr.push(fn);
    this.listeners.set(type, arr);
  }
  dispatch(type, ev = {}) {
    let prevented = false;
    const event = {
      target: this,
      preventDefault() {
        prevented = true;
      },
      stopPropagation() {},
      ...ev,
    };
    for (const fn of [...(this.listeners.get(type) ?? [])]) {
      fn(event);
    }
    return { prevented };
  }
  showModal() {
    this.open = true;
  }
  close() {
    if (!this.open) return;
    this.open = false;
    this.dispatch("close");
  }
  focus() {
    this.focusCount++;
    globalThis.document.activeElement = this;
  }
  select() {}
  scrollIntoView() {}
  querySelectorAll(sel) {
    const out = [];
    const visit = (n) => {
      for (const c of n.childNodes) {
        if (!(c instanceof FakeElement)) continue;
        const match = sel.startsWith(".")
          ? c.classList.contains(sel.slice(1))
          : sel.startsWith("#")
            ? c.id === sel.slice(1)
            : c.tagName === sel.toUpperCase();
        if (match) out.push(c);
        visit(c);
      }
    };
    visit(this);
    return out;
  }
  querySelector(sel) {
    return this.querySelectorAll(sel)[0] ?? null;
  }
}

function installFakeDom() {
  const prev = {
    document: globalThis.document,
    Node: globalThis.Node,
    HTMLElement: globalThis.HTMLElement,
  };
  const body = new FakeElement("body");
  globalThis.Node = FakeNode;
  globalThis.HTMLElement = FakeElement;
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createElementNS: (_ns, tag) => new FakeElement(tag),
    createTextNode: (t) => new FakeText(t),
  };
  return {
    body,
    restore() {
      for (const [k, v] of Object.entries(prev)) {
        if (v === undefined) delete globalThis[k];
        else globalThis[k] = v;
      }
    },
  };
}

test("QuickOpenController skips restoring previous focus on accept, restores on Escape, and prevents blur on row mousedown", async () => {
  const dom = installFakeDom();
  try {
    const opened = [];
    const prevEl = document.createElement("textarea");
    const editorEl = document.createElement("div");

    const ctrl = new QuickOpenController({
      fsClient: {
        getRef: () => ({ hostId: "", root: "/repo" }),
        epoch: () => 1,
        index: async () => ({ paths: ["src/a.ts", "src/b.ts"], truncated: false }),
      },
      isMac: true,
      getWorkspaceLabel: () => "repo",
      getRecents: () => [],
      onOpenFile: (relPath, pin) => {
        opened.push({ relPath, pin });
        if (pin) editorEl.focus();
      },
      onRevealInTree: () => {},
      onToast: () => {},
    });

    // 1. Accepting a file does NOT restore focus to prevEl.
    prevEl.focus();
    const prevCountBeforeAccept = prevEl.focusCount;
    await ctrl.open();
    const rows = dom.body.querySelectorAll(".sag-quick-open-row");
    assert.equal(rows.length, 2);

    // Row mousedown calls preventDefault so Alt+Click preview keeps input focused.
    const md = rows[0].dispatch("mousedown");
    assert.equal(md.prevented, true, "mousedown on result row must call preventDefault()");

    // Alt+Click previews without closing.
    rows[0].dispatch("click", { altKey: true });
    assert.equal(ctrl.isOpen(), true);
    assert.deepEqual(opened, [{ relPath: "src/a.ts", pin: false }]);

    // Normal click accepts, closes, and does not steal focus back to prevEl.
    rows[1].dispatch("click", { altKey: false });
    assert.equal(ctrl.isOpen(), false);
    assert.equal(prevEl.focusCount, prevCountBeforeAccept, "accept must not refocus previouslyFocused");
    assert.equal(document.activeElement, editorEl);

    // 2. Cancelling with Escape DOES restore focus to prevEl.
    prevEl.focus();
    const prevCountBeforeEsc = prevEl.focusCount;
    await ctrl.open();
    const input = dom.body.querySelector("#sag-quick-open-input");
    assert.ok(input);

    // IME composition Enter/Escape must not accept or dismiss Quick Open.
    const imeEnter = input.dispatch("keydown", { key: "Enter", isComposing: true, keyCode: 13 });
    assert.equal(imeEnter.prevented, false);
    assert.equal(ctrl.isOpen(), true);
    assert.equal(opened.length, 2);

    const imeEsc = input.dispatch("keydown", { key: "Escape", isComposing: false, keyCode: 229 });
    assert.equal(imeEsc.prevented, false);
    assert.equal(ctrl.isOpen(), true);

    input.dispatch("keydown", { key: "Escape" });
    assert.equal(ctrl.isOpen(), false);
    assert.equal(prevEl.focusCount, prevCountBeforeEsc + 1, "Escape must restore focus to previouslyFocused");
  } finally {
    dom.restore();
  }
});
