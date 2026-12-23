import assert from "node:assert/strict";
import test from "node:test";
import { fileURLToPath } from "node:url";
import * as esbuild from "esbuild";
import { openAttachModal } from "../src/attach_modal.ts";
import { closeBranchPopover, openBranchPopover } from "../src/branch_popover.ts";
import { patchMarkdownInto, renderMarkdownBlock } from "../src/markdown.ts";

async function loadWorkspaceStabilityHelpers() {
  const out = await esbuild.build({
    stdin: {
      contents: `export {
        computeAttachmentsSignature,
        computeQueuedSignature,
        goalBadgeChoices,
        grillBadgeChoices,
        reconcileKeyedCards,
      } from "./workspace.ts";`,
      resolveDir: fileURLToPath(new URL("../src", import.meta.url)),
      loader: "ts",
    },
    bundle: true,
    write: false,
    format: "esm",
    treeShaking: true,
    target: ["es2022"],
    logLevel: "silent",
  });
  const code = out.outputFiles[0].text;
  return import(`data:text/javascript;base64,${Buffer.from(code).toString("base64")}`);
}

const {
  computeAttachmentsSignature,
  computeQueuedSignature,
  goalBadgeChoices,
  grillBadgeChoices,
  reconcileKeyedCards,
} = await loadWorkspaceStabilityHelpers();

class DomNode {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.className = "";
    this.id = "";
    this.textContent = "";
    this.title = "";
    this.value = "";
    this.hidden = false;
    this.disabled = false;
    this.open = false;
    this.isConnected = true;
    this.style = {};
    this.dataset = {};
    this.attrs = {};
    this.children = [];
    this.parent = null;
    this.listeners = new Map();
    this.classList = {
      add: (c) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        set.add(c);
        this.className = [...set].join(" ");
      },
      remove: (c) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        set.delete(c);
        this.className = [...set].join(" ");
      },
      toggle: (c, force) => {
        if (force) this.classList.add(c);
        else this.classList.remove(c);
      },
      contains: (c) => this.className.split(/\s+/).includes(c),
    };
  }
  get childNodes() {
    return this.children;
  }
  get firstChild() {
    return this.children[0] ?? null;
  }
  get lastChild() {
    return this.children[this.children.length - 1] ?? null;
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k.startsWith("data-")) {
      const camel = k
        .slice(5)
        .replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      this.dataset[camel] = String(v);
    }
  }
  getAttribute(k) {
    return this.attrs[k] ?? null;
  }
  appendChild(child) {
    if (child && typeof child === "object") child.parent = this;
    this.children.push(child);
    return child;
  }
  append(...nodes) {
    for (const n of nodes) this.appendChild(n);
  }
  removeChild(child) {
    const idx = this.children.indexOf(child);
    if (idx >= 0) {
      this.children.splice(idx, 1);
      if (child && typeof child === "object") child.parent = null;
    }
    return child;
  }
  remove() {
    this.isConnected = false;
    if (this.parent) this.parent.removeChild(this);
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
  dispatch(type, ev = {}) {
    for (const fn of [...(this.listeners.get(type) ?? [])]) {
      fn(ev);
    }
  }
  showModal() {
    this.open = true;
  }
  close() {
    this.open = false;
    this.dispatch("close");
  }
  focus() {}
  setSelectionRange() {}
  getBoundingClientRect() {
    return { left: 20, right: 120, top: 20, bottom: 50, width: 100, height: 30 };
  }
  findAll(pred) {
    const out = [];
    const walk = (n) => {
      if (!n || typeof n !== "object") return;
      if (pred(n)) out.push(n);
      for (const c of n.children ?? []) walk(c);
    };
    walk(this);
    return out;
  }
}

function installDom(t) {
  const prevDoc = globalThis.document;
  const prevWin = globalThis.window;
  const body = new DomNode("body");
  const docListeners = new Map();
  const winListeners = new Map();
  globalThis.document = {
    body,
    documentElement: body,
    activeElement: null,
    createElement: (tag) => new DomNode(tag),
    createElementNS: (_ns, tag) => new DomNode(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt, parent: null }),
    querySelectorAll: () => [],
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
  };
  globalThis.window = {
    innerWidth: 1200,
    innerHeight: 800,
    setTimeout: (fn) => {
      fn();
      return 1;
    },
    clearTimeout: () => {},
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
    closeBranchPopover();
    globalThis.document = prevDoc;
    globalThis.window = prevWin;
  });
  return { body };
}

test("reconcileKeyedCards preserves existing ask_user card and typed input across streaming renders", (t) => {
  installDom(t);
  const container = new DomNode("div");
  const cache = new Map();
  let buildCount = 0;

  const buildCard = (id) => {
    buildCount++;
    const input = new DomNode("input");
    input.id = `ask-custom-${id}`;
    const card = new DomNode("section");
    card.appendChild(input);
    return card;
  };

  reconcileKeyedCards(container, cache, [{ id: "int-1" }], (x) => x.id, (x) => buildCard(x.id));
  assert.equal(buildCount, 1);
  const originalCard = container.children[0];
  originalCard.children[0].value = "user draft answer";

  // Repeated renders with the same pending ID must not recreate or detach the card.
  reconcileKeyedCards(container, cache, [{ id: "int-1" }], (x) => x.id, (x) => buildCard(x.id));
  assert.equal(buildCount, 1);
  assert.equal(container.children[0], originalCard);
  assert.equal(container.children[0].children[0].value, "user draft answer");

  // Adding a second card appends without rebuilding the first.
  reconcileKeyedCards(
    container,
    cache,
    [{ id: "int-1" }, { id: "int-2" }],
    (x) => x.id,
    (x) => buildCard(x.id),
  );
  assert.equal(buildCount, 2);
  assert.equal(container.children[0], originalCard);
  assert.equal(container.children.length, 2);

  // Resolving int-1 removes only int-1 and keeps int-2 mounted.
  const secondCard = container.children[1];
  reconcileKeyedCards(container, cache, [{ id: "int-2" }], (x) => x.id, (x) => buildCard(x.id));
  assert.equal(container.children.length, 1);
  assert.equal(container.children[0], secondCard);
});

test("queued and attachments signatures remain stable on unchanged state and change on mutations", () => {
  const q1 = [{ text: "follow up", images: [] }];
  const q1Copy = [{ text: "follow up", images: [] }];
  assert.equal(computeQueuedSignature("s1", q1), computeQueuedSignature("s1", q1Copy));
  assert.notEqual(computeQueuedSignature("s1", q1), computeQueuedSignature("s2", q1));
  assert.notEqual(
    computeQueuedSignature("s1", q1),
    computeQueuedSignature("s1", [{ text: "edited", images: [] }]),
  );
  assert.equal(computeQueuedSignature("s1", []), "");

  const imgs = [{ type: "image", mimeType: "image/png", text: "a.png", data: "AAAA" }];
  const imgsCopy = [{ type: "image", mimeType: "image/png", text: "a.png", data: "AAAA" }];
  assert.equal(computeAttachmentsSignature(imgs), computeAttachmentsSignature(imgsCopy));
  assert.notEqual(
    computeAttachmentsSignature(imgs),
    computeAttachmentsSignature([...imgs, { type: "image", mimeType: "image/png", text: "b.png", data: "BBBB" }]),
  );
  assert.equal(computeAttachmentsSignature([]), "");
});

test("goalBadgeChoices and grillBadgeChoices restrict mid-turn actions to Pause when busy", () => {
  assert.deepEqual(
    goalBadgeChoices("Goal 2/10 - active", true).map((c) => c.id),
    ["pause"],
  );
  assert.deepEqual(
    grillBadgeChoices("Grill 3 - active", true).map((c) => c.id),
    ["pause"],
  );
  assert.deepEqual(
    goalBadgeChoices("Goal 2/10 - active", false).map((c) => c.id),
    ["pause", "done", "clear"],
  );
  assert.deepEqual(
    grillBadgeChoices("Grill 3 - active", false).map((c) => c.id),
    ["pause", "done", "clear"],
  );
});

test("patchMarkdownInto preserves completed prefix code-block DOM and Copy button while streaming", (t) => {
  installDom(t);
  const body = new DomNode("div");
  const initial = "Intro\n\n```ts\nconst x = 1;\n```\n\nStreaming start";
  patchMarkdownInto(body, initial, () => Promise.resolve(true));
  assert.equal(body.children.length, 3);
  const codeBlockNode = body.children[1];
  const copyBtn = codeBlockNode.findAll((n) => n.tagName === "BUTTON")[0];
  assert.ok(copyBtn);

  // Append more tokens to the trailing paragraph; the code block node must stay identical.
  patchMarkdownInto(body, `${initial} more tokens`, () => Promise.resolve(true));
  assert.equal(body.children.length, 3);
  assert.equal(body.children[1], codeBlockNode);
  assert.equal(body.children[1].findAll((n) => n.tagName === "BUTTON")[0], copyBtn);
  assert.equal(body.children[2].children[0].textContent, "Streaming start more tokens");
});

test("renderMarkdownBlock code Copy only flashes Copied when async onCopy resolves true", async (t) => {
  installDom(t);
  globalThis.window.setTimeout = () => 1; // keep "Copied" observable without immediate reset

  const btnLabel = (b) => b.findAll((n) => n.tagName === "SPAN")[0]?.textContent || b.textContent;

  const okNode = renderMarkdownBlock({ kind: "code", lang: "ts", code: "ok()" }, () =>
    Promise.resolve(true),
  );
  const okBtn = okNode.findAll((n) => n.tagName === "BUTTON")[0];
  okBtn.dispatch("click");
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(btnLabel(okBtn), "Copied");

  const failNode = renderMarkdownBlock({ kind: "code", lang: "ts", code: "fail()" }, () =>
    Promise.resolve(false),
  );
  const failBtn = failNode.findAll((n) => n.tagName === "BUTTON")[0];
  failBtn.dispatch("click");
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(btnLabel(failBtn), "Copy");

  const rejectNode = renderMarkdownBlock({ kind: "code", lang: "ts", code: "err()" }, () =>
    Promise.reject(new Error("clipboard denied")),
  );
  const rejectBtn = rejectNode.findAll((n) => n.tagName === "BUTTON")[0];
  rejectBtn.dispatch("click");
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(btnLabel(rejectBtn), "Copy");
});

test("openAttachModal displays inline alert-danger inside dialog on validation errors", async (t) => {
  const { body } = installDom(t);
  let outcome = { attached: false, error: "huge.bin exceeds the 5 MiB attachment limit." };
  const handle = openAttachModal({
    onBrowse: async () => outcome,
    onBrowserFiles: async () => outcome,
  });
  const dlg = body.children[0];
  assert.equal(handle.isOpen(), true);

  const alertEl = dlg.findAll((n) => n.className.includes("alert-danger"))[0];
  assert.ok(alertEl, "expected inline .alert-danger inside dialog");
  assert.equal(alertEl.hidden, true);

  const browseBtn = dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Browse")[0];
  browseBtn.dispatch("click");
  await new Promise((r) => setTimeout(r, 0));

  assert.equal(handle.isOpen(), true, "modal stays open so user sees validation error");
  assert.equal(alertEl.hidden, false);
  assert.match(alertEl.textContent, /5 MiB/);

  outcome = { attached: true };
  browseBtn.dispatch("click");
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(handle.isOpen(), false, "modal closes once attachment succeeds");
});

test("openBranchPopover clears pendingConfirm on search input, remote toggle, and create Back", async (t) => {
  const { body } = installDom(t);
  const anchor = new DomNode("button");
  anchor.setAttribute("data-branch-anchor", "topbar:s1");

  openBranchPopover({
    anchor,
    ref: { root: "/repo" },
    projectLabel: "repo",
    isWorkspaceBusy: () => false,
    getUnsavedFiles: () => ["dirty.ts"],
    loadBranches: async () => ({
      isRepo: true,
      current: "main",
      detached: false,
      dirty: true,
      branches: [
        { name: "main", current: true, remote: false },
        { name: "feat/a", current: false, remote: false },
        { name: "origin/feat/b", current: false, remote: true },
      ],
    }),
    checkout: async () => ({ branch: "feat/a" }),
    onSwitched: () => {},
  });

  await new Promise((r) => setTimeout(r, 0));
  const popover = body.children[0];
  const hasConfirmBanner = () =>
    popover.findAll((n) => n.textContent.includes("Switch to 'feat/a' anyway?")).length > 0;

  // Trigger pendingConfirm by clicking feat/a with an unsaved file.
  const featBtn = popover.findAll(
    (n) => n.tagName === "BUTTON" && n.findAll((c) => c.textContent === "feat/a").length > 0,
  )[0];
  assert.ok(featBtn);
  featBtn.dispatch("click");
  assert.equal(hasConfirmBanner(), true);

  // Typing in search input clears pendingConfirm.
  const searchInput = popover.findAll((n) => n.tagName === "INPUT")[0];
  searchInput.value = "feat";
  searchInput.dispatch("input");
  assert.equal(hasConfirmBanner(), false);

  // Re-trigger pendingConfirm, then toggle Remote branches -> must clear pendingConfirm.
  searchInput.value = "";
  searchInput.dispatch("input");
  const featBtn2 = popover.findAll(
    (n) => n.tagName === "BUTTON" && n.findAll((c) => c.textContent === "feat/a").length > 0,
  )[0];
  featBtn2.dispatch("click");
  assert.equal(hasConfirmBanner(), true);

  const remoteToggle = popover.findAll(
    (n) => n.tagName === "BUTTON" && n.className.includes("sag-branch-remote-toggle"),
  )[0];
  assert.ok(remoteToggle);
  remoteToggle.dispatch("click");
  assert.equal(hasConfirmBanner(), false);

  // Re-trigger pendingConfirm, click "+ Create new branch…", then click Back -> must stay cleared.
  const featBtn3 = popover.findAll(
    (n) => n.tagName === "BUTTON" && n.findAll((c) => c.textContent === "feat/a").length > 0,
  )[0];
  featBtn3.dispatch("click");
  assert.equal(hasConfirmBanner(), true);

  const createBtn = popover.findAll(
    (n) => n.tagName === "BUTTON" && n.className.includes("sag-branch-create-btn"),
  )[0];
  createBtn.dispatch("click");
  assert.equal(hasConfirmBanner(), false);

  const backBtn = popover.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Back")[0];
  assert.ok(backBtn);
  backBtn.dispatch("click");
  assert.equal(hasConfirmBanner(), false);
});
