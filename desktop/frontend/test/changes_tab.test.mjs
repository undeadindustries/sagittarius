import assert from "node:assert/strict";
import test from "node:test";
import { ChangesTab } from "../src/changes_tab.ts";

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
  appendChild(c) {
    if (c.tagName === "FRAGMENT") {
      for (const child of [...c.childNodes]) {
        this.appendChild(child);
      }
      return c;
    }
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
    this.title = "";
    this.value = "";
    this.disabled = false;
    this.attributes = new Map();
    this.classList = new FakeClassList();
    this.listeners = new Map();
    this.style = {};
    this.dataset = {};
    this.scrollTop = 0;
    this.clientHeight = 600;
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
    return this.childNodes.filter((c) => c instanceof FakeElement);
  }
  setAttribute(k, v) {
    this.attributes.set(k, String(v));
  }
  getAttribute(k) {
    return this.attributes.get(k) ?? null;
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
  click() {
    if (this.disabled) return;
    for (const fn of [...(this.listeners.get("click") ?? [])]) {
      fn({ target: this, preventDefault() {}, stopPropagation() {} });
    }
  }
  scrollIntoView() {}
  focus() {}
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
    document: globalThis.document,
    Node: globalThis.Node,
    HTMLElement: globalThis.HTMLElement,
    HTMLInputElement: globalThis.HTMLInputElement,
    HTMLTextAreaElement: globalThis.HTMLTextAreaElement,
  };
  const body = new FakeElement("body");
  globalThis.Node = FakeNode;
  globalThis.HTMLElement = FakeElement;
  globalThis.HTMLInputElement = FakeElement;
  globalThis.HTMLTextAreaElement = FakeElement;
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createDocumentFragment: () => new FakeElement("fragment"),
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

test("ChangesTab avoids blanking on background reload, enforces LIFO undo, and marks dirty on dispose", async () => {
  const dom = installFakeDom();
  try {
    let listCalls = 0;
    let diffCalls = 0;
    let releaseSecondList = null;
    const undoCalls = [];
    const toasts = [];
    let rejectSeq = 0;

    const makeDiff = (path) => ({
      path,
      pending: true,
      binary: false,
      tooLarge: false,
      newHash: "hash-1",
      hunks: [
        {
          id: "h1",
          oldStart: 1,
          oldLines: 1,
          newStart: 1,
          newLines: 1,
          lines: [
            { op: "-", text: "old1" },
            { op: "+", text: "new1" },
          ],
        },
        {
          id: "h2",
          oldStart: 10,
          oldLines: 1,
          newStart: 10,
          newLines: 1,
          lines: [
            { op: "-", text: "old2" },
            { op: "+", text: "new2" },
          ],
        },
      ],
    });

    const transport = {
      changesList: async () => {
        listCalls++;
        if (listCalls === 2) {
          await new Promise((r) => {
            releaseSecondList = r;
          });
        }
        return {
          enabled: true,
          files: [{ path: "src/app.ts", status: "modified", additions: 2, deletions: 2 }],
          turns: [],
        };
      },
      changesDiff: async (p) => {
        diffCalls++;
        return makeDiff(p.path);
      },
      changesAccept: async () => ({ ok: true }),
      changesReject: async (p) => {
        rejectSeq++;
        return { seq: rejectSeq, count: 1, paths: [p.path ?? "src/app.ts"] };
      },
      changesRejectTurn: async () => ({ seq: ++rejectSeq, count: 1, paths: ["src/app.ts"] }),
      changesUndo: async (p) => {
        undoCalls.push({ seq: p.expectSeq, count: p.count });
        return { paths: ["src/app.ts"] };
      },
      fsGitDiff: async () => ({ isRepo: true, files: [], truncated: false }),
    };

    const tab = new ChangesTab({
      isPanelOpen: () => true,
      isFileDirty: () => false,
      onOpenFile: () => {},
      onBadgeCountChange: () => {},
      onShowToast: (message, isError) => toasts.push({ message, isError }),
      transport,
    });

    const host = document.createElement("div");
    dom.body.appendChild(host);
    tab.setContext("s1", { hostId: "", root: "/repo" });
    tab.render(host);
    await new Promise((r) => setTimeout(r, 0));

    assert.equal(listCalls, 1);
    assert.equal(diffCalls, 1);
    assert.equal(host.querySelectorAll(".sag-changes-file-row").length, 1);

    // Move activeHunkIndex to hunk 1 and trigger a background refresh.
    tab["activeHunkIndex"] = 1;
    tab["expandedGaps"] = { "gap-1": ["ctx"] };
    tab.refresh();
    await new Promise((r) => setTimeout(r, 0));

    // While list RPC is still in flight, existing list and diff stay visible (no "Loading…" blank).
    assert.equal(
      host.querySelector(".sag-changes-empty")?.textContent ?? "",
      "",
      "background refresh must not blank the list to Loading…",
    );
    assert.equal(host.querySelectorAll(".sag-changes-file-row").length, 1);
    releaseSecondList();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(tab["activeHunkIndex"], 1, "activeHunkIndex preserved for unchanged selectedPath");
    assert.deepEqual(tab["expandedGaps"], { "gap-1": ["ctx"] }, "expandedGaps preserved for unchanged selectedPath");

    // Push two reject undo entries onto undoStack and click the older one first.
    tab["pushUndoToast"]({ seq: 1, count: 1, paths: ["src/a.ts"], label: "Rejected 1" });
    tab["pushUndoToast"]({ seq: 2, count: 1, paths: ["src/b.ts"], label: "Rejected 2" });
    const toastEls = host.querySelectorAll(".sag-changes-toast");
    assert.equal(toastEls.length, 2);

    const olderUndoBtn = toastEls[0].querySelectorAll("button")[0];
    olderUndoBtn.click();
    await new Promise((r) => setTimeout(r, 0));

    assert.equal(undoCalls.length, 0, "older toast must not invoke client.undo");
    assert.equal(toasts.at(-1)?.message, "Undo the most recent rejection first.");
    assert.equal(toasts.at(-1)?.isError, true);
    assert.equal(host.querySelectorAll(".sag-changes-toast").length, 2, "older toast must not delete itself");

    // Clicking the newest toast succeeds.
    const newestUndoBtn = host.querySelectorAll(".sag-changes-toast")[1].querySelectorAll("button")[0];
    newestUndoBtn.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(undoCalls, [{ seq: 2, count: 1 }]);
    assert.equal(host.querySelectorAll(".sag-changes-toast").length, 1);

    // dispose() marks dirtyData = true so reopening refreshes cleanly.
    const callsBeforeDispose = listCalls;
    tab.dispose();
    tab.render(host);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(listCalls, callsBeforeDispose + 1, "re-rendering after dispose must trigger reload");
    tab.dispose();
  } finally {
    dom.restore();
  }
});
