import assert from "node:assert/strict";
import test from "node:test";
import { PlanViewerTab } from "../src/plan_viewer.ts";
import { rpc } from "../src/rpc.ts";

class FakeClassList {
  constructor() {
    this.set = new Set();
  }
  add(...names) {
    for (const n of names) if (n) this.set.add(n);
  }
  remove(...names) {
    for (const n of names) this.set.delete(n);
  }
  toggle(name, force) {
    const next = force === undefined ? !this.set.has(name) : Boolean(force);
    if (next) this.set.add(name);
    else this.set.delete(name);
    return next;
  }
  contains(name) {
    return this.set.has(name);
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
  constructor(nodeType) {
    this.nodeType = nodeType;
    this.parentNode = null;
    this.childNodes = [];
  }
  get firstChild() {
    return this.childNodes[0] ?? null;
  }
  get isConnected() {
    let cur = this;
    while (cur.parentNode) cur = cur.parentNode;
    return cur === globalThis.document?.body;
  }
  appendChild(child) {
    if (child.parentNode) child.parentNode.removeChild(child);
    child.parentNode = this;
    this.childNodes.push(child);
    return child;
  }
  append(...nodes) {
    for (const n of nodes) {
      this.appendChild(typeof n === "string" ? new FakeText(n) : n);
    }
  }
  removeChild(child) {
    const idx = this.childNodes.indexOf(child);
    if (idx >= 0) {
      this.childNodes.splice(idx, 1);
      child.parentNode = null;
    }
    return child;
  }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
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
    this.value = "";
    this.selectionStart = 0;
    this.selectionEnd = 0;
    this.scrollTop = 0;
    this.dataset = {};
    this.attributes = new Map();
    this.classList = new FakeClassList();
    this.listeners = new Map();
    this.style = {};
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
    if (val) this.attributes.set("hidden", "");
    else this.attributes.delete("hidden");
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
  removeEventListener(type, fn) {
    const arr = this.listeners.get(type);
    if (!arr) return;
    const idx = arr.indexOf(fn);
    if (idx >= 0) arr.splice(idx, 1);
  }
  dispatch(type, ev = {}) {
    const event = {
      target: this,
      preventDefault() {},
      stopPropagation() {},
      ...ev,
    };
    for (const fn of [...(this.listeners.get(type) ?? [])]) {
      fn(event);
    }
  }
  focus() {
    globalThis.document.activeElement = this;
  }
  setSelectionRange(start, end) {
    this.selectionStart = start;
    this.selectionEnd = end;
  }
  querySelectorAll(selector) {
    const out = [];
    const visit = (node) => {
      for (const c of node.childNodes) {
        if (!(c instanceof FakeElement)) continue;
        if (selector.startsWith(".") ? c.classList.contains(selector.slice(1)) : c.tagName === selector.toUpperCase()) {
          out.push(c);
        }
        visit(c);
      }
    };
    visit(this);
    return out;
  }
  querySelector(selector) {
    return this.querySelectorAll(selector)[0] ?? null;
  }
}

class FakeTextAreaElement extends FakeElement {}
class FakeInputElement extends FakeElement {}

function installFakeDom() {
  const prev = {
    window: globalThis.window,
    document: globalThis.document,
    Node: globalThis.Node,
    Element: globalThis.Element,
    HTMLElement: globalThis.HTMLElement,
    HTMLTextAreaElement: globalThis.HTMLTextAreaElement,
    HTMLInputElement: globalThis.HTMLInputElement,
  };
  const body = new FakeElement("body");
  globalThis.Node = FakeNode;
  globalThis.Element = FakeElement;
  globalThis.HTMLElement = FakeElement;
  globalThis.HTMLTextAreaElement = FakeTextAreaElement;
  globalThis.HTMLInputElement = FakeInputElement;
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => {
      const lower = String(tag).toLowerCase();
      if (lower === "textarea") return new FakeTextAreaElement(tag);
      if (lower === "input") return new FakeInputElement(tag);
      return new FakeElement(tag);
    },
    createElementNS: (_ns, tag) => new FakeElement(tag),
    createTextNode: (text) => new FakeText(text),
  };
  globalThis.window = {
    getSelection: () => null,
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

test("PlanViewerTab keeps footer buttons mounted in place and auto-commits unsaved inline comments", async () => {
  const dom = installFakeDom();
  const origPlanGet = rpc.planGet;
  rpc.planGet = async () => ({
    path: "docs/plans/test.md",
    title: "Test Plan",
    content: "# Plan\n\nFirst paragraph.\n\nSecond paragraph.\n",
    truncated: false,
  });

  try {
    let drafts = [];
    const responses = [];
    let execModel = {
      label: "gemini-2.5-pro",
      toolsEnabled: true,
      isAgentModeOverride: false,
    };

    const tab = new PlanViewerTab({
      sessionId: "s1",
      path: "docs/plans/test.md",
      initialTitle: "Test Plan",
      isMac: true,
      readOnlyLabel: null,
      busy: false,
      getDrafts: () => drafts,
      setDrafts: (next) => {
        drafts = next;
      },
      getExecModel: () => execModel,
      onOpenExecModelMenu: () => {},
      onRespond: async (action) => {
        responses.push({ action, draftBodies: drafts.map((d) => d.body) });
      },
      onCopyCode: () => {},
    });

    const host = document.createElement("div");
    dom.body.appendChild(host);
    tab.render(host);
    await new Promise((r) => setTimeout(r, 0));

    const footer = host.querySelector(".sag-plan-footer");
    assert.ok(footer);
    const execBar = footer.querySelector(".sag-plan-exec-bar");
    assert.ok(execBar);
    const [feedbackBtn, modelBtn, proceedBtn] = execBar.children;
    assert.ok(feedbackBtn && modelBtn && proceedBtn);
    assert.equal(feedbackBtn.disabled, true, "Send feedback starts disabled with 0 drafts");

    // Repeated refreshFooter and status changes keep exact button DOM references connected.
    execModel = { label: "claude-sonnet", toolsEnabled: false, isAgentModeOverride: false };
    tab.refreshFooter();
    tab.setSessionStatus(null, true);
    tab.setSessionStatus(null, false);
    const [feedbackBtnAfter, modelBtnAfter, proceedBtnAfter] =
      footer.querySelector(".sag-plan-exec-bar").children;
    assert.equal(feedbackBtnAfter, feedbackBtn, "feedbackBtn must stay mounted in place");
    assert.equal(modelBtnAfter, modelBtn, "modelBtn must stay mounted in place");
    assert.equal(proceedBtnAfter, proceedBtn, "proceedBtn must stay mounted in place");

    // Open comment editor on first block and type without clicking Save.
    const addBtns = host.querySelectorAll(".sag-plan-add-btn");
    assert.ok(addBtns.length >= 2, "expected at least 2 anchorable blocks");
    addBtns[0].dispatch("click");
    const ta1 = host.querySelector(".sag-plan-comment-textarea");
    assert.ok(ta1);
    ta1.value = "Clarify step one";
    ta1.dispatch("input");
    assert.equal(
      feedbackBtn.disabled,
      false,
      "typing in open comment editor must immediately enable Send feedback",
    );

    // Clicking '+' on another block auto-commits the first unsaved comment.
    const addBtnsAfter = host.querySelectorAll(".sag-plan-add-btn");
    addBtnsAfter[1].dispatch("click");
    assert.equal(drafts.length, 1);
    assert.equal(drafts[0].body, "Clarify step one");

    // Type into second block's editor and click Send feedback without clicking Save.
    const ta2 = host.querySelector(".sag-plan-comment-textarea");
    assert.ok(ta2);
    ta2.value = "Also handle timeout";
    ta2.dispatch("input");
    feedbackBtn.dispatch("click");
    assert.equal(responses.length, 1);
    assert.deepEqual(responses[0], {
      action: "feedback",
      draftBodies: ["Clarify step one", "Also handle timeout"],
    });

    // Type into a new editor and click Proceed without clicking Save.
    host.querySelectorAll(".sag-plan-add-btn")[0].dispatch("click");
    const ta3 = host.querySelector(".sag-plan-comment-textarea");
    assert.ok(ta3);
    ta3.value = "Binding note on proceed";
    ta3.dispatch("input");
    proceedBtn.dispatch("click");
    assert.equal(responses.length, 2);
    assert.deepEqual(responses[1], {
      action: "proceed",
      draftBodies: ["Clarify step one", "Also handle timeout", "Binding note on proceed"],
    });

    tab.dispose();
  } finally {
    rpc.planGet = origPlanGet;
    dom.restore();
  }
});
