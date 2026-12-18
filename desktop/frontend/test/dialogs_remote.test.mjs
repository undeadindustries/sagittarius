import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { DialogController } from "../src/dialogs.ts";
import {
  openDiscoverGCPModal,
  openRunAsUserModal,
  renderInlineAddHostForm,
  renderRemoteBrowseBody,
  renderRemoteHostsBody,
} from "../src/dialogs_remote.ts";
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
  get childNodes() {
    return this.children;
  }
  get firstChild() {
    return this.children[0] ?? null;
  }
  get isConnected() {
    let cur = this;
    while (cur.parentNode) cur = cur.parentNode;
    return cur.tagName === "BODY";
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k === "id") this.id = String(v);
    if (k === "value") this.value = String(v);
    if (k === "type") this.type = String(v);
    if (k === "disabled") this.disabled = true;
    if (k === "selected" && this.parentNode?.tagName === "SELECT") {
      this.parentNode.value = this.value;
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
      child.parentNode = this;
      if (this.tagName === "SELECT" && child.tagName === "OPTION") {
        if (child.attrs?.selected !== undefined || this.children.length === 0) {
          this.value = child.value;
        }
      }
    }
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
  removeEventListener(type, fn) {
    const list = this.listeners.get(type);
    if (!list) return;
    const idx = list.indexOf(fn);
    if (idx >= 0) list.splice(idx, 1);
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
    for (const fn of this.listeners.get(event.type) ?? []) {
      fn(event);
    }
  }
  click() {
    if (this.disabled) return;
    this.dispatchEvent({ type: "click" });
  }
  focus() {}
  scrollIntoView() {}
  setSelectionRange() {}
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

async function flushMicrotasks(turns = 12) {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
}

function installFakeDOM(t) {
  const prevDoc = globalThis.document;
  const prevRAF = globalThis.requestAnimationFrame;
  const prevHTMLInput = globalThis.HTMLInputElement;
  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
    querySelector: () => null,
    addEventListener: () => {},
    removeEventListener: () => {},
  };
  globalThis.requestAnimationFrame = (cb) => {
    cb(0);
    return 1;
  };
  globalThis.HTMLInputElement = FakeElement;
  t.after(() => {
    globalThis.document = prevDoc;
    globalThis.requestAnimationFrame = prevRAF;
    globalThis.HTMLInputElement = prevHTMLInput;
  });
  return body;
}

test("GCP IAP Edit -> Save Changes preserves port, iap.nic, and iap.credentialsFile", async (t) => {
  const body = installFakeDOM(t);
  const prevRemoteList = rpc.remoteList;
  const prevRemoteSave = rpc.remoteSave;

  const iapHost = {
    id: "prod-vm",
    transport: "gcp-iap",
    ssh: "",
    port: 2222,
    label: "Prod VM",
    defaultRoot: "/srv/app",
    provisioning: "ask",
    iap: {
      project: "my-gcp-proj",
      instance: "vm-01",
      zone: "us-central1-a",
      account: "alice@example.com",
      sshUser: "alice",
      nic: "nic1",
      credentialsFile: "/etc/gcp/adc.json",
    },
  };
  const savedPayloads = [];
  rpc.remoteList = async () => ({ hosts: [iapHost], sshAliases: [] });
  rpc.remoteSave = async (params) => {
    savedPayloads.push(params);
    return { ...iapHost, ...params };
  };

  t.after(() => {
    rpc.remoteList = prevRemoteList;
    rpc.remoteSave = prevRemoteSave;
  });

  const ws = {
    setRemoteHosts: () => {},
    refreshLists: async () => {},
  };

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderRemoteHostsBody(container, ws, () => {});

  const editBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Edit")
    .at(0);
  assert.ok(editBtn, "expected Edit button");
  editBtn.click();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg, "expected Edit host modal dialog");

  const portInp = dlg.findAll((n) => n.id === "rem-host-port").at(0);
  const nicInp = dlg.findAll((n) => n.id === "rem-iap-nic").at(0);
  const credInp = dlg.findAll((n) => n.id === "rem-iap-credfile").at(0);
  assert.ok(portInp && nicInp && credInp, "expected port, nic, and credentialsFile inputs");
  assert.equal(portInp.value, "2222");
  assert.equal(nicInp.value, "nic1");
  assert.equal(credInp.value, "/etc/gcp/adc.json");

  // Port must NOT live inside hidden sshSection.
  let cur = portInp.parentNode;
  while (cur && cur !== dlg) {
    assert.equal(cur.hidden, false, "port input ancestor must remain visible for GCP IAP");
    cur = cur.parentNode;
  }

  // Dirty badge activates when editing nic.
  const dirtyBadge = dlg.findAll((n) => n.textContent === "Unsaved").at(0);
  assert.ok(dirtyBadge);
  assert.equal(dirtyBadge.hidden, true);
  nicInp.value = "nic2";
  nicInp.dispatchEvent({ type: "input" });
  assert.equal(dirtyBadge.hidden, false);

  // Save without touching port or credentialsFile; all three must be preserved.
  const saveBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save Changes")
    .at(0);
  assert.ok(saveBtn);
  saveBtn.click();
  await flushMicrotasks();

  assert.equal(savedPayloads.length, 1);
  assert.equal(savedPayloads[0].transport, "gcp-iap");
  assert.equal(savedPayloads[0].port, 2222);
  assert.equal(savedPayloads[0].iap?.nic, "nic2");
  assert.equal(savedPayloads[0].iap?.credentialsFile, "/etc/gcp/adc.json");
});

test("renderRemoteBrowseBody resolves blank and tilde paths before calling onOpened and keeps dialog open on error", async (t) => {
  const body = installFakeDOM(t);
  const prevRemoteList = rpc.remoteList;
  const prevRemoteBrowse = rpc.remoteBrowse;

  const host = { id: "dev", transport: "ssh", ssh: "dev.example.com" };
  let failTilde = false;
  const openedCalls = [];
  let onOpenedCount = 0;

  rpc.remoteList = async () => ({ hosts: [host], sshAliases: [] });
  rpc.remoteBrowse = async (_id, path) => {
    if (path === "~" && failTilde) {
      throw new Error("ssh unreachable");
    }
    if (path === "~" || path === "") {
      return { path: "/home/alice", home: "/home/alice", entries: [] };
    }
    return { path, home: "/home/alice", entries: [] };
  };

  t.after(() => {
    rpc.remoteList = prevRemoteList;
    rpc.remoteBrowse = prevRemoteBrowse;
  });

  const ws = {
    setRemoteHosts: () => {},
    refreshLists: async () => {},
    openRemoteHostsDialog: () => {},
    openAndSelectProject: async (target, hostId) => {
      openedCalls.push({ target, hostId });
    },
  };

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderRemoteBrowseBody(
    container,
    ws,
    "dev",
    () => {
      onOpenedCount += 1;
    },
    false,
  );

  const pathInp = container.findAll((n) => n.id === "rem-browse-path").at(0);
  const openBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Open Remote Workspace")
    .at(0);
  assert.ok(pathInp && openBtn);

  // 1. Blank input resolves to $HOME via "~" and expands before calling onOpened.
  pathInp.value = "";
  openBtn.click();
  await flushMicrotasks();
  assert.equal(onOpenedCount, 1);
  assert.deepEqual(openedCalls, [{ target: "/home/alice", hostId: "dev" }]);

  // 2. Leading "~/proj/" expands to "/home/alice/proj" (trailing slash stripped).
  pathInp.value = "~/proj/";
  openBtn.click();
  await flushMicrotasks();
  assert.equal(onOpenedCount, 2);
  assert.deepEqual(openedCalls[1], { target: "/home/alice/proj", hostId: "dev" });

  // 3. Resolution error shows alert-danger, does NOT call onOpened, and re-enables button.
  failTilde = true;
  pathInp.value = "~/broken";
  openBtn.click();
  await flushMicrotasks();
  assert.equal(onOpenedCount, 2, "must not close dialog when path resolution fails");
  assert.equal(openBtn.disabled, false, "button must re-enable after error");
  const errAlert = container
    .findAll((n) => n.className.includes("alert-danger") && n.textContent.includes("ssh unreachable"))
    .at(0);
  assert.ok(errAlert, "expected inline error alert in entriesList");
});

test("renderRemoteHostsBody shows Discover GCP VMs and has no compute.ini UI", async (t) => {
  const body = installFakeDOM(t);
  const prevRemoteList = rpc.remoteList;
  t.after(() => {
    rpc.remoteList = prevRemoteList;
  });

  const ws = {
    setRemoteHosts: () => {},
    refreshLists: async () => {},
  };

  // 1. Empty state: header and empty card both offer Discover GCP VMs, no compute.ini anywhere.
  rpc.remoteList = async () => ({ hosts: [], sshAliases: [] });
  const emptyContainer = new FakeElement("div");
  body.appendChild(emptyContainer);
  await renderRemoteHostsBody(emptyContainer, ws, () => {});

  const emptyDiscoverBtns = emptyContainer.findAll(
    (n) => n.tagName === "BUTTON" && n.textContent === "Discover GCP VMs…",
  );
  assert.equal(emptyDiscoverBtns.length, 2, "expected Discover GCP VMs in header and empty state");
  assert.equal(
    emptyContainer.findAll((n) => n.textContent.toLowerCase().includes("compute.ini")).length,
    0,
    "must not render any compute.ini UI",
  );
  assert.equal(
    emptyContainer.findAll((n) => n.tagName === "INPUT" && n.type === "file").length,
    0,
    "must not render hidden compute.ini file input",
  );

  // 2. Populated state: header has Discover GCP VMs and no compute.ini button.
  rpc.remoteList = async () => ({
    hosts: [{ id: "dev", transport: "ssh", ssh: "dev.example.com" }],
    sshAliases: [],
  });
  const popContainer = new FakeElement("div");
  body.appendChild(popContainer);
  await renderRemoteHostsBody(popContainer, ws, () => {});

  const popDiscoverBtns = popContainer.findAll(
    (n) => n.tagName === "BUTTON" && n.textContent === "Discover GCP VMs…",
  );
  assert.equal(popDiscoverBtns.length, 1);
  assert.equal(
    popContainer.findAll((n) => n.textContent.toLowerCase().includes("compute.ini")).length,
    0,
  );
});

test("openDiscoverGCPModal lists VMs, skips alreadyConfigured, and saves selected as gcp-iap", async (t) => {
  const body = installFakeDOM(t);
  const prevDiscover = rpc.remoteDiscoverGCP;
  const prevSave = rpc.remoteSave;
  t.after(() => {
    rpc.remoteDiscoverGCP = prevDiscover;
    rpc.remoteSave = prevSave;
  });

  const discoverCalls = [];
  const savedPayloads = [];
  rpc.remoteDiscoverGCP = async (params) => {
    discoverCalls.push(params);
    return {
      project: params.project || "default-proj",
      defaultProject: "default-proj",
      instances: [
        {
          name: "web-1",
          zone: "us-central1-a",
          project: "default-proj",
          status: "RUNNING",
          machineType: "e2-standard-4",
          internalIp: "10.0.0.5",
          alreadyConfigured: false,
        },
        {
          name: "dup-vm",
          zone: "us-east1-b",
          project: "default-proj",
          status: "RUNNING",
          alreadyConfigured: false,
        },
        {
          name: "existing-vm",
          zone: "us-central1-a",
          project: "default-proj",
          status: "RUNNING",
          alreadyConfigured: true,
        },
        {
          name: "stopped-vm",
          zone: "us-west1-a",
          project: "default-proj",
          status: "TERMINATED",
          alreadyConfigured: false,
        },
      ],
    };
  };
  rpc.remoteSave = async (params) => {
    savedPayloads.push(params);
    if (params.id === "dup-vm") {
      throw new Error("remote host id \"dup-vm\" already exists");
    }
    return {
      id: params.id,
      transport: params.transport,
      ssh: params.ssh,
      iap: params.iap,
    };
  };

  let addedHosts = [];
  openDiscoverGCPModal({
    onAdded: async (added) => {
      addedHosts = added;
    },
  });
  await flushMicrotasks();

  assert.equal(discoverCalls.length, 1);
  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg, "expected Discover GCP VMs modal");

  const projectInp = dlg.findAll((n) => n.id === "gcp-discover-project").at(0);
  assert.equal(projectInp.value, "default-proj", "expected defaultProject auto-fill");

  const checkboxes = dlg.findAll((n) => n.tagName === "INPUT" && n.type === "checkbox");
  assert.equal(checkboxes.length, 4);
  assert.equal(checkboxes[2].disabled, true, "alreadyConfigured VM checkbox must be disabled");
  assert.ok(
    dlg.findAll((n) => n.textContent === "Already added").length === 1,
    "expected Already added badge",
  );

  // Select Running selects web-1 and dup-vm only (skips existing-vm and stopped-vm).
  const selectRunningBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Select Running")
    .at(0);
  assert.ok(selectRunningBtn);
  selectRunningBtn.click();

  const addBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent.startsWith("Add Selected"))
    .at(0);
  assert.ok(addBtn);
  assert.equal(addBtn.textContent, "Add Selected (2)");
  assert.equal(addBtn.disabled, false);

  addBtn.click();
  await flushMicrotasks(20);

  // web-1 saved directly; dup-vm hit duplicate and retried with dup-vm-us-east1-b.
  assert.equal(savedPayloads.length, 3);
  assert.deepEqual(savedPayloads[0], {
    id: "web-1",
    transport: "gcp-iap",
    ssh: "",
    iap: { project: "default-proj", zone: "us-central1-a", instance: "web-1" },
    createOnly: true,
  });
  assert.equal(savedPayloads[1].id, "dup-vm");
  assert.equal(savedPayloads[2].id, "dup-vm-us-east1-b");
  assert.equal(addedHosts.length, 2);
  assert.equal(addedHosts[1].id, "dup-vm-us-east1-b");
  assert.equal(dlg.open, false, "modal should close after adding selected VMs");
});

test("openDiscoverGCPModal surfaces auth guidance when credentials are missing", async (t) => {
  const body = installFakeDOM(t);
  const prevDiscover = rpc.remoteDiscoverGCP;
  t.after(() => {
    rpc.remoteDiscoverGCP = prevDiscover;
  });

  rpc.remoteDiscoverGCP = async () => {
    throw new Error("could not find default credentials");
  };

  openDiscoverGCPModal({ onAdded: () => {} });
  await flushMicrotasks();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  const alertEl = dlg.findAll((n) => n.className.includes("alert-danger") && !n.hidden).at(0);
  assert.ok(alertEl, "expected visible error alert");
  const allText = alertEl.findAll(() => true).map((n) => n.textContent).join(" ");
  assert.match(allText, /gcloud auth application-default login/);
  assert.match(allText, /sagittarius remote gcp-auth/);
});

test("renderInlineAddHostForm toggles to Google Cloud IAP and saves an IAP host", async (t) => {
  const body = installFakeDOM(t);
  const prevSave = rpc.remoteSave;
  t.after(() => {
    rpc.remoteSave = prevSave;
  });

  const savedPayloads = [];
  let onSavedHost = null;
  rpc.remoteSave = async (params) => {
    savedPayloads.push(params);
    return {
      id: params.id || params.iap?.instance || "vm",
      transport: params.transport,
      ssh: params.ssh,
      iap: params.iap,
    };
  };

  const panel = renderInlineAddHostForm({
    aliases: ["devbox"],
    existingHosts: [],
    onSaved: (h) => {
      onSavedHost = h;
    },
  });
  body.appendChild(panel);

  // Panel title updated to Add Remote Host.
  assert.ok(panel.findAll((n) => n.textContent === "Add Remote Host").length === 1);

  const iapToggle = panel.findAll((n) => n.id === "inline-transport-iap").at(0);
  assert.ok(iapToggle, "expected Google Cloud IAP toggle button");
  iapToggle.click();
  assert.equal(iapToggle.getAttribute("aria-pressed"), "true");

  // Discover GCP VMs button is available inside IAP mode.
  const discoverBtn = panel
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Discover GCP VMs…")
    .at(0);
  assert.ok(discoverBtn, "expected Discover GCP VMs button in inline IAP form");

  const projectInp = panel.findAll((n) => n.id === "inline-iap-project").at(0);
  const instanceInp = panel.findAll((n) => n.id === "inline-iap-instance").at(0);
  const zoneInp = panel.findAll((n) => n.id === "inline-iap-zone").at(0);
  const sshUserInp = panel.findAll((n) => n.id === "inline-iap-ssh-user").at(0);
  projectInp.value = "acme-prod";
  instanceInp.value = "api-node-1";
  zoneInp.value = "us-central1-a";
  sshUserInp.value = "deploy";

  const addBtn = panel
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Add Host")
    .at(0);
  addBtn.click();
  await flushMicrotasks();

  assert.equal(savedPayloads.length, 1);
  assert.equal(savedPayloads[0].transport, "gcp-iap");
  assert.equal(savedPayloads[0].ssh, "");
  assert.deepEqual(savedPayloads[0].iap, {
    project: "acme-prod",
    instance: "api-node-1",
    zone: "us-central1-a",
    sshUser: "deploy",
  });
  assert.equal(onSavedHost?.id, "api-node-1");
});

test("openRunAsUserModal validates POSIX usernames, applies projectSetRunAs, and disables sudo -u", async (t) => {
  const body = installFakeDOM(t);
  const prevSetRunAs = rpc.projectSetRunAs;
  t.after(() => {
    rpc.projectSetRunAs = prevSetRunAs;
  });

  const calls = [];
  const updated = [];
  rpc.projectSetRunAs = async (params) => {
    calls.push(params);
    return { root: params.root, hostId: params.hostId, user: params.user, reconnected: 1 };
  };

  // 1. Validate invalid username rejected before RPC, then valid username applied.
  openRunAsUserModal({
    root: "/var/www/site",
    hostId: "prod-vm",
    hostLabel: "Prod VM",
    suggestedUser: "www-data",
    onUpdated: (res) => {
      updated.push(res);
    },
  });

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  const userInp = dlg.findAll((n) => n.id === "run-as-user-input").at(0);
  assert.equal(userInp.value, "www-data", "expected suggestedUser prefill");

  const applyBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Apply & Reconnect")
    .at(0);
  assert.ok(applyBtn);

  // Invalid usernames must fail client-side without invoking RPC.
  for (const bad of ["Root", "-bad", "has space", "a".repeat(33), ""]) {
    userInp.value = bad;
    applyBtn.click();
    await flushMicrotasks();
    assert.equal(calls.length, 0, `expected "${bad}" to be rejected client-side`);
    const errAlert = dlg
      .findAll((n) => (n.className ?? "").includes("alert-danger") && !n.hidden)
      .at(0);
    assert.ok(errAlert, `expected validation alert for "${bad}"`);
  }

  // Valid username invokes RPC and closes modal.
  userInp.value = "www-data";
  applyBtn.click();
  await flushMicrotasks();
  assert.deepEqual(calls, [{ root: "/var/www/site", hostId: "prod-vm", user: "www-data" }]);
  assert.equal(updated.length, 1);
  assert.equal(dlg.open, false);

  // 2. When currentUser is set, Disable sudo -u clears elevation with user: "".
  openRunAsUserModal({
    root: "/var/www/site",
    hostId: "prod-vm",
    currentUser: "www-data",
    onUpdated: (res) => {
      updated.push(res);
    },
  });
  const dlg2 = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const disableBtn = dlg2
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Disable sudo -u")
    .at(0);
  assert.ok(disableBtn, "expected Disable sudo -u button when currently elevated");
  disableBtn.click();
  await flushMicrotasks();

  assert.deepEqual(calls[1], { root: "/var/www/site", hostId: "prod-vm", user: "" });
  assert.equal(updated.length, 2);
  assert.equal(dlg2.open, false);
});

test("Create New Workspace suppresses sudo -u on remote Windows SSH hosts and clears errBox on apply", async (t) => {
  const body = installFakeDOM(t);
  const prevCreate = rpc.projectCreate;
  const prevBrowse = rpc.remoteBrowse;
  t.after(() => {
    rpc.projectCreate = prevCreate;
    rpc.remoteBrowse = prevBrowse;
  });

  rpc.remoteBrowse = async () => ({ path: "/srv", home: "/home/dev", entries: [] });
  rpc.projectCreate = async (target, _initGit, hostId) => {
    const err = new Error("mkdir /srv/site: permission denied");
    err.cause = {
      code: -32009,
      message: "permission denied",
      data: { kind: "permission", root: target, hostId, suggestedUser: "www-data" },
    };
    throw err;
  };

  const runAsCalls = [];
  const hosts = [
    { id: "win-ssh", transport: "ssh", ssh: "win.example.com", remoteOS: "windows" },
    { id: "lin-ssh", transport: "ssh", ssh: "lin.example.com", remoteOS: "linux" },
  ];
  const ws = {
    getActiveSession: () => undefined,
    getRemoteHosts: () => hosts,
    getSelectedRemoteHostId: () => "win-ssh",
    isHostWindows: (hid) => (hosts.find((h) => h.id === hid)?.remoteOS ?? "") === "windows",
    openRunAsModal: (opts) => {
      runAsCalls.push(opts);
    },
    openAndSelectProject: async () => {},
  };

  const dc = new DialogController();
  dc.bindWorkspace(ws);
  dc.open("new-project");

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  const hostSel = dlg.findAll((n) => n.id === "new-proj-host").at(0);
  const pathInp = dlg.findAll((n) => n.id === "new-proj-path").at(0);
  const createBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Create & Open Workspace")
    .at(0);
  assert.ok(hostSel && pathInp && createBtn);

  // 1. Remote Windows SSH host must NOT offer "Run as user (sudo -u)…".
  hostSel.value = "win-ssh";
  hostSel.dispatchEvent({ type: "change" });
  pathInp.value = "C:/srv/site";
  createBtn.click();
  await flushMicrotasks();

  const winSudoBtns = dlg.findAll(
    (n) => n.tagName === "BUTTON" && n.textContent === "Run as user (sudo -u)…",
  );
  assert.equal(winSudoBtns.length, 0, "must not offer sudo -u on remote Windows SSH host");

  // 2. Remote Linux SSH host offers "Run as user (sudo -u)…", and applying clears errBox.
  hostSel.value = "lin-ssh";
  hostSel.dispatchEvent({ type: "change" });
  pathInp.value = "/srv/site";
  createBtn.click();
  await flushMicrotasks();

  const linSudoBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Run as user (sudo -u)…")
    .at(0);
  assert.ok(linSudoBtn, "expected Run as user (sudo -u)… button on remote Linux SSH host");
  linSudoBtn.click();
  assert.equal(runAsCalls.length, 1);
  assert.equal(runAsCalls[0].hostId, "lin-ssh");
  assert.equal(runAsCalls[0].root, "/srv/site");
  assert.equal(runAsCalls[0].reopenOnSuccess, false);
  assert.equal(typeof runAsCalls[0].onUpdated, "function");

  // Invoking onUpdated clears the stale permission error alert from errBox.
  runAsCalls[0].onUpdated();
  const remainingAlerts = dlg.findAll((n) => (n.className ?? "").includes("alert-danger"));
  assert.equal(remainingAlerts.length, 0, "errBox should be cleared after sudo -u succeeds");
});

function makeDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

test("remote modals ignore backdrop drag-release click, close on direct backdrop click, and ignore IME Enter", async (t) => {
  const body = installFakeDOM(t);
  const prevRemoteList = rpc.remoteList;
  const prevDiscover = rpc.remoteDiscoverGCP;
  const prevSetRunAs = rpc.projectSetRunAs;
  t.after(() => {
    rpc.remoteList = prevRemoteList;
    rpc.remoteDiscoverGCP = prevDiscover;
    rpc.projectSetRunAs = prevSetRunAs;
  });

  rpc.remoteList = async () => ({ hosts: [], sshAliases: [] });
  rpc.remoteDiscoverGCP = async () => ({ project: "p", defaultProject: "p", instances: [] });
  let runAsCalls = 0;
  rpc.projectSetRunAs = async () => {
    runAsCalls += 1;
    return { ok: true };
  };

  // 1. openRemoteHostModal (opened via renderRemoteHostsBody "+ Add Remote Host")
  const hostsPane = new FakeElement("div");
  body.appendChild(hostsPane);
  await renderRemoteHostsBody(
    hostsPane,
    { setRemoteHosts: () => {}, refreshLists: async () => {} },
    () => {},
  );
  const addHostBtn = hostsPane
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "+ Add Remote Host")
    .at(0);
  addHostBtn.click();
  const hostDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(hostDlg && hostDlg.open);
  const hostInner = hostDlg.findAll((n) => n.tagName === "INPUT").at(0);
  // Drag starting inside modal and releasing on backdrop must NOT close it.
  hostDlg.dispatchEvent({ type: "pointerdown", target: hostInner });
  hostDlg.dispatchEvent({ type: "click", target: hostDlg });
  assert.equal(hostDlg.open, true, "openRemoteHostModal must stay open after drag-release onto backdrop");
  // Direct click on backdrop closes it.
  hostDlg.dispatchEvent({ type: "pointerdown", target: hostDlg });
  hostDlg.dispatchEvent({ type: "click", target: hostDlg });
  assert.equal(hostDlg.open, false, "openRemoteHostModal must close on direct backdrop click");

  // 2. openDiscoverGCPModal
  openDiscoverGCPModal({ onAdded: async () => {} });
  await flushMicrotasks();
  const gcpDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(gcpDlg && gcpDlg.open);
  const gcpInner = gcpDlg.findAll((n) => n.tagName === "INPUT").at(0);
  gcpDlg.dispatchEvent({ type: "pointerdown", target: gcpInner });
  gcpDlg.dispatchEvent({ type: "click", target: gcpDlg });
  assert.equal(gcpDlg.open, true, "openDiscoverGCPModal must stay open after drag-release onto backdrop");
  gcpDlg.dispatchEvent({ type: "pointerdown", target: gcpDlg });
  gcpDlg.dispatchEvent({ type: "click", target: gcpDlg });
  assert.equal(gcpDlg.open, false, "openDiscoverGCPModal must close on direct backdrop click");

  // 3. openRunAsUserModal + IME Enter guard
  openRunAsUserModal({ root: "/srv/app", onUpdated: async () => {} });
  const runAsDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(runAsDlg && runAsDlg.open);
  const userInp = runAsDlg.findAll((n) => n.tagName === "INPUT" && n.type === "text").at(0);
  assert.ok(userInp);
  userInp.value = "deploy";
  userInp.dispatchEvent({ type: "keydown", key: "Enter", isComposing: true });
  userInp.dispatchEvent({ type: "keydown", key: "Enter", keyCode: 229 });
  await flushMicrotasks();
  assert.equal(runAsCalls, 0, "IME Enter in RunAs user input must not submit");

  runAsDlg.dispatchEvent({ type: "pointerdown", target: userInp });
  runAsDlg.dispatchEvent({ type: "click", target: runAsDlg });
  assert.equal(runAsDlg.open, true, "openRunAsUserModal must stay open after drag-release onto backdrop");
  runAsDlg.dispatchEvent({ type: "pointerdown", target: runAsDlg });
  runAsDlg.dispatchEvent({ type: "click", target: runAsDlg });
  assert.equal(runAsDlg.open, false, "openRunAsUserModal must close on direct backdrop click");
});

test("renderRemoteBrowseBody preserves user-typed pathInp across async remoteBrowse and updates on folder click", async (t) => {
  const body = installFakeDOM(t);
  const prevRemoteList = rpc.remoteList;
  const prevRemoteBrowse = rpc.remoteBrowse;
  t.after(() => {
    rpc.remoteList = prevRemoteList;
    rpc.remoteBrowse = prevRemoteBrowse;
  });

  const initialBrowse = makeDeferred();
  let browseCalls = 0;
  rpc.remoteList = async () => ({
    hosts: [{ id: "dev", transport: "ssh", ssh: "dev.example.com" }],
    sshAliases: [],
  });
  rpc.remoteBrowse = async (_id, target) => {
    browseCalls += 1;
    if (browseCalls === 1) return initialBrowse.promise;
    return { path: target, home: "/home/alice", entries: [] };
  };

  const container = new FakeElement("div");
  body.appendChild(container);
  const renderPromise = renderRemoteBrowseBody(
    container,
    {
      setRemoteHosts: () => {},
      refreshLists: async () => {},
      openRemoteHostsDialog: () => {},
      openAndSelectProject: async () => {},
    },
    "dev",
    () => {},
  );
  await flushMicrotasks();

  const pathInp = container.findAll((n) => n.id === "rem-browse-path").at(0);
  assert.ok(pathInp);

  // User types a path while initial remoteBrowse is still pending.
  pathInp.value = "/opt/my-repo";
  // IME Enter must not trigger browse.
  pathInp.dispatchEvent({ type: "keydown", key: "Enter", isComposing: true });
  assert.equal(browseCalls, 1, "IME Enter in pathInp must not trigger remoteBrowse");

  initialBrowse.resolve({
    path: "/home/alice",
    home: "/home/alice",
    entries: [{ name: "src", path: "/home/alice/src", isDir: true }],
  });
  await renderPromise;

  assert.equal(
    pathInp.value,
    "/opt/my-repo",
    "async initial remoteBrowse must not overwrite user-typed pathInp",
  );

  // Explicitly clicking a directory row must update pathInp to the navigated folder.
  const dirRow = container
    .findAll((n) => n.tagName === "BUTTON" && n.findAll((c) => c.textContent?.includes("src/")).length > 0)
    .at(0);
  assert.ok(dirRow, "expected directory row button");
  dirRow.click();
  await flushMicrotasks();
  assert.equal(pathInp.value, "/home/alice/src", "clicking directory row must update pathInp");
});

test("renderRemoteHostsBody serializes overlapping loads without duplicating UI", async (t) => {
  const body = installFakeDOM(t);
  const prevRemoteList = rpc.remoteList;
  const prevRemoteRemove = rpc.remoteRemove;
  const prevRemoteSave = rpc.remoteSave;
  t.after(() => {
    rpc.remoteList = prevRemoteList;
    rpc.remoteRemove = prevRemoteRemove;
    rpc.remoteSave = prevRemoteSave;
  });

  const listGates = [makeDeferred(), makeDeferred()];
  let listCount = 0;
  rpc.remoteList = async () => {
    listCount += 1;
    if (listCount === 1) {
      return {
        hosts: [
          { id: "alpha", transport: "ssh", ssh: "alpha.example.com" },
          { id: "beta", transport: "ssh", ssh: "beta.example.com" },
        ],
        sshAliases: [],
      };
    }
    return listGates[listCount - 2].promise;
  };
  rpc.remoteRemove = async () => ({ ok: true });
  rpc.remoteSave = async (p) => ({ id: p.id, transport: "ssh", ssh: p.ssh });

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderRemoteHostsBody(
    container,
    { setRemoteHosts: () => {}, refreshLists: async () => {} },
    () => {},
  );

  // Trigger two overlapping reloads: Remove alpha (starts load #2) + Edit/Save beta (starts load #3).
  const removeBtns = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Remove");
  const editBtns = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Edit");
  removeBtns[0].click();
  const confirmDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  confirmDlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Remove Host").at(0).click();
  await flushMicrotasks();
  assert.equal(listCount, 2, "expected first reload in flight");

  editBtns[1].click();
  const editDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  editDlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save Changes").at(0).click();
  await flushMicrotasks();
  assert.equal(listCount, 3, "expected overlapping second reload in flight");

  // Resolve the newer load first, then the stale load.
  listGates[1].resolve({
    hosts: [{ id: "beta-latest", transport: "ssh", ssh: "beta.example.com" }],
    sshAliases: [],
  });
  await flushMicrotasks();
  listGates[0].resolve({
    hosts: [{ id: "stale-host", transport: "ssh", ssh: "stale.example.com" }],
    sshAliases: [],
  });
  await flushMicrotasks();

  assert.equal(
    container.findAll((n) => n.className === "sag-prov-header").length,
    1,
    "overlapping loads must not duplicate header",
  );
  assert.equal(
    container.findAll((n) => n.className === "list-group mb-3").length,
    1,
    "overlapping loads must not duplicate host list",
  );
  assert.equal(
    container.findAll((n) => n.textContent === "beta-latest").length,
    1,
    "latest load result must be rendered",
  );
  assert.equal(
    container.findAll((n) => n.textContent === "stale-host").length,
    0,
    "stale load result must be ignored",
  );
});

test("dialogs_remote.ts and remote_status.ts honor no-innerHTML, no-any, and no-em-dash rules", () => {
  for (const rel of ["../src/dialogs_remote.ts", "../src/remote_status.ts"]) {
    const abs = path.resolve(import.meta.dirname, rel);
    const src = fs.readFileSync(abs, "utf8");
    assert.equal(src.includes("innerHTML"), false, `${rel} must not use innerHTML`);
    assert.equal(src.includes("\u2014"), false, `${rel} must not contain em dashes`);
    assert.equal(/:\s*any\b|\bas\s+any\b/.test(src), false, `${rel} must not use any`);
  }
});
