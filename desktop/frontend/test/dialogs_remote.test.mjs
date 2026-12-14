import assert from "node:assert/strict";
import test from "node:test";
import { renderRemoteBrowseBody, renderRemoteHostsBody } from "../src/dialogs_remote.ts";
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
