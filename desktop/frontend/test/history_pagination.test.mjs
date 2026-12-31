import assert from "node:assert/strict";
import test from "node:test";
import {
  applyDaemonEvent,
  applySnapshotToSession,
  applyStatusSnapshot,
  createSessionState,
  HISTORY_MAX_PAGE_LIMIT,
  HISTORY_PAGE_LIMIT,
  LIVE_FULL_OUTPUT_TOOLS,
  LIVE_OUTPUT_TAIL_CHARS,
  prependHistoryPage,
  resyncTranscriptLimit,
  trimSettledToolOutput,
} from "../src/state.ts";

const handle = (extra = {}) => ({
  sessionId: "s-1",
  root: "/repo",
  mode: "agent",
  status: { mode: "agent" },
  latestSeq: 0,
  ...extra,
});

const userEntries = (from, to) => {
  const out = [];
  for (let i = from; i < to; i++) out.push({ role: "user", text: `m${i}` });
  return out;
};

test("paged snapshot keys rows by absolute index and records the window", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 7,
    transcript: userEntries(120, 200),
    transcriptStart: 120,
    totalTranscript: 200,
  });
  assert.equal(state.historyStart, 120);
  assert.equal(state.historyTotal, 200);
  assert.equal(state.items.length, 80);
  assert.equal(state.items[0].id, "hist-120");
  assert.equal(state.items.at(-1).id, "hist-199");
});

test("legacy snapshot without counters reads as a complete transcript", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 1,
    transcript: userEntries(0, 3),
  });
  assert.equal(state.historyStart, 0);
  assert.equal(state.historyTotal, 3);
  assert.deepEqual(
    state.items.map((it) => it.id),
    ["hist-0", "hist-1", "hist-2"],
  );
});

test("tool, reasoning, and image entries map to full-fidelity rows", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 1,
    transcript: [
      { role: "user", text: "look", imageCount: 2 },
      { role: "assistant", text: "", reasoning: "thinking hard" },
      {
        role: "tool",
        text: "",
        tool: {
          id: "call-1",
          name: "run_shell_command",
          summary: "ls",
          status: "error",
          resultPreview: "boom",
          exitCode: 2,
        },
      },
    ],
  });
  const [user, assistant, tool] = state.items;
  assert.equal(user.kind, "user");
  assert.equal(user.imageCount, 2);
  assert.equal(assistant.kind, "assistant");
  assert.equal(assistant.reasoning, "thinking hard");
  assert.equal(tool.kind, "tool");
  assert.equal(tool.tool.state, "error");
  assert.equal(tool.tool.resultText, "boom");
  assert.equal(tool.tool.output, "");
  assert.equal(tool.tool.exitCode, 2);
  assert.equal(tool.tool.summary, "ls");
});

test("prependHistoryPage keeps order and drops overlapping rows", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 1,
    transcript: userEntries(100, 180),
    transcriptStart: 100,
    totalTranscript: 180,
  });
  const added = prependHistoryPage(state, {
    entries: userEntries(20, 100),
    start: 20,
    end: 100,
    total: 180,
  });
  assert.equal(added, 80);
  assert.equal(state.historyStart, 20);
  assert.equal(state.items[0].id, "hist-20");
  assert.equal(state.items[80].id, "hist-100");

  // An overlapping retry adds only the genuinely new rows.
  const again = prependHistoryPage(state, {
    entries: userEntries(10, 30),
    start: 10,
    end: 30,
    total: 180,
  });
  assert.equal(again, 10);
  assert.equal(state.historyStart, 10);
  assert.equal(new Set(state.items.map((it) => it.id)).size, state.items.length);
  assert.equal(state.items[0].id, "hist-10");
});

test("trimSettledToolOutput tails old output but spares recent and running cards", () => {
  const state = createSessionState(handle());
  const big = "x".repeat(LIVE_OUTPUT_TAIL_CHARS * 2);
  const total = LIVE_FULL_OUTPUT_TOOLS + 5;
  for (let i = 0; i < total; i++) {
    state.items.push({
      kind: "tool",
      id: `tool-${i}`,
      turnId: "t",
      tool: {
        id: `c${i}`,
        toolName: "run_shell_command",
        displayName: "Shell",
        mcpServer: "",
        badge: "",
        summary: "",
        liveStatus: "",
        state: i === 0 ? "running" : "done",
        output: big,
        outputRev: 0,
        resultText: "",
        diff: "",
        isShell: true,
        isSubagent: false,
      },
    });
  }
  trimSettledToolOutput(state);
  const lens = state.items.map((it) => it.tool.output.length);
  assert.equal(lens[0], big.length, "running card untouched");
  for (let i = 1; i < 5; i++) {
    assert.ok(lens[i] < big.length, `old card ${i} trimmed`);
    assert.ok(state.items[i].tool.output.endsWith("x".repeat(100)));
    assert.equal(state.items[i].tool.outputRev, 1);
  }
  for (let i = 5; i < total; i++) assert.equal(lens[i], big.length, `recent card ${i} kept`);

  // Idempotent: a second pass leaves already-trimmed cards alone.
  trimSettledToolOutput(state);
  assert.equal(state.items[1].tool.outputRev, 1);
});

test("applyStatusSnapshot refreshes the handle without touching rows", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 5,
    transcript: userEntries(50, 60),
    transcriptStart: 50,
    totalTranscript: 60,
  });
  const before = state.items;
  applyStatusSnapshot(state, {
    session: handle({ status: { mode: "plan" } }),
    latestSeq: 3,
  });
  assert.equal(state.handle.status.mode, "plan");
  assert.equal(state.latestSeq, 5, "never rewinds the sequence cursor");
  assert.equal(state.items, before);
  assert.equal(state.historyStart, 50);
});

test("applyStatusSnapshot with higher latestSeq mid-stream does not drop later text deltas", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 10,
    activeTurn: "turn-live",
    transcript: userEntries(0, 1),
    transcriptStart: 0,
    totalTranscript: 1,
  });

  applyDaemonEvent(state, { sessionId: "s-1", seq: 11, turnId: "turn-live", type: "text", text: "| Col A | Col B |\n" });

  // Simulate settings_changed status-only snapshot arriving while seq 12..15 are still in flight.
  applyStatusSnapshot(state, {
    session: handle({ status: { mode: "agent", showThinking: true } }),
    latestSeq: 15,
    activeTurn: "turn-live",
  });
  assert.equal(state.latestSeq, 11, "status-only snapshot must not advance stream latestSeq");

  applyDaemonEvent(state, { sessionId: "s-1", seq: 12, turnId: "turn-live", type: "text", text: "| --- | --- |\n" });
  // Older status event (seq 13 < statusSeq 15) must not regress showThinking back to false.
  applyDaemonEvent(state, { sessionId: "s-1", seq: 13, turnId: "turn-live", type: "status", status: { mode: "plan", showThinking: false } });
  assert.equal(state.handle.status.mode, "agent");
  assert.equal(state.handle.status.showThinking, true);

  applyDaemonEvent(state, { sessionId: "s-1", seq: 14, turnId: "turn-live", type: "text", text: "| 1 | ok |\n" });
  applyDaemonEvent(state, { sessionId: "s-1", seq: 15, turnId: "turn-live", type: "text", text: "Would you like me to check?" });
  const doneEffects = applyDaemonEvent(state, { sessionId: "s-1", seq: 16, turnId: "turn-live", type: "turn_done" });

  const asst = state.items.find((it) => it.kind === "assistant");
  assert.ok(asst);
  assert.equal(
    asst.text,
    "| Col A | Col B |\n| --- | --- |\n| 1 | ok |\nWould you like me to check?",
  );
  assert.equal(doneEffects.resyncSessionId, undefined);
});

test("out-of-order dropped stream event triggers resync on turn_done while snapshot dedup does not", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 20,
    activeTurn: "turn-dedup",
    transcript: userEntries(0, 2),
    transcriptStart: 0,
    totalTranscript: 2,
  });

  // Benign replay/dedup at <= snapshotSeq (20) and exact duplicate at latestSeq (21) must NOT resync.
  applyDaemonEvent(state, { sessionId: "s-1", seq: 19, turnId: "turn-dedup", type: "text", text: "already in snapshot" });
  applyDaemonEvent(state, { sessionId: "s-1", seq: 20, turnId: "turn-dedup", type: "text", text: "also in snapshot" });
  applyDaemonEvent(state, { sessionId: "s-1", seq: 21, turnId: "turn-dedup", type: "text", text: "live chunk" });
  applyDaemonEvent(state, { sessionId: "s-1", seq: 21, turnId: "turn-dedup", type: "text", text: "live chunk" });
  const cleanDone = applyDaemonEvent(state, { sessionId: "s-1", seq: 22, turnId: "turn-dedup", type: "turn_done" });
  assert.equal(cleanDone.resyncSessionId, undefined);

  // Now simulate an out-of-order live gap: seq 24 arrives before seq 23.
  applyDaemonEvent(state, { sessionId: "s-1", seq: 24, turnId: "turn-gap", type: "text", text: "tail" });
  applyDaemonEvent(state, { sessionId: "s-1", seq: 23, turnId: "turn-gap", type: "text", text: "missed head" });
  const gapDone = applyDaemonEvent(state, { sessionId: "s-1", seq: 25, turnId: "turn-gap", type: "turn_done" });
  assert.equal(gapDone.resyncSessionId, "s-1");
  assert.equal(state.needsResync, true);
});

test("scrollback_reset clears the history window", () => {
  const state = applySnapshotToSession(undefined, {
    session: handle(),
    latestSeq: 1,
    transcript: userEntries(10, 20),
    transcriptStart: 10,
    totalTranscript: 20,
  });
  applyDaemonEvent(state, { sessionId: "s-1", seq: 2, type: "scrollback_reset" });
  assert.equal(state.items.length, 0);
  assert.equal(state.historyStart, 0);
  assert.equal(state.historyTotal, 0);
});

test("resyncTranscriptLimit keeps loaded depth within the page bounds", () => {
  assert.equal(resyncTranscriptLimit(undefined), HISTORY_PAGE_LIMIT);
  const state = createSessionState(handle());
  state.historyTotal = 500;
  state.historyStart = 480;
  assert.equal(resyncTranscriptLimit(state), HISTORY_PAGE_LIMIT);
  state.historyStart = 350;
  assert.equal(resyncTranscriptLimit(state), 150);
  state.historyStart = 0;
  assert.equal(resyncTranscriptLimit(state), HISTORY_MAX_PAGE_LIMIT);
});
