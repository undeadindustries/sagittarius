import assert from "node:assert/strict";
import test from "node:test";
import {
  filterProjectSessions,
  pickStartupLiveSession,
  planReconnectRecovery,
} from "../src/format.ts";
import { shortcutAction } from "../src/shortcuts.ts";
import { applyDaemonEvent, createSessionState } from "../src/state.ts";

test("filterProjectSessions hides non-live archived rows by default and counts them", () => {
  const rows = [
    { sessionId: "a1", root: "/p", live: false },
    { sessionId: "a2", root: "/p", live: false, archived: true },
    { sessionId: "a3", root: "/p", live: true, archived: true },
    { sessionId: "a4", root: "/p", live: true, temporary: true },
  ];

  const hidden = filterProjectSessions(rows, false, "");
  assert.equal(hidden.archivedCount, 2);
  assert.equal(hidden.activeCount, 2);
  assert.deepEqual(
    hidden.visible.map((s) => s.sessionId),
    ["a1", "a3", "a4"],
    "live archived row stays visible while open; non-live archived row is hidden",
  );

  const shown = filterProjectSessions(rows, true, "");
  assert.equal(shown.archivedCount, 2);
  assert.deepEqual(
    shown.visible.map((s) => s.sessionId),
    ["a1", "a2", "a3", "a4"],
  );
});

test("Cmd/Ctrl+Shift+N maps to new-temp-session while unshifted N stays new-session", () => {
  const macShiftN = shortcutAction(
    { key: "N", code: "KeyN", metaKey: true, ctrlKey: false, altKey: false, shiftKey: true },
    true,
  );
  assert.equal(macShiftN, "new-temp-session");

  const linuxShiftN = shortcutAction(
    { key: "N", code: "KeyN", metaKey: false, ctrlKey: true, altKey: false, shiftKey: true },
    false,
  );
  assert.equal(linuxShiftN, "new-temp-session");

  const macPlainN = shortcutAction(
    { key: "n", code: "KeyN", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false },
    true,
  );
  assert.equal(macPlainN, "new-session");
});

test("workspace shortcuts: Shift+O remote project, Shift+R sessions, Alt+N new untitled file", () => {
  const k = (over) => ({
    key: "",
    code: "",
    metaKey: false,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    ...over,
  });
  const cases = [
    ["mac Cmd+Shift+O", k({ key: "O", code: "KeyO", metaKey: true, shiftKey: true }), true, "open-remote-project"],
    ["linux Ctrl+Shift+O", k({ key: "O", code: "KeyO", ctrlKey: true, shiftKey: true }), false, "open-remote-project"],
    ["mac Cmd+Shift+R", k({ key: "R", code: "KeyR", metaKey: true, shiftKey: true }), true, "open-sessions"],
    ["linux Ctrl+Shift+R", k({ key: "R", code: "KeyR", ctrlKey: true, shiftKey: true }), false, "open-sessions"],
    ["mac Cmd+Option+N (key rewritten)", k({ key: "˜", code: "KeyN", metaKey: true, altKey: true }), true, "file:new-untitled"],
    ["linux Ctrl+Alt+N", k({ key: "n", code: "KeyN", ctrlKey: true, altKey: true }), false, "file:new-untitled"],
    ["linux AltGr+N (altGraph modifier)", k({ key: "n", code: "KeyN", ctrlKey: true, altKey: true, altGraph: true }), false, null],
    ["linux AltGr+N (composed ñ)", k({ key: "ñ", code: "KeyN", ctrlKey: true, altKey: true }), false, null],
    ["windows AltGr+N (composed ń)", k({ key: "ń", code: "KeyN", ctrlKey: true, altKey: true }), false, null],
    ["mac Cmd+Option+Shift+N", k({ key: "N", code: "KeyN", metaKey: true, altKey: true, shiftKey: true }), true, null],
    ["mac Cmd+O stays open-project", k({ key: "o", code: "KeyO", metaKey: true }), true, "open-project"],
    ["plain Alt+R stays cycle-reasoning", k({ key: "®", code: "KeyR", altKey: true }), true, "cycle-reasoning"],
  ];
  for (const [name, ev, isMac, want] of cases) {
    assert.equal(shortcutAction(ev, isMac), want, name);
  }
});

test("pickStartupLiveSession never auto-opens temporary or archived sessions", () => {
  const summaries = [
    { sessionId: "t1", root: "/p", live: true, temporary: true },
    { sessionId: "ar1", root: "/p", live: true, archived: true },
    { sessionId: "ok1", root: "/p", live: true },
  ];
  assert.equal(pickStartupLiveSession(summaries)?.sessionId, "ok1");

  const onlyTemp = [{ sessionId: "t1", root: "/p", live: true, temporary: true }];
  assert.equal(pickStartupLiveSession(onlyTemp), undefined);
});

test("planReconnectRecovery does not attempt to resume a temporary session", () => {
  const plan = planReconnectRecovery({
    prevActiveId: "temp-1",
    prevActiveRoot: "/p",
    wasBusy: false,
    lostSessionIds: ["temp-1"],
    summaries: [{ sessionId: "temp-1", root: "/p", live: false, temporary: true }],
  });
  assert.equal(plan.action, "new");
});

test("status event updates handle.status.temporary for /chat temp and /chat keep", () => {
  const st = createSessionState({
    sessionId: "s1",
    root: "/p",
    mode: "agent",
    status: { mode: "agent", temporary: true },
    latestSeq: 1,
  });
  assert.equal(st.handle.status.temporary, true);

  applyDaemonEvent(st, {
    sessionId: "s1",
    seq: 2,
    type: "status",
    status: { mode: "agent", temporary: false },
  });
  assert.equal(st.handle.status.temporary, false);
});
