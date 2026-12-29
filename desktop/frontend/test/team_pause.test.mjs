import test from "node:test";
import assert from "node:assert/strict";

import {
  computeSessionDotState,
  createSessionState,
  resolveWorkingIndicator,
} from "../src/state.ts";
import {
  goalBadgeChoices,
  parseLeavingTeamLeadModeOp,
  resolveCancelButtonDisplay,
  shouldRestoreQueueOnTurnDone,
  teamPauseModalChoices,
} from "../src/workspace_helpers.ts";

test("teamPauseModalChoices offers Pause, Stop immediately, and Continue working", () => {
  const choices = teamPauseModalChoices();
  assert.deepEqual(
    choices.map((c) => c.id),
    ["pause", "stop", "continue"],
  );
});

test("resolveCancelButtonDisplay maps Pause, Stop Now (including async drain), Stop, Stopping…, and Force Stop", () => {
  assert.deepEqual(
    resolveCancelButtonDisplay({
      cancelRequestedAtMs: 0,
      nowMs: 1000,
      forceStopDelayMs: 3000,
      mode: "team-lead",
      hasActiveTurn: true,
    }),
    {
      label: "Pause",
      disabled: false,
      title: "Pause or stop Team Lead (Esc)",
      useWarningStyle: true,
    },
  );

  // Async wait=false member drain: Lead hasActiveTurn is false, pauseState is "pausing" -> Stop Now!
  assert.deepEqual(
    resolveCancelButtonDisplay({
      cancelRequestedAtMs: 0,
      nowMs: 1000,
      forceStopDelayMs: 3000,
      mode: "team-lead",
      hasActiveTurn: false,
      pauseState: "pausing",
    }),
    {
      label: "Stop Now",
      disabled: false,
      title: "Abort immediately instead of waiting for current step to finish",
      useWarningStyle: false,
    },
  );

  assert.equal(
    resolveCancelButtonDisplay({
      cancelRequestedAtMs: 0,
      nowMs: 1000,
      forceStopDelayMs: 3000,
      mode: "agent",
      hasActiveTurn: true,
    }).label,
    "Stop",
  );

  assert.equal(
    resolveCancelButtonDisplay({
      cancelRequestedAtMs: 1000,
      nowMs: 2000,
      forceStopDelayMs: 3000,
      mode: "team-lead",
      hasActiveTurn: true,
    }).label,
    "Stopping…",
  );

  assert.equal(
    resolveCancelButtonDisplay({
      cancelRequestedAtMs: 1000,
      nowMs: 4500,
      forceStopDelayMs: 3000,
      mode: "team-lead",
      hasActiveTurn: true,
    }).label,
    "Force Stop",
  );
});

test("shouldRestoreQueueOnTurnDone restores queue on cancel or pause", () => {
  assert.equal(shouldRestoreQueueOnTurnDone(false, false, ""), false);
  assert.equal(shouldRestoreQueueOnTurnDone(true, false, ""), true);
  assert.equal(shouldRestoreQueueOnTurnDone(false, true, ""), true);
  assert.equal(shouldRestoreQueueOnTurnDone(false, false, "paused"), true);
});

test("parseLeavingTeamLeadModeOp detects mode switches away from team-lead", () => {
  assert.equal(parseLeavingTeamLeadModeOp("mode", "agent"), "agent");
  assert.equal(parseLeavingTeamLeadModeOp("plan", ""), "plan");
  assert.equal(parseLeavingTeamLeadModeOp("mode", "team-lead"), null);
  assert.equal(parseLeavingTeamLeadModeOp("diff", ""), null);
});

test("goalBadgeChoices hides duplicate Pause while Team Lead is already pausing", () => {
  const pausingChoices = goalBadgeChoices("Goal 3/20 — active", true, undefined, "pausing");
  assert.deepEqual(pausingChoices, []);

  const pausedChoices = goalBadgeChoices("Goal 3/20 — paused", false, undefined, "paused");
  assert.equal(pausedChoices[0]?.id, "resume");
});

test("computeSessionDotState reports paused for cold/live paused and prefers live localState after resume", () => {
  assert.equal(computeSessionDotState({ live: false, isPaused: true }), "paused");

  const st = createSessionState({
    sessionId: "lead-1",
    root: "/tmp/repo",
    mode: "team-lead",
    latestSeq: 1,
    status: {
      mode: "team-lead",
      team: {
        teamId: "team-1",
        requirePlanBeforeEdits: true,
        allowCreateMembers: true,
        memberTurnsUsed: 1,
        maxMemberTurns: 60,
        pauseState: "paused",
      },
    },
  });
  assert.equal(computeSessionDotState({ live: true, isPaused: true }, st), "paused");

  // Once resumed in live localState (pauseState === ""), stale summary.isPaused must NOT stick!
  const resumed = createSessionState({
    sessionId: "lead-1",
    root: "/tmp/repo",
    mode: "team-lead",
    latestSeq: 2,
    status: {
      mode: "team-lead",
      team: {
        teamId: "team-1",
        requirePlanBeforeEdits: true,
        allowCreateMembers: true,
        memberTurnsUsed: 1,
        maxMemberTurns: 60,
        pauseState: "",
      },
    },
  });
  assert.equal(computeSessionDotState({ live: true, isPaused: true }, resumed), "done");
});

test("resolveWorkingIndicator surfaces live Pausing status both during active turns and async drains", () => {
  const st = createSessionState({
    sessionId: "lead-2",
    root: "/tmp/repo",
    mode: "team-lead",
    latestSeq: 1,
    status: {
      mode: "team-lead",
      team: {
        teamId: "team-2",
        requirePlanBeforeEdits: true,
        allowCreateMembers: true,
        memberTurnsUsed: 2,
        maxMemberTurns: 60,
        pauseState: "pausing",
        pauseWaitingOn: "lead-coder",
      },
    },
  });
  // Even with activeTurnId === "" (async wait=false drain!), indicator is visible:
  const asyncInd = resolveWorkingIndicator(st, "", Date.now());
  assert.equal(asyncInd.visible, true);
  assert.equal(asyncInd.text, "Pausing — waiting on lead-coder…");
  assert.equal(computeSessionDotState({ live: true }, st), "working");
});
