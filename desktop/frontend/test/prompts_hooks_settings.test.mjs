import assert from "node:assert/strict";
import test from "node:test";
import {
  DEFAULT_MAX_CUSTOM_PROMPT_BYTES,
  formatMemoryUsage,
  groupBuiltInPresets,
  groupHooksByEvent,
  hookDisplayTitle,
  normalizeCustomPromptName,
  validateCustomPromptDraft,
} from "../src/dialogs_prompts_hooks.ts";

test("groupBuiltInPresets collapses 8 built-in presets into 4 persona rows", () => {
  const presets = [
    { id: "programmer", label: "Programmer", personality: "programmer", variant: "full" },
    {
      id: "programmer-lite",
      label: "Programmer (low context)",
      personality: "programmer",
      variant: "lite",
    },
    { id: "sysadmin", label: "System administrator", personality: "sysadmin", variant: "full" },
    {
      id: "sysadmin-lite",
      label: "System administrator (low context)",
      personality: "sysadmin",
      variant: "lite",
    },
    {
      id: "personal-assistant",
      label: "Personal assistant",
      personality: "personal-assistant",
      variant: "full",
    },
    {
      id: "personal-assistant-lite",
      label: "Personal assistant (low context)",
      personality: "personal-assistant",
      variant: "lite",
    },
    {
      id: "creative-assistant",
      label: "Creative assistant",
      personality: "creative-assistant",
      variant: "full",
    },
    {
      id: "creative-assistant-lite",
      label: "Creative assistant (low context)",
      personality: "creative-assistant",
      variant: "lite",
    },
  ];

  const grouped = groupBuiltInPresets(presets);
  assert.equal(grouped.length, 4);
  assert.deepEqual(
    grouped.map((g) => g.personality),
    ["programmer", "sysadmin", "personal-assistant", "creative-assistant"],
  );
  assert.deepEqual(
    grouped.map((g) => g.label),
    ["Programmer", "System administrator", "Personal assistant", "Creative assistant"],
  );
  for (const g of grouped) {
    assert.ok(g.description.length > 10, `expected description for ${g.personality}`);
    assert.equal(g.full?.variant, "full");
    assert.equal(g.lite?.variant, "lite");
  }
});

test("groupBuiltInPresets handles lite-only and unknown personalities", () => {
  const grouped = groupBuiltInPresets([
    { id: "custom-lite", label: "Researcher (low context)", personality: "researcher", variant: "lite" },
  ]);
  assert.equal(grouped.length, 1);
  assert.equal(grouped[0]?.personality, "researcher");
  assert.equal(grouped[0]?.label, "Researcher");
  assert.equal(grouped[0]?.full, undefined);
  assert.equal(grouped[0]?.lite?.id, "custom-lite");
  assert.deepEqual(groupBuiltInPresets([]), []);
});

test("normalizeCustomPromptName mirrors backend normalization rules", () => {
  assert.equal(normalizeCustomPromptName("  Strict_Code  Reviewer\tV2 "), "strict-code-reviewer-v2");
  assert.equal(normalizeCustomPromptName("___"), "");
  assert.equal(normalizeCustomPromptName("already-clean-1"), "already-clean-1");
  assert.equal(normalizeCustomPromptName("   "), "");
});

test("validateCustomPromptDraft validates names, UTF-8 byte sizes, and collisions", () => {
  const ok = validateCustomPromptDraft("My_Prompt", "Be concise and direct.");
  assert.deepEqual(ok, {
    ok: true,
    normalizedName: "my-prompt",
    bytes: 22,
  });

  // Multi-byte UTF-8 characters count actual bytes, not UTF-16 code units.
  const utf8Body = "日本語テスト"; // 6 chars * 3 UTF-8 bytes = 18 bytes
  const exactLimit = validateCustomPromptDraft("utf8-test", utf8Body, 18);
  assert.equal(exactLimit.ok, true);
  assert.equal(exactLimit.bytes, 18);

  const overUtf8 = validateCustomPromptDraft("utf8-test", utf8Body, 17);
  assert.equal(overUtf8.ok, false);
  assert.equal(overUtf8.bytes, 18);

  // Default 32 KiB limit boundary.
  const at32k = validateCustomPromptDraft("exact-32k", "a".repeat(DEFAULT_MAX_CUSTOM_PROMPT_BYTES));
  assert.equal(at32k.ok, true);
  const over32k = validateCustomPromptDraft(
    "over-32k",
    "a".repeat(DEFAULT_MAX_CUSTOM_PROMPT_BYTES + 1),
  );
  assert.equal(over32k.ok, false);

  // Invalid names and collisions.
  assert.equal(validateCustomPromptDraft("   ", "valid body").ok, false);
  assert.equal(validateCustomPromptDraft("a".repeat(49), "valid body").ok, false);
  assert.equal(validateCustomPromptDraft("-leading-dash", "valid body").ok, false);
  assert.equal(validateCustomPromptDraft("bad/slash", "valid body").ok, false);
  assert.equal(validateCustomPromptDraft("Programmer", "valid body").ok, false);
  assert.equal(validateCustomPromptDraft("sysadmin_lite", "valid body").ok, false);

  // Invalid bodies.
  assert.equal(validateCustomPromptDraft("valid-name", "   \n\t  ").ok, false);
  assert.equal(validateCustomPromptDraft("valid-name", "has\0nul").ok, false);
});

test("formatMemoryUsage formats counts with separators, percent, and thresholds", () => {
  assert.deepEqual(formatMemoryUsage(1234, 4000), {
    formatted: "1,234 / 4,000 runes (31%)",
    percent: 31,
    tone: "ok",
  });
  assert.deepEqual(formatMemoryUsage(3200, 4000), {
    formatted: "3,200 / 4,000 runes (80%)",
    percent: 80,
    tone: "warn",
  });
  assert.deepEqual(formatMemoryUsage(3999, 4000), {
    formatted: "3,999 / 4,000 runes (100%)",
    percent: 100,
    tone: "warn",
  });
  assert.deepEqual(formatMemoryUsage(4000, 4000), {
    formatted: "4,000 / 4,000 runes (100%)",
    percent: 100,
    tone: "danger",
  });
  assert.deepEqual(formatMemoryUsage(4500, 4000), {
    formatted: "4,500 / 4,000 runes (113%)",
    percent: 113,
    tone: "danger",
  });
  assert.deepEqual(formatMemoryUsage(500, 0), {
    formatted: "500 runes (unlimited)",
    percent: 0,
    tone: "ok",
  });
  assert.deepEqual(formatMemoryUsage(-10, 1000), {
    formatted: "0 / 1,000 runes (0%)",
    percent: 0,
    tone: "ok",
  });
});

test("groupHooksByEvent groups by event and applies query, event, and trust filters", () => {
  const hooks = [
    {
      event: "BeforeTool",
      matcher: "run_shell_command",
      name: "audit-shell",
      command: "echo audit",
      source: "project",
      enabled: true,
      trusted: false,
      timeout: 15,
      sequential: true,
      description: "Logs shell tool invocations",
    },
    {
      event: "AfterTool",
      matcher: "write_file",
      name: "format-go",
      command: "gofmt -w .",
      source: "global",
      enabled: true,
      trusted: true,
      runsOn: "local",
    },
    {
      event: "BeforeTool",
      name: "",
      command: "./scripts/check-branch.sh",
      source: "project",
      enabled: false,
      trusted: true,
    },
  ];

  const all = groupHooksByEvent(hooks, { query: "", event: "all", onlyUntrusted: false });
  assert.equal(all.length, 2);
  assert.equal(all[0]?.event, "BeforeTool");
  assert.equal(all[0]?.hooks.length, 2);
  assert.equal(all[1]?.event, "AfterTool");
  assert.equal(all[1]?.hooks.length, 1);

  const untrusted = groupHooksByEvent(hooks, { query: "", event: "all", onlyUntrusted: true });
  assert.equal(untrusted.length, 1);
  assert.equal(untrusted[0]?.hooks[0]?.name, "audit-shell");

  const byEvent = groupHooksByEvent(hooks, { query: "", event: "AfterTool", onlyUntrusted: false });
  assert.equal(byEvent.length, 1);
  assert.equal(byEvent[0]?.hooks[0]?.name, "format-go");

  const byQuery = groupHooksByEvent(hooks, {
    query: "check-branch",
    event: "",
    onlyUntrusted: false,
  });
  assert.equal(byQuery.length, 1);
  assert.equal(byQuery[0]?.hooks[0]?.command, "./scripts/check-branch.sh");

  const none = groupHooksByEvent(hooks, { query: "nonexistent", event: "all", onlyUntrusted: false });
  assert.deepEqual(none, []);
});

test("hookDisplayTitle avoids duplicating command when hook name is empty or matches command", () => {
  assert.deepEqual(
    hookDisplayTitle({
      event: "BeforeTool",
      name: "audit-shell",
      command: "echo audit",
      source: "global",
      enabled: true,
      trusted: true,
    }),
    { title: "audit-shell", showCommandLine: true },
  );

  assert.deepEqual(
    hookDisplayTitle({
      event: "BeforeTool",
      name: "",
      command: "./scripts/lint.sh --fix",
      source: "project",
      enabled: true,
      trusted: false,
    }),
    { title: "./scripts/lint.sh --fix", showCommandLine: false },
  );

  assert.deepEqual(
    hookDisplayTitle({
      event: "AfterTool",
      name: "gofmt -w .",
      command: "gofmt -w .",
      source: "global",
      enabled: true,
      trusted: true,
    }),
    { title: "gofmt -w .", showCommandLine: false },
  );

  assert.deepEqual(
    hookDisplayTitle({
      event: "AfterTool",
      name: "   ",
      command: "   ",
      source: "global",
      enabled: true,
      trusted: true,
    }),
    { title: "(unnamed hook)", showCommandLine: false },
  );
});
