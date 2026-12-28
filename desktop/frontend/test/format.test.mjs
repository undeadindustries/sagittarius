import assert from "node:assert/strict";
import test from "node:test";
import {
  brailleSpinnerFrame,
  clampFontSizePx,
  DEFAULT_CODE_FONT_SIZE_PX,
  DEFAULT_FONT_SIZE_PX,
  defaultModelEffortLabel,
  describeSystemPrompt,
  effectiveModelEffortLabel,
  formatEffortLabel,
  formatEffortMenuOption,
  formatHostStateBadge,
  formatLoadedContextSummary,
  formatMetricsSummary,
  formatProjectLabel,
  formatProviderModelLabel,
  formatSessionSubtitle,
  formatSessionSubtitleParts,
  formatToolDisplay,
  groupPromptPresets,
  looksLikeUnifiedDiff,
  modelEffortOptions,
  planReconnectRecovery,
  projectWorkspaceKey,
  sortActiveModels,
  sortSessionsNewestFirst,
  spinnerColorHex,
  stepFontSizes,
} from "../src/format.ts";
import { applyDaemonEvent, createSessionState } from "../src/state.ts";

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

  const split = formatSessionSubtitleParts(
    {
      sessionId: "sagittarius-4242",
      branch: "feat/demo",
      model: "gemini-2.5-pro",
      updated: "2026-12-03T14:20:00Z",
      live: true,
    },
    Date.parse("2026-12-04T10:00:00Z"),
  );
  assert.equal(split.branch, "feat/demo");
  assert.equal(split.model, "gemini-2.5-pro");
  assert.equal(split.meta, "feat/demo · gemini-2.5-pro");
  assert.notEqual(split.date, "");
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

  const geminiDynamic = {
    providerId: "gemini-apikey",
    displayId: "gemini",
    displayName: "Gemini",
    model: "gemini-4-hydrogen",
    capabilityHint:
      "adaptive (dynamic thinking) — decides depth per turn; pin a level or disable with 'none'",
    reasoningEfforts: ["minimal", "low", "medium", "high", "xhigh"],
    reasoningKnown: true,
  };
  assert.equal(defaultModelEffortLabel(geminiDynamic), "Auto");
  assert.equal(effectiveModelEffortLabel(geminiDynamic), "Auto");
  assert.equal(formatEffortMenuOption("", geminiDynamic), "Default (Auto)");
  assert.equal(formatEffortMenuOption("xhigh", geminiDynamic), "XHigh");

  const opusDefault = {
    providerId: "anthropic",
    displayId: "anthropic",
    displayName: "Anthropic",
    model: "claude-opus-5-5",
    defaultEffort: "medium",
    reasoningEfforts: ["low", "medium", "high", "xhigh", "max"],
    reasoningKnown: true,
  };
  assert.equal(defaultModelEffortLabel(opusDefault), "Medium");
  assert.equal(effectiveModelEffortLabel(opusDefault), "Medium");
  assert.equal(formatEffortMenuOption("", opusDefault), "Default (Medium)");

  const opusPinned = {
    ...opusDefault,
    globalSettings: { reasoningEffort: "low" },
  };
  assert.equal(effectiveModelEffortLabel(opusPinned), "Low");
});

test("formatProviderModelLabel and sortActiveModels qualify and sort provider/model alphabetically", () => {
  assert.equal(formatProviderModelLabel("gemini", "gemini-4-carbon"), "gemini/gemini-4-carbon");
  assert.equal(formatProviderModelLabel("Setup required", ""), "Setup required");
  assert.equal(formatProviderModelLabel("", "gemini-4-carbon"), "gemini-4-carbon");

  const unsorted = [
    { providerId: "gemini-apikey", displayId: "gemini", displayName: "Gemini", model: "gemini-4-hydrogen" },
    { providerId: "gemini-apikey", displayId: "gemini", displayName: "Gemini", model: "gemini-4-carbon" },
    { providerId: "anthropic", displayId: "anthropic", displayName: "Anthropic", model: "claude-opus-5-5" },
    { providerId: "openrouter", displayId: "openrouter", displayName: "OpenRouter", model: "z-ai/glm-5.3-flash" },
    { providerId: "openrouter", displayId: "openrouter", displayName: "OpenRouter", model: "anthropic/claude-opus-5.5" },
    { providerId: "gemini-vertex", displayId: "vertex", displayName: "Vertex AI", model: "gemini-4-carbon" },
  ];
  const sorted = sortActiveModels(unsorted);
  assert.deepEqual(
    sorted.map((m) => formatProviderModelLabel(m.displayId, m.model)),
    [
      "anthropic/claude-opus-5-5",
      "gemini/gemini-4-carbon",
      "gemini/gemini-4-hydrogen",
      "openrouter/anthropic/claude-opus-5.5",
      "openrouter/z-ai/glm-5.3-flash",
      "vertex/gemini-4-carbon",
    ],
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
    { action: "none", root: "", hostId: "", sessionId: "", toast: null },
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
      hostId: "",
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
      hostId: "",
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
      hostId: "",
      sessionId: "",
      toast: {
        message: "Background daemon restarted; reloaded your current chat.",
        isError: false,
      },
    },
  );

  // 5. Daemon restart on a remote SSH chat -> preserves hostId on both resume and new.
  assert.deepEqual(
    planReconnectRecovery({
      prevActiveId: "sess-remote",
      prevActiveRoot: "/srv/app",
      prevActiveHostId: "devbox",
      wasBusy: false,
      lostSessionIds: ["sess-remote"],
      summaries: [],
    }),
    {
      action: "new",
      root: "/srv/app",
      hostId: "devbox",
      sessionId: "",
      toast: {
        message: "Background daemon restarted; reloaded your current chat.",
        isError: false,
      },
    },
  );
});

test("sortSessionsNewestFirst puts unsaved live chats and newest timestamps first", () => {
  const input = [
    { sessionId: "old-aug", updated: "2026-08-24T10:00:00Z", live: false },
    { sessionId: "oct", updated: "2026-10-14T10:00:00Z", live: false },
    { sessionId: "dec-live", updated: "2026-12-04T08:00:00Z", live: true },
    { sessionId: "unsaved-live", live: true },
    { sessionId: "tie-b", updated: "2026-12-04T08:00:00Z", live: false },
    { sessionId: "tie-a", updated: "2026-12-04T08:00:00Z", live: false },
  ];
  const sorted = sortSessionsNewestFirst(input);
  assert.deepEqual(
    sorted.map((s) => s.sessionId),
    ["unsaved-live", "dec-live", "tie-a", "tie-b", "oct", "old-aug"],
  );
  // Input array must remain untouched.
  assert.equal(input[0]?.sessionId, "old-aug");
});

test("formatToolDisplay maps built-ins, MCP servers, shell, and subagents", () => {
  assert.deepEqual(formatToolDisplay("write_file"), {
    displayName: "Write file",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("edit"), {
    displayName: "Edit file",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("run_shell_command"), {
    displayName: "Shell",
    mcpServer: "",
    isSubagent: false,
    isShell: true,
  });
  assert.deepEqual(formatToolDisplay("batch_review"), {
    displayName: "Review",
    mcpServer: "",
    isSubagent: true,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("batch_fix"), {
    displayName: "Fix",
    mcpServer: "",
    isSubagent: true,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("mcp_gam_users_list"), {
    displayName: "users_list",
    mcpServer: "gam",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("team_send"), {
    displayName: "Direct team member",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("team_configure_member"), {
    displayName: "Configure team member",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("team_create_member"), {
    displayName: "Add team member",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("team_wait"), {
    displayName: "Wait on team",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("team_status"), {
    displayName: "Check team status",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.deepEqual(formatToolDisplay("team_release_member"), {
    displayName: "Release team member",
    mcpServer: "",
    isSubagent: false,
    isShell: false,
  });
  assert.equal(formatToolDisplay("custom_op", "bang-1").isShell, true);
});

test("looksLikeUnifiedDiff detects git unified diffs cleanly", () => {
  assert.equal(
    looksLikeUnifiedDiff("--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-a\n+b"),
    true,
  );
  assert.equal(looksLikeUnifiedDiff("Saved file main.go\nAll good."), false);
  assert.equal(looksLikeUnifiedDiff(""), false);
});

test("brailleSpinnerFrame and spinnerColorHex cycle cleanly", () => {
  assert.equal(brailleSpinnerFrame(0), "⠋");
  assert.equal(brailleSpinnerFrame(80), "⠙");
  assert.equal(brailleSpinnerFrame(800), "⠋");
  assert.match(spinnerColorHex(0, false), /^#[0-9a-f]{6}$/);
  assert.match(spinnerColorHex(1500, false), /^#[0-9a-f]{6}$/);
  assert.equal(spinnerColorHex(1500, true), "#d4d4d4");
});

test("formatLoadedContextSummary splits AGENTS.md from MEMORY.md and shortens tooltip paths", () => {
  const mixed = formatLoadedContextSummary(
    [
      "/Users/dev/src/yie/AGENTS.md",
      "/Users/dev/.sagittarius/MEMORY.md",
      "/Users/dev/src/yie/.sagittarius/MEMORY.md",
    ],
    117,
    false,
    "/Users/dev/src/yie",
    "/Users/dev",
  );
  assert.equal(mixed.text, "1 AGENTS.md · 2 memory · 117 skills");
  assert.equal(
    mixed.title,
    "./AGENTS.md\n~/.sagittarius/MEMORY.md\n./.sagittarius/MEMORY.md",
  );
  assert.deepEqual(mixed.files, [
    { kind: "AGENTS", shortPath: "./AGENTS.md" },
    { kind: "MEMORY", shortPath: "~/.sagittarius/MEMORY.md" },
    { kind: "MEMORY", shortPath: "./.sagittarius/MEMORY.md" },
  ]);

  // When working directly in userHome (~), ~/.sagittarius/MEMORY.md uses ~/.
  const homeOnly = formatLoadedContextSummary(
    ["/Users/dev/.sagittarius/MEMORY.md"],
    4,
    false,
    "/Users/dev",
    "/Users/dev",
  );
  assert.equal(homeOnly.text, "1 memory · 4 skills");
  assert.equal(homeOnly.title, "~/.sagittarius/MEMORY.md");

  const disabled = formatLoadedContextSummary([], 12, true, "/Users/dev", "/Users/dev");
  assert.equal(disabled.text, "skills: off");
  assert.equal(disabled.title, "");

  // Remote SSH session with remote ~/.sagittarius/AGENTS.md + client ~/.sagittarius/MEMORY.md.
  const sshSummary = formatLoadedContextSummary(
    [
      "ssh://spark1/home/rob/.sagittarius/AGENTS.md",
      "/home/rob/src/app/AGENTS.md",
      "/Users/robs/.sagittarius/MEMORY.md",
    ],
    117,
    false,
    "/home/rob/src/app",
    "/Users/robs",
    "spark1",
  );
  assert.equal(sshSummary.text, "2 AGENTS.md · 1 memory · 117 skills");
  assert.deepEqual(sshSummary.files, [
    { kind: "AGENTS", shortPath: "spark1:~/.sagittarius/AGENTS.md" },
    { kind: "AGENTS", shortPath: "./AGENTS.md" },
    { kind: "MEMORY", shortPath: "~/.sagittarius/MEMORY.md" },
  ]);

  // Brain-remote sessions also report raw remote paths without ssh:// prefix.
  const brainRemoteSummary = formatLoadedContextSummary(
    ["/home/rob/.sagittarius/AGENTS.md"],
    10,
    false,
    "/home/rob/src",
    "/Users/robs",
    "spark1",
  );
  assert.equal(brainRemoteSummary.title, "spark1:~/.sagittarius/AGENTS.md");
});

test("clampFontSizePx and stepFontSizes enforce bounds and keep UI/code defaults", () => {
  assert.equal(DEFAULT_FONT_SIZE_PX, 13);
  assert.equal(DEFAULT_CODE_FONT_SIZE_PX, 12);
  assert.equal(clampFontSizePx("", 13), 13);
  assert.equal(clampFontSizePx("bad", 12), 12);
  assert.equal(clampFontSizePx("8", 13), 10);
  assert.equal(clampFontSizePx("40", 13), 22);
  assert.equal(clampFontSizePx("15", 13), 15);

  assert.deepEqual(stepFontSizes(13, 12, 1), { fontSize: 14, codeFontSize: 13 });
  assert.deepEqual(stepFontSizes(13, 12, -1), { fontSize: 12, codeFontSize: 11 });
  assert.deepEqual(stepFontSizes(10, 10, -1), { fontSize: 10, codeFontSize: 10 });
  assert.deepEqual(stepFontSizes(22, 21, 1), { fontSize: 22, codeFontSize: 22 });
});

test("projectWorkspaceKey and formatHostStateBadge format local vs SSH hosts accessibly", () => {
  assert.equal(projectWorkspaceKey(undefined, "/Users/dev/src/app"), "/Users/dev/src/app");
  assert.equal(projectWorkspaceKey("", "/Users/dev/src/app"), "/Users/dev/src/app");
  assert.equal(projectWorkspaceKey("devbox", "/home/dev/src/app"), "ssh://devbox/home/dev/src/app");

  assert.equal(formatHostStateBadge(undefined, "ready"), null);
  assert.deepEqual(formatHostStateBadge("devbox", "ready", false), {
    label: "ssh:devbox",
    dotClass: "sag-status-dot sag-status-dot-ok",
    toneClass: "text-info",
    stateWord: "connected",
  });
  assert.deepEqual(formatHostStateBadge("devbox", "reconnecting", false), {
    label: "ssh:devbox · reconnecting",
    dotClass: "sag-status-dot sag-status-dot-warn",
    toneClass: "text-warning",
    stateWord: "reconnecting",
  });
  assert.deepEqual(formatHostStateBadge("devbox", "down", true), {
    label: "ssh:devbox · disconnected · brain-remote",
    dotClass: "sag-status-dot sag-status-dot-err",
    toneClass: "text-danger",
    stateWord: "disconnected",
  });
});

test("applyDaemonEvent updates remote_state on SessionViewState", () => {
  const st = createSessionState({
    sessionId: "sess-rem-1",
    root: "/home/dev/proj",
    hostId: "devbox",
    mode: "agent",
    status: { mode: "agent", hostId: "devbox", hostState: "ready" },
    latestSeq: 1,
  });
  applyDaemonEvent(st, {
    sessionId: "sess-rem-1",
    seq: 2,
    type: "remote_state",
    hostId: "devbox",
    hostState: "reconnecting",
  });
  assert.equal(st.handle.status.hostState, "reconnecting");
  assert.equal(st.handle.hostId, "devbox");
});
