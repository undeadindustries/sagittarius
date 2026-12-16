import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  classifyMCPServerHealth,
  filterSkillsAndAgents,
  filterToolsByChip,
  isSecretPlaceholder,
  parseKVString,
  renderMCPAndToolsTab,
  serializeKVPairs,
  validateKVPairs,
} from "../src/dialogs_mcp_tools.ts";
import { rpc } from "../src/rpc.ts";

test("parseKVString and serializeKVPairs handle empty input, = inside values, and secret placeholders", () => {
  assert.deepEqual(parseKVString(""), []);
  assert.deepEqual(parseKVString("   , , "), []);

  const parsed = parseKVString(
    "API_KEY=${secret:API_KEY}, BASE_URL=https://example.com/api?a=1&b=2, TOKEN=abc==, , =missingKey, malformed",
  );
  assert.deepEqual(parsed, [
    { key: "API_KEY", value: "${secret:API_KEY}" },
    { key: "BASE_URL", value: "https://example.com/api?a=1&b=2" },
    { key: "TOKEN", value: "abc==" },
  ]);

  assert.equal(isSecretPlaceholder(parsed[0]?.value ?? ""), true);
  assert.equal(isSecretPlaceholder(parsed[1]?.value ?? ""), false);

  const serialized = serializeKVPairs([
    { key: "  FOO ", value: " bar=baz " },
    { key: "   ", value: "ignored" },
    { key: "Authorization", value: "${secret:Authorization}" },
    { key: "EMPTY_VAL", value: "" },
  ]);
  assert.equal(serialized, "FOO=bar=baz,Authorization=${secret:Authorization},EMPTY_VAL=");
  assert.deepEqual(parseKVString(serialized), [
    { key: "FOO", value: "bar=baz" },
    { key: "Authorization", value: "${secret:Authorization}" },
    { key: "EMPTY_VAL", value: "" },
  ]);
});

test("isSecretPlaceholder detects keychain references and rejects malformed values", () => {
  assert.equal(isSecretPlaceholder("${secret:Authorization}"), true);
  assert.equal(isSecretPlaceholder("  ${secret:X-API-Key}  "), true);
  assert.equal(isSecretPlaceholder("${secret:}"), false);
  assert.equal(isSecretPlaceholder("${env:TOKEN}"), false);
  assert.equal(isSecretPlaceholder("Bearer sk-123"), false);
  assert.equal(isSecretPlaceholder("${secret:unclosed"), false);
  assert.equal(isSecretPlaceholder(""), false);
});

test("classifyMCPServerHealth prioritizes disabled, then error, then connected, then idle", () => {
  const base = {
    name: "srv",
    transport: "stdio",
    toolCount: 3,
    disabled: false,
    editable: true,
  };

  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "connected" }), {
    label: "Connected",
    tone: "ok",
  });
  assert.deepEqual(
    classifyMCPServerHealth({
      ...base,
      transport: "http",
      status: "auth_required",
      lastError: "mcp oauth sign-in required",
    }),
    {
      label: "Needs Sign-In",
      tone: "warn",
    },
  );
  assert.deepEqual(
    classifyMCPServerHealth({ ...base, status: "disconnected", lastError: "connection refused" }),
    {
      label: "Error",
      tone: "error",
    },
  );
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "error" }), {
    label: "Error",
    tone: "error",
  });
  assert.deepEqual(
    classifyMCPServerHealth({
      ...base,
      disabled: true,
      status: "connected",
      lastError: "stale error",
    }),
    {
      label: "Disabled",
      tone: "disabled",
    },
  );
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "disabled" }), {
    label: "Disabled",
    tone: "disabled",
  });
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "connecting" }), {
    label: "Connecting",
    tone: "idle",
  });
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "disconnected" }), {
    label: "Idle",
    tone: "idle",
  });
  assert.deepEqual(classifyMCPServerHealth({ ...base }), {
    label: "Idle",
    tone: "idle",
  });
});

test("filterToolsByChip filters by enabled, disabled, readonly (including hints), and query", () => {
  const tools = [
    {
      name: "read_file",
      wireName: "mcp__fs__read_file",
      description: "Reads file contents",
      enabled: true,
      readOnly: true,
    },
    {
      name: "write_file",
      wireName: "mcp__fs__write_file",
      description: "Writes file contents",
      enabled: true,
      readOnly: false,
    },
    {
      name: "delete_file",
      wireName: "mcp__fs__delete_file",
      description: "Removes a file",
      enabled: false,
      readOnly: false,
    },
    {
      name: "list_dir",
      wireName: "mcp__fs__list_dir",
      description: "Lists directory entries",
      enabled: true,
      readOnly: false,
      readOnlyFromHint: true,
    },
    {
      name: "get_status",
      wireName: "mcp__fs__get_status",
      description: "Status pattern match",
      enabled: true,
      readOnly: false,
      readOnlyFromPattern: true,
    },
  ];

  assert.equal(filterToolsByChip(tools, "all", "").length, 5);
  assert.deepEqual(
    filterToolsByChip(tools, "enabled", "").map((t) => t.name),
    ["read_file", "write_file", "list_dir", "get_status"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "disabled", "").map((t) => t.name),
    ["delete_file"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "readonly", "").map((t) => t.name),
    ["read_file", "list_dir", "get_status"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "enabled", "DIRECTORY").map((t) => t.name),
    ["list_dir"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "all", "mcp__fs__write").map((t) => t.name),
    ["write_file"],
  );
});

test("filterSkillsAndAgents filters case-insensitively across name, description, and source", () => {
  const items = [
    { name: "golang", description: "Go systems engineering", source: "~/.sagittarius/skills/golang" },
    { name: "reviewer", description: "Code review subagent", source: "project" },
    { name: "docker", description: "Container builds" },
  ];

  assert.equal(filterSkillsAndAgents(items, "").length, 3);
  assert.equal(filterSkillsAndAgents(items, "   ").length, 3);
  assert.deepEqual(
    filterSkillsAndAgents(items, "GO").map((i) => i.name),
    ["golang"],
  );
  assert.deepEqual(
    filterSkillsAndAgents(items, "subagent").map((i) => i.name),
    ["reviewer"],
  );
  assert.deepEqual(
    filterSkillsAndAgents(items, "project").map((i) => i.name),
    ["reviewer"],
  );
  assert.deepEqual(filterSkillsAndAgents(items, "nonexistent"), []);
});

test("validateKVPairs rejects commas in values, = or , in keys, and missing keys, while allowing = in values", () => {
  // Commas in env and header values would split or corrupt wire-format parsing.
  const noProxyErr = validateKVPairs(
    [{ key: "NO_PROXY", value: "localhost,127.0.0.1" }],
    "Environment variables",
  );
  assert.ok(noProxyErr !== null, "expected NO_PROXY comma value to be rejected");
  assert.match(noProxyErr, /Environment variables/);
  assert.match(noProxyErr, /NO_PROXY/);
  assert.match(noProxyErr, /comma/i);

  const cacheControlErr = validateKVPairs(
    [{ key: "Cache-Control", value: "max-age=60, s-maxage=120" }],
    "HTTP headers",
  );
  assert.ok(cacheControlErr !== null, "expected Cache-Control comma value to be rejected");
  assert.match(cacheControlErr, /HTTP headers/);
  assert.match(cacheControlErr, /Cache-Control/);

  // Keys containing '=' or ','.
  const eqKeyErr = validateKVPairs([{ key: "FOO=BAR", value: "baz" }], "Environment variables");
  assert.ok(eqKeyErr !== null, "expected key with = to be rejected");
  assert.match(eqKeyErr, /FOO=BAR/);

  const commaKeyErr = validateKVPairs([{ key: "X-A,X-B", value: "1" }], "HTTP headers");
  assert.ok(commaKeyErr !== null, "expected key with , to be rejected");

  // Non-empty value with empty key.
  const missingKeyErr = validateKVPairs(
    [
      { key: "GOOD", value: "1" },
      { key: "   ", value: "orphan-value" },
    ],
    "Environment variables",
  );
  assert.ok(missingKeyErr !== null, "expected empty key with value to be rejected");
  assert.match(missingKeyErr, /row 2/);

  // Valid pairs: '=' inside values, empty values, blank rows, and keychain placeholders.
  assert.equal(
    validateKVPairs(
      [
        { key: "FLAGS", value: "--foo=bar" },
        { key: "TOKEN", value: "abc==" },
        { key: "BASE_URL", value: "https://example.com/api?a=1&b=2" },
        { key: "EMPTY_VAL", value: "" },
        { key: "Authorization", value: "${secret:Authorization}" },
        { key: "   ", value: "   " },
      ],
      "Environment variables",
    ),
    null,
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
    this.placeholder = "";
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
    if (k === "placeholder") this.placeholder = String(v);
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

async function flushMicrotasks(turns = 8) {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
}

test("openMCPServerModal blocks invalid Env and Header K/V pairs inline without wiping fields", async (t) => {
  const prevDoc = globalThis.document;
  const prevMcpList = rpc.mcpList;
  const prevMcpSave = rpc.mcpSave;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  const savedForms = [];
  rpc.mcpList = async () => ({
    projectAvailable: false,
    servers: [],
  });
  rpc.mcpSave = async (params) => {
    savedForms.push(params.form);
    return { ok: true };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.mcpList = prevMcpList;
    rpc.mcpSave = prevMcpSave;
  });

  const container = new FakeElement("div");
  await renderMCPAndToolsTab(container, "sess-1", "mcp");

  const addServerBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent.includes("Add MCP Server"))
    .at(0);
  assert.ok(addServerBtn, "expected Add Server button");
  addServerBtn.click();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  assert.ok(dlg, "expected stacked MCP modal dialog");

  const byId = (id) => dlg.findAll((n) => n.id === id).at(0);
  const nameInput = byId("mcp-modal-name");
  const transportSel = byId("mcp-modal-transport");
  const cmdInput = byId("mcp-modal-cmd");
  const urlInput = byId("mcp-modal-url");
  const addEnvBtn = byId("mcp-modal-env-add");
  const addHeaderBtn = byId("mcp-modal-headers-add");
  const saveBtn = dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save Server").at(0);
  const errorBox = dlg.findAll((n) => n.attrs.role === "alert").at(0);

  nameInput.value = "my-srv";
  cmdInput.value = "npx";
  addEnvBtn.click();

  const envKey = dlg.findAll((n) => n.attrs["aria-label"] === "Environment Variables key").at(0);
  const envVal = dlg.findAll((n) => n.attrs["aria-label"] === "Environment Variables value").at(0);
  envKey.value = "NO_PROXY";
  envVal.value = "localhost,127.0.0.1";

  saveBtn.click();
  await flushMicrotasks();

  assert.equal(savedForms.length, 0, "rpc.mcpSave must not be called for comma in env value");
  assert.equal(errorBox.classList.contains("d-none"), false, "inline error must be shown");
  assert.match(errorBox.textContent, /NO_PROXY/);
  assert.equal(nameInput.value, "my-srv", "fields must not be wiped on validation error");
  assert.equal(envVal.value, "localhost,127.0.0.1");

  // Switch to http and test comma in HTTP header value.
  transportSel.value = "http";
  transportSel.dispatchEvent({ type: "change" });
  urlInput.value = "https://example.com/mcp";
  addHeaderBtn.click();

  const hdrKey = dlg.findAll((n) => n.attrs["aria-label"] === "HTTP Headers key").at(0);
  const hdrVal = dlg.findAll((n) => n.attrs["aria-label"] === "HTTP Headers value").at(0);
  hdrKey.value = "Cache-Control";
  hdrVal.value = "max-age=60, s-maxage=120";

  saveBtn.click();
  await flushMicrotasks();

  assert.equal(savedForms.length, 0, "rpc.mcpSave must not be called for comma in header value");
  assert.equal(errorBox.classList.contains("d-none"), false);
  assert.match(errorBox.textContent, /Cache-Control/);
  assert.equal(urlInput.value, "https://example.com/mcp");
  assert.equal(hdrVal.value, "max-age=60, s-maxage=120");

  // Fix header to valid value containing '=' and save.
  hdrKey.value = "X-Flags";
  hdrVal.value = "--foo=bar";
  saveBtn.click();
  await flushMicrotasks();

  assert.equal(savedForms.length, 1, "valid K/V pairs should save");
  assert.equal(savedForms[0].headers, "X-Flags=--foo=bar");
});

test("dialogs_mcp_tools.ts adheres to CSP, XSS, em-dash, and strict-TS rules", () => {
  const src = readFileSync(new URL("../src/dialogs_mcp_tools.ts", import.meta.url), "utf8");
  assert.equal(src.includes("\u2014"), false, "UI source must not contain em dashes");
  assert.equal(src.includes("innerHTML"), false, "UI source must not use innerHTML");
  assert.equal(/:\s*any\b|\bas\s+any\b/.test(src), false, "UI source must not use any");
});

test("MCP OAuth 2.1 auto-chains Sign-In modal on save, handles remote callback paste, and signs out", async (t) => {
  const prevDoc = globalThis.document;
  const prevMcpList = rpc.mcpList;
  const prevMcpSave = rpc.mcpSave;
  const prevOAuthStart = rpc.mcpOAuthStart;
  const prevOAuthWait = rpc.mcpOAuthWait;
  const prevOAuthComplete = rpc.mcpOAuthComplete;
  const prevOAuthCancel = rpc.mcpOAuthCancel;
  const prevOAuthLogout = rpc.mcpOAuthLogout;
  const prevOpenExternal = rpc.openExternalURL;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  let serverState = [];
  const openedBrowserURLs = [];
  const completedCallbacks = [];
  const loggedOutServers = [];
  let resolveWait = null;

  rpc.mcpList = async () => ({
    projectAvailable: false,
    servers: serverState,
  });
  rpc.mcpSave = async (params) => {
    serverState = [
      {
        name: params.form.name,
        transport: params.form.transport,
        detail: params.form.url,
        status: "auth_required",
        lastError: "mcp oauth sign-in required",
        toolCount: 0,
        disabled: false,
        editable: true,
        scope: "global",
        form: params.form,
      },
    ];
  };
  rpc.mcpOAuthStart = async (_sid, name) => ({
    flowId: "flow-clickup-1",
    serverName: name,
    authUrl: "https://mcp.clickup.com/oauth/authorize?state=xyz",
    redirectUrl: "http://127.0.0.1:51234/callback",
  });
  rpc.openExternalURL = async (url) => {
    openedBrowserURLs.push(url);
  };
  rpc.mcpOAuthWait = () =>
    new Promise((resolve) => {
      resolveWait = resolve;
    });
  rpc.mcpOAuthComplete = async (_sid, flowId, cbUrl) => {
    completedCallbacks.push({ flowId, cbUrl });
    serverState = [
      {
        ...serverState[0],
        status: "connected",
        lastError: "",
        toolCount: 9,
        hasOAuthToken: true,
      },
    ];
    if (resolveWait) resolveWait({ ok: true });
    return { ok: true };
  };
  rpc.mcpOAuthCancel = async () => {};
  rpc.mcpOAuthLogout = async (_sid, name) => {
    loggedOutServers.push(name);
    serverState = [
      {
        ...serverState[0],
        status: "auth_required",
        toolCount: 0,
        hasOAuthToken: false,
      },
    ];
    return { ok: true };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.mcpList = prevMcpList;
    rpc.mcpSave = prevMcpSave;
    rpc.mcpOAuthStart = prevOAuthStart;
    rpc.mcpOAuthWait = prevOAuthWait;
    rpc.mcpOAuthComplete = prevOAuthComplete;
    rpc.mcpOAuthCancel = prevOAuthCancel;
    rpc.mcpOAuthLogout = prevOAuthLogout;
    rpc.openExternalURL = prevOpenExternal;
  });

  const container = new FakeElement("div");
  await renderMCPAndToolsTab(container, "sess-1", "mcp");

  // Add ClickUp HTTP MCP server -> saving auto-chains into the OAuth Sign-In modal!
  const addBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent.includes("Add MCP Server"))
    .at(0);
  addBtn.click();

  const serverModal = body.findAll((n) => n.tagName === "DIALOG").at(0);
  const byId = (root, id) => root.findAll((n) => n.id === id).at(0);
  byId(serverModal, "mcp-modal-name").value = "clickup";
  const transportSel = byId(serverModal, "mcp-modal-transport");
  transportSel.value = "http";
  transportSel.dispatchEvent({ type: "change" });
  byId(serverModal, "mcp-modal-url").value = "https://mcp.clickup.com/mcp";

  const saveBtn = serverModal.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save Server").at(0);
  saveBtn.click();
  await flushMicrotasks(16);

  // Verify the Needs Sign-In badge rendered and the OAuth modal opened + launched browser!
  assert.ok(
    container.findAll((n) => n.textContent === "Needs Sign-In").length > 0,
    "expected Needs Sign-In badge on auth_required server row",
  );
  const oauthModal = body.findAll((n) => n.tagName === "DIALOG").at(0);
  assert.ok(oauthModal, "expected OAuth Sign-In modal to auto-open after saving auth_required server");
  assert.deepEqual(openedBrowserURLs, ["https://mcp.clickup.com/oauth/authorize?state=xyz"]);

  // Complete via remote callback URL paste.
  const cbInput = byId(oauthModal, "mcp-oauth-callback-input");
  cbInput.value = "http://127.0.0.1:51234/callback?code=code123&state=xyz";
  byId(oauthModal, "mcp-oauth-complete-btn").click();
  await flushMicrotasks(16);

  assert.equal(completedCallbacks.length, 1);
  assert.equal(completedCallbacks[0].flowId, "flow-clickup-1");
  assert.equal(body.findAll((n) => n.tagName === "DIALOG").length, 0, "OAuth modal should close on completion");
  assert.ok(container.findAll((n) => n.textContent === "Connected").length > 0, "expected Connected badge");
  assert.ok(container.findAll((n) => n.textContent === "OAuth").length > 0, "expected OAuth badge");

  // Click Sign Out on the row.
  const signOutBtn = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Sign Out").at(0);
  assert.ok(signOutBtn, "expected Sign Out button on OAuth-authenticated row");
  signOutBtn.click();
  await flushMicrotasks(16);

  assert.deepEqual(loggedOutServers, ["clickup"]);
  assert.ok(container.findAll((n) => n.textContent === "Needs Sign-In").length > 0);
  assert.ok(container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Sign In").length > 0);
});

// installMCPFakes swaps in a fake document plus the given rpc stubs and
// restores every original on test teardown.
function installMCPFakes(t, stubs) {
  const prevDoc = globalThis.document;
  const prevRpc = {};
  for (const key of Object.keys(stubs)) {
    prevRpc[key] = rpc[key];
    rpc[key] = stubs[key];
  }
  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };
  t.after(() => {
    globalThis.document = prevDoc;
    for (const key of Object.keys(prevRpc)) rpc[key] = prevRpc[key];
  });
  return body;
}

function mcpServerItem(overrides) {
  return {
    name: "srv",
    transport: "http",
    detail: "https://example.com/mcp",
    status: "connected",
    toolCount: 1,
    disabled: false,
    editable: true,
    scope: "global",
    form: { name: "srv", transport: "http", url: "https://example.com/mcp" },
    ...overrides,
  };
}

const findById = (root, id) => root.findAll((n) => n.id === id).at(0);
const findButton = (root, label) =>
  root.findAll((n) => n.tagName === "BUTTON" && n.textContent === label).at(0);

test("edit modal OAuth button only appears for saved http/sse servers and goes inert while dirty or saving", async (t) => {
  let servers = [
    mcpServerItem({ name: "remote", transport: "http" }),
    mcpServerItem({
      name: "local",
      transport: "stdio",
      detail: "npx",
      form: { name: "local", transport: "stdio", command: "npx" },
    }),
  ];
  const oauthStarts = [];
  let releaseSave = null;
  const body = installMCPFakes(t, {
    mcpList: async () => ({ projectAvailable: false, servers }),
    mcpSave: () =>
      new Promise((resolve, reject) => {
        releaseSave = { resolve, reject };
      }),
    mcpOAuthStart: async (_sid, name) => {
      oauthStarts.push(name);
      return new Promise(() => {});
    },
  });

  const container = new FakeElement("div");
  await renderMCPAndToolsTab(container, "sess-1", "mcp");
  const editButtons = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Edit");
  assert.equal(editButtons.length, 2);

  // Saved stdio server: no sign-in button even if the user flips the transport.
  editButtons[1].click();
  let dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  assert.equal(findById(dlg, "mcp-modal-oauth-signin"), undefined, "stdio server must not offer OAuth sign-in");
  dlg.close();

  // Saved http server: button present and enabled while the form is clean.
  editButtons[0].click();
  dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  const signIn = findById(dlg, "mcp-modal-oauth-signin");
  assert.ok(signIn, "http server must offer OAuth sign-in");
  assert.equal(signIn.disabled, false);

  // Any edit disables it with an explanatory tooltip.
  const urlInput = findById(dlg, "mcp-modal-url");
  urlInput.value = "https://other.example.com/mcp";
  urlInput.dispatchEvent({ type: "input" });
  assert.equal(signIn.disabled, true);
  assert.equal(signIn.title, "Save changes before signing in");

  // The click handler itself refuses while dirty (bypassing the disabled guard).
  signIn.dispatchEvent({ type: "click" });
  await flushMicrotasks();
  assert.equal(oauthStarts.length, 0, "dirty form must not start OAuth");
  assert.equal(dlg.open, true, "dirty form must keep the modal open");

  // Stays disabled while saving and after a failed save of a dirty form.
  findButton(dlg, "Save Server").click();
  await flushMicrotasks();
  assert.equal(signIn.disabled, true, "sign-in must be disabled while saving");
  releaseSave.reject(new Error("boom"));
  await flushMicrotasks();
  assert.equal(signIn.disabled, true, "failed save keeps the form dirty");
  dlg.close();

  // Clean form on a fresh modal: clicking starts OAuth for the saved name.
  servers = [mcpServerItem({ name: "remote", transport: "sse" })];
  await renderMCPAndToolsTab(container, "sess-1", "mcp");
  container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Edit").at(0).click();
  dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  findById(dlg, "mcp-modal-oauth-signin").click();
  await flushMicrotasks();
  assert.equal(dlg.open, false, "clean sign-in closes the edit modal");
  assert.deepEqual(oauthStarts, ["remote"]);
});

test("OAuth modal locks its controls and relabels Cancel to Close when the wait fails", async (t) => {
  let rejectWait = null;
  let rejectComplete = null;
  const cancels = [];
  const body = installMCPFakes(t, {
    mcpList: async () => ({
      projectAvailable: false,
      servers: [mcpServerItem({ name: "clickup", status: "auth_required", toolCount: 0 })],
    }),
    mcpOAuthStart: async (_sid, name) => ({
      flowId: "flow-1",
      serverName: name,
      authUrl: "https://auth.example.com/authorize?state=s",
      redirectUrl: "http://127.0.0.1:5000/callback",
    }),
    openExternalURL: async () => {},
    mcpOAuthWait: () =>
      new Promise((_resolve, reject) => {
        rejectWait = reject;
      }),
    mcpOAuthComplete: () =>
      new Promise((_resolve, reject) => {
        rejectComplete = reject;
      }),
    mcpOAuthCancel: async (_sid, flowId) => {
      cancels.push(flowId);
    },
  });

  const container = new FakeElement("div");
  await renderMCPAndToolsTab(container, "sess-1", "mcp");
  findButton(container, "Sign In").click();
  await flushMicrotasks(16);

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  assert.ok(dlg, "expected OAuth modal");
  const openBtn = findById(dlg, "mcp-oauth-open-btn");
  const copyBtn = findById(dlg, "mcp-oauth-copy-btn");
  const cbInput = findById(dlg, "mcp-oauth-callback-input");
  const completeBtn = findById(dlg, "mcp-oauth-complete-btn");
  const cancelBtn = findById(dlg, "mcp-oauth-cancel-btn");
  assert.equal(completeBtn.disabled, false);

  // Paste a callback, then fail the loopback wait while the paste is in flight.
  cbInput.value = "http://127.0.0.1:5000/callback?code=c&state=s";
  completeBtn.click();
  await flushMicrotasks();
  rejectWait(new Error("oauth flow expired"));
  await flushMicrotasks(16);

  assert.equal(openBtn.disabled, true);
  assert.equal(copyBtn.disabled, true);
  assert.equal(cbInput.disabled, true);
  assert.equal(completeBtn.disabled, true);
  assert.equal(cancelBtn.textContent, "Close");
  const errorBox = dlg.findAll((n) => n.attrs.role === "alert").at(0);
  assert.match(errorBox.textContent, /oauth flow expired/);

  // The in-flight paste failing afterwards must not re-enable Complete.
  rejectComplete(new Error("unknown flow"));
  await flushMicrotasks(16);
  assert.equal(completeBtn.disabled, true, "settled flow keeps Complete disabled");
  assert.equal(completeBtn.textContent, "Complete Sign-In");

  // Close dismisses without cancelling a flow the daemon already dropped.
  cancelBtn.click();
  assert.equal(dlg.open, false);
  assert.deepEqual(cancels, []);
});

test("Tools Inventory shows auth_required servers as Needs Sign-In with a link to MCP management", async (t) => {
  let mcpListCalls = 0;
  installMCPFakes(t, {
    toolsList: async () => ({
      builtins: [],
      servers: [
        {
          server: "clickup",
          status: "auth_required",
          err: "mcp oauth sign-in required",
          scope: "global",
          tools: [],
        },
        {
          server: "fs",
          status: "connected",
          scope: "global",
          tools: [{ name: "read_file", wireName: "mcp__fs__read_file", enabled: true, readOnly: true }],
        },
        {
          server: "broken",
          status: "error",
          err: "connection refused",
          scope: "global",
          tools: [],
        },
      ],
    }),
    mcpList: async () => {
      mcpListCalls += 1;
      return { projectAvailable: false, servers: [] };
    },
  });

  const container = new FakeElement("div");
  await renderMCPAndToolsTab(container, "sess-1", "tools");

  const signInBadge = container.findAll((n) => n.textContent === "Needs Sign-In").at(0);
  assert.ok(signInBadge, "expected Needs Sign-In badge");
  assert.equal(signInBadge.classList.contains("text-bg-warning"), true);
  assert.equal(
    container.findAll((n) => n.textContent === "auth_required").length,
    0,
    "raw auth_required status must not be shown",
  );
  assert.equal(
    container.findAll((n) => n.textContent === "mcp oauth sign-in required").length,
    0,
    "raw auth error must not be shown as a red alert",
  );
  const warnCallouts = container.findAll((n) => n.classList.contains("alert-warning"));
  assert.equal(warnCallouts.length, 1);

  // Other statuses keep their raw badge and red error alert.
  assert.ok(container.findAll((n) => n.textContent === "connected").length > 0);
  const dangerAlert = container.findAll((n) => n.classList.contains("alert-danger")).at(0);
  assert.equal(dangerAlert?.textContent, "connection refused");

  // The callout button routes to MCP server management.
  const manageBtn = warnCallouts[0].findAll((n) => n.tagName === "BUTTON").at(0);
  assert.ok(manageBtn, "expected a button in the sign-in callout");
  manageBtn.click();
  await flushMicrotasks(16);
  assert.equal(mcpListCalls, 1, "callout button must open the MCP Servers sub-tab");
});
