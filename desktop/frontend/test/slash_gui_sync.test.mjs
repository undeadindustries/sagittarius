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
import { iconKindForCommand } from "../src/slash_chips_model.ts";
import { appendOptimisticUserItem, applyDaemonEvent, createSessionState } from "../src/state.ts";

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

test("Google Chat and multi-window scrollback cross-echo, selfClientId dedupe, and turn activation", () => {
  const winA = createSessionState(
    {
      sessionId: "s1",
      root: "/tmp/proj",
      mode: "agent",
      status: { mode: "agent" },
      latestSeq: 1,
    },
    "desktop-100:winA",
  );

  // 1. Optimistic send in winA followed by daemon echo for winA -> suppressed (even if text had server-side attachment stripping).
  appendOptimisticUserItem(winA, "ok\n\n<attached_file>...</attached_file>", 0);
  applyDaemonEvent(winA, {
    sessionId: "s1",
    seq: 2,
    type: "scrollback",
    scrollbackRole: "user",
    clientId: "desktop-100:winA",
    turnId: "turn-1",
    text: "ok",
  });
  assert.equal(winA.items.length, 1, "same-window echo must not duplicate optimistic user bubble");

  // Finish turn-1 so winA returns to idle.
  applyDaemonEvent(winA, { sessionId: "s1", seq: 3, type: "turn_done", turnId: "turn-1" });
  assert.equal(winA.activeTurnId, "");

  // 2. Pop-out window winB sends identical text "ok" -> rendered in winA and activates turn-2!
  applyDaemonEvent(
    winA,
    {
      sessionId: "s1",
      seq: 4,
      type: "scrollback",
      scrollbackRole: "user",
      clientId: "desktop-100:winB",
      turnId: "turn-2",
      text: "ok",
    },
    1000,
  );
  assert.equal(winA.items.length, 2, "pop-out window prompt must cross-echo");
  assert.equal(winA.activeTurnId, "turn-2", "peer turn must activate Stop/spinner state");
  applyDaemonEvent(winA, { sessionId: "s1", seq: 5, type: "turn_done", turnId: "turn-2" });

  // 3. Google Chat sends an image-only message -> renders "(attachment)" with origin="google_chat" and activates turn-3.
  applyDaemonEvent(
    winA,
    {
      sessionId: "s1",
      seq: 6,
      type: "scrollback",
      scrollbackRole: "user",
      clientId: "google-chat-dm",
      origin: "google_chat",
      turnId: "turn-3",
      text: "",
      imageCount: 1,
    },
    2000,
  );
  const gchatItem = winA.items[winA.items.length - 1];
  assert.equal(gchatItem.kind, "user");
  assert.equal(gchatItem.text, "(attachment)");
  assert.equal(gchatItem.origin, "google_chat");
  assert.equal(gchatItem.imageCount, 1);
  assert.equal(winA.activeTurnId, "turn-3");
  applyDaemonEvent(winA, { sessionId: "s1", seq: 7, type: "turn_done", turnId: "turn-3" });

  // 4. Historical /chat resume replay (no turnId) appends item without activating a turn.
  applyDaemonEvent(winA, {
    sessionId: "s1",
    seq: 8,
    type: "scrollback",
    scrollbackRole: "user",
    origin: "google_chat",
    text: "earlier prompt",
  });
  assert.equal(winA.activeTurnId, "", "historical replay without turnId must not activate turn");

  // 5. Status event syncs googleChatBridged onto SessionHandle and clears on handover.
  applyDaemonEvent(winA, {
    sessionId: "s1",
    seq: 9,
    type: "status",
    status: { mode: "agent", googleChatBridged: true, googleChatState: "connected" },
  });
  assert.equal(winA.handle.googleChatBridged, true);
  applyDaemonEvent(winA, {
    sessionId: "s1",
    seq: 10,
    type: "status",
    status: { mode: "agent", googleChatBridged: false, googleChatState: "connected" },
  });
  assert.equal(winA.handle.googleChatBridged, undefined);

  // 6. Slash chip icon mapping for /google-chat and /gchat.
  assert.equal(iconKindForCommand("/google-chat on"), "chat");
  assert.equal(iconKindForCommand("gchat status"), "chat");
});
