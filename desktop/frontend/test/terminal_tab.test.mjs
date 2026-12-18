import assert from "node:assert/strict";
import test from "node:test";
import { TERMINAL_ACK_THRESHOLD_BYTES, bytesToBase64 } from "../src/terminal_model.ts";
import { TerminalTab } from "../src/terminal_tab.ts";

class FakeClassList {
  constructor() {
    this.set = new Set();
  }
  setFromString(raw) {
    this.set.clear();
    for (const p of String(raw || "").split(/\s+/)) if (p) this.set.add(p);
  }
  contains(n) {
    return this.set.has(n);
  }
  toString() {
    return [...this.set].join(" ");
  }
}

class FakeNode {
  constructor() {
    this.parentNode = null;
    this.childNodes = [];
  }
  get firstChild() {
    return this.childNodes[0] ?? null;
  }
  appendChild(c) {
    if (c.parentNode) c.parentNode.removeChild(c);
    c.parentNode = this;
    this.childNodes.push(c);
    return c;
  }
  removeChild(c) {
    const i = this.childNodes.indexOf(c);
    if (i >= 0) {
      this.childNodes.splice(i, 1);
      c.parentNode = null;
    }
    return c;
  }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
}

class FakeText extends FakeNode {
  constructor(text) {
    super();
    this.textContent = text;
  }
}

class FakeElement extends FakeNode {
  constructor(tag) {
    super();
    this.tagName = String(tag).toUpperCase();
    this.id = "";
    this.title = "";
    this.value = "";
    this.disabled = false;
    this.attributes = new Map();
    this.classList = new FakeClassList();
    this.listeners = new Map();
  }
  get className() {
    return this.classList.toString();
  }
  set className(v) {
    this.classList.setFromString(v);
  }
  get hidden() {
    return this.attributes.has("hidden");
  }
  set hidden(v) {
    if (v) this.attributes.set("hidden", "");
    else this.attributes.delete("hidden");
  }
  get textContent() {
    return this.childNodes.map((c) => c.textContent ?? "").join("");
  }
  set textContent(v) {
    this.childNodes = [];
    if (v !== "" && v !== null && v !== undefined) this.appendChild(new FakeText(String(v)));
  }
  setAttribute(k, v) {
    this.attributes.set(k, String(v));
  }
  getAttribute(k) {
    return this.attributes.get(k) ?? null;
  }
  addEventListener(type, fn) {
    const arr = this.listeners.get(type) ?? [];
    arr.push(fn);
    this.listeners.set(type, arr);
  }
  click() {
    if (this.disabled) return;
    for (const fn of [...(this.listeners.get("click") ?? [])]) {
      fn({ target: this, preventDefault() {}, stopPropagation() {} });
    }
  }
  focus() {}
  select() {}
  querySelectorAll(sel) {
    const out = [];
    const visit = (n) => {
      for (const c of n.childNodes) {
        if (!(c instanceof FakeElement)) continue;
        if (sel.startsWith(".") ? c.classList.contains(sel.slice(1)) : c.tagName === sel.toUpperCase()) {
          out.push(c);
        }
        visit(c);
      }
    };
    visit(this);
    return out;
  }
  querySelector(sel) {
    return this.querySelectorAll(sel)[0] ?? null;
  }
}

function installFakeDom() {
  const prev = {
    document: globalThis.document,
    Node: globalThis.Node,
    HTMLElement: globalThis.HTMLElement,
  };
  const body = new FakeElement("body");
  globalThis.Node = FakeNode;
  globalThis.HTMLElement = FakeElement;
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createElementNS: (_ns, tag) => new FakeElement(tag),
    createTextNode: (t) => new FakeText(t),
  };
  return {
    body,
    restore() {
      for (const [k, v] of Object.entries(prev)) {
        if (v === undefined) delete globalThis[k];
        else globalThis[k] = v;
      }
    },
  };
}

test("TerminalTab disables toolbar when empty, hides exit banner immediately on kill, and disables Restart on click", async () => {
  const dom = installFakeDom();
  try {
    let releaseKill;
    let killCalls = 0;
    const fakeClient = {
      currentWorkspaceKey: () => "local:/repo",
      currentRef: () => ({ hostId: "", root: "/repo" }),
      currentEpoch: () => 1,
      isEpochCurrent: (e) => e === 1,
      setWorkspace: () => {},
      list: async () => [],
      create: async () => null,
      kill: async () => {
        killCalls++;
        await new Promise((r) => {
          releaseKill = r;
        });
      },
      detach: async () => {},
    };

    const tab = new TerminalTab(
      {
        isMac: true,
        onShowToast: () => {},
        onPromptRename: async () => null,
      },
      fakeClient,
    );

    const host = document.createElement("div");
    dom.body.appendChild(host);
    tab.render(host);

    const actionBtns = host.querySelectorAll(".sag-term-action-btn");
    // Order: [newBtn, findBtn, clearBtn, renameBtn, killBtn]
    assert.equal(actionBtns.length, 5);
    assert.equal(actionBtns[0].disabled, false, "New terminal button stays enabled");
    assert.equal(actionBtns[1].disabled, true, "Find disabled when no active terminal");
    assert.equal(actionBtns[2].disabled, true, "Clear disabled when no active terminal");
    assert.equal(actionBtns[3].disabled, true, "Rename disabled when no active terminal");
    assert.equal(actionBtns[4].disabled, true, "Kill disabled when no active terminal");

    // Simulate an exited terminal being active with an exit banner shown.
    tab["terminals"] = [
      { id: "term-1", title: "zsh", cwd: "/repo", running: false, exitCode: 1 },
    ];
    tab["activeTermId"] = "term-1";
    tab["renderPills"]();
    tab["renderExitBannerIfNeeded"]();

    assert.equal(actionBtns[1].disabled, false);
    assert.equal(actionBtns[2].disabled, false);
    assert.equal(actionBtns[3].disabled, false);
    assert.equal(actionBtns[4].disabled, false);

    const banner = host.querySelector(".sag-term-banner");
    const restartBtn = host.querySelector(".sag-term-restart-btn");
    assert.ok(banner && !banner.hidden);
    assert.ok(restartBtn && !restartBtn.disabled);

    // Clicking Restart immediately disables restartBtn and hides the exit banner before kill resolves.
    restartBtn.click();
    assert.equal(restartBtn.disabled, true, "restartBtn must disable on click");
    assert.equal(banner.hidden, true, "exit banner must hide immediately before client.kill resolves");
    assert.equal(killCalls, 1);
    assert.equal(actionBtns[1].disabled, true, "toolbar buttons disable immediately when activeTermId becomes null");

    releaseKill();
    await new Promise((r) => setTimeout(r, 0));
    tab.dispose();
  } finally {
    dom.restore();
  }
});

test("TerminalTab coalesces rapid onData keystrokes while a write is in flight and stops on dispose", async () => {
  const dom = installFakeDom();
  try {
    const writes = [];
    let releaseFirstWrite;
    let capturedOnData = null;

    const termInfo = { id: "term-1", title: "bash", cwd: "/repo", running: true };
    const fakeClient = {
      currentWorkspaceKey: () => "ssh:box:/repo",
      currentRef: () => ({ hostId: "box", root: "/repo" }),
      currentEpoch: () => 1,
      isEpochCurrent: (e) => e === 1,
      setWorkspace: () => {},
      list: async () => [termInfo],
      create: async () => null,
      attach: async () => ({ terminal: termInfo, replay: "" }),
      detach: async () => {},
      ack: () => {},
      resize: async () => {},
      writeText: async (_termId, text) => {
        writes.push(text);
        if (writes.length === 1) {
          await new Promise((r) => {
            releaseFirstWrite = r;
          });
        }
      },
      kill: async () => {},
    };

    const tab = new TerminalTab(
      {
        isMac: true,
        onShowToast: () => {},
        onPromptRename: async () => null,
      },
      fakeClient,
    );
    tab["loadXtermModule"] = async () => ({
      mountXtermInstance: (_hostEl, opts) => {
        capturedOnData = opts.onData;
        return {
          fit: () => ({ rows: 24, cols: 80 }),
          dimensions: () => ({ rows: 24, cols: 80 }),
          write: (_data, cb) => {
            if (cb) cb();
          },
          reset: () => {},
          clear: () => {},
          focus: () => {},
          dispose: () => {},
          findNext: () => false,
          findPrevious: () => false,
          clearSearch: () => {},
          syncThemeAndFont: () => {},
        };
      },
    });

    const host = document.createElement("div");
    dom.body.appendChild(host);
    tab.render(host);

    tab["terminals"] = [termInfo];
    tab["activeTermId"] = termInfo.id;
    await tab["mountAndAttach"](termInfo);

    assert.equal(typeof capturedOnData, "function", "expected onData callback to be wired");

    // Rapid keystrokes while the first write is still in flight must coalesce
    // into a single subsequent writeText call rather than chaining per key.
    capturedOnData("a");
    capturedOnData("b");
    capturedOnData("c");
    assert.deepEqual(writes, ["a"]);

    releaseFirstWrite();
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(writes, ["a", "bc"]);

    // Keystrokes after dispose must be ignored.
    tab.dispose();
    capturedOnData("z");
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(writes, ["a", "bc"]);
  } finally {
    dom.restore();
  }
});

test("TerminalTab skips acks for small output chunks (< 32 KiB) and sends one batched ack at threshold", async () => {
  const dom = installFakeDom();
  try {
    const acks = [];
    const termInfo = { id: "term-ack-1", title: "zsh", cwd: "/repo", running: true };
    const fakeClient = {
      currentWorkspaceKey: () => "/repo",
      currentRef: () => ({ hostId: "", root: "/repo" }),
      currentEpoch: () => 1,
      isEpochCurrent: (e) => e === 1,
      setWorkspace: () => {},
      list: async () => [termInfo],
      create: async () => null,
      attach: async () => ({ terminal: termInfo, replay: "" }),
      detach: async () => {},
      ack: (termId, bytes) => {
        acks.push({ termId, bytes });
      },
      resize: async () => {},
      writeText: async () => {},
      kill: async () => {},
    };

    const tab = new TerminalTab(
      {
        isMac: true,
        onShowToast: () => {},
        onPromptRename: async () => null,
      },
      fakeClient,
    );
    tab["loadXtermModule"] = async () => ({
      mountXtermInstance: () => ({
        fit: () => ({ rows: 24, cols: 80 }),
        dimensions: () => ({ rows: 24, cols: 80 }),
        write: (_data, cb) => {
          if (cb) cb();
        },
        reset: () => {},
        clear: () => {},
        focus: () => {},
        dispose: () => {},
        findNext: () => false,
        findPrevious: () => false,
        clearSearch: () => {},
        syncThemeAndFont: () => {},
      }),
    });

    const host = document.createElement("div");
    dom.body.appendChild(host);
    tab.render(host);
    tab["terminals"] = [termInfo];
    tab["activeTermId"] = termInfo.id;
    await tab["mountAndAttach"](termInfo);

    // Send several small interactive chunks well below 32 KiB and wait > 30ms.
    const smallChunk = bytesToBase64(new Uint8Array(1024));
    for (let i = 0; i < 4; i++) {
      tab.handleDaemonEvent({
        type: "terminal_output",
        root: "/repo",
        termId: termInfo.id,
        termData: smallChunk,
      });
    }
    await new Promise((r) => setTimeout(r, 45));
    assert.deepEqual(acks, [], "interactive output < 32 KiB must emit zero terminal/ack calls");

    // Crossing the 32 KiB threshold emits a single batched ack with total consumed bytes.
    const bigChunk = bytesToBase64(new Uint8Array(TERMINAL_ACK_THRESHOLD_BYTES - 4096));
    tab.handleDaemonEvent({
      type: "terminal_output",
      root: "/repo",
      termId: termInfo.id,
      termData: bigChunk,
    });
    assert.deepEqual(acks, [{ termId: termInfo.id, bytes: TERMINAL_ACK_THRESHOLD_BYTES }]);

    tab.dispose();
  } finally {
    dom.restore();
  }
});

test("TerminalTab clears buffered pendingInput when writeText rejects so stale keystrokes do not ambush later input", async () => {
  const dom = installFakeDom();
  try {
    const writes = [];
    let rejectFirstWrite;
    let capturedOnData = null;

    const termInfo = { id: "term-err-1", title: "bash", cwd: "/repo", running: true };
    const fakeClient = {
      currentWorkspaceKey: () => "/repo",
      currentRef: () => ({ hostId: "", root: "/repo" }),
      currentEpoch: () => 1,
      isEpochCurrent: (e) => e === 1,
      setWorkspace: () => {},
      list: async () => [termInfo],
      create: async () => null,
      attach: async () => ({ terminal: termInfo, replay: "" }),
      detach: async () => {},
      ack: () => {},
      resize: async () => {},
      writeText: async (_termId, text) => {
        writes.push(text);
        if (writes.length === 1) {
          await new Promise((_res, rej) => {
            rejectFirstWrite = rej;
          });
        }
      },
      kill: async () => {},
    };

    const tab = new TerminalTab(
      {
        isMac: true,
        onShowToast: () => {},
        onPromptRename: async () => null,
      },
      fakeClient,
    );
    tab["loadXtermModule"] = async () => ({
      mountXtermInstance: (_hostEl, opts) => {
        capturedOnData = opts.onData;
        return {
          fit: () => ({ rows: 24, cols: 80 }),
          dimensions: () => ({ rows: 24, cols: 80 }),
          write: (_data, cb) => {
            if (cb) cb();
          },
          reset: () => {},
          clear: () => {},
          focus: () => {},
          dispose: () => {},
          findNext: () => false,
          findPrevious: () => false,
          clearSearch: () => {},
          syncThemeAndFont: () => {},
        };
      },
    });

    const host = document.createElement("div");
    dom.body.appendChild(host);
    tab.render(host);
    tab["terminals"] = [termInfo];
    tab["activeTermId"] = termInfo.id;
    await tab["mountAndAttach"](termInfo);

    assert.equal(typeof capturedOnData, "function");

    // First write stays in flight while dangerous buffered keystrokes (including \r) arrive.
    capturedOnData("rm -rf /tmp/foo");
    capturedOnData(" && bad\r");
    assert.deepEqual(writes, ["rm -rf /tmp/foo"]);

    // Reject the in-flight write: buffered pendingInput must be discarded.
    rejectFirstWrite(new Error("pty disconnected"));
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(writes, ["rm -rf /tmp/foo"]);

    // Subsequent onData must send ONLY the new keystroke, never prepending stale buffered input.
    capturedOnData("ls\r");
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(writes, ["rm -rf /tmp/foo", "ls\r"]);

    tab.dispose();
  } finally {
    dom.restore();
  }
});

test("TerminalTab Find bar guards IME composition and closes on Escape from any find-bar control without bubbling", async () => {
  const dom = installFakeDom();
  try {
    const findNextCalls = [];
    const findPrevCalls = [];
    let clearSearchCalls = 0;
    let xtermFocusCalls = 0;
    const termInfo = { id: "term-find-1", title: "zsh", cwd: "/repo", running: true };
    const fakeClient = {
      currentWorkspaceKey: () => "/repo",
      currentRef: () => ({ hostId: "", root: "/repo" }),
      currentEpoch: () => 1,
      isEpochCurrent: (e) => e === 1,
      setWorkspace: () => {},
      list: async () => [termInfo],
      create: async () => null,
      attach: async () => ({ terminal: termInfo, replay: "" }),
      detach: async () => {},
      ack: () => {},
      resize: async () => {},
      writeText: async () => {},
      kill: async () => {},
    };

    const tab = new TerminalTab(
      {
        isMac: true,
        onShowToast: () => {},
        onPromptRename: async () => null,
      },
      fakeClient,
    );
    tab["loadXtermModule"] = async () => ({
      mountXtermInstance: () => ({
        fit: () => ({ rows: 24, cols: 80 }),
        dimensions: () => ({ rows: 24, cols: 80 }),
        write: (_data, cb) => {
          if (cb) cb();
        },
        reset: () => {},
        clear: () => {},
        focus: () => {
          xtermFocusCalls++;
        },
        dispose: () => {},
        findNext: (q) => {
          findNextCalls.push(q);
          return true;
        },
        findPrevious: (q) => {
          findPrevCalls.push(q);
          return true;
        },
        clearSearch: () => {
          clearSearchCalls++;
        },
        syncThemeAndFont: () => {},
      }),
    });

    const host = document.createElement("div");
    let hostEscapeCount = 0;
    host.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape") hostEscapeCount++;
    });
    dom.body.appendChild(host);
    tab.render(host);
    tab["terminals"] = [termInfo];
    tab["activeTermId"] = termInfo.id;
    await tab["mountAndAttach"](termInfo);

    const dispatchKeydown = (target, init) => {
      const ev = {
        key: "",
        shiftKey: false,
        isComposing: false,
        keyCode: 0,
        target,
        defaultPrevented: false,
        propagationStopped: false,
        preventDefault() {
          this.defaultPrevented = true;
        },
        stopPropagation() {
          this.propagationStopped = true;
        },
        ...init,
      };
      let cur = target;
      while (cur && !ev.propagationStopped) {
        for (const fn of [...(cur.listeners?.get("keydown") ?? [])]) {
          fn(ev);
        }
        cur = cur.parentNode;
      }
      return ev;
    };

    tab["toggleFindBar"]();
    const findBar = host.querySelector(".sag-term-findbar");
    const findInput = host.querySelector(".sag-term-find-input");
    const findButtons = findBar.querySelectorAll("button");
    assert.ok(findBar && !findBar.hidden);
    assert.ok(findInput);
    assert.equal(findButtons.length, 3);
    findInput.value = "error";

    // IME composing Enter/Escape must not trigger find or close the find bar.
    const imeEnter = dispatchKeydown(findInput, { key: "Enter", isComposing: true });
    assert.equal(imeEnter.defaultPrevented, false);
    assert.deepEqual(findNextCalls, []);

    const imeKey229 = dispatchKeydown(findInput, { key: "Enter", keyCode: 229 });
    assert.equal(imeKey229.defaultPrevented, false);
    assert.deepEqual(findNextCalls, []);

    const imeEsc = dispatchKeydown(findInput, { key: "Escape", isComposing: true });
    assert.equal(findBar.hidden, false, "IME Escape must not close find bar");
    assert.equal(imeEsc.defaultPrevented, false);

    // Normal Enter and Shift+Enter run findNext / findPrevious.
    dispatchKeydown(findInput, { key: "Enter" });
    dispatchKeydown(findInput, { key: "Enter", shiftKey: true });
    assert.deepEqual(findNextCalls, ["error"]);
    assert.deepEqual(findPrevCalls, ["error"]);

    // Escape from the Previous match (↑) button closes findBar and stops propagation before host.
    hostEscapeCount = 0;
    const prevBtn = findButtons[0];
    const escOnBtn = dispatchKeydown(prevBtn, { key: "Escape" });
    assert.equal(findBar.hidden, true, "Escape on find-bar button must close find bar");
    assert.equal(escOnBtn.defaultPrevented, true);
    assert.equal(escOnBtn.propagationStopped, true);
    assert.equal(hostEscapeCount, 0, "Escape must not bubble to outer workspace handler");
    assert.ok(clearSearchCalls >= 1);
    assert.ok(xtermFocusCalls >= 1);

    // Reopen and verify Escape from findInput also closes without bubbling.
    tab["toggleFindBar"]();
    assert.equal(findBar.hidden, false);
    const escOnInput = dispatchKeydown(findInput, { key: "Escape" });
    assert.equal(findBar.hidden, true);
    assert.equal(escOnInput.propagationStopped, true);
    assert.equal(hostEscapeCount, 0);

    tab.dispose();
  } finally {
    dom.restore();
  }
});
