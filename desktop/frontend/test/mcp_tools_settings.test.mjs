import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  classifyMCPServerHealth,
  filterSkillsAndAgents,
  filterToolsByChip,
  isSecretPlaceholder,
  parseKVString,
  serializeKVPairs,
} from "../src/dialogs_mcp_tools.ts";

test("parseKVString and serializeKVPairs handle empty input, = inside values, and secret placeholders", () => {
  assert.deepEqual(parseKVString(""), []);
  assert.deepEqual(parseKVString("   , , "), []);

  const parsed = parseKVString(
    "API_KEY=${secret:API_KEY}, BASE_URL=https://example.com/api?a=1&b=2, TOKEN=abc==, , =missingKey, malformed",
  );
  assert.deepEqual(parsed, [
    { key: "API_KEY", value: "${secret:API_KEY}" },
    { key: "BASE_URL", value: "https://example.com/api?a=1&b=2" },
    { key: "TOKEN", value: "abc==" },
  ]);

  assert.equal(isSecretPlaceholder(parsed[0]?.value ?? ""), true);
  assert.equal(isSecretPlaceholder(parsed[1]?.value ?? ""), false);

  const serialized = serializeKVPairs([
    { key: "  FOO ", value: " bar=baz " },
    { key: "   ", value: "ignored" },
    { key: "Authorization", value: "${secret:Authorization}" },
    { key: "EMPTY_VAL", value: "" },
  ]);
  assert.equal(serialized, "FOO=bar=baz,Authorization=${secret:Authorization},EMPTY_VAL=");
  assert.deepEqual(parseKVString(serialized), [
    { key: "FOO", value: "bar=baz" },
    { key: "Authorization", value: "${secret:Authorization}" },
    { key: "EMPTY_VAL", value: "" },
  ]);
});

test("isSecretPlaceholder detects keychain references and rejects malformed values", () => {
  assert.equal(isSecretPlaceholder("${secret:Authorization}"), true);
  assert.equal(isSecretPlaceholder("  ${secret:X-API-Key}  "), true);
  assert.equal(isSecretPlaceholder("${secret:}"), false);
  assert.equal(isSecretPlaceholder("${env:TOKEN}"), false);
  assert.equal(isSecretPlaceholder("Bearer sk-123"), false);
  assert.equal(isSecretPlaceholder("${secret:unclosed"), false);
  assert.equal(isSecretPlaceholder(""), false);
});

test("classifyMCPServerHealth prioritizes disabled, then error, then connected, then idle", () => {
  const base = {
    name: "srv",
    transport: "stdio",
    toolCount: 3,
    disabled: false,
    editable: true,
  };

  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "connected" }), {
    label: "Connected",
    tone: "ok",
  });
  assert.deepEqual(
    classifyMCPServerHealth({ ...base, status: "disconnected", lastError: "connection refused" }),
    {
      label: "Error",
      tone: "error",
    },
  );
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "error" }), {
    label: "Error",
    tone: "error",
  });
  assert.deepEqual(
    classifyMCPServerHealth({
      ...base,
      disabled: true,
      status: "connected",
      lastError: "stale error",
    }),
    {
      label: "Disabled",
      tone: "disabled",
    },
  );
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "disabled" }), {
    label: "Disabled",
    tone: "disabled",
  });
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "connecting" }), {
    label: "Connecting",
    tone: "idle",
  });
  assert.deepEqual(classifyMCPServerHealth({ ...base, status: "disconnected" }), {
    label: "Idle",
    tone: "idle",
  });
  assert.deepEqual(classifyMCPServerHealth({ ...base }), {
    label: "Idle",
    tone: "idle",
  });
});

test("filterToolsByChip filters by enabled, disabled, readonly (including hints), and query", () => {
  const tools = [
    {
      name: "read_file",
      wireName: "mcp__fs__read_file",
      description: "Reads file contents",
      enabled: true,
      readOnly: true,
    },
    {
      name: "write_file",
      wireName: "mcp__fs__write_file",
      description: "Writes file contents",
      enabled: true,
      readOnly: false,
    },
    {
      name: "delete_file",
      wireName: "mcp__fs__delete_file",
      description: "Removes a file",
      enabled: false,
      readOnly: false,
    },
    {
      name: "list_dir",
      wireName: "mcp__fs__list_dir",
      description: "Lists directory entries",
      enabled: true,
      readOnly: false,
      readOnlyFromHint: true,
    },
  ];

  assert.equal(filterToolsByChip(tools, "all", "").length, 4);
  assert.deepEqual(
    filterToolsByChip(tools, "enabled", "").map((t) => t.name),
    ["read_file", "write_file", "list_dir"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "disabled", "").map((t) => t.name),
    ["delete_file"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "readonly", "").map((t) => t.name),
    ["read_file", "list_dir"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "enabled", "DIRECTORY").map((t) => t.name),
    ["list_dir"],
  );
  assert.deepEqual(
    filterToolsByChip(tools, "all", "mcp__fs__write").map((t) => t.name),
    ["write_file"],
  );
});

test("filterSkillsAndAgents filters case-insensitively across name, description, and source", () => {
  const items = [
    { name: "golang", description: "Go systems engineering", source: "~/.sagittarius/skills/golang" },
    { name: "reviewer", description: "Code review subagent", source: "project" },
    { name: "docker", description: "Container builds" },
  ];

  assert.equal(filterSkillsAndAgents(items, "").length, 3);
  assert.equal(filterSkillsAndAgents(items, "   ").length, 3);
  assert.deepEqual(
    filterSkillsAndAgents(items, "GO").map((i) => i.name),
    ["golang"],
  );
  assert.deepEqual(
    filterSkillsAndAgents(items, "subagent").map((i) => i.name),
    ["reviewer"],
  );
  assert.deepEqual(
    filterSkillsAndAgents(items, "project").map((i) => i.name),
    ["reviewer"],
  );
  assert.deepEqual(filterSkillsAndAgents(items, "nonexistent"), []);
});

test("dialogs_mcp_tools.ts adheres to CSP, XSS, em-dash, and strict-TS rules", () => {
  const src = readFileSync(new URL("../src/dialogs_mcp_tools.ts", import.meta.url), "utf8");
  assert.equal(src.includes("\u2014"), false, "UI source must not contain em dashes");
  assert.equal(src.includes("innerHTML"), false, "UI source must not use innerHTML");
  assert.equal(/:\s*any\b|\bas\s+any\b/.test(src), false, "UI source must not use any");
});
