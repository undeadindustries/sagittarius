import assert from "node:assert/strict";
import test from "node:test";
import { buildInteractionCardDom } from "../src/interaction_card.ts";

class MiniElement {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.className = "";
    this.id = "";
    this.textContent = "";
    this.title = "";
    this.value = "";
    this.attrs = {};
    this.children = [];
    this.listeners = new Map();
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
  }
  appendChild(child) {
    this.children.push(child);
    return child;
  }
  addEventListener(type, fn) {
    this.listeners.set(type, fn);
  }
  findButtons() {
    const out = [];
    const walk = (node) => {
      if (!node || typeof node !== "object") return;
      if (node.tagName === "BUTTON") out.push(node);
      for (const c of node.children ?? []) walk(c);
    };
    walk(this);
    return out;
  }
}

function installMiniDom(t) {
  const prevDoc = globalThis.document;
  globalThis.document = {
    createElement: (tag) => new MiniElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };
  t.after(() => {
    globalThis.document = prevDoc;
  });
}

test("buildInteractionCardDom highlights option 0 when recommended is omitted or 0", (t) => {
  installMiniDom(t);
  const noop = { onConfirm: () => {}, onAsk: () => {} };

  const omitted = buildInteractionCardDom(
    {
      interactionId: "ask-0-omitted",
      kind: "ask",
      question: "Pick a default?",
      options: [{ label: "First" }, { label: "Second" }],
    },
    noop,
  );
  assert.equal(omitted.attrs["data-interaction-id"], "ask-0-omitted");
  const btnsOmitted = omitted.findButtons();
  assert.equal(btnsOmitted[0].textContent, "* First");
  assert.ok(btnsOmitted[0].className.includes("btn-primary"));
  assert.equal(btnsOmitted[1].textContent, "Second");
  assert.ok(!btnsOmitted[1].className.includes("btn-primary"));

  const explicitZero = buildInteractionCardDom(
    {
      interactionId: "ask-0-explicit",
      kind: "ask",
      question: "Pick a default?",
      options: [{ label: "First" }, { label: "Second" }],
      recommended: 0,
    },
    noop,
  );
  const btnsZero = explicitZero.findButtons();
  assert.equal(btnsZero[0].textContent, "* First");
  assert.ok(btnsZero[0].className.includes("btn-primary"));
});

test("buildInteractionCardDom highlights explicit non-zero recommended option and none for -1", (t) => {
  installMiniDom(t);
  const noop = { onConfirm: () => {}, onAsk: () => {} };

  const secondRec = buildInteractionCardDom(
    {
      interactionId: "ask-1",
      kind: "ask",
      question: "Pick one?",
      options: [{ label: "Alpha" }, { label: "Beta" }],
      recommended: 1,
    },
    noop,
  );
  const btns = secondRec.findButtons();
  assert.equal(btns[0].textContent, "Alpha");
  assert.ok(!btns[0].className.includes("btn-primary"));
  assert.equal(btns[1].textContent, "* Beta");
  assert.ok(btns[1].className.includes("btn-primary"));

  const noneRec = buildInteractionCardDom(
    {
      interactionId: "ask-none",
      kind: "ask",
      question: "No default?",
      options: [{ label: "Alpha" }, { label: "Beta" }],
      recommended: -1,
    },
    noop,
  );
  const btnsNone = noneRec.findButtons();
  assert.equal(btnsNone[0].textContent, "Alpha");
  assert.equal(btnsNone[1].textContent, "Beta");
  assert.ok(!btnsNone[0].className.includes("btn-primary"));
  assert.ok(!btnsNone[1].className.includes("btn-primary"));
});

test("buildInteractionCardDom hides Allow for Session when oneShotOnly is true", (t) => {
  installMiniDom(t);
  const decisions = [];
  const handlers = { onConfirm: (d) => decisions.push(d), onAsk: () => {} };

  const normal = buildInteractionCardDom(
    {
      interactionId: "conf-normal",
      kind: "confirm",
      toolName: "run_shell_command",
      text: "ls",
    },
    handlers,
  );
  assert.deepEqual(
    normal.findButtons().map((b) => b.textContent),
    ["Allow Once", "Allow for Session", "Deny"],
  );

  const oneShot = buildInteractionCardDom(
    {
      interactionId: "conf-oneshot",
      kind: "confirm",
      toolName: "run_shell_command",
      text: "python3 inspect.py",
      oneShotOnly: true,
    },
    handlers,
  );
  assert.deepEqual(
    oneShot.findButtons().map((b) => b.textContent),
    ["Allow Once", "Deny"],
  );
});

test("buildInteractionCardDom renders Team Member badge on bubbled confirms and disables ask_user when leased", (t) => {
  installMiniDom(t);
  let viewedMember = 0;
  const asked = [];
  const handlers = { onConfirm: () => {}, onAsk: (a) => asked.push(a) };

  const memberConfirm = buildInteractionCardDom(
    {
      interactionId: "conf-mem",
      sessionId: "mem-1",
      memberName: "luau-coder",
      kind: "confirm",
      toolName: "run_shell_command",
      text: "./scripts/check.sh",
    },
    handlers,
    Date.now(),
    { onViewMember: () => viewedMember++ },
  );
  const confirmBtns = memberConfirm.findButtons();
  assert.deepEqual(
    confirmBtns.map((b) => b.textContent),
    ["View Chat", "Allow Once", "Allow for Session", "Deny"],
  );
  confirmBtns[0].listeners.get("click")();
  assert.equal(viewedMember, 1);

  const leasedAsk = buildInteractionCardDom(
    {
      interactionId: "ask-leased",
      kind: "ask",
      question: "Which shader preset?",
      options: [{ label: "PBR" }, { label: "Toon" }],
    },
    handlers,
    Date.now(),
    { leasedAskReadOnly: true },
  );
  const askBtns = leasedAsk.findButtons();
  assert.ok(askBtns.every((b) => b.disabled), "leased spectator ask buttons must be disabled");
  askBtns[0].listeners.get("click")();
  assert.equal(asked.length, 0);
});
