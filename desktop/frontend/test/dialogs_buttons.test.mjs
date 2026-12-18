import assert from "node:assert/strict";
import test from "node:test";
import { DialogController } from "../src/dialogs.ts";
import { isBranchPopoverOpen, openBranchPopover } from "../src/branch_popover.ts";
import { openRowMenu } from "../src/rowmenu.ts";
import { renderMCPAndToolsTab } from "../src/dialogs_mcp_tools.ts";
import { renderModelsSettingsTab } from "../src/dialogs_models_modes.ts";
import {
  renderHooksSettingsTab,
  renderPromptsAndMemoryTab,
} from "../src/dialogs_prompts_hooks.ts";
import {
  openProviderConfigModal,
  resolveScopedSystemPromptPreset,
} from "../src/dialogs_provider_modals.ts";
import { renderOnboardingBody } from "../src/dialogs_providers.ts";
import { renderGeneralSettingsTab } from "../src/dialogs_settings_general.ts";
import { rpc } from "../src/rpc.ts";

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
    this.selected = false;
    this.scrollTop = 0;
    this.attrs = {};
    this.style = {};
    this.dataset = {};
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
  get childNodes() {
    return this.children;
  }
  get firstChild() {
    return this.children[0] ?? null;
  }
  get childElementCount() {
    return this.children.length;
  }
  get isConnected() {
    let cur = this;
    while (cur.parentNode) cur = cur.parentNode;
    return cur.tagName === "BODY";
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k === "value") this.value = String(v);
    if (k === "type") this.type = String(v);
    if (k === "disabled") this.disabled = true;
    if (k === "selected") {
      this.selected = true;
      if (this.parentNode?.tagName === "SELECT") {
        this.parentNode.value = this.value;
      }
    }
  }
  getAttribute(k) {
    return this.attrs[k] ?? null;
  }
  removeAttribute(k) {
    delete this.attrs[k];
  }
  appendChild(child) {
    if (child && typeof child === "object") {
      if (child.tagName === "#FRAGMENT") {
        for (const c of [...child.children]) {
          this.appendChild(c);
        }
        child.children = [];
        return child;
      }
      child.parentNode = this;
      if (this.tagName === "SELECT" && child.tagName === "OPTION") {
        if (child.selected || child.attrs?.selected !== undefined || this.children.length === 0) {
          this.value = child.value;
        }
      }
    }
    this.children.push(child);
    return child;
  }
  insertBefore(child, ref) {
    const existing = this.children.indexOf(child);
    if (existing >= 0) this.children.splice(existing, 1);
    if (child && typeof child === "object") child.parentNode = this;
    if (!ref) {
      this.children.push(child);
      return child;
    }
    const idx = this.children.indexOf(ref);
    if (idx < 0) this.children.push(child);
    else this.children.splice(idx, 0, child);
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
  addEventListener(type, fn, opts) {
    const list = this.listeners.get(type) ?? [];
    list.push({ fn, once: Boolean(opts && opts.once) });
    this.listeners.set(type, list);
  }
  dispatchEvent(ev) {
    const event = {
      target: this,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true;
      },
      stopPropagation() {},
      ...ev,
    };
    const list = [...(this.listeners.get(event.type) ?? [])];
    for (const entry of list) {
      if (entry.once) {
        const cur = this.listeners.get(event.type);
        const i = cur?.indexOf(entry) ?? -1;
        if (i >= 0) cur.splice(i, 1);
      }
      entry.fn(event);
    }
  }
  click() {
    if (this.disabled) return;
    this.dispatchEvent({ type: "click" });
  }
  focus() {}
  getBoundingClientRect() {
    return { left: 10, top: 10, right: 110, bottom: 30, width: 100, height: 20 };
  }
  scrollIntoView() {}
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

async function flushMicrotasks(turns = 16) {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function installFakeDOM(t, { windowMode = "all" } = {}) {
  const prevDoc = globalThis.document;
  const prevWin = globalThis.window;
  const body = new FakeElement("body");
  const intervals = new Map();
  let nextTimerId = 1;
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createElementNS: (_ns, tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
    createDocumentFragment: () => new FakeElement("#fragment"),
    addEventListener: () => {},
    removeEventListener: () => {},
    querySelectorAll: () => [],
    querySelector: (sel) => {
      if (sel === "[data-window-mode]") {
        return { getAttribute: () => windowMode };
      }
      return null;
    },
  };
  globalThis.window = {
    innerWidth: 1024,
    innerHeight: 768,
    addEventListener: () => {},
    removeEventListener: () => {},
    setInterval: (fn) => {
      const id = nextTimerId++;
      intervals.set(id, fn);
      return id;
    },
    clearInterval: (id) => {
      intervals.delete(id);
    },
  };
  t.after(() => {
    globalThis.document = prevDoc;
    globalThis.window = prevWin;
  });
  return { body, intervals };
}

test("BgProc polling patches rows in place, guards stale output PIDs, queues pendingRefresh, and preserves unchanged log DOM", async (t) => {
  const { body, intervals } = installFakeDOM(t);
  const prevList = rpc.bgProcList;
  const prevOutput = rpc.bgProcOutput;
  const prevKill = rpc.bgProcKill;

  let procs = [
    { pid: 101, command: "npm run dev", status: "running", exitCode: 0, startedAt: "2026-12-14T10:00:00Z" },
    { pid: 202, command: "tail -f app.log", status: "running", exitCode: 0, startedAt: "2026-12-14T10:01:00Z" },
  ];
  const outputGates = [];
  const killGate = deferred();

  rpc.bgProcList = async () => ({ processes: procs.map((p) => ({ ...p })) });
  rpc.bgProcOutput = (_sid, pid) => {
    const g = deferred();
    outputGates.push({ pid, gate: g });
    return g.promise;
  };
  rpc.bgProcKill = () => killGate.promise;

  t.after(() => {
    rpc.bgProcList = prevList;
    rpc.bgProcOutput = prevOutput;
    rpc.bgProcKill = prevKill;
  });

  const dc = new DialogController();
  dc.bindWorkspace({
    getActiveSession: () => ({ handle: { sessionId: "s1", root: "/repo" } }),
    noteBgProcs: () => {},
  });

  dc.open("bgproc");
  await flushMicrotasks();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  const logsButtonsBefore = dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Logs");
  const killButtonsBefore = dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Kill");
  assert.equal(logsButtonsBefore.length, 2);
  assert.equal(killButtonsBefore.length, 2);

  // Trigger a 2s poll tick; DOM nodes for Logs and Kill buttons must stay identical.
  const tickFn = Array.from(intervals.values())[0];
  assert.ok(tickFn, "expected active poll interval");
  tickFn();
  await flushMicrotasks();

  const logsButtonsAfter = dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Logs");
  const killButtonsAfter = dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Kill");
  assert.strictEqual(logsButtonsAfter[0], logsButtonsBefore[0], "Logs button DOM node must survive poll");
  assert.strictEqual(killButtonsAfter[0], killButtonsBefore[0], "Kill button DOM node must survive poll");

  // Click Logs on PID 101; while bgProcOutput(101) is in flight, click Logs on PID 202.
  logsButtonsBefore[0].click();
  await flushMicrotasks();
  assert.equal(outputGates.length, 1);
  assert.equal(outputGates[0].pid, 101);

  // Switching to PID 202 while pollInFlight is true must queue a pendingRefresh.
  logsButtonsBefore[1].click();
  await flushMicrotasks();

  // Resolve stale PID 101 output: must NOT render PID 101 output because selectedPid is now 202!
  outputGates[0].gate.resolve({ output: "output-from-101" });
  await flushMicrotasks();
  assert.equal(
    dlg.findAll((n) => n.textContent.includes("Tail Log: PID 101")).length,
    0,
    "stale PID 101 output must be skipped",
  );

  // Follow-up pendingRefresh should have requested PID 202 output automatically.
  assert.equal(outputGates.length, 2);
  assert.equal(outputGates[1].pid, 202);
  outputGates[1].gate.resolve({ output: "\x1b[32mline-202\x1b[0m" });
  await flushMicrotasks();

  const pre = dlg.findAll((n) => n.tagName === "PRE").at(0);
  assert.ok(pre);
  const firstChildRef = pre.children[0];
  assert.ok(firstChildRef);

  // Poll again with identical PID 202 output: <pre> children must NOT be replaced.
  tickFn();
  await flushMicrotasks();
  assert.equal(outputGates.length, 3);
  outputGates[2].gate.resolve({ output: "\x1b[32mline-202\x1b[0m" });
  await flushMicrotasks();
  assert.strictEqual(pre.children[0], firstChildRef, "unchanged output must not re-render ANSI DOM");

  // Kill button disables while in flight and re-enables on error.
  killButtonsBefore[0].click();
  assert.equal(killButtonsBefore[0].disabled, true);
  killGate.reject(new Error("permission denied"));
  await flushMicrotasks();
  assert.equal(killButtonsBefore[0].disabled, false);

  dc.close();
});

test("DialogController.open guards async errors and stale openSeq, and filters sessions in project windows", async (t) => {
  const { body } = installFakeDOM(t, { windowMode: "project" });
  const prevModelsList = rpc.modelsList;
  const prevSessionList = rpc.sessionList;

  const slowModels = deferred();
  rpc.modelsList = () => slowModels.promise;
  rpc.sessionList = async () => ({ sessions: [], checkpoints: [] });

  t.after(() => {
    rpc.modelsList = prevModelsList;
    rpc.sessionList = prevSessionList;
  });

  const dc = new DialogController();
  dc.bindWorkspace({
    getActiveSession: () => ({ handle: { sessionId: "s-proj", root: "/proj-a" } }),
    getActiveRoot: () => "/proj-a",
    getActiveHostId: () => "ssh1",
    refreshLists: async () => {},
    getSessionSummaries: () => [
      { sessionId: "s-proj", title: "In Scope", root: "/proj-a", hostId: "ssh1", live: true },
      { sessionId: "s-other", title: "Other Project", root: "/proj-b", hostId: "ssh1", live: true },
    ],
  });

  // 1. Open model-picker (slow), then immediately open sessions: stale modelsList must not overwrite sessions.
  dc.open("model-picker");
  dc.open("sessions");
  await flushMicrotasks();
  slowModels.resolve({
    projectAvailable: false,
    currentProviderId: "p",
    currentModel: "m",
    models: [{ providerId: "p", displayId: "p", displayName: "P", model: "m" }],
  });
  await flushMicrotasks();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  assert.equal(
    dlg.findAll((n) => n.textContent === "In Scope").length,
    1,
    "project-scoped session should be visible",
  );
  assert.equal(
    dlg.findAll((n) => n.textContent === "Other Project").length,
    0,
    "out-of-scope session must be filtered in project window",
  );

  // 2. Rejected async open renders alert-danger instead of blank body.
  rpc.modelsList = async () => {
    throw new Error("daemon offline");
  };
  dc.open("model-picker");
  await flushMicrotasks();
  assert.equal(
    dlg.findAll((n) => n.className.includes("alert-danger") && n.textContent.includes("daemon offline")).length,
    1,
  );
  dc.close();
});

test("General Settings passes hostId in global scope and falls back to local global when remote host is offline", async (t) => {
  const { body } = installFakeDOM(t);
  const prevGet = rpc.settingsGet;
  const prevSet = rpc.settingsSet;

  const getCalls = [];
  const setCalls = [];
  let failRemote = false;

  rpc.settingsGet = async (scope, root, hostId = "") => {
    getCalls.push({ scope, root, hostId });
    if (failRemote && hostId) {
      throw new Error("connection refused");
    }
    return {
      version: 1,
      projectAvailable: !failRemote,
      rows: [
        { label: "Agent", kind: "header" },
        {
          key: "sagittarius.autoApprove",
          label: "Auto Approve",
          kind: "bool",
          value: "false",
          defaultValue: "false",
          definedHere: false,
        },
      ],
    };
  };
  rpc.settingsSet = async (params) => {
    setCalls.push(params);
    return { version: 2 };
  };

  t.after(() => {
    rpc.settingsGet = prevGet;
    rpc.settingsSet = prevSet;
  });

  const c1 = new FakeElement("div");
  body.appendChild(c1);
  await renderGeneralSettingsTab(c1, "s1", { root: "/remote/app", hostId: "vm-1" });
  assert.deepEqual(getCalls[0], { scope: "global", root: "/remote/app", hostId: "vm-1" });

  const sw = c1.findAll((n) => n.id === "set-sagittarius-autoApprove").at(0);
  assert.ok(sw);
  sw.checked = true;
  sw.dispatchEvent({ type: "change" });
  await flushMicrotasks();
  assert.equal(setCalls.length, 1);
  assert.equal(setCalls[0].scope, "global");
  assert.equal(setCalls[0].hostId, "vm-1");

  // Offline remote host falls back to local global ("") with a warning banner.
  failRemote = true;
  getCalls.length = 0;
  const c2 = new FakeElement("div");
  body.appendChild(c2);
  await renderGeneralSettingsTab(c2, "s1", { root: "/remote/app", hostId: "vm-1" });
  assert.deepEqual(getCalls, [
    { scope: "global", root: "/remote/app", hostId: "vm-1" },
    { scope: "global", root: "", hostId: "" },
  ]);
  assert.ok(
    c2.findAll((n) => n.className.includes("alert-warning") && n.textContent.includes("vm-1")).length === 1,
    "expected offline warning banner",
  );
});

test("MCP server edit passes originalScope when switching Global <-> Project without rename", async (t) => {
  const { body } = installFakeDOM(t);
  const prevList = rpc.mcpList;
  const prevSave = rpc.mcpSave;

  const saveCalls = [];
  rpc.mcpList = async () => ({
    projectAvailable: true,
    servers: [
      {
        name: "fs",
        transport: "stdio",
        scope: "global",
        editable: true,
        connected: true,
        toolCount: 2,
        form: { name: "fs", transport: "stdio", command: "npx" },
      },
    ],
  });
  rpc.mcpSave = async (params) => {
    saveCalls.push(params);
  };

  t.after(() => {
    rpc.mcpList = prevList;
    rpc.mcpSave = prevSave;
  });

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderMCPAndToolsTab(container, "s1", "mcp", () => {});

  const editBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Edit")
    .at(0);
  assert.ok(editBtn);
  editBtn.click();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  const projectBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Project")
    .at(0);
  assert.ok(projectBtn);
  projectBtn.click();

  const saveBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save Server")
    .at(0);
  assert.ok(saveBtn);
  saveBtn.click();
  await flushMicrotasks();

  assert.equal(saveCalls.length, 1);
  assert.equal(saveCalls[0].originalName, "fs");
  assert.equal(saveCalls[0].originalScope, "global");
  assert.equal(saveCalls[0].scope, "project");
});

test("Provider modals: Test Connection saves dirty inputs, Vertex Clear SA Key confirms & preserves drafts, Custom validates Base URL, scoped preset resolves cleanly", async (t) => {
  const { body } = installFakeDOM(t);
  const prevList = rpc.providersList;
  const prevSetting = rpc.providersSetting;
  const prevSecret = rpc.providersSecret;
  const prevTest = rpc.providersTest;
  const prevSaveCustom = rpc.providersSaveCustom;
  const prevOnboardingPrepare = rpc.onboardingPrepare;
  const prevDiscover = rpc.providersDiscover;

  const calls = [];
  const vertexProvider = {
    id: "gemini-vertex",
    displayId: "vertex",
    displayName: "Vertex AI",
    wireFormat: "gemini",
    isCustom: false,
    isActive: false,
    credentialStatus: "stored",
    globalSettings: { project: "old-proj", location: "global" },
    effectiveSettings: { project: "old-proj", location: "global" },
    validSettingKeys: ["project", "location", "credentialsFile", "personality"],
  };
  const customProvider = {
    id: "local-vllm",
    displayId: "local-vllm",
    displayName: "Local vLLM",
    wireFormat: "openai-chat",
    isCustom: true,
    isActive: false,
    customDef: { displayName: "Local vLLM", baseUrl: "http://localhost:8000/v1", wireFormat: "openai-chat" },
    globalSettings: {},
    effectiveSettings: {},
    validSettingKeys: ["baseUrl"],
  };

  rpc.providersList = async () => ({
    projectAvailable: true,
    providers: [vertexProvider, customProvider],
    presets: [],
    promptPresets: [
      { id: "programmer", label: "Programmer", personality: "programmer", variant: "full" },
      { id: "sysadmin-lite", label: "Sysadmin Lite", personality: "sysadmin", variant: "lite" },
    ],
  });
  rpc.providersSetting = async (p) => {
    calls.push({ fn: "setting", ...p });
    return { ok: true };
  };
  rpc.providersSecret = async (p) => {
    calls.push({ fn: "secret", ...p });
    return { ok: true };
  };
  rpc.providersTest = async (_sid, pid) => {
    calls.push({ fn: "test", pid });
    return { summary: "Connected OK" };
  };
  rpc.providersSaveCustom = async (p) => {
    calls.push({ fn: "saveCustom", ...p });
    return { providerId: p.providerId ?? "" };
  };

  t.after(() => {
    rpc.providersList = prevList;
    rpc.providersSetting = prevSetting;
    rpc.providersSecret = prevSecret;
    rpc.providersTest = prevTest;
    rpc.providersSaveCustom = prevSaveCustom;
    rpc.onboardingPrepare = prevOnboardingPrepare;
    rpc.providersDiscover = prevDiscover;
  });

  // 1. Scoped preset resolution.
  const presets = [
    { id: "programmer", label: "Programmer", personality: "programmer", variant: "full" },
    { id: "sysadmin-lite", label: "Sysadmin Lite", personality: "sysadmin", variant: "lite" },
  ];
  assert.equal(resolveScopedSystemPromptPreset({}, presets), "");
  assert.equal(
    resolveScopedSystemPromptPreset({ personality: "sysadmin", promptMode: "lite" }, presets),
    "sysadmin-lite",
  );

  // 2. Vertex AI: dirty project + Test Connection saves before testing without switching tabs.
  const ws = { notifyProvidersChanged: async () => {} };
  await openProviderConfigModal({
    sessionId: "s1",
    providerId: "gemini-vertex",
    initialScope: "global",
    projectAvailable: true,
    promptPresets: presets,
    workspace: ws,
    initialTab: "connection",
    onChanged: async () => {},
  });

  const vtxDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const vtxProj = vtxDlg.findAll((n) => n.id === "conn-vtx-project").at(0);
  const vtxTestBtn = vtxDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Test Connection")
    .at(0);
  vtxProj.value = "new-proj";
  vtxTestBtn.click();
  await flushMicrotasks();

  assert.equal(calls[0]?.fn, "setting");
  assert.equal(calls[0]?.key, "project");
  assert.equal(calls[0]?.value, "new-proj");
  assert.equal(calls[1]?.fn, "test");

  // 3. Vertex Clear Stored SA Key confirms and preserves unsaved text draft in locationInp.
  const vtxLoc = vtxDlg.findAll((n) => n.id === "conn-vtx-location").at(0);
  vtxLoc.value = "us-west1";
  const clearSaBtn = vtxDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Clear Stored SA Key")
    .at(0);
  assert.equal(clearSaBtn.disabled, false);
  clearSaBtn.click();
  const confirmDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const confirmClearBtn = confirmDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Clear Key")
    .at(0);
  assert.ok(confirmClearBtn);
  confirmClearBtn.click();
  await flushMicrotasks();

  assert.equal(clearSaBtn.disabled, true);
  assert.equal(vtxLoc.value, "us-west1", "clearing SA key must preserve unsaved text inputs");
  vtxDlg.close();

  // 4. Custom provider blocks empty Endpoint Base URL.
  calls.length = 0;
  await openProviderConfigModal({
    sessionId: "s1",
    providerId: "local-vllm",
    initialScope: "global",
    projectAvailable: true,
    promptPresets: presets,
    workspace: ws,
    initialTab: "connection",
    onChanged: async () => {},
  });
  const custDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const urlInp = custDlg.findAll((n) => n.id === "conn-cust-url").at(0);
  const saveCustBtn = custDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save Connection")
    .at(0);
  urlInp.value = "   ";
  saveCustBtn.click();
  await flushMicrotasks();
  assert.equal(calls.length, 0, "empty Base URL must not call providersSaveCustom");
  assert.ok(
    custDlg.findAll((n) => n.textContent.includes("Endpoint Base URL is required.")).length === 1,
  );
  custDlg.close();

  // 5. Onboarding disables kindSelect while prepare + discover run.
  const prepGate = deferred();
  rpc.onboardingPrepare = () => prepGate.promise;
  rpc.providersDiscover = async () => ({ models: ["gemini-2.5-pro"] });
  const onbContainer = new FakeElement("div");
  body.appendChild(onbContainer);
  await renderOnboardingBody(onbContainer, "s1", ws, () => {});
  const kindSel = onbContainer.findAll((n) => n.id === "onb-kind-select").at(0);
  const connectBtn = onbContainer
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Connect & Discover Models")
    .at(0);
  connectBtn.click();
  assert.equal(kindSel.disabled, true);
  assert.equal(connectBtn.disabled, true);
  prepGate.resolve({ providerId: "gemini-apikey" });
  await flushMicrotasks();
  assert.equal(kindSel.disabled, false);
  assert.equal(connectBtn.disabled, false);
});

test("Models tab confirms switchWarning, surfaces deferred/notice, preserves numeric drafts, and wires unsaved guard", async (t) => {
  const { body } = installFakeDOM(t);
  const prevList = rpc.modelsList;
  const prevSelect = rpc.modelsSelect;
  const prevSetting = rpc.modelsSetting;

  const notices = [];
  let unsavedGuard = null;

  rpc.modelsList = async () => ({
    projectAvailable: false,
    currentProviderId: "p1",
    currentModel: "m1",
    models: [
      {
        providerId: "p1",
        displayId: "p1",
        displayName: "P1",
        model: "m1",
        globalSettings: { temperature: "0.2" },
      },
      {
        providerId: "p1",
        displayId: "p1",
        displayName: "P1",
        model: "m2",
        switchWarning: "Smaller context window",
        globalSettings: {},
      },
    ],
  });
  rpc.modelsSelect = async () => ({
    deferred: true,
    notice: "Context may be compacted.",
    session: { sessionId: "s1" },
  });
  rpc.modelsSetting = async () => {};

  t.after(() => {
    rpc.modelsList = prevList;
    rpc.modelsSelect = prevSelect;
    rpc.modelsSetting = prevSetting;
  });

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderModelsSettingsTab(container, "s1", {
    onNotify: (msg) => notices.push(msg),
    onRegisterUnsavedGuard: (fn) => {
      unsavedGuard = fn;
    },
  });

  // Type an unsaved numeric draft for temperature on m1.
  const tempInp = container.findAll((n) => n.id === "sag-pm-temperature").at(0);
  assert.ok(tempInp);
  assert.equal(unsavedGuard(), false);
  tempInp.value = "0.9";
  tempInp.dispatchEvent({ type: "input" });
  assert.equal(unsavedGuard(), true);

  // Save another field (showThinking dropdown) -> triggers refreshData + renderTuningDetails.
  const showThinkingSel = container.findAll((n) => n.id === "sag-pm-showThinking").at(0);
  assert.ok(showThinkingSel);
  showThinkingSel.value = "true";
  showThinkingSel.dispatchEvent({ type: "change" });
  await flushMicrotasks();

  const tempInpAfter = container.findAll((n) => n.id === "sag-pm-temperature").at(0);
  assert.equal(tempInpAfter.value, "0.9", "unsaved numeric draft must survive refresh");
  assert.equal(unsavedGuard(), true);

  // Click Set Active on m2 (which has switchWarning): must open confirmAction first.
  const setActiveBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Set Active")
    .at(0);
  assert.ok(setActiveBtn);
  setActiveBtn.click();
  const confirmDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(confirmDlg, "expected switchWarning confirmation dialog");
  const switchBtn = confirmDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Switch Model")
    .at(0);
  switchBtn.click();
  await flushMicrotasks();

  assert.ok(
    notices.some(
      (n) => n.includes("Model switch queued for next turn.") && n.includes("Context may be compacted."),
    ),
    `expected deferred + notice flash, got: ${JSON.stringify(notices)}`,
  );
});

test("Memory & Hooks tabs: clear stale compaction preview, preserve failed Add input, pass hook disambiguators, keep Inspect open on cancel", async (t) => {
  const { body } = installFakeDOM(t);
  const prevMemGet = rpc.memoryGet;
  const prevMemMutate = rpc.memoryMutate;
  const prevHooksList = rpc.hooksList;
  const prevHooksMutate = rpc.hooksMutate;

  const hookCalls = [];
  let failAdd = true;

  rpc.memoryGet = async () => ({
    projectAvailable: false,
    readOnly: false,
    usage: [],
    entries: [{ index: 1, scope: "global", text: "Fact 1" }],
    constraints: [],
  });
  rpc.memoryMutate = async (params) => {
    if (params.action === "compactPreview") return { info: "- Compacted Fact 1" };
    if (params.action === "compactApply") throw new Error("stale compaction");
    if (params.action === "add" && failAdd) throw new Error("disk full");
    return { info: "ok" };
  };
  rpc.hooksList = async () => ({
    globalEnabled: true,
    hooks: [
      {
        name: "lint",
        event: "AfterTool",
        source: "project",
        command: "npm run lint",
        trusted: false,
        enabled: true,
      },
      {
        name: "fmt",
        event: "AfterTool",
        source: "global",
        command: "gofmt -w .",
        trusted: true,
        enabled: true,
      },
    ],
  });
  rpc.hooksMutate = async (params) => {
    hookCalls.push(params);
    return { info: "ok" };
  };

  t.after(() => {
    rpc.memoryGet = prevMemGet;
    rpc.memoryMutate = prevMemMutate;
    rpc.hooksList = prevHooksList;
    rpc.hooksMutate = prevHooksMutate;
  });

  // 1. Memory tab: compactPreview -> compactApply error clears pendingCompactPreview.
  const memContainer = new FakeElement("div");
  body.appendChild(memContainer);
  await renderPromptsAndMemoryTab(memContainer, "s1", "memory");

  const compactBtn = memContainer
    .findAll((n) => n.tagName === "BUTTON" && n.textContent.startsWith("Compact"))
    .at(0);
  compactBtn.click();
  await flushMicrotasks();
  assert.equal(
    memContainer.findAll((n) => n.tagName === "PRE" && n.textContent === "- Compacted Fact 1").length,
    1,
  );

  const applyBtn = memContainer
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Apply Compaction")
    .at(0);
  applyBtn.click();
  await flushMicrotasks();
  assert.equal(
    memContainer.findAll((n) => n.tagName === "PRE" && n.textContent === "- Compacted Fact 1").length,
    0,
    "failed compactApply must clear pendingCompactPreview",
  );

  // Failed Add preserves typed input without reloading.
  const memInput = memContainer
    .findAll((n) => n.tagName === "INPUT" && n.attrs.placeholder?.includes("persistent memory"))
    .at(0);
  const addBtn = memContainer
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Add")
    .at(0);
  memInput.value = "Keep my typed fact";
  addBtn.click();
  await flushMicrotasks();
  assert.equal(memInput.value, "Keep my typed fact", "failed Add must not wipe input");
  assert.equal(addBtn.disabled, false);
  assert.ok(
    memContainer.findAll((n) => n.className.includes("alert-danger") && n.textContent.includes("disk full")).length === 1,
  );

  // 2. Hooks tab: Test disabled on untrusted hook, disambiguators passed, Inspect stays open on cancel.
  const hooksContainer = new FakeElement("div");
  body.appendChild(hooksContainer);
  await renderHooksSettingsTab(hooksContainer, "s1");

  const testBtns = hooksContainer.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Test");
  assert.equal(testBtns.length, 2);
  assert.equal(testBtns[0].disabled, true, "untrusted hook Test button must be disabled");
  assert.equal(testBtns[1].disabled, false, "trusted hook Test button must be enabled");

  testBtns[1].click();
  await flushMicrotasks();
  assert.deepEqual(hookCalls[0], {
    sessionId: "s1",
    action: "test",
    name: "fmt",
    event: "AfterTool",
    source: "global",
    command: "gofmt -w .",
  });

  // Open Inspect on untrusted hook, click Trust Hook..., then Cancel -> Inspect modal must stay open.
  const inspectBtn = hooksContainer
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Inspect")
    .at(0);
  inspectBtn.click();
  const inspectDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.equal(inspectDlg.open, true);

  const trustInInspect = inspectDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Trust Hook...")
    .at(0);
  trustInInspect.click();
  const confirmTrustDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  confirmTrustDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Cancel")
    .at(0)
    .click();
  await flushMicrotasks();
  assert.equal(inspectDlg.open, true, "cancelling Trust inside Inspect must keep Inspect open");

  // Confirm Trust inside Inspect -> passes disambiguators and closes Inspect modal.
  trustInInspect.click();
  const confirmTrustDlg2 = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  confirmTrustDlg2
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Trust Hook")
    .at(0)
    .click();
  await flushMicrotasks();
  assert.equal(inspectDlg.open, false, "confirmed Trust inside Inspect must close Inspect");
  assert.deepEqual(hookCalls[1], {
    sessionId: "s1",
    action: "trust",
    name: "lint",
    event: "AfterTool",
    source: "project",
    command: "npm run lint",
  });
});

test("DialogController.open closes active rowmenu and branch_popover, and palette ignores IME composition", async (t) => {
  const { body } = installFakeDOM(t);
  const prevRAF = globalThis.requestAnimationFrame;
  globalThis.requestAnimationFrame = (fn) => {
    fn(0);
    return 0;
  };
  t.after(() => {
    globalThis.requestAnimationFrame = prevRAF;
  });

  const ws = {
    getActiveSession: () => null,
    getOperations: () => [{ command: "/help", description: "Help" }],
    invokeSlashOp: async () => {},
    openDialog: () => {},
  };
  const dc = new DialogController();
  dc.bindWorkspace(ws);

  const anchor = new FakeElement("button");
  body.appendChild(anchor);

  // 1. Open row menu -> DialogController.open closes it.
  openRowMenu(anchor, [{ label: "Rename", onSelect: () => {} }]);
  assert.equal(body.findAll((n) => n.className === "sag-row-menu").length, 1);
  dc.open("command-palette");
  assert.equal(
    body.findAll((n) => n.className === "sag-row-menu").length,
    0,
    "DialogController.open must close active rowmenu",
  );
  dc.close();

  // 2. Open branch popover -> DialogController.open closes it.
  openBranchPopover({
    anchor,
    ref: { kind: "project", root: "/repo" },
    projectLabel: "repo",
    isWorkspaceBusy: () => false,
    getUnsavedFiles: () => [],
    loadBranches: async () => ({ current: "main", branches: [] }),
    checkout: async () => ({ ok: true }),
    onSwitched: () => {},
  });
  assert.equal(isBranchPopoverOpen(), true);
  dc.open("command-palette");
  assert.equal(isBranchPopoverOpen(), false, "DialogController.open must close active branch_popover");

  // 3. Palette filterInput ignores IME composition on Enter / ArrowDown.
  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const filterInp = dlg.findAll((n) => n.tagName === "INPUT").at(0);
  assert.ok(filterInp);
  let imePrevented = false;
  filterInp.dispatchEvent({
    type: "keydown",
    key: "Enter",
    isComposing: true,
    preventDefault() {
      imePrevented = true;
    },
  });
  assert.equal(imePrevented, false, "IME Enter in palette filter must not be intercepted");
  assert.equal(dlg.open, true, "IME Enter must not execute or close palette");
});
