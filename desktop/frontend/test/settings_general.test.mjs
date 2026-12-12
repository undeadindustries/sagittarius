import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  filterGeneralSettings,
  groupSettingsByCategory,
  renderGeneralSettingsTab,
  resolveGeneralProvenance,
  secretHasStoredValue,
  validateSettingInput,
} from "../src/dialogs_settings_general.ts";
import { rpc } from "../src/rpc.ts";

const SAMPLE_ROWS = [
  { label: "Agent", kind: "header" },
  {
    key: "sagittarius.maxToolRounds",
    label: "Max Tool Rounds",
    description: "Maximum tool execution rounds per turn.",
    kind: "int",
    value: "40",
    defaultValue: "25",
    mergedValue: "40",
    definedHere: true,
  },
  {
    key: "sagittarius.autoApprove",
    label: "Auto Approve",
    description: "Skip confirmation prompts for safe actions.",
    kind: "bool",
    defaultValue: "false",
    mergedValue: "false",
    definedHere: false,
  },
  { label: "Empty Section", kind: "header" },
  { label: "Appearance", kind: "header" },
  {
    key: "ui.theme",
    label: "Theme",
    description: "Color theme for the interface.",
    kind: "enum",
    choices: ["dark", "light", "greyscale"],
    defaultValue: "dark",
    mergedValue: "greyscale",
    inherited: true,
    definedHere: false,
    globalOnly: true,
    readOnly: true,
  },
  { label: "Secrets", kind: "header" },
  {
    key: "secrets.braveApiKey",
    label: "Brave Search API Key",
    description: "Write-only credential for web search.",
    kind: "secret",
    statusText: "stored securely",
  },
  {
    key: "secrets.emptyKey",
    label: "Unset API Key",
    description: "Not configured yet.",
    kind: "secret",
    statusText: "not set",
  },
];

test("groupSettingsByCategory groups rows under headers, assigns leading orphans to General, and drops empty sections", () => {
  const groups = groupSettingsByCategory(SAMPLE_ROWS);
  assert.deepEqual(
    groups.map((g) => ({ category: g.category, keys: g.rows.map((r) => r.key) })),
    [
      {
        category: "Agent",
        keys: ["sagittarius.maxToolRounds", "sagittarius.autoApprove"],
      },
      {
        category: "Appearance",
        keys: ["ui.theme"],
      },
      {
        category: "Secrets",
        keys: ["secrets.braveApiKey", "secrets.emptyKey"],
      },
    ],
  );

  // Leading rows without a header fall into General.
  const orphanRows = [
    { key: "a.one", label: "One", kind: "string" },
    { label: "Custom", kind: "header" },
    { key: "b.two", label: "Two", kind: "string" },
  ];
  const orphanGroups = groupSettingsByCategory(orphanRows);
  assert.deepEqual(
    orphanGroups.map((g) => ({ category: g.category, keys: g.rows.map((r) => r.key) })),
    [
      { category: "General", keys: ["a.one"] },
      { category: "Custom", keys: ["b.two"] },
    ],
  );
});

test("filterGeneralSettings excludes headers, supports multi-token queries, and honors onlyModified", () => {
  // All setting rows (excluding headers).
  const all = filterGeneralSettings(SAMPLE_ROWS, "", false);
  assert.equal(all.length, 5);
  assert.ok(all.every((r) => Boolean(r.key)));

  // Query by key, label, and description across multiple tokens.
  const byDesc = filterGeneralSettings(SAMPLE_ROWS, "  execution  ROUNDS ", false);
  assert.deepEqual(
    byDesc.map((r) => r.key),
    ["sagittarius.maxToolRounds"],
  );

  const byKey = filterGeneralSettings(SAMPLE_ROWS, "ui.theme", false);
  assert.deepEqual(
    byKey.map((r) => r.key),
    ["ui.theme"],
  );

  // Modified only includes definedHere rows and configured secrets (excludes "not set").
  const modified = filterGeneralSettings(SAMPLE_ROWS, "", true);
  assert.deepEqual(
    modified.map((r) => r.key),
    ["sagittarius.maxToolRounds", "secrets.braveApiKey"],
  );

  // Combined query + onlyModified.
  const combined = filterGeneralSettings(SAMPLE_ROWS, "brave", true);
  assert.deepEqual(
    combined.map((r) => r.key),
    ["secrets.braveApiKey"],
  );

  const noneMatch = filterGeneralSettings(SAMPLE_ROWS, "autoApprove", true);
  assert.deepEqual(noneMatch, []);
});

test("validateSettingInput enforces strict integers, non-empty secrets, and booleans", () => {
  // int: valid
  assert.deepEqual(validateSettingInput("int", "0"), { ok: true, value: "0" });
  assert.deepEqual(validateSettingInput("int", "  42  "), { ok: true, value: "42" });
  assert.deepEqual(validateSettingInput("int", "-1"), { ok: true, value: "-1" });

  // int: invalid
  for (const bad of ["", "   ", "3.14", "12px", "1e5", "--1", "+10", "99999999999999999999"]) {
    const res = validateSettingInput("int", bad);
    assert.equal(res.ok, false, `expected int validation to reject ${JSON.stringify(bad)}`);
  }

  // secret
  assert.deepEqual(validateSettingInput("secret", "  sk-test-123  "), {
    ok: true,
    value: "sk-test-123",
  });
  assert.equal(validateSettingInput("secret", "").ok, false);
  assert.equal(validateSettingInput("secret", "   \t  ").ok, false);

  // bool
  assert.deepEqual(validateSettingInput("bool", " TRUE "), { ok: true, value: "true" });
  assert.deepEqual(validateSettingInput("boolean", "false"), { ok: true, value: "false" });
  assert.equal(validateSettingInput("bool", "yes").ok, false);

  // string / enum pass through untouched
  assert.deepEqual(validateSettingInput("string", "hello world"), {
    ok: true,
    value: "hello world",
  });
  assert.deepEqual(validateSettingInput("enum", "greyscale"), {
    ok: true,
    value: "greyscale",
  });
});

test("resolveGeneralProvenance handles global, project, shadowed, inherited, default, global-only, and secret states", () => {
  // Global scope: defined here
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "int", value: "40", defaultValue: "25", definedHere: true },
      "global",
    ),
    { badge: "Set in global", tone: "scope" },
  );

  // Global scope: default
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "int", defaultValue: "25", definedHere: false },
      "global",
    ),
    { badge: "Default", tone: "default" },
  );

  // Global scope: shadowed by project
  assert.deepEqual(
    resolveGeneralProvenance(
      {
        key: "k",
        label: "K",
        kind: "int",
        value: "25",
        defaultValue: "25",
        mergedValue: "50",
        definedHere: true,
      },
      "global",
    ),
    { badge: "Shadowed by project", tone: "shadowed", detail: "Project value: 50" },
  );

  // Project scope: defined here
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "string", value: "proj", definedHere: true },
      "project",
    ),
    { badge: "Set in project", tone: "scope" },
  );

  // Project scope: inherited from global
  assert.deepEqual(
    resolveGeneralProvenance(
      {
        key: "k",
        label: "K",
        kind: "string",
        mergedValue: "global-val",
        inherited: true,
        definedHere: false,
      },
      "project",
    ),
    { badge: "Inherited from global", tone: "inherited", detail: "global-val" },
  );

  // Project scope: default
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "bool", defaultValue: "false", definedHere: false },
      "project",
    ),
    { badge: "Default", tone: "default" },
  );

  // Project scope: globalOnly with effective value
  assert.deepEqual(
    resolveGeneralProvenance(
      {
        key: "ui.theme",
        label: "Theme",
        kind: "enum",
        mergedValue: "greyscale",
        globalOnly: true,
        readOnly: true,
      },
      "project",
    ),
    { badge: "Global only", tone: "global-only", detail: "Effective: greyscale" },
  );

  // Project scope: globalOnly without any effective value omits detail
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "ui.custom", label: "Custom", kind: "string", globalOnly: true },
      "project",
    ),
    { badge: "Global only", tone: "global-only" },
  );

  // Global scope: readOnly
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "sys.info", label: "Info", kind: "string", readOnly: true },
      "global",
    ),
    { badge: "Read-only", tone: "default" },
  );

  // Secret states
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "secrets.braveApiKey", label: "Brave", kind: "secret", statusText: "not set" },
      "global",
    ),
    { badge: "Not set", tone: "default" },
  );
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "secrets.braveApiKey", label: "Brave", kind: "secret", statusText: "stored securely" },
      "global",
    ),
    { badge: "stored securely", tone: "scope" },
  );
});

test("secretHasStoredValue distinguishes stored secrets from unset and env-only states", () => {
  assert.equal(
    secretHasStoredValue({ key: "k", label: "K", kind: "secret", statusText: "stored securely" }),
    true,
  );
  assert.equal(
    secretHasStoredValue({
      key: "k",
      label: "K",
      kind: "secret",
      statusText: "set via BRAVE_API_KEY (env wins; a stored key is ignored)",
    }),
    true,
  );
  assert.equal(
    secretHasStoredValue({ key: "k", label: "K", kind: "secret", statusText: "not set" }),
    false,
  );
  assert.equal(
    secretHasStoredValue({
      key: "k",
      label: "K",
      kind: "secret",
      statusText: "set via BRAVE_API_KEY",
    }),
    false,
  );
  assert.equal(
    secretHasStoredValue({
      key: "k",
      label: "K",
      kind: "secret",
      statusText: "unknown (secure storage unreadable)",
    }),
    false,
  );
  assert.equal(
    secretHasStoredValue({ key: "k", label: "K", kind: "string", statusText: "stored securely" }),
    false,
  );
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
    const event = { target: this, preventDefault() {}, stopPropagation() {}, ...ev };
    for (const fn of this.listeners.get(event.type) ?? []) {
      fn(event);
    }
  }
  click() {
    if (this.disabled) return;
    this.dispatchEvent({ type: "click" });
  }
  focus() {}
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

async function flushMicrotasks(turns = 10) {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
}

function makeDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

test("refreshRowInPlace aborts if scope changes while settingsGet is in flight", async (t) => {
  const prevDoc = globalThis.document;
  const prevSettingsGet = rpc.settingsGet;
  const prevSettingsSet = rpc.settingsSet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  const globalRowsInitial = [
    { label: "Agent", kind: "header" },
    {
      key: "sagittarius.autoApprove",
      label: "Auto Approve",
      kind: "bool",
      value: "false",
      defaultValue: "false",
      mergedValue: "false",
      definedHere: false,
    },
  ];
  const globalRowsStaleAfterWrite = [
    { label: "Agent", kind: "header" },
    {
      key: "sagittarius.autoApprove",
      label: "Auto Approve",
      kind: "bool",
      value: "true",
      defaultValue: "false",
      mergedValue: "true",
      definedHere: true,
    },
  ];
  const projectRows = [
    { label: "Agent", kind: "header" },
    {
      key: "sagittarius.autoApprove",
      label: "Auto Approve",
      kind: "bool",
      value: "false",
      defaultValue: "false",
      mergedValue: "false",
      definedHere: true,
    },
  ];

  let globalGetCount = 0;
  const staleGlobalRefresh = makeDeferred();
  const setCalls = [];

  rpc.settingsGet = async (scope) => {
    if (scope === "global") {
      globalGetCount += 1;
      if (globalGetCount === 1) {
        return { version: 1, projectAvailable: true, rows: globalRowsInitial };
      }
      // Second global get is refreshRowInPlace; hold it in flight across scope switch.
      return staleGlobalRefresh.promise;
    }
    return { version: 99, projectAvailable: true, rows: projectRows };
  };

  rpc.settingsSet = async (params) => {
    setCalls.push(params);
    if (params.scope === "global") {
      return { version: 2 };
    }
    // Keep project write's refresh aborted? No, just fail cleanly or resolve; avoid status timer by rejecting after capture.
    throw new Error("stop-after-capture");
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.settingsGet = prevSettingsGet;
    rpc.settingsSet = prevSettingsSet;
  });

  const container = new FakeElement("div");
  await renderGeneralSettingsTab(container, "sess-1", { root: "/repo" });

  // Toggle bool in Global scope -> starts settingsSet -> starts refreshRowInPlace settingsGet("global").
  const globalCheckbox = container.findAll((n) => n.id === "set-sagittarius-autoApprove").at(0);
  assert.ok(globalCheckbox);
  globalCheckbox.checked = true;
  globalCheckbox.dispatchEvent({ type: "change" });
  await flushMicrotasks();
  assert.equal(globalGetCount, 2, "expected refreshRowInPlace to start stale global settingsGet");

  // Switch to Project scope while stale global settingsGet is still in flight.
  const projectBtn = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Project").at(0);
  assert.ok(projectBtn);
  projectBtn.click();
  await flushMicrotasks();
  assert.equal(projectBtn.getAttribute("aria-pressed"), "true");

  // Now resolve the stale global settingsGet response.
  staleGlobalRefresh.resolve({
    version: 2,
    projectAvailable: true,
    rows: globalRowsStaleAfterWrite,
  });
  await flushMicrotasks();

  // Project scope state, badge, and version (99) must remain intact!
  assert.equal(projectBtn.getAttribute("aria-pressed"), "true");
  const badges = container.findAll((n) => n.tagName === "SPAN" && n.textContent === "Set in project");
  assert.equal(badges.length, 1, "stale global refresh must not overwrite project provenance badge");

  const projectCheckbox = container.findAll((n) => n.id === "set-sagittarius-autoApprove").at(0);
  assert.ok(projectCheckbox);
  assert.equal(projectCheckbox.checked, false, "stale global refresh must not overwrite project checkbox");

  // Trigger a write in Project scope and verify ifVersion is still 99 (not overwritten to 2).
  projectCheckbox.checked = true;
  projectCheckbox.dispatchEvent({ type: "change" });
  await flushMicrotasks();
  assert.equal(setCalls.length, 2);
  assert.equal(setCalls[1].scope, "project");
  assert.equal(setCalls[1].ifVersion, 99);
});

test("switching scope with unsaved drafts prompts via confirmAction on Project, Global, and Switch to Global", async (t) => {
  const prevDoc = globalThis.document;
  const prevSettingsGet = rpc.settingsGet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  const getCalls = [];
  rpc.settingsGet = async (scope) => {
    getCalls.push(scope);
    if (scope === "global") {
      return {
        version: 1,
        projectAvailable: true,
        rows: [
          { label: "Agent", kind: "header" },
          {
            key: "sagittarius.maxToolRounds",
            label: "Max Tool Rounds",
            kind: "int",
            value: "25",
            defaultValue: "25",
            definedHere: false,
          },
        ],
      };
    }
    return {
      version: 5,
      projectAvailable: true,
      rows: [
        { label: "Agent", kind: "header" },
        {
          key: "sagittarius.maxToolRounds",
          label: "Max Tool Rounds",
          kind: "int",
          value: "30",
          defaultValue: "25",
          definedHere: true,
        },
        {
          key: "ui.theme",
          label: "Theme",
          kind: "enum",
          choices: ["dark", "light"],
          mergedValue: "dark",
          globalOnly: true,
          readOnly: true,
        },
      ],
    };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.settingsGet = prevSettingsGet;
  });

  const container = new FakeElement("div");
  await renderGeneralSettingsTab(container, "sess-1", { root: "/repo" });
  assert.deepEqual(getCalls, ["global"]);

  const globalBtn = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Global").at(0);
  const projectBtn = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Project").at(0);

  // Make an unsaved edit in Global scope.
  const globalInput = container.findAll((n) => n.id === "set-sagittarius-maxToolRounds").at(0);
  assert.ok(globalInput);
  globalInput.value = "42";
  globalInput.dispatchEvent({ type: "input" });

  // 1. Clicking Project opens confirmAction; clicking Cancel aborts scope switch and keeps draft.
  projectBtn.click();
  let confirmDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(confirmDlg, "expected confirm dialog when switching to Project with dirty draft");
  assert.ok(
    confirmDlg.findAll((n) => n.textContent === "Discard unsaved changes?").length === 1,
  );
  const cancelBtn1 = confirmDlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Cancel").at(0);
  cancelBtn1.click();
  await flushMicrotasks();

  assert.equal(globalBtn.getAttribute("aria-pressed"), "true", "Cancel must keep Global scope");
  assert.deepEqual(getCalls, ["global"], "Cancel must not fetch Project settings");
  assert.equal(globalInput.value, "42", "Cancel must preserve unsaved draft");

  // 2. Clicking Project and confirming Discard switches to Project scope.
  projectBtn.click();
  confirmDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(confirmDlg);
  const discardBtn1 = confirmDlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Discard").at(0);
  discardBtn1.click();
  await flushMicrotasks();

  assert.equal(projectBtn.getAttribute("aria-pressed"), "true");
  assert.deepEqual(getCalls, ["global", "project"]);

  // 3. Make an unsaved edit in Project scope and click "Switch to Global" on global-only row.
  const projInput = container.findAll((n) => n.id === "set-sagittarius-maxToolRounds").at(0);
  assert.ok(projInput);
  projInput.value = "99";
  projInput.dispatchEvent({ type: "input" });

  const switchToGlobalBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Switch to Global")
    .at(0);
  assert.ok(switchToGlobalBtn, "expected Switch to Global link on global-only row");
  switchToGlobalBtn.click();

  confirmDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(confirmDlg, "expected confirm dialog on Switch to Global with dirty draft");
  confirmDlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Cancel").at(0).click();
  await flushMicrotasks();
  assert.equal(projectBtn.getAttribute("aria-pressed"), "true", "Cancel on Switch to Global must keep Project");
  assert.equal(projInput.value, "99");

  // 4. Clicking Global header button with dirty draft prompts; confirming Discard switches to Global.
  globalBtn.click();
  confirmDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(confirmDlg, "expected confirm dialog on Global button with dirty draft");
  confirmDlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Discard").at(0).click();
  await flushMicrotasks();

  assert.equal(globalBtn.getAttribute("aria-pressed"), "true");
  assert.deepEqual(getCalls, ["global", "project", "global"]);
});

test("dialogs_settings_general.ts adheres to CSP, em-dash, and safe-DOM rules", () => {
  const src = readFileSync(new URL("../src/dialogs_settings_general.ts", import.meta.url), "utf8");
  assert.ok(!src.includes("\u2014"), "dialogs_settings_general.ts must not contain em dashes");
  assert.ok(!src.includes("innerHTML"), "dialogs_settings_general.ts must not use innerHTML");
  assert.ok(!/:\s*any\b/.test(src), "dialogs_settings_general.ts must not use any");
});
