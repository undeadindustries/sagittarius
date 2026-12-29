import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  filterPlanExecModels,
  parsePlanResponse,
  pendingPlanId,
  planCardState,
  resolvePlanExecSelection,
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

test("resolvePlanExecSelection prioritizes explicit pick > modes.agent > current model and guards toolsEnabled", () => {
  const modelsData = {
    currentProviderId: "gemini-apikey",
    currentModel: "gemini-4-neon",
    agentTargetProviderId: "anthropic",
    agentTargetModel: "claude-sonnet-4",
    agentTargetFromMode: true,
    projectAvailable: true,
    models: [
      {
        providerId: "gemini-apikey",
        displayId: "gemini",
        displayName: "Gemini",
        model: "gemini-4-neon",
        toolsEnabled: true,
      },
      {
        providerId: "anthropic",
        displayId: "anthropic",
        displayName: "Anthropic",
        model: "claude-sonnet-4",
        toolsEnabled: true,
        switchWarning: "Context is ~50k tokens; cache resets.",
      },
      {
        providerId: "gemini-enterprise",
        displayId: "gemini-enterprise",
        displayName: "Gemini Enterprise",
        model: "default",
        toolsEnabled: false,
      },
    ],
  };

  // 1. Default falls to daemon's resolved ModeAgent target even while current model is gemini-4-neon (plan mode).
  const def = resolvePlanExecSelection(modelsData, null, "gemini", "gemini-4-neon");
  assert.equal(def.providerId, "anthropic");
  assert.equal(def.model, "claude-sonnet-4");
  assert.equal(def.label, "anthropic/claude-sonnet-4");
  assert.equal(def.isExplicit, false);
  assert.equal(def.isAgentModeOverride, true);
  assert.equal(def.toolsEnabled, true);
  assert.equal(def.switchWarning, "Context is ~50k tokens; cache resets.");

  // 2. Explicit tool-capable selection overrides the modes.agent default.
  const picked = resolvePlanExecSelection(
    modelsData,
    { providerId: "gemini-apikey", model: "gemini-4-neon" },
    "gemini",
    "gemini-4-neon",
  );
  assert.equal(picked.providerId, "gemini-apikey");
  assert.equal(picked.label, "gemini/gemini-4-neon");
  assert.equal(picked.isExplicit, true);
  assert.equal(picked.isAgentModeOverride, false);

  // 3. Explicit pick pointing to a toolsEnabled=false model falls back to default.
  const disabledPick = resolvePlanExecSelection(
    modelsData,
    { providerId: "gemini-enterprise", model: "default" },
    "gemini",
    "gemini-4-neon",
  );
  assert.equal(disabledPick.providerId, "anthropic");
  assert.equal(disabledPick.isExplicit, false);

  // 3b. In team-lead mode, default execution target stays on the Team Lead's
  // active model rather than agentTargetModel and does not show the agent-mode badge.
  const teamLeadDefault = resolvePlanExecSelection(
    modelsData,
    null,
    "gemini",
    "gemini-4-neon",
    "team-lead",
  );
  assert.equal(teamLeadDefault.providerId, "gemini-apikey");
  assert.equal(teamLeadDefault.model, "gemini-4-neon");
  assert.equal(teamLeadDefault.isExplicit, false);
  assert.equal(teamLeadDefault.isAgentModeOverride, false);

  // 4. filterPlanExecModels places tool-capable models ahead of Tools off models.
  const ordered = filterPlanExecModels(modelsData.models, "");
  assert.equal(ordered[ordered.length - 1]?.providerId, "gemini-enterprise");
  assert.deepEqual(
    filterPlanExecModels(modelsData.models, "sonnet").map((m) => m.model),
    ["claude-sonnet-4"],
  );
});
