import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  AUTO_FOLLOW_REENGAGE_PX,
  MAX_REWIND_TURNS_BACK,
  MAX_VISIBLE_TURN_DOTS,
  TURN_SWITCH_HYSTERESIS_PX,
  canRewindTurn,
  computeVisibleDotWindow,
  deriveSessionTurns,
  nextAutoFollowFromScroll,
  resolveActiveTurnFromScroll,
} from "../src/turn_nav.ts";
import { applySnapshotToSession, createSessionState } from "../src/state.ts";

test("computeVisibleDotWindow renders all dots without fade when totalTurns <= maxDots", () => {
  const dots = computeVisibleDotWindow(6, 5);
  assert.equal(dots.length, 6);
  assert.equal(dots.filter((d) => d.isActive).length, 1);
  assert.equal(dots[5].isActive, true);
  assert.equal(dots.every((d) => d.fadeTier === 0 && d.isEdgePager === null), true);
});

test("computeVisibleDotWindow applies 3-step progressive edge fade on long conversations", () => {
  // At bottom (latest turn 99 of 100): top 3 dots taper (3, 2, 1), bottom has no fade.
  const atBottom = computeVisibleDotWindow(100, 99, MAX_VISIBLE_TURN_DOTS);
  assert.equal(atBottom.length, MAX_VISIBLE_TURN_DOTS);
  assert.equal(atBottom[0].turnIndex, 100 - MAX_VISIBLE_TURN_DOTS);
  assert.equal(atBottom[0].fadeTier, 3);
  assert.equal(atBottom[0].isEdgePager, "older");
  assert.equal(atBottom[1].fadeTier, 2);
  assert.equal(atBottom[2].fadeTier, 1);
  assert.equal(atBottom[3].fadeTier, 0);
  assert.equal(atBottom[atBottom.length - 1].isActive, true);
  assert.equal(atBottom[atBottom.length - 1].fadeTier, 0);
  assert.equal(atBottom[atBottom.length - 1].isEdgePager, null);

  // In the middle (turn 50 of 100): both top and bottom edges taper.
  const inMiddle = computeVisibleDotWindow(100, 50, MAX_VISIBLE_TURN_DOTS);
  assert.equal(inMiddle[0].fadeTier, 3);
  assert.equal(inMiddle[0].isEdgePager, "older");
  assert.equal(inMiddle[inMiddle.length - 1].fadeTier, 3);
  assert.equal(inMiddle[inMiddle.length - 1].isEdgePager, "newer");
  const active = inMiddle.find((d) => d.isActive);
  assert.equal(active?.turnIndex, 50);
  assert.equal(active?.fadeTier, 0);

  // At top (turn 0 of 100): top has no fade, bottom 3 dots taper.
  const atTop = computeVisibleDotWindow(100, 0, MAX_VISIBLE_TURN_DOTS);
  assert.equal(atTop[0].turnIndex, 0);
  assert.equal(atTop[0].isActive, true);
  assert.equal(atTop[0].fadeTier, 0);
  assert.equal(atTop[atTop.length - 1].fadeTier, 3);
  assert.equal(atTop[atTop.length - 1].isEdgePager, "newer");
});

test("resolveActiveTurnFromScroll defaults to latest near bottom and binary-searches offsets", () => {
  const measured = [
    { turnIndex: 0, topPx: 0 },
    { turnIndex: 1, topPx: 400 },
    { turnIndex: 2, topPx: 1100 },
    { turnIndex: 3, topPx: 1900 },
  ];
  // Near bottom (< 48px remaining) always selects the latest turn.
  assert.equal(resolveActiveTurnFromScroll(measured, 4, 1870, 500, 2400), 3);
  // Mid-conversation resolves to the turn crossing scrollTop + 36px.
  assert.equal(resolveActiveTurnFromScroll(measured, 4, 380, 500, 2400), 1);
  assert.equal(resolveActiveTurnFromScroll(measured, 4, 1080, 500, 2400), 2);
  assert.equal(resolveActiveTurnFromScroll(measured, 4, 10, 500, 2400), 0);
});

test("deriveSessionTurns merges unloaded snapshot anchors with live streamed turns", () => {
  const snapState = applySnapshotToSession(undefined, {
    session: {
      sessionId: "s-nav",
      root: "/repo",
      mode: "agent",
      status: { mode: "agent" },
      latestSeq: 5,
    },
    latestSeq: 5,
    transcriptStart: 2,
    totalTranscript: 4,
    turns: [
      { turn: 1, messageId: "m1", preview: "older turn", promptText: "older turn", transcriptIndex: 0, trackedFiles: 2 },
      { turn: 2, messageId: "m3", preview: "loaded turn", promptText: "loaded turn", transcriptIndex: 2, trackedFiles: 1 },
    ],
    transcript: [
      { role: "user", text: "loaded turn", turn: 2, messageId: "m3" },
      { role: "assistant", text: "loaded reply", turn: 2 },
    ],
  });
  // Append a live turn not yet in snapshot anchors.
  snapState.items.push(
    { kind: "user", id: "live-u-3", text: "brand new prompt", imageCount: 0 },
    { kind: "assistant", id: "live-a-3", turnId: "t3", reasoning: "", text: "streaming..." },
  );

  const turns = deriveSessionTurns(snapState);
  assert.equal(turns.length, 3);
  assert.equal(turns[0].userDomItemId, "");
  assert.equal(turns[0].transcriptIndex, 0);
  assert.equal(turns[1].userDomItemId, "hist-2");
  assert.equal(turns[1].firstResponseDomItemId, "hist-3");
  assert.equal(turns[1].trackedFiles, 1);
  assert.equal(turns[2].turn, 3);
  assert.equal(turns[2].userDomItemId, "live-u-3");
  assert.equal(turns[2].firstResponseDomItemId, "live-a-3");
});

test("canRewindTurn enforces last 2 prompts and idle-session guard", () => {
  assert.equal(MAX_REWIND_TURNS_BACK, 2);
  assert.equal(canRewindTurn(10, 10, false).allowed, true);
  assert.equal(canRewindTurn(9, 10, false).allowed, true);
  assert.equal(canRewindTurn(8, 10, false).allowed, false);
  assert.match(canRewindTurn(8, 10, false).reason ?? "", /last 2 prompts/i);
  assert.equal(canRewindTurn(10, 10, true).allowed, false);
  assert.match(canRewindTurn(10, 10, true).reason ?? "", /Stop the active turn/i);
});

test("workspace wires turn rail, sticky prompt bar, jump-to-bottom, and confirm modals", () => {
  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  assert.match(wsSrc, /sag-transcript-stage/);
  assert.match(wsSrc, /sag-turn-rail/);
  assert.match(wsSrc, /sag-sticky-prompt/);
  assert.match(wsSrc, /sag-jump-bottom-btn/);
  assert.match(wsSrc, /confirmForkFromTurnModal/);
  assert.match(wsSrc, /confirmRewindToTurnModal/);
});

test("nextAutoFollowFromScroll disengages immediately on upward scroll and only re-engages at bottom", () => {
  // Small upward scroll even within 15px of the bottom disengages immediately.
  assert.equal(
    nextAutoFollowFromScroll({
      wasFollowing: true,
      prevScrollTop: 1900,
      scrollTop: 1885,
      clientHeight: 500,
      scrollHeight: 2400,
    }),
    false,
  );
  // Scrolling downward mid-transcript stays disengaged until within AUTO_FOLLOW_REENGAGE_PX.
  assert.equal(
    nextAutoFollowFromScroll({
      wasFollowing: false,
      prevScrollTop: 1800,
      scrollTop: 1860,
      clientHeight: 500,
      scrollHeight: 2400,
    }),
    false,
  );
  // Reaching within AUTO_FOLLOW_REENGAGE_PX (<= 8px) re-engages auto-follow.
  assert.equal(
    nextAutoFollowFromScroll({
      wasFollowing: false,
      prevScrollTop: 1860,
      scrollTop: 2400 - 500 - AUTO_FOLLOW_REENGAGE_PX,
      clientHeight: 500,
      scrollHeight: 2400,
    }),
    true,
  );
  // Stationary or downward scroll while already following stays true.
  assert.equal(
    nextAutoFollowFromScroll({
      wasFollowing: true,
      prevScrollTop: 1900,
      scrollTop: 1900,
      clientHeight: 500,
      scrollHeight: 2400,
    }),
    true,
  );
});

test("resolveActiveTurnFromScroll applies hysteresis around turn and bottom boundaries", () => {
  const measured = [
    { turnIndex: 0, topPx: 0 },
    { turnIndex: 1, topPx: 400 },
    { turnIndex: 2, topPx: 1100 },
  ];
  // Crossing turn 1 boundary (400px) by only 2px while prevActiveIndex is 0 holds turn 0.
  assert.equal(resolveActiveTurnFromScroll(measured, 3, 366, 500, 2400, 36, 0), 0);
  // Crossing cleanly past TURN_SWITCH_HYSTERESIS_PX flips to turn 1.
  assert.equal(
    resolveActiveTurnFromScroll(measured, 3, 400 - 36 + TURN_SWITCH_HYSTERESIS_PX, 500, 2400, 36, 0),
    1,
  );
  // Near bottom: prevActiveIndex=2 stays snapped until past BOTTOM_ACTIVE_SNAP_PX + hysteresis (56px).
  assert.equal(resolveActiveTurnFromScroll(measured, 3, 1848, 500, 2400, 36, 2), 2);
  assert.equal(resolveActiveTurnFromScroll(measured, 3, 1840, 500, 2400, 36, 2), 2);
});

test("styles.css isolates .sag-transcript from scroll anchoring and overlays .sag-sticky-prompt", () => {
  const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
  const transcriptBlock = css.match(/\.sag-transcript\s*\{[^}]*\}/)?.[0] ?? "";
  assert.match(transcriptBlock, /overflow-anchor:\s*none/);
  assert.match(transcriptBlock, /contain:\s*layout style/);
  const stickyBlock = css.match(/\.sag-sticky-prompt\s*\{[^}]*\}/)?.[0] ?? "";
  assert.match(stickyBlock, /position:\s*absolute/);
});
