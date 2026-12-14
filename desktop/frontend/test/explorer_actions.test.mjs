import assert from "node:assert/strict";
import test from "node:test";
import { ExplorerActionsController } from "../src/explorer_actions.ts";
import { FileTree } from "../src/file_tree.ts";
import { openRecentlyDeletedDialog } from "../src/recently_deleted_dialog.ts";

class FakeClassList {
  constructor() {
    this.set = new Set();
  }
  add(...n) {
    for (const x of n) if (x) this.set.add(x);
  }
  remove(...n) {
    for (const x of n) this.set.delete(x);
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
  get nextSibling() {
    if (!this.parentNode) return null;
    const i = this.parentNode.childNodes.indexOf(this);
    return i >= 0 ? (this.parentNode.childNodes[i + 1] ?? null) : null;
  }
  appendChild(c) {
    if (c.parentNode) c.parentNode.removeChild(c);
    c.parentNode = this;
    this.childNodes.push(c);
    return c;
  }
  append(...nodes) {
    for (const n of nodes) {
      this.appendChild(typeof n === "string" ? new FakeText(n) : n);
    }
  }
  insertBefore(c, ref) {
    if (c.parentNode) c.parentNode.removeChild(c);
    c.parentNode = this;
    const i = ref ? this.childNodes.indexOf(ref) : -1;
    if (i < 0) this.childNodes.push(c);
    else this.childNodes.splice(i, 0, c);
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
  contains(target) {
    if (target === this) return true;
    for (const c of this.childNodes) {
      if (c.contains?.(target)) return true;
    }
    return false;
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
    this.title = "";
    this.disabled = false;
    this.open = false;
    this.scrollTop = 0;
    this.clientHeight = 600;
    this.clientWidth = 300;
    this.attributes = new Map();
    this.classList = new FakeClassList();
    this.listeners = new Map();
    this.style = { paddingLeft: "", height: "" };
    this.dataset = {};
  }
  get className() {
    return this.classList.toString();
  }
  set className(v) {
    this.classList.setFromString(v);
  }
  get hidden() {
    return this.attributes.has("hidden");
  }
  set hidden(v) {
    if (v) this.attributes.set("hidden", "");
    else this.attributes.delete("hidden");
  }
  get textContent() {
    return this.childNodes.map((c) => c.textContent ?? "").join("");
  }
  set textContent(v) {
    this.childNodes = [];
    if (v !== "" && v !== null && v !== undefined) this.appendChild(new FakeText(String(v)));
  }
  get children() {
    const arr = this.childNodes.filter((c) => c instanceof FakeElement);
    arr.item = (i) => arr[i] ?? null;
    return arr;
  }
  get firstElementChild() {
    return this.children[0] ?? null;
  }
  setAttribute(k, v) {
    if (k === "id") this.id = String(v);
    this.attributes.set(k, String(v));
  }
  getAttribute(k) {
    return this.attributes.get(k) ?? null;
  }
  removeAttribute(k) {
    this.attributes.delete(k);
  }
  addEventListener(type, fn) {
    const arr = this.listeners.get(type) ?? [];
    arr.push(fn);
    this.listeners.set(type, arr);
  }
  removeEventListener(type, fn) {
    const arr = this.listeners.get(type);
    if (!arr) return;
    const i = arr.indexOf(fn);
    if (i >= 0) arr.splice(i, 1);
  }
  showModal() {
    this.open = true;
  }
  close() {
    this.open = false;
    for (const fn of [...(this.listeners.get("close") ?? [])]) fn({ target: this });
  }
  click() {
    if (this.disabled) return;
    for (const fn of [...(this.listeners.get("click") ?? [])]) {
      fn({ target: this, preventDefault() {}, stopPropagation() {} });
    }
  }
  focus() {
    globalThis.document.activeElement = this;
  }
  getBoundingClientRect() {
    return { left: 0, top: 0, right: 300, bottom: 40, width: 300, height: 40 };
  }
  querySelectorAll(sel) {
    const out = [];
    const visit = (n) => {
      for (const c of n.childNodes) {
        if (!(c instanceof FakeElement)) continue;
        if (sel.startsWith(".") ? c.classList.contains(sel.slice(1)) : c.tagName === sel.toUpperCase()) {
          out.push(c);
        }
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
    window: globalThis.window,
    document: globalThis.document,
    Node: globalThis.Node,
    HTMLElement: globalThis.HTMLElement,
    ResizeObserver: globalThis.ResizeObserver,
    requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame,
  };
  const body = new FakeElement("body");
  globalThis.Node = FakeNode;
  globalThis.HTMLElement = FakeElement;
  globalThis.requestAnimationFrame = (cb) => {
    cb(0);
    return 1;
  };
  globalThis.cancelAnimationFrame = () => {};
  globalThis.ResizeObserver = class {
    observe() {}
    disconnect() {}
  };
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createElementNS: (_ns, tag) => new FakeElement(tag),
    createTextNode: (t) => new FakeText(t),
    addEventListener: () => {},
    removeEventListener: () => {},
  };
  globalThis.window = {
    innerWidth: 1440,
    innerHeight: 900,
    addEventListener: () => {},
    removeEventListener: () => {},
    requestAnimationFrame: (cb) => {
      cb(0);
      return 1;
    },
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

test("FileTree keeps folder hover buttons and error Retry button mounted across re-renders", async () => {
  const dom = installFakeDom();
  try {
    const newItemCalls = [];
    const loadDirCalls = [];
    const fakeFsClient = {
      epoch: () => 1,
      list: async (rel) => {
        loadDirCalls.push(rel);
        return { entries: [] };
      },
      getRef: () => ({ hostId: "", root: "/repo" }),
    };

    const host = document.createElement("div");
    dom.body.appendChild(host);
    const tree = new FileTree(host, fakeFsClient, {
      isMac: true,
      onOpenFile: () => {},
      onRequestNewItem: (parentDir, kind) => newItemCalls.push({ parentDir, kind }),
    });

    tree.model.setDirEntries("", [
      { path: "src", name: "src", kind: "dir", size: 0, mtimeNano: 1, ignored: false },
      { path: "broken", name: "broken", kind: "dir", size: 0, mtimeNano: 1, ignored: false },
    ]);
    tree.model.setExpanded("broken", true);
    tree.model.setDirError("broken", "permission denied");
    tree.renderNow();

    const rowsBefore = host.querySelectorAll(".sag-tree-row");
    assert.equal(rowsBefore.length, 2);
    const srcRowBefore = rowsBefore.find((r) => r.getAttribute("data-rel-path") === "src");
    assert.ok(srcRowBefore);
    const srcHoverBtnsBefore = srcRowBefore.querySelector(".sag-tree-hover-actions").querySelectorAll("button");
    assert.equal(srcHoverBtnsBefore.length, 2);
    const retryBefore = host.querySelector(".sag-tree-retry-btn");
    assert.ok(retryBefore);

    // Re-render (simulating selection/git-badge refresh).
    tree.model.selectSingle("src");
    tree.renderNow();

    const rowsAfter = host.querySelectorAll(".sag-tree-row");
    const srcRowAfter = rowsAfter.find((r) => r.getAttribute("data-rel-path") === "src");
    assert.ok(srcRowAfter);
    const srcHoverBtnsAfter = srcRowAfter.querySelector(".sag-tree-hover-actions").querySelectorAll("button");
    const retryAfter = host.querySelector(".sag-tree-retry-btn");

    assert.equal(srcHoverBtnsAfter[0], srcHoverBtnsBefore[0], "New File hover button must not detach");
    assert.equal(srcHoverBtnsAfter[1], srcHoverBtnsBefore[1], "New Folder hover button must not detach");
    assert.equal(retryAfter, retryBefore, "error Retry button must not detach");

    srcHoverBtnsAfter[0].click();
    srcHoverBtnsAfter[1].click();
    assert.deepEqual(newItemCalls, [
      { parentDir: "src", kind: "file" },
      { parentDir: "src", kind: "dir" },
    ]);

    retryAfter.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(loadDirCalls[0], "broken");
  } finally {
    dom.restore();
  }
});

test("ExplorerActionsController omits duplicate Download on local workspaces and pins ref in openRecentlyDeleted", async () => {
  const dom = installFakeDom();
  try {
    let activeWsKey = "local:/repo-a";
    let currentRef = { hostId: "", root: "/repo-a" };
    const trashListRefs = [];
    const restoreCalls = [];
    const refreshedPaths = [];

    const fsClient = {
      getRef: () => currentRef,
      isRemote: () => false,
      trashList: async (ref) => {
        trashListRefs.push(ref);
        return {
          items: [
            { trashId: "t1", path: "a.txt", kind: "file", bytes: 10, deletedAt: "2026-12-14T00:00:00Z" },
          ],
        };
      },
      restore: async (ids, overwrite, ref) => {
        restoreCalls.push({ ids, overwrite, ref });
        return { restored: [{ path: "a.txt" }], conflicts: [] };
      },
      trash: async () => ({ items: [] }),
      trashPurge: async () => ({}),
    };

    const ctrl = new ExplorerActionsController({
      rootEl: dom.body,
      isMac: true,
      clientOS: "mac",
      fsClient,
      fileTree: {
        model: {
          getEntryKind: () => "file",
          visibleRows: () => [
            {
              rowKind: "entry",
              path: "a.txt",
              name: "a.txt",
              entryKind: "file",
              isExpandable: false,
            },
          ],
        },
        refreshDirsForPaths: async (paths) => refreshedPaths.push(...paths),
      },
      rightPanel: {
        getElement: () => dom.body,
        getTabs: () => [],
        announce: () => {},
      },
      getWorkspaceKey: () => activeWsKey,
      getWorkspaceLabel: () => "repo-a",
      isWindowsTargetHost: () => false,
      openFile: () => {},
      insertPathsIntoChat: () => {},
      onToast: () => {},
      onDownloadPaths: () => {},
      onRevealLocal: () => {},
    });

    // Context menu on local workspace must have exactly ONE "Download…" item.
    ctrl.openContextMenu(
      { target: dom.body, clientX: 10, clientY: 10 },
      "a.txt",
      ["a.txt"],
    );
    const menuItems = dom.body.querySelectorAll(".sag-row-menu-item");
    const downloadLabels = menuItems.filter((b) => b.textContent.includes("Download…"));
    assert.equal(downloadLabels.length, 1, "local context menu must not duplicate Download…");

    // Open Recently Deleted, then switch active workspace before clicking Restore.
    ctrl.openRecentlyDeleted();
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(trashListRefs[0], { hostId: "", root: "/repo-a" });

    activeWsKey = "local:/repo-b";
    currentRef = { hostId: "", root: "/repo-b" };

    const restoreBtn = dom.body
      .querySelectorAll("button")
      .find((b) => b.textContent === "Restore");
    assert.ok(restoreBtn);
    restoreBtn.click();
    await new Promise((r) => setTimeout(r, 0));

    assert.deepEqual(restoreCalls[0]?.ref, { hostId: "", root: "/repo-a" }, "restore must use pinnedRef");
    assert.equal(refreshedPaths.length, 0, "onRestored must not refresh fileTree of switched workspace");
  } finally {
    dom.restore();
  }
});

test("openRecentlyDeletedDialog disables actions while restore/reload is in flight", async () => {
  const dom = installFakeDom();
  try {
    let restoreCalls = 0;
    let releaseRestore;
    openRecentlyDeletedDialog({
      workspaceLabel: "repo",
      listTrash: async () => [
        { trashId: "t1", path: "file.txt", kind: "file", bytes: 42, deletedAt: "2026-12-14T00:00:00Z" },
      ],
      restoreItems: async () => {
        restoreCalls++;
        await new Promise((r) => {
          releaseRestore = r;
        });
        return { restoredPaths: ["file.txt"], conflicts: [] };
      },
      trashExistingPath: async () => {},
      purgeItems: async () => {},
      onRestored: () => {},
      onToast: () => {},
    });

    await new Promise((r) => setTimeout(r, 0));
    const buttons = dom.body.querySelectorAll("button");
    const restoreBtn = buttons.find((b) => b.textContent === "Restore");
    const purgeBtn = buttons.find((b) => b.textContent === "Delete Permanently");
    const emptyBtn = buttons.find((b) => b.textContent === "Empty Trash…");
    assert.ok(restoreBtn && purgeBtn && emptyBtn);

    restoreBtn.click();
    assert.equal(restoreBtn.disabled, true);
    assert.equal(purgeBtn.disabled, true);
    assert.equal(emptyBtn.disabled, true);
    restoreBtn.click();
    assert.equal(restoreCalls, 1, "second click while in flight must be ignored");

    releaseRestore();
    await new Promise((r) => setTimeout(r, 0));
    const refreshedRestoreBtn = dom.body
      .querySelectorAll("button")
      .find((b) => b.textContent === "Restore");
    assert.equal(refreshedRestoreBtn?.disabled, false, "buttons re-enable after reload completes");
  } finally {
    dom.restore();
  }
});
