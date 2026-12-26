import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  countModelOverrides,
  describeSlotMetadata,
  filterPickerModels,
  parseSubagentEnablementSummary,
  renderModelsSettingsTab,
  renderModesAndSubagentsTab,
  resolveReasoningEffortDefaultLabel,
} from "../src/dialogs_models_modes.ts";
import { configuredModelEffort } from "../src/format.ts";
import { rpc } from "../src/rpc.ts";

test("resolveReasoningEffortDefaultLabel prioritizes global override in project scope over model default", () => {
  // Regression check for dialogs.ts:1196: project scope must show global override
  // ahead of the model's built-in defaultEffort.
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "high", "medium"),
    "(inherit global: high)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "  low  ", "medium"),
    "(inherit global: low)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "", "medium"),
    "(model default: medium)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "   ", ""),
    "(inherit)",
  );

  // In global scope, globalVal is the current scope's own value, so the empty
  // option falls back to the model default (or plain inherit).
  assert.equal(
    resolveReasoningEffortDefaultLabel("global", "high", "medium"),
    "(model default: medium)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("global", "high", ""),
    "(inherit)",
  );

  // In chat scope, projectVal wins over globalVal, which wins over defaultEffort.
  assert.equal(
    resolveReasoningEffortDefaultLabel("chat", "low", "medium", "high"),
    "(inherit project: high)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("chat", "low", "medium", ""),
    "(inherit global: low)",
  );
});

test("configuredModelEffort prioritizes chatSettings over projectSettings and globalSettings", () => {
  const base = {
    providerId: "openrouter",
    displayId: "openrouter",
    displayName: "OpenRouter",
    model: "anthropic/claude-sonnet-4-6",
    toolsEnabled: true,
  };
  assert.equal(
    configuredModelEffort({
      ...base,
      globalSettings: { reasoningEffort: "low" },
      projectSettings: { reasoningEffort: "medium" },
      chatSettings: { reasoningEffort: "high" },
    }),
    "high",
  );
  assert.equal(
    configuredModelEffort({
      ...base,
      globalSettings: { reasoningEffort: "low" },
      projectSettings: { reasoningEffort: "medium" },
      chatSettings: { reasoningEffort: "   " },
    }),
    "medium",
  );
  assert.equal(
    configuredModelEffort({
      ...base,
      globalSettings: { reasoningEffort: "low" },
    }),
    "low",
  );
});

test("countModelOverrides counts only non-empty tuning keys in the active scope", () => {
  const item = {
    providerId: "openrouter",
    displayId: "openrouter",
    displayName: "OpenRouter",
    model: "anthropic/claude-sonnet-4-6",
    globalSettings: {
      temperature: "0.2",
      contextLimit: "200000",
      reasoningEffort: "   ",
      unknownKey: "ignored",
    },
    projectSettings: {
      reasoningEffort: "high",
      showThinking: "true",
      thinkingBudgetTokens: "4096",
      hardThinkingBudget: "false",
    },
  };

  assert.equal(countModelOverrides(item, "global"), 2);
  assert.equal(countModelOverrides(item, "project"), 4);

  const emptyItem = {
    providerId: "gemini-apikey",
    displayId: "gemini",
    displayName: "Gemini",
    model: "gemini-2.5-pro",
  };
  assert.equal(countModelOverrides(emptyItem, "global"), 0);
  assert.equal(countModelOverrides(emptyItem, "project"), 0);
});

test("describeSlotMetadata returns human labels and concise descriptions for modes and subagents", () => {
  for (const slot of ["agent", "plan", "ask", "debug", "team-lead"]) {
    const meta = describeSlotMetadata("modes", slot);
    assert.ok(meta.label.length > 0, `mode ${slot} must have a label`);
    assert.ok(meta.description.length > 10, `mode ${slot} must have a description`);
    assert.ok(!meta.description.includes("\u2014"), `mode ${slot} must not use em dashes`);
  }

  for (const slot of ["default", "research", "coding", "reviewer", "utility"]) {
    const meta = describeSlotMetadata("subagents", slot);
    assert.ok(meta.label.length > 0, `subagent ${slot} must have a label`);
    assert.ok(meta.description.length > 10, `subagent ${slot} must have a description`);
    assert.ok(!meta.description.includes("\u2014"), `subagent ${slot} must not use em dashes`);
  }

  const utility = describeSlotMetadata("subagents", "UTILITY");
  assert.equal(utility.label, "Utility");
  assert.ok(utility.description.includes("/goal"));

  const unknown = describeSlotMetadata("subagents", "custom_audit");
  assert.equal(unknown.label, "Custom Audit");
  assert.ok(unknown.description.length > 0);
});

test("parseSubagentEnablementSummary extracts structured chips and strips raw TUI /settings hint", () => {
  const full = parseSubagentEnablementSummary(
    "research on · coding on · reviewer off \u2014 switches in /settings",
  );
  assert.deepEqual(full, [
    { name: "research", enabled: true },
    { name: "coding", enabled: true },
    { name: "reviewer", enabled: false },
  ]);

  const plain = parseSubagentEnablementSummary("research off · coding on · reviewer on");
  assert.deepEqual(plain, [
    { name: "research", enabled: false },
    { name: "coding", enabled: true },
    { name: "reviewer", enabled: true },
  ]);

  const altWords = parseSubagentEnablementSummary("research enabled | coding disabled -- /settings");
  assert.deepEqual(altWords, [
    { name: "research", enabled: true },
    { name: "coding", enabled: false },
  ]);

  assert.deepEqual(parseSubagentEnablementSummary(""), []);
  assert.deepEqual(parseSubagentEnablementSummary("switches in /settings"), []);
});

test("filterPickerModels matches multi-token queries across provider and model fields", () => {
  const models = [
    {
      providerId: "gemini-apikey",
      displayId: "gemini",
      displayName: "Google Gemini",
      model: "gemini-2.5-pro",
    },
    {
      providerId: "openrouter",
      displayId: "openrouter",
      displayName: "OpenRouter",
      model: "anthropic/claude-sonnet-4-6",
    },
    {
      providerId: "local-vllm",
      displayId: "local",
      displayName: "DGX Local vLLM",
      model: "qwen3-coder-30b",
    },
  ];

  const all = filterPickerModels(models, "   ");
  assert.equal(all.length, 3);
  assert.notEqual(all, models);

  assert.deepEqual(
    filterPickerModels(models, "openrouter claude").map((m) => m.model),
    ["anthropic/claude-sonnet-4-6"],
  );
  assert.deepEqual(
    filterPickerModels(models, "dgx qwen").map((m) => m.model),
    ["qwen3-coder-30b"],
  );
  assert.deepEqual(
    filterPickerModels(models, "GEMINI 2.5").map((m) => m.model),
    ["gemini-2.5-pro"],
  );
  assert.deepEqual(filterPickerModels(models, "nonexistent-model"), []);
});

class FakeElement {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.className = "";
    this.id = "";
    this.textContent = "";
    this.title = "";
    this.value = "";
    this.type = "";
    this.disabled = false;
    this.checked = false;
    this.hidden = false;
    this.open = false;
    this.attrs = {};
    this.children = [];
    this.parentNode = null;
    this.listeners = new Map();
    this.classList = {
      add: (...cls) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        for (const c of cls) set.add(c);
        this.className = Array.from(set).join(" ");
      },
      remove: (...cls) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        for (const c of cls) set.delete(c);
        this.className = Array.from(set).join(" ");
      },
      toggle: (c, force) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        const shouldAdd = force !== undefined ? Boolean(force) : !set.has(c);
        if (shouldAdd) set.add(c);
        else set.delete(c);
        this.className = Array.from(set).join(" ");
        return shouldAdd;
      },
      contains: (c) => this.className.split(/\s+/).filter(Boolean).includes(c),
    };
  }
  get firstChild() {
    return this.children[0] ?? null;
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k === "value") this.value = String(v);
    if (k === "type") this.type = String(v);
    if (k === "disabled") this.disabled = true;
  }
  getAttribute(k) {
    return this.attrs[k] ?? null;
  }
  appendChild(child) {
    if (child && typeof child === "object") child.parentNode = this;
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
      if (child && typeof child === "object") child.parentNode = null;
    }
    return child;
  }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
  addEventListener(type, fn) {
    const list = this.listeners.get(type) ?? [];
    list.push(fn);
    this.listeners.set(type, list);
  }
  dispatchEvent(ev) {
    let defaultPrevented = false;
    let propagationStopped = false;
    const event = {
      target: this,
      ...ev,
      get defaultPrevented() {
        return defaultPrevented;
      },
      get propagationStopped() {
        return propagationStopped;
      },
      preventDefault() {
        defaultPrevented = true;
      },
      stopPropagation() {
        propagationStopped = true;
      },
    };
    for (const fn of this.listeners.get(event.type) ?? []) {
      fn(event);
    }
    return event;
  }
  click() {
    if (this.disabled) return;
    this.dispatchEvent({ type: "click" });
  }
  focus() {
    if (globalThis.document) {
      globalThis.document.activeElement = this;
    }
    this.dispatchEvent({ type: "focus" });
  }
  scrollIntoView() {
    let cur = this;
    while (cur && cur.tagName !== "DIALOG") cur = cur.parentNode;
    this.scrolledWhileDialogOpen = Boolean(cur && cur.open);
  }
  showModal() {
    this.open = true;
  }
  close() {
    this.open = false;
    this.dispatchEvent({ type: "close" });
  }
  findAll(pred) {
    const out = [];
    const walk = (node) => {
      if (!node || typeof node !== "object") return;
      if (pred(node)) out.push(node);
      for (const c of node.children ?? []) walk(c);
    };
    walk(this);
    return out;
  }
}

async function flushMicrotasks(turns = 8) {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
}

test("route picker modal only intercepts Enter on searchInput and syncs focusIndex on option focus", async (t) => {
  const prevDoc = globalThis.document;
  const prevModesGet = rpc.modesGet;
  const prevModesSet = rpc.modesSet;
  const prevMemoryGet = rpc.memoryGet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  const modeWrites = [];
  rpc.modesGet = async () => ({
    projectAvailable: false,
    modes: [{ slot: "plan", provider: "", model: "" }],
    subagents: [],
    activeModels: [
      { providerId: "anthropic", displayId: "anthropic", model: "claude-sonnet-4-6" },
      { providerId: "gemini-apikey", displayId: "gemini", model: "gemini-2.5-pro" },
    ],
  });
  rpc.memoryGet = async () => ({
    projectAvailable: false,
    readOnly: false,
    usage: [],
    entries: [],
    constraints: [],
  });
  rpc.modesSet = async (params) => {
    modeWrites.push(params);
    return { ok: true };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.modesGet = prevModesGet;
    rpc.modesSet = prevModesSet;
    rpc.memoryGet = prevMemoryGet;
  });

  const container = new FakeElement("div");
  await renderModesAndSubagentsTab(container, "sess-1", "modes");

  const openPicker = () => {
    const changeBtn = container
      .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Change")
      .at(0);
    assert.ok(changeBtn, "expected Change button for mode slot");
    changeBtn.click();
    const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
    assert.ok(dlg, "expected route picker dialog");
    return dlg;
  };

  // 1. Pressing Enter on Cancel or Close must NOT be intercepted by dlg's keydown listener,
  //    and initial scrollIntoView runs after dlg.showModal() so the dialog is visible.
  const dlg1 = openPicker();
  const dlg1Options = dlg1.findAll((n) => n.tagName === "BUTTON" && n.attrs.role === "option");
  assert.equal(
    dlg1Options[0].scrolledWhileDialogOpen,
    true,
    "initial scrollIntoView must run after dlg.showModal() opens the dialog",
  );
  const cancelBtn = dlg1.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Cancel").at(0);
  const closeBtn = dlg1.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Close").at(0);
  assert.ok(cancelBtn && closeBtn);

  const cancelEnter = dlg1.dispatchEvent({ type: "keydown", key: "Enter", target: cancelBtn });
  assert.equal(cancelEnter.defaultPrevented, false, "Enter on Cancel must not be intercepted");
  const closeEnter = dlg1.dispatchEvent({ type: "keydown", key: "Enter", target: closeBtn });
  assert.equal(closeEnter.defaultPrevented, false, "Enter on Close must not be intercepted");
  cancelBtn.click();
  await flushMicrotasks();
  assert.equal(modeWrites.length, 0, "cancelling must not call rpc.modesSet");

  // 2. Focusing an option row updates aria-selected/highlight and Enter on that button is not intercepted.
  const dlg2 = openPicker();
  const optionBtns = dlg2.findAll((n) => n.tagName === "BUTTON" && n.attrs.role === "option");
  assert.equal(optionBtns.length, 3, "expected default + 2 model options");
  assert.equal(optionBtns[0].getAttribute("aria-selected"), "true");

  optionBtns[2].focus();
  assert.equal(optionBtns[0].getAttribute("aria-selected"), "false");
  assert.equal(optionBtns[2].getAttribute("aria-selected"), "true");

  const optionEnter = dlg2.dispatchEvent({ type: "keydown", key: "Enter", target: optionBtns[2] });
  assert.equal(optionEnter.defaultPrevented, false, "Enter on focused option button should activate it natively");
  optionBtns[2].click();
  await flushMicrotasks();
  assert.equal(modeWrites.length, 1);
  assert.equal(modeWrites[0].model, "gemini-2.5-pro");

  // 3. Pressing ArrowDown + Enter while focused in searchInput selects the highlighted option,
  //    while IME composition events (isComposing / keyCode 229) are ignored.
  const dlg3 = openPicker();
  const searchInput = dlg3.findAll((n) => n.tagName === "INPUT" && n.type === "search").at(0);
  assert.ok(searchInput);
  const imeArrow = dlg3.dispatchEvent({
    type: "keydown",
    key: "ArrowDown",
    target: searchInput,
    isComposing: true,
  });
  assert.equal(imeArrow.defaultPrevented, false, "IME ArrowDown must not be intercepted");
  const imeEnter = dlg3.dispatchEvent({
    type: "keydown",
    key: "Enter",
    target: searchInput,
    keyCode: 229,
  });
  assert.equal(imeEnter.defaultPrevented, false, "IME Enter must not select option");
  dlg3.dispatchEvent({ type: "keydown", key: "ArrowDown", target: searchInput });
  const searchEnter = dlg3.dispatchEvent({ type: "keydown", key: "Enter", target: searchInput });
  assert.equal(searchEnter.defaultPrevented, true, "Enter in searchInput should select highlighted option");
  await flushMicrotasks();
  assert.equal(modeWrites.length, 2);
  assert.equal(modeWrites[1].model, "claude-sonnet-4-6");
});

test("Escape in Models free-text effort and numeric inputs calls preventDefault and stopPropagation", async (t) => {
  const prevDoc = globalThis.document;
  const prevModelsList = rpc.modelsList;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  rpc.modelsList = async () => ({
    currentProviderId: "openrouter",
    currentModel: "custom/model",
    projectAvailable: false,
    models: [
      {
        providerId: "openrouter",
        displayId: "openrouter",
        displayName: "OpenRouter",
        model: "custom/model",
        // No reasoningEfforts array -> renders free-text reasoning effort input.
        chatSettings: {
          reasoningEffort: "medium",
          temperature: "0.4",
        },
        globalSettings: {
          reasoningEffort: "medium",
          temperature: "0.4",
        },
      },
    ],
  });

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.modelsList = prevModelsList;
  });

  const container = new FakeElement("div");
  await renderModelsSettingsTab(container, "sess-1");

  const effortInput = container.findAll((n) => n.id === "sag-pm-reasoningEffort").at(0);
  const tempInput = container.findAll((n) => n.id === "sag-pm-temperature").at(0);
  assert.ok(effortInput && effortInput.tagName === "INPUT", "expected free-text reasoningEffort input");
  assert.ok(tempInput && tempInput.tagName === "INPUT", "expected numeric temperature input");

  // Clean inputs: Escape propagates so the enclosing <dialog> can close.
  const cleanEffortEsc = effortInput.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(cleanEffortEsc.defaultPrevented, false, "clean Escape in reasoning effort must propagate");
  assert.equal(cleanEffortEsc.propagationStopped, false, "clean Escape in reasoning effort must not stopPropagation");
  const cleanTempEsc = tempInput.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(cleanTempEsc.defaultPrevented, false, "clean Escape in numeric input must propagate");
  assert.equal(cleanTempEsc.propagationStopped, false, "clean Escape in numeric input must not stopPropagation");

  // Dirty inputs: IME composition events are ignored.
  effortInput.value = "high";
  const imeEffortEsc = effortInput.dispatchEvent({ type: "keydown", key: "Escape", isComposing: true });
  assert.equal(imeEffortEsc.defaultPrevented, false);
  assert.equal(effortInput.value, "high");

  const effortEsc = effortInput.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(effortEsc.defaultPrevented, true, "Escape in dirty reasoning effort input must call preventDefault()");
  assert.equal(effortEsc.propagationStopped, true, "Escape in dirty reasoning effort input must call stopPropagation()");
  assert.equal(effortInput.value, "medium", "Escape must revert reasoning effort draft");

  const effortEscAfterRevert = effortInput.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(effortEscAfterRevert.defaultPrevented, false, "second Escape after revert must propagate");

  tempInput.value = "0.9";
  const imeTempEsc = tempInput.dispatchEvent({ type: "keydown", key: "Escape", keyCode: 229 });
  assert.equal(imeTempEsc.defaultPrevented, false);
  assert.equal(tempInput.value, "0.9");

  const tempEsc = tempInput.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(tempEsc.defaultPrevented, true, "Escape in dirty numeric input must call preventDefault()");
  assert.equal(tempEsc.propagationStopped, true, "Escape in dirty numeric input must call stopPropagation()");
  assert.equal(tempInput.value, "0.4", "Escape must revert temperature draft");

  const tempEscAfterRevert = tempInput.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(tempEscAfterRevert.defaultPrevented, false, "second Escape after revert must propagate");
});

test("Read-Only toggle in Modes notifies onModelsChanged and dialogs.ts wires it to workspace refresh", async (t) => {
  const prevDoc = globalThis.document;
  const prevModesGet = rpc.modesGet;
  const prevMemoryGet = rpc.memoryGet;
  const prevMemoryMutate = rpc.memoryMutate;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  let currentReadOnly = false;
  rpc.modesGet = async () => ({
    projectAvailable: false,
    modes: [{ slot: "agent" }],
    subagents: [],
    activeModels: [],
  });
  rpc.memoryGet = async () => ({
    projectAvailable: false,
    readOnly: currentReadOnly,
    usage: [],
    entries: [],
    constraints: [],
  });
  rpc.memoryMutate = async (params) => {
    assert.equal(params.action, "setReadOnly");
    currentReadOnly = Boolean(params.readOnly);
    return { info: "ok" };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.modesGet = prevModesGet;
    rpc.memoryGet = prevMemoryGet;
    rpc.memoryMutate = prevMemoryMutate;
  });

  let modelsChangedCalls = 0;
  const container = new FakeElement("div");
  await renderModesAndSubagentsTab(container, "sess-1", "modes", undefined, {
    onModelsChanged: () => {
      modelsChangedCalls += 1;
    },
  });

  const roBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Read-Only: OFF")
    .at(0);
  assert.ok(roBtn, "expected Read-Only toggle button");
  roBtn.click();
  await flushMicrotasks();

  assert.equal(currentReadOnly, true);
  assert.equal(modelsChangedCalls, 1, "toggling Read-Only must invoke onModelsChanged");

  // Verify dialogs.ts wires onModelsChanged into renderModesAndSubagentsTab.
  const dialogsSrc = readFileSync(new URL("../src/dialogs.ts", import.meta.url), "utf8");
  const modesCaseMatch = /case "modes":[\s\S]*?case "prompts":/.exec(dialogsSrc);
  assert.ok(modesCaseMatch, "expected case 'modes' in dialogs.ts");
  assert.match(
    modesCaseMatch[0],
    /onModelsChanged:\s*\(\)\s*=>\s*\{\s*void ws\.notifyProvidersChanged\(\);/,
    "dialogs.ts must pass onModelsChanged calling ws.notifyProvidersChanged() to renderModesAndSubagentsTab",
  );
});

test("dialogs_models_modes.ts honors CSP, no-any, no-innerHTML, and clean copy rules", () => {
  const src = readFileSync(
    new URL("../src/dialogs_models_modes.ts", import.meta.url),
    "utf8",
  );
  assert.ok(!src.includes("innerHTML"), "must not use innerHTML");
  assert.ok(!src.includes("\u2014"), "must not contain literal em dashes");
  assert.ok(!/:\s*any\b|\bas\s+any\b/.test(src), "must not use TypeScript any");
  assert.ok(
    !src.includes("Providers & Credentials"),
    "must not contain stale 'Providers & Credentials' copy",
  );
  assert.ok(src.includes("Reset All Mode Overrides in Scope"));
  assert.ok(src.includes("Reset All Subagent Overrides in Scope"));
});

test("renderModesAndSubagentsTab displays Next turn badges for pending orchestrator and slot overrides", async (t) => {
  const prevDoc = globalThis.document;
  const prevModesGet = rpc.modesGet;
  const prevMemoryGet = rpc.memoryGet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  rpc.modesGet = async () => ({
    projectAvailable: true,
    orchestratorEnabled: false,
    orchestratorConfigured: true,
    orchestratorSummary: "plan: anthropic/claude",
    orchestratorPending: true,
    modes: [{ slot: "agent" }],
    subagents: [
      {
        slot: "utility",
        provider: "gemini-apikey",
        model: "gemini-4-helium",
        projectProvider: "gemini-apikey",
        projectModel: "gemini-4-helium",
        pending: true,
      },
    ],
    activeModels: [],
  });
  rpc.memoryGet = async () => ({
    projectAvailable: true,
    readOnly: false,
    usage: [],
    entries: [],
    constraints: [],
  });

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.modesGet = prevModesGet;
    rpc.memoryGet = prevMemoryGet;
  });

  const container = new FakeElement("div");
  await renderModesAndSubagentsTab(container, "sess-pending", "subagents");

  const nextTurnBadges = container.findAll(
    (n) => n.tagName === "SPAN" && n.textContent === "Next turn",
  );
  assert.equal(
    nextTurnBadges.length,
    2,
    "expected Next turn badge on both Orchestrator card and pending utility slot",
  );
});

test("3-tier chat scope defaults to Chat, inherits Project > Global, and toggles subagents in chat scope", async (t) => {
  assert.equal(
    resolveReasoningEffortDefaultLabel("chat", "low", "medium", "high"),
    "(inherit project: high)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("chat", "low", "medium", ""),
    "(inherit global: low)",
  );
  assert.equal(
    countModelOverrides(
      {
        providerId: "anthropic",
        displayId: "anthropic",
        displayName: "Anthropic",
        model: "claude-opus-5-6",
        chatSettings: { reasoningEffort: "high", temperature: "0.2" },
      },
      "chat",
    ),
    2,
  );

  const prevDoc = globalThis.document;
  const prevModesGet = rpc.modesGet;
  const prevModesSet = rpc.modesSet;
  const prevMemoryGet = rpc.memoryGet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  let lastModesSet = null;
  rpc.modesGet = async () => ({
    projectAvailable: false,
    orchestratorEnabled: true,
    orchestratorConfigured: true,
    orchestratorSummary: "plan: anthropic/claude",
    codingEnabled: false,
    modes: [{ slot: "agent" }],
    subagents: [{ slot: "coding" }],
    activeModels: [],
  });
  rpc.modesSet = async (params) => {
    lastModesSet = params;
    return { ok: true };
  };
  rpc.memoryGet = async () => ({
    projectAvailable: false,
    readOnly: false,
    usage: [],
    entries: [],
    constraints: [],
  });

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.modesGet = prevModesGet;
    rpc.modesSet = prevModesSet;
    rpc.memoryGet = prevMemoryGet;
  });

  const container = new FakeElement("div");
  await renderModesAndSubagentsTab(container, "sess-chat-scope", "subagents");

  // Even when projectAvailable is false, Chat and Global scope buttons are shown with Chat active.
  const scopeBtns = container.findAll((n) => n.className.includes("sag-prov-scope-btn"));
  assert.deepEqual(
    scopeBtns.map((b) => [b.textContent, b.getAttribute("aria-pressed")]),
    [
      ["Chat", "true"],
      ["Global", "false"],
    ],
  );

  const codingSwitch = container
    .findAll((n) => n.id === "sag-sub-coding" || n.attrs?.id === "sag-sub-coding")
    .at(0);
  assert.ok(codingSwitch, "expected coding subagent switch");
  codingSwitch.checked = true;
  codingSwitch.dispatchEvent({ type: "change" });
  await flushMicrotasks();

  assert.deepEqual(lastModesSet, {
    sessionId: "sess-chat-scope",
    target: "subagents_enabled",
    slot: "coding",
    enabled: true,
    scope: "chat",
  });
});
