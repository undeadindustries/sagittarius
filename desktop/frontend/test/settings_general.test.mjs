import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  confirmDirectoryOverrideChange,
  filterGeneralSettings,
  filterRowsForSurface,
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
  contains(node) {
    let cur = node;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentNode ?? null;
    }
    return false;
  }
  click() {
    if (this.disabled) return;
    this.dispatchEvent({ type: "click" });
  }
  focus(opts) {
    this.lastFocusOpts = opts;
    if (globalThis.document) {
      globalThis.document.activeElement = this;
    }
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

test("confirmDirectoryOverrideChange returns confirmation copy for paths overrides and null for other keys", () => {
  assert.equal(
    confirmDirectoryOverrideChange(
      "sagittarius.maxToolRounds",
      "global",
      "50",
      "~/.sagittarius",
      ".sagittarius",
      false,
    ),
    null,
  );
  assert.equal(
    confirmDirectoryOverrideChange("ui.theme", "project", "light", "~/.sagittarius", ".sagittarius", true),
    null,
  );

  const globalSave = confirmDirectoryOverrideChange(
    "paths.globalDir",
    "global",
    "~/.agent",
    "~/.sagittarius",
    ".sagittarius",
    false,
  );
  assert.ok(globalSave);
  assert.match(globalSave.title, /Move global directory/i);
  assert.match(globalSave.body, /~\/\.sagittarius/);
  assert.match(globalSave.body, /~\/\.agent/);
  assert.match(globalSave.body, /restart/i);
  assert.equal(globalSave.confirmLabel, "Move Files");

  const globalReset = confirmDirectoryOverrideChange(
    "paths.globalDir",
    "global",
    "",
    "~/.agent",
    ".sagittarius",
    true,
  );
  assert.ok(globalReset);
  assert.match(globalReset.title, /Reset global directory/i);
  assert.match(globalReset.body, /~\/\.agent/);
  assert.match(globalReset.body, /~\/\.sagittarius/);
  assert.match(globalReset.body, /restart/i);
  assert.equal(globalReset.confirmLabel, "Move Back");

  const projSave = confirmDirectoryOverrideChange(
    "paths.projectDir",
    "project",
    ".agent",
    "~/.sagittarius",
    ".sagittarius",
    false,
  );
  assert.ok(projSave);
  assert.match(projSave.body, /Move project files from \.sagittarius to \.agent\?/);
  assert.equal(projSave.confirmLabel, "Move Files");

  const projReset = confirmDirectoryOverrideChange(
    "paths.projectDir",
    "project",
    "",
    "~/.sagittarius",
    ".agent",
    true,
  );
  assert.ok(projReset);
  assert.match(projReset.body, /Move project files from \.agent back to \.sagittarius\?/);
  assert.equal(projReset.confirmLabel, "Move Back");

  const globalProjSave = confirmDirectoryOverrideChange(
    "paths.projectDir",
    "global",
    ".agent",
    "~/.sagittarius",
    ".sagittarius",
    false,
  );
  assert.ok(globalProjSave);
  assert.match(globalProjSave.title, /default project directory/i);
  assert.match(globalProjSave.body, /Move project files from \.sagittarius to \.agent/);
  assert.equal(globalProjSave.confirmLabel, "Move Files");

  const globalProjReset = confirmDirectoryOverrideChange(
    "paths.projectDir",
    "global",
    "",
    "~/.sagittarius",
    ".agent",
    true,
  );
  assert.ok(globalProjReset);
  assert.match(globalProjReset.title, /Reset default project directory/i);
  assert.match(globalProjReset.body, /from \.agent back to \.sagittarius/);
  assert.equal(globalProjReset.confirmLabel, "Move Back");
});

test("renderGeneralSettingsTab confirms paths.globalDir Save and Reset, cancels cleanly, and renders restartRequired warning banner", async (t) => {
  const prevDoc = globalThis.document;
  const prevSettingsGet = rpc.settingsGet;
  const prevSettingsSet = rpc.settingsSet;
  const prevSettingsClear = rpc.settingsClear;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  let currentGlobalDir = "~/.sagittarius";
  let currentValue = "";
  let definedHere = false;
  let ver = 1;
  const setCalls = [];
  const clearCalls = [];
  const notices = [];

  rpc.settingsGet = async () => ({
    scope: "global",
    version: ver,
    projectAvailable: true,
    globalDirDisplay: currentGlobalDir,
    projectDirName: ".sagittarius",
    rows: [
      { label: "Paths", kind: "header" },
      {
        key: "paths.globalDir",
        label: "Global Directory",
        description: "Global Sagittarius folder.",
        kind: "string",
        value: currentValue,
        defaultValue: "~/.sagittarius",
        mergedValue: currentGlobalDir,
        definedHere,
        globalOnly: true,
      },
    ],
  });

  rpc.settingsSet = async (params) => {
    setCalls.push(params);
    ver += 1;
    currentValue = params.value;
    currentGlobalDir = params.value;
    definedHere = true;
    return {
      version: ver,
      notice: "Moved global files to ~/.agent. Restart Sagittarius to switch daemon socket.",
      restartRequired: true,
    };
  };

  rpc.settingsClear = async (params) => {
    clearCalls.push(params);
    ver += 1;
    currentValue = "";
    currentGlobalDir = "~/.sagittarius";
    definedHere = false;
    return {
      version: ver,
      notice: "Moved global files back to ~/.sagittarius. Restart Sagittarius to switch daemon socket.",
      restartRequired: true,
    };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.settingsGet = prevSettingsGet;
    rpc.settingsSet = prevSettingsSet;
    rpc.settingsClear = prevSettingsClear;
  });

  const container = new FakeElement("div");
  await renderGeneralSettingsTab(container, "sess-1", {
    root: "/repo",
    onNotify: (msg, isError) => notices.push({ msg, isError: Boolean(isError) }),
  });

  const restartAlert = container
    .findAll((n) => n.className.includes("alert-warning"))
    .at(0);
  assert.ok(restartAlert, "expected persistent alert-warning restart banner element");
  assert.equal(restartAlert.hidden, true, "restart banner must start hidden");

  const globalDirInput = container.findAll((n) => n.id === "set-paths-globalDir").at(0);
  assert.ok(globalDirInput);
  globalDirInput.value = "~/.agent";
  globalDirInput.dispatchEvent({ type: "input" });

  const saveBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save")
    .at(0);
  assert.ok(saveBtn);

  // 1. Declining confirmation aborts without calling settingsSet.
  saveBtn.click();
  let dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg, "expected confirmation dialog for paths.globalDir save");
  assert.ok(
    dlg.findAll((n) => n.textContent.includes("Move global Sagittarius files from ~/.sagittarius to ~/.agent?")).length === 1,
  );
  dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Cancel").at(0).click();
  await flushMicrotasks();

  assert.equal(setCalls.length, 0, "declining confirmation must not call settingsSet");
  assert.equal(restartAlert.hidden, true, "restart banner must remain hidden after cancel");

  // 2. Confirming calls settingsSet, shows res.notice in row status + onNotify, and shows alert-warning banner.
  saveBtn.click();
  dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Move Files").at(0).click();
  await flushMicrotasks();

  assert.equal(setCalls.length, 1);
  assert.equal(setCalls[0].key, "paths.globalDir");
  assert.equal(setCalls[0].value, "~/.agent");

  const expectedSaveNotice =
    "Moved global files to ~/.agent. Restart Sagittarius to switch daemon socket.";
  assert.equal(restartAlert.hidden, false, "restart banner must become visible");
  assert.equal(restartAlert.textContent, expectedSaveNotice);
  assert.ok(
    container.findAll((n) => n.className.includes("text-success") && n.textContent === expectedSaveNotice).length === 1,
    "expected row status text to show res.notice",
  );
  assert.deepEqual(notices.at(-1), { msg: expectedSaveNotice, isError: false });

  // Scope tooltip should reflect the updated globalDirDisplay.
  const globalScopeBtn = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Global").at(0);
  assert.ok(globalScopeBtn);
  assert.match(globalScopeBtn.title, /~\/\.agent\/settings\.json/);

  // 3. Reset prompts via confirmation; Cancel aborts, Confirm calls settingsClear and updates notice.
  const resetBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Reset")
    .at(0);
  assert.ok(resetBtn, "expected Reset button after paths.globalDir is saved");

  resetBtn.click();
  dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg, "expected confirmation dialog for paths.globalDir reset");
  dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Cancel").at(0).click();
  await flushMicrotasks();
  assert.equal(clearCalls.length, 0, "declining reset must not call settingsClear");

  resetBtn.click();
  dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Move Back").at(0).click();
  await flushMicrotasks();

  assert.equal(clearCalls.length, 1);
  assert.equal(clearCalls[0].key, "paths.globalDir");
  const expectedResetNotice =
    "Moved global files back to ~/.sagittarius. Restart Sagittarius to switch daemon socket.";
  assert.equal(restartAlert.textContent, expectedResetNotice);
  assert.deepEqual(notices.at(-1), { msg: expectedResetNotice, isError: false });
});

test("General Settings Escape propagates when clean, reverts when dirty, and ignores IME composition", async (t) => {
  const prevDoc = globalThis.document;
  const prevSettingsGet = rpc.settingsGet;
  const prevSettingsSet = rpc.settingsSet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  let setCount = 0;
  rpc.settingsGet = async () => ({
    version: 1,
    projectAvailable: false,
    rows: [
      { label: "Agent", kind: "header" },
      {
        key: "sagittarius.maxToolRounds",
        label: "Max Tool Rounds",
        kind: "int",
        value: "25",
        defaultValue: "25",
        definedHere: true,
      },
    ],
  });
  rpc.settingsSet = async () => {
    setCount += 1;
    return { version: 2 };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.settingsGet = prevSettingsGet;
    rpc.settingsSet = prevSettingsSet;
  });

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderGeneralSettingsTab(container, "sess-1");

  const inp = container.findAll((n) => n.id === "set-sagittarius-maxToolRounds").at(0);
  assert.ok(inp);

  // Clean input: Escape must NOT call preventDefault or stopPropagation so <dialog> can close.
  const cleanEsc = inp.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(cleanEsc.defaultPrevented, false);
  assert.equal(cleanEsc.propagationStopped, false);

  // Dirty input: IME composition Enter/Escape must be ignored.
  inp.value = "40";
  inp.dispatchEvent({ type: "input" });
  const imeEnter = inp.dispatchEvent({ type: "keydown", key: "Enter", isComposing: true });
  assert.equal(imeEnter.defaultPrevented, false);
  assert.equal(setCount, 0);
  const imeEsc = inp.dispatchEvent({ type: "keydown", key: "Escape", keyCode: 229 });
  assert.equal(imeEsc.defaultPrevented, false);
  assert.equal(inp.value, "40");

  // Dirty input: non-IME Escape reverts and stops propagation; next Escape propagates.
  const dirtyEsc = inp.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(dirtyEsc.defaultPrevented, true);
  assert.equal(dirtyEsc.propagationStopped, true);
  assert.equal(inp.value, "25");

  const secondEsc = inp.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.equal(secondEsc.defaultPrevented, false);
  assert.equal(secondEsc.propagationStopped, false);
});

test("General Settings restores focus after in-place row re-render without stealing moved focus", async (t) => {
  const prevDoc = globalThis.document;
  const prevSettingsGet = rpc.settingsGet;
  const prevSettingsSet = rpc.settingsSet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  let boolVal = "false";
  let enumVal = "auto";
  let strVal = "initial";
  let deferredRefresh = null;

  const makeRows = () => [
    { label: "Agent", kind: "header" },
    {
      key: "sagittarius.autoApprove",
      label: "Auto Approve",
      kind: "bool",
      value: boolVal,
      defaultValue: "false",
      mergedValue: boolVal,
      definedHere: boolVal === "true",
    },
    {
      key: "sagittarius.theme",
      label: "Theme",
      kind: "enum",
      value: enumVal,
      defaultValue: "auto",
      mergedValue: enumVal,
      choices: ["auto", "dark", "light"],
      definedHere: true,
    },
    {
      key: "sagittarius.customTag",
      label: "Custom Tag",
      kind: "string",
      value: strVal,
      defaultValue: "",
      mergedValue: strVal,
      definedHere: true,
    },
  ];

  let ver = 1;
  rpc.settingsGet = async () => {
    if (deferredRefresh) {
      const gate = deferredRefresh;
      deferredRefresh = null;
      return gate.promise;
    }
    return { version: ver, projectAvailable: false, rows: makeRows() };
  };
  rpc.settingsSet = async (params) => {
    ver += 1;
    if (params.key === "sagittarius.autoApprove") boolVal = params.value;
    if (params.key === "sagittarius.theme") enumVal = params.value;
    if (params.key === "sagittarius.customTag") strVal = params.value;
    return { version: ver };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.settingsGet = prevSettingsGet;
    rpc.settingsSet = prevSettingsSet;
  });

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderGeneralSettingsTab(container, "sess-1");

  // 1. Bool switch: simulates browser dropping focus to body when disabled during RPC.
  const boolCtrl = container.findAll((n) => n.id === "set-sagittarius-autoApprove").at(0);
  boolCtrl.focus();
  boolCtrl.checked = true;
  boolCtrl.dispatchEvent({ type: "change" });
  globalThis.document.activeElement = body;
  await flushMicrotasks();
  const rebuiltBool = container.findAll((n) => n.id === "set-sagittarius-autoApprove").at(0);
  assert.notEqual(rebuiltBool, boolCtrl);
  assert.equal(globalThis.document.activeElement, rebuiltBool);
  assert.deepEqual(rebuiltBool.lastFocusOpts, { preventScroll: true });

  // 2. Enum select keeps focus across save.
  const enumCtrl = container.findAll((n) => n.id === "set-sagittarius-theme").at(0);
  enumCtrl.focus();
  enumCtrl.value = "dark";
  enumCtrl.dispatchEvent({ type: "change" });
  await flushMicrotasks();
  const rebuiltEnum = container.findAll((n) => n.id === "set-sagittarius-theme").at(0);
  assert.notEqual(rebuiltEnum, enumCtrl);
  assert.equal(globalThis.document.activeElement, rebuiltEnum);
  assert.deepEqual(rebuiltEnum.lastFocusOpts, { preventScroll: true });

  // 3. String input keeps focus across Enter save.
  const strCtrl = container.findAll((n) => n.id === "set-sagittarius-customTag").at(0);
  strCtrl.focus();
  strCtrl.value = "updated";
  strCtrl.dispatchEvent({ type: "input" });
  strCtrl.dispatchEvent({ type: "keydown", key: "Enter" });
  await flushMicrotasks();
  const rebuiltStr = container.findAll((n) => n.id === "set-sagittarius-customTag").at(0);
  assert.notEqual(rebuiltStr, strCtrl);
  assert.equal(globalThis.document.activeElement, rebuiltStr);
  assert.deepEqual(rebuiltStr.lastFocusOpts, { preventScroll: true });

  // 4. If user tabs away to another control while RPC is in flight, focus must NOT be stolen.
  const gate = makeDeferred();
  deferredRefresh = gate;
  rebuiltBool.focus();
  rebuiltBool.checked = false;
  rebuiltBool.dispatchEvent({ type: "change" });
  await flushMicrotasks(2);
  rebuiltStr.focus();
  gate.resolve({ version: ver, projectAvailable: false, rows: makeRows() });
  await flushMicrotasks();
  assert.equal(globalThis.document.activeElement, rebuiltStr);
});

test("filterRowsForSurface hides off-surface rows and drops empty categories when grouped", () => {
  const mixed = [
    { label: "TUI Only Section", kind: "header" },
    { key: "ui.screen", label: "Screen layout", kind: "enum", surface: "tui" },
    { label: "UI", kind: "header" },
    { key: "ui.theme", label: "Theme", kind: "enum" },
    { key: "ui.mouse", label: "Mouse selection", kind: "bool", surface: "tui" },
    { key: "ui.fontSize", label: "Font size (px)", kind: "int", surface: "gui" },
    { key: "ui.launch", label: "Launch surface", kind: "enum", surface: "" },
  ];

  const guiRows = filterRowsForSurface(mixed, "gui");
  const guiGroups = groupSettingsByCategory(guiRows);
  assert.deepEqual(
    guiGroups.map((g) => ({ category: g.category, keys: g.rows.map((r) => r.key) })),
    [
      {
        category: "UI",
        keys: ["ui.theme", "ui.fontSize", "ui.launch"],
      },
    ],
  );
});

test("renderGeneralSettingsTab hides modified TUI-only rows from list, Modified count, and search", async (t) => {
  const prevDoc = globalThis.document;
  const prevSettingsGet = rpc.settingsGet;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  rpc.settingsGet = async () => ({
    version: 1,
    projectAvailable: false,
    rows: [
      { label: "UI", kind: "header" },
      {
        key: "ui.screen",
        label: "Screen layout",
        description: "Terminal screen layout",
        kind: "enum",
        choices: ["fullscreen", "inline", "auto"],
        value: "inline",
        defaultValue: "fullscreen",
        mergedValue: "inline",
        definedHere: true,
        surface: "tui",
      },
      {
        key: "ui.fontSize",
        label: "Font size (px)",
        description: "Desktop UI text size",
        kind: "int",
        value: "14",
        defaultValue: "13",
        mergedValue: "14",
        definedHere: true,
        surface: "gui",
      },
      {
        key: "ui.theme",
        label: "Theme",
        kind: "enum",
        choices: ["default", "greyscale"],
        defaultValue: "default",
        surface: "",
      },
    ],
  });

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.settingsGet = prevSettingsGet;
  });

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderGeneralSettingsTab(container, "sess-1");

  const hasText = (needle) =>
    container.findAll((n) => typeof n.textContent === "string" && n.textContent.includes(needle))
      .length > 0;
  assert.ok(!hasText("ui.screen"), "TUI-only key must not be rendered in GUI");
  assert.ok(!hasText("Screen layout"), "TUI-only label must not be rendered in GUI");
  assert.ok(hasText("ui.fontSize"), "GUI-only key must remain rendered");
  assert.ok(hasText("ui.theme"), "shared key must remain rendered");
  assert.ok(
    hasText("Modified (1)"),
    "Modified count must exclude hidden TUI-only setting",
  );

  // Search for the hidden TUI-only key should yield zero matches.
  const searchInput = container.findAll((n) => n.id === "settings-search").at(0);
  searchInput.value = "ui.screen";
  searchInput.dispatchEvent({ type: "input" });
  assert.ok(
    hasText("No settings match 'ui.screen'"),
    "search must not match hidden TUI-only setting",
  );
});

test("dialogs_settings_general.ts adheres to CSP, em-dash, and safe-DOM rules", () => {
  const src = readFileSync(new URL("../src/dialogs_settings_general.ts", import.meta.url), "utf8");
  assert.ok(!src.includes("\u2014"), "dialogs_settings_general.ts must not contain em dashes");
  assert.ok(!src.includes("innerHTML"), "dialogs_settings_general.ts must not use innerHTML");
  assert.ok(!/:\s*any\b/.test(src), "dialogs_settings_general.ts must not use any");
});
