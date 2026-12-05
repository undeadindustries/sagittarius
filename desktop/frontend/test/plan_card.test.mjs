import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  parsePlanResponse,
  pendingPlanId,
  planCardState,
  shouldShortcutProceed,
} from "../src/plan_card.ts";
import {
  applyDaemonEvent,
  applySnapshotToSession,
  createSessionState,
} from "../src/state.ts";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const SHARED_FIXTURE = path.resolve(
  __dirname,
  "../../../internal/planflow/testdata/responses.txt",
);

test("parsePlanResponse matches Go internal/planflow shared fixtures 1:1", () => {
  const raw = fs.readFileSync(SHARED_FIXTURE, "utf8").replace(/\r\n/g, "\n");
  const sections = raw
    .split("=== ")
    .map((s) => s.trim())
    .filter(Boolean);
  assert.ok(sections.length >= 5, "expected at least 5 shared fixtures");

  for (const sec of sections) {
    const splitIdx = sec.indexOf(" ===\n");
    assert.ok(splitIdx > 0, `malformed fixture: ${sec}`);
    const header = sec.slice(0, splitIdx);
    const body = sec.slice(splitIdx + " ===\n".length);
    const [name, wantKind, wantTitle, wantPath, wantCountRaw] = header
      .split("|")
      .map((s) => s.trim());
    const wantCount = Number.parseInt(wantCountRaw, 10);

    const parsed = parsePlanResponse(body);
    if (wantKind === "none") {
      assert.equal(parsed, null, `fixture ${name} should be rejected`);
    } else {
      assert.ok(parsed, `fixture ${name} should match ${wantKind}`);
      assert.equal(parsed.kind, wantKind, name);
      assert.equal(parsed.card.title, wantTitle, name);
      assert.equal(parsed.card.path, wantPath, name);
      assert.equal(parsed.card.comments, wantCount, name);
    }
  }
});

test("planCardState and pendingPlanId track pending, feedback, superseded, and proceeded", () => {
  const plan1 = {
    kind: "plan",
    id: "p1",
    plan: { path: "docs/plans/a.md", title: "Plan A", summary: "v1" },
  };
  const fb1 = {
    kind: "plan_feedback",
    id: "f1",
    plan: { path: "docs/plans/a.md", title: "Plan A", comments: 2 },
  };
  const plan2 = {
    kind: "plan",
    id: "p2",
    plan: { path: "docs/plans/a.md", title: "Plan A", summary: "v2" },
  };
  const proc2 = {
    kind: "plan_proceed",
    id: "pr2",
    plan: { path: "docs/plans/a.md", title: "Plan A", comments: 1 },
  };

  assert.equal(planCardState("p1", [plan1]), "pending");
  assert.equal(pendingPlanId([plan1]), "p1");

  assert.equal(planCardState("p1", [plan1, fb1]), "feedback");
  assert.equal(pendingPlanId([plan1, fb1]), null);

  assert.equal(planCardState("p1", [plan1, fb1, plan2]), "superseded");
  assert.equal(planCardState("p2", [plan1, fb1, plan2]), "pending");
  assert.equal(pendingPlanId([plan1, fb1, plan2]), "p2");

  assert.equal(planCardState("p2", [plan1, fb1, plan2, proc2]), "proceeded");
  assert.equal(pendingPlanId([plan1, fb1, plan2, proc2]), null);
});

test("shouldShortcutProceed fires only on primary+Enter with empty composer, pending plan, and idle session", () => {
  const cmdEnter = { key: "Enter", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false };
  const ctrlEnter = { key: "Enter", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false };
  const plainEnter = { key: "Enter", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false };

  assert.equal(shouldShortcutProceed(cmdEnter, true, "", true, ""), true);
  assert.equal(shouldShortcutProceed(ctrlEnter, false, "   ", true, ""), true);
  assert.equal(shouldShortcutProceed(ctrlEnter, true, "", true, ""), false);
  assert.equal(shouldShortcutProceed(cmdEnter, false, "", true, ""), false);
  assert.equal(shouldShortcutProceed(plainEnter, true, "", true, ""), false);
  assert.equal(shouldShortcutProceed(cmdEnter, true, "draft text", true, ""), false);
  assert.equal(shouldShortcutProceed(cmdEnter, true, "", false, ""), false);
  assert.equal(shouldShortcutProceed(cmdEnter, true, "", true, "turn-1"), false);
  assert.equal(shouldShortcutProceed({ ...cmdEnter, repeat: true }, true, "", true, ""), false);
});

test("state.ts replaces present_plan tool card with plan item and restores snapshot roles", () => {
  const s = createSessionState({
    sessionId: "sess-plan",
    root: "/repo",
    mode: "plan",
    status: { mode: "plan" },
    latestSeq: 0,
  });

  applyDaemonEvent(s, {
    seq: 1,
    turnId: "t1",
    type: "tool_start",
    toolName: "present_plan",
    toolCallId: "call-1",
  });
  assert.equal(s.items.length, 1);
  assert.equal(s.items[0]?.kind, "tool");

  const fx = applyDaemonEvent(s, {
    seq: 2,
    turnId: "t1",
    type: "plan_ready",
    toolName: "present_plan",
    toolCallId: "call-1",
    plan: { path: "docs/plans/x.md", title: "Plan X", summary: "Do X" },
  });
  assert.equal(s.items.length, 1, "should replace tool card in place, not duplicate");
  assert.equal(s.items[0]?.kind, "plan");
  assert.deepEqual(fx.planReady, { sessionId: "sess-plan", path: "docs/plans/x.md" });

  // Tool result after plan_ready should not overwrite or re-add a tool card.
  applyDaemonEvent(s, {
    seq: 3,
    turnId: "t1",
    type: "tool_result",
    toolName: "present_plan",
    toolCallId: "call-1",
    text: '{"status":"presented"}',
  });
  assert.equal(s.items.length, 1);
  assert.equal(s.items[0]?.kind, "plan");

  // Snapshot restores plan, plan_feedback, and plan_proceed entries.
  const snapped = applySnapshotToSession(s, {
    session: s.handle,
    latestSeq: 10,
    transcript: [
      { role: "plan", text: "Plan X", plan: { path: "docs/plans/x.md", title: "Plan X", summary: "Do X" } },
      { role: "plan_feedback", text: "raw", plan: { path: "docs/plans/x.md", title: "Plan X", comments: 2 } },
      { role: "plan_proceed", text: "raw", plan: { path: "docs/plans/x.md", title: "Plan X", comments: 1 } },
    ],
  });
  assert.deepEqual(
    snapped.items.map((it) => it.kind),
    ["plan", "plan_feedback", "plan_proceed"],
  );
});
