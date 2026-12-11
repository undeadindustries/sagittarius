import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  filterGeneralSettings,
  groupSettingsByCategory,
  resolveGeneralProvenance,
  secretHasStoredValue,
  validateSettingInput,
} from "../src/dialogs_settings_general.ts";

const SAMPLE_ROWS = [
  { label: "Agent", kind: "header" },
  {
    key: "sagittarius.maxToolRounds",
    label: "Max Tool Rounds",
    description: "Maximum tool execution rounds per turn.",
    kind: "int",
    value: "40",
    defaultValue: "25",
    mergedValue: "40",
    definedHere: true,
  },
  {
    key: "sagittarius.autoApprove",
    label: "Auto Approve",
    description: "Skip confirmation prompts for safe actions.",
    kind: "bool",
    defaultValue: "false",
    mergedValue: "false",
    definedHere: false,
  },
  { label: "Empty Section", kind: "header" },
  { label: "Appearance", kind: "header" },
  {
    key: "ui.theme",
    label: "Theme",
    description: "Color theme for the interface.",
    kind: "enum",
    choices: ["dark", "light", "greyscale"],
    defaultValue: "dark",
    mergedValue: "greyscale",
    inherited: true,
    definedHere: false,
    globalOnly: true,
    readOnly: true,
  },
  { label: "Secrets", kind: "header" },
  {
    key: "secrets.braveApiKey",
    label: "Brave Search API Key",
    description: "Write-only credential for web search.",
    kind: "secret",
    statusText: "stored securely",
  },
  {
    key: "secrets.emptyKey",
    label: "Unset API Key",
    description: "Not configured yet.",
    kind: "secret",
    statusText: "not set",
  },
];

test("groupSettingsByCategory groups rows under headers, assigns leading orphans to General, and drops empty sections", () => {
  const groups = groupSettingsByCategory(SAMPLE_ROWS);
  assert.deepEqual(
    groups.map((g) => ({ category: g.category, keys: g.rows.map((r) => r.key) })),
    [
      {
        category: "Agent",
        keys: ["sagittarius.maxToolRounds", "sagittarius.autoApprove"],
      },
      {
        category: "Appearance",
        keys: ["ui.theme"],
      },
      {
        category: "Secrets",
        keys: ["secrets.braveApiKey", "secrets.emptyKey"],
      },
    ],
  );

  // Leading rows without a header fall into General.
  const orphanRows = [
    { key: "a.one", label: "One", kind: "string" },
    { label: "Custom", kind: "header" },
    { key: "b.two", label: "Two", kind: "string" },
  ];
  const orphanGroups = groupSettingsByCategory(orphanRows);
  assert.deepEqual(
    orphanGroups.map((g) => ({ category: g.category, keys: g.rows.map((r) => r.key) })),
    [
      { category: "General", keys: ["a.one"] },
      { category: "Custom", keys: ["b.two"] },
    ],
  );
});

test("filterGeneralSettings excludes headers, supports multi-token queries, and honors onlyModified", () => {
  // All setting rows (excluding headers).
  const all = filterGeneralSettings(SAMPLE_ROWS, "", false);
  assert.equal(all.length, 5);
  assert.ok(all.every((r) => Boolean(r.key)));

  // Query by key, label, and description across multiple tokens.
  const byDesc = filterGeneralSettings(SAMPLE_ROWS, "  execution  ROUNDS ", false);
  assert.deepEqual(
    byDesc.map((r) => r.key),
    ["sagittarius.maxToolRounds"],
  );

  const byKey = filterGeneralSettings(SAMPLE_ROWS, "ui.theme", false);
  assert.deepEqual(
    byKey.map((r) => r.key),
    ["ui.theme"],
  );

  // Modified only includes definedHere rows and configured secrets (excludes "not set").
  const modified = filterGeneralSettings(SAMPLE_ROWS, "", true);
  assert.deepEqual(
    modified.map((r) => r.key),
    ["sagittarius.maxToolRounds", "secrets.braveApiKey"],
  );

  // Combined query + onlyModified.
  const combined = filterGeneralSettings(SAMPLE_ROWS, "brave", true);
  assert.deepEqual(
    combined.map((r) => r.key),
    ["secrets.braveApiKey"],
  );

  const noneMatch = filterGeneralSettings(SAMPLE_ROWS, "autoApprove", true);
  assert.deepEqual(noneMatch, []);
});

test("validateSettingInput enforces strict integers, non-empty secrets, and booleans", () => {
  // int: valid
  assert.deepEqual(validateSettingInput("int", "0"), { ok: true, value: "0" });
  assert.deepEqual(validateSettingInput("int", "  42  "), { ok: true, value: "42" });
  assert.deepEqual(validateSettingInput("int", "-1"), { ok: true, value: "-1" });

  // int: invalid
  for (const bad of ["", "   ", "3.14", "12px", "1e5", "--1", "+10", "99999999999999999999"]) {
    const res = validateSettingInput("int", bad);
    assert.equal(res.ok, false, `expected int validation to reject ${JSON.stringify(bad)}`);
  }

  // secret
  assert.deepEqual(validateSettingInput("secret", "  sk-test-123  "), {
    ok: true,
    value: "sk-test-123",
  });
  assert.equal(validateSettingInput("secret", "").ok, false);
  assert.equal(validateSettingInput("secret", "   \t  ").ok, false);

  // bool
  assert.deepEqual(validateSettingInput("bool", " TRUE "), { ok: true, value: "true" });
  assert.deepEqual(validateSettingInput("boolean", "false"), { ok: true, value: "false" });
  assert.equal(validateSettingInput("bool", "yes").ok, false);

  // string / enum pass through untouched
  assert.deepEqual(validateSettingInput("string", "hello world"), {
    ok: true,
    value: "hello world",
  });
  assert.deepEqual(validateSettingInput("enum", "greyscale"), {
    ok: true,
    value: "greyscale",
  });
});

test("resolveGeneralProvenance handles global, project, shadowed, inherited, default, global-only, and secret states", () => {
  // Global scope: defined here
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "int", value: "40", defaultValue: "25", definedHere: true },
      "global",
    ),
    { badge: "Set in global", tone: "scope" },
  );

  // Global scope: default
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "int", defaultValue: "25", definedHere: false },
      "global",
    ),
    { badge: "Default", tone: "default" },
  );

  // Global scope: shadowed by project
  assert.deepEqual(
    resolveGeneralProvenance(
      {
        key: "k",
        label: "K",
        kind: "int",
        value: "25",
        defaultValue: "25",
        mergedValue: "50",
        definedHere: true,
      },
      "global",
    ),
    { badge: "Shadowed by project", tone: "shadowed", detail: "Project value: 50" },
  );

  // Project scope: defined here
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "string", value: "proj", definedHere: true },
      "project",
    ),
    { badge: "Set in project", tone: "scope" },
  );

  // Project scope: inherited from global
  assert.deepEqual(
    resolveGeneralProvenance(
      {
        key: "k",
        label: "K",
        kind: "string",
        mergedValue: "global-val",
        inherited: true,
        definedHere: false,
      },
      "project",
    ),
    { badge: "Inherited from global", tone: "inherited", detail: "global-val" },
  );

  // Project scope: default
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "k", label: "K", kind: "bool", defaultValue: "false", definedHere: false },
      "project",
    ),
    { badge: "Default", tone: "default" },
  );

  // Project scope: globalOnly with effective value
  assert.deepEqual(
    resolveGeneralProvenance(
      {
        key: "ui.theme",
        label: "Theme",
        kind: "enum",
        mergedValue: "greyscale",
        globalOnly: true,
        readOnly: true,
      },
      "project",
    ),
    { badge: "Global only", tone: "global-only", detail: "Effective: greyscale" },
  );

  // Project scope: globalOnly without any effective value omits detail
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "ui.custom", label: "Custom", kind: "string", globalOnly: true },
      "project",
    ),
    { badge: "Global only", tone: "global-only" },
  );

  // Global scope: readOnly
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "sys.info", label: "Info", kind: "string", readOnly: true },
      "global",
    ),
    { badge: "Read-only", tone: "default" },
  );

  // Secret states
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "secrets.braveApiKey", label: "Brave", kind: "secret", statusText: "not set" },
      "global",
    ),
    { badge: "Not set", tone: "default" },
  );
  assert.deepEqual(
    resolveGeneralProvenance(
      { key: "secrets.braveApiKey", label: "Brave", kind: "secret", statusText: "stored securely" },
      "global",
    ),
    { badge: "stored securely", tone: "scope" },
  );
});

test("secretHasStoredValue distinguishes stored secrets from unset and env-only states", () => {
  assert.equal(
    secretHasStoredValue({ key: "k", label: "K", kind: "secret", statusText: "stored securely" }),
    true,
  );
  assert.equal(
    secretHasStoredValue({
      key: "k",
      label: "K",
      kind: "secret",
      statusText: "set via BRAVE_API_KEY (env wins; a stored key is ignored)",
    }),
    true,
  );
  assert.equal(
    secretHasStoredValue({ key: "k", label: "K", kind: "secret", statusText: "not set" }),
    false,
  );
  assert.equal(
    secretHasStoredValue({
      key: "k",
      label: "K",
      kind: "secret",
      statusText: "set via BRAVE_API_KEY",
    }),
    false,
  );
  assert.equal(
    secretHasStoredValue({
      key: "k",
      label: "K",
      kind: "secret",
      statusText: "unknown (secure storage unreadable)",
    }),
    false,
  );
  assert.equal(
    secretHasStoredValue({ key: "k", label: "K", kind: "string", statusText: "stored securely" }),
    false,
  );
});

test("dialogs_settings_general.ts adheres to CSP, em-dash, and safe-DOM rules", () => {
  const src = readFileSync(new URL("../src/dialogs_settings_general.ts", import.meta.url), "utf8");
  assert.ok(!src.includes("\u2014"), "dialogs_settings_general.ts must not contain em dashes");
  assert.ok(!src.includes("innerHTML"), "dialogs_settings_general.ts must not use innerHTML");
  assert.ok(!/:\s*any\b/.test(src), "dialogs_settings_general.ts must not use any");
});
