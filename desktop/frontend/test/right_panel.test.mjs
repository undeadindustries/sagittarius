import assert from "node:assert/strict";
import test from "node:test";
import {
  CHANGES_TAB_ID,
  FILES_TAB_ID,
  TERMINAL_TAB_ID,
  fileTabId,
} from "../src/panel_tabs.ts";

class FakeClassList {
  constructor() {
    this.set = new Set();
  }
  add(...names) {
    for (const n of names) {
      if (n) this.set.add(n);
    }
  }
  remove(...names) {
    for (const n of names) {
      this.set.delete(n);
    }
  }
  toggle(name, force) {
    if (force === undefined) {
      if (this.set.has(name)) {
        this.set.delete(name);
        return false;
      }
      this.set.add(name);
      return true;
    }
    if (force) {
      this.set.add(name);
      return true;
    }
    this.set.delete(name);
    return false;
  }
  contains(name) {
    return this.set.has(name);
  }
  setFromString(raw) {
    this.set.clear();
    for (const part of String(raw || "").split(/\s+/)) {
      if (part) this.set.add(part);
    }
  }
  toString() {
    return [...this.set].join(" ");
  }
}

class FakeNode {
  constructor(nodeType) {
    this.nodeType = nodeType;
    this.parentNode = null;
    this.childNodes = [];
  }
  get firstChild() {
    return this.childNodes[0] ?? null;
  }
  get nextSibling() {
    if (!this.parentNode) return null;
    const idx = this.parentNode.childNodes.indexOf(this);
    return idx >= 0 ? (this.parentNode.childNodes[idx + 1] ?? null) : null;
  }
  appendChild(child) {
    if (child.parentNode) {
      child.parentNode.removeChild(child);
    }
    child.parentNode = this;
    this.childNodes.push(child);
    return child;
  }
  append(...nodes) {
    for (const n of nodes) {
      if (typeof n === "string") {
        this.appendChild(new FakeText(n));
      } else {
        this.appendChild(n);
      }
    }
  }
  insertBefore(child, ref) {
    if (child.parentNode) {
      child.parentNode.removeChild(child);
    }
    child.parentNode = this;
    if (!ref) {
      this.childNodes.push(child);
      return child;
    }
    const idx = this.childNodes.indexOf(ref);
    if (idx < 0) {
      this.childNodes.push(child);
    } else {
      this.childNodes.splice(idx, 0, child);
    }
    return child;
  }
  removeChild(child) {
    const idx = this.childNodes.indexOf(child);
    if (idx >= 0) {
      if (globalThis.document?.activeElement && child.contains(globalThis.document.activeElement)) {
        globalThis.document.activeElement = globalThis.document.body ?? null;
      }
      this.childNodes.splice(idx, 1);
      child.parentNode = null;
    }
    return child;
  }
  replaceChild(next, prev) {
    const idx = this.childNodes.indexOf(prev);
    if (idx >= 0) {
      if (next.parentNode) next.parentNode.removeChild(next);
      prev.parentNode = null;
      next.parentNode = this;
      this.childNodes[idx] = next;
    }
    return prev;
  }
  remove() {
    if (this.parentNode) {
      this.parentNode.removeChild(this);
    }
  }
  contains(target) {
    if (target === this) return true;
    for (const c of this.childNodes) {
      if (c.contains(target)) return true;
    }
    return false;
  }
}

class FakeText extends FakeNode {
  constructor(text) {
    super(3);
    this.textContent = text;
  }
}

class FakeElement extends FakeNode {
  constructor(tagName) {
    super(1);
    this.tagName = String(tagName).toUpperCase();
    this.id = "";
    this.title = "";
    this.disabled = false;
    this.draggable = false;
    this.dataset = {};
    this.attributes = new Map();
    this.classList = new FakeClassList();
    this.listeners = new Map();
    this.scrollIntoViewCalls = [];
    this.clientWidth = 1440;
    this.clientHeight = 900;
    this.style = {
      props: new Map(),
      setProperty(k, v) {
        this.props.set(k, v);
      },
    };
  }
  get className() {
    return this.classList.toString();
  }
  set className(val) {
    this.classList.setFromString(val);
  }
  get hidden() {
    return this.attributes.has("hidden");
  }
  set hidden(val) {
    if (val) {
      this.attributes.set("hidden", "");
    } else {
      this.attributes.delete("hidden");
    }
  }
  get textContent() {
    return this.childNodes.map((c) => c.textContent ?? "").join("");
  }
  set textContent(val) {
    this.childNodes = [];
    if (val !== "" && val !== null && val !== undefined) {
      this.appendChild(new FakeText(String(val)));
    }
  }
  get children() {
    return this.childNodes.filter((c) => c instanceof FakeElement);
  }
  get firstElementChild() {
    return this.children[0] ?? null;
  }
  setAttribute(name, value) {
    const str = String(value);
    if (name === "id") this.id = str;
    this.attributes.set(name, str);
  }
  getAttribute(name) {
    return this.attributes.get(name) ?? null;
  }
  addEventListener(type, fn) {
    const arr = this.listeners.get(type) ?? [];
    arr.push(fn);
    this.listeners.set(type, arr);
  }
  focus() {
    globalThis.document.activeElement = this;
  }
  scrollIntoView(opts) {
    this.scrollIntoViewCalls.push(opts);
  }
  dispatch(type, ev = {}) {
    for (const fn of [...(this.listeners.get(type) ?? [])]) {
      fn(ev);
    }
  }
  getBoundingClientRect() {
    return { width: this.clientWidth, height: this.clientHeight, left: 0, top: 0 };
  }
  querySelectorAll(selector) {
    const out = [];
    const visit = (node) => {
      for (const child of node.childNodes) {
        if (!(child instanceof FakeElement)) continue;
        if (matchesSimpleSelector(child, selector)) {
          out.push(child);
        }
        visit(child);
      }
    };
    visit(this);
    return out;
  }
  querySelector(selector) {
    return this.querySelectorAll(selector)[0] ?? null;
  }
}

function matchesSimpleSelector(el, selector) {
  if (selector.startsWith(".")) {
    return el.classList.contains(selector.slice(1));
  }
  const attrMatch = selector.match(/^\[([^=\]]+)="([^"]*)"\]$/);
  if (attrMatch) {
    return el.getAttribute(attrMatch[1]) === attrMatch[2];
  }
  return el.tagName === selector.toUpperCase();
}

function installFakeDom() {
  const prev = {
    window: globalThis.window,
    document: globalThis.document,
    Node: globalThis.Node,
    Element: globalThis.Element,
    HTMLElement: globalThis.HTMLElement,
    CSS: globalThis.CSS,
  };
  globalThis.Node = FakeNode;
  globalThis.Element = FakeElement;
  globalThis.HTMLElement = FakeElement;
  globalThis.CSS = { escape: (s) => String(s) };
  globalThis.document = {
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createElementNS: (_ns, tag) => new FakeElement(tag),
    createTextNode: (text) => new FakeText(text),
  };
  globalThis.window = {
    innerWidth: 1440,
    innerHeight: 900,
    addEventListener: () => {},
  };
  return () => {
    for (const [k, v] of Object.entries(prev)) {
      if (v === undefined) {
        delete globalThis[k];
      } else {
        globalThis[k] = v;
      }
    }
  };
}

function makeStubController(id, title) {
  let rendered = 0;
  let disposed = 0;
  return {
    id,
    title,
    get rendered() {
      return rendered;
    },
    get disposed() {
      return disposed;
    },
    render(container) {
      rendered++;
      container.appendChild(document.createElement("div"));
    },
    dispose() {
      disposed++;
    },
  };
}

test("RightPanel opens ONLY Terminal from collapsed rail (even with stale treeHidden=false) and collapses when closed", async () => {
  const restore = installFakeDom();
  try {
    const { RightPanel } = await import("../src/right_panel.ts");
    const shell = document.createElement("div");
    const nav = document.createElement("nav");
    nav.clientWidth = 296;
    shell.appendChild(nav);

    const panel = new RightPanel(shell, { isMac: true });
    const termCtrl = makeStubController(TERMINAL_TAB_ID, "Terminal");
    const changesCtrl = makeStubController(CHANGES_TAB_ID, "Changes");
    panel.setTerminalController(termCtrl);
    panel.setChangesController(changesCtrl);

    // Simulate legacy persisted ui-state.json where collapsed=true, treeHidden=false, activeTab="files".
    panel.applyPersistedSlice({ collapsed: true, treeHidden: false });
    panel.replaceWorkspaceFileTabs([], FILES_TAB_ID);
    assert.equal(panel.isCollapsed(), true);

    // Clicking the Terminal rail button opens ONLY Terminal and hides the File Explorer tree column.
    panel.openSurfaceTab(TERMINAL_TAB_ID);
    assert.equal(panel.isCollapsed(), false);
    assert.equal(panel.getActiveTabId(), TERMINAL_TAB_ID);
    const tabBtns = panel.getElement().querySelectorAll(".sag-rpanel-tab-btn");
    assert.deepEqual(
      tabBtns.map((b) => b.getAttribute("data-tab-id")),
      [TERMINAL_TAB_ID],
    );
    assert.equal(panel.getTreeSlot().hidden, true, "file tree column must stay hidden when expanding into Terminal");
    assert.equal(panel.getPersistedSlice().treeHidden, true);

    // Closing the Terminal tab collapses the right panel cleanly back to the rail.
    const closed = await panel.requestCloseTab(TERMINAL_TAB_ID);
    assert.equal(closed, true);
    assert.equal(panel.isCollapsed(), true);
    assert.equal(panel.getElement().hidden, true);
    assert.equal(panel.getActiveTabOrNull(), null);
  } finally {
    restore();
  }
});

test("RightPanel Files tab renders a close button, closes cleanly, hides companion tree, and reopens cleanly", async () => {
  const restore = installFakeDom();
  try {
    const { RightPanel } = await import("../src/right_panel.ts");
    const shell = document.createElement("div");
    const nav = document.createElement("nav");
    nav.clientWidth = 296;
    shell.appendChild(nav);

    const panel = new RightPanel(shell, { isMac: true });

    // Opening Files shows the Files tab with a visible × close button and shows the file tree.
    panel.openSurfaceTab(FILES_TAB_ID);
    assert.equal(panel.isCollapsed(), false);
    assert.equal(panel.getActiveTabId(), FILES_TAB_ID);
    assert.equal(panel.getTreeSlot().hidden, false);
    const filesCloseBtns = panel.getElement().querySelectorAll(".sag-rpanel-tab-close");
    assert.equal(filesCloseBtns.length, 1, "Files tab must render an × close button");
    assert.equal(filesCloseBtns[0]?.getAttribute("aria-label"), "Close Files");

    // Closing the sole Files tab collapses the panel back to the rail.
    assert.equal(await panel.requestCloseTab(FILES_TAB_ID), true);
    assert.equal(panel.isCollapsed(), true);
    assert.equal(panel.getActiveTabOrNull(), null);

    // Reopening Files works cleanly, and opening a file from Files keeps the tree visible until Files is closed.
    panel.openSurfaceTab(FILES_TAB_ID);
    assert.equal(panel.isCollapsed(), false);
    assert.equal(panel.getTreeSlot().hidden, false);

    const fileCtrl = makeStubController(fileTabId("src/app.ts"), "app.ts");
    panel.openBodyTab(
      {
        id: fileTabId("src/app.ts"),
        kind: "file",
        title: "app.ts",
        path: "src/app.ts",
        preview: false,
        closable: true,
      },
      fileCtrl,
      false,
    );
    assert.equal(panel.getTreeSlot().hidden, false, "file opened from visible tree keeps companion tree open");

    // Closing the Files tab while app.ts remains open hides the companion file tree column.
    assert.equal(await panel.requestCloseTab(FILES_TAB_ID), true);
    assert.equal(panel.isCollapsed(), false);
    assert.equal(panel.getActiveTabId(), fileTabId("src/app.ts"));
    assert.equal(panel.getTreeSlot().hidden, true, "closing Files tab hides companion tree sidebar");

    // Closing the final app.ts tab collapses the panel back to the rail.
    assert.equal(await panel.requestCloseTab(fileTabId("src/app.ts")), true);
    assert.equal(panel.isCollapsed(), true);

    // Manually expanding an empty panel (Expand Right Panel button) opens Files instead of a blank panel.
    panel.setCollapsed(false);
    assert.equal(panel.isCollapsed(), false);
    assert.equal(panel.getActiveTabId(), FILES_TAB_ID);
    assert.equal(panel.getTreeSlot().hidden, false);
  } finally {
    restore();
  }
});

test("RightPanel reconciles tabs, close buttons, and breadcrumbs in place across dirty/blur updates", async () => {
  const restore = installFakeDom();
  try {
    const { RightPanel } = await import("../src/right_panel.ts");
    const shell = document.createElement("div");
    const nav = document.createElement("nav");
    nav.clientWidth = 296;
    shell.appendChild(nav);

    const panel = new RightPanel(shell, { isMac: true });

    const tabAId = fileTabId("src/pkg/a.ts");
    const tabBId = fileTabId("src/pkg/b.ts");
    panel.openBodyTab(
      {
        id: tabAId,
        kind: "file",
        title: "a.ts",
        path: "src/pkg/a.ts",
        preview: false,
        closable: true,
        dirty: true,
      },
      makeStubController(tabAId, "a.ts"),
      false,
    );
    panel.openBodyTab(
      {
        id: tabBId,
        kind: "file",
        title: "b.ts",
        path: "src/pkg/b.ts",
        preview: true,
        closable: true,
        dirty: false,
      },
      makeStubController(tabBId, "b.ts"),
      false,
    );

    const root = panel.getElement();
    const tabABtnBefore = root.querySelector(`[data-tab-id="${tabAId}"]`);
    const tabBBtnBefore = root.querySelector(`[data-tab-id="${tabBId}"]`);
    const closeBtnsBefore = root.querySelectorAll(".sag-rpanel-tab-close");
    const crumbsBefore = root.querySelectorAll(".sag-breadcrumb-btn");
    assert.ok(tabABtnBefore && tabBBtnBefore);
    assert.equal(closeBtnsBefore.length, 2);
    assert.ok(crumbsBefore.length >= 2);

    // Simulate blur-triggered autosave clearing dirty state on tab A and pinning tab B.
    panel.setTabDirty(tabAId, false);
    panel.pinTab(tabBId);

    const tabABtnAfter = root.querySelector(`[data-tab-id="${tabAId}"]`);
    const tabBBtnAfter = root.querySelector(`[data-tab-id="${tabBId}"]`);
    const closeBtnsAfter = root.querySelectorAll(".sag-rpanel-tab-close");
    const crumbsAfter = root.querySelectorAll(".sag-breadcrumb-btn");

    assert.equal(tabABtnAfter, tabABtnBefore, "tab A button must stay mounted in place");
    assert.equal(tabBBtnAfter, tabBBtnBefore, "tab B button must stay mounted in place");
    assert.equal(closeBtnsAfter[0], closeBtnsBefore[0], "tab A close button must not detach");
    assert.equal(closeBtnsAfter[1], closeBtnsBefore[1], "tab B close button must not detach");
    assert.equal(crumbsAfter[0], crumbsBefore[0], "breadcrumb buttons must not detach on unchanged path");
    assert.equal(crumbsAfter[1], crumbsBefore[1], "folder breadcrumb button must stay mounted");
    assert.equal(root.querySelectorAll(".sag-rpanel-dirty-dot").length, 0);
  } finally {
    restore();
  }
});

test("RightPanel requestCloseTab preserves tab-strip focus, restores body focus, and does not steal external focus", async () => {
  const restore = installFakeDom();
  try {
    const { RightPanel } = await import("../src/right_panel.ts");
    const shell = document.createElement("div");
    const nav = document.createElement("nav");
    nav.clientWidth = 296;
    shell.appendChild(nav);

    const panel = new RightPanel(shell, { isMac: true });
    let changesFocused = 0;
    let changesRoot = null;
    const changesCtrl = {
      id: CHANGES_TAB_ID,
      title: "Changes",
      render(container) {
        changesRoot = document.createElement("div");
        changesRoot.setAttribute("tabindex", "-1");
        container.appendChild(changesRoot);
      },
      focus() {
        changesFocused++;
        changesRoot?.focus();
      },
      dispose() {},
    };
    panel.setChangesController(changesCtrl);

    const tabAId = fileTabId("src/a.ts");
    const tabBId = fileTabId("src/b.ts");
    let tabAInner = null;
    const tabACtrl = {
      id: tabAId,
      title: "a.ts",
      render(container) {
        tabAInner = document.createElement("textarea");
        container.appendChild(tabAInner);
      },
      dispose() {},
    };
    let tabBInner = null;
    const tabBCtrl = {
      id: tabBId,
      title: "b.ts",
      render(container) {
        tabBInner = document.createElement("textarea");
        container.appendChild(tabBInner);
      },
      dispose() {},
    };

    panel.openSurfaceTab(CHANGES_TAB_ID);
    panel.openBodyTab(
      { id: tabAId, kind: "file", title: "a.ts", path: "src/a.ts", closable: true },
      tabACtrl,
      false,
    );
    panel.openBodyTab(
      { id: tabBId, kind: "file", title: "b.ts", path: "src/b.ts", closable: true },
      tabBCtrl,
      false,
    );

    const root = panel.getElement();

    // 1. Focus inside tabListEl (closing active tab B via tab-strip button or Delete) moves focus to new active tab A button.
    const tabBBtn = root.querySelector(`[data-tab-id="${tabBId}"]`);
    assert.ok(tabBBtn);
    tabBBtn.focus();
    assert.equal(await panel.requestCloseTab(tabBId), true);
    const tabABtn = root.querySelector(`[data-tab-id="${tabAId}"]`);
    assert.equal(document.activeElement, tabABtn, "closing from tabListEl must focus newly active tab button");

    // 2. Focus inside tab A body (outside tabListEl) closes tab A and restores focus to remaining ChangesTab via focusGroupById.
    assert.ok(tabAInner);
    tabAInner.focus();
    assert.equal(await panel.requestCloseTab(tabAId), true);
    assert.equal(changesFocused, 1, "focusGroupById must delegate to ChangesTab.focus()");
    assert.equal(document.activeElement, changesRoot, "focus must land inside remaining ChangesTab");

    // 3. Reopen tab A, put focus OUTSIDE panelEl (e.g. composer), close tab A: must NOT steal external focus.
    panel.openBodyTab(
      { id: tabAId, kind: "file", title: "a.ts", path: "src/a.ts", closable: true },
      makeStubController(tabAId, "a.ts"),
      false,
    );
    const externalInput = document.createElement("textarea");
    shell.appendChild(externalInput);
    externalInput.focus();
    assert.equal(await panel.requestCloseTab(tabAId), true);
    assert.equal(document.activeElement, externalInput, "closing a tab must not steal focus from outside panel");
  } finally {
    restore();
  }
});

test("RightPanel scrolls active tab into view on activation and keyboard navigation", async () => {
  const restore = installFakeDom();
  try {
    const { RightPanel } = await import("../src/right_panel.ts");
    const shell = document.createElement("div");
    const nav = document.createElement("nav");
    nav.clientWidth = 296;
    shell.appendChild(nav);

    const panel = new RightPanel(shell, { isMac: true });
    const tabAId = fileTabId("src/a.ts");
    const tabBId = fileTabId("src/b.ts");
    panel.openBodyTab(
      { id: tabAId, kind: "file", title: "a.ts", path: "src/a.ts", closable: true },
      makeStubController(tabAId, "a.ts"),
      false,
    );
    panel.openBodyTab(
      { id: tabBId, kind: "file", title: "b.ts", path: "src/b.ts", closable: true },
      makeStubController(tabBId, "b.ts"),
      false,
    );

    const root = panel.getElement();
    const tabABtn = root.querySelector(`[data-tab-id="${tabAId}"]`);
    const tabBBtn = root.querySelector(`[data-tab-id="${tabBId}"]`);
    assert.ok(tabABtn && tabBBtn);

    assert.deepEqual(tabABtn.scrollIntoViewCalls.at(-1), { block: "nearest", inline: "nearest" });
    assert.deepEqual(tabBBtn.scrollIntoViewCalls.at(-1), { block: "nearest", inline: "nearest" });

    // Background dirty update on unchanged active tab must not re-scroll the tab strip.
    const countBeforeDirty = tabBBtn.scrollIntoViewCalls.length;
    panel.setTabDirty(tabBId, true);
    assert.equal(tabBBtn.scrollIntoViewCalls.length, countBeforeDirty);

    // Keyboard ArrowRight wraps from tab B to tab A, focusing and scrolling tab A into view.
    const tabListEl = root.querySelector(".sag-rpanel-tabs");
    assert.ok(tabListEl);
    tabABtn.scrollIntoViewCalls.length = 0;
    let prevented = false;
    tabListEl.dispatch("keydown", {
      key: "ArrowRight",
      preventDefault() {
        prevented = true;
      },
    });
    assert.equal(prevented, true);
    assert.equal(document.activeElement, tabABtn);
    assert.ok(tabABtn.scrollIntoViewCalls.length >= 1);
    assert.deepEqual(tabABtn.scrollIntoViewCalls.at(-1), { block: "nearest", inline: "nearest" });
  } finally {
    restore();
  }
});
