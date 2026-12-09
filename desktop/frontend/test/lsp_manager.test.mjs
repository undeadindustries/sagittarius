// Lifecycle tests for the editor language-server session manager
// (src/lsp/session.ts), its relay transport, URI mapping, and language map.
// The bridge API, client factory, and timers are faked; nothing here touches
// Wails, CodeMirror, or the DOM.
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  LSP_TOO_LARGE_STATUS,
  MAX_LSP_DOC_WIRE_BYTES,
  lspDocFits,
  lspLanguageIdForPath,
  lspWireBytes,
} from "../src/lsp/languages.ts";
import {
  BUSY_RETRY_MS,
  BUSY_STATUS,
  COLLAPSE_GRACE_MS,
  CRASH_LOOP_STATUS_SUFFIX,
  FAILURE_WINDOW_MS,
  FLASH_STATUS_MS,
  IDLE_GRACE_MS,
  LspSessionManager,
  START_RETRY_BACKOFF_MS,
  lspMessageDocumentUri,
  unavailableStatus,
} from "../src/lsp/session.ts";
import { LspMessageTooLargeError, MAX_LSP_CLIENT_MESSAGE_BYTES, RelayTransport } from "../src/lsp/transport.ts";
import { displayPathForUri, fileUriPath, relPathToUri, sameFileUri, uriToRelPath } from "../src/lsp/uri.ts";

// ---- Fakes ----

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

/** Lets queued promise callbacks run. */
function tick() {
  return new Promise((resolve) => setImmediate(resolve));
}

/** Several ticks: a start waits for earlier stops to settle before calling lsp/start. */
async function settle() {
  for (let i = 0; i < 4; i++) await tick();
}

class FakeTimers {
  constructor() {
    this.t = 0;
    this.nextId = 1;
    this.tasks = new Map();
  }
  set(fn, ms) {
    const id = this.nextId++;
    this.tasks.set(id, { at: this.t + ms, fn });
    return id;
  }
  clear(id) {
    this.tasks.delete(id);
  }
  now() {
    return this.t;
  }
  advance(ms) {
    const target = this.t + ms;
    for (;;) {
      let due = null;
      for (const [id, task] of this.tasks) {
        if (task.at <= target && (due === null || task.at < due[1].at)) due = [id, task];
      }
      if (!due) break;
      this.tasks.delete(due[0]);
      this.t = due[1].at;
      due[1].fn();
    }
    this.t = target;
  }
}

class FakeApi {
  constructor() {
    this.starts = [];
    this.sends = [];
    this.stops = [];
    this.sendImpl = () => Promise.resolve();
    /** Replace to control when lsp/stop settles. */
    this.stopImpl = () => Promise.resolve();
  }
  start(params) {
    const d = deferred();
    this.starts.push({ params, ...d });
    return d.promise;
  }
  send(params) {
    this.sends.push(params);
    return this.sendImpl(params);
  }
  stop(params) {
    this.stops.push(params.sessionId);
    return this.stopImpl(params);
  }
  /** Resolves the most recent start call. */
  answer(result) {
    const last = this.starts[this.starts.length - 1];
    assert.ok(last, "no pending start");
    last.resolve(result);
  }
}

class FakeClientFactory {
  constructor() {
    this.clients = [];
    this.create = (init) => {
      const ready = deferred();
      const client = {
        init,
        ready,
        transport: null,
        syncs: 0,
        disconnected: false,
        connect(transport) {
          client.transport = transport;
          return ready.promise;
        },
        extensionFor(uri, languageId) {
          return { uri, languageId, client };
        },
        sync() {
          client.syncs++;
        },
        disconnect() {
          client.disconnected = true;
        },
      };
      this.clients.push(client);
      return client;
    };
  }
  get last() {
    return this.clients[this.clients.length - 1];
  }
}

function makeBinding(relPath, { root = "/w", languageId = "go", hostId } = {}) {
  const b = {
    ref: hostId ? { root, hostId } : { root },
    languageId,
    rel: relPath,
    attached: null,
    attachCount: 0,
    detachCount: 0,
    statuses: [],
    focus: false,
    opened: [],
    tooLarge: 0,
    onTooLarge() {
      b.tooLarge++;
    },
    relPath: () => b.rel,
    attach(ext) {
      b.attached = ext;
      b.attachCount++;
    },
    detach() {
      b.attached = null;
      b.detachCount++;
    },
    setStatus(s) {
      b.statuses.push(s);
    },
    hasFocus: () => b.focus,
    openFile(rel) {
      b.opened.push(rel);
      return Promise.resolve({ view: rel });
    },
    get status() {
      return b.statuses[b.statuses.length - 1] ?? null;
    },
  };
  return b;
}

function setup({ supported = true, panelOpen = true } = {}) {
  const api = new FakeApi();
  const clients = new FakeClientFactory();
  const timers = new FakeTimers();
  const mgr = new LspSessionManager({ api, createClient: clients.create, timers, supported, panelOpen });
  return { api, clients, timers, mgr };
}

const GOPLS_OK = { available: true, sessionId: "s1", rootUri: "file:///w", server: "gopls" };

/** Opens a binding and drives its session to ready. */
async function openReady(env, binding, result = GOPLS_OK) {
  env.mgr.open(binding);
  env.api.answer(result);
  await tick();
  env.clients.last.ready.resolve();
  await tick();
}

// ---- Session lifecycle ----

describe("lsp session: lazy start and sharing", () => {
  it("starts on the first open, shares the session, and attaches after start", async () => {
    const env = setup();
    const b1 = makeBinding("main.go");
    const b2 = makeBinding("pkg/util.go");
    env.mgr.open(b1);
    assert.equal(env.api.starts.length, 1);
    assert.deepEqual(env.api.starts[0].params, { ref: { root: "/w" }, languageId: "go" });
    assert.deepEqual(b1.status, { kind: "starting", text: "Language server: starting" });

    env.mgr.open(b2);
    assert.equal(env.api.starts.length, 1, "second tab joins the pending session");
    assert.equal(b1.attached, null);

    env.api.answer(GOPLS_OK);
    await tick();
    assert.equal(env.clients.clients.length, 1);
    assert.equal(env.clients.last.init.rootUri, "file:///w");
    assert.equal(b1.attached, null, "tabs attach only after initialize succeeds");
    assert.equal(b1.status.text, "gopls: starting");
    const b0 = makeBinding("early.go");
    env.mgr.open(b0);
    assert.equal(b0.attached, null, "a tab opened while initializing waits too");

    env.clients.last.ready.resolve();
    await tick();
    assert.equal(b1.attached.uri, "file:///w/main.go");
    assert.equal(b2.attached.uri, "file:///w/pkg/util.go");
    assert.equal(b0.attached.uri, "file:///w/early.go");
    assert.equal(b1.attached.languageId, "go");
    assert.deepEqual(b1.status, { kind: "ready", text: "gopls: ready" });
    assert.deepEqual(b2.status, { kind: "ready", text: "gopls: ready" });

    const b3 = makeBinding("other.go");
    env.mgr.open(b3);
    assert.equal(b3.attached.uri, "file:///w/other.go", "joins a running session immediately");
    assert.equal(b3.status.text, "gopls: ready");
    assert.equal(env.api.starts.length, 1);
  });

  it("keeps separate sessions per language, root, and host", () => {
    const env = setup();
    env.mgr.open(makeBinding("a.go"));
    env.mgr.open(makeBinding("a.py", { languageId: "python" }));
    env.mgr.open(makeBinding("a.go", { root: "/other" }));
    env.mgr.open(makeBinding("a.go", { hostId: "h1" }));
    assert.equal(env.api.starts.length, 4);
    assert.deepEqual(env.api.starts[3].params.ref, { root: "/w", hostId: "h1" });
  });

  it("shares one session across languages served by the same daemon server", async () => {
    const env = setup();
    const ts = makeBinding("a.ts", { languageId: "typescript" });
    const js = makeBinding("b.js", { languageId: "javascript" });
    env.mgr.open(ts);
    env.mgr.open(js);
    env.mgr.open(makeBinding("c.c", { languageId: "c" }));
    env.mgr.open(makeBinding("d.cpp", { languageId: "cpp" }));
    assert.equal(env.api.starts.length, 2, "typescript/javascript and c/cpp each share one start");
    env.api.starts[0].resolve({ available: true, sessionId: "s1", rootUri: "file:///w", server: "typescript-language-server" });
    await tick();
    assert.equal(env.clients.clients.length, 1);
    env.clients.last.ready.resolve();
    await tick();
    assert.equal(ts.attached.languageId, "typescript");
    assert.equal(js.attached.languageId, "javascript", "each document keeps its own languageId");
  });

  it("does not start when unsupported or with the panel collapsed", () => {
    const env = setup({ supported: false, panelOpen: false });
    const b = makeBinding("main.go");
    env.mgr.open(b);
    assert.equal(env.api.starts.length, 0);
    env.mgr.setSupported(true);
    assert.equal(env.api.starts.length, 0, "panel still collapsed");
    env.mgr.setPanelOpen(true);
    assert.equal(env.api.starts.length, 1);
  });

  it("sync pushes pending changes only while running", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.mgr.sync(b);
    env.api.answer(GOPLS_OK);
    await tick();
    env.mgr.sync(b);
    assert.equal(env.clients.last.syncs, 0, "not while initializing");
    env.clients.last.ready.resolve();
    await tick();
    env.mgr.sync(b);
    assert.equal(env.clients.last.syncs, 1);
  });

  it("does not attach a binding whose path cannot form a URI", async () => {
    const env = setup();
    const b = makeBinding("../escape.go");
    await openReady(env, b);
    assert.equal(b.attached, null);
  });
});

describe("lsp session: event routing and epochs", () => {
  it("delivers messages for the live session and drops everything else", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    const got = [];
    env.clients.last.transport.subscribe((m) => got.push(m));
    env.mgr.handleEvent({ type: "lsp_message", lspSessionId: "nope", lspMessage: "x" });
    env.mgr.handleEvent({ type: "lsp_message", lspMessage: "x" });
    env.mgr.handleEvent({ type: "terminal_output", lspSessionId: "s1", lspMessage: "x" });
    env.mgr.handleEvent({ type: "lsp_message", lspSessionId: "s1", lspMessage: '{"jsonrpc":"2.0"}' });
    assert.deepEqual(got, ['{"jsonrpc":"2.0"}']);

    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "stopped" });
    env.mgr.handleEvent({ type: "lsp_message", lspSessionId: "s1", lspMessage: "late" });
    assert.deepEqual(got, ['{"jsonrpc":"2.0"}'], "messages after exit are dropped");
  });

  it("stops a server whose start reply arrives after the session was stopped", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.mgr.close(b);
    env.timers.advance(IDLE_GRACE_MS);
    env.api.answer({ ...GOPLS_OK, sessionId: "late" });
    await tick();
    assert.deepEqual(env.api.stops, ["late"]);
    assert.equal(env.clients.clients.length, 0, "no client for a superseded start");
  });

  it("ignores a late ready from a previous epoch", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.api.answer(GOPLS_OK);
    await tick();
    const first = env.clients.last;
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "stopped" });
    first.ready.resolve();
    await tick();
    assert.equal(b.status.text, "gopls stopped. Edit to restart.");
  });

  it("restarts with a new epoch, session ID, and client", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    const before = env.mgr.describe(b);
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "idle" });
    assert.equal(b.status.text, "gopls paused while idle. Edit to resume.");
    env.mgr.touch(b);
    await openReadyAgain(env, { ...GOPLS_OK, sessionId: "s2" });
    const after = env.mgr.describe(b);
    assert.equal(after.lspId, "s2");
    assert.ok(after.epoch > before.epoch);
    assert.equal(env.clients.clients.length, 2);
    assert.equal(env.clients.clients[0].disconnected, true);
    assert.equal(b.attached.client, env.clients.last);
  });
});

async function openReadyAgain(env, result) {
  env.api.answer(result);
  await tick();
  env.clients.last.ready.resolve();
  await tick();
}

describe("lsp session: panel collapse and idle", () => {
  it("stops servers 60 seconds after the panel collapses and revives them on reopen", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.mgr.setPanelOpen(false);
    env.timers.advance(COLLAPSE_GRACE_MS - 1);
    assert.deepEqual(env.api.stops, []);
    env.timers.advance(1);
    assert.deepEqual(env.api.stops, ["s1"]);
    assert.equal(b.detachCount, 1);
    assert.equal(b.status, null);
    assert.equal(env.clients.last.disconnected, true);
    assert.equal(env.mgr.describe(b).state, "stopped");

    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 1, "edits while collapsed do not restart");

    env.mgr.setPanelOpen(true);
    await settle();
    assert.equal(env.api.starts.length, 2);
    await openReadyAgain(env, { ...GOPLS_OK, sessionId: "s2" });
    assert.equal(b.attached.uri, "file:///w/main.go");
    assert.equal(b.status.text, "gopls: ready");
  });

  it("keeps servers when the panel reopens inside the grace period", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.mgr.setPanelOpen(false);
    env.timers.advance(COLLAPSE_GRACE_MS / 2);
    env.mgr.setPanelOpen(true);
    env.timers.advance(COLLAPSE_GRACE_MS * 2);
    assert.deepEqual(env.api.stops, []);
    assert.equal(env.api.starts.length, 1);
  });

  it("stops a session that is still starting when the grace period ends", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.mgr.setPanelOpen(false);
    env.timers.advance(COLLAPSE_GRACE_MS);
    env.api.answer(GOPLS_OK);
    await tick();
    assert.deepEqual(env.api.stops, ["s1"], "the late process is stopped, not leaked");
    assert.equal(env.clients.clients.length, 0);
  });

  it("stops a session 60 seconds after its last tab closes", async () => {
    const env = setup();
    const b1 = makeBinding("a.go");
    const b2 = makeBinding("b.go");
    await openReady(env, b1);
    env.mgr.open(b2);
    env.mgr.close(b1);
    env.timers.advance(IDLE_GRACE_MS * 2);
    assert.deepEqual(env.api.stops, [], "another tab still uses it");
    env.mgr.close(b2);
    env.timers.advance(IDLE_GRACE_MS - 1);
    assert.deepEqual(env.api.stops, []);
    env.timers.advance(1);
    assert.deepEqual(env.api.stops, ["s1"]);
    assert.equal(env.mgr.describe(b2), null);
  });

  it("cancels the idle stop when a tab reopens inside the grace period", async () => {
    const env = setup();
    const b = makeBinding("a.go");
    await openReady(env, b);
    env.mgr.close(b);
    env.timers.advance(IDLE_GRACE_MS / 2);
    const again = makeBinding("a.go");
    env.mgr.open(again);
    env.timers.advance(IDLE_GRACE_MS * 2);
    assert.deepEqual(env.api.stops, []);
    assert.equal(again.attached.uri, "file:///w/a.go");
  });

  it("turning the capability off stops every session", async () => {
    const env = setup();
    const b = makeBinding("a.go");
    await openReady(env, b);
    env.mgr.setSupported(false);
    assert.deepEqual(env.api.stops, ["s1"]);
    assert.equal(b.status, null);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 1);
  });

  it("dispose stops live servers and clears timers", async () => {
    const env = setup();
    const b = makeBinding("a.go");
    await openReady(env, b);
    env.mgr.setPanelOpen(false);
    env.mgr.dispose();
    assert.deepEqual(env.api.stops, ["s1"]);
    assert.equal(env.timers.tasks.size, 0);
  });
});

describe("lsp session: server exit and failures", () => {
  it("marks a stopped server and restarts it lazily without calling stop", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "evicted" });
    assert.deepEqual(env.api.stops, []);
    assert.equal(b.detachCount, 1);
    assert.deepEqual(b.status, {
      kind: "warn",
      text: "gopls stopped (slot needed by another project). Edit to restart.",
    });
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 2);
  });

  it("turns the session off after a protocol violation", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "violation" });
    assert.equal(env.mgr.describe(b).state, "off");
    assert.match(b.status.text, /^gopls turned off after a blocked request\./);
    env.mgr.touch(b);
    env.mgr.open(makeBinding("other.go"));
    assert.equal(env.api.starts.length, 1, "never restarts after a violation");
  });

  it("treats an unknown exit reason as a crash", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "weird" });
    assert.equal(b.status.text, "gopls stopped (crashed). Edit to restart.");
  });

  it("turns a crash-looping server off", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    for (let n = 1; n <= 3; n++) {
      env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: `s${n}`, lspReason: "crashed" });
      env.timers.advance(1_000);
      env.mgr.touch(b);
      if (n < 3) await openReadyAgain(env, { ...GOPLS_OK, sessionId: `s${n + 1}` });
    }
    assert.equal(env.mgr.describe(b).state, "off");
    assert.equal(b.status.text, `gopls ${CRASH_LOOP_STATUS_SUFFIX}`);
    assert.equal(env.api.starts.length, 3);
  });

  it("forgives crashes that are far apart", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    for (let n = 1; n <= 4; n++) {
      env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: `s${n}`, lspReason: "overflow" });
      assert.equal(b.status.text, "gopls stopped (too much output). Edit to restart.");
      env.timers.advance(FAILURE_WINDOW_MS);
      env.mgr.touch(b);
      await openReadyAgain(env, { ...GOPLS_OK, sessionId: `s${n + 1}` });
    }
    assert.equal(env.mgr.describe(b).state, "running");
  });

  it("counts an initialize failure toward the crash-loop guard", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.api.answer(GOPLS_OK);
    await tick();
    env.clients.last.ready.reject(new Error("initialize timed out"));
    await tick();
    assert.deepEqual(env.api.stops, ["s1"]);
    assert.equal(b.status.text, "gopls could not start: initialize timed out");
    assert.equal(env.mgr.describe(b).state, "stopped");
    assert.equal(b.attached, null, "never attached to a client that failed to initialize");
  });

  it("does not leave unhandled rejections when initialize fails", async () => {
    const seen = [];
    const onRejection = (reason) => seen.push(reason);
    process.on("unhandledRejection", onRejection);
    try {
      const env = setup();
      const b = makeBinding("main.go");
      env.mgr.open(b);
      env.api.answer(GOPLS_OK);
      await tick();
      env.clients.last.ready.reject(new Error("initialize timed out"));
      await settle();
    } finally {
      process.off("unhandledRejection", onRejection);
    }
    assert.deepEqual(seen, []);
  });

  it("backs off after a failed start and turns off after repeated start failures", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.api.starts[0].reject(new Error("spawn failed"));
    await tick();
    assert.equal(b.status.text, "Language server could not start: spawn failed");
    env.mgr.touch(b);
    env.timers.advance(START_RETRY_BACKOFF_MS - 1);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 1, "no retry inside the backoff");
    env.timers.advance(1);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 2);
    env.api.starts[1].reject(new Error("spawn failed"));
    await tick();
    env.timers.advance(START_RETRY_BACKOFF_MS);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 3);
    env.api.starts[2].reject(new Error("spawn failed"));
    await tick();
    assert.equal(env.mgr.describe(b).state, "off");
    env.timers.advance(START_RETRY_BACKOFF_MS * 10);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 3);
  });

  it("reports busy slots on a limit error", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.api.starts[0].reject(new Error("lsp: all language server slots in use (-32025)"));
    await tick();
    assert.deepEqual(b.status, BUSY_STATUS);
    env.mgr.touch(b);
    env.timers.advance(BUSY_RETRY_MS - 1);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 1, "waits before asking again");
    env.timers.advance(1);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 2, "retries on the next edit after the wait");
    // Busy replies are not the server's fault and never count as crashes.
    for (let n = 2; n <= 5; n++) {
      env.api.starts[n - 1].reject(new Error("slots in use (-32025)"));
      await tick();
      assert.equal(env.mgr.describe(b).state, "stopped");
      env.timers.advance(BUSY_RETRY_MS);
      env.mgr.touch(b);
    }
    assert.equal(env.api.starts.length, 6);
  });

  it("reports other start errors", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.api.starts[0].reject("bridge unavailable");
    await tick();
    assert.deepEqual(b.status, { kind: "error", text: "Language server could not start: bridge unavailable" });
  });

  it("an unknown-session send error marks the session stopped without a stop call", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.api.sendImpl = () => Promise.reject(new Error("unknown lsp session (-32024)"));
    const transport = env.clients.last.transport;
    transport.send('{"jsonrpc":"2.0","method":"textDocument/didChange"}');
    await transport.flush();
    assert.deepEqual(env.api.sends[0], { sessionId: "s1", message: '{"jsonrpc":"2.0","method":"textDocument/didChange"}' });
    assert.deepEqual(env.api.stops, []);
    assert.equal(env.mgr.describe(b).state, "stopped");
    assert.equal(b.status.text, "gopls stopped. Edit to restart.");
  });

  it("other send errors stop the server and report the failure", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.api.sendImpl = () => Promise.reject(new Error("pipe closed"));
    const transport = env.clients.last.transport;
    transport.send("{}");
    await transport.flush();
    assert.deepEqual(env.api.stops, ["s1"]);
    assert.equal(b.status.text, "gopls stopped (pipe closed). Edit to restart.");
  });

  it("an oversized document unbinds only its own tab and keeps the server", async () => {
    const env = setup();
    const big = makeBinding("main.go");
    const other = makeBinding("other.go");
    await openReady(env, big);
    env.mgr.open(other);
    const transport = env.clients.last.transport;
    const payload = JSON.stringify({
      jsonrpc: "2.0",
      method: "textDocument/didChange",
      params: { textDocument: { uri: "file:///w/main.go", version: 2 }, contentChanges: [{ text: "x".repeat(MAX_LSP_CLIENT_MESSAGE_BYTES) }] },
    });
    transport.send(payload);
    await transport.flush();
    assert.equal(env.api.sends.length, 0);
    assert.equal(big.tooLarge, 1);
    assert.equal(other.tooLarge, 0);
    assert.deepEqual(env.api.stops, [], "the shared server keeps running");
    assert.equal(env.mgr.describe(other).state, "running");
    assert.equal(other.status.text, "gopls: ready");
  });

  it("an oversized message that matches no tab stops the server without counting a crash", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    for (let n = 1; n <= 4; n++) {
      const transport = env.clients.last.transport;
      transport.send("x".repeat(MAX_LSP_CLIENT_MESSAGE_BYTES + 1));
      await transport.flush();
      assert.equal(b.tooLarge, 0);
      assert.equal(env.mgr.describe(b).state, "stopped", `round ${n}`);
      assert.equal(b.status.text, "gopls stopped (file too large to send). Edit to restart.");
      env.mgr.touch(b);
      await settle();
      await openReadyAgain(env, { ...GOPLS_OK, sessionId: `s${n + 1}` });
    }
    assert.equal(env.mgr.describe(b).state, "running", "never escalates to off");
  });
});

describe("lsp session: recovering from off", () => {
  async function turnOff(env, b) {
    await openReady(env, b);
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "violation" });
    assert.equal(env.mgr.describe(b).state, "off");
  }

  it("closing every file and reopening one starts fresh", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await turnOff(env, b);
    assert.match(b.status.text, /To try again, close every file that uses it and reopen one\.$/);
    env.mgr.close(b);
    const again = makeBinding("main.go");
    env.mgr.open(again);
    assert.equal(env.api.starts.length, 2);
    assert.equal(again.status.text, "gopls: starting");
    await openReadyAgain(env, { ...GOPLS_OK, sessionId: "s2" });
    assert.equal(env.mgr.describe(again).state, "running");
  });

  it("a crash-looped session also recovers after its files close", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    for (let n = 1; n <= 3; n++) {
      env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: `s${n}`, lspReason: "crashed" });
      env.mgr.touch(b);
      if (n < 3) await openReadyAgain(env, { ...GOPLS_OK, sessionId: `s${n + 1}` });
    }
    assert.equal(env.mgr.describe(b).state, "off");
    assert.match(b.status.text, /To try again, close every file that uses it and reopen one\.$/);
    env.mgr.close(b);
    const again = makeBinding("main.go");
    env.mgr.open(again);
    assert.equal(env.api.starts.length, 4);
    // A fresh failure history: one more crash does not turn it off again.
    await openReadyAgain(env, { ...GOPLS_OK, sessionId: "s4" });
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s4", lspReason: "crashed" });
    assert.equal(env.mgr.describe(again).state, "stopped");
  });

  it("a reconnect clears off", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await turnOff(env, b);
    env.mgr.handleReconnected();
    assert.equal(b.status, null);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 2);
  });

  it("the idle stop leaves a clean, startable session", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.mgr.handleEvent({ type: "lsp_exit", lspSessionId: "s1", lspReason: "crashed" });
    env.mgr.close(b);
    env.timers.advance(IDLE_GRACE_MS);
    const again = makeBinding("main.go");
    env.mgr.open(again);
    await settle();
    assert.equal(env.api.starts.length, 2, "reopening after the idle stop starts a server");
    assert.equal(again.status.text, "gopls: starting");
  });
});

describe("lsp session: start and stop ordering", () => {
  it("waits for a pending stop before starting again", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    const stop = deferred();
    env.api.stopImpl = () => stop.promise;
    env.mgr.setPanelOpen(false);
    env.timers.advance(COLLAPSE_GRACE_MS);
    assert.deepEqual(env.api.stops, ["s1"]);
    env.mgr.setPanelOpen(true);
    await settle();
    assert.equal(env.api.starts.length, 1, "the restart waits for lsp/stop");
    assert.equal(b.status.text, "gopls: starting");
    stop.resolve();
    await settle();
    assert.equal(env.api.starts.length, 2);
    await openReadyAgain(env, GOPLS_OK); // The daemon may hand back the same ID.
    assert.equal(env.mgr.describe(b).state, "running");
    assert.deepEqual(env.api.stops, ["s1"], "no stop raced the new server");
  });

  it("a failed stop still unblocks the next start", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.api.stopImpl = () => Promise.reject(new Error("bridge gone"));
    const warn = console.warn;
    const warnings = [];
    console.warn = (...args) => warnings.push(args);
    try {
      env.mgr.setPanelOpen(false);
      env.timers.advance(COLLAPSE_GRACE_MS);
      env.mgr.setPanelOpen(true);
      await settle();
    } finally {
      console.warn = warn;
    }
    assert.equal(env.api.starts.length, 2);
    assert.equal(warnings.length, 1, "the stop failure is surfaced, not swallowed");
  });

  it("the stop of a superseded start blocks the next start", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.mgr.setPanelOpen(false);
    env.timers.advance(COLLAPSE_GRACE_MS);
    const stop = deferred();
    env.api.stopImpl = () => stop.promise;
    env.api.answer(GOPLS_OK);
    await tick();
    assert.deepEqual(env.api.stops, ["s1"]);
    env.mgr.setPanelOpen(true);
    await settle();
    assert.equal(env.api.starts.length, 1);
    stop.resolve();
    await settle();
    assert.equal(env.api.starts.length, 2);
  });
});

describe("lsp session: reconnect and availability", () => {
  it("treats every session as dead after a daemon reconnect", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    await openReady(env, b);
    env.mgr.handleReconnected();
    assert.deepEqual(env.api.stops, [], "old IDs belong to the previous connection");
    assert.equal(b.detachCount, 1);
    assert.equal(b.status.text, "gopls stopped (connection lost). Edit to restart.");
    env.mgr.handleEvent({ type: "lsp_message", lspSessionId: "s1", lspMessage: "{}" });
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 2);
  });

  it("re-checks unavailable servers after a reconnect", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.api.answer({ available: false, server: "gopls", reason: "not_installed", installHint: "go install golang.org/x/tools/gopls@latest" });
    await tick();
    assert.deepEqual(b.status, { kind: "warn", text: "gopls not installed (go install golang.org/x/tools/gopls@latest)" });
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 1, "unavailable is sticky until something changes");
    env.mgr.handleReconnected();
    assert.equal(b.status, null);
    env.mgr.touch(b);
    assert.equal(env.api.starts.length, 2);
  });

  it("unavailable copy", () => {
    assert.deepEqual(unavailableStatus({ available: false, server: "pyright", reason: "not_installed" }), {
      kind: "warn",
      text: "pyright not installed",
    });
    assert.deepEqual(unavailableStatus({ available: false, reason: "disabled" }), {
      kind: "muted",
      text: "Language features off for this workspace",
    });
    for (const reason of ["unsupported", "no_server", undefined]) {
      assert.deepEqual(unavailableStatus({ available: false, reason }), {
        kind: "muted",
        text: "No language server for this file type",
      });
    }
  });

  it("treats an available reply without a session ID or root as unavailable", async () => {
    const env = setup();
    const b = makeBinding("main.go");
    env.mgr.open(b);
    env.api.answer({ available: true, sessionId: "s1" });
    await tick();
    assert.equal(env.mgr.describe(b).state, "unavailable");
    assert.equal(env.clients.clients.length, 0);
  });
});

describe("lsp session: cross-file definition", () => {
  it("opens in-workspace targets through the focused tab", async () => {
    const env = setup();
    const b1 = makeBinding("a.go");
    const b2 = makeBinding("b.go");
    await openReady(env, b1);
    env.mgr.open(b2);
    b2.focus = true;
    const view = await env.clients.last.init.displayFile("file:///w/pkg/my%20file%23.go");
    assert.deepEqual(view, { view: "pkg/my file#.go" });
    assert.deepEqual(b2.opened, ["pkg/my file#.go"]);
    assert.deepEqual(b1.opened, []);
  });

  it("refuses targets outside the workspace and flashes a status", async () => {
    const env = setup();
    const b = makeBinding("a.go");
    await openReady(env, b);
    const view = await env.clients.last.init.displayFile("file:///usr/local/go/src/fmt/print.go");
    assert.equal(view, null);
    assert.deepEqual(b.opened, []);
    assert.deepEqual(b.status, {
      kind: "info",
      text: "Definition is outside the workspace: /usr/local/go/src/fmt/print.go",
    });
    env.timers.advance(FLASH_STATUS_MS);
    assert.equal(b.status.text, "gopls: ready");
  });

  it("refuses traversal and encoded-slash tricks", async () => {
    const env = setup();
    const b = makeBinding("a.go");
    await openReady(env, b);
    assert.equal(await env.clients.last.init.displayFile("file:///w/../etc/passwd"), null);
    assert.equal(await env.clients.last.init.displayFile("file:///w/a%2F..%2F..%2Fetc"), null);
    assert.equal(await env.clients.last.init.displayFile("https://w/a.go"), null);
    assert.deepEqual(b.opened, []);
  });
});

// ---- Transport ----

describe("lsp transport", () => {
  it("serializes sends even when the bridge answers out of order", async () => {
    const calls = [];
    const pending = [];
    const t = new RelayTransport((m) => {
      calls.push(m);
      const d = deferred();
      pending.push(d);
      return d.promise;
    }, () => assert.fail("no failure expected"));
    t.send("1");
    t.send("2");
    t.send("3");
    await tick();
    assert.deepEqual(calls, ["1"], "second send waits for the first");
    pending[0].resolve();
    await tick();
    assert.deepEqual(calls, ["1", "2"]);
    pending[1].resolve();
    await tick();
    pending[2].resolve();
    await t.flush();
    assert.deepEqual(calls, ["1", "2", "3"]);
  });

  it("drops sends after close, including queued ones", async () => {
    const calls = [];
    const first = deferred();
    const t = new RelayTransport((m) => {
      calls.push(m);
      return m === "1" ? first.promise : Promise.resolve();
    }, () => {});
    t.send("1");
    t.send("2");
    await tick();
    t.close();
    t.send("3");
    first.resolve();
    await t.flush();
    assert.deepEqual(calls, ["1"]);
    assert.equal(t.isClosed, true);
  });

  it("keeps sending after a failure and reports each failure", async () => {
    const calls = [];
    const failures = [];
    const t = new RelayTransport((m) => {
      calls.push(m);
      if (m === "bad") return Promise.reject(new Error("nope"));
      if (m === "throw") throw new Error("sync");
      return Promise.resolve();
    }, (err) => failures.push(err.message));
    t.send("bad");
    t.send("throw");
    t.send("good");
    await t.flush();
    assert.deepEqual(calls, ["bad", "throw", "good"]);
    assert.deepEqual(failures, ["nope", "sync"]);
  });

  it("does not report failures after close", async () => {
    let failures = 0;
    const d = deferred();
    const t = new RelayTransport(() => d.promise, () => failures++);
    t.send("x");
    await tick();
    t.close();
    d.reject(new Error("late"));
    await t.flush();
    assert.equal(failures, 0);
  });

  it("reports oversized messages asynchronously and never sends them", async () => {
    const calls = [];
    const failures = [];
    const t = new RelayTransport((m) => {
      calls.push(m.length);
      return Promise.resolve();
    }, (err) => failures.push(err));
    t.send("x".repeat(MAX_LSP_CLIENT_MESSAGE_BYTES + 1));
    assert.equal(failures.length, 0, "not reported synchronously");
    await t.flush();
    assert.equal(failures.length, 1);
    assert.ok(failures[0] instanceof LspMessageTooLargeError);
    assert.equal(failures[0].bytes, MAX_LSP_CLIENT_MESSAGE_BYTES + 1);
    assert.equal(failures[0].payload.length, MAX_LSP_CLIENT_MESSAGE_BYTES + 1, "keeps the payload to find its document");
    assert.deepEqual(calls, []);

    // Long in UTF-16 units but within the byte budget: sent.
    t.send("y".repeat(MAX_LSP_CLIENT_MESSAGE_BYTES));
    // Multi-byte text over the budget even though it has fewer code units.
    t.send("é".repeat(MAX_LSP_CLIENT_MESSAGE_BYTES / 2 + 1));
    await t.flush();
    assert.deepEqual(calls, [MAX_LSP_CLIENT_MESSAGE_BYTES]);
    assert.equal(failures.length, 2);
  });

  it("isolates a throwing subscriber and supports unsubscribe", () => {
    const t = new RelayTransport(() => Promise.resolve(), () => {});
    const got = [];
    const thrower = () => {
      throw new Error("bad json");
    };
    const keep = (m) => got.push(m);
    t.subscribe(thrower);
    t.subscribe(keep);
    const warn = console.warn;
    console.warn = () => {};
    try {
      t.deliver("a");
    } finally {
      console.warn = warn;
    }
    t.unsubscribe(thrower);
    t.deliver("b");
    t.close();
    t.deliver("c");
    assert.deepEqual(got, ["a", "b"]);
  });
});

// ---- URIs ----

describe("lsp uri mapping", () => {
  it("percent-encodes each path segment", () => {
    assert.equal(relPathToUri("file:///w", "a b/c#d?e%f.go"), "file:///w/a%20b/c%23d%3Fe%25f.go");
    assert.equal(relPathToUri("file:///w/", "src/main.go"), "file:///w/src/main.go");
    assert.equal(relPathToUri("file:///w", "日本/ü.go"), "file:///w/%E6%97%A5%E6%9C%AC/%C3%BC.go");
    assert.equal(relPathToUri("file:///w", "win\\style\\path.go"), "file:///w/win/style/path.go");
    assert.equal(relPathToUri("file:///my%20root", "x.go"), "file:///my%20root/x.go");
  });

  it("refuses unsafe relative paths and non-file roots", () => {
    for (const rel of ["", "/", "../x.go", "a/../../x.go", "a/./b.go", "a//b.go", "a\u0000.go"]) {
      assert.equal(relPathToUri("file:///w", rel), null, JSON.stringify(rel));
    }
    assert.equal(relPathToUri("https://w", "x.go"), null);
  });

  it("round-trips through uriToRelPath", () => {
    const names = ["main.go", "a b/c#d?e%f.go", "日本/ü.go", "deep/er/still/x.rs"];
    for (const root of ["file:///w", "file:///home/dev/my%20proj", "file:///c%3A/src/app"]) {
      for (const name of names) {
        const uri = relPathToUri(root, name);
        assert.equal(uriToRelPath(root, uri), name, `${root} ${name}`);
      }
    }
  });

  it("maps remote absolute roots", () => {
    assert.equal(uriToRelPath("file:///home/x/proj", "file:///home/x/proj/cmd/main.go"), "cmd/main.go");
    assert.equal(uriToRelPath("file:///home/x/proj", "file:///home/x/project/main.go"), null, "prefix of a sibling");
    assert.equal(uriToRelPath("file:///", "file:///etc/hosts"), "etc/hosts");
  });

  it("returns null outside the root, for the root itself, and for tricks", () => {
    const root = "file:///w";
    assert.equal(uriToRelPath(root, "file:///other/x.go"), null);
    assert.equal(uriToRelPath(root, "file:///w"), null);
    assert.equal(uriToRelPath(root, "file:///w/"), null);
    assert.equal(uriToRelPath(root, "file:///w/../etc/passwd"), null);
    assert.equal(uriToRelPath(root, "file:///w/a%2Fb.go"), null);
    assert.equal(uriToRelPath(root, "file:///w/a%5Cb.go"), null);
    assert.equal(uriToRelPath(root, "file:///w/a%00.go"), null);
    assert.equal(uriToRelPath(root, "file:///w/bad%E0%A4%A.go"), null);
    assert.equal(uriToRelPath(root, "file://evil.example/w/x.go"), null);
    assert.equal(uriToRelPath(root, "https://example.com/w/x.go"), null);
  });

  it("allows localhost authority, ignores query and fragment, normalizes drive letters", () => {
    assert.equal(uriToRelPath("file:///w", "file://localhost/w/x.go"), "x.go");
    assert.equal(uriToRelPath("file:///w", "file:///w/x.go#L10"), "x.go");
    assert.equal(uriToRelPath("file:///C:/src", "file:///c%3A/src/x.go"), "x.go");
    assert.equal(fileUriPath("file:///C:/src"), "/c:/src");
    assert.equal(fileUriPath("file:///w/"), "/w");
  });

  it("compares URIs by decoded path", () => {
    assert.ok(sameFileUri("file:///w/a%20b.go", "file:///w/a b.go"));
    assert.ok(sameFileUri("file:///C:/x.go", "file:///c%3A/x.go"));
    assert.ok(!sameFileUri("file:///w/a.go", "file:///w/b.go"));
    assert.ok(!sameFileUri("https://x/a", "https://x/b"));
    assert.ok(sameFileUri("https://x/a", "https://x/a"));
  });

  it("displays decoded paths", () => {
    assert.equal(displayPathForUri("file:///usr/lib/a%20b.h"), "/usr/lib/a b.h");
    assert.equal(displayPathForUri("jdt://contents/x"), "jdt://contents/x");
  });
});

// ---- Document size gate ----

describe("lsp document size", () => {
  it("lspWireBytes matches the JSON-escaped UTF-8 size", () => {
    const cases = {
      ascii: ["hello", 5],
      quote: ['"', 2],
      backslash: ["\\", 2],
      newline: ["\n", 2],
      tab: ["\t", 2],
      control: ["\u0001", 6],
      latin: ["é", 2],
      cjk: ["日", 3],
      emoji: ["😀", 4],
      lone: ["\ud800", 6],
    };
    for (const [name, [text, want]] of Object.entries(cases)) {
      assert.equal(lspWireBytes(text), want, name);
    }
    const mixed = 'a"b\\c\n\u0001é日😀\u007f\u2028x';
    assert.equal(lspWireBytes(mixed), Buffer.byteLength(JSON.stringify(mixed)) - 2);
  });

  it("lspDocFits counts bytes, not UTF-16 units", () => {
    assert.ok(lspDocFits(10, ["x".repeat(10)]));
    assert.ok(!lspDocFits(MAX_LSP_DOC_WIRE_BYTES + 1, []), "too many units can never fit");
    const ascii = "x".repeat(MAX_LSP_DOC_WIRE_BYTES);
    assert.ok(lspDocFits(ascii.length, [ascii]), "exactly at the limit fits");
    assert.ok(!lspDocFits(ascii.length + 1, [ascii, "x"]));
    // CJK: 3 bytes per unit, so fewer units than the limit still overflow.
    const cjkUnits = Math.floor(MAX_LSP_DOC_WIRE_BYTES / 3) + 1;
    const cjk = "日".repeat(cjkUnits);
    assert.ok(!lspDocFits(cjk.length, [cjk]));
    const cjkOk = "日".repeat(cjkUnits - 1);
    assert.ok(lspDocFits(cjkOk.length, [cjkOk]));
  });

  it("leaves room for the message envelope under the transport cap", () => {
    assert.ok(MAX_LSP_DOC_WIRE_BYTES < MAX_LSP_CLIENT_MESSAGE_BYTES);
    assert.equal(LSP_TOO_LARGE_STATUS.text, "File too large for language features");
  });

  it("lspMessageDocumentUri finds the document of a message", () => {
    const msg = (params) => JSON.stringify({ jsonrpc: "2.0", method: "x", params });
    assert.equal(lspMessageDocumentUri(msg({ textDocument: { uri: "file:///w/a.go" } })), "file:///w/a.go");
    assert.equal(lspMessageDocumentUri(msg({ textDocument: { uri: 5 } })), null);
    assert.equal(lspMessageDocumentUri(msg({ textDocument: null })), null);
    assert.equal(lspMessageDocumentUri(msg({})), null);
    assert.equal(lspMessageDocumentUri(JSON.stringify({ jsonrpc: "2.0", id: 1 })), null);
    assert.equal(lspMessageDocumentUri("null"), null);
    assert.equal(lspMessageDocumentUri("not json"), null);
  });
});

// ---- Language map ----

describe("lsp language map", () => {
  it("maps every supported extension", () => {
    const want = {
      go: "go", py: "python", ts: "typescript", tsx: "typescriptreact", js: "javascript",
      mjs: "javascript", cjs: "javascript", jsx: "javascriptreact", rs: "rust", c: "c",
      h: "c", cpp: "cpp", cc: "cpp", hpp: "cpp", java: "java",
    };
    for (const [ext, id] of Object.entries(want)) {
      assert.equal(lspLanguageIdForPath(`dir/file.${ext}`), id, ext);
    }
  });

  it("is case-insensitive and ignores unsupported or missing extensions", () => {
    assert.equal(lspLanguageIdForPath("Main.GO"), "go");
    assert.equal(lspLanguageIdForPath("win\\path\\x.Rs"), "rust");
    assert.equal(lspLanguageIdForPath("README.md"), null);
    assert.equal(lspLanguageIdForPath("Makefile"), null);
    assert.equal(lspLanguageIdForPath(".go"), null);
    assert.equal(lspLanguageIdForPath("dir.go/file"), null);
    assert.equal(lspLanguageIdForPath("trailing."), null);
  });
});
