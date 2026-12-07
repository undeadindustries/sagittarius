import assert from "node:assert/strict";
import test from "node:test";
import { matchSlashOp, operationNeedsArgs, serverDialogTarget } from "../src/slashops.ts";
import { ptyBytesForKey } from "../src/ptykeys.ts";
import {
  SHORTCUT_DEDUPE_MS,
  ShortcutDeduper,
  clientIsMac,
  cycleModelTarget,
  nextMode,
  primaryShortcutLabel,
  shortcutAction,
} from "../src/shortcuts.ts";
import { TranscriptReconciler } from "../src/transcript.ts";
import { applyDaemonEvent, createSessionState } from "../src/state.ts";

const op = (name, args = "") => ({ op: name, args, description: "" });

test("serverDialogTarget maps hyphenated daemon names and underscore aliases", () => {
  assert.equal(serverDialogTarget("model-pick"), "model-picker");
  assert.equal(serverDialogTarget("model_pick"), "model-picker");
  assert.equal(serverDialogTarget("system-prompt"), "prompts");
  assert.equal(serverDialogTarget("session-pick"), "sessions");
  assert.equal(serverDialogTarget("background"), "bgproc");
  assert.equal(serverDialogTarget(" Providers "), "providers");
  assert.equal(serverDialogTarget("no-such-dialog"), null);
});

test("matchSlashOp prefers the longest known operation path", () => {
  const ops = [op("chat"), op("chat rename", "<title>"), op("clear")];
  assert.deepEqual(matchSlashOp("/chat rename my title", ops), { op: "chat rename", args: "my title" });
  assert.deepEqual(matchSlashOp("/chat", ops), { op: "chat", args: "" });
  assert.deepEqual(matchSlashOp("/chatter x", ops), { op: "chatter", args: "x" });
  assert.deepEqual(matchSlashOp("/unknown a b", ops), { op: "unknown", args: "a b" });
  assert.equal(matchSlashOp("/  ", ops), null);
});

test("operationNeedsArgs flags only required placeholders", () => {
  assert.equal(operationNeedsArgs(op("chat save", "<tag> [force]")), true);
  assert.equal(operationNeedsArgs(op("memory add", "[--project] <text>")), true);
  assert.equal(operationNeedsArgs(op("undo", "[<n|id|tag>]")), false);
  assert.equal(operationNeedsArgs(op("chat share", "atif [<path>]")), false);
  assert.equal(operationNeedsArgs(op("clear")), false);
});

test("ptyBytesForKey emits VT sequences for raw-key mode", () => {
  const k = (key, mods = {}) => ({ key, ctrlKey: false, altKey: false, metaKey: false, ...mods });
  assert.equal(ptyBytesForKey(k("Enter")), "\r");
  assert.equal(ptyBytesForKey(k("Backspace")), "\x7f");
  assert.equal(ptyBytesForKey(k("ArrowUp")), "\x1b[A");
  assert.equal(ptyBytesForKey(k("c", { ctrlKey: true })), "\x03");
  assert.equal(ptyBytesForKey(k(" ", { ctrlKey: true })), "\x00");
  assert.equal(ptyBytesForKey(k("x", { altKey: true })), "\x1bx");
  assert.equal(ptyBytesForKey(k("†", { altKey: true })), "†");
  assert.equal(ptyBytesForKey(k("v", { metaKey: true })), null);
  assert.equal(ptyBytesForKey(k("Shift")), null);
});

test("shortcutAction uses Cmd on macOS and Ctrl elsewhere", () => {
  const ev = (key, code, mods = {}) => ({
    key,
    code,
    metaKey: false,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    ...mods,
  });
  assert.equal(shortcutAction(ev("k", "KeyK", { metaKey: true }), true), "command-palette");
  assert.equal(shortcutAction(ev("k", "KeyK", { ctrlKey: true }), true), null);
  assert.equal(shortcutAction(ev("k", "KeyK", { ctrlKey: true }), false), "command-palette");
  assert.equal(shortcutAction(ev("o", "KeyO", { ctrlKey: true }), false), "open-project");
  assert.equal(shortcutAction(ev("®", "KeyR", { altKey: true }), true), "cycle-reasoning");
  assert.equal(shortcutAction(ev("t", "KeyT", { ctrlKey: true }), true), "toggle-thinking");
  assert.equal(shortcutAction(ev("t", "KeyT", { ctrlKey: true, shiftKey: true }), true), null);
  assert.equal(shortcutAction(ev("=", "Equal", { metaKey: true }), true), "zoom-in");
  assert.equal(shortcutAction(ev("+", "Equal", { metaKey: true, shiftKey: true }), true), "zoom-in");
  assert.equal(shortcutAction(ev("-", "Minus", { metaKey: true }), true), "zoom-out");
  assert.equal(shortcutAction(ev("0", "Digit0", { metaKey: true }), true), "zoom-reset");
  assert.equal(shortcutAction(ev("=", "Equal", { ctrlKey: true }), false), "zoom-in");
  assert.equal(shortcutAction(ev("-", "Minus", { ctrlKey: true }), false), "zoom-out");
  assert.equal(shortcutAction(ev("0", "Digit0", { ctrlKey: true }), false), "zoom-reset");
  assert.equal(primaryShortcutLabel("K", true), "⌘K");
  assert.equal(primaryShortcutLabel("K", false), "Ctrl+K");
  assert.equal(clientIsMac("Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0)"), true);
  assert.equal(clientIsMac("Mozilla/5.0 (X11; Linux x86_64)"), false);
});

test("shortcutAction maps TUI-derived bindings with platform exceptions", () => {
  const ev = (key, code, mods = {}) => ({
    key,
    code,
    metaKey: false,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    ...mods,
  });
  const cases = [
    // [name, event, isMac, inTextField, want]
    ["Option+1 on mac uses code", ev("¡", "Digit1", { altKey: true }), true, false, "mode-agent"],
    ["Alt+4 elsewhere", ev("4", "Digit4", { altKey: true }), false, false, "mode-debug"],
    ["Alt+5 unbound", ev("5", "Digit5", { altKey: true }), false, false, null],
    ["Alt+T theme", ev("†", "KeyT", { altKey: true }), true, false, "toggle-theme"],
    ["Alt+Y yolo", ev("y", "KeyY", { altKey: true }), false, false, "toggle-yolo"],
    ["Ctrl+/ next model", ev("/", "Slash", { ctrlKey: true }), true, true, "next-model"],
    ["Ctrl+Shift+/ prev model", ev("?", "Slash", { ctrlKey: true, shiftKey: true }), false, false, "prev-model"],
    ["Ctrl+Shift+P prev model on mac", ev("P", "KeyP", { ctrlKey: true, shiftKey: true }), true, false, "prev-model"],
    ["Ctrl+Shift+P left to Providers elsewhere", ev("P", "KeyP", { ctrlKey: true, shiftKey: true }), false, false, null],
    ["Ctrl+Shift+M cycle mode", ev("M", "KeyM", { ctrlKey: true, shiftKey: true }), false, false, "cycle-mode"],
    ["Ctrl+Shift+D request debug", ev("D", "KeyD", { ctrlKey: true, shiftKey: true }), true, false, "request-debug"],
    ["Ctrl+B outside text field", ev("b", "KeyB", { ctrlKey: true }), true, false, "open-bgproc"],
    ["Ctrl+B in mac text field stays Cocoa", ev("b", "KeyB", { ctrlKey: true }), true, true, null],
    ["Ctrl+B in text field elsewhere", ev("b", "KeyB", { ctrlKey: true }), false, true, "open-bgproc"],
    ["Cmd+B unbound on mac", ev("b", "KeyB", { metaKey: true }), true, false, null],
    ["Shift+Tab not hijacked", ev("Tab", "Tab", { shiftKey: true }), false, false, null],
  ];
  for (const [name, e, isMac, inText, want] of cases) {
    assert.equal(shortcutAction(e, isMac, inText), want, name);
  }
});

test("nextMode follows TUI cycle order and wraps", () => {
  assert.equal(nextMode("agent"), "plan");
  assert.equal(nextMode("plan"), "ask");
  assert.equal(nextMode(" ASK "), "debug");
  assert.equal(nextMode("debug"), "agent");
  assert.equal(nextMode("custom"), "agent");
});

test("cycleModelTarget wraps and handles unknown or single entries", () => {
  const m = (providerId, model) => ({ providerId, model });
  const list = [m("a", "1"), m("a", "2"), m("b", "1")];
  assert.deepEqual(cycleModelTarget(list, "a", "1", 1), m("a", "2"));
  assert.deepEqual(cycleModelTarget(list, "b", "1", 1), m("a", "1"));
  assert.deepEqual(cycleModelTarget(list, "a", "1", -1), m("b", "1"));
  assert.deepEqual(cycleModelTarget(list, "x", "9", 1), m("a", "1"));
  assert.deepEqual(cycleModelTarget(list, undefined, undefined, -1), m("b", "1"));
  assert.equal(cycleModelTarget([], "a", "1", 1), null);
  assert.equal(cycleModelTarget([m("a", "1")], "a", "1", 1), null);
  assert.deepEqual(cycleModelTarget([m("a", "1")], "a", "2", 1), m("a", "1"));
});

test("ShortcutDeduper drops a repeat inside the window only", () => {
  const d = new ShortcutDeduper();
  assert.equal(d.shouldRun("toggle-yolo", 1000), true);
  assert.equal(d.shouldRun("toggle-yolo", 1000 + SHORTCUT_DEDUPE_MS - 1), false);
  assert.equal(d.shouldRun("toggle-thinking", 1001), true);
  assert.equal(d.shouldRun("toggle-yolo", 1000 + SHORTCUT_DEDUPE_MS), true);
});

test("reconciler patches live rows in place instead of rebuilding", () => {
  const children = [];
  const node = (label) => ({
    label,
    remove() {},
    replaceWith(n) {
      children[children.indexOf(this)] = n;
    },
    before() {},
    after() {},
  });
  const container = {
    appendChild(n) {
      children.push(n);
      return n;
    },
    prepend(n) {
      children.unshift(n);
    },
  };
  const rec = new TranscriptReconciler(container, () => children.splice(0));
  let builds = 0;
  const patched = [];
  const row = (liveKey) => ({
    id: "shell",
    signature: "tool|live",
    liveKey,
    build: () => node(`build-${++builds}`),
    patch: (n) => patched.push([n.label, liveKey]),
  });
  rec.reconcile("s1", [row("frame-1")]);
  rec.reconcile("s1", [row("frame-2")]);
  rec.reconcile("s1", [row("frame-2")]);
  assert.equal(builds, 1);
  assert.deepEqual(patched, [["build-1", "frame-2"]]);
});

test("applyDaemonEvent renders user scrollback as user items and bumps outputRev per frame", () => {
  const state = createSessionState({
    sessionId: "s-p",
    root: "/repo",
    mode: "agent",
    status: { mode: "agent" },
    latestSeq: 0,
  });
  applyDaemonEvent(state, { sessionId: "s-p", seq: 1, type: "scrollback", scrollbackRole: "user", text: "hi" }, 1);
  applyDaemonEvent(state, { sessionId: "s-p", seq: 2, type: "scrollback", scrollbackRole: "info", text: "note" }, 2);
  assert.equal(state.items[0]?.kind, "user");
  assert.equal(state.items[1]?.kind, "info");

  applyDaemonEvent(state, {
    sessionId: "s-p",
    seq: 3,
    turnId: "t",
    type: "tool_start",
    toolCallId: "sh",
    toolName: "run_shell_command",
    text: "top",
  }, 3);
  const frame = (seq, text) =>
    applyDaemonEvent(state, { sessionId: "s-p", seq, turnId: "t", type: "tool_output", toolCallId: "sh", text }, seq);
  frame(4, "AAAA");
  frame(5, "BBBB");
  const tool = state.items.find((i) => i.kind === "tool")?.tool;
  assert.equal(tool?.output, "BBBB");
  assert.equal(tool?.outputRev, 2);
});
