import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { fileURLToPath } from "node:url";
import * as esbuild from "esbuild";

async function loadWorkspaceHelpers() {
  const out = await esbuild.build({
    stdin: {
      contents: `export {
        buildComposerDraftRecord,
        canPersistSessionComposerDraft,
        clampPopoverSubmenuTop,
        classifyRunSlashInput,
        composerDraftKey,
        defaultPopoverScopeForWorkspace,
        filterActiveModels,
        goalBadgeChoices,
        goalBadgeModalBody,
        goalBadgeTooltip,
        grillBadgeChoices,
      } from "./workspace.ts";
      export {
        resolveGlobalActiveModels,
        resolveScopedActiveModels,
      } from "./dialogs_providers.ts";`,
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
  buildComposerDraftRecord,
  canPersistSessionComposerDraft,
  clampPopoverSubmenuTop,
  classifyRunSlashInput,
  composerDraftKey,
  defaultPopoverScopeForWorkspace,
  filterActiveModels,
  goalBadgeChoices,
  goalBadgeModalBody,
  goalBadgeTooltip,
  grillBadgeChoices,
  resolveGlobalActiveModels,
  resolveScopedActiveModels,
} = await loadWorkspaceHelpers();

test("classifyRunSlashInput distinguishes bare /run, /run <cmd>, and normal slash ops", () => {
  assert.equal(classifyRunSlashInput("/run"), "usage");
  assert.equal(classifyRunSlashInput("/RUN"), "usage");
  assert.equal(classifyRunSlashInput("/run ls -la"), "bang");
  assert.equal(classifyRunSlashInput("/RUN\tgit status"), "bang");
  assert.equal(classifyRunSlashInput("/run\necho ok"), "bang");
  assert.equal(classifyRunSlashInput("/runner"), "none");
  assert.equal(classifyRunSlashInput("/help"), "none");
  assert.equal(classifyRunSlashInput("plain prompt"), "none");
});

test("filterActiveModels matches providerId, displayId, displayName, and model case-insensitively", () => {
  const models = [
    {
      providerId: "gemini-apikey",
      displayId: "gemini",
      displayName: "Google Gemini",
      model: "gemini-2.5-pro",
    },
    {
      providerId: "anthropic",
      displayId: "anthropic",
      displayName: "Anthropic",
      model: "claude-opus-4-6",
    },
    {
      providerId: "local-vllm",
      displayId: "local-gpu",
      displayName: "Local GPU vLLM",
      model: "qwen3-coder-30b",
    },
  ];

  assert.equal(filterActiveModels(models, "").length, 3);
  assert.deepEqual(
    filterActiveModels(models, "OPUS").map((m) => m.model),
    ["claude-opus-4-6"],
  );
  assert.deepEqual(
    filterActiveModels(models, "local-gpu/qwen").map((m) => m.providerId),
    ["local-vllm"],
  );
  assert.deepEqual(
    filterActiveModels(models, "Local GPU").map((m) => m.providerId),
    ["local-vllm"],
  );
  assert.deepEqual(filterActiveModels(models, "nonexistent"), []);
});

test("clampPopoverSubmenuTop aligns with hovered row while clamping to menu bottom and viewport top", () => {
  // Tall menu (top=270, height=420), submenu height=160:
  // Top row (rowTop=314 -> desired=44) aligns directly.
  assert.equal(clampPopoverSubmenuTop(270, 420, 314, 160), 44);
  // Bottom row (rowTop=610 -> desired=340) clamps to 420 - 160 = 260 so it never overflows below menu.
  assert.equal(clampPopoverSubmenuTop(270, 420, 610, 160), 260);
  // Short 1-row menu (top=600, height=90), submenu height=160: grows upward (-70), bottom flush with menu.
  assert.equal(clampPopoverSubmenuTop(600, 90, 636, 160), -70);
  // Very short viewport (menuTop=30, height=90, submenu=160): clamps to minTop = 8 - 30 = -22.
  assert.equal(clampPopoverSubmenuTop(30, 90, 50, 160), -22);
});

test("goalBadgeChoices and grillBadgeChoices switch Pause vs Resume based on status text", () => {
  assert.deepEqual(
    goalBadgeChoices("Goal 2/10 - active").map((c) => c.id),
    ["pause", "done", "clear"],
  );
  assert.deepEqual(
    goalBadgeChoices("Goal 2/10 - paused").map((c) => c.id),
    ["resume", "done", "clear"],
  );
  assert.deepEqual(
    goalBadgeChoices("Goal 4/10 - blocked").map((c) => c.id),
    ["resume", "done", "clear"],
  );

  assert.deepEqual(
    grillBadgeChoices("Grill 3 - active").map((c) => c.id),
    ["pause", "done", "clear"],
  );
  assert.deepEqual(
    grillBadgeChoices("Grill 3 - paused").map((c) => c.id),
    ["resume", "done", "clear"],
  );
});

test("goalBadgeTooltip and goalBadgeModalBody surface pause/evaluator reasons", () => {
  assert.equal(goalBadgeTooltip(), "Manage active goal (/goal)");
  assert.equal(goalBadgeTooltip("   "), "Manage active goal (/goal)");
  assert.equal(
    goalBadgeTooltip("evaluator failed: malformed tool call"),
    "Manage active goal (/goal)\nevaluator failed: malformed tool call",
  );
  const longReason = "r".repeat(300);
  const tooltip = goalBadgeTooltip(longReason);
  assert.ok(tooltip.startsWith("Manage active goal (/goal)\n"));
  assert.ok(tooltip.endsWith("…"));
  assert.equal(tooltip.split("\n")[1].length, 240);

  assert.equal(goalBadgeModalBody("Goal 1/500 — paused", false), "Goal 1/500 — paused");
  assert.equal(
    goalBadgeModalBody("Goal 1/500 — paused", false, "evaluator failed: HTTP 404"),
    "Goal 1/500 — paused\n\nReason: evaluator failed: HTTP 404",
  );
  assert.equal(
    goalBadgeModalBody("Goal 1/500 — active", true, "still checking"),
    "Goal 1/500 — active\n\nReason: still checking\n\nActive turn running — Pause or Stop first before marking done or clearing.",
  );
});

test("buildComposerDraftRecord handles empty deletion, queue capping, and 4 MiB byte cap", () => {
  assert.equal(composerDraftKey("abc-123"), "session:abc-123");

  assert.deepEqual(buildComposerDraftRecord("s1", "", [], "2026-12-10T00:00:00Z"), {
    kind: "empty",
  });
  assert.deepEqual(buildComposerDraftRecord("s1", "", [""], "2026-12-10T00:00:00Z"), {
    kind: "empty",
  });

  const saved = buildComposerDraftRecord(
    "s1",
    "fix tests",
    ["then lint", ""],
    "2026-12-10T00:00:00Z",
  );
  assert.equal(saved.kind, "record");
  if (saved.kind === "record") {
    assert.deepEqual(saved.record, {
      v: 1,
      key: "session:s1",
      text: "fix tests",
      queue: ["then lint"],
      savedAt: "2026-12-10T00:00:00Z",
    });
  }

  // Queue-only draft (unsent composer empty while turn is running) still persists.
  const queueOnly = buildComposerDraftRecord(
    "s1",
    "",
    ["follow-up 1"],
    "2026-12-10T00:00:00Z",
  );
  assert.equal(queueOnly.kind, "record");

  // Oversize (> 4 MiB) is rejected without throwing.
  const huge = "x".repeat(4 * 1024 * 1024 + 1);
  assert.deepEqual(buildComposerDraftRecord("s1", huge, [], "2026-12-10T00:00:00Z"), {
    kind: "oversize",
  });
});

test("styles.css isolates popover scrolling to .sag-popover-scroll so .sag-popover-submenu is not clipped", () => {
  const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
  const menuBlocks = [...css.matchAll(/\.sag-popover-menu\s*\{([^}]*)\}/g)];
  assert.ok(menuBlocks.length > 0, "expected .sag-popover-menu rule");
  for (const m of menuBlocks) {
    assert.ok(
      !/overflow(-x|-y)?\s*:\s*(auto|scroll|hidden|clip)/.test(m[1] ?? ""),
      ".sag-popover-menu must not clip horizontal overflow needed by .sag-popover-submenu",
    );
  }
  const scrollMatch = /\.sag-popover-scroll\s*\{([^}]*)\}/.exec(css);
  assert.ok(scrollMatch, "expected .sag-popover-scroll rule");
  assert.match(scrollMatch[1] ?? "", /overflow-y\s*:\s*auto/);
  assert.match(scrollMatch[1] ?? "", /overflow-x\s*:\s*hidden/);
});

test("resolveGlobalActiveModels and resolveScopedActiveModels prevent project-only activeModels leak", () => {
  const projectOnlyProvider = {
    id: "openrouter",
    displayId: "openrouter",
    displayName: "OpenRouter",
    wireFormat: "openai-chat",
    isCustom: true,
    isActive: true,
    activeModels: ["anthropic/claude-opus-4-6"],
    projectActiveModels: ["anthropic/claude-opus-4-6"],
  };

  // Global curator and empty-project-save fallback must see [] rather than leaking projectActiveModels.
  assert.deepEqual(resolveGlobalActiveModels(projectOnlyProvider), []);
  assert.deepEqual(resolveScopedActiveModels(projectOnlyProvider, "global"), {
    activeList: [],
    hasProjectOverride: false,
  });
  assert.deepEqual(resolveScopedActiveModels(projectOnlyProvider, "project"), {
    activeList: ["anthropic/claude-opus-4-6"],
    hasProjectOverride: true,
  });

  // Both global and project configured -> each scope resolves its own list.
  const bothScopesProvider = {
    ...projectOnlyProvider,
    globalActiveModels: ["openai/gpt-4o"],
    projectActiveModels: ["anthropic/claude-opus-4-6"],
    activeModels: ["anthropic/claude-opus-4-6"],
  };
  assert.deepEqual(resolveGlobalActiveModels(bothScopesProvider), ["openai/gpt-4o"]);
  assert.deepEqual(resolveScopedActiveModels(bothScopesProvider, "global"), {
    activeList: ["openai/gpt-4o"],
    hasProjectOverride: false,
  });

  // Legacy daemon fallback when neither globalActiveModels nor projectActiveModels is populated.
  const legacyProvider = {
    id: "gemini-apikey",
    displayId: "gemini",
    displayName: "Gemini",
    wireFormat: "gemini",
    isCustom: false,
    isActive: true,
    activeModels: ["gemini-2.5-pro"],
  };
  assert.deepEqual(resolveGlobalActiveModels(legacyProvider), ["gemini-2.5-pro"]);
});

test("defaultPopoverScopeForWorkspace defaults to project when a workspace is open and resets across workspace switches", () => {
  assert.equal(defaultPopoverScopeForWorkspace("local:/repo-a", "", "global"), "project");
  assert.equal(defaultPopoverScopeForWorkspace("", "", "project"), "global");
  // Manual Global pin sticks within the same workspace.
  assert.equal(
    defaultPopoverScopeForWorkspace("local:/repo-a", "local:/repo-a", "global"),
    "global",
  );
  // Switching to another workspace resets back to project so changes stay isolated.
  assert.equal(
    defaultPopoverScopeForWorkspace("local:/repo-b", "local:/repo-a", "global"),
    "project",
  );
});

test("canPersistSessionComposerDraft blocks temporary sessions even when hotExit is onExit", () => {
  assert.equal(canPersistSessionComposerDraft("onExit", false), true);
  assert.equal(canPersistSessionComposerDraft("onExit", true), false);
  assert.equal(canPersistSessionComposerDraft("off", false), false);
  assert.equal(canPersistSessionComposerDraft("off", true), false);
});
