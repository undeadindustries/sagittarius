import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { fileURLToPath } from "node:url";
import * as esbuild from "esbuild";
import { shouldCloseMenuOnScroll } from "../src/rowmenu.ts";
import { cycleModelTarget } from "../src/shortcuts.ts";
import { applyDaemonEvent, createSessionState } from "../src/state.ts";

async function loadPendingHelpers() {
  const out = await esbuild.build({
    stdin: {
      contents: `export {
        isCanonicalMode,
        isEffectivePopoverModel,
        isMidTurnModeInvoke,
        isModalSafeShortcutAction,
        matchesOrchestratorFilter,
        matchesPendingProvider,
        mergeEffectivePendingInteractions,
        normalizeCanonicalMode,
        promptResetLabelForScope,
        resolveDisplayedFooterState,
        resolveEffectiveModelPopoverSelection,
        resolveEffectivePromptPopoverId,
      } from "./workspace.ts";
      export { resolveSubagentSwitchWriteScope } from "./dialogs_models_modes.ts";`,
      resolveDir: fileURLToPath(new URL("../src", import.meta.url)),
      loader: "ts",
    },
    bundle: true,
    write: false,
    format: "esm",
    treeShaking: true,
    target: ["es2022"],
    logLevel: "silent",
  });
  const code = out.outputFiles[0].text;
  return import(`data:text/javascript;base64,${Buffer.from(code).toString("base64")}`);
}

const {
  isCanonicalMode,
  isEffectivePopoverModel,
  isMidTurnModeInvoke,
  isModalSafeShortcutAction,
  matchesOrchestratorFilter,
  matchesPendingProvider,
  mergeEffectivePendingInteractions,
  normalizeCanonicalMode,
  promptResetLabelForScope,
  resolveDisplayedFooterState,
  resolveEffectiveModelPopoverSelection,
  resolveEffectivePromptPopoverId,
  resolveSubagentSwitchWriteScope,
} = await loadPendingHelpers();

function baseHandle(overrides = {}) {
  return {
    sessionId: "sess-1",
    root: "/repo",
    mode: "agent",
    provider: "gemini",
    model: "gemini-2.5-pro",
    status: {
      mode: "agent",
      provider: "gemini",
      model: "gemini-2.5-pro",
      reasoningEffort: "medium",
      systemPromptId: "programmer",
      ...overrides.status,
    },
    latestSeq: 1,
    ...overrides.handle,
  };
}

test("resolveDisplayedFooterState reflects live state when status.pending is absent", () => {
  const footer = resolveDisplayedFooterState(baseHandle());
  assert.equal(footer.liveMode, "agent");
  assert.equal(footer.pendingMode, null);
  assert.equal(footer.composerMode, "agent");
  assert.equal(footer.modelName, "gemini/gemini-2.5-pro");
  assert.equal(footer.modelEffort, "Medium");
  assert.equal(footer.modelPending, false);
  assert.match(footer.modelTitle, /Model: gemini\/gemini-2.5-pro \(Medium\)/);
  assert.equal(footer.promptLabel, "Programmer");
  assert.equal(footer.promptVariantBadge, "");
  assert.equal(footer.promptPending, false);
  assert.equal(footer.promptTitle, "System Prompt: Programmer (Normal)");
});

test("resolveDisplayedFooterState overlays pending mode, model, effort, and system prompt", () => {
  // Staged mode + model (raw providerId gemini-vertex -> vertex) + custom/lite prompt.
  const staged = resolveDisplayedFooterState(
    baseHandle({
      status: {
        pending: {
          mode: "plan",
          provider: "anthropic",
          model: "claude-opus-4-6",
          systemPromptId: "sysadmin-lite",
        },
      },
    }),
  );
  assert.equal(staged.liveMode, "agent");
  assert.equal(staged.pendingMode, "plan");
  assert.equal(staged.composerMode, "plan");
  assert.equal(staged.modelName, "anthropic/claude-opus-4-6");
  // Switching to a different model without pending.reasoningEffort must not leak Gemini's "Medium".
  assert.equal(staged.modelEffort, "");
  assert.equal(staged.modelPending, true);
  assert.equal(
    staged.modelTitle,
    "Queued for next turn (currently running gemini/gemini-2.5-pro)",
  );
  assert.equal(staged.promptLabel, "System administrator");
  assert.equal(staged.promptVariantBadge, "Lite");
  assert.equal(staged.promptPending, true);
  assert.equal(staged.promptTitle, "Queued for next turn");

  // Pending mode equal to live mode does not show a redundant pending pill.
  const sameMode = resolveDisplayedFooterState(
    baseHandle({ status: { pending: { mode: "agent" } } }),
  );
  assert.equal(sameMode.pendingMode, null);
  assert.equal(sameMode.composerMode, "agent");

  // Effort-only pending change on the active model keeps modelName and updates effort.
  const effortOnly = resolveDisplayedFooterState(
    baseHandle({
      status: {
        defaultReasoningEffort: "medium",
        pending: { reasoningEffort: "high" },
      },
    }),
  );
  assert.equal(effortOnly.modelName, "gemini/gemini-2.5-pro");
  assert.equal(effortOnly.modelEffort, "High");
  assert.equal(effortOnly.modelPending, true);

  // Clearing effort to default on the active model falls back to defaultReasoningEffort.
  const effortCleared = resolveDisplayedFooterState(
    baseHandle({
      status: {
        reasoningEffort: "high",
        defaultReasoningEffort: "medium",
        pending: { reasoningEffort: "default" },
      },
    }),
  );
  assert.equal(effortCleared.modelEffort, "Medium");
  assert.equal(effortCleared.modelPending, true);
});

test("resolveDisplayedFooterState reflects live and pending Orchestrator routing", () => {
  const active = resolveDisplayedFooterState(
    baseHandle({
      status: {
        mode: "agent",
        provider: "gemini",
        model: "gemini-4-carbon",
        orchestratorEnabled: true,
        orchestratorConfigured: true,
        orchestratorSummary: "Plan: gemini-4-neon · Agent: gemini-4-carbon",
      },
    }),
  );
  assert.equal(active.orchestratorActive, true);
  assert.equal(active.modelPending, false);
  assert.match(active.modelTitle, /Orchestrator active/);
  assert.match(active.modelTitle, /Plan: gemini-4-neon/);

  const stagedPause = resolveDisplayedFooterState(
    baseHandle({
      status: {
        mode: "agent",
        provider: "gemini",
        model: "gemini-4-carbon",
        orchestratorEnabled: true,
        orchestratorConfigured: true,
        pending: { orchestrator: false },
      },
    }),
  );
  assert.equal(stagedPause.orchestratorActive, false);
  assert.equal(stagedPause.modelPending, true);
  assert.match(stagedPause.modelTitle, /Single-model mode queued for next turn/);

  const stagedEnable = resolveDisplayedFooterState(
    baseHandle({
      status: {
        mode: "plan",
        provider: "gemini",
        model: "gemini-4-carbon",
        orchestratorEnabled: false,
        orchestratorConfigured: true,
        pending: { orchestrator: true, model: "gemini-4-neon" },
      },
    }),
  );
  assert.equal(stagedEnable.orchestratorActive, true);
  assert.equal(stagedEnable.modelPending, true);
  assert.equal(stagedEnable.modelName, "gemini/gemini-4-neon");
  assert.match(stagedEnable.modelTitle, /Orchestrator queued for next turn/);

  assert.equal(matchesOrchestratorFilter(""), true);
  assert.equal(matchesOrchestratorFilter("orch"), true);
  assert.equal(matchesOrchestratorFilter("auto"), true);
  assert.equal(matchesOrchestratorFilter("deepseek"), false);

  assert.deepEqual(resolveSubagentSwitchWriteScope("global", true, true), {
    writeScope: "project",
    redirected: true,
  });
  assert.deepEqual(resolveSubagentSwitchWriteScope("global", true, false), {
    writeScope: "global",
    redirected: false,
  });
  assert.deepEqual(resolveSubagentSwitchWriteScope("global", false, true), {
    writeScope: "global",
    redirected: false,
  });
  assert.deepEqual(resolveSubagentSwitchWriteScope("project", true, true), {
    writeScope: "project",
    redirected: false,
  });
});

test("state.ts preserves status.pending during turn and clears it on status update or turn_done", () => {
  const st = createSessionState(baseHandle());
  applyDaemonEvent(
    st,
    { sessionId: "sess-1", seq: 2, turnId: "t-1", type: "text", text: "Streaming..." },
    1000,
  );
  assert.equal(st.activeTurnId, "t-1");

  // Mid-turn staging emits status with pending populated.
  applyDaemonEvent(
    st,
    {
      sessionId: "sess-1",
      seq: 3,
      turnId: "t-1",
      type: "status",
      status: {
        mode: "agent",
        provider: "gemini",
        model: "gemini-2.5-pro",
        pending: {
          mode: "ask",
          provider: "gemini-vertex",
          model: "gemini-2.5-flash",
          reasoningEffort: "low",
          systemPromptId: "",
          systemPromptDetail: "System Prompt: Creative assistant (low context)",
        },
      },
    },
    1050,
  );
  const midFooter = resolveDisplayedFooterState(st.handle);
  assert.equal(midFooter.pendingMode, "ask");
  assert.equal(midFooter.modelName, "vertex/gemini-2.5-flash");
  assert.equal(midFooter.modelEffort, "Low");
  assert.equal(midFooter.promptLabel, "Creative assistant");
  assert.equal(midFooter.promptVariantBadge, "Lite");
  assert.equal(midFooter.promptPending, true);

  // Turn boundary: daemon flushes pending into live status and omits pending.
  applyDaemonEvent(
    st,
    {
      sessionId: "sess-1",
      seq: 4,
      type: "status",
      status: {
        mode: "ask",
        provider: "vertex",
        model: "gemini-2.5-flash",
        reasoningEffort: "low",
        systemPromptId: "creative-assistant-lite",
      },
    },
    1100,
  );
  assert.equal(st.handle.status.pending, undefined);
  const postStatusFooter = resolveDisplayedFooterState(st.handle);
  assert.equal(postStatusFooter.liveMode, "ask");
  assert.equal(postStatusFooter.pendingMode, null);
  assert.equal(postStatusFooter.modelPending, false);
  assert.equal(postStatusFooter.promptPending, false);

  // Defense-in-depth: if pending were still present when turn_done arrived, turn_done clears it.
  st.handle.status.pending = { mode: "debug" };
  applyDaemonEvent(
    st,
    { sessionId: "sess-1", seq: 5, turnId: "t-1", type: "turn_done" },
    1150,
  );
  assert.equal(st.activeTurnId, "");
  assert.equal(st.handle.status.pending, undefined);
});

test("resolveEffectiveModelPopoverSelection and resolveEffectivePromptPopoverId overlay pending picks", () => {
  const modelsData = {
    currentProviderId: "gemini-apikey",
    currentModel: "gemini-2.5-pro",
    projectAvailable: true,
    models: [
      {
        providerId: "anthropic",
        displayId: "anthropic",
        displayName: "Anthropic",
        model: "claude-opus-4-6",
      },
      {
        providerId: "gemini-apikey",
        displayId: "gemini",
        displayName: "Gemini",
        model: "gemini-2.5-pro",
      },
      {
        providerId: "gemini-vertex",
        displayId: "vertex",
        displayName: "Vertex AI",
        model: "gemini-2.5-pro",
      },
    ],
  };

  assert.equal(
    matchesPendingProvider("gemini", { providerId: "gemini-apikey", displayId: "gemini" }),
    true,
  );
  assert.equal(
    matchesPendingProvider("gemini-vertex", { providerId: "gemini-vertex", displayId: "vertex" }),
    true,
  );
  assert.equal(
    matchesPendingProvider("vertex", { providerId: "gemini-apikey", displayId: "gemini" }),
    false,
  );

  // Disambiguates duplicate model IDs across gemini vs vertex using pending.provider displayId.
  const selVertex = resolveEffectiveModelPopoverSelection(modelsData, {
    mode: "agent",
    reasoningEffort: "high",
    pending: { provider: "vertex", model: "gemini-2.5-pro", reasoningEffort: "low" },
  });
  assert.deepEqual(selVertex, {
    providerId: "gemini-vertex",
    model: "gemini-2.5-pro",
    effort: "low",
    hasPendingEffort: true,
    isPending: true,
  });

  // Repeated Ctrl+/ mid-turn advances from the staged model rather than repeating step 1.
  const nextAfterVertex = cycleModelTarget(
    modelsData.models,
    selVertex.providerId,
    selVertex.model,
    1,
  );
  assert.equal(nextAfterVertex?.providerId, "anthropic");

  // Prompt popover selection prefers pending preset, custom name, or reset detail.
  assert.equal(
    resolveEffectivePromptPopoverId(
      { currentId: "programmer" },
      { mode: "agent", pending: { systemPromptId: "sysadmin-lite" } },
    ),
    "sysadmin-lite",
  );
  assert.equal(
    resolveEffectivePromptPopoverId(
      { currentId: "sysadmin-lite" },
      {
        mode: "agent",
        pending: { systemPromptId: "", systemPromptDetail: "System Prompt: Programmer" },
      },
    ),
    "programmer",
  );

  assert.equal(promptResetLabelForScope("project"), "Clear Project Override (Use Global)");
  assert.equal(promptResetLabelForScope("global"), "Reset Global to Default");

  assert.equal(isMidTurnModeInvoke("/mode", "plan"), true);
  assert.equal(isMidTurnModeInvoke("mode", "DEBUG"), true);
  assert.equal(isMidTurnModeInvoke("mode", "invalid"), false);
  assert.equal(isMidTurnModeInvoke("clear", ""), false);
});

test("shouldCloseMenuOnScroll ignores unrelated streaming containers and closes on ancestor scroll", () => {
  const anchor = { name: "row-btn" };
  const sidebarScroll = {
    contains(node) {
      return node === anchor;
    },
  };
  const transcriptScroll = {
    contains() {
      return false;
    },
  };
  const docTarget = { nodeType: 9 };

  assert.equal(shouldCloseMenuOnScroll(transcriptScroll, anchor), false);
  assert.equal(shouldCloseMenuOnScroll(sidebarScroll, anchor), true);
  assert.equal(shouldCloseMenuOnScroll(docTarget, anchor), true);
  assert.equal(shouldCloseMenuOnScroll(null, anchor), true);
});

test("workspace.ts never calls clearNode(this.statusFooterEl) and styles.css defines pending cues", () => {
  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  assert.ok(
    !wsSrc.includes("clearNode(this.statusFooterEl)"),
    "renderComposerControls must patch statusFooterEl in place without detaching open popovers",
  );

  const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
  assert.match(css, /\.sag-pending-pill\s*\{/);
  assert.match(css, /\.sag-mode-pill\.is-pending\s*\{/);
  assert.match(css, /\[data-sag-theme="greyscale"\]\s+\.sag-pending-pill/);
});

test("isEffectivePopoverModel detects mid-turn switch back to Turn-1 model from effort submenu", () => {
  const modelsData = {
    currentProviderId: "gemini-apikey",
    currentModel: "gemini-2.5-pro",
    models: [
      {
        providerId: "gemini-apikey",
        displayId: "gemini",
        model: "gemini-2.5-pro",
      },
      {
        providerId: "anthropic",
        displayId: "anthropic",
        model: "claude-opus-4-6",
      },
      {
        providerId: "gemini-vertex",
        displayId: "vertex",
        model: "gemini-2.5-pro",
      },
    ],
  };

  // Without pending model: Turn-1 model is current, other models are not.
  assert.equal(
    isEffectivePopoverModel(
      modelsData,
      { mode: "agent" },
      { providerId: "gemini-apikey", model: "gemini-2.5-pro" },
    ),
    true,
  );
  assert.equal(
    isEffectivePopoverModel(
      modelsData,
      { mode: "agent" },
      { providerId: "anthropic", model: "claude-opus-4-6" },
    ),
    false,
  );

  // Mid-turn with Model B staged: Turn-1 Model A is NOT current, so picking an
  // effort on Model A must run modelsSelect to stage Model A back before modelsSetting.
  const stagedBStatus = {
    mode: "agent",
    pending: { provider: "anthropic", model: "claude-opus-4-6" },
  };
  assert.equal(
    isEffectivePopoverModel(
      modelsData,
      stagedBStatus,
      { providerId: "gemini-apikey", model: "gemini-2.5-pro" },
    ),
    false,
  );
  assert.equal(
    isEffectivePopoverModel(
      modelsData,
      stagedBStatus,
      { providerId: "anthropic", model: "claude-opus-4-6" },
    ),
    true,
  );

  // Disambiguates duplicate model IDs across providers via displayId.
  const stagedVertexStatus = {
    mode: "agent",
    pending: { provider: "vertex", model: "gemini-2.5-pro" },
  };
  assert.equal(
    isEffectivePopoverModel(
      modelsData,
      stagedVertexStatus,
      { providerId: "gemini-apikey", model: "gemini-2.5-pro" },
    ),
    false,
  );
  assert.equal(
    isEffectivePopoverModel(
      modelsData,
      stagedVertexStatus,
      { providerId: "gemini-vertex", model: "gemini-2.5-pro" },
    ),
    true,
  );
});

test("styles.css splits greyscale progress bar vendor pseudo-elements into separate rules", () => {
  const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
  assert.doesNotMatch(
    css,
    /::-(webkit|moz)-[a-z-]+\s*,/,
    "vendor pseudo-elements must not be comma-combined or WebKit/Gecko drops the entire rule",
  );
  for (const variant of ["ok", "warn", "danger"]) {
    assert.match(
      css,
      new RegExp(
        `\\[data-sag-theme="greyscale"\\]\\s+\\.sag-mem-progress-${variant}::-webkit-progress-value\\s*\\{`,
      ),
      `missing separate webkit rule for greyscale .sag-mem-progress-${variant}`,
    );
    assert.match(
      css,
      new RegExp(
        `\\[data-sag-theme="greyscale"\\]\\s+\\.sag-mem-progress-${variant}::-moz-progress-bar\\s*\\{`,
      ),
      `missing separate moz rule for greyscale .sag-mem-progress-${variant}`,
    );
  }
});

test("isModalSafeShortcutAction blocks mutating global shortcuts behind open dialogs", () => {
  for (const allowed of ["zoom-in", "zoom-out", "zoom-reset"]) {
    assert.equal(isModalSafeShortcutAction(allowed), true, allowed);
  }
  for (const blocked of [
    "new-session",
    "open-settings",
    "open-providers",
    "open-model-picker",
    "command-palette",
    "quick-open",
    "file-save",
    "edit-undo",
    "edit-redo",
    "mode-plan",
    "next-model",
    "toggle-yolo",
  ]) {
    assert.equal(isModalSafeShortcutAction(blocked), false, blocked);
  }

  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  assert.match(
    wsSrc,
    /if \(document\.querySelector\("dialog\[open\]"\) && !isModalSafeShortcutAction\(action\)\)/,
  );
  assert.match(wsSrc, /this\.closePlanExecModelMenu\(\{\s*restoreFocus:\s*true\s*\}\);/);
  assert.match(wsSrc, /focusFirstItem:\s*true/);
});

test("Team Lead mode normalization, bubbled pending confirmations, and scrollback origin work end-to-end", () => {
  assert.equal(isCanonicalMode("team-lead"), true);
  assert.equal(normalizeCanonicalMode("team-lead"), "team-lead");
  assert.equal(normalizeCanonicalMode("lead"), "team-lead");
  assert.equal(isMidTurnModeInvoke("/mode", "team-lead"), true);
  assert.equal(isMidTurnModeInvoke("mode", "lead"), true);

  const footer = resolveDisplayedFooterState(
    baseHandle({
      handle: { mode: "team-lead" },
      status: { mode: "team-lead" },
    }),
  );
  assert.equal(footer.liveMode, "team-lead");
  assert.equal(footer.composerMode, "team-lead");

  const merged = mergeEffectivePendingInteractions(
    "lead-1",
    [{ interactionId: "i-1", kind: "confirm", sessionId: "mem-a", memberName: "coder" }],
    [
      {
        memberSessionId: "mem-a",
        memberName: "coder",
        root: "/repo",
        interaction: { interactionId: "i-1", kind: "confirm", toolName: "run_shell_command" },
      },
      {
        memberSessionId: "mem-b",
        memberName: "qa",
        root: "/repo",
        interaction: { interactionId: "i-2", kind: "confirm", toolName: "run_shell_command" },
      },
    ],
  );
  assert.equal(merged.length, 2);
  assert.equal(merged[1].sessionId, "mem-b");
  assert.equal(merged[1].memberName, "qa");

  const st = createSessionState(baseHandle());
  applyDaemonEvent(st, {
    sessionId: "sess-1",
    seq: 2,
    type: "scrollback",
    scrollbackRole: "user",
    origin: "team_lead",
    text: "Implement the movement controller",
  });
  assert.equal(st.items[0]?.kind, "user");
  assert.equal(st.items[0]?.origin, "team_lead");
});
