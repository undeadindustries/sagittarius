import assert from "node:assert/strict";
import test from "node:test";
import {
  describeSystemPrompt,
  formatEffortLabel,
  formatMetricsSummary,
  formatProjectLabel,
  formatSessionSubtitle,
  groupPromptPresets,
  modelEffortOptions,
  planReconnectRecovery,
} from "../src/format.ts";

test("formatProjectLabel collapses user home to ~ and keeps basenames otherwise", () => {
  assert.equal(formatProjectLabel("/Users/dev", "/Users/dev"), "~");
  assert.equal(formatProjectLabel("/Users/dev/", "/Users/dev"), "~");
  assert.equal(formatProjectLabel("/Users/dev/src/app", "/Users/dev"), "app");
});

test("formatSessionSubtitle never slices default CLI session IDs into 'sagittar'", () => {
  const noMeta = formatSessionSubtitle({
    sessionId: "sagittarius-4242",
    live: false,
  });
  assert.equal(noMeta, "");

  const withBranchAndDate = formatSessionSubtitle(
    {
      sessionId: "sagittarius-4242",
      branch: "main",
      updated: "2026-12-03T14:20:00Z",
      live: false,
    },
    Date.parse("2026-12-04T10:00:00Z"),
  );
  assert.match(withBranchAndDate, /^main · /);
  assert.doesNotMatch(withBranchAndDate, /sagittar/);
});

test("formatMetricsSummary formats tokens, context %, speed, and cost", () => {
  assert.deepEqual(formatMetricsSummary(undefined), { text: "", title: "" });

  const out = formatMetricsSummary({
    lastInputTokens: 1200,
    lastOutputTokens: 340,
    lastCacheReported: true,
    lastCacheHitPct: 65,
    inputTokens: 12400,
    outputTokens: 2400,
    contextTokens: 44000,
    contextLimit: 200000,
    contextPct: 22,
    tokensPerSec: 42.3,
    sessionCostKnown: true,
    sessionCostUsd: 0.0412,
  });
  assert.equal(out.text, "↑1.2k ↓340 · Σ 14.8k · 22% ctx · 42 tok/s · $0.0412");
  assert.match(out.title, /65% cached/);
  assert.match(out.title, /\$0\.0412/);
});

test("describeSystemPrompt and groupPromptPresets pair normal and lite variants", () => {
  assert.deepEqual(describeSystemPrompt("programmer", ""), {
    label: "Programmer",
    variant: "normal",
  });
  assert.deepEqual(describeSystemPrompt("programmer-lite", ""), {
    label: "Programmer",
    variant: "lite",
  });
  assert.deepEqual(describeSystemPrompt("my-custom", ""), {
    label: "my-custom",
    variant: "custom",
  });

  const groups = groupPromptPresets([
    { id: "programmer", label: "Programmer", personality: "programmer", variant: "full" },
    { id: "programmer-lite", label: "Programmer (low context)", personality: "programmer", variant: "lite" },
    { id: "sysadmin", label: "System administrator", personality: "sysadmin", variant: "full" },
    { id: "sysadmin-lite", label: "System administrator (low context)", personality: "sysadmin", variant: "lite" },
  ]);
  assert.equal(groups.length, 2);
  assert.deepEqual(groups[0], {
    personality: "programmer",
    label: "Programmer",
    normalId: "programmer",
    liteId: "programmer-lite",
  });
});

test("modelEffortOptions and formatEffortLabel handle known and unknown models", () => {
  assert.equal(formatEffortLabel("medium"), "Medium");
  assert.equal(formatEffortLabel("xhigh"), "XHigh");
  assert.equal(formatEffortLabel(""), "");

  assert.deepEqual(
    modelEffortOptions({
      providerId: "anthropic",
      displayId: "anthropic",
      displayName: "Anthropic",
      model: "claude-opus-5-5",
      reasoningKnown: true,
      reasoningEfforts: ["low", "medium", "high"],
    }),
    ["", "low", "medium", "high"],
  );
  assert.deepEqual(
    modelEffortOptions({
      providerId: "openai",
      displayId: "openai",
      displayName: "OpenAI",
      model: "gpt-legacy",
      reasoningKnown: true,
      reasoningEfforts: [],
    }),
    [],
  );
});

test("planReconnectRecovery stays silent on hiccups and auto-restores lost active chats", () => {
  // 1. Transient socket hiccup where all sessions survived -> silent no-op.
  assert.deepEqual(
    planReconnectRecovery({
      prevActiveId: "sess-1",
      prevActiveRoot: "/workspace/app",
      wasBusy: false,
      lostSessionIds: [],
      summaries: [{ sessionId: "sess-1", root: "/workspace/app", live: true }],
    }),
    { action: "none", root: "", sessionId: "", toast: null },
  );

  // 2. Daemon restart while idle on a persisted chat -> auto-resume + info toast.
  assert.deepEqual(
    planReconnectRecovery({
      prevActiveId: "sess-1",
      prevActiveRoot: "/workspace/app",
      wasBusy: false,
      lostSessionIds: ["sess-1", "sess-2"],
      summaries: [{ sessionId: "sess-1", root: "/workspace/app", live: false }],
    }),
    {
      action: "resume",
      root: "/workspace/app",
      sessionId: "sess-1",
      toast: {
        message: "Background daemon restarted; reloaded your current chat.",
        isError: false,
      },
    },
  );

  // 3. Daemon restart mid-reply -> auto-resume + error toast.
  assert.deepEqual(
    planReconnectRecovery({
      prevActiveId: "sess-1",
      prevActiveRoot: "/workspace/app",
      wasBusy: true,
      lostSessionIds: ["sess-1"],
      summaries: [{ sessionId: "sess-1", root: "/workspace/app", live: false }],
    }),
    {
      action: "resume",
      root: "/workspace/app",
      sessionId: "sess-1",
      toast: {
        message: "Connection to the background daemon was lost mid-reply; reloaded your current chat.",
        isError: true,
      },
    },
  );

  // 4. Daemon restart on an unsaved empty chat -> open fresh chat in same root.
  assert.deepEqual(
    planReconnectRecovery({
      prevActiveId: "sess-unsaved",
      prevActiveRoot: "/workspace/app",
      wasBusy: false,
      lostSessionIds: ["sess-unsaved"],
      summaries: [],
    }),
    {
      action: "new",
      root: "/workspace/app",
      sessionId: "",
      toast: {
        message: "Background daemon restarted; reloaded your current chat.",
        isError: false,
      },
    },
  );
});
