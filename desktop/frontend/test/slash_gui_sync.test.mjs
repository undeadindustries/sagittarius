import assert from "node:assert/strict";
import test from "node:test";
import {
  matchSlashOp,
  normalizeOpPath,
  opAllowedMidTurn,
  opReplacesTranscript,
  shouldBypassPaletteSelection,
  tuiOnlyOpNotice,
} from "../src/slashops.ts";
import { menuPositionAtPoint } from "../src/rowmenu.ts";
import { applyDaemonEvent, createSessionState } from "../src/state.ts";

const desc = (op, midTurn = false) => ({ op, args: "", description: "", midTurn });

function freshState() {
  return createSessionState({
    sessionId: "s1",
    root: "/tmp/proj",
    mode: "agent",
    status: { mode: "agent" },
    latestSeq: 1,
  });
}

test("normalizeOpPath strips the slash and collapses whitespace", () => {
  assert.equal(normalizeOpPath("  /chat   rename "), "chat rename");
  assert.equal(normalizeOpPath("clear"), "clear");
});

test("tuiOnlyOpNotice covers /screen and /mouse with subcommands only", () => {
  assert.ok(tuiOnlyOpNotice("mouse"));
  assert.ok(tuiOnlyOpNotice("/mouse on"));
  assert.ok(tuiOnlyOpNotice("screen fullscreen"));
  assert.equal(tuiOnlyOpNotice("mousetrap"), null);
  assert.equal(tuiOnlyOpNotice("chat rename"), null);
});

test("opAllowedMidTurn follows the descriptor's midTurn flag", () => {
  const ops = [desc("stats", true), desc("clear"), desc("goal status", true)];
  assert.equal(opAllowedMidTurn("stats", ops), true);
  assert.equal(opAllowedMidTurn("/goal status", ops), true);
  assert.equal(opAllowedMidTurn("clear", ops), false);
  // Unknown and terminal-only ops pass so the daemon or the toast answers.
  assert.equal(opAllowedMidTurn("nope", ops), true);
  assert.equal(opAllowedMidTurn("mouse on", ops), true);
});

test("opReplacesTranscript matches resume, switch, load, and clear", () => {
  for (const op of ["clear", "resume", "chat resume tag", "chat switch", "chat load x"]) {
    assert.equal(opReplacesTranscript(op), true, op);
  }
  for (const op of ["chat rename", "clearance", "chat save tag", "undo"]) {
    assert.equal(opReplacesTranscript(op), false, op);
  }
});

test("menuPositionAtPoint keeps the menu inside the viewport", () => {
  const menu = { width: 100, height: 80 };
  const viewport = { width: 400, height: 300 };
  assert.deepEqual(menuPositionAtPoint({ x: 50, y: 40 }, menu, viewport), { x: 50, y: 40 });
  // Near the right/bottom edge the menu flips to the other side of the cursor.
  assert.deepEqual(menuPositionAtPoint({ x: 390, y: 290 }, menu, viewport), { x: 290, y: 210 });
  // Never closer than the margin to the top-left.
  assert.deepEqual(menuPositionAtPoint({ x: 0, y: 0 }, menu, viewport), { x: 8, y: 8 });
});

test("scrollback_reset clears items and reports the side effect", () => {
  const st = freshState();
  st.items.push({ kind: "info", id: "i1", text: "old" });
  const fx = applyDaemonEvent(st, { sessionId: "s1", seq: 2, type: "scrollback_reset" });
  assert.equal(fx.scrollbackReset, true);
  assert.equal(st.items.length, 0);
});

test("status clears the thinking override once the daemon agrees", () => {
  const st = freshState();
  st.showThinkingOverride = true;
  applyDaemonEvent(st, { sessionId: "s1", seq: 2, type: "status", status: { mode: "agent" } });
  assert.equal(st.showThinkingOverride, true, "kept while daemon still disagrees");
  applyDaemonEvent(st, {
    sessionId: "s1",
    seq: 3,
    type: "status",
    status: { mode: "agent", showThinking: true },
  });
  assert.equal(st.showThinkingOverride, null);
});

test("status carries hasPendingChanges through to the handle", () => {
  const st = freshState();
  applyDaemonEvent(st, {
    sessionId: "s1",
    seq: 2,
    type: "status",
    status: { mode: "agent", hasPendingChanges: false },
  });
  assert.equal(st.handle.status.hasPendingChanges, false);
});

test("shouldBypassPaletteSelection preserves multi-word slash filtering, Arrow navigation, and /run execution", () => {
  const ops = [
    desc("chat rename"),
    desc("chat resume"),
    desc("mode"),
  ];

  // Typing `/chat r` matches `/chat rename` and `/chat resume` by prefix -> must NOT bypass highlighted item.
  const partialMatch = matchSlashOp("/chat r", ops);
  assert.equal(Boolean(partialMatch && partialMatch.args !== ""), true);
  assert.equal(
    shouldBypassPaletteSelection(
      "/chat r",
      false,
      [{ slashOp: "chat rename" }, { slashOp: "chat resume" }],
      true,
    ),
    false,
  );

  // Explicit ArrowDown/ArrowUp navigation always runs the highlighted item.
  assert.equal(
    shouldBypassPaletteSelection("/mode ask", true, [{ slashOp: "mode" }], true),
    false,
  );

  // Full command with custom args and no matching prefix runs directly.
  assert.equal(
    shouldBypassPaletteSelection("/chat rename my-title", false, [], true),
    true,
  );
  assert.equal(
    shouldBypassPaletteSelection("/mode ask", false, [{ slashOp: "mode" }], true),
    true,
  );

  // Bare `/run` and `/run ls -la` have empty visibleItems in palette -> bypass to invokeSlashOp.
  assert.equal(shouldBypassPaletteSelection("/run", false, [], false), true);
  assert.equal(shouldBypassPaletteSelection("/run ls -la", false, [], true), true);
});
