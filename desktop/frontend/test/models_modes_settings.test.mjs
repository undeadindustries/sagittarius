import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  countModelOverrides,
  describeSlotMetadata,
  filterPickerModels,
  parseSubagentEnablementSummary,
  resolveReasoningEffortDefaultLabel,
} from "../src/dialogs_models_modes.ts";

test("resolveReasoningEffortDefaultLabel prioritizes global override in project scope over model default", () => {
  // Regression check for dialogs.ts:1196: project scope must show global override
  // ahead of the model's built-in defaultEffort.
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "high", "medium"),
    "(inherit global: high)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "  low  ", "medium"),
    "(inherit global: low)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "", "medium"),
    "(model default: medium)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("project", "   ", ""),
    "(inherit)",
  );

  // In global scope, globalVal is the current scope's own value, so the empty
  // option falls back to the model default (or plain inherit).
  assert.equal(
    resolveReasoningEffortDefaultLabel("global", "high", "medium"),
    "(model default: medium)",
  );
  assert.equal(
    resolveReasoningEffortDefaultLabel("global", "high", ""),
    "(inherit)",
  );
});

test("countModelOverrides counts only non-empty tuning keys in the active scope", () => {
  const item = {
    providerId: "openrouter",
    displayId: "openrouter",
    displayName: "OpenRouter",
    model: "anthropic/claude-sonnet-4-6",
    globalSettings: {
      temperature: "0.2",
      contextLimit: "200000",
      reasoningEffort: "   ",
      unknownKey: "ignored",
    },
    projectSettings: {
      reasoningEffort: "high",
      showThinking: "true",
      thinkingBudgetTokens: "4096",
      hardThinkingBudget: "false",
    },
  };

  assert.equal(countModelOverrides(item, "global"), 2);
  assert.equal(countModelOverrides(item, "project"), 4);

  const emptyItem = {
    providerId: "gemini-apikey",
    displayId: "gemini",
    displayName: "Gemini",
    model: "gemini-2.5-pro",
  };
  assert.equal(countModelOverrides(emptyItem, "global"), 0);
  assert.equal(countModelOverrides(emptyItem, "project"), 0);
});

test("describeSlotMetadata returns human labels and concise descriptions for modes and subagents", () => {
  for (const slot of ["agent", "plan", "ask", "debug"]) {
    const meta = describeSlotMetadata("modes", slot);
    assert.ok(meta.label.length > 0, `mode ${slot} must have a label`);
    assert.ok(meta.description.length > 10, `mode ${slot} must have a description`);
    assert.ok(!meta.description.includes("\u2014"), `mode ${slot} must not use em dashes`);
  }

  for (const slot of ["default", "research", "coding", "reviewer", "utility"]) {
    const meta = describeSlotMetadata("subagents", slot);
    assert.ok(meta.label.length > 0, `subagent ${slot} must have a label`);
    assert.ok(meta.description.length > 10, `subagent ${slot} must have a description`);
    assert.ok(!meta.description.includes("\u2014"), `subagent ${slot} must not use em dashes`);
  }

  const utility = describeSlotMetadata("subagents", "UTILITY");
  assert.equal(utility.label, "Utility");
  assert.ok(utility.description.includes("/goal"));

  const unknown = describeSlotMetadata("subagents", "custom_audit");
  assert.equal(unknown.label, "Custom Audit");
  assert.ok(unknown.description.length > 0);
});

test("parseSubagentEnablementSummary extracts structured chips and strips raw TUI /settings hint", () => {
  const full = parseSubagentEnablementSummary(
    "research on · coding on · reviewer off \u2014 switches in /settings",
  );
  assert.deepEqual(full, [
    { name: "research", enabled: true },
    { name: "coding", enabled: true },
    { name: "reviewer", enabled: false },
  ]);

  const plain = parseSubagentEnablementSummary("research off · coding on · reviewer on");
  assert.deepEqual(plain, [
    { name: "research", enabled: false },
    { name: "coding", enabled: true },
    { name: "reviewer", enabled: true },
  ]);

  const altWords = parseSubagentEnablementSummary("research enabled | coding disabled -- /settings");
  assert.deepEqual(altWords, [
    { name: "research", enabled: true },
    { name: "coding", enabled: false },
  ]);

  assert.deepEqual(parseSubagentEnablementSummary(""), []);
  assert.deepEqual(parseSubagentEnablementSummary("switches in /settings"), []);
});

test("filterPickerModels matches multi-token queries across provider and model fields", () => {
  const models = [
    {
      providerId: "gemini-apikey",
      displayId: "gemini",
      displayName: "Google Gemini",
      model: "gemini-2.5-pro",
    },
    {
      providerId: "openrouter",
      displayId: "openrouter",
      displayName: "OpenRouter",
      model: "anthropic/claude-sonnet-4-6",
    },
    {
      providerId: "local-vllm",
      displayId: "local",
      displayName: "DGX Local vLLM",
      model: "qwen3-coder-30b",
    },
  ];

  const all = filterPickerModels(models, "   ");
  assert.equal(all.length, 3);
  assert.notEqual(all, models);

  assert.deepEqual(
    filterPickerModels(models, "openrouter claude").map((m) => m.model),
    ["anthropic/claude-sonnet-4-6"],
  );
  assert.deepEqual(
    filterPickerModels(models, "dgx qwen").map((m) => m.model),
    ["qwen3-coder-30b"],
  );
  assert.deepEqual(
    filterPickerModels(models, "GEMINI 2.5").map((m) => m.model),
    ["gemini-2.5-pro"],
  );
  assert.deepEqual(filterPickerModels(models, "nonexistent-model"), []);
});

test("dialogs_models_modes.ts honors CSP, no-any, no-innerHTML, and clean copy rules", () => {
  const src = readFileSync(
    new URL("../src/dialogs_models_modes.ts", import.meta.url),
    "utf8",
  );
  assert.ok(!src.includes("innerHTML"), "must not use innerHTML");
  assert.ok(!src.includes("\u2014"), "must not contain literal em dashes");
  assert.ok(!/:\s*any\b|\bas\s+any\b/.test(src), "must not use TypeScript any");
  assert.ok(
    !src.includes("Providers & Credentials"),
    "must not contain stale 'Providers & Credentials' copy",
  );
  assert.ok(src.includes("Reset All Mode Overrides in Scope"));
  assert.ok(src.includes("Reset All Subagent Overrides in Scope"));
});
