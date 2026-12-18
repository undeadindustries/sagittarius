import assert from "node:assert/strict";
import test from "node:test";
import { closeRowMenu, openRowMenu } from "../src/rowmenu.ts";

class FakeElement {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.className = "";
    this.textContent = "";
    this.disabled = false;
    this.style = {};
    this.attrs = {};
    this.children = [];
    this.parent = null;
    this.listeners = new Map();
    this.offsetWidth = 140;
    this.offsetHeight = 60;
    this.focused = false;
  }
  get childNodes() {
    return this.children;
  }
  get firstChild() {
    return this.children[0] ?? null;
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
  }
  getAttribute(k) {
    return this.attrs[k] ?? null;
  }
  appendChild(child) {
    child.parent = this;
    this.children.push(child);
    return child;
  }
  removeChild(child) {
    const idx = this.children.indexOf(child);
    if (idx >= 0) {
      this.children.splice(idx, 1);
      child.parent = null;
    }
    return child;
  }
  remove() {
    if (this.parent) {
      this.parent.removeChild(this);
    }
  }
  contains(node) {
    let cur = node;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parent ?? null;
    }
    return false;
  }
  addEventListener(type, fn) {
    const list = this.listeners.get(type) ?? [];
    list.push(fn);
    this.listeners.set(type, list);
  }
  removeEventListener(type, fn) {
    const list = this.listeners.get(type) ?? [];
    this.listeners.set(
      type,
      list.filter((item) => item !== fn),
    );
  }
  dispatch(type, ev = {}) {
    for (const fn of [...(this.listeners.get(type) ?? [])]) {
      fn(ev);
    }
  }
  getBoundingClientRect() {
    return { left: 100, right: 124, top: 40, bottom: 64, width: 24, height: 24 };
  }
  focus() {
    this.focused = true;
  }
}

function installFakeDom(t) {
  const prevDoc = globalThis.document;
  const prevWin = globalThis.window;
  const docListeners = new Map();
  const winListeners = new Map();
  const body = new FakeElement("body");
  globalThis.document = {
    body,
    documentElement: body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt, parent: null }),
    addEventListener: (type, fn) => {
      const list = docListeners.get(type) ?? [];
      list.push(fn);
      docListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = docListeners.get(type) ?? [];
      docListeners.set(
        type,
        list.filter((item) => item !== fn),
      );
    },
    dispatch: (type, ev) => {
      for (const fn of [...(docListeners.get(type) ?? [])]) {
        fn(ev);
      }
    },
  };
  globalThis.window = {
    innerWidth: 1000,
    innerHeight: 800,
    addEventListener: (type, fn) => {
      const list = winListeners.get(type) ?? [];
      list.push(fn);
      winListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = winListeners.get(type) ?? [];
      winListeners.set(
        type,
        list.filter((item) => item !== fn),
      );
    },
  };
  t.after(() => {
    closeRowMenu();
    globalThis.document = prevDoc;
    globalThis.window = prevWin;
  });
  return { body, doc: globalThis.document };
}

test("openRowMenu toggles closed when re-clicking the same anchor or its SVG child", (t) => {
  const { body, doc } = installFakeDom(t);
  const anchor = new FakeElement("button");
  const svgIcon = new FakeElement("svg");
  const svgPath = new FakeElement("path");
  svgIcon.appendChild(svgPath);
  anchor.appendChild(svgIcon);

  const items = [{ label: "Rename...", onSelect: () => {} }];

  // First click opens the menu.
  openRowMenu(anchor, items);
  assert.equal(body.children.length, 1);
  assert.equal(anchor.getAttribute("aria-expanded"), "true");

  // Mousedown on an SVG child inside the anchor must NOT close the menu early.
  doc.dispatch("mousedown", { target: svgPath });
  assert.equal(body.children.length, 1, "mousedown on anchor child should keep menu open until click toggles");

  // Subsequent click on the same anchor toggles the menu closed instead of reopening.
  openRowMenu(anchor, items);
  assert.equal(body.children.length, 0);
  assert.equal(anchor.getAttribute("aria-expanded"), "false");

  // Next click opens it again cleanly.
  openRowMenu(anchor, items);
  assert.equal(body.children.length, 1);
});

test("openRowMenu switches cleanly to another anchor and repositions on right-click pos", (t) => {
  const { body } = installFakeDom(t);
  const anchorA = new FakeElement("button");
  const anchorB = new FakeElement("button");
  const items = [{ label: "Action", onSelect: () => {} }];

  openRowMenu(anchorA, items);
  assert.equal(body.children.length, 1);
  assert.equal(anchorA.getAttribute("aria-expanded"), "true");

  // Clicking a different anchor closes A and opens B.
  openRowMenu(anchorB, items);
  assert.equal(body.children.length, 1);
  assert.equal(anchorA.getAttribute("aria-expanded"), "false");
  assert.equal(anchorB.getAttribute("aria-expanded"), "true");

  // Right-click (explicit pos) on the same anchor repositions instead of toggling closed.
  openRowMenu(anchorB, items, { x: 250, y: 300 });
  assert.equal(body.children.length, 1);
  assert.equal(body.children[0].style.left, "250px");
  assert.equal(body.children[0].style.top, "300px");
});

test("openRowMenu closes a right-click point-positioned menu when clicking inside anchor, but not inside menu", (t) => {
  const { body, doc } = installFakeDom(t);
  const anchor = new FakeElement("div");
  const childInsideAnchor = new FakeElement("span");
  anchor.appendChild(childInsideAnchor);
  const items = [{ label: "Copy Path", onSelect: () => {} }];

  openRowMenu(anchor, items, { x: 200, y: 150 });
  assert.equal(body.children.length, 1);

  // Mousedown inside the menu itself must keep it open so click can activate the item.
  const menuEl = body.children[0];
  const menuItemBtn = menuEl.children[0];
  doc.dispatch("mousedown", { target: menuItemBtn });
  assert.equal(body.children.length, 1, "mousedown inside menu item must not dismiss menu");

  // Mousedown on a child inside the anchor must dismiss a right-click menu.
  doc.dispatch("mousedown", { target: childInsideAnchor });
  assert.equal(body.children.length, 0, "mousedown inside anchor must close right-click menu");
  assert.equal(anchor.getAttribute("aria-expanded"), "false");

  // Same for mousedown directly on anchor itself.
  openRowMenu(anchor, items, { x: 200, y: 150 });
  assert.equal(body.children.length, 1);
  doc.dispatch("mousedown", { target: anchor });
  assert.equal(body.children.length, 0, "mousedown directly on anchor must close right-click menu");
});
