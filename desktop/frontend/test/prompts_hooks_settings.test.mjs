import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  DEFAULT_MAX_CUSTOM_PROMPT_BYTES,
  formatMemoryUsage,
  groupBuiltInPresets,
  groupHooksByEvent,
  hookDisplayTitle,
  normalizeCustomPromptName,
  renderPromptsAndMemoryTab,
  validateCustomPromptDraft,
} from "../src/dialogs_prompts_hooks.ts";
import { rpc } from "../src/rpc.ts";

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

  // Default 64 KiB limit boundary (matches customprompt.MaxPromptBytes and bridge.MaxPromptFileBytes).
  assert.equal(DEFAULT_MAX_CUSTOM_PROMPT_BYTES, 64 * 1024);
  const at40k = validateCustomPromptDraft("valid-40k", "a".repeat(40 * 1024));
  assert.equal(at40k.ok, true);
  assert.equal(at40k.bytes, 40 * 1024);

  const at64k = validateCustomPromptDraft("exact-64k", "a".repeat(DEFAULT_MAX_CUSTOM_PROMPT_BYTES));
  assert.equal(at64k.ok, true);
  const over64k = validateCustomPromptDraft(
    "over-64k",
    "a".repeat(DEFAULT_MAX_CUSTOM_PROMPT_BYTES + 1),
  );
  assert.equal(over64k.ok, false);
  const at65k = validateCustomPromptDraft("over-65k", "a".repeat(65 * 1024));
  assert.equal(at65k.ok, false);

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

class FakeElement {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.className = "";
    this.id = "";
    this.textContent = "";
    this.title = "";
    this.value = "";
    this.disabled = false;
    this.hidden = false;
    this.open = false;
    this.attrs = {};
    this.children = [];
    this.parentNode = null;
    this.listeners = new Map();
    this.classList = {
      add: (...cls) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        for (const c of cls) set.add(c);
        this.className = Array.from(set).join(" ");
      },
      remove: (...cls) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        for (const c of cls) set.delete(c);
        this.className = Array.from(set).join(" ");
      },
      toggle: (c, force) => {
        const set = new Set(this.className.split(/\s+/).filter(Boolean));
        const shouldAdd = force !== undefined ? Boolean(force) : !set.has(c);
        if (shouldAdd) set.add(c);
        else set.delete(c);
        this.className = Array.from(set).join(" ");
        return shouldAdd;
      },
      contains: (c) => this.className.split(/\s+/).filter(Boolean).includes(c),
    };
  }
  get firstChild() {
    return this.children[0] ?? null;
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k === "disabled") this.disabled = true;
  }
  getAttribute(k) {
    return this.attrs[k] ?? null;
  }
  appendChild(child) {
    if (child && typeof child === "object") child.parentNode = this;
    this.children.push(child);
    return child;
  }
  append(...nodes) {
    for (const n of nodes) this.appendChild(n);
  }
  removeChild(child) {
    const idx = this.children.indexOf(child);
    if (idx >= 0) {
      this.children.splice(idx, 1);
      if (child && typeof child === "object") child.parentNode = null;
    }
    return child;
  }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
  addEventListener(type, fn) {
    const list = this.listeners.get(type) ?? [];
    list.push(fn);
    this.listeners.set(type, list);
  }
  dispatchEvent(ev) {
    const event = { target: this, preventDefault() {}, stopPropagation() {}, ...ev };
    for (const fn of this.listeners.get(event.type) ?? []) {
      fn(event);
    }
  }
  click() {
    if (this.disabled) return;
    this.dispatchEvent({ type: "click" });
  }
  focus() {
    this.dispatchEvent({ type: "focus" });
  }
  findAll(pred) {
    const out = [];
    const walk = (node) => {
      if (!node || typeof node !== "object") return;
      if (pred(node)) out.push(node);
      for (const c of node.children ?? []) walk(c);
    };
    walk(this);
    return out;
  }
}

async function flushMicrotasks(turns = 8) {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
}

test("Memory Compact button resets compacting before reloading on both success and failure", async (t) => {
  const prevDoc = globalThis.document;
  const prevMemoryGet = rpc.memoryGet;
  const prevMemoryMutate = rpc.memoryMutate;

  const body = new FakeElement("body");
  globalThis.document = {
    body,
    createElement: (tag) => new FakeElement(tag),
    createTextNode: (txt) => ({ nodeType: 3, textContent: txt }),
  };

  let mutateMode = "ok";
  let mutateCalls = 0;
  rpc.memoryGet = async () => ({
    projectAvailable: false,
    readOnly: false,
    usage: [{ scope: "global", path: "~/.sagittarius/MEMORY.md", runes: 500, maxRunes: 4000 }],
    entries: [{ index: 1, scope: "global", text: "Prefer concise tests" }],
    constraints: [],
  });
  rpc.memoryMutate = async (params) => {
    mutateCalls += 1;
    assert.equal(params.action, "compactPreview");
    if (mutateMode === "fail") {
      throw new Error("compaction failed");
    }
    return { info: "- Prefer concise tests" };
  };

  t.after(() => {
    globalThis.document = prevDoc;
    rpc.memoryGet = prevMemoryGet;
    rpc.memoryMutate = prevMemoryMutate;
  });

  const container = new FakeElement("div");
  await renderPromptsAndMemoryTab(container, "sess-1", "memory");

  const findCompactBtn = () =>
    container
      .findAll((n) => n.tagName === "BUTTON" && n.textContent.startsWith("Compact"))
      .at(0);

  const firstBtn = findCompactBtn();
  assert.ok(firstBtn, "expected Compact button to render");
  assert.equal(firstBtn.textContent, "Compact Global...");
  assert.equal(firstBtn.disabled, false);

  // Success path: button re-renders enabled with its normal label and preview box appears.
  firstBtn.click();
  assert.equal(firstBtn.disabled, true);
  assert.equal(firstBtn.textContent, "Compacting...");
  await flushMicrotasks();

  const afterSuccessBtn = findCompactBtn();
  assert.ok(afterSuccessBtn, "expected Compact button after reload");
  assert.equal(afterSuccessBtn.textContent, "Compact Global...");
  assert.equal(afterSuccessBtn.disabled, false);
  assert.ok(
    container.findAll((n) => n.tagName === "PRE" && n.textContent === "- Prefer concise tests").length === 1,
    "expected proposed compaction preview to render",
  );

  // Error path: button still re-renders enabled with its normal label so user can retry.
  mutateMode = "fail";
  afterSuccessBtn.click();
  await flushMicrotasks();

  const afterErrorBtn = findCompactBtn();
  assert.ok(afterErrorBtn, "expected Compact button after failed compaction");
  assert.equal(afterErrorBtn.textContent, "Compact Global...");
  assert.equal(afterErrorBtn.disabled, false);
  assert.equal(mutateCalls, 2);
});

test("dialogs_prompts_hooks.ts adheres to CSP, XSS, em-dash, and strict-TS rules", () => {
  const src = readFileSync(new URL("../src/dialogs_prompts_hooks.ts", import.meta.url), "utf8");
  assert.equal(src.includes("\u2014"), false, "UI source must not contain em dashes");
  assert.equal(src.includes("innerHTML"), false, "UI source must not use innerHTML");
  assert.equal(/:\s*any\b|\bas\s+any\b/.test(src), false, "UI source must not use any");
  assert.equal(src.includes("32 KiB"), false, "UI source must not reference stale 32 KiB limit");
});
