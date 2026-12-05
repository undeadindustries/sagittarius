import assert from "node:assert/strict";
import test from "node:test";
import { matchSlashOp, operationNeedsArgs, serverDialogTarget } from "../src/slashops.ts";
import { ptyBytesForKey } from "../src/ptykeys.ts";
import {
  SHORTCUT_DEDUPE_MS,
  ShortcutDeduper,
  clientIsMac,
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
  assert.equal(primaryShortcutLabel("K", true), "⌘K");
  assert.equal(primaryShortcutLabel("K", false), "Ctrl+K");
  assert.equal(clientIsMac("Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0)"), true);
  assert.equal(clientIsMac("Mozilla/5.0 (X11; Linux x86_64)"), false);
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
