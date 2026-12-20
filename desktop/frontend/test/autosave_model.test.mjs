import assert from "node:assert/strict";
import test from "node:test";
import {
  AutoSaveController,
  autoSaveBlocker,
  clampAutoSaveDelay,
  parseAutoSaveMode,
} from "../src/autosave_model.ts";

function createFakeClock() {
  let now = 0;
  let nextId = 1;
  const timers = new Map();

  return {
    setTimer(fn, ms) {
      const id = nextId++;
      timers.set(id, { fn, fireAt: now + ms });
      return id;
    },
    clearTimer(id) {
      timers.delete(id);
    },
    async advance(ms) {
      const target = now + ms;
      while (true) {
        let earliestId = null;
        let earliestAt = Infinity;
        for (const [id, t] of timers) {
          if (t.fireAt <= target && t.fireAt < earliestAt) {
            earliestAt = t.fireAt;
            earliestId = id;
          }
        }
        if (earliestId === null) break;
        const t = timers.get(earliestId);
        timers.delete(earliestId);
        now = t.fireAt;
        t.fn();
        await Promise.resolve();
      }
      now = target;
    },
  };
}

function baseState(overrides = {}) {
  return {
    dirty: true,
    conflict: false,
    readOnly: false,
    truncated: false,
    binary: false,
    restoredUnconfirmed: false,
    hostConnected: true,
    agentWroteThisTurn: false,
    ...overrides,
  };
}

test("autoSaveBlocker checks every blocker and enforces precedence", () => {
  assert.equal(autoSaveBlocker(baseState()), null);
  assert.equal(autoSaveBlocker(baseState({ dirty: false })), "clean");
  assert.equal(autoSaveBlocker(baseState({ conflict: true })), "conflict");
  assert.equal(autoSaveBlocker(baseState({ readOnly: true })), "not_editable");
  assert.equal(autoSaveBlocker(baseState({ truncated: true })), "not_editable");
  assert.equal(autoSaveBlocker(baseState({ binary: true })), "not_editable");
  assert.equal(autoSaveBlocker(baseState({ restoredUnconfirmed: true })), "restored");
  assert.equal(autoSaveBlocker(baseState({ hostConnected: false })), "offline");
  assert.equal(autoSaveBlocker(baseState({ agentWroteThisTurn: true })), "agent_active");

  // Precedence: clean > conflict > not_editable > restored > offline > agent_active
  assert.equal(
    autoSaveBlocker(
      baseState({
        dirty: false,
        conflict: true,
        readOnly: true,
        restoredUnconfirmed: true,
        hostConnected: false,
        agentWroteThisTurn: true,
      }),
    ),
    "clean",
  );
  assert.equal(
    autoSaveBlocker(
      baseState({
        conflict: true,
        readOnly: true,
        restoredUnconfirmed: true,
        hostConnected: false,
        agentWroteThisTurn: true,
      }),
    ),
    "conflict",
  );
  assert.equal(
    autoSaveBlocker(
      baseState({
        readOnly: true,
        restoredUnconfirmed: true,
        hostConnected: false,
        agentWroteThisTurn: true,
      }),
    ),
    "not_editable",
  );
  assert.equal(
    autoSaveBlocker(
      baseState({
        restoredUnconfirmed: true,
        hostConnected: false,
        agentWroteThisTurn: true,
      }),
    ),
    "restored",
  );
  assert.equal(
    autoSaveBlocker(
      baseState({
        hostConnected: false,
        agentWroteThisTurn: true,
      }),
    ),
    "offline",
  );
});

test("parseAutoSaveMode and clampAutoSaveDelay normalize values safely", () => {
  assert.equal(parseAutoSaveMode("off"), "off");
  assert.equal(parseAutoSaveMode("afterDelay"), "afterDelay");
  assert.equal(parseAutoSaveMode("onFocusChange"), "onFocusChange");
  assert.equal(parseAutoSaveMode("onWindowChange"), "onWindowChange");
  assert.equal(parseAutoSaveMode("unknown"), "off");

  assert.equal(clampAutoSaveDelay("500"), 1000);
  assert.equal(clampAutoSaveDelay("2500"), 2500);
  assert.equal(clampAutoSaveDelay("999999"), 60000);
  assert.equal(clampAutoSaveDelay("invalid"), 1000);
});

test("AutoSaveController honors off, afterDelay, onFocusChange, and onWindowChange modes", async () => {
  const clock = createFakeClock();
  const saves = [];
  const ctrl = new AutoSaveController({
    getBufferState: () => baseState(),
    saveBuffer: async (ws, rel) => {
      saves.push(`${ws}:${rel}`);
      return true;
    },
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  // off: nothing triggers
  ctrl.setWorkspaceConfig("/ws", "off", 1000);
  ctrl.onDocChanged("/ws", "a.ts");
  ctrl.onEditorBlur("/ws", "a.ts");
  ctrl.onTabDeactivated("/ws", "a.ts");
  ctrl.onWindowBlur([{ wsKey: "/ws", relPath: "a.ts" }]);
  await clock.advance(5000);
  assert.deepEqual(saves, []);

  // afterDelay: debounces by configured delay
  ctrl.setWorkspaceConfig("/ws", "afterDelay", 2000);
  ctrl.onDocChanged("/ws", "a.ts");
  await clock.advance(1500);
  ctrl.onDocChanged("/ws", "a.ts");
  await clock.advance(1999);
  assert.deepEqual(saves, []);
  await clock.advance(1);
  assert.deepEqual(saves, ["/ws:a.ts"]);

  // onFocusChange: triggers on blur and tab deactivation, not doc change or window blur
  saves.length = 0;
  ctrl.setWorkspaceConfig("/ws", "onFocusChange", 1000);
  ctrl.onDocChanged("/ws", "b.ts");
  ctrl.onWindowBlur([{ wsKey: "/ws", relPath: "b.ts" }]);
  await clock.advance(2000);
  assert.deepEqual(saves, []);
  ctrl.onEditorBlur("/ws", "b.ts");
  ctrl.onTabDeactivated("/ws", "c.ts");
  await Promise.resolve();
  assert.deepEqual(saves, ["/ws:b.ts", "/ws:c.ts"]);

  // onWindowChange: triggers on window blur only
  saves.length = 0;
  ctrl.setWorkspaceConfig("/ws", "onWindowChange", 1000);
  ctrl.onEditorBlur("/ws", "d.ts");
  ctrl.onDocChanged("/ws", "d.ts");
  await clock.advance(2000);
  assert.deepEqual(saves, []);
  ctrl.onWindowBlur([{ wsKey: "/ws", relPath: "d.ts" }]);
  await Promise.resolve();
  assert.deepEqual(saves, ["/ws:d.ts"]);
});

test("AutoSaveController defers saves during agent turn and flushes on turn_done", async () => {
  const clock = createFakeClock();
  const saves = [];
  let ctrl;
  ctrl = new AutoSaveController({
    getBufferState: (ws, rel) =>
      baseState({
        agentWroteThisTurn: ctrl.isAgentWritingPath(ws, rel),
      }),
    saveBuffer: async (ws, rel) => {
      saves.push(`${ws}:${rel}`);
      return true;
    },
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  ctrl.setWorkspaceConfig("/ws", "afterDelay", 1000);
  ctrl.markAgentWrote("/ws", ["src/app.ts"]);
  ctrl.onDocChanged("/ws", "src/app.ts");
  await clock.advance(1000);
  // Blocked by agent_active -> deferred.
  assert.deepEqual(saves, []);

  // Other files in the same workspace are NOT blocked.
  ctrl.onDocChanged("/ws", "src/other.ts");
  await clock.advance(1000);
  assert.deepEqual(saves, ["/ws:src/other.ts"]);

  // turn_done clears agentWroteThisTurn and flushes deferred buffer.
  ctrl.onAgentTurnDone("/ws");
  await Promise.resolve();
  assert.deepEqual(saves, ["/ws:src/other.ts", "/ws:src/app.ts"]);
});

test("onAgentTurnDone defers clearing while a sibling session on the same workspace is busy", async () => {
  const saves = [];
  let siblingBusy = true;
  const ctrl = new AutoSaveController({
    isWorkspaceAgentBusy: () => siblingBusy,
    getBufferState: () => ({
      dirty: true,
      conflict: false,
      readOnly: false,
      truncated: false,
      binary: false,
      restoredUnconfirmed: false,
      hostConnected: true,
      agentWroteThisTurn: ctrl.isAgentWritingPath("/ws", "a.ts"),
    }),
    saveBuffer: async (_ws, rel) => {
      saves.push(rel);
      return true;
    },
  });
  ctrl.setWorkspaceConfig("/ws", "onFocusChange", 1000);
  ctrl.markAgentWrote("/ws", ["a.ts"]);
  ctrl.onEditorBlur("/ws", "a.ts");
  await Promise.resolve();
  assert.deepEqual(saves, []);

  // First session finishes while sibling is still busy -> do not clear or flush yet.
  ctrl.onAgentTurnDone("/ws");
  await Promise.resolve();
  assert.equal(ctrl.isAgentWritingPath("/ws", "a.ts"), true);
  assert.deepEqual(saves, []);

  // Sibling session finishes -> clears and flushes deferred save.
  siblingBusy = false;
  ctrl.onAgentTurnDone("/ws");
  await Promise.resolve();
  assert.equal(ctrl.isAgentWritingPath("/ws", "a.ts"), false);
  assert.deepEqual(saves, ["a.ts"]);
});
