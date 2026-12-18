import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { setTextIfChanged } from "../src/dom.ts";
import {
  COMPOSER_MAX_ROWS,
  COMPOSER_MIN_ROWS,
  FORCE_STOP_DELAY_MS,
  combineQueued,
  composerHeightPx,
  escapeAtSymbols,
  forceStopAvailable,
  formatDeadline,
  hasFileEdits,
  historyCursorOffset,
  notificationAuthToast,
  queuedPreview,
  shouldNavigateHistoryDown,
  shouldNavigateHistoryUp,
} from "../src/composer.ts";
import { buildInteractionCardDom, deadlineSpan } from "../src/interaction_card.ts";
import {
  abandonTurn,
  activateTurn,
  applyDaemonEvent,
  applySnapshotToSession,
  createSessionState,
} from "../src/state.ts";

function newSession() {
  return createSessionState({
    sessionId: "sess-q",
    root: "/workspace/app",
    mode: "agent",
    status: { mode: "agent" },
    latestSeq: 0,
  });
}

test("escapeAtSymbols matches the TUI pastebuffer rules", () => {
  const cases = [
    ["no at", "no at"],
    ["mail a@b.c", "mail a\\@b.c"],
    ["already \\@x", "already \\@x"],
    ["double \\\\@x", "double \\\\\\@x"],
    ["@a @b", "\\@a \\@b"],
  ];
  for (const [input, want] of cases) {
    assert.equal(escapeAtSymbols(input), want, input);
  }
});

test("composerHeightPx clamps between min and max rows", () => {
  const line = 20;
  const pad = 10;
  assert.equal(composerHeightPx(5, line, pad), COMPOSER_MIN_ROWS * line + pad);
  assert.equal(composerHeightPx(100, line, pad), 100);
  assert.equal(composerHeightPx(10_000, line, pad), COMPOSER_MAX_ROWS * line + pad);
  assert.equal(composerHeightPx(0, 0, -5), COMPOSER_MIN_ROWS * 20);
});

test("combineQueued and queuedPreview join prompts like the TUI flush", () => {
  assert.equal(combineQueued([]), null);
  assert.equal(queuedPreview([]), "");
  const img = { type: "image", mimeType: "image/png", data: "AA==" };
  const queue = [
    { text: "first", images: [] },
    { text: "", images: [img] },
    { text: "second\nline", images: [] },
  ];
  assert.deepEqual(combineQueued(queue), {
    text: "first\n\nsecond\nline",
    images: [img],
  });
  assert.equal(queuedPreview(queue), "first second line (+1 image(s))");
  assert.equal(queuedPreview([{ text: "", images: [img] }]), "1 image(s)");
  const long = queuedPreview([{ text: "x".repeat(200), images: [] }]);
  assert.equal(long.length, 80);
  assert.ok(long.endsWith("…"));
});

test("hasFileEdits needs a finished tool with a diff", () => {
  const tool = (state, diff) => ({
    kind: "tool",
    id: "t",
    tool: { state, diff },
  });
  assert.equal(hasFileEdits([]), false);
  assert.equal(hasFileEdits([tool("done", "")]), false);
  assert.equal(hasFileEdits([tool("running", "@@ -1 +1 @@")]), false);
  assert.equal(hasFileEdits([tool("done", "@@ -1 +1 @@")]), true);
});

test("formatDeadline counts down and handles bad input", () => {
  const now = Date.parse("2026-01-01T00:00:00Z");
  assert.equal(formatDeadline(undefined, now), "");
  assert.equal(formatDeadline("", now), "");
  assert.equal(formatDeadline("not a date", now), "");
  assert.equal(formatDeadline("2026-01-01T00:00:45Z", now), "Expires in 45s");
  assert.equal(formatDeadline("2026-01-01T00:02:05Z", now), "Expires in 2m 5s");
  assert.equal(formatDeadline("2025-12-31T23:59:00Z", now), "Expired");
});

test("notificationAuthToast warns when notifications are denied or unavailable", () => {
  assert.equal(notificationAuthToast(true), null);
  assert.match(notificationAuthToast(false) ?? "", /turned off/);
  assert.match(notificationAuthToast(false, new Error("no bundle id")) ?? "", /unavailable/);
  assert.match(notificationAuthToast(true, "send failed") ?? "", /unavailable/);
});

test("buildInteractionCardDom omits countdown when deadline is absent", (t) => {
  class MiniElement {
    constructor(tag) {
      this.tagName = tag.toUpperCase();
      this.className = "";
      this.id = "";
      this.textContent = "";
      this.title = "";
      this.value = "";
      this.attrs = {};
      this.children = [];
      this.listeners = new Map();
    }
    setAttribute(k, v) {
      this.attrs[k] = String(v);
    }
    appendChild(child) {
      this.children.push(child);
      return child;
    }
    addEventListener(type, fn) {
      this.listeners.set(type, fn);
    }
    findByClass(cls) {
      const out = [];
      const walk = (node) => {
        if (!node || typeof node !== "object") return;
        const classes = String(node.className ?? "").split(/\s+/);
        if (classes.includes(cls)) out.push(node);
        for (const c of node.children ?? []) walk(c);
      };
      walk(this);
      return out;
    }
  }

  const prevDoc = globalThis.document;
  globalThis.document = {
    createElement: (tag) => new MiniElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };
  t.after(() => {
    globalThis.document = prevDoc;
  });

  const now = Date.parse("2026-01-01T00:00:00Z");
  assert.equal(deadlineSpan(undefined, now), null);
  assert.equal(deadlineSpan("", now), null);

  let chosen = "";
  const confirmNoDeadline = buildInteractionCardDom(
    {
      interactionId: "int-1",
      kind: "confirm",
      toolName: "edit",
      text: "Edit sword.py",
    },
    {
      onConfirm: (d) => {
        chosen = d;
      },
      onAsk: () => {},
    },
    now,
  );
  assert.equal(
    confirmNoDeadline.findByClass("sag-deadline").length,
    0,
    "confirm card without deadline must not render a countdown span",
  );
  const allowOnceBtn = confirmNoDeadline.findByClass("btn-success")[0];
  assert.ok(allowOnceBtn, "expected Allow Once button");
  allowOnceBtn.listeners.get("click")({});
  assert.equal(chosen, "once");

  const askNoDeadline = buildInteractionCardDom(
    {
      interactionId: "int-2",
      kind: "ask",
      question: "Continue?",
      options: [{ label: "Yes" }],
    },
    { onConfirm: () => {}, onAsk: () => {} },
    now,
  );
  assert.equal(
    askNoDeadline.findByClass("sag-deadline").length,
    0,
    "ask card without deadline must not render a countdown span",
  );

  const confirmWithDeadline = buildInteractionCardDom(
    {
      interactionId: "int-3",
      kind: "confirm",
      toolName: "write_file",
      deadline: "2026-01-01T00:01:30Z",
    },
    { onConfirm: () => {}, onAsk: () => {} },
    now,
  );
  const dlNodes = confirmWithDeadline.findByClass("sag-deadline");
  assert.equal(dlNodes.length, 1);
  assert.equal(dlNodes[0].textContent, "Expires in 1m 30s");
});

test("forceStopAvailable waits FORCE_STOP_DELAY_MS after cancel", () => {
  assert.equal(forceStopAvailable(0, 1e9), false);
  assert.equal(forceStopAvailable(1000, 1000 + FORCE_STOP_DELAY_MS - 1), false);
  assert.equal(forceStopAvailable(1000, 1000 + FORCE_STOP_DELAY_MS), true);
});

test("abandonTurn settles the turn and ignores its late events", () => {
  const st = newSession();
  assert.equal(abandonTurn(st), false);
  activateTurn(st, "turn-1", 1);
  st.cancelRequestedAtMs = 5;
  applyDaemonEvent(st, { sessionId: "sess-q", seq: 1, type: "text", turnId: "turn-1", text: "hi" });
  st.items.push({ kind: "tool", id: "run", tool: { state: "running", diff: "" } });

  assert.equal(abandonTurn(st), true);
  assert.equal(st.activeTurnId, "");
  assert.equal(st.abandonedTurnId, "turn-1");
  assert.equal(st.cancelRequestedAtMs, 0);
  assert.equal(st.items.find((i) => i.id === "run").tool.state, "error");
  assert.equal(st.items.at(-1).text, "Stopped waiting for the turn.");

  const before = st.items.length;
  applyDaemonEvent(st, { sessionId: "sess-q", seq: 2, type: "text", turnId: "turn-1", text: "late" });
  assert.equal(st.items.length, before);
  assert.equal(st.activeTurnId, "", "late events must not revive the turn");

  applyDaemonEvent(st, { sessionId: "sess-q", seq: 3, type: "turn_done", turnId: "turn-1" });
  assert.equal(st.abandonedTurnId, "");
  assert.equal(st.activeTurnId, "");
});

test("snapshots carry the queue and the abandoned turn while it still runs", () => {
  const st = newSession();
  activateTurn(st, "turn-9", 1);
  abandonTurn(st);
  st.queued.push({ text: "later", images: [] });
  const snap = (activeTurn) => ({
    session: st.handle,
    latestSeq: 4,
    activeTurn,
    transcript: [],
  });

  const stillRunning = applySnapshotToSession(st, snap("turn-9"));
  assert.equal(stillRunning.activeTurnId, "");
  assert.equal(stillRunning.abandonedTurnId, "turn-9");
  assert.deepEqual(stillRunning.queued, [{ text: "later", images: [] }]);

  const finished = applySnapshotToSession(st, snap(""));
  assert.equal(finished.abandonedTurnId, "");
  assert.equal(finished.activeTurnId, "");
});

test("setTextIfChanged preserves child Text node identity when text is unchanged", () => {
  let child = { nodeValue: "" };
  let writes = 0;
  let value = "";
  const fakeButton = {
    get firstChild() {
      return child;
    },
    get textContent() {
      return value;
    },
    set textContent(next) {
      writes++;
      value = next;
      // Mirrors DOM spec: assigning textContent replaces child Text nodes.
      child = { nodeValue: next };
    },
  };

  setTextIfChanged(fakeButton, "Stop");
  const stopNode = fakeButton.firstChild;
  assert.equal(writes, 1);

  // Repeated 80ms ticks with the same label must not replace the Text node,
  // otherwise WebKit drops click events between mousedown and mouseup.
  for (let i = 0; i < 5; i++) {
    setTextIfChanged(fakeButton, "Stop");
  }
  assert.equal(writes, 1);
  assert.equal(fakeButton.firstChild, stopNode);

  setTextIfChanged(fakeButton, "Stopping…");
  assert.equal(writes, 2);
  assert.notEqual(fakeButton.firstChild, stopNode);
});

test("workspace cancel button and turn_done queue handling guard DOM writes and restore on cancel", () => {
  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  assert.match(wsSrc, /setTextIfChanged\(this\.cancelBtn,\s*nextLabel\)/);
  assert.match(wsSrc, /setTextIfChanged\(this\.sendBtn,\s*nextSendLabel\)/);
  assert.match(
    wsSrc,
    /const wasCancelRequested = ev\.type === "turn_done" && state\.cancelRequestedAtMs > 0;/,
  );
  assert.match(
    wsSrc,
    /void rpc\.cancel\(cur\.handle\.sessionId,\s*turnId\)\.catch\(\(\) => undefined\);/,
  );
});

test("Send button shares active mode pill color, gradient, and outline tokens across all modes", () => {
  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  const cssSrc = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
  assert.match(wsSrc, /btn\(\s*"Send",\s*"btn btn-sm sag-send-btn px-3"/);
  assert.match(wsSrc, /this\.sendBtn\.dataset\["mode"\]\s*=\s*footer\.composerMode/);
  for (const mode of ["agent", "plan", "ask", "debug"]) {
    assert.match(cssSrc, new RegExp(`\\.btn\\.sag-send-btn\\[data-mode="${mode}"\\]`));
  }
  assert.match(cssSrc, /\.sag-mode-pill\[aria-pressed="true"\],\s*\.btn\.sag-send-btn\s*\{/);
});

test("history navigation helpers enforce TUI caret parity and cursor placement", () => {
  // ArrowUp only navigates history when the caret is collapsed at offset 0.
  assert.equal(shouldNavigateHistoryUp(0, 0), true);
  assert.equal(shouldNavigateHistoryUp(1, 1), false);
  assert.equal(shouldNavigateHistoryUp(0, 4), false);
  assert.equal(shouldNavigateHistoryUp(3, 5), false);

  // ArrowDown only navigates history when the caret is collapsed at text.length.
  assert.equal(shouldNavigateHistoryDown(0, 0, 0), true);
  assert.equal(shouldNavigateHistoryDown(12, 12, 12), true);
  assert.equal(shouldNavigateHistoryDown(12, 11, 11), false);
  assert.equal(shouldNavigateHistoryDown(12, 0, 12), false);
  assert.equal(shouldNavigateHistoryDown(12, 4, 12), false);

  // Stepping up places caret at 0 so repeated ArrowUp steps straight back;
  // stepping down places caret at end so repeated ArrowDown steps forward.
  assert.equal(historyCursorOffset("up", "line 1\nline 2"), 0);
  assert.equal(historyCursorOffset("up", ""), 0);
  assert.equal(historyCursorOffset("down", "line 1\nline 2"), "line 1\nline 2".length);
  assert.equal(historyCursorOffset("down", ""), 0);
});

test("workspace composer guards history isolation, double-send, completions, Escape repeat, and focus", () => {
  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  assert.match(wsSrc, /private readonly sessionInputHistory = new Map<string, InputHistory>\(\);/);
  assert.match(wsSrc, /this\.sessionInputHistory\.delete\(sessionId\);/);
  assert.match(wsSrc, /if \(this\.submittingComposer\) return;/);
  assert.match(wsSrc, /if \(isIMEComposing\(ev\) \|\| ev\.repeat\) return;/);
  assert.match(
    wsSrc,
    /if \(reqSeq !== this\.completeSeq \|\| cur\.handle\.sessionId !== this\.activeSessionId\) return;/,
  );
  assert.match(wsSrc, /if \(cursor < this\.completionReplaceFrom\)/);
  assert.match(
    wsSrc,
    /this\.composerInput\.focus\(\{\s*preventScroll:\s*true\s*\}\);/,
  );
});
