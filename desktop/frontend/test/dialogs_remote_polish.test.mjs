import assert from "node:assert/strict";
import test from "node:test";
import { DialogController } from "../src/dialogs.ts";
import {
  normalizeRemoteBrowseStart,
  renderInlineAddHostForm,
  renderInlineRemoteFolderPicker,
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

async function flushMicrotasks(turns = 16) {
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

test("normalizeRemoteBrowseStart normalizes absolute, tilde, and relative inputs", () => {
  assert.equal(normalizeRemoteBrowseStart(""), "");
  assert.equal(normalizeRemoteBrowseStart("   "), "");
  assert.equal(normalizeRemoteBrowseStart("projects"), "");
  assert.equal(normalizeRemoteBrowseStart("relative/sub/dir"), "");
  assert.equal(normalizeRemoteBrowseStart("~"), "~/");
  assert.equal(normalizeRemoteBrowseStart("~/projects"), "~/");
  assert.equal(normalizeRemoteBrowseStart("~/projects/"), "~/projects/");
  assert.equal(normalizeRemoteBrowseStart("/srv/app"), "/srv/");
  assert.equal(normalizeRemoteBrowseStart("/srv/app/"), "/srv/app/");
  assert.equal(normalizeRemoteBrowseStart("/"), "/");
});

test("renderRemoteHostsBody clears stale hostStatus for saved host while preserving other hosts", async (t) => {
  const body = installFakeDOM(t);
  const prevList = rpc.remoteList;
  const prevTest = rpc.remoteTest;
  const prevSave = rpc.remoteSave;
  t.after(() => {
    rpc.remoteList = prevList;
    rpc.remoteTest = prevTest;
    rpc.remoteSave = prevSave;
  });

  const hosts = [
    { id: "alpha", transport: "ssh", ssh: "alpha.example.com", label: "Alpha" },
    { id: "beta", transport: "ssh", ssh: "beta.example.com", label: "Beta" },
  ];
  rpc.remoteList = async () => ({ hosts, sshAliases: [] });
  rpc.remoteTest = async (id) => {
    if (id === "alpha") {
      return { ok: false, error: "stale host key mismatch" };
    }
    return {
      ok: true,
      binaryStatus: "current",
      os: "linux",
      arch: "amd64",
      remoteVersion: "v0.30.2",
    };
  };
  rpc.remoteSave = async (params) => {
    const updated = { ...hosts[0], ...params };
    hosts[0] = updated;
    return updated;
  };

  const ws = {
    setRemoteHosts: () => {},
    refreshLists: async () => {},
  };

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderRemoteHostsBody(container, ws, () => {});

  const testBtns = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Test");
  assert.equal(testBtns.length, 2);
  testBtns[0].click();
  testBtns[1].click();
  await flushMicrotasks();

  assert.equal(
    container.findAll((n) => n.textContent.includes("stale host key mismatch")).length,
    1,
    "expected initial error banner for alpha",
  );
  assert.equal(
    container.findAll((n) => n.textContent.includes("Sagittarius is up to date on Beta.")).length,
    1,
    "expected initial success banner for beta",
  );

  // Edit alpha and save; its stale error card must disappear while beta's card stays.
  const editBtns = container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Edit");
  editBtns[0].click();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  const saveBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Save Changes")
    .at(0);
  assert.ok(saveBtn);
  saveBtn.click();
  await flushMicrotasks();

  assert.equal(
    container.findAll((n) => n.textContent.includes("stale host key mismatch")).length,
    0,
    "stale Test error banner must be cleared after saving host",
  );
  assert.equal(
    container.findAll((n) => n.textContent.includes("Sagittarius is up to date on Beta.")).length,
    1,
    "other host status banners must be preserved",
  );
});

test("renderInlineAddHostForm wires IAP account and credentialsFile to save and Discover GCP VMs", async (t) => {
  const body = installFakeDOM(t);
  const prevSave = rpc.remoteSave;
  const prevDiscover = rpc.remoteDiscoverGCP;
  t.after(() => {
    rpc.remoteSave = prevSave;
    rpc.remoteDiscoverGCP = prevDiscover;
  });

  const savedPayloads = [];
  const discoverPayloads = [];
  const notices = [];
  const onSavedCalls = [];

  rpc.remoteSave = async (params) => {
    savedPayloads.push(params);
    return {
      id: params.id || params.iap?.instance || "vm",
      transport: params.transport,
      ssh: params.ssh,
      iap: params.iap,
    };
  };
  rpc.remoteDiscoverGCP = async (params) => {
    discoverPayloads.push(params);
    return {
      project: params.project || "proj-1",
      instances: [
        {
          name: "vm-a",
          zone: "us-central1-a",
          project: params.project || "proj-1",
          status: "RUNNING",
          alreadyConfigured: false,
        },
        {
          name: "vm-b",
          zone: "us-central1-b",
          project: params.project || "proj-1",
          status: "RUNNING",
          alreadyConfigured: false,
        },
      ],
    };
  };

  const panel = renderInlineAddHostForm({
    aliases: [],
    existingHosts: [],
    onNotice: (msg) => notices.push(msg),
    onSaved: (h) => {
      onSavedCalls.push(h);
    },
  });
  body.appendChild(panel);

  const iapToggle = panel.findAll((n) => n.id === "inline-transport-iap").at(0);
  assert.ok(iapToggle);
  iapToggle.click();

  const projectInp = panel.findAll((n) => n.id === "inline-iap-project").at(0);
  const instanceInp = panel.findAll((n) => n.id === "inline-iap-instance").at(0);
  const accountInp = panel.findAll((n) => n.id === "inline-iap-account").at(0);
  const credFileInp = panel.findAll((n) => n.id === "inline-iap-credfile").at(0);
  assert.ok(projectInp && instanceInp && accountInp && credFileInp);

  projectInp.value = "multi-acct-proj";
  instanceInp.value = "manual-vm";
  accountInp.value = "work@company.com";
  credFileInp.value = "/Users/dev/.config/gcloud/work-adc.json";

  // 1. Manual save passes account and credentialsFile inside iap.
  const addBtn = panel
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Add Host")
    .at(0);
  addBtn.click();
  await flushMicrotasks();

  assert.equal(savedPayloads.length, 1);
  assert.deepEqual(savedPayloads[0].iap, {
    project: "multi-acct-proj",
    instance: "manual-vm",
    account: "work@company.com",
    credentialsFile: "/Users/dev/.config/gcloud/work-adc.json",
  });

  // 2. Discover GCP VMs prefills account and credentialsFile and notifies when adding >1 VM.
  const discoverBtn = panel
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Discover GCP VMs…")
    .at(0);
  assert.ok(discoverBtn);
  discoverBtn.click();
  await flushMicrotasks();

  assert.equal(discoverPayloads.length, 1);
  assert.deepEqual(discoverPayloads[0], {
    project: "multi-acct-proj",
    account: "work@company.com",
    credentialsFile: "/Users/dev/.config/gcloud/work-adc.json",
  });

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  assert.equal(dlg.findAll((n) => n.id === "gcp-discover-account").at(0)?.value, "work@company.com");
  assert.equal(
    dlg.findAll((n) => n.id === "gcp-discover-credfile").at(0)?.value,
    "/Users/dev/.config/gcloud/work-adc.json",
  );
  const detailsEl = dlg.findAll((n) => n.tagName === "DETAILS").at(0);
  assert.equal(detailsEl?.open, true, "credential details should expand when prefilled");

  const selectRunningBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Select Running")
    .at(0);
  selectRunningBtn.click();
  const addSelectedBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Add Selected (2)")
    .at(0);
  assert.ok(addSelectedBtn);
  addSelectedBtn.click();
  await flushMicrotasks(24);

  assert.equal(notices.length, 1, "expected notice when adding multiple VMs from inline form");
  assert.match(notices[0], /Added 2 Google Cloud IAP hosts/);
  assert.match(notices[0], /vm-a/);
  assert.equal(onSavedCalls.at(-1)?.id, "vm-a");
});

test("renderRemoteBrowseBody surfaces multi-VM discovery notice as banner and toast", async (t) => {
  const body = installFakeDOM(t);
  const prevList = rpc.remoteList;
  const prevDiscover = rpc.remoteDiscoverGCP;
  const prevSave = rpc.remoteSave;
  const prevBrowse = rpc.remoteBrowse;
  t.after(() => {
    rpc.remoteList = prevList;
    rpc.remoteDiscoverGCP = prevDiscover;
    rpc.remoteSave = prevSave;
    rpc.remoteBrowse = prevBrowse;
  });

  const storedHosts = [];
  const toasts = [];
  rpc.remoteList = async () => ({ hosts: storedHosts, sshAliases: [] });
  rpc.remoteBrowse = async () => ({ path: "/home/dev", home: "/home/dev", entries: [] });
  rpc.remoteDiscoverGCP = async () => ({
    project: "proj-x",
    instances: [
      { name: "vm-1", zone: "us-central1-a", project: "proj-x", status: "RUNNING" },
      { name: "vm-2", zone: "us-central1-a", project: "proj-x", status: "RUNNING" },
    ],
  });
  rpc.remoteSave = async (params) => {
    const item = { id: params.id, transport: "gcp-iap", ssh: "", iap: params.iap };
    storedHosts.push(item);
    return item;
  };

  const ws = {
    setRemoteHosts: () => {},
    refreshLists: async () => {},
    showToast: (msg) => toasts.push(msg),
    openRemoteHostsDialog: () => {},
    openAndSelectProject: async () => {},
  };

  const container = new FakeElement("div");
  body.appendChild(container);
  await renderRemoteBrowseBody(container, ws, "", () => {}, false);

  const iapToggle = container.findAll((n) => n.id === "inline-transport-iap").at(0);
  iapToggle.click();
  const discoverBtn = container
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Discover GCP VMs…")
    .at(0);
  discoverBtn.click();
  await flushMicrotasks();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Select Running").at(0).click();
  dlg.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Add Selected (2)").at(0).click();
  await flushMicrotasks(24);

  assert.equal(toasts.length, 1);
  assert.match(toasts[0], /Added 2 Google Cloud IAP hosts/);
  const infoBanner = container
    .findAll((n) => n.className.includes("alert-info") && n.textContent.includes("Added 2"))
    .at(0);
  assert.ok(infoBanner, "expected inline info banner after multi-VM discovery");
});

test("Create & Open Workspace wraps remote projectCreate in binary skew prompt and retries", async (t) => {
  const body = installFakeDOM(t);
  const prevCreate = rpc.projectCreate;
  const prevBrowse = rpc.remoteBrowse;
  const prevProvision = rpc.remoteProvision;
  const prevAcceptSkew = rpc.remoteAcceptSkew;
  t.after(() => {
    rpc.projectCreate = prevCreate;
    rpc.remoteBrowse = prevBrowse;
    rpc.remoteProvision = prevProvision;
    rpc.remoteAcceptSkew = prevAcceptSkew;
  });

  rpc.remoteBrowse = async () => ({ path: "/srv", home: "/home/dev", entries: [] });

  let createAttempts = 0;
  let provisionCalls = 0;
  let acceptCalls = 0;
  const opened = [];
  const toasts = [];
  let mode = "missing";

  rpc.projectCreate = async (target, _initGit, hostId) => {
    createAttempts += 1;
    if (createAttempts === 1) {
      const err = new Error("remote binary skew");
      err.cause = {
        code: -32011,
        message: "remote binary skew",
        data: {
          hostId,
          reason: mode,
          installable: true,
          remoteVersion: mode === "outdated" ? "v0.29.0" : undefined,
          clientVersion: "v0.30.2",
        },
      };
      throw err;
    }
    return { root: target, hostId };
  };
  rpc.remoteProvision = async () => {
    provisionCalls += 1;
    return { installedVersion: "v0.30.2" };
  };
  rpc.remoteAcceptSkew = async () => {
    acceptCalls += 1;
  };

  const hosts = [{ id: "brain-vm", transport: "gcp-iap", ssh: "", label: "Brain VM" }];
  const ws = {
    getActiveSession: () => undefined,
    getRemoteHosts: () => hosts,
    getSelectedRemoteHostId: () => "brain-vm",
    getSSHAliases: () => [],
    isHostWindows: () => false,
    refreshLists: async () => {},
    showToast: (msg, isErr) => toasts.push({ msg, isErr: Boolean(isErr) }),
    openRunAsModal: () => {},
    openAndSelectProject: async (root, hostId) => {
      opened.push({ root, hostId });
    },
  };

  // 1. Missing binary -> Install -> retries projectCreate and opens project.
  const dc = new DialogController();
  dc.bindWorkspace(ws);
  dc.open("new-project");

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(0);
  const pathInp = dlg.findAll((n) => n.id === "new-proj-path").at(0);
  const createBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Create & Open Workspace")
    .at(0);
  pathInp.value = "/srv/newapp";
  createBtn.click();
  await flushMicrotasks();

  const skewDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.notEqual(skewDlg, dlg, "expected stacked Install Sagittarius modal");
  const installBtn = skewDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Install")
    .at(0);
  assert.ok(installBtn, "expected Install button on skew modal");
  installBtn.click();
  await flushMicrotasks(24);

  assert.equal(provisionCalls, 1);
  assert.equal(createAttempts, 2);
  assert.deepEqual(opened, [{ root: "/srv/newapp", hostId: "brain-vm" }]);
  assert.equal(toasts[0]?.msg, "Installed Sagittarius on Brain VM.");

  // 2. Cancelling the skew prompt leaves the modal open with NO raw -32011 error.
  createAttempts = 0;
  dc.open("new-project");
  const dlg2 = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  dlg2.findAll((n) => n.id === "new-proj-path").at(0).value = "/srv/cancel-test";
  dlg2
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Create & Open Workspace")
    .at(0)
    .click();
  await flushMicrotasks();

  const skewDlg2 = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const cancelBtn = skewDlg2
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Cancel")
    .at(0);
  assert.ok(cancelBtn);
  cancelBtn.click();
  await flushMicrotasks();

  assert.equal(createAttempts, 1, "must not retry projectCreate after cancel");
  assert.equal(
    dlg2.findAll((n) => n.className.includes("alert-danger")).length,
    0,
    "cancelling skew modal must not show raw error alert",
  );

  // 3. Outdated binary -> Connect Anyway -> remoteAcceptSkew + retry.
  mode = "outdated";
  createAttempts = 0;
  dlg2.findAll((n) => n.id === "new-proj-path").at(0).value = "/srv/accept-test";
  dlg2
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Create & Open Workspace")
    .at(0)
    .click();
  await flushMicrotasks();

  const skewDlg3 = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const connectBtn = skewDlg3
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Connect Anyway")
    .at(0);
  assert.ok(connectBtn, "expected Connect Anyway button for outdated remote binary");
  connectBtn.click();
  await flushMicrotasks(24);

  assert.equal(acceptCalls, 1);
  assert.equal(createAttempts, 2);
  assert.deepEqual(opened.at(-1), { root: "/srv/accept-test", hostId: "brain-vm" });
});

test("Edit Remote Host Browse normalizes Default Remote Path and picker offers Browse Home (~) recovery", async (t) => {
  const body = installFakeDOM(t);
  const prevList = rpc.remoteList;
  const prevBrowse = rpc.remoteBrowse;
  t.after(() => {
    rpc.remoteList = prevList;
    rpc.remoteBrowse = prevBrowse;
  });

  const browseCalls = [];
  rpc.remoteList = async () => ({
    hosts: [
      {
        id: "dev-vm",
        transport: "ssh",
        ssh: "dev.example.com",
        defaultRoot: "relative/typo",
      },
    ],
    sshAliases: [],
  });
  rpc.remoteBrowse = async (_hostId, dir) => {
    browseCalls.push(dir);
    if (dir === "/deleted/") {
      throw new Error("no such file or directory: /deleted/");
    }
    return {
      path: "/home/dev",
      home: "/home/dev",
      entries: [{ name: "workspace", path: "/home/dev/workspace", isDir: true }],
    };
  };

  const ws = {
    setRemoteHosts: () => {},
    refreshLists: async () => {},
  };

  // 1. Edit Remote Host -> Browse... normalizes relative Default Remote Path to "".
  const container = new FakeElement("div");
  body.appendChild(container);
  await renderRemoteHostsBody(container, ws, () => {});
  container.findAll((n) => n.tagName === "BUTTON" && n.textContent === "Edit").at(0).click();

  const dlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  assert.ok(dlg);
  const browseBtn = dlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Browse...")
    .at(0);
  assert.ok(browseBtn);
  browseBtn.click();
  await flushMicrotasks();

  assert.deepEqual(browseCalls, [""], "relative defaultRoot must normalize to empty home browse");

  // 2. Direct renderInlineRemoteFolderPicker error renders Browse Home (~) and recovers on click.
  browseCalls.length = 0;
  let picked = "";
  const picker = renderInlineRemoteFolderPicker({
    hostId: "dev-vm",
    initialPath: "/deleted/",
    onPick: (p) => {
      picked = p;
    },
    onClose: () => {},
  });
  body.appendChild(picker);
  await flushMicrotasks();

  assert.deepEqual(browseCalls, ["/deleted/"]);
  const chooseBtn = picker
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Choose This Folder")
    .at(0);
  assert.equal(chooseBtn.disabled, true, "Choose This Folder must remain disabled on error");

  const homeBtn = picker
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Browse Home (~)")
    .at(0);
  assert.ok(homeBtn, "expected Browse Home (~) recovery button on browse error");
  homeBtn.click();
  await flushMicrotasks();

  assert.deepEqual(browseCalls, ["/deleted/", ""]);
  assert.equal(chooseBtn.disabled, false, "Choose This Folder should re-enable after home loads");
  chooseBtn.click();
  assert.equal(picked, "/home/dev");
});

test("New Project and Open Project modals expose Temporary checkbox and General Chat", async (t) => {
  const body = installFakeDOM(t);
  const prevCreate = rpc.projectCreate;
  const prevListLocal = rpc.listLocalDirs;
  const opened = [];
  const generalCalls = [];
  t.after(() => {
    rpc.projectCreate = prevCreate;
    rpc.listLocalDirs = prevListLocal;
  });

  rpc.projectCreate = async (path, gitInit, hostId) => ({
    root: path,
    hostId,
    slug: "new-proj",
    sessions: 0,
  });
  rpc.listLocalDirs = async () => ({ path: "/Users/dev", home: "/Users/dev", entries: [] });

  const ws = {
    getActiveSession: () => undefined,
    getRemoteHosts: () => [],
    getSelectedRemoteHostId: () => "",
    getSSHAliases: () => [],
    isHostWindows: () => false,
    consumePendingOpenTemporary: () => false,
    showToast: () => {},
    refreshLists: async () => {},
    openRunAsModal: () => {},
    openAndSelectProject: async (root, hostId, opts) => {
      opened.push({ root, hostId, opts });
    },
    createGeneralSession: async (temporary) => {
      generalCalls.push(Boolean(temporary));
    },
  };

  const dc = new DialogController();
  dc.bindWorkspace(ws);

  // 1. New Project modal with Temporary checkbox checked.
  dc.open("new-project");
  const newDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const newPath = newDlg.findAll((n) => n.id === "new-proj-path").at(0);
  const newTemp = newDlg.findAll((n) => n.id === "new-proj-temp").at(0);
  assert.ok(newTemp, "expected #new-proj-temp checkbox in New Project modal");
  newPath.value = "/tmp/my-temp-proj";
  newTemp.checked = true;
  newDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Create & Open Workspace")
    .at(0)
    .click();
  await flushMicrotasks();
  assert.deepEqual(opened[0], {
    root: "/tmp/my-temp-proj",
    hostId: "",
    opts: { temporary: true },
  });

  // 2. Open Project modal with Temporary checkbox checked.
  dc.open("open-project");
  const openDlg = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  const openPath = openDlg.findAll((n) => n.id === "open-proj-path").at(0);
  const openTemp = openDlg.findAll((n) => n.id === "open-proj-temp").at(0);
  assert.ok(openTemp, "expected #open-proj-temp checkbox in Open Project modal");
  openPath.value = "/tmp/existing-proj";
  openTemp.checked = true;
  openDlg
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "Open Workspace")
    .at(0)
    .click();
  await flushMicrotasks();
  assert.deepEqual(opened[1], {
    root: "/tmp/existing-proj",
    hostId: "",
    opts: { temporary: true },
  });

  // 3. Open Project modal -> General Chat (No Project) honors Temporary checkbox.
  dc.open("open-project");
  const openDlg2 = body.findAll((n) => n.tagName === "DIALOG").at(-1);
  openDlg2.findAll((n) => n.id === "open-proj-temp").at(0).checked = true;
  openDlg2
    .findAll((n) => n.tagName === "BUTTON" && n.textContent === "General Chat (No Project)")
    .at(0)
    .click();
  await flushMicrotasks();
  assert.deepEqual(generalCalls, [true]);
});
